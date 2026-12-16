// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Switching the profile that Dagu Desktop runs, from Settings or, while
//! the separate profile runs, from the menu (RFC 033 §Everyday use): to the
//! profile of the user's login shell, or to the separate profile of the
//! Desktop folder. The switch checks the profile as the first start does,
//! and goes back to the profile before when Dagu does not start with the
//! new one. Settings also shows the profile and its files from here.
//!
//! ```text
//! report the profile ------- the one that runs ---> says so
//!   |
//!   v  eligibility, then the startup decision
//!   not eligible, or another Dagu serves it ------> says why
//!   |
//!   v  the user confirms, told of the shell credentials to keep, signs of
//!   |  another Dagu, and MCP clients whose keys may stay with the profile
//!   |  before
//! hand the sign-in over, record the profile, close the welcome panel of
//! the profile before, keep the credentials and restart Dagu
//!   |
//!   v  Dagu answers on the local socket?
//!   no:  record the profile before again, restart Dagu, say why
//!   yes: bind the desktop user, show Dagu at its start page, and the
//!        welcome panel when the shell has settings to tell of
//! ```

use std::collections::BTreeMap;
use std::path::Path;
use std::sync::{Arc, Mutex, PoisonError};

use rfd::MessageButtons;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tauri::{AppHandle, Manager};

use super::decision::{self, Decision};
use super::import::{self, DAGS_DIR, Report, Verdict};
use super::welcome::{self, Welcome};
use super::{CANCEL, setup};
use crate::i18n::{t, tf};
use crate::notify;
use crate::service::{self, Command, settings};
use crate::tray;
use crate::window::{self, Locator};

const SWITCH: &str = "switch.button";
/// The eligibility reason of a profile with an administrator who signs in
/// with a password, as whom the app binds the desktop user (Spec 110).
const PASSWORD_ADMIN: &str = "password-admin";

/// Orders the switches of this process, and the credentials that the
/// welcome panel keeps, which are of one profile.
static SWITCHING: Mutex<()> = Mutex::new(());

/// The profile that the user switches to.
#[derive(Clone, Copy, Debug, Deserialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum Target {
    /// The profile of the user's login shell.
    Shell,
    /// The separate profile of the Desktop folder.
    Separate,
}

/// How a switch ended, unless it failed.
enum Switched {
    /// The user cancelled it.
    Cancelled,
    /// Dagu Desktop already runs the profile.
    Already,
    /// Dagu runs the profile.
    Now,
    /// Dagu runs the profile once its background service starts.
    OnceStarted,
}

/// A file or folder of the profile that Settings shows.
#[derive(Clone, Copy, Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) enum ProfilePath {
    ConfigFile,
    DagsDir,
    DataDir,
}

/// What Settings shows of the profile that Dagu Desktop runs.
#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct ProfileView {
    /// Whether it is the separate profile of the Desktop folder.
    separate: bool,
    config_file: Option<String>,
    dags_dir: Option<String>,
    data_dir: Option<String>,
}

/// Returns what Settings shows of the profile that settings records, or
/// None without one.
pub(crate) fn view(settings: &settings::Settings) -> Option<ProfileView> {
    let profile = settings.profile.as_ref()?;
    let desktop = service::desktop_folder().ok()?;
    Some(ProfileView {
        separate: import::is_separate(&desktop, &profile.paths),
        config_file: profile.config_file.clone(),
        dags_dir: profile.paths.get(DAGS_DIR).cloned(),
        data_dir: settings.data_dir().map(str::to_owned),
    })
}

/// Reports whether settings record the separate profile as the one that
/// Dagu Desktop runs.
pub(crate) fn runs_separate(settings: &settings::Settings) -> bool {
    view(settings).is_some_and(|view| view.separate)
}

/// Switches Dagu Desktop to the profile target once the user confirms, and
/// returns what to tell the user: nothing when the user cancels.
#[tauri::command]
pub(crate) async fn switch_profile(app: AppHandle, target: Target) -> Result<String, String> {
    // The switch waits for dialogs and for Dagu to start.
    let switched = tauri::async_runtime::spawn_blocking(move || switch(&app, target))
        .await
        .map_err(|err| err.to_string())??;
    Ok(match switched {
        Switched::Cancelled => String::new(),
        Switched::Already => t("switch.already").to_owned(),
        Switched::Now => t(match target {
            Target::Shell => "switch.nowShell",
            Target::Separate => "switch.nowSeparate",
        })
        .to_owned(),
        Switched::OnceStarted => t("switch.onceStarted").to_owned(),
    })
}

