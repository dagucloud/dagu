// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Notifications of the OS, which open what they tell of when the user
//! clicks them and offer to mute the runs they tell of, and the permission
//! that the OS asks the user for (RFC 033 §Everyday use).
//!
//! ```text
//!                 +--> macOS: UNUserNotificationCenter ---+--> click --> open(target)
//! post(notice) ---+--> Windows: toast --------------------+
//!                 +--> Linux: org.freedesktop.Notifications --> button --> act(action)
//! ```
//!
//! The welcome panel and Settings offer to allow the notifications. Where
//! the user was never asked, as after an update, the first notice asks.

#[cfg_attr(target_os = "macos", path = "macos.rs")]
#[cfg_attr(target_os = "linux", path = "linux.rs")]
#[cfg_attr(windows, path = "windows.rs")]
mod os;

use std::thread;

use rfd::MessageButtons;
use serde::Serialize;
use tauri::{AppHandle, Manager};

use crate::i18n::{t, tf};
pub(crate) use crate::service::settings::Source;
use crate::{runs, service, startup, tray, window};

// The pages that the text of a target names first.
const RUN_PAGE: &str = "run";
const APPROVAL_PAGE: &str = "approval";
const DAGU_PAGE: &str = "dagu";
const SETTINGS_PAGE: &str = "settings";
// What the text of an action names first, and then its source.
const MUTE: &str = "mute";
const UNMUTE: &str = "unmute";
const WORKFLOW: &str = "workflow";
const WORKSPACE: &str = "workspace";
/// The kind of the notice that tells that a mute took effect.
const MUTED: &str = "muted";

/// The windows of the app's panels, which show the permission.
const PANELS: &[&str] = &["welcome", "settings"];

/// A notification, which opens target when the user clicks it, and does
/// one of actions when the user chooses its button.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct Notice {
    /// What the notice tells of target, such as that it failed.
    pub(crate) kind: &'static str,
    pub(crate) title: String,
    pub(crate) body: String,
    pub(crate) target: Target,
    /// The buttons of the notice, in order.
    pub(crate) actions: Vec<Action>,
}

/// What the button of a notice does.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) enum Action {
    /// Stops the notices of the runs of the source.
    Mute(Source),
    /// Lets the notices of the runs of the source show again.
    Unmute(Source),
}

/// What a click on a notice or a run of the tray opens.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) enum Target {
    /// The page of the run dag_run_id of the DAG name, at its approval
    /// with approval.
    Run {
        name: String,
        dag_run_id: String,
        approval: bool,
    },
    /// The start page of Dagu.
    Dagu,
    /// The notifications in Settings.
    Settings,
}

/// Whether the OS shows the notifications of the app. Only macOS asks the
/// user, and Linux has no permission at all.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
enum Permission {
    /// The OS has not asked the user yet.
    NotAsked,
    Allowed,
    /// The user or a policy turned them off, which only the OS settings
    /// undo.
    Denied,
    /// The OS cannot show them, as on a desktop without a notification
    /// server, or for a macOS app that is not a bundle.
    Unavailable,
}

/// What the panels show of the notifications.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Notifications {
    permission: Permission,
    /// The name of the OS settings that turn them on and off, where they
    /// have any.
    settings: Option<&'static str>,
    /// The keys of the statuses whose notices the user turned off.
    muted: Vec<String>,
    /// The workflows of the profile whose notices the user muted.
    muted_workflows: Vec<String>,
    /// The workspaces of the profile whose notices the user muted.
    muted_workspaces: Vec<String>,
}

impl Action {
    /// Returns the buttons of the notice of a run of the workflow, in the
    /// workspace when it has one.
    pub(crate) fn mutes(workflow: &str, workspace: Option<&str>) -> Vec<Action> {
        let mut actions = vec![Action::Mute(Source::Workflow(workflow.to_owned()))];
        actions.extend(
            workspace.map(|workspace| Action::Mute(Source::Workspace(workspace.to_owned()))),
        );
        actions
    }

    /// Returns every list of buttons that a notice has, with sources of no
    /// name, for an OS that learns them before it shows a notice.
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    pub(crate) fn lists() -> [Vec<Action>; 3] {
        [
            Action::mutes("", None),
            Action::mutes("", Some("")),
            muted_notice(&Source::Workflow(String::new())).actions,
        ]
    }

