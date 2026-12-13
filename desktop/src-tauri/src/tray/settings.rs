// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The Settings window, a page of the app, and the commands that only it
//! may call (`capabilities/settings.json`). The page reads and saves the
//! settings of the service, installs the command line tool, sets up MCP
//! clients, and opens the third-party notices. The peer token and the
//! browser password never reach it, and show only in native dialogs when
//! the user asks; API keys go only to the MCP client's settings.

use std::fs;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use rfd::MessageButtons;
use serde::Serialize;
use tauri::{AppHandle, Manager, State, Url, WebviewUrl, WebviewWindowBuilder};

use super::{Tray, login, poll_now, restart, save, tell};
use crate::notify::{self, Notifications};
use crate::service::credentials::{BROWSER_PASSWORD, Credentials, Keychain, Store};
use crate::service::settings::{self, Settings, Startup};
#[cfg(target_os = "linux")]
use crate::service::systemd::removable;
use crate::service::{Registration, desktop_folder, settings_file};
use crate::window::{self, Locator};

const LABEL: &str = "settings";
const PAGE: &str = "settings.html";
const TITLE: &str = "Dagu Desktop Settings";
// Windows has no developer tools or maintenance sections.
const SIZE: (f64, f64) = (560.0, if cfg!(windows) { 660.0 } else { 760.0 });
/// The variable of the peer token, which the keychain keeps when the
/// profile sets it (Spec 108).
const PEER_TOKEN: &str = "DAGU_PEER_TOKEN";
/// The files of the coordinator in the data folder (Spec 110, Coordinator).
const PEER_TOKEN_FILE: [&str; 2] = ["coordinator", "peer-token"];
const PEER_CA_FILE: [&str; 2] = ["coordinator", "peer-ca.crt"];
/// A browser password has PASSWORD_LENGTH characters of PASSWORD_ALPHABET,
/// which leaves out characters that look alike: about 116 bits.
const PASSWORD_LENGTH: usize = 20;
const PASSWORD_ALPHABET: &[u8] = b"abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789";
const CHANGE: &str = "Set New Password";
const REMOVE: &str = "Remove and Quit";
const REMOVE_QUESTION: &str = if cfg!(target_os = "macos") {
    "Prepare to uninstall Dagu Desktop?"
} else {
    "Remove Dagu Desktop?"
};
const REMOVE_ENDING: &str = if cfg!(target_os = "macos") {
    "Dagu Desktop will quit and remove its background service. Move the app to the Trash to finish. Reopening it restores the service."
} else {
    "Dagu Desktop then quits. Delete the AppImage to finish."
};
const CANCEL: &str = "Cancel";
/// The third-party notices that the bundles carry
/// (`packaging/notices/generate.sh`).
const NOTICES: &str = "THIRD-PARTY-NOTICES.txt";

/// What the page shows. It holds no credential.
#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct View {
    startup: Startup,
    tray_available: bool,
    schedules_paused: Option<bool>,
    port: Option<u16>,
    /// The address a browser opens, while TCP listens.
    url: Option<String>,
    coordinator: bool,
    /// The address of the running coordinator.
    coordinator_address: Option<String>,
    /// The CA certificate that workers verify the coordinator with.
    ca_file: Option<PathBuf>,
    /// The desktop user, as whom browsers sign in, while Dagu answers.
    username: Option<String>,
    /// Whether browsers sign in with the browser password that the app
    /// keeps, as setup created the desktop user, rather than with the
    /// user's own.
    browser_password: bool,
    /// Whether the app installs the command line tool and sets up MCP
    /// clients, as on macOS and Linux.
    command_line_tool: bool,
    /// The MCP clients that the app can set up.
    #[cfg(unix)]
    mcp_clients: Vec<&'static crate::tools::mcp::Client>,
    /// Whether the page offers Remove Dagu Desktop.
    removable: bool,
    /// Whether the app bundles the third-party notices, as on macOS and
    /// Linux.
    notices: bool,
    notifications: Notifications,
}