/// Switches Dagu Desktop to the profile of the user's login shell once the
/// user confirms, as the menu offers while the separate profile runs, and
/// shows Dagu after the switch. It returns what else to tell the user.
pub(crate) fn use_shell_profile(app: &AppHandle) -> Result<Option<String>, String> {
    let switched = switch(app, Target::Shell);
    // An open Settings panel shows the profile that runs now.
    notify::refresh_panels(app);
    Ok(match switched? {
        Switched::Cancelled => None,
        Switched::Already => Some(t("switch.already").to_owned()),
        Switched::Now => {
            super::open(app);
            None
        }
        Switched::OnceStarted => Some(t("switch.onceStarted").to_owned()),
    })
}

/// Shows path, of the profile that Dagu Desktop runs, in the file manager.
#[tauri::command]
pub(crate) async fn show_profile_path(path: ProfilePath) -> Result<(), String> {
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    let settings =
        settings::read(&service::settings_file(&desktop)).map_err(|err| err.to_string())?;
    let view = view(&settings).ok_or(t("socket.noProfile"))?;
    let shown = match path {
        ProfilePath::ConfigFile => view.config_file,
        ProfilePath::DagsDir => view.dags_dir,
        ProfilePath::DataDir => view.data_dir,
    }
    .ok_or(t("socket.noProfile"))?;
    window::reveal(Path::new(&shown))
        .map_err(|err| tf("settings.cannotShow", &[("path", &shown), ("err", &err)]))
}

fn switch(app: &AppHandle, target: Target) -> Result<Switched, String> {
    let _switching = SWITCHING.lock().unwrap_or_else(PoisonError::into_inner);
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    let recorded =
        settings::read(&service::settings_file(&desktop)).map_err(|err| err.to_string())?;
    let running = recorded
        .profile
        .as_ref()
        .and_then(|profile| profile.id.clone())
        .filter(|id| import::is_profile_id(id))
        .ok_or(t("socket.noProfile"))?;
    let report = match target {
        Target::Shell => import::login_profile()?,
        Target::Separate => import::separate_profile(&desktop)?,
    };
    if report.profile_id == running {
        return Ok(Switched::Already);
    }
    if report.eligibility.verdict == Verdict::None {
        return Err(tf(
            "switch.notEligible",
            &[("message", &report.eligibility.message)],
        ));
    }
    let signs = other_dagu(&desktop, &report, target)?;
    // A binding that the profile kept spares the administrator's sign-in.
    let admin_signs_in = report.eligibility.reason == PASSWORD_ADMIN
        && !recorded.keeps_desktop_user(&report.profile_id);
    let message = confirmation(target, &report, admin_signs_in, &signs, &mcp_clients());
    let buttons = MessageButtons::OkCancelCustom(t(SWITCH).to_owned(), t(CANCEL).to_owned());
    if !window::chose(&super::ask(app, message, buttons), t(SWITCH)) {
        return Ok(Switched::Cancelled);
    }

    let locator = Arc::clone(&app.state::<Arc<Locator>>());
    let previous = setup::change_profile(&locator, &report.profile_id, || {
        import::record(&desktop, &report)
    })?;
    welcome::close(app);
    match take_on(
        app,
        &locator,
        &report.profile_id,
        report.credential_values.clone(),
    ) {
        Ok(true) => {}
        Ok(false) => {
            // The host that keeps them does not run yet.
            open_welcome(app, &desktop, report, None);
            return Ok(Switched::OnceStarted);
        }
        Err(why) => {
            let back = previous
                .ok_or_else(|| t("socket.noProfile").to_owned())
                .and_then(|previous| go_back(app, &desktop, &locator, previous, &running));
            return Err(match back {
                Ok(()) => tf("switch.wentBack", &[("err", &why)]),
                Err(err) => tf("switch.cannotGoBack", &[("err", &why), ("back", &err)]),
            });
        }
    }
    let username = super::bind_desktop_user(app, &desktop, &locator);
    super::show_dagu(app, &locator, false);
    tray::poll_now(app);
    open_welcome(app, &desktop, report, username);
    Ok(Switched::Now)
}

