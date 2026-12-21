// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Notifications of the OS, which open what they tell of when the user
//! clicks them and offer to mute the runs they tell of or to restart with
//! the update they tell of, and the permission that the OS asks the user
//! for (RFC 033 §Everyday use, §Updates).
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
use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Manager};

use crate::i18n::{t, tf};
pub(crate) use crate::service::settings::Source;
use crate::service::settings::{DEFAULT_NAMESPACE, MutedWorkflow};
use crate::{runs, service, startup, tray, update, window};

// The pages that the text of a target names first.
const RUN_PAGE: &str = "run";
const APPROVAL_PAGE: &str = "approval";
const DAGU_PAGE: &str = "dagu";
const SETTINGS_PAGE: &str = "settings";
const UPDATE_PAGE: &str = "update";
// The verbs and kinds of the text of an action of an earlier version.
const MUTE: &str = "mute";
const UNMUTE: &str = "unmute";
const WORKFLOW: &str = "workflow";
const WORKSPACE: &str = "workspace";
/// The key of the button that restarts with the downloaded update.
const RESTART_TO_UPDATE: &str = "restartToUpdate";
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

/// What the button of a notice does. A mute acts on the runs of source in
/// the profile with the ID profile, which posted the notice. The user may
/// have switched profiles since.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize, Serialize)]
#[serde(tag = "verb", rename_all = "camelCase")]
pub(crate) enum Action {
    /// Stops the notices of the runs. label names source in the notice that
    /// tells of the mute: the display name of a namespace.
    Mute {
        profile: String,
        source: Source,
        label: String,
    },
    /// Lets the notices of the runs show again.
    Unmute { profile: String, source: Source },
    /// Restarts the app with the downloaded update.
    RestartToUpdate,
}

/// What a click on a notice or a run of the tray opens.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) enum Target {
    /// The page of the run dag_run_id of the DAG name of the namespace, at
    /// its approval with approval.
    Run {
        namespace: String,
        name: String,
        dag_run_id: String,
        approval: bool,
    },
    /// The start page of Dagu.
    Dagu,
    /// The notifications in Settings.
    Settings,
    /// The question whether to restart with the downloaded update.
    Update,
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
    /// The keys of the kinds of notices that the user turned off.
    muted: Vec<String>,
    /// The workflows of the profile whose notices the user muted.
    muted_workflows: Vec<MutedWorkflow>,
    /// The namespaces of the profile whose notices the user muted.
    muted_namespaces: Vec<String>,
    /// Whether the app tells of its updates, which only an app that checks
    /// for them does.
    updates: bool,
}

impl Action {
    /// Returns the buttons of the notice of a run of the workflow of the
    /// namespace, by its name and display name, of the profile with the ID
    /// profile.
    pub(crate) fn mutes(profile: &str, namespace: (&str, &str), workflow: &str) -> Vec<Action> {
        let (namespace, display_name) = namespace;
        let mute = |source, label: &str| Action::Mute {
            profile: profile.to_owned(),
            source,
            label: label.to_owned(),
        };
        vec![
            mute(
                Source::Workflow {
                    namespace: namespace.to_owned(),
                    name: workflow.to_owned(),
                },
                workflow,
            ),
            mute(
                Source::Namespace {
                    name: namespace.to_owned(),
                },
                display_name,
            ),
        ]
    }

    /// Returns every list of buttons that a notice has, with no profile and
    /// sources of no name, for an OS that learns them before it shows a
    /// notice.
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    pub(crate) fn lists() -> [Vec<Action>; 3] {
        let none = Source::Namespace {
            name: String::new(),
        };
        [
            Action::mutes("", ("", ""), ""),
            muted_notice("", &none, "").actions,
            vec![Action::RestartToUpdate],
        ]
    }