/// Shows the Settings window, and opens it when it is not open.
pub(super) fn open(app: &AppHandle) {
    open_panel(app, LABEL, PAGE, TITLE, SIZE);
}

/// Opens the key bindings even when the local service is unavailable.
pub(super) fn open_shortcuts(app: &AppHandle) {
    let height = if cfg!(target_os = "macos") {
        644.0
    } else {
        416.0
    };
    open_panel(
        app,
        super::SHORTCUTS,
        "shortcuts.html",
        "Keyboard Shortcuts",
        (520.0, height),
    );
}

fn open_panel(app: &AppHandle, label: &str, page: &str, title: &str, size: (f64, f64)) {
    let shown = window::present(app.get_webview_window(label), || {
        let builder = WebviewWindowBuilder::new(app, label, WebviewUrl::App(page.into()))
            .title(title)
            .inner_size(size.0, size.1)
            .prevent_overflow()
            .resizable(false)
            .center()
            .devtools(cfg!(debug_assertions))
            // The page loads nothing but its own files.
            .on_navigation(is_page);
        #[cfg(windows)]
        let builder = window::shared_settings(builder);
        builder.build()
    });
    if let Err(err) = shown {
        eprintln!("Dagu Desktop: cannot open {title}: {err}");
    }
}

/// Reports whether url is a file of the app's own pages.
fn is_page(url: &Url) -> bool {
    if cfg!(windows) {
        url.scheme() == "https" && url.host_str() == Some("tauri.localhost")
    } else {
        url.scheme() == "tauri" && url.host_str() == Some("localhost")
    }
}

#[tauri::command]
pub(crate) async fn read_settings(
    app: AppHandle,
    locator: State<'_, Arc<Locator>>,
) -> Result<View, String> {
    let settings = read()?;
    let tray = app.state::<Tray>();
    let report = locator.report().ok();
    let schedules_paused = report
        .as_ref()
        .filter(|report| report.refused.is_none() && !report.health.migrating())
        .and_then(|_| locator.scheduler_paused().ok());
    let username = settings
        .desktop_user
        .as_ref()
        .and_then(|_| locator.desktop_username().ok());
    Ok(View {
        username,
        #[cfg(unix)]
        mcp_clients: crate::tools::mcp::clients(),
        ..view(
            &settings,
            schedules_paused,
            tray.shown,
            report.as_ref().and_then(|report| report.url.clone()),
            report.and_then(|report| report.coordinator),
            notify::notifications(),
        )
    })
}

/// Updates login immediately and leaves the current service alone.
#[tauri::command]
pub(crate) async fn save_startup(app: AppHandle, startup: Startup) -> Result<(), String> {
    let tray = app.state::<Tray>();
    let registration = tray.registration.lock().unwrap();
    let previous = read()?.startup;
    let login_changed = previous.launch_at_login != startup.launch_at_login
        || (startup.launch_at_login && previous.start_minimized != startup.start_minimized);
    if login_changed {
        if matches!(*registration, Registration::Other(_)) {
            return Err("Switch to this installation before changing login settings.".to_owned());
        }
        login::apply(startup).map_err(|err| format!("Cannot update the login item: {err}"))?;
    }
    if let Err(err) = save(|settings| settings::set_startup(settings, startup)) {
        if login_changed && let Err(restore) = login::apply(previous) {
            return Err(format!("{err} Cannot restore the login item: {restore}"));
        }
        return Err(err);
    }
    Ok(())
}

/// Pauses or resumes scheduled runs without stopping the local service.
#[tauri::command]
pub(crate) async fn set_schedules_paused(app: AppHandle, paused: bool) -> Result<(), String> {
    super::set_schedules_paused(&app, paused)
}