/// Runs task, which needs the desktop profile to stay the one it finds,
/// once no start or switch changes the profile, and keeps them waiting
/// until it ends.
pub(crate) fn between_switches<T>(task: impl FnOnce() -> T) -> T {
    let _switching = SWITCHING.lock().unwrap_or_else(PoisonError::into_inner);
    task()
}

/// Returns the signs of another Dagu that may use the profile of report,
/// or fails when another Dagu serves it.
fn other_dagu(desktop: &Path, report: &Report, target: Target) -> Result<Vec<String>, String> {
    // A locator of its own leaves the window with the profile that runs.
    let locator = Locator::open();
    locator.set_profile(&report.profile_id);
    // The services that installers set up use other folders than the
    // separate profile.
    let definitions = matches!(target, Target::Shell);
    let decision = decision::decide(
        &desktop.join("run"),
        &report.profile_id,
        &report.paths,
        definitions,
        &locator,
    )
    .map_err(|err| tf("startup.cannotCheckOther", &[("err", &err)]))?;
    match decision {
        Decision::Run => Ok(Vec::new()),
        Decision::Ask(signs) => Ok(signs),
        Decision::Browser { url, .. } => Err(tf("switch.servedAt", &[("url", &url)])),
        Decision::Open => Err(t("switch.served").to_owned()),
    }
}

/// Returns the question that confirms the switch to the profile of report,
/// with how Dagu Desktop signs in to it, the shell credentials that the
/// keychain then keeps, the signs of another Dagu that may use the profile,
/// and the MCP clients that may use a key of the profile that runs.
/// admin_signs_in tells that the user signs in once as an administrator.
fn confirmation(
    target: Target,
    report: &Report,
    admin_signs_in: bool,
    signs: &[String],
    clients: &[&str],
) -> String {
    let folder = |setting: &str| report.paths.get(setting).map_or("", String::as_str);
    let question = match target {
        Target::Shell => "switch.confirmShell",
        Target::Separate => "switch.confirmSeparate",
    };
    let mut parts = vec![tf(
        question,
        &[
            ("dags", &folder(DAGS_DIR)),
            ("data", &folder(import::DATA_DIR)),
        ],
    )];
    if admin_signs_in {
        parts.push(t("switch.adminSignIn").to_owned());
    }
    // Only the browser shows a profile that the window cannot sign in to.
    if report.eligibility.verdict == Verdict::Browser {
        parts.push(format!("{}.", report.eligibility.message));
    }
    if !report.credential_values.is_empty() {
        let names: Vec<&str> = report
            .credential_values
            .keys()
            .map(String::as_str)
            .collect();
        parts.push(tf("switch.credentials", &[("names", &names.join(", "))]));
    }
    if !signs.is_empty() {
        let signs: String = signs.iter().map(|sign| format!("\n- {sign}")).collect();
        parts.push(tf(
            "switch.otherDagu",
            &[("signs", &signs), ("button", &t(SWITCH))],
        ));
    }
    if !clients.is_empty() {
        parts.push(tf("switch.mcpClients", &[("clients", &clients.join(", "))]));
    }
    parts.join("\n\n")
}

/// Returns the MCP clients that Settings set up, with a key of the profile
/// that ran then.
#[cfg(unix)]
fn mcp_clients() -> Vec<&'static str> {
    crate::tools::mcp::set_up_clients()
}

/// Returns no MCP client: the app sets up none on Windows.
#[cfg(windows)]
fn mcp_clients() -> Vec<&'static str> {
    Vec::new()
}