    /// Returns the key of the button of the action, which is the same for
    /// every source of one kind. A notice has one button of each key.
    pub(crate) fn button(&self) -> &'static str {
        match self {
            Action::Mute(Source::Workflow(_)) => "muteWorkflow",
            Action::Mute(Source::Workspace(_)) => "muteWorkspace",
            Action::Unmute(_) => "unmute",
        }
    }

    /// Returns the label of the button of the action.
    pub(crate) fn label(&self) -> &'static str {
        match self {
            Action::Mute(Source::Workflow(_)) => t("notify.muteWorkflow"),
            Action::Mute(Source::Workspace(_)) => t("notify.muteWorkspace"),
            Action::Unmute(_) => t("notify.unmute"),
        }
    }

    /// Returns the text that names the action, which read reads.
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    pub(crate) fn text(&self) -> String {
        let (verb, source) = match self {
            Action::Mute(source) => (MUTE, source),
            Action::Unmute(source) => (UNMUTE, source),
        };
        match source {
            Source::Workflow(name) => format!("{verb}\n{WORKFLOW}\n{name}"),
            Source::Workspace(name) => format!("{verb}\n{WORKSPACE}\n{name}"),
        }
    }

    /// Returns the action that text names, or None when it names none.
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    pub(crate) fn read(text: &str) -> Option<Action> {
        let mut parts = text.splitn(3, '\n');
        let (verb, kind, name) = (parts.next()?, parts.next()?, parts.next()?.to_owned());
        let source = match kind {
            WORKFLOW => Source::Workflow(name),
            WORKSPACE => Source::Workspace(name),
            _ => return None,
        };
        match verb {
            MUTE => Some(Action::Mute(source)),
            UNMUTE => Some(Action::Unmute(source)),
            _ => None,
        }
    }
}

impl Target {
    /// Returns the text that names the target, which read reads.
    pub(crate) fn text(&self) -> String {
        match self {
            Target::Run {
                name,
                dag_run_id,
                approval,
            } => {
                let page = if *approval { APPROVAL_PAGE } else { RUN_PAGE };
                format!("{page}\n{name}\n{dag_run_id}")
            }
            Target::Dagu => DAGU_PAGE.to_owned(),
            Target::Settings => SETTINGS_PAGE.to_owned(),
        }
    }

    /// Returns the target that text names, or None when it names none.
    pub(crate) fn read(text: &str) -> Option<Target> {
        let mut parts = text.splitn(3, '\n');
        match (parts.next()?, parts.next(), parts.next()) {
            (page @ (RUN_PAGE | APPROVAL_PAGE), Some(name), Some(dag_run_id)) => {
                Some(Target::Run {
                    name: name.to_owned(),
                    dag_run_id: dag_run_id.to_owned(),
                    approval: page == APPROVAL_PAGE,
                })
            }
            (DAGU_PAGE, None, None) => Some(Target::Dagu),
            (SETTINGS_PAGE, None, None) => Some(Target::Settings),
            _ => None,
        }
    }
}

/// Prepares notifications and the handling of their clicks.
pub(crate) fn setup(app: &AppHandle) {
    os::setup(app);
}

/// Shows notice. Where the user was never asked, it asks first, and shows
/// notice once the user allows notifications.
pub(crate) fn post(notice: &Notice) {
    os::post(notice);
}

/// Returns what the panels show of the notifications. The panels read it
/// apart from their own view, which the OS's answer does not hold up.
#[tauri::command]
pub(crate) async fn read_notifications() -> Result<Notifications, String> {
    let notifications = read_settings()?.notifications;
    Ok(Notifications {
        permission: os::permission(),
        settings: os::SETTINGS.map(t),
        muted: notifications.muted,
        muted_workflows: notifications.muted_workflows,
        muted_workspaces: notifications.muted_workspaces,
    })
}

/// Turns the notices of the status with key on or off.
#[tauri::command]
pub(crate) async fn set_notified(key: String, on: bool) -> Result<(), String> {
    if !runs::TOLD_STATUSES.iter().any(|(_, told)| *told == key) {
        return Err(tf("notify.unknownStatus", &[("key", &key)]));
    }
    service::settings::update(&settings_file()?, |settings| {
        service::settings::set_notified(settings, &key, on);
        true
    })
    .map_err(|err| err.to_string())
}

/// Mutes or unmutes the notices of the runs of source.
#[tauri::command]
pub(crate) async fn set_muted(source: Source, muted: bool) -> Result<(), String> {
    save_muted(&source, muted)
}