    /// Returns the key of the button of the action, which is the same for
    /// every source of one kind. A notice has one button of each key.
    pub(crate) fn button(&self) -> &'static str {
        match self {
            Action::Mute {
                source: Source::Workflow { .. },
                ..
            } => "muteWorkflow",
            Action::Mute {
                source: Source::Namespace { .. },
                ..
            } => "muteNamespace",
            Action::Unmute { .. } => "unmute",
            Action::RestartToUpdate => RESTART_TO_UPDATE,
        }
    }

    /// Returns the label of the button of the action.
    pub(crate) fn label(&self) -> &'static str {
        match self {
            Action::Mute {
                source: Source::Workflow { .. },
                ..
            } => t("notify.muteWorkflow"),
            Action::Mute {
                source: Source::Namespace { .. },
                ..
            } => t("notify.muteNamespace"),
            Action::Unmute { .. } => t("notify.unmute"),
            Action::RestartToUpdate => t("notify.restartToUpdate"),
        }
    }

    /// Returns the text that names the action, which read reads.
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    pub(crate) fn text(&self) -> String {
        serde_json::to_string(self).expect("an action is made of strings")
    }

    /// Returns the action that text names, or None when it names none.
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    pub(crate) fn read(text: &str) -> Option<Action> {
        serde_json::from_str(text)
            .ok()
            .or_else(|| Action::read_earlier(text))
    }

    /// Returns the action that the text of an earlier version names: its
    /// verb, profile, kind, and name, each on a line. A workflow then was
    /// one of the default namespace, and a workspace is the namespace that
    /// migration made of it.
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    fn read_earlier(text: &str) -> Option<Action> {
        let mut parts = text.splitn(4, '\n');
        let (verb, profile, kind, name) = (
            parts.next()?,
            parts.next()?.to_owned(),
            parts.next()?,
            parts.next()?.to_owned(),
        );
        let source = match kind {
            WORKFLOW => Source::Workflow {
                namespace: DEFAULT_NAMESPACE.to_owned(),
                name: name.clone(),
            },
            WORKSPACE => Source::Namespace { name: name.clone() },
            _ => return None,
        };
        match verb {
            MUTE => Some(Action::Mute {
                profile,
                source,
                label: name,
            }),
            UNMUTE => Some(Action::Unmute { profile, source }),
            _ => None,
        }
    }
}

impl Target {
    /// Returns the text that names the target, which read reads.
    pub(crate) fn text(&self) -> String {
        match self {
            Target::Run {
                namespace,
                name,
                dag_run_id,
                approval,
            } => {
                let page = if *approval { APPROVAL_PAGE } else { RUN_PAGE };
                format!("{page}\n{namespace}\n{name}\n{dag_run_id}")
            }
            Target::Dagu => DAGU_PAGE.to_owned(),
            Target::Settings => SETTINGS_PAGE.to_owned(),
            Target::Update => UPDATE_PAGE.to_owned(),
        }
    }

    /// Returns the target that text names, or None when it names none. A
    /// run that an earlier version named without its namespace is one of the
    /// default namespace.
    pub(crate) fn read(text: &str) -> Option<Target> {
        let parts: Vec<&str> = text.splitn(4, '\n').collect();
        let run = |page: &str, namespace: &str, name: &str, dag_run_id: &str| Target::Run {
            namespace: namespace.to_owned(),
            name: name.to_owned(),
            dag_run_id: dag_run_id.to_owned(),
            approval: page == APPROVAL_PAGE,
        };
        match parts[..] {
            [
                page @ (RUN_PAGE | APPROVAL_PAGE),
                namespace,
                name,
                dag_run_id,
            ] => Some(run(page, namespace, name, dag_run_id)),
            [page @ (RUN_PAGE | APPROVAL_PAGE), name, dag_run_id] => {
                Some(run(page, DEFAULT_NAMESPACE, name, dag_run_id))
            }
            [DAGU_PAGE] => Some(Target::Dagu),
            [SETTINGS_PAGE] => Some(Target::Settings),
            [UPDATE_PAGE] => Some(Target::Update),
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
        muted_namespaces: notifications.muted_namespaces,
        updates: update::notifies(),
    })
}

