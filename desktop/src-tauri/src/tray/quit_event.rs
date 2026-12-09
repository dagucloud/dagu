// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Makes the quit Apple Event, which scripts and Activity Monitor send, close
//! every window as Cmd+Q does. AppKit's own handler terminates the app at
//! once, as tao implements no applicationShouldTerminate: that could stop
//! it, and Dagu would keep running without the icon.

use objc2::rc::Retained;
use objc2::runtime::{AnyObject, NSObject};
use objc2::{AllocAnyThread, DefinedClass, class, define_class, msg_send, sel};
use tauri::AppHandle;

// kCoreEventClass, kAEQuitApplication and kAEQuitReason.
const CORE_EVENT_CLASS: u32 = u32::from_be_bytes(*b"aevt");
const QUIT_APPLICATION: u32 = u32::from_be_bytes(*b"quit");
const QUIT_REASON: u32 = u32::from_be_bytes(*b"why?");

define_class!(
    // SAFETY: NSObject has no subclassing requirements, and QuitHandler
    // implements no Drop.
    #[unsafe(super(NSObject))]
    #[name = "DaguDesktopQuitHandler"]
    #[ivars = AppHandle]
    struct QuitHandler;

    impl QuitHandler {
        #[unsafe(method(handleQuit:withReplyEvent:))]
        fn handle_quit(&self, event: &AnyObject, _reply: &AnyObject) {
            // Only the system names a reason, as the session logs out,
            // restarts or shuts down. The service ends with the session, so
            // the app ends at once and never holds up the session's end.
            // SAFETY: event is an NSAppleEventDescriptor.
            let reason: Option<Retained<AnyObject>> =
                unsafe { msg_send![event, attributeDescriptorForKeyword: QUIT_REASON] };
            if reason.is_some() {
                self.ivars().exit(0);
            } else {
                super::close_windows(self.ivars());
            }
        }
    }
);

/// Routes the quit Apple Event. It must run once the app has launched, as
/// AppKit installs its own handler while launching.
pub(super) fn route(app: &AppHandle) {
    let handler = QuitHandler::alloc().set_ivars(app.clone());
    // SAFETY: init of NSObject takes no arguments.
    let handler: Retained<QuitHandler> = unsafe { msg_send![super(handler), init] };
    // SAFETY: the selector names the method of handler that takes the event
    // and its reply.
    unsafe {
        let manager: Retained<AnyObject> =
            msg_send![class!(NSAppleEventManager), sharedAppleEventManager];
        let _: () = msg_send![
            &manager,
            setEventHandler: &*handler,
            andSelector: sel!(handleQuit:withReplyEvent:),
            forEventClass: CORE_EVENT_CLASS,
            andEventID: QUIT_APPLICATION
        ];
    }
    // NSAppleEventManager does not retain its handler, which must live until
    // the app exits.
    std::mem::forget(handler);
}
