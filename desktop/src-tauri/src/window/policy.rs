// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! What pages of the window may reach: their own origin, and other pages
//! only in the default browser, after a native confirmation that names
//! them unless the user chose to open links without asking (RFC 033
//! §Desktop window).

use std::ffi::OsStr;
use std::io;
use std::path::Path;
use std::thread;

use rfd::{AsyncMessageDialog, MessageButtons, MessageDialogResult};
use tauri::{AppHandle, Url};

use super::{TITLE, is_window_url};
use crate::i18n::{t, tf};
use crate::service::{self, settings};

/// The Content-Security-Policy of every page: fetches, images, fonts,
/// frames, and workers stay on the window's origin, and only Tauri's IPC,
/// which stays in the process, is added. The UI needs inline scripts and
/// styles and eval, which reach no other origin.
#[cfg(not(windows))]
pub(super) const CONTENT_SECURITY_POLICY: &str = "default-src 'self'; \
    connect-src 'self' ipc:; \
    script-src 'self' 'unsafe-inline' 'unsafe-eval'; \
    style-src 'self' 'unsafe-inline'; \
    img-src 'self' data: blob:; font-src 'self' data:; worker-src 'self' blob:; \
    object-src 'none'; base-uri 'self'; form-action 'self'";
#[cfg(windows)]
pub(super) const CONTENT_SECURITY_POLICY: &str = "default-src 'self'; \
    connect-src 'self' https://ipc.localhost; \
    script-src 'self' 'unsafe-inline' 'unsafe-eval'; \
    style-src 'self' 'unsafe-inline'; \
    img-src 'self' data: blob:; font-src 'self' data:; worker-src 'self' blob:; \
    object-src 'none'; base-uri 'self'; form-action 'self'";

/// Where a page may go.
#[derive(Debug, PartialEq, Eq)]
pub(super) enum Destination {
    /// A page of the window's origin.
    Window,
    /// A page that only the default browser opens.
    Browser,
    /// Nowhere, such as a file or a script URL.
    Nowhere,
}

/// Returns where a page may go to open url.
pub(super) fn destination(url: &Url) -> Destination {
    if is_window_url(url) {
        Destination::Window
    } else if matches!(url.scheme(), "http" | "https" | "mailto") {
        Destination::Browser
    } else {
        Destination::Nowhere
    }
}

/// Reports whether path is one of routes under the API at api_path. A `*`
/// in a route stands for one path segment, and a trailing slash of path
/// does not count.
pub(super) fn is_api_route(path: &str, api_path: &str, routes: &[&str]) -> bool {
    let Some(route) = path.strip_prefix(api_path.trim_end_matches('/')) else {
        return false;
    };
    let route = route.strip_suffix('/').unwrap_or(route);
    routes.iter().any(|pattern| {
        let mut segments = route.split('/');
        let matched = pattern.split('/').all(|expected| {
            segments.next().is_some_and(|segment| {
                segment == expected || (expected == "*" && !segment.is_empty())
            })
        });
        matched && segments.next().is_none()
    })
}

/// Asks whether to open url in the default browser, naming it, and opens it
/// when the user agrees. Once the user chooses Always Open, links open
/// without asking until Settings turns the question back on.
pub(super) fn offer_browser(app: &AppHandle, url: &Url) {
    let (app, url) = (app.clone(), url.to_string());
    // The settings file and the opener stay off the window's thread.
    thread::spawn(move || {
        if opens_links_without_asking() {
            open_in_browser(&url);
            return;
        }
        let message = tf("policy.openInBrowser", &[("url", &url)]);
        let labels = Labels {
            open: t("policy.open"),
            always_open: t("policy.alwaysOpen"),
        };
        let buttons = MessageButtons::YesNoCancelCustom(
            labels.open.to_owned(),
            labels.always_open.to_owned(),
            t("dialog.cancel").to_owned(),
        );
        let asking = app.clone();
        ask(&asking, message, buttons, move |result| {
            let answer = labels.answer(&result);
            if answer == Answer::Cancel {
                return;
            }
            open_in_browser(&url);
            if answer == Answer::AlwaysOpen {
                keep_always_open(&app);
            }
        });
    });
}

/// The labels of the custom buttons of the question of offer_browser.
struct Labels {
    open: &'static str,
    always_open: &'static str,
}

