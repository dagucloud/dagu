// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The Settings window, a page of the app, and the commands that only it
//! may call (`capabilities/settings.json`). The page reads and saves the
//! settings of the service, switches its profile, installs the command line
//! tool, sets up MCP clients, and opens the third-party notices. The peer
//! token and the browser password never reach it, and show only in native
//! dialogs when the user asks; API keys go only to the MCP client's
//! settings.

use std::fs;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use rfd::MessageButtons;
use serde::Serialize;
use tauri::{AppHandle, Manager, State, Url, WebviewUrl, WebviewWindowBuilder};

use super::{Tray, login, poll_now, restart, save, tell};
use crate::i18n::{t, tf};
use crate::service::credentials::{self, Credentials, Keychain, Store};
use crate::service::settings::{self, Settings, Startup};
#[cfg(target_os = "linux")]
use crate::service::systemd::removable;
use crate::service::{Registration, desktop_folder, settings_file};
use crate::startup::switch::{self, ProfileView};
use crate::window::{self, Locator};

const LABEL: &str = "settings";
const PAGE: &str = "settings.html";
/// The fragment of the page that shows its notifications.
const NOTIFICATIONS: &str = "notifications";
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
/// The key of the end of the question that removes the app, which says
/// how the user finishes.
const REMOVE_ENDING: &str = if cfg!(target_os = "macos") {
    "settings.removeEndingMac"
} else {
    "settings.removeEndingAppImage"
};
/// The third-party notices that the bundles carry
/// (`packaging/notices/generate.sh`).
const NOTICES: &str = "THIRD-PARTY-NOTICES.txt";

/// What the page shows. It holds no credential.
#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct View {
    /// The profile that Dagu Desktop runs.
    profile: Option<ProfileView>,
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
    /// Whether the window opens links to other sites without asking.
    open_links_without_asking: bool,
    /// Whether the page offers Remove Dagu Desktop.
    removable: bool,
    /// Whether the app bundles the third-party notices, as on macOS and
    /// Linux.
    notices: bool,
}

/// Shows the Settings window, and opens it when it is not open.
pub(super) fn open(app: &AppHandle) {
    open_panel(app, LABEL, PAGE, t("settings.title"), SIZE);
}

