// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Whether the app shows in the Dock and the app switcher on macOS: while
//! a window is open, and not while the app lives in the menu bar.
//!
//! AppKit refuses a switch to the policy that its own view of the app
//! reports, and that view, which LaunchServices feeds, can still hold the
//! previous switch. A refused switch would keep the app in the Dock after
//! its last window closed, so the policy is checked again after each pass
//! of the event loop. AppKit updates that view only as the main run loop
//! turns, and a pass ends before that loop sleeps, so a check follows each
//! update.

use std::cell::Cell;

use objc2::MainThreadMarker;
use objc2_app_kit::{NSApplication, NSApplicationActivationPolicy as Policy};

thread_local! {
    /// The policy the app last asked for, on the main thread.
    static WANTED: Cell<Option<Policy>> = const { Cell::new(None) };
}

/// The activation policy of the app, as AppKit holds it.
trait AppKit {
    /// The policy that AppKit reports for the app.
    fn policy(&self) -> Policy;
    /// Asks AppKit to switch the app to policy, which it may refuse.
    fn switch(&self, policy: Policy);
}

impl AppKit for NSApplication {
    fn policy(&self) -> Policy {
        self.activationPolicy()
    }

    fn switch(&self, policy: Policy) {
        self.setActivationPolicy(policy);
    }
}

/// Shows the app in the Dock, the app switcher and the menu bar. Runs on
/// the main thread.
pub(crate) fn regular() {
    with_appkit(|appkit| set(appkit, Policy::Regular));
}

/// Leaves the app only in the menu bar. Runs on the main thread.
pub(crate) fn accessory() {
    with_appkit(|appkit| set(appkit, Policy::Accessory));
}

/// Switches the app to the policy it last asked for if AppKit reports
/// another. Runs on the main thread after each pass of the event loop.
pub(crate) fn keep() {
    with_appkit(check);
}

fn with_appkit(f: impl FnOnce(&NSApplication)) {
    if let Some(mtm) = MainThreadMarker::new() {
        f(&NSApplication::sharedApplication(mtm));
    }
}

fn set(appkit: &impl AppKit, policy: Policy) {
    WANTED.set(Some(policy));
    check(appkit);
}

fn check(appkit: &impl AppKit) {
    let Some(wanted) = WANTED.get() else {
        return;
    };
    if appkit.policy() != wanted {
        appkit.switch(wanted);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// AppKit's view of the app, and the type that LaunchServices holds.
    struct Fake {
        view: Cell<Policy>,
        held: Cell<Policy>,
    }

    impl AppKit for Fake {
        fn policy(&self) -> Policy {
            self.view.get()
        }

        // Refuses, as AppKit does, a switch to the policy the view reports.
        fn switch(&self, policy: Policy) {
            if self.view.get() != policy {
                self.view.set(policy);
                self.held.set(policy);
            }
        }
    }

    // The last window closes while AppKit's view still holds the switch of
    // the close before. The app leaves the Dock once that view catches up.
    #[test]
    fn leaves_dock_after_view_catches_up() {
        let appkit = Fake {
            view: Cell::new(Policy::Accessory),
            held: Cell::new(Policy::Regular),
        };
        set(&appkit, Policy::Accessory);
        assert_eq!(appkit.held.get(), Policy::Regular);

        appkit.view.set(appkit.held.get());
        check(&appkit);
        assert_eq!(appkit.held.get(), Policy::Accessory);
    }
}
