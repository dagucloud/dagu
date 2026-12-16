// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The WebView2 settings of the window (RFC 033 §Desktop window). The window
//! opens only on a runtime with `ICoreWebView2_22`, which intercepts the
//! requests of workers too; wry falls back to an older filter without
//! saying so.

use std::ffi::OsStr;
use std::os::windows::ffi::OsStrExt;
use std::ptr;
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;

use rfd::MessageButtons;
use tauri::{AppHandle, Manager, Url, WebviewUrl, Window};
use webview2_com::Microsoft::Web::WebView2::Win32::ICoreWebView2_22;
use windows_core::Interface;
use windows_sys::Win32::Foundation::ERROR_SUCCESS;
use windows_sys::Win32::System::Registry::{
    HKEY, HKEY_CURRENT_USER, HKEY_LOCAL_MACHINE, RRF_RT_ANY, RegGetValueW,
};

use super::policy;
use super::socket::Locator;
use crate::i18n::{t, tf};
use crate::service::credentials::{self, Credentials, Keychain};

/// The browser arguments of the window: wry's defaults, which these replace,
/// then no proxy and a host resolver rule under which a request that
/// WebView2 does not intercept fails before it connects.
pub(crate) const BROWSER_ARGUMENTS: &str = "--disable-features=msWebOOUI,msPdfOOUI,msSmartScreenProtection \
    --no-proxy-server \
    --host-resolver-rules=\"MAP dagu.localhost ~NOTFOUND, MAP ipc.localhost ~NOTFOUND\"";
/// The variable whose arguments WebView2 would use instead.
const ARGUMENTS_VARIABLE: &str = "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS";
/// The policy that sets browser arguments by executable name, or `*`.
const ARGUMENTS_POLICY: &str =
    r"Software\Policies\Microsoft\Edge\WebView2\AdditionalBrowserArguments";

/// How long the first window stays hidden while its first page loads.
const FIRST_LOAD_DEADLINE: Duration = Duration::from_secs(2);

/// The label of the window that open keeps hidden until its first page
/// loads.
static SHOW_ON_LOAD: Mutex<Option<String>> = Mutex::new(None);

/// Removes the variable that would replace the window's browser arguments.
/// The caller runs before any other thread starts.
pub(super) fn clear_arguments_variable() {
    // SAFETY: no other thread runs yet, so none reads the environment.
    unsafe { std::env::remove_var(ARGUMENTS_VARIABLE) };
}

/// Opens the first window once the runtime shows it can intercept every
/// request of the window, and otherwise offers the browser instead.
pub(super) fn open(app: &AppHandle, locator: &Arc<Locator>) -> tauri::Result<()> {
    if policy_sets_arguments() {
        browser_only(app, locator, t("webview2.policy"));
        return Ok(());
    }
    let blank = Url::parse("about:blank").expect("about:blank is a URL");
    let window = match super::open_window(app, WebviewUrl::External(blank), false) {
        Ok(window) => window,
        Err(err) => {
            eprintln!("Dagu Desktop: cannot open the window: {err}");
            browser_only(app, locator, t("webview2.cannotStart"));
            return Ok(());
        }
    };
    let checked = window.clone();
    let (app, locator) = (app.clone(), Arc::clone(locator));
    window.with_webview(move |webview| {
        // SAFETY: the controller belongs to the webview of this callback,
        // which runs on the main thread.
        let core = unsafe { webview.controller().CoreWebView2() };
        if core.is_ok_and(|core| core.cast::<ICoreWebView2_22>().is_ok()) {
            // WebView2 paints white until the page draws, so the window
            // shows once its first page has loaded, or after a deadline.
            *SHOW_ON_LOAD.lock().unwrap() = Some(checked.label().to_owned());
            let _ = checked.navigate(super::first_url());
            thread::spawn(move || {
                thread::sleep(FIRST_LOAD_DEADLINE);
                show_pending(&checked.as_ref().window());
            });
            return;
        }
        // The hidden window keeps the app running until the dialog closes.
        browser_only(&app, &locator, t("webview2.tooOld"));
    })
}