/// Saves port as the port of the service, which restarts to listen on it.
#[tauri::command]
pub(crate) async fn save_port(app: AppHandle, port: u16) -> Result<(), String> {
    if port == 0 {
        return Err("Choose a port from 1 to 65535.".to_owned());
    }
    save(|settings| settings::set_port(settings, port))?;
    restart()?;
    poll_now(&app);
    Ok(())
}

/// Saves whether the service runs the coordinator, and restarts it.
#[tauri::command]
pub(crate) async fn save_coordinator(app: AppHandle, enabled: bool) -> Result<(), String> {
    save(|settings| settings::set_coordinator(settings, enabled))?;
    restart()?;
    poll_now(&app);
    Ok(())
}

/// Shows the peer token in a native dialog.
#[tauri::command]
pub(crate) async fn show_peer_token(app: AppHandle) -> Result<(), String> {
    let settings = read()?;
    let token = peer_token(&settings, &Keychain)?.ok_or(
        "The coordinator has no peer token yet. Turn the coordinator on and start Dagu first.",
    )?;
    tell(
        &app,
        format!(
            "Workers on this computer send this peer token to the coordinator, \
             unless the Dagu config sets peer.token:\n\n{token}"
        ),
    );
    Ok(())
}

/// Shows the browser password in a native dialog.
#[tauri::command]
pub(crate) async fn show_browser_password(app: AppHandle) -> Result<(), String> {
    let password = Keychain
        .get(BROWSER_PASSWORD)?
        .ok_or("Dagu Desktop keeps no browser password. Set a new one.")?;
    tell(
        &app,
        format!("Browsers sign in to Dagu with this password:\n\n{password}"),
    );
    Ok(())
}

/// Sets a new browser password once the user confirms in a native dialog,
/// keeps it in the keychain, and shows it. Only a desktop user that setup
/// created has one: the app never changes the password of an account that
/// the user brought.
#[tauri::command]
pub(crate) async fn change_browser_password(app: AppHandle) -> Result<(), String> {
    let user_id = read()?
        .desktop_user
        .filter(|user| user.created)
        .map(|user| user.user_id)
        .ok_or("Dagu Desktop sets only the password of a desktop user that it created.")?;
    let message =
        "Set a new browser password?\n\nBrowsers then sign in with the new password only.";
    let buttons = MessageButtons::OkCancelCustom(CHANGE.to_owned(), CANCEL.to_owned());
    let asking = app.clone();
    window::ask(&asking, message.to_owned(), buttons, move |answer| {
        if !window::chose(&answer, CHANGE) {
            return;
        }
        let message = match set_browser_password(&app, &user_id) {
            Ok(message) | Err(message) => message,
        };
        tell(&app, message);
    });
    Ok(())
}

/// Removes Dagu Desktop once the user confirms in a native dialog: its
/// background service, its copies, and its login item. The app then quits.
/// Runs in progress keep running, and the data stays.
#[cfg_attr(not(target_os = "macos"), tauri::command)]
pub(crate) fn remove_app(app: AppHandle) -> Result<(), String> {
    if !removable() {
        return Err("Remove Dagu Desktop with the way you installed it.".to_owned());
    }
    let message = format!(
        "{REMOVE_QUESTION}\n\n\
         Dagu stops and no longer starts at login. Runs in progress keep running, \
         and your workflows and data stay.\n\n{REMOVE_ENDING}"
    );
    let buttons = MessageButtons::OkCancelCustom(REMOVE.to_owned(), CANCEL.to_owned());
    let asking = app.clone();
    window::ask(&asking, message, buttons, move |answer| {
        if !window::chose(&answer, REMOVE) {
            return;
        }
        match remove() {
            Ok(()) => app.exit(0),
            Err(err) => tell(&app, err),
        }
    });
    Ok(())
}

