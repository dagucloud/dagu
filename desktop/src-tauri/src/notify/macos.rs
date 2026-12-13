// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Notifications on macOS, through the user notification center. The
//! center serves only an app bundle: a bare binary, such as a development
//! build, has no notifications.

use std::io;
use std::ptr::NonNull;
use std::sync::mpsc;
use std::sync::{Mutex, OnceLock};
use std::time::Duration;

use block2::{DynBlock, RcBlock};
use objc2::rc::Retained;
use objc2::runtime::{Bool, NSObject, NSObjectProtocol, ProtocolObject};
use objc2::{AllocAnyThread, DefinedClass, define_class, msg_send};
use objc2_foundation::{NSBundle, NSError, NSString};
use objc2_user_notifications::{
    UNAuthorizationOptions, UNAuthorizationStatus, UNMutableNotificationContent, UNNotification,
    UNNotificationPresentationOptions, UNNotificationRequest, UNNotificationResponse,
    UNNotificationSettings, UNNotificationSound, UNUserNotificationCenter,
    UNUserNotificationCenterDelegate,
};
use tauri::AppHandle;

use super::{Notice, Permission, Target};
use crate::window;

/// The key of the name of the OS settings that turn the notifications of
/// the app on and off.
pub(super) const SETTINGS: Option<&'static str> = Some("notify.settingsMac");
/// The pane of System Settings with the notifications of an app, whose
/// bundle identifier follows.
const SETTINGS_PANE: &str =
    "x-apple.systempreferences:com.apple.Notifications-Settings.extension?id=";
/// How long the center may take to tell the permission.
const ANSWER_TIMEOUT: Duration = Duration::from_secs(5);

/// The bundle identifier of the app, or None for a bare binary.
static BUNDLE_ID: OnceLock<Option<String>> = OnceLock::new();

define_class!(
    // SAFETY: NSObject has no subclassing requirements, and Delegate
    // implements no Drop.
    #[unsafe(super(NSObject))]
    #[name = "DaguDesktopNotificationDelegate"]
    #[ivars = AppHandle]
    struct Delegate;

    unsafe impl NSObjectProtocol for Delegate {}

    unsafe impl UNUserNotificationCenterDelegate for Delegate {
        // Notices show also while the app is in front.
        #[unsafe(method(userNotificationCenter:willPresentNotification:withCompletionHandler:))]
        fn will_present(
            &self,
            _center: &UNUserNotificationCenter,
            _notification: &UNNotification,
            completion: &DynBlock<dyn Fn(UNNotificationPresentationOptions)>,
        ) {
            completion.call((UNNotificationPresentationOptions::Banner
                | UNNotificationPresentationOptions::List
                | UNNotificationPresentationOptions::Sound,));
        }

        #[unsafe(method(userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:))]
        fn did_receive(
            &self,
            _center: &UNUserNotificationCenter,
            response: &UNNotificationResponse,
            completion: &DynBlock<dyn Fn()>,
        ) {
            let id = response.notification().request().identifier().to_string();
            super::open(self.ivars(), target_of(&id));
            completion.call(());
        }
    }
);

pub(super) fn setup(app: &AppHandle) {
    let bundled = BUNDLE_ID
        .get_or_init(|| {
            NSBundle::mainBundle()
                .bundleIdentifier()
                .map(|id| id.to_string())
        })
        .is_some();
    if !bundled {
        return;
    }
    let delegate = Delegate::alloc().set_ivars(app.clone());
    // SAFETY: init of NSObject takes no arguments.
    let delegate: Retained<Delegate> = unsafe { msg_send![super(delegate), init] };
    UNUserNotificationCenter::currentNotificationCenter()
        .setDelegate(Some(ProtocolObject::from_ref(&*delegate)));
    // The center does not retain its delegate, which must live until the
    // app exits, also to take the click that launched the app.
    std::mem::forget(delegate);
}

pub(super) fn post(notice: &Notice) {
    match permission() {
        Permission::Allowed => add(notice),
        Permission::NotAsked => {
            let notice = notice.clone();
            request(move |allowed| {
                if allowed {
                    add(&notice);
                }
            });
        }
        Permission::Denied | Permission::Unavailable => {}
    }
}

