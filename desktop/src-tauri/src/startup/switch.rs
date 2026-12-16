// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Switching the profile that Dagu Desktop runs, from Settings (RFC 033
//! §Everyday use): to the profile of the user's login shell, or to the
//! separate profile of the Desktop folder. The switch checks the profile
//! as the first start does, and goes back to the profile before when Dagu
//! does not start with the new one.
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
use crate::service::credentials::Keychain;
use crate::service::{self, Command, settings};
use crate::tray;
use crate::window::{self, Locator};

const SWITCH: &str = "switch.button";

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

/// Switches Dagu Desktop to the profile target once the user confirms, and
/// returns what to tell the user: nothing when the user cancels.
#[tauri::command]
pub(crate) async fn switch_profile(app: AppHandle, target: Target) -> Result<String, String> {
    // The switch waits for dialogs and for Dagu to start.
    tauri::async_runtime::spawn_blocking(move || switch(&app, target))
        .await
        .map_err(|err| err.to_string())?
}

fn switch(app: &AppHandle, target: Target) -> Result<String, String> {
    let _switching = SWITCHING.lock().unwrap_or_else(PoisonError::into_inner);
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    let running = settings::read(&service::settings_file(&desktop))
        .map_err(|err| err.to_string())?
        .profile
        .and_then(|profile| profile.id)
        .filter(|id| import::is_profile_id(id))
        .ok_or(t("socket.noProfile"))?;
    let report = match target {
        Target::Shell => import::login_profile()?,
        Target::Separate => import::separate_profile(&desktop)?,
    };
    if report.profile_id == running {
        return Ok(t("switch.already").to_owned());
    }
    if report.eligibility.verdict == Verdict::None {
        return Err(tf(
            "switch.notEligible",
            &[("message", &report.eligibility.message)],
        ));
    }
    let signs = other_dagu(&desktop, &report, target)?;
    let message = confirmation(target, &report, &signs, &mcp_clients());
    let buttons = MessageButtons::OkCancelCustom(t(SWITCH).to_owned(), t(CANCEL).to_owned());
    if !window::chose(&super::ask(app, message, buttons), t(SWITCH)) {
        return Ok(String::new());
    }

    let locator = Arc::clone(&app.state::<Arc<Locator>>());
    let previous = setup::change_profile(
        &locator,
        &Keychain,
        Some(&running),
        &report.profile_id,
        || import::record(&desktop, &report),
    )?;
    welcome::close(app);
    match take_on(app, &locator, report.credential_values.clone()) {
        Ok(true) => {}
        Ok(false) => {
            // The host that keeps them does not run yet.
            open_welcome(app, &desktop, report, None);
            return Ok(t("switch.onceStarted").to_owned());
        }
        Err(why) => {
            let back = previous
                .ok_or_else(|| t("socket.noProfile").to_owned())
                .and_then(|previous| go_back(app, &desktop, &locator, previous, &report, &running));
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
    Ok(t(match target {
        Target::Shell => "switch.nowShell",
        Target::Separate => "switch.nowSeparate",
    })
    .to_owned())
}

/// Runs keep, which keeps credentials of the profile that runs, while no
/// switch changes the profile.
pub(super) fn between_switches<T>(keep: impl FnOnce() -> T) -> T {
    let _switching = SWITCHING.lock().unwrap_or_else(PoisonError::into_inner);
    keep()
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
/// with the shell credentials that the keychain then keeps, the signs of
/// another Dagu that may use the profile, and the MCP clients that may use
/// a key of the profile that runs.
fn confirmation(target: Target, report: &Report, signs: &[String], clients: &[&str]) -> String {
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

/// Has Dagu run the profile that locator finds, which the settings file
/// records: the window shows the profile's start page, the host keeps
/// credentials for it, and Dagu restarts, also when Quit stopped it, until
/// it answers on the local socket. It returns false when the background
/// service does not run, which then starts with the profile, or why Dagu
/// did not start.
fn take_on(
    app: &AppHandle,
    locator: &Locator,
    credentials: BTreeMap<String, String>,
) -> Result<bool, String> {
    // The window shows the splash page until Dagu answers.
    window::open_start_page(app);
    tray::poll_now(app);
    tray::start_after_quit()?;
    let restarted = if credentials.is_empty() {
        service::send(Command::Restart)
    } else {
        service::keep(credentials)
    };
    match restarted {
        Err(err) if err == service::NOT_RUNNING => return Ok(false),
        sent => sent?,
    };
    if setup::ready(locator) {
        return Ok(true);
    }
    let status = service::send(Command::Status)?;
    Err(status
        .message
        .or(status.socket_error)
        .unwrap_or_else(|| t("switch.notReady").to_owned()))
}

/// Records previous, the profile before the switch to the one of report,
/// as the desktop profile again with its sign-in, and has Dagu run it.
fn go_back(
    app: &AppHandle,
    desktop: &Path,
    locator: &Locator,
    previous: Value,
    report: &Report,
    running: &str,
) -> Result<(), String> {
    setup::change_profile(
        locator,
        &Keychain,
        Some(&report.profile_id),
        running,
        || {
            settings::update(&service::settings_file(desktop), |settings| {
                settings::set_profile(settings, previous);
                true
            })
            .map_err(|err| err.to_string())
        },
    )?;
    if take_on(app, locator, BTreeMap::new())? {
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
            profile: report.profile_id,
            username,
            browser_password: super::kept_browser_password(),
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
    // of the signs of another Dagu and of the MCP clients to set up again.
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

        let question = confirmation(Target::Shell, &report, &[], &[]);
        let mut report = report;
        report.credential_values = BTreeMap::from([
            ("DAGU_AUTH_TOKEN_SECRET".to_owned(), SECRET.to_owned()),
            ("DAGU_ENCRYPTION_KEY".to_owned(), SECRET.to_owned()),
        ]);
        let warned = confirmation(
            Target::Shell,
            &report,
            &["A Dagu server of this profile runs as process 7".to_owned()],
            &["Cursor", "VS Code"],
        );

        assert!(question.contains("/home/alice/.dagu/dags"));
        assert!(question.contains("/home/alice/.dagu_data"));
        assert!(warned.starts_with(&question));
        assert!(warned.contains("DAGU_AUTH_TOKEN_SECRET, DAGU_ENCRYPTION_KEY"));
        assert!(!warned.contains(SECRET));
        assert!(warned.contains("\n- A Dagu server of this profile runs as process 7"));
        assert!(warned.contains("Cursor, VS Code"));
    }
}