/// Shows the notifications in the Settings window, and opens it when it is
/// not open.
pub(crate) fn open_notifications(app: &AppHandle) {
    match app.get_webview_window(LABEL) {
        Some(window) => {
            open(app);
            let _ = window.eval("window.dispatchEvent(new Event('dagu:notifications'))");
        }
        None => open_panel(
            app,
            LABEL,
            &format!("{PAGE}#{NOTIFICATIONS}"),
            t("settings.title"),
            SIZE,
        ),
    }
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
        t("shortcuts.title"),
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
        profile: switch::view(&settings),
        username,
        #[cfg(unix)]
        mcp_clients: crate::tools::mcp::clients(),
        ..view(
            &settings,
            schedules_paused,
            tray.shown,
            report.as_ref().and_then(|report| report.url.clone()),
            report.and_then(|report| report.coordinator),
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
            return Err(t("settings.switchFirst").to_owned());
        }
        login::apply(startup).map_err(|err| tf("settings.cannotUpdateLogin", &[("err", &err)]))?;
    }
    if let Err(err) = save(|settings| settings::set_startup(settings, startup)) {
        if login_changed && let Err(restore) = login::apply(previous) {
            return Err(tf(
                "settings.cannotRestoreLogin",
                &[("err", &err), ("restore", &restore)],
            ));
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
        return Err(t("settings.portRange").to_owned());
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

/// Saves whether the window opens links to other sites without asking.
#[tauri::command]
pub(crate) async fn save_open_links_without_asking(enabled: bool) -> Result<(), String> {
    save(|settings| settings::set_open_links_without_asking(settings, enabled))
}

/// Shows the peer token in a native dialog.
#[tauri::command]
pub(crate) async fn show_peer_token(app: AppHandle) -> Result<(), String> {
    let settings = read()?;
    let token = peer_token(&settings, &Keychain)?.ok_or(t("settings.noPeerToken"))?;
    tell(&app, tf("settings.peerToken", &[("token", &token)]));
    Ok(())
}

/// Shows the browser password in a native dialog.
#[tauri::command]
pub(crate) async fn show_browser_password(app: AppHandle) -> Result<(), String> {
    let profile = app.state::<Arc<Locator>>().profile_id();
    let password = profile
        .map(|profile| Keychain.get(&credentials::browser_password(&profile)))
        .transpose()?
        .flatten()
        .ok_or(t("settings.noBrowserPassword"))?;
    tell(
        &app,
        tf("settings.browserPassword", &[("password", &password)]),
    );
    Ok(())
}

/// Sets a new browser password once the user confirms in a native dialog,
/// keeps it in the keychain, and shows it. Only a desktop user that setup
/// created has one: the app never changes the password of an account that
/// the user brought.
#[tauri::command]
pub(crate) async fn change_browser_password(app: AppHandle) -> Result<(), String> {
    let settings = read()?;
    let profile = settings.profile.and_then(|profile| profile.id);
    let (profile, user_id) = settings
        .desktop_user
        .filter(|user| user.created)
        .zip(profile)
        .map(|(user, profile)| (profile, user.user_id))
        .ok_or(t("settings.notOwnPassword"))?;
    let message = t("settings.newPasswordQuestion");
    let buttons = MessageButtons::OkCancelCustom(
        t("settings.setNewPassword").to_owned(),
        t("dialog.cancel").to_owned(),
    );
    let asking = app.clone();
    window::ask(&asking, message.to_owned(), buttons, move |answer| {
        if !window::chose(&answer, t("settings.setNewPassword")) {
            return;
        }
        // The reset goes to the profile that the check finds.
        let set = switch::between_switches(|| set_browser_password(&app, &profile, &user_id));
        let message = match set {
            Ok(message) | Err(message) => message,
        };
        tell(&app, message);
    });
    Ok(())
}

/// Removes Dagu Desktop once the user confirms in a native dialog: its
/// background service, its copies, and its login item. The app then quits.
/// Runs in progress keep running, and the data stays.
#[tauri::command]
pub(crate) fn remove_app(app: AppHandle) -> Result<(), String> {
    if !removable() {
        return Err(t("settings.removeElsewhere").to_owned());
    }
    let message = format!("{}\n\n{}", t("settings.removeQuestion"), t(REMOVE_ENDING));
    let buttons = MessageButtons::OkCancelCustom(
        t("settings.removeAndQuit").to_owned(),
        t("dialog.cancel").to_owned(),
    );
    let asking = app.clone();
    window::ask(&asking, message, buttons, move |answer| {
        if !window::chose(&answer, t("settings.removeAndQuit")) {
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
        let not_removed = |err: std::io::Error| tf("settings.cannotRemoveLogin", &[("err", &err)]);
        // The login item may start the link that removing deletes.
        let started = login::executable().map_err(not_removed)?;
        crate::service::systemd::remove()?;
        login::remove_if_starts(&started).map_err(not_removed)?;
    }
    // The login item would open the app, which registers the service again.
    #[cfg(target_os = "macos")]
    {
        crate::service::agent::remove()?;
        login::remove().map_err(|err| tf("settings.cannotRemoveLogin", &[("err", &err)]))?;
    }
    Ok(())
}

/// Opens the panel of the keyboard shortcuts of the window.
#[tauri::command]
pub(crate) async fn show_shortcuts(app: AppHandle) {
    open_shortcuts(&app);
}

/// Opens the third-party notices that the app bundles, with the app that
/// the user chose for text files.
#[tauri::command]
pub(crate) async fn show_notices() -> Result<(), String> {
    let executable =
        std::env::current_exe().map_err(|err| tf("settings.noExecutable", &[("err", &err)]))?;
    window::open(notices_of(&executable))
        .map_err(|err| tf("settings.cannotOpenNotices", &[("err", &err)]))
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

/// Sets a new password for the desktop user of the profile `profile`, by
/// profile ID, while it is the desktop profile, and returns what to tell
/// the user, with the password.
fn set_browser_password(app: &AppHandle, profile: &str, user_id: &str) -> Result<String, String> {
    let locator = app.state::<Arc<Locator>>();
    if locator.profile_id().as_deref() != Some(profile) {
        return Err(t("switch.otherProfile").to_owned());
    }
    let password = new_password()?;
    locator
        .reset_password(user_id, &password)
        .map_err(|err| tf("settings.cannotSetPassword", &[("err", &err)]))?;
    let kept = match Keychain.set(&credentials::browser_password(profile), &password) {
        Ok(()) => String::new(),
        Err(err) => format!("\n\n{}", tf("settings.keychainFailed", &[("err", &err)])),
    };
    Ok(format!(
        "{}{kept}",
        tf("settings.newBrowserPassword", &[("password", &password)])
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
        getrandom::fill(&mut bytes)
            .map_err(|err| tf("settings.cannotMakePassword", &[("err", &err)]))?;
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
    let desktop = desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    settings::read(&settings_file(&desktop)).map_err(|err| err.to_string())
}

/// Returns what the page shows of settings, with the browser address and
/// the coordinator address that the server reports.
fn view(
    settings: &Settings,
    schedules_paused: Option<bool>,
    tray_available: bool,
    url: Option<String>,
    coordinator_address: Option<String>,
) -> View {
    let ca_file = settings
        .data_dir()
        .map(|data| in_folder(Path::new(data), &PEER_CA_FILE))
        .filter(|ca| ca.is_file());
    View {
        profile: None,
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
        open_links_without_asking: settings.open_links_without_asking,
        removable: removable(),
        notices: cfg!(unix),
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
        Err(err) => Err(tf("settings.cannotReadPeerToken", &[("err", &err)])),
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
        ))
        .unwrap();

        assert_eq!(page["coordinatorAddress"], "127.0.0.1:50055");
        assert_eq!(page["schedulesPaused"], false);
        assert_eq!(page["port"], 8080);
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
