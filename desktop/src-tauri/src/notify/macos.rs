// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Notifications on macOS, through the user notification center. The
//! center serves only an app bundle: a bare binary, such as a development
//! build, has no notifications.

use std::collections::BTreeMap;
use std::io;
use std::ptr::NonNull;
use std::sync::mpsc;
use std::sync::{Mutex, OnceLock};
use std::time::Duration;

use block2::{DynBlock, RcBlock};
use objc2::rc::Retained;
use objc2::runtime::{AnyObject, Bool, NSObject, NSObjectProtocol, ProtocolObject};
use objc2::{AllocAnyThread, DefinedClass, define_class, msg_send};
use objc2_foundation::{NSArray, NSBundle, NSDictionary, NSError, NSSet, NSString};
use objc2_user_notifications::{
    UNAuthorizationOptions, UNAuthorizationStatus, UNMutableNotificationContent, UNNotification,
    UNNotificationAction, UNNotificationActionOptions, UNNotificationCategory,
    UNNotificationCategoryOptions, UNNotificationDefaultActionIdentifier,
    UNNotificationPresentationOptions, UNNotificationRequest, UNNotificationResponse,
    UNNotificationSettings, UNNotificationSound, UNUserNotificationCenter,
    UNUserNotificationCenterDelegate,
};
use tauri::AppHandle;

use super::{Action, Notice, Permission, Target};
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
/// The categories of notices that the app told the center of, by
/// identifier, with the key and label of each button. The center shows the
/// buttons of a notice, also of one shown before the app started, only
/// once it knows its category.
static CATEGORIES: Mutex<Categories> = Mutex::new(BTreeMap::new());

type Categories = BTreeMap<String, Vec<(&'static str, &'static str)>>;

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
            let request = response.notification().request();
            let button = response.actionIdentifier();
            // SAFETY: the framework defines the identifier.
            if button.isEqualToString(unsafe { UNNotificationDefaultActionIdentifier }) {
                super::open(self.ivars(), target_of(&request.identifier().to_string()));
            } else if let Some(action) = action_of(&request.content().userInfo(), &button) {
                super::act(self.ivars(), action);
            }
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
    let center = UNUserNotificationCenter::currentNotificationCenter();
    center.setDelegate(Some(ProtocolObject::from_ref(&*delegate)));
    // The center does not retain its delegate, which must live until the
    // app exits, also to take the click that launched the app.
    std::mem::forget(delegate);
    register(&center);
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

/// Returns the identifier of the category of a notice with the buttons of
/// actions, which names their keys.
fn category(actions: &[Action]) -> String {
    let buttons: Vec<&str> = actions.iter().map(Action::button).collect();
    buttons.join("+")
}

/// Returns the user info of notice: the text of the action of each of its
/// buttons, by the key of the button.
fn user_info(notice: &Notice) -> Retained<NSDictionary> {
    let buttons: Vec<Retained<NSString>> = notice
        .actions
        .iter()
        .map(|action| NSString::from_str(action.button()))
        .collect();
    let buttons: Vec<&NSString> = buttons.iter().map(|button| &**button).collect();
    let actions: Vec<Retained<NSString>> = notice
        .actions
        .iter()
        .map(|action| NSString::from_str(&action.text()))
        .collect();
    let info = NSDictionary::from_retained_objects(&buttons, &actions);
    // SAFETY: a dictionary of strings is a dictionary of objects.
    unsafe { Retained::cast_unchecked(info) }
}

/// Returns the action of the button with the key button, from the user
/// info of its notice.
fn action_of(info: &NSDictionary, button: &NSString) -> Option<Action> {
    let key: &AnyObject = button;
    let text = info.objectForKey(key)?.downcast::<NSString>().ok()?;
    Action::read(&text.to_string())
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
    if !notice.actions.is_empty() {
        content.setCategoryIdentifier(&NSString::from_str(&category(&notice.actions)));
        // SAFETY: the user info holds only strings, which property lists
        // allow.
        unsafe { content.setUserInfo(&user_info(notice)) };
    }
    let request = UNNotificationRequest::requestWithIdentifier_content_trigger(
        &NSString::from_str(&id(notice)),
        &content,
        None,
    );
    let center = UNUserNotificationCenter::currentNotificationCenter();
    if notice.actions.is_empty() || !register(&center) {
        add_request(&center, &request);
        return;
    }
    // The center applies the categories in the order it is told, and
    // tells them once it did, so the notice shows with its buttons.
    let request = Mutex::new(Some(request));
    let then = RcBlock::new(move |_: NonNull<NSSet<UNNotificationCategory>>| {
        if let Some(request) = request.lock().unwrap().take() {
            add_request(
                &UNUserNotificationCenter::currentNotificationCenter(),
                &request,
            );
        }
    });
    center.getNotificationCategoriesWithCompletionHandler(&then);
}

/// Tells center of the category of each list of buttons, unless it knows
/// them with their labels, which change with the language. It reports
/// whether it told.
fn register(center: &UNUserNotificationCenter) -> bool {
    let categories: Categories = Action::lists()
        .iter()
        .map(|actions| {
            let buttons = actions
                .iter()
                .map(|action| (action.button(), action.label()))
                .collect();
            (category(actions), buttons)
        })
        .collect();
    let mut known = CATEGORIES.lock().unwrap();
    if *known == categories {
        return false;
    }
    let told: Vec<Retained<UNNotificationCategory>> = categories
        .iter()
        .map(|(id, buttons)| {
            let actions: Vec<Retained<UNNotificationAction>> = buttons
                .iter()
                .map(|(key, label)| {
                    // Without Foreground, a button acts without bringing
                    // the app to the front.
                    UNNotificationAction::actionWithIdentifier_title_options(
                        &NSString::from_str(key),
                        &NSString::from_str(label),
                        UNNotificationActionOptions::empty(),
                    )
                })
                .collect();
            UNNotificationCategory::categoryWithIdentifier_actions_intentIdentifiers_options(
                &NSString::from_str(id),
                &NSArray::from_retained_slice(&actions),
                &NSArray::new(),
                UNNotificationCategoryOptions::empty(),
            )
        })
        .collect();
    center.setNotificationCategories(&NSSet::from_retained_slice(&told));
    *known = categories;
    true
}

/// Has center show request.
fn add_request(center: &UNUserNotificationCenter, request: &UNNotificationRequest) {
    let added = RcBlock::new(|error: *mut NSError| {
        // SAFETY: the center passes a valid error or null.
        if let Some(error) = unsafe { error.as_ref() } {
            eprintln!("Dagu Desktop: cannot show a notification: {error}");
        }
    });
    center.addNotificationRequest_withCompletionHandler(request, Some(&added));
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::notify::Source;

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
                actions: Vec::new(),
            };
            assert_eq!(target_of(&id(&notice)), target);
        }
    }

    // The user info of a notice tells the action of each of its buttons,
    // also after the app restarted.
    #[test]
    fn the_buttons_of_a_notice_name_their_actions() {
        let notice = Notice {
            kind: "failed",
            title: String::new(),
            body: String::new(),
            target: Target::Dagu,
            actions: vec![
                Action::Mute(Source::Workflow("etl".to_owned())),
                Action::Mute(Source::Workspace("ops".to_owned())),
            ],
        };
        let info = user_info(&notice);
        for action in &notice.actions {
            let button = NSString::from_str(action.button());
            assert_eq!(action_of(&info, &button), Some(action.clone()));
        }
        assert_eq!(action_of(&info, &NSString::from_str("unmute")), None);
    }
}