/// Removes what the AppImage, or on macOS the app, installed.
fn remove() -> Result<(), String> {
    #[cfg(target_os = "linux")]
    {
        let not_removed = |err: std::io::Error| format!("Cannot remove the login item: {err}");
        // The login item may start the link that removing deletes.
        let started = login::executable().map_err(not_removed)?;
        crate::service::systemd::remove()?;
        login::remove_if_starts(&started).map_err(not_removed)?;
    }
    // The login item would open the app, which registers the service again.
    #[cfg(target_os = "macos")]
    {
        crate::service::agent::remove()?;
        login::remove().map_err(|err| format!("Cannot remove the login item: {err}"))?;
    }
    Ok(())
}

/// Opens the third-party notices that the app bundles, with the app that
/// the user chose for text files.
#[tauri::command]
pub(crate) async fn show_notices() -> Result<(), String> {
    let executable = std::env::current_exe()
        .map_err(|err| format!("Cannot find the Dagu Desktop executable: {err}"))?;
    window::open(notices_of(&executable))
        .map_err(|err| format!("Cannot open the third-party notices: {err}"))
}

/// Returns the third-party notices of the app at executable: in the app
/// bundle's Resources on macOS, else beside it.
fn notices_of(executable: &Path) -> PathBuf {
    let folder = executable.parent().unwrap_or(Path::new(""));
    if cfg!(target_os = "macos") {
        // The app runs from <bundle>.app/Contents/MacOS.
        folder.with_file_name("Resources").join(NOTICES)
    } else {
        folder.join(NOTICES)
    }
}

/// Sets a new password for the desktop user, and returns what to tell the
/// user, with the password.
fn set_browser_password(app: &AppHandle, user_id: &str) -> Result<String, String> {
    let password = new_password()?;
    app.state::<Arc<Locator>>()
        .reset_password(user_id, &password)
        .map_err(|err| format!("Cannot set the browser password: {err}"))?;
    let kept = match Keychain.set(BROWSER_PASSWORD, &password) {
        Ok(()) => String::new(),
        Err(err) => format!("\n\nThe keychain could not keep it ({err}), so note it now."),
    };
    Ok(format!(
        "Browsers now sign in to Dagu with this password:\n\n{password}{kept}"
    ))
}

/// Returns a new browser password.
pub(crate) fn new_password() -> Result<String, String> {
    // Bytes from limit up would favor the first characters, so they are
    // left out.
    let limit = 256 - 256 % PASSWORD_ALPHABET.len();
    let mut password = String::with_capacity(PASSWORD_LENGTH);
    while password.len() < PASSWORD_LENGTH {
        let mut bytes = [0u8; 2 * PASSWORD_LENGTH];
        getrandom::fill(&mut bytes).map_err(|err| format!("Cannot make a password: {err}"))?;
        password.extend(
            bytes
                .iter()
                .map(|byte| usize::from(*byte))
                .filter(|byte| *byte < limit)
                .map(|byte| char::from(PASSWORD_ALPHABET[byte % PASSWORD_ALPHABET.len()]))
                .take(PASSWORD_LENGTH - password.len()),
        );
    }
    Ok(password)
}

fn read() -> Result<Settings, String> {
    let desktop =
        desktop_folder().map_err(|err| format!("Cannot find the Dagu Desktop folder: {err}"))?;
    settings::read(&settings_file(&desktop)).map_err(|err| err.to_string())
}

/// Returns what the page shows of settings, with the browser address and
/// the coordinator address that the server reports, and the notifications.
fn view(
    settings: &Settings,
    schedules_paused: Option<bool>,
    tray_available: bool,
    url: Option<String>,
    coordinator_address: Option<String>,
    notifications: Notifications,
) -> View {
    let ca_file = settings
        .data_dir()
        .map(|data| in_folder(Path::new(data), &PEER_CA_FILE))
        .filter(|ca| ca.is_file());
    View {
        startup: settings.startup,
        tray_available,
        schedules_paused,
        port: settings.port,
        url,
        coordinator: settings.coordinator.enabled,
        coordinator_address,
        ca_file,
        username: None,
        browser_password: settings
            .desktop_user
            .as_ref()
            .is_some_and(|user| user.created),
        command_line_tool: cfg!(unix),
        #[cfg(unix)]
        mcp_clients: Vec::new(),
        removable: cfg!(target_os = "linux") && removable(),
        notices: cfg!(unix),
        notifications,
    }
}

