// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Notifications of the OS, which open what they tell of when the user
//! clicks them, and the permission that the OS asks the user for (RFC 033
//! §Everyday use).
//!
//! ```text
//! post(notice) --> macOS: UNUserNotificationCenter --+
//!                  Windows: toast -------------------+--> click --> open(target)
//!                  Linux: org.freedesktop.Notifications
//! ```
//!
//! The welcome panel and Settings offer to allow the notifications. Where
//! the user was never asked, as after an update, the first notice asks.

#[cfg_attr(target_os = "macos", path = "macos.rs")]
#[cfg_attr(target_os = "linux", path = "linux.rs")]
#[cfg_attr(windows, path = "windows.rs")]
mod os;

use std::thread;

use serde::Serialize;
use tauri::{AppHandle, Manager};

use crate::{startup, window};

// The pages that the text of a target names first.
const RUN_PAGE: &str = "run";
const APPROVAL_PAGE: &str = "approval";
const DAGU_PAGE: &str = "dagu";

/// The windows of the app's panels, which show the permission.
const PANELS: &[&str] = &["welcome", "settings"];
/// What the user does once the OS asks to allow the notifications.
const ASKED: &str = "Choose Allow in the notification that just appeared.";

/// A notification, which opens target when the user clicks it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct Notice {
    /// What the notice tells of target, such as that it failed. A notice
    /// replaces the earlier one of the same kind about the same target.
    pub(crate) kind: &'static str,
    pub(crate) title: String,
    pub(crate) body: String,
    pub(crate) target: Target,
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
}

/// Whether the OS shows the notifications of the app.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) enum Permission {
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
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Notifications {
    pub(crate) permission: Permission,
    /// The name of the OS settings that turn them on and off, where they
    /// have any.
    pub(crate) settings: Option<&'static str>,
}

impl Notice {
    /// Returns the ID of the notice, from which target can be read again,
    /// also by a later start of the app.
    fn id(&self) -> String {
        format!("{}\n{}", self.kind, self.target.text())
    }
}

/// Returns the target of the notice with the ID id.
fn target_of(id: &str) -> Target {
    id.split_once('\n')
        .and_then(|(_, target)| Target::read(target))
        .unwrap_or(Target::Dagu)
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

/// Returns what the panels show of the notifications.
pub(crate) fn notifications() -> Notifications {
    Notifications {
        permission: os::permission(),
        settings: os::SETTINGS,
    }
}

/// Asks the user to allow the notifications, or opens the OS settings of
/// the app's notifications once the user was asked, and returns what the
/// user does next. The panels show the answer when the user gives it.
#[tauri::command]
pub(crate) async fn set_up_notifications(app: AppHandle) -> Result<String, String> {
    match os::permission() {
        Permission::NotAsked => {
            os::request(move |_| refresh_panels(&app));
            Ok(ASKED.to_owned())
        }
        Permission::Allowed | Permission::Denied => {
            let settings = os::SETTINGS.ok_or("Your desktop has no notification settings.")?;
            os::open_settings().map_err(|err| format!("Cannot open {settings}: {err}"))?;
            Ok(String::new())
        }
        Permission::Unavailable => {
            Err("This computer does not show notifications from Dagu Desktop.".to_owned())
        }
    }
}

/// Has the open panels read their view again.
fn refresh_panels(app: &AppHandle) {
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

/// Shows target in the window of Dagu, and waits until it does.
pub(crate) fn show(app: &AppHandle, target: &Target) {
    match target {
        Target::Run {
            name,
            dag_run_id,
            approval,
        } => window::show_run(app, name, dag_run_id, *approval),
        Target::Dagu => startup::open(app),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_id_of_a_notice_names_its_target() {
        let run = |approval| Target::Run {
            name: "etl".to_owned(),
            dag_run_id: "0193a".to_owned(),
            approval,
        };
        for target in [run(false), run(true), Target::Dagu] {
            let notice = Notice {
                kind: "failed",
                title: String::new(),
                body: String::new(),
                target: target.clone(),
            };
            assert_eq!(target_of(&notice.id()), target);
        }
    }
}
