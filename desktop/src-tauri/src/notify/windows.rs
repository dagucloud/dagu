// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Notifications on Windows, as toasts of the app's ID, which the installer
//! gives the app's Start menu shortcut and the app registers with its name
//! and icon. Windows shows them unless the user or a policy turned them off.

use std::collections::VecDeque;
use std::ffi::OsStr;
use std::fs;
use std::io;
use std::os::windows::ffi::OsStrExt;
use std::sync::{Mutex, OnceLock};

use tauri::AppHandle;
use windows::Data::Xml::Dom::XmlDocument;
use windows::Foundation::TypedEventHandler;
use windows::UI::Notifications::{
    NotificationSetting, ToastActivatedEventArgs, ToastNotification, ToastNotificationManager,
    ToastNotifier,
};
use windows_core::{HSTRING, IInspectable, Interface};
use windows_sys::Win32::Foundation::ERROR_SUCCESS;
use windows_sys::Win32::System::Registry::{HKEY_CURRENT_USER, REG_SZ, RegSetKeyValueW};

use super::{Notice, Permission};
use crate::{service, window};

/// The key of the name of the OS settings that turn the notifications of
/// the app on and off.
pub(super) const SETTINGS: Option<&'static str> = Some("notify.settingsWindows");
const SETTINGS_URL: &str = "ms-settings:notifications";
/// The most toasts that the app holds. A toast tells its click only while
/// the app holds it.
const MAX_TOASTS: usize = 20;
/// The key under which Windows reads the name and icon of an app's ID.
const APP_ID_KEY: &str = r"Software\Classes\AppUserModelId";
/// The icon of the toasts, which the app keeps in the Desktop folder.
const ICON_FILE: &str = "notification-icon.png";
const ICON: &[u8] = include_bytes!("../../icons/128x128.png");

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
    if let Err(err) = register(app) {
        eprintln!("Dagu Desktop: cannot register the app for notifications: {err}");
    }
    let _ = TOASTS.set(Toasts {
        app: app.clone(),
        app_id: HSTRING::from(&app.config().identifier),
        shown: Mutex::default(),
    });
}

/// Registers the app's ID with the name and icon that its toasts show, so
/// that Windows knows the app even without its Start menu shortcut. The
/// uninstaller removes both (packaging/windows/hooks.nsh).
fn register(app: &AppHandle) -> io::Result<()> {
    let icon = service::desktop_folder()?.join(ICON_FILE);
    if fs::read(&icon).ok().as_deref() != Some(ICON) {
        fs::write(&icon, ICON)?;
    }
    let config = app.config();
    let key = format!(r"{APP_ID_KEY}\{}", config.identifier);
    let name = config.product_name.as_deref().unwrap_or(&config.identifier);
    set_string(&key, "DisplayName", OsStr::new(name))?;
    set_string(&key, "IconUri", icon.as_os_str())
}

/// Sets the string value name of the key under HKEY_CURRENT_USER to value.
fn set_string(key: &str, name: &str, value: &OsStr) -> io::Result<()> {
    let (key, name, value) = (wide(OsStr::new(key)), wide(OsStr::new(name)), wide(value));
    let size = u32::try_from(value.len() * size_of::<u16>()).map_err(io::Error::other)?;
    // SAFETY: key, name and value are NUL-terminated, and size counts the
    // bytes of value.
    let code = unsafe {
        RegSetKeyValueW(
            HKEY_CURRENT_USER,
            key.as_ptr(),
            name.as_ptr(),
            REG_SZ,
            value.as_ptr().cast(),
            size,
        )
    };
    if code == ERROR_SUCCESS {
        Ok(())
    } else {
        Err(io::Error::from_raw_os_error(code as i32))
    }
}

fn wide(text: &OsStr) -> Vec<u16> {
    text.encode_wide().chain([0]).collect()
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
        // Windows records the setting of an app only once the app has shown
        // a toast, and fails the query until then. It shows toasts unless
        // the user or a policy turned them off.
        Ok(NotificationSetting::Enabled) | Err(_) => Permission::Allowed,
        Ok(_) => Permission::Denied,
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

/// Shows notice as a toast, which opens its target when clicked, and does
/// the action of a button when the user chooses it.
fn show(toasts: &Toasts, notice: &Notice) -> windows_core::Result<()> {
    let content = XmlDocument::new()?;
    content.LoadXml(&HSTRING::from(xml(notice)))?;
    let toast = ToastNotification::CreateToastNotification(&content)?;
    let (app, target, actions) = (
        toasts.app.clone(),
        notice.target.clone(),
        notice.actions.clone(),
    );
    toast.Activated(&TypedEventHandler::<ToastNotification, IInspectable>::new(
        move |_, args| {
            // A click on the toast has no arguments, and a button has the
            // key of its action.
            let button = args
                .ok()
                .and_then(|args| args.cast::<ToastActivatedEventArgs>())
                .and_then(|args| args.Arguments())
                .map(|arguments| arguments.to_string())
                .unwrap_or_default();
            match actions.iter().find(|action| action.button() == button) {
                Some(action) => super::act(&app, action.clone()),
                None => super::open(&app, target.clone()),
            }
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

/// Returns the content of the toast of notice, with a button for each of
/// its actions.
fn xml(notice: &Notice) -> String {
    let buttons: String = notice
        .actions
        .iter()
        .map(|action| {
            format!(
                "<action content=\"{}\" arguments=\"{}\"/>",
                escape(action.label()),
                action.button()
            )
        })
        .collect();
    let actions = if buttons.is_empty() {
        String::new()
    } else {
        format!("<actions>{buttons}</actions>")
    };
    format!(
        "<toast><visual><binding template=\"ToastGeneric\">\
         <text>{}</text><text>{}</text>\
         </binding></visual>{actions}</toast>",
        escape(&notice.title),
        escape(&notice.body)
    )
}

/// Escapes text for the content of an XML element or the value of an
/// attribute.
fn escape(text: &str) -> String {
    text.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
        .replace('"', "&quot;")
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::notify::{Action, Source, Target};

    // The toast of a notice has a button for each of its actions, also when
    // its text holds markup.
    #[test]
    fn a_toast_has_a_button_for_each_action() {
        let notice = Notice {
            kind: "failed",
            title: "<etl> & \"co\" failed".to_owned(),
            body: String::new(),
            target: Target::Dagu,
            actions: vec![
                Action::Mute(Source::Workflow("etl".to_owned())),
                Action::Mute(Source::Workspace("ops".to_owned())),
            ],
        };
        let content = XmlDocument::new().unwrap();
        content.LoadXml(&HSTRING::from(xml(&notice))).unwrap();
        let buttons = content
            .GetElementsByTagName(&HSTRING::from("action"))
            .unwrap();
        assert_eq!(buttons.Length().unwrap(), 2);
    }
}