/// Turns the notices of the kind with key on or off: those of a status of
/// runs, or of updates.
#[tauri::command]
pub(crate) async fn set_notified(key: String, on: bool) -> Result<(), String> {
    let known =
        key == update::NOTICE_KIND || runs::TOLD_STATUSES.iter().any(|(_, told)| *told == key);
    if !known {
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
    save_muted(None, &source, muted)
}

/// Mutes or unmutes the notices of the runs of source in the profile with
/// the ID profile, or in the running profile without one.
fn save_muted(profile: Option<&str>, source: &Source, muted: bool) -> Result<(), String> {
    service::settings::update(&settings_file()?, |settings| {
        service::settings::set_muted(settings, profile, source, muted);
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

/// Reports whether the notices of kind are on: Settings did not turn them
/// off, or the settings cannot be read.
pub(crate) fn notified(kind: &str) -> bool {
    !read_settings().is_ok_and(|settings| {
        settings
            .notifications
            .muted
            .iter()
            .any(|muted| muted == kind)
    })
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
    let (profile, source, label) = match action {
        Action::Mute {
            profile,
            source,
            label,
        } => (profile, source, Some(label)),
        Action::Unmute { profile, source } => (profile, source, None),
        Action::RestartToUpdate => return update::update_now(app),
    };
    let app = app.clone();
    thread::spawn(move || {
        if let Err(err) = save_muted(Some(&profile), &source, label.is_some()) {
            let message = tf("notify.cannotSaveMute", &[("err", &err)]);
            window::ask(&app, message, MessageButtons::Ok, |_| {});
            return;
        }
        refresh_panels(&app);
        if let Some(label) = label {
            post(&muted_notice(&profile, &source, &label));
        }
    });
}

/// Returns the notice that tells that the notices of the runs of source,
/// which label names, in the profile with the ID profile are muted. A click
/// opens Settings, and its button unmutes them at once.
fn muted_notice(profile: &str, source: &Source, label: &str) -> Notice {
    let key = match source {
        Source::Workflow { .. } => "notice.mutedWorkflow",
        Source::Namespace { .. } => "notice.mutedNamespace",
    };
    let title = tf(key, &[("name", &label)]);
    Notice {
        kind: MUTED,
        title,
        body: t("notice.mutedBody").to_owned(),
        target: Target::Settings,
        actions: vec![Action::Unmute {
            profile: profile.to_owned(),
            source: source.clone(),
        }],
    }
}

/// Shows target in the window of Dagu, and waits until it does.
pub(crate) fn show(app: &AppHandle, target: &Target) {
    match target {
        Target::Run {
            namespace,
            name,
            dag_run_id,
            approval,
        } => window::show_run(app, namespace, name, dag_run_id, *approval),
        Target::Dagu => startup::open(app),
        Target::Settings => tray::settings::open_notifications(app),
        Target::Update => update::ask_to_restart(app),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    // A target reads back from its text, and a run that an earlier version
    // named without its namespace is one of the default namespace.
    #[test]
    fn the_text_of_a_target_reads_back() {
        let run = |namespace: &str, approval| Target::Run {
            namespace: namespace.to_owned(),
            name: "etl".to_owned(),
            dag_run_id: "0193a".to_owned(),
            approval,
        };
        for target in [
            run("ops", false),
            run("ops", true),
            Target::Dagu,
            Target::Settings,
            Target::Update,
        ] {
            assert_eq!(Target::read(&target.text()), Some(target));
        }
        assert_eq!(
            Target::read("approval\netl\n0193a"),
            Some(run(DEFAULT_NAMESPACE, true))
        );
        assert_eq!(Target::read("open"), None);
    }

    // An action reads back from its text. Those of an earlier version, whose
    // notices the OS may still show, act on the default namespace's workflow
    // and on the namespace that migration made of a workspace.
    #[test]
    fn the_text_of_an_action_reads_back() {
        let mut actions = Action::mutes("0b1c", ("ops", "Ops\nTeam"), "etl");
        let ops = Source::Namespace {
            name: "ops".to_owned(),
        };
        actions.extend(muted_notice("0b1c", &ops, "Ops\nTeam").actions);
        actions.push(Action::RestartToUpdate);
        for action in actions {
            assert_eq!(Action::read(&action.text()), Some(action));
        }
        assert_eq!(
            Action::read("mute\n0b1c\nworkflow\netl"),
            Some(Action::Mute {
                profile: "0b1c".to_owned(),
                source: Source::Workflow {
                    namespace: DEFAULT_NAMESPACE.to_owned(),
                    name: "etl".to_owned(),
                },
                label: "etl".to_owned(),
            })
        );
        assert_eq!(
            Action::read("unmute\n0b1c\nworkspace\nops"),
            Some(Action::Unmute {
                profile: "0b1c".to_owned(),
                source: ops,
            })
        );
        assert_eq!(Action::read("mute\n0b1c\nview\nops"), None);
    }
}
