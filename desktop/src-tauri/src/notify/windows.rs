// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Notifications on Windows, as toasts of the app's ID, which the installer
//! gives the app's Start menu shortcut. Windows shows them unless the user
//! or a policy turned them off.

use std::collections::VecDeque;
use std::io;
use std::sync::{Mutex, OnceLock};

use tauri::AppHandle;
use windows::Data::Xml::Dom::XmlDocument;
use windows::Foundation::TypedEventHandler;
use windows::UI::Notifications::{
    NotificationSetting, ToastNotification, ToastNotificationManager, ToastNotifier,
};
use windows_core::{HSTRING, IInspectable};

use super::{Notice, Permission};
use crate::window;

/// The key of the name of the OS settings that turn the notifications of
/// the app on and off.
pub(super) const SETTINGS: Option<&'static str> = Some("notify.settingsWindows");
const SETTINGS_URL: &str = "ms-settings:notifications";
/// The most toasts that the app holds. A toast tells its click only while
/// the app holds it.
const MAX_TOASTS: usize = 20;

/// The toasts of the app.
struct Toasts {
    app: AppHandle,
    /// The app's ID, which names its toasts.
    app_id: HSTRING,
    /// The shown toasts, oldest first.
    shown: Mutex<VecDeque<ToastNotification>>,
}

static TOASTS: OnceLock<Toasts> = OnceLock::new();

pub(super) fn setup(app: &AppHandle) {
    let _ = TOASTS.set(Toasts {
        app: app.clone(),
        app_id: HSTRING::from(&app.config().identifier),
        shown: Mutex::default(),
    });
}

pub(super) fn post(notice: &Notice) {
    let Some(toasts) = TOASTS.get() else {
        return;
    };
    if let Err(err) = show(toasts, notice) {
        eprintln!("Dagu Desktop: cannot show a notification: {err}");
    }
}

pub(super) fn permission() -> Permission {
    let setting = TOASTS
        .get()
        .ok_or_else(windows_core::Error::empty)
        .and_then(notifier)
        .and_then(|notifier| notifier.Setting());
    match setting {
        Ok(NotificationSetting::Enabled) => Permission::Allowed,
        Ok(
            NotificationSetting::DisabledForApplication
            | NotificationSetting::DisabledForUser
            | NotificationSetting::DisabledByGroupPolicy,
        ) => Permission::Denied,
        Ok(_) | Err(_) => Permission::Unavailable,
    }
}

/// Calls answered at once: Windows asks nothing.
pub(super) fn request(answered: impl FnOnce(bool) + Send + 'static) {
    answered(permission() == Permission::Allowed);
}

pub(super) fn open_settings() -> io::Result<()> {
    window::open(SETTINGS_URL)
}

fn notifier(toasts: &Toasts) -> windows_core::Result<ToastNotifier> {
    ToastNotificationManager::CreateToastNotifierWithId(&toasts.app_id)
}

/// Shows notice as a toast, which opens its target when clicked.
fn show(toasts: &Toasts, notice: &Notice) -> windows_core::Result<()> {
    let content = XmlDocument::new()?;
    content.LoadXml(&HSTRING::from(format!(
        "<toast><visual><binding template=\"ToastGeneric\">\
         <text>{}</text><text>{}</text>\
         </binding></visual></toast>",
        escape(&notice.title),
        escape(&notice.body)
    )))?;
    let toast = ToastNotification::CreateToastNotification(&content)?;
    let (app, target) = (toasts.app.clone(), notice.target.clone());
    toast.Activated(&TypedEventHandler::<ToastNotification, IInspectable>::new(
        move |_, _| {
            super::open(&app, target.clone());
            Ok(())
        },
    ))?;
    notifier(toasts)?.Show(&toast)?;
    let mut shown = toasts.shown.lock().unwrap();
    if shown.len() == MAX_TOASTS {
        shown.pop_front();
    }
    shown.push_back(toast);
    Ok(())
}

/// Escapes text for the content of an XML element.
fn escape(text: &str) -> String {
    text.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
}