/// The user's answer to the question of offer_browser.
#[derive(Debug, PartialEq, Eq)]
enum Answer {
    Open,
    AlwaysOpen,
    Cancel,
}

impl Labels {
    /// Returns the answer that result gives to the question. rfd reports
    /// the buttons of YesNoCancelCustom by position on Linux.
    fn answer(&self, result: &MessageDialogResult) -> Answer {
        match result {
            MessageDialogResult::Yes => Answer::Open,
            MessageDialogResult::No => Answer::AlwaysOpen,
            MessageDialogResult::Custom(chosen) if chosen == self.open => Answer::Open,
            MessageDialogResult::Custom(chosen) if chosen == self.always_open => Answer::AlwaysOpen,
            _ => Answer::Cancel,
        }
    }
}

/// Reports whether the user chose to open links without asking. A settings
/// file that cannot be read keeps the question.
fn opens_links_without_asking() -> bool {
    service::desktop_folder()
        .and_then(|desktop| settings::read(&service::settings_file(&desktop)))
        .is_ok_and(|settings| settings.open_links_without_asking)
}

/// Records that links open without asking, and has an open Settings show
/// it. A failure shows a dialog, since the link opened as if it succeeded.
fn keep_always_open(app: &AppHandle) {
    let saved = service::desktop_folder().and_then(|desktop| {
        settings::update(&service::settings_file(&desktop), |settings| {
            settings::set_open_links_without_asking(settings, true);
            true
        })
    });
    match saved {
        Ok(()) => crate::notify::refresh_panels(app),
        Err(err) => {
            let message = tf("policy.cannotSaveAlwaysOpen", &[("err", &err)]);
            ask(app, message, MessageButtons::Ok, |_| {});
        }
    }
}

fn open_in_browser(url: &str) {
    if let Err(err) = open(url) {
        eprintln!("Dagu Desktop: cannot open the browser: {err}");
    }
}

/// Shows a native dialog with message and buttons, and passes the answer to
/// then on a thread of its own.
pub(crate) fn ask(
    app: &AppHandle,
    message: String,
    buttons: MessageButtons,
    then: impl FnOnce(MessageDialogResult) + Send + 'static,
) {
    // Dialogs start on the main thread, as the OS toolkits require.
    let _ = app.run_on_main_thread(move || {
        let answer = AsyncMessageDialog::new()
            .set_title(TITLE)
            .set_description(message)
            .set_buttons(buttons)
            .show();
        thread::spawn(move || then(tauri::async_runtime::block_on(answer)));
    });
}

/// Reports whether result is the button labeled label of OkCancelCustom,
/// which rfd reports as Ok on Linux.
pub(crate) fn chose(result: &MessageDialogResult, label: &str) -> bool {
    match result {
        MessageDialogResult::Ok => true,
        MessageDialogResult::Custom(chosen) => chosen == label,
        _ => false,
    }
}

/// Opens target, an http, https, or mailto URL or an absolute path, with
/// the app the user chose for it, such as the default browser.
#[cfg(target_os = "macos")]
pub(crate) fn open(target: impl AsRef<OsStr>) -> io::Result<()> {
    run_opener(std::process::Command::new("/usr/bin/open").arg(target.as_ref()))
}

/// Opens target, an http, https, or mailto URL or an absolute path, with
/// the app the user chose for it, such as the default browser.
#[cfg(all(unix, not(target_os = "macos")))]
pub(crate) fn open(target: impl AsRef<OsStr>) -> io::Result<()> {
    run_opener(std::process::Command::new("xdg-open").arg(target.as_ref()))
}

/// Shows path, an absolute path, in the file manager: selected in Finder on
/// macOS, else the folder itself or the folder that holds the file. A path
/// that does not exist yet shows the nearest folder above it that does,
/// or the file that stands in its way.
pub(crate) fn reveal(path: &Path) -> io::Result<()> {
    match path.ancestors().find(|found| found.exists()) {
        // Opening a file would launch it.
        Some(found) if found == path || !found.is_dir() => select(found),
        Some(folder) => open(folder),
        None => Err(io::Error::from(io::ErrorKind::NotFound)),
    }
}

#[cfg(target_os = "macos")]
fn select(path: &Path) -> io::Result<()> {
    run_opener(
        std::process::Command::new("/usr/bin/open")
            .arg("-R")
            .arg(path),
    )
}

#[cfg(not(target_os = "macos"))]
fn select(path: &Path) -> io::Result<()> {
    match path.parent() {
        Some(folder) if !path.is_dir() => open(folder),
        _ => open(path),
    }
}