/// Has Dagu run the profile `profile`, by profile ID, which locator finds
/// and the settings file records: the window shows the profile's start
/// page, the host keeps credentials for it, and Dagu restarts, also when
/// Quit stopped it, until it answers on the local socket. It returns false
/// when the background service does not run, which then starts with the
/// profile, or why Dagu did not start in time.
fn take_on(
    app: &AppHandle,
    locator: &Locator,
    profile: &str,
    credentials: BTreeMap<String, String>,
) -> Result<bool, String> {
    // The window shows the splash page until Dagu answers.
    window::open_start_page(app);
    tray::poll_now(app);
    tray::start_after_quit()?;
    let restarted = tray::restart_by(|| {
        if credentials.is_empty() {
            service::send(Command::Restart)
        } else {
            service::keep(profile, credentials)
        }
    })?;
    if restarted.is_none() {
        return Ok(false);
    }
    // The wait for the socket has no limit, since Dagu may migrate the
    // profile's data first.
    if setup::ready(locator) {
        return Ok(true);
    }
    let status = service::send(Command::Status)?;
    Err(status
        .message
        .or(status.socket_error)
        .unwrap_or_else(|| t("switch.notReady").to_owned()))
}

/// Records previous, the profile `running` that ran before the switch, as
/// the desktop profile again with its sign-in, and has Dagu run it.
fn go_back(
    app: &AppHandle,
    desktop: &Path,
    locator: &Locator,
    previous: Value,
    running: &str,
) -> Result<(), String> {
    setup::change_profile(locator, running, || {
        settings::update(&service::settings_file(desktop), |settings| {
            settings::set_profile(settings, previous);
            true
        })
        .map_err(|err| err.to_string())
    })?;
    if take_on(app, locator, running, BTreeMap::new())? {
        super::bind_desktop_user(app, desktop, locator);
        super::show_dagu(app, locator, false);
    }
    tray::poll_now(app);
    Ok(())
}

/// Opens the welcome panel, which keeps the shell credentials that the
/// profile of report needs and lists the shell settings it leaves out,
/// when there are any.
fn open_welcome(app: &AppHandle, desktop: &Path, report: Report, username: Option<String>) {
    // The credentials that the profile kept when it last ran stay kept.
    let kept = settings::read(&service::settings_file(desktop))
        .ok()
        .and_then(|settings| settings.profile)
        .map(|profile| profile.credentials)
        .unwrap_or_default();
    let credentials: BTreeMap<String, String> = report
        .credential_values
        .into_iter()
        .filter(|(name, _)| !kept.contains(name))
        .collect();
    if credentials.is_empty() && report.unsupported.is_empty() {
        return;
    }
    welcome::open(
        app,
        Welcome {
            browser_password: super::kept_browser_password(&report.profile_id),
            profile: report.profile_id,
            username,
            credentials,
            unsupported: report.unsupported,
        },
    );
}

#[cfg(test)]
mod tests {
    use super::*;

    const SECRET: &str = "secret-value-1";

    // The question names the folders of the profile and the shell
    // credentials that the keychain keeps, never their values, and tells
    // of the administrator's sign-in, the signs of another Dagu, and the
    // MCP clients to set up again.
    #[test]
    fn confirmation_tells_what_the_switch_changes() {
        let report: Report = serde_json::from_value(serde_json::json!({
            "profileId": "0".repeat(64),
            "configFile": "/home/alice/.dagu/config.yaml",
            "paths": {
                "paths.dags_dir": "/home/alice/.dagu/dags",
                "paths.data_dir": "/home/alice/.dagu_data"
            },
            "eligibility": {"verdict": "window"}
        }))
        .unwrap();

        let question = confirmation(Target::Shell, &report, false, &[], &[]);
        let mut report = report;
        report.credential_values = BTreeMap::from([
            ("DAGU_AUTH_TOKEN_SECRET".to_owned(), SECRET.to_owned()),
            ("DAGU_ENCRYPTION_KEY".to_owned(), SECRET.to_owned()),
        ]);
        let warned = confirmation(
            Target::Shell,
            &report,
            true,
            &["A Dagu server of this profile runs as process 7".to_owned()],
            &["Cursor", "VS Code"],
        );

        assert!(question.contains("/home/alice/.dagu/dags"));
        assert!(question.contains("/home/alice/.dagu_data"));
        assert!(warned.starts_with(&question));
        assert!(warned.contains(t("switch.adminSignIn")));
        assert!(!question.contains(t("switch.adminSignIn")));
        assert!(warned.contains("DAGU_AUTH_TOKEN_SECRET, DAGU_ENCRYPTION_KEY"));
        assert!(!warned.contains(SECRET));
        assert!(warned.contains("\n- A Dagu server of this profile runs as process 7"));
        assert!(warned.contains("Cursor, VS Code"));
    }
}
