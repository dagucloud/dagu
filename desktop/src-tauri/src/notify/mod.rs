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

/// What a click on a notice opens.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) enum Target {
    /// The page of the run dag_run_id of the DAG name.
    Run { name: String, dag_run_id: String },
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
        match &self.target {
            Target::Run { name, dag_run_id } => format!("{}\n{name}\n{dag_run_id}", self.kind),
            Target::Dagu => self.kind.to_owned(),
        }
    }
}

/// Returns the target of the notice with the ID id.
fn target_of(id: &str) -> Target {
    let mut parts = id.splitn(3, '\n').skip(1);
    match (parts.next(), parts.next()) {
        (Some(name), Some(dag_run_id)) => Target::Run {
            name: name.to_owned(),
            dag_run_id: dag_run_id.to_owned(),
        },
        _ => Target::Dagu,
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
    thread::spawn(move || match target {
        Target::Run { name, dag_run_id } => window::show_run(&app, &name, &dag_run_id),
        Target::Dagu => startup::open(&app),
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_id_of_a_notice_names_its_target() {
        let run = Target::Run {
            name: "etl".to_owned(),
            dag_run_id: "0193a".to_owned(),
        };
        for target in [run, Target::Dagu] {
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