#[cfg(unix)]
fn run_opener(command: &mut std::process::Command) -> io::Result<()> {
    let status = command.status()?;
    if !status.success() {
        return Err(io::Error::other(format!("the opener exited with {status}")));
    }
    Ok(())
}

/// Opens target, an http, https, or mailto URL or an absolute path, with
/// the app the user chose for it, such as the default browser.
#[cfg(windows)]
pub(crate) fn open(target: impl AsRef<OsStr>) -> io::Result<()> {
    use std::os::windows::ffi::OsStrExt;
    use std::ptr;

    use windows_sys::Win32::System::Com::{
        COINIT_APARTMENTTHREADED, COINIT_DISABLE_OLE1DDE, CoInitializeEx, CoUninitialize,
    };
    use windows_sys::Win32::UI::Shell::ShellExecuteW;
    use windows_sys::Win32::UI::WindowsAndMessaging::SW_SHOWNORMAL;

    /// ShellExecuteW returns a value above this on success.
    const SHELL_EXECUTE_ERROR_MAX: isize = 32;

    let wide = |text: &OsStr| -> Vec<u16> { text.encode_wide().chain([0]).collect() };
    let (verb, file) = (wide(OsStr::new("open")), wide(target.as_ref()));
    // Shell extensions that open the URL may use COM.
    // SAFETY: the call has no preconditions; a success is undone below.
    let initialized = unsafe {
        CoInitializeEx(
            ptr::null(),
            (COINIT_APARTMENTTHREADED | COINIT_DISABLE_OLE1DDE) as u32,
        )
    } >= 0;
    // SAFETY: verb and file are NUL-terminated and outlive the call.
    let result = unsafe {
        ShellExecuteW(
            ptr::null_mut(),
            verb.as_ptr(),
            file.as_ptr(),
            ptr::null(),
            ptr::null(),
            SW_SHOWNORMAL,
        )
    };
    if initialized {
        // SAFETY: CoInitializeEx succeeded on this thread.
        unsafe { CoUninitialize() };
    }
    if result as isize <= SHELL_EXECUTE_ERROR_MAX {
        return Err(io::Error::other(format!(
            "ShellExecuteW failed with {}",
            result as isize
        )));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::super::start_url;
    use super::*;

    #[test]
    fn destination_keeps_pages_on_the_window_origin() {
        let url = |text: &str| Url::parse(text).unwrap();

        assert_eq!(
            destination(&start_url().join("/dag-runs?x=1").unwrap()),
            Destination::Window
        );
        // A blank window that the page would fill later opens nowhere, so
        // the page offers its link instead.
        assert_eq!(destination(&url("about:blank")), Destination::Nowhere);
        assert_eq!(
            destination(&url("https://dagu.sh/docs")),
            Destination::Browser
        );
        assert_eq!(
            destination(&url("mailto:a@example.com")),
            Destination::Browser
        );
        assert_eq!(
            destination(&url("http://localhost:8080/")),
            Destination::Browser
        );
        for nowhere in [
            "file:///etc/passwd",
            "javascript:alert(1)",
            "data:text/html,x",
        ] {
            assert_eq!(
                destination(&url(nowhere)),
                Destination::Nowhere,
                "{nowhere}"
            );
        }
        assert!(CONTENT_SECURITY_POLICY.contains("default-src 'self';"));
        assert!(!CONTENT_SECURITY_POLICY.contains('*'));
    }

    // macOS and Windows report a custom button by its label, and Linux by
    // its position, which a closed dialog has none of.
    #[test]
    fn answer_reads_the_button_on_every_platform() {
        let labels = Labels {
            open: "Open",
            always_open: "Always Open",
        };
        let answer = |result| labels.answer(&result);
        let custom = |label: &str| MessageDialogResult::Custom(label.to_owned());

        assert_eq!(answer(custom("Open")), Answer::Open);
        assert_eq!(answer(custom("Always Open")), Answer::AlwaysOpen);
        assert_eq!(answer(custom("Cancel")), Answer::Cancel);
        assert_eq!(answer(MessageDialogResult::Yes), Answer::Open);
        assert_eq!(answer(MessageDialogResult::No), Answer::AlwaysOpen);
        assert_eq!(answer(MessageDialogResult::Cancel), Answer::Cancel);
    }
}