pub(super) fn permission() -> Permission {
    if bundle_id().is_none() {
        return Permission::Unavailable;
    }
    let (sender, status) = mpsc::channel();
    let read = RcBlock::new(move |settings: NonNull<UNNotificationSettings>| {
        // SAFETY: the center passes valid settings.
        let _ = sender.send(unsafe { settings.as_ref() }.authorizationStatus());
    });
    UNUserNotificationCenter::currentNotificationCenter()
        .getNotificationSettingsWithCompletionHandler(&read);
    match status.recv_timeout(ANSWER_TIMEOUT) {
        Ok(UNAuthorizationStatus::NotDetermined) => Permission::NotAsked,
        Ok(UNAuthorizationStatus::Denied) => Permission::Denied,
        Ok(_) => Permission::Allowed,
        Err(_) => Permission::Unavailable,
    }
}

/// Asks the user to allow alerts and sounds, and calls answered with
/// whether the user allowed them once the user answers.
pub(super) fn request(answered: impl FnOnce(bool) + Send + 'static) {
    if bundle_id().is_none() {
        answered(false);
        return;
    }
    let answered = Mutex::new(Some(answered));
    let done = RcBlock::new(move |allowed: Bool, error: *mut NSError| {
        // SAFETY: the center passes a valid error or null.
        if let Some(error) = unsafe { error.as_ref() } {
            eprintln!("Dagu Desktop: cannot ask to allow notifications: {error}");
        }
        if let Some(answered) = answered.lock().unwrap().take() {
            answered(allowed.as_bool());
        }
    });
    UNUserNotificationCenter::currentNotificationCenter()
        .requestAuthorizationWithOptions_completionHandler(
            UNAuthorizationOptions::Alert | UNAuthorizationOptions::Sound,
            &done,
        );
}

/// Opens the notifications of the app in System Settings.
pub(super) fn open_settings() -> io::Result<()> {
    let id = bundle_id().ok_or_else(|| io::Error::other("the app is not a bundle"))?;
    window::open(format!("{SETTINGS_PANE}{id}"))
}

/// Returns the ID of notice, from which its target can be read again, also
/// by a later start of the app. A notice replaces the earlier one of the
/// same ID.
fn id(notice: &Notice) -> String {
    format!("{}\n{}", notice.kind, notice.target.text())
}

/// Returns the target of the notice with the ID id.
fn target_of(id: &str) -> Target {
    id.split_once('\n')
        .and_then(|(_, target)| Target::read(target))
        .unwrap_or(Target::Dagu)
}

fn bundle_id() -> Option<&'static str> {
    BUNDLE_ID.get().and_then(Option::as_deref)
}

/// Has the center show notice.
fn add(notice: &Notice) {
    let content = UNMutableNotificationContent::new();
    content.setTitle(&NSString::from_str(&notice.title));
    content.setBody(&NSString::from_str(&notice.body));
    content.setSound(Some(&UNNotificationSound::defaultSound()));
    // Notification Center groups the notices of one kind.
    content.setThreadIdentifier(&NSString::from_str(notice.kind));
    let request = UNNotificationRequest::requestWithIdentifier_content_trigger(
        &NSString::from_str(&id(notice)),
        &content,
        None,
    );
    let added = RcBlock::new(|error: *mut NSError| {
        // SAFETY: the center passes a valid error or null.
        if let Some(error) = unsafe { error.as_ref() } {
            eprintln!("Dagu Desktop: cannot show a notification: {error}");
        }
    });
    UNUserNotificationCenter::currentNotificationCenter()
        .addNotificationRequest_withCompletionHandler(&request, Some(&added));
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_id_of_a_notice_names_its_target() {
        let run = Target::Run {
            name: "etl".to_owned(),
            dag_run_id: "0193a".to_owned(),
            approval: true,
        };
        for target in [run, Target::Dagu] {
            let notice = Notice {
                kind: "waiting",
                title: String::new(),
                body: String::new(),
                target: target.clone(),
            };
            assert_eq!(target_of(&id(&notice)), target);
        }
    }
}