/// Reports whether the app removes what it installed: the AppImage, which
/// no package manager removes, and on macOS the background service (RFC 033
/// §Uninstall).
#[cfg(not(target_os = "linux"))]
fn removable() -> bool {
    cfg!(target_os = "macos")
}

/// Returns the peer token: the keychain's DAGU_PEER_TOKEN when the profile
/// keeps one there, else the token that the coordinator generated in the
/// data folder, or None before it did.
fn peer_token(settings: &Settings, keychain: &dyn Credentials) -> Result<Option<String>, String> {
    let kept = settings
        .profile
        .as_ref()
        .is_some_and(|profile| profile.credentials.iter().any(|name| name == PEER_TOKEN));
    if kept && let Some(token) = keychain.get(PEER_TOKEN)? {
        return Ok(Some(token));
    }
    let Some(data) = settings.data_dir() else {
        return Ok(None);
    };
    match fs::read_to_string(in_folder(Path::new(data), &PEER_TOKEN_FILE)) {
        Ok(token) => Ok(Some(token.trim().to_owned()).filter(|token| !token.is_empty())),
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(err) => Err(format!("Cannot read the peer token: {err}")),
    }
}

fn in_folder(folder: &Path, parts: &[&str]) -> PathBuf {
    parts
        .iter()
        .fold(folder.to_owned(), |path, part| path.join(part))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::notify::Permission;
    use crate::service::testing::TestDir;

    const TOKEN: &str = "token-1";

    /// Keeps TOKEN as DAGU_PEER_TOKEN.
    struct Kept;

    impl Credentials for Kept {
        fn get(&self, name: &str) -> Result<Option<String>, String> {
            Ok((name == PEER_TOKEN).then(|| TOKEN.to_owned()))
        }
    }

    fn settings(data: &Path, credentials: &str) -> Settings {
        serde_json::from_value(serde_json::json!({
            "port": 8080,
            "coordinator": {"enabled": true},
            "profile": {
                "paths": {"paths.data_dir": data},
                "credentials": [credentials]
            }
        }))
        .unwrap()
    }

    // The page gets the coordinator's address and CA file, never its token.
    #[test]
    fn view_holds_no_token() {
        let dir = TestDir::new();
        let coordinator = dir.0.join("coordinator");
        fs::create_dir(&coordinator).unwrap();
        fs::write(coordinator.join("peer-token"), "generated-1\n").unwrap();
        fs::write(coordinator.join("peer-ca.crt"), "ca").unwrap();
        let generated = settings(&dir.0, "OTHER");

        let page = serde_json::to_value(view(
            &generated,
            Some(false),
            true,
            None,
            Some("127.0.0.1:50055".to_owned()),
            Notifications {
                permission: Permission::Allowed,
                settings: Some("System Settings"),
            },
        ))
        .unwrap();

        assert_eq!(page["coordinatorAddress"], "127.0.0.1:50055");
        assert_eq!(page["schedulesPaused"], false);
        assert_eq!(page["port"], 8080);
        assert_eq!(
            page["notifications"],
            serde_json::json!({"permission": "allowed", "settings": "System Settings"})
        );
        let ca = coordinator.join("peer-ca.crt");
        assert_eq!(page["caFile"], ca.to_str().unwrap());
        assert!(!page.to_string().contains("generated-1"));
        assert_eq!(
            peer_token(&generated, &Kept).unwrap().as_deref(),
            Some("generated-1")
        );
        let kept = settings(&dir.0, PEER_TOKEN);
        assert_eq!(peer_token(&kept, &Kept).unwrap().as_deref(), Some(TOKEN));
    }
}