/// Shows the window that open keeps hidden once it has loaded url, a page
/// of the window's origin rather than the blank page of the runtime check.
pub(super) fn loaded(window: &Window, url: &Url) {
    if super::is_window_url(url) {
        show_pending(window);
    }
}

/// Shows window if open still keeps it hidden.
fn show_pending(window: &Window) {
    let mut pending = SHOW_ON_LOAD.lock().unwrap();
    if pending.as_deref() == Some(window.label()) {
        *pending = None;
        let _ = window.show();
    }
}

/// Offers to open Dagu in the browser, since the window cannot show it for
/// reason, and closes the window. The app then stays in the tray, or quits
/// without one.
fn browser_only(app: &AppHandle, locator: &Arc<Locator>, reason: &'static str) {
    // No window opens the page that a click asked for, and a later one
    // opens the start page.
    super::FIRST_PAGE.lock().unwrap().take();
    let (app, locator) = (app.clone(), Arc::clone(locator));
    thread::spawn(move || {
        let url = locator.browser_url();
        // Browsers sign in with the password that the first setup kept; an
        // administrator who bound the app uses their own.
        let sign_in = locator
            .profile_id()
            .and_then(|profile| Keychain.get(&credentials::browser_password(&profile)).ok())
            .flatten()
            .map(|password| format!("\n\n{}", tf("webview2.signIn", &[("password", &password)])))
            .unwrap_or_default();
        let (message, buttons) = match &url {
            Some(url) => (
                format!(
                    "{reason}\n\n{}{sign_in}",
                    tf("webview2.openInBrowserAt", &[("url", url)])
                ),
                MessageButtons::OkCancelCustom(
                    t("webview2.openInBrowser").to_owned(),
                    t("dialog.close").to_owned(),
                ),
            ),
            None => (
                format!("{reason}\n\n{}", t("webview2.noAddress")),
                MessageButtons::OkCustom(t("dialog.close").to_owned()),
            ),
        };
        let quitting = app.clone();
        policy::ask(&app, message, buttons, move |result| {
            if let Some(url) = url
                && policy::chose(&result, t("webview2.openInBrowser"))
                && let Err(err) = policy::open(&url)
            {
                eprintln!("Dagu Desktop: cannot open the browser: {err}");
            }
            for (label, window) in quitting.webview_windows() {
                if label.starts_with(super::LABEL_PREFIX) {
                    let _ = window.destroy();
                }
            }
            if !crate::tray::shown(&quitting) {
                quitting.exit(0);
            }
        });
    });
}

/// Reports whether a WebView2 policy sets browser arguments for this app,
/// which would replace the window's own.
fn policy_sets_arguments() -> bool {
    let executable = std::env::current_exe()
        .ok()
        .and_then(|path| path.file_name().map(ToOwned::to_owned));
    let key = wide(OsStr::new(ARGUMENTS_POLICY));
    executable
        .iter()
        .map(|name| name.as_os_str())
        .chain([OsStr::new("*")])
        .any(|name| {
            let name = wide(name);
            [HKEY_LOCAL_MACHINE, HKEY_CURRENT_USER]
                .into_iter()
                .any(|root| value_exists(root, &key, &name))
        })
}

/// Reports whether the key under root holds the value name; both are
/// NUL-terminated.
fn value_exists(root: HKEY, key: &[u16], name: &[u16]) -> bool {
    // SAFETY: key and name are NUL-terminated, and no data is read.
    let code = unsafe {
        RegGetValueW(
            root,
            key.as_ptr(),
            name.as_ptr(),
            RRF_RT_ANY,
            ptr::null_mut(),
            ptr::null_mut(),
            ptr::null_mut(),
        )
    };
    code == ERROR_SUCCESS
}

fn wide(text: &OsStr) -> Vec<u16> {
    text.encode_wide().chain([0]).collect()
}