fn save_muted(source: &Source, muted: bool) -> Result<(), String> {
    service::settings::update(&settings_file()?, |settings| {
        service::settings::set_muted(settings, source, muted);
        true
    })
    .map_err(|err| err.to_string())
}

fn settings_file() -> Result<std::path::PathBuf, String> {
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    Ok(service::settings_file(&desktop))
}

fn read_settings() -> Result<service::settings::Settings, String> {
    service::settings::read(&settings_file()?).map_err(|err| err.to_string())
}

/// Asks the user to allow the notifications, or opens the OS settings of
/// the app's notifications once the user was asked, and returns what the
/// user does next. The panels show the answer when the user gives it.
#[tauri::command]
pub(crate) async fn set_up_notifications(app: AppHandle) -> Result<String, String> {
    match os::permission() {
        Permission::NotAsked => {
            os::request(move |_| refresh_panels(&app));
            Ok(t("notify.asked").to_owned())
        }
        Permission::Allowed | Permission::Denied => {
            let settings = os::SETTINGS.map(t).ok_or(t("notify.noSettings"))?;
            os::open_settings().map_err(|err| {
                tf(
                    "notify.cannotOpenSettings",
                    &[("settings", &settings), ("err", &err)],
                )
            })?;
            Ok(String::new())
        }
        Permission::Unavailable => Err(t("notify.unavailable").to_owned()),
    }
}

/// Has the open panels read their view again.
pub(crate) fn refresh_panels(app: &AppHandle) {
    for label in PANELS {
        if let Some(panel) = app.get_webview_window(label) {
            let _ = panel.eval("window.dispatchEvent(new Event('dagu:refresh'))");
        }
    }
}

/// Opens target, as a click on a notice asks.
fn open(app: &AppHandle, target: Target) {
    let app = app.clone();
    // Opening waits for the server and a window.
    thread::spawn(move || show(&app, &target));
}

/// Does action, as the button of a notice asks. A mute tells that it took
/// effect, with a notice that offers to undo it; a failure shows a dialog,
/// as no window may be open.
fn act(app: &AppHandle, action: Action) {
    let app = app.clone();
    thread::spawn(move || {
        let (source, muted) = match &action {
            Action::Mute(source) => (source, true),
            Action::Unmute(source) => (source, false),
        };
        if let Err(err) = save_muted(source, muted) {
            let message = tf("notify.cannotSaveMute", &[("err", &err)]);
            window::ask(&app, message, MessageButtons::Ok, |_| {});
            return;
        }
        refresh_panels(&app);
        if muted {
            post(&muted_notice(source));
        }
    });
}

/// Returns the notice that tells that the notices of the runs of source
/// are muted, which opens them in Settings and offers to unmute them.
fn muted_notice(source: &Source) -> Notice {
    let title = match source {
        Source::Workflow(name) => tf("notice.mutedWorkflow", &[("name", name)]),
        Source::Workspace(name) => tf("notice.mutedWorkspace", &[("name", name)]),
    };
    Notice {
        kind: MUTED,
        title,
        body: t("notice.mutedBody").to_owned(),
        target: Target::Settings,
        actions: vec![Action::Unmute(source.clone())],
    }
}

/// Shows target in the window of Dagu, and waits until it does.
pub(crate) fn show(app: &AppHandle, target: &Target) {
    match target {
        Target::Run {
            name,
            dag_run_id,
            approval,
        } => window::show_run(app, name, dag_run_id, *approval),
        Target::Dagu => startup::open(app),
        Target::Settings => tray::settings::open_notifications(app),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_text_of_a_target_reads_back() {
        let run = |approval| Target::Run {
            name: "etl".to_owned(),
            dag_run_id: "0193a".to_owned(),
            approval,
        };
        for target in [run(false), run(true), Target::Dagu, Target::Settings] {
            assert_eq!(Target::read(&target.text()), Some(target));
        }
        assert_eq!(Target::read("open"), None);
    }

    #[test]
    fn the_text_of_an_action_reads_back() {
        for action in [
            Action::Mute(Source::Workflow("etl".to_owned())),
            Action::Mute(Source::Workspace("ops".to_owned())),
            Action::Unmute(Source::Workflow("etl".to_owned())),
        ] {
            assert_eq!(Action::read(&action.text()), Some(action));
        }
        assert_eq!(Action::read("mute\nproject\nops"), None);
    }
}
