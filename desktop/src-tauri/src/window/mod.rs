// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The Dagu Desktop window, which shows the web UI of the desktop service
//! over the local socket (RFC 033 §Desktop window).
//!
//! ```text
//! page --- dagu://localhost/... --------> protocol --+
//!   |      (https://dagu.localhost on Windows)       +--> checked connection --> <key>.sock
//!   +----- IPC: the stream adapter -----> streams ---+
//! ```
//!
//! Nothing listens on the network for the window. Pages may call only the
//! commands of the stream adapter (`capabilities/window.json`), and reach
//! other origins only through the default browser.
//!
//! This module also runs the app: the window, the tray and Settings of
//! [`crate::tray`], and the startup of [`crate::startup`].

mod http;
#[cfg_attr(unix, path = "os_unix.rs")]
#[cfg_attr(windows, path = "os_windows.rs")]
mod os;
mod policy;
mod protocol;
mod socket;
mod streams;
#[cfg(windows)]
mod webview2;

use std::collections::HashSet;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, Mutex};
use std::thread;

use tauri::webview::{NewWindowResponse, PageLoadEvent};
use tauri::{
    AppHandle, Manager, Url, WebviewUrl, WebviewWindow, WebviewWindowBuilder, WindowEvent,
};

use crate::{startup, tray};
use policy::Destination;
pub(crate) use policy::{ask, chose, open};
use protocol::Shown;
#[cfg(all(test, unix))]
pub(crate) use socket::testing;
pub(crate) use socket::{Binding, DesktopRoute, Listed, Locator, Refusal, Report};
use streams::Streams;

/// The custom protocol that serves the window's pages.
const SCHEME: &str = "dagu";
/// The origin of the window's pages. WebView2 serves a custom protocol as
/// `https://<name>.localhost`.
#[cfg(not(windows))]
const ORIGIN: &str = "dagu://localhost";
#[cfg(windows)]
const ORIGIN: &str = "https://dagu.localhost";
/// The title of the window and of its dialogs.
const TITLE: &str = "Dagu";
/// The script that gives each page the bridge of a desktop session.
const BRIDGE: &str = include_str!("bridge.js");
/// The size of a new window, and the least it shrinks to.
const SIZE: (f64, f64) = (1280.0, 800.0);
const MIN_SIZE: (f64, f64) = (800.0, 600.0);

/// The start of the label of each window of Dagu, which the capability of
/// the stream adapter names.
const LABEL_PREFIX: &str = "dagu-";

/// Numbers the windows of Dagu.
static NEXT_WINDOW: AtomicU32 = AtomicU32::new(0);

/// The labels of the windows that show the page saying Dagu is not
/// available. Nothing on that page loads Dagu again, so the app reloads them
/// once Dagu answers.
#[derive(Default)]
struct Stranded(Mutex<HashSet<String>>);

/// Runs the app until the user quits it from the tray, or closes its last
/// window when it has no tray. With hidden, it starts in the tray without a
/// window.
pub(crate) fn run(hidden: bool) {
    #[cfg(windows)]
    webview2::clear_arguments_variable();
    let locator = Arc::new(Locator::open());
    let open_streams = Arc::new(Streams::default());
    let protocol_locator = Arc::clone(&locator);
    let (loading, closing) = (Arc::clone(&open_streams), Arc::clone(&open_streams));
    let stranded = Arc::new(Stranded::default());
    let (answering, forgetting) = (Arc::clone(&stranded), Arc::clone(&stranded));
    let app = tauri::Builder::default()
        // A second start of the app shows the window of the first.
        .plugin(tauri_plugin_single_instance::init(|app, args, _| {
            if !args.iter().any(|arg| arg == tray::HIDDEN) {
                let app = app.clone();
                thread::spawn(move || show(&app));
            }
        }))
        .manage(locator)
        .manage(open_streams)
        .manage(stranded)
        .register_asynchronous_uri_scheme_protocol(SCHEME, move |context, request, responder| {
            let (locator, stranded) = (Arc::clone(&protocol_locator), Arc::clone(&answering));
            let (label, app) = (
                context.webview_label().to_owned(),
                context.app_handle().clone(),
            );
            thread::spawn(move || {
                let answered = protocol::answer(&locator, &request);
                // A window that newly shows Dagu unavailable makes the tray
                // ask more often, to load it again soon after Dagu answers.
                if let Some(shown) = answered.shows
                    && stranded.note(&label, shown)
                {
                    tray::poll_now(&app);
                }
                responder.respond(answered.response);
            });
        })
        .invoke_handler(tauri::generate_handler![
            streams::open_event_source,
            streams::open_web_socket,
            streams::send_web_socket,
            streams::close_stream,
            tray::settings::read_settings,
            tray::settings::save_port,
            tray::settings::save_coordinator,
            tray::settings::save_open_at_login,
            tray::settings::show_peer_token,
            tray::settings::show_browser_password,
            tray::settings::change_browser_password,
            tray::settings::remove_app,
            startup::welcome::read_welcome,
            startup::welcome::keep_credentials,
            #[cfg(unix)]
            crate::tools::cli::install_cli,
            #[cfg(unix)]
            crate::tools::mcp::set_up_mcp_client,
        ])
        .on_page_load(move |webview, payload| {
            if matches!(payload.event(), PageLoadEvent::Started) {
                loading.close_page(webview.label());
            }
        })
        .on_window_event(move |window, event| {
            if matches!(event, WindowEvent::Destroyed) {
                closing.close_page(window.label());
                forgetting.forget(window.label());
            }
        })
        .setup(move |app| {
            // Without a tray, nothing but the window shows the app.
            if !tray::setup(app.handle()) || !hidden {
                show(app.handle());
            }
            startup::begin(app.handle());
            #[cfg(unix)]
            thread::spawn(crate::tools::refresh);
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("Dagu Desktop failed to start");
    app.run(tray::on_run_event);
}

/// Shows the window of Dagu, and opens one when none is open.
pub(crate) fn show(app: &AppHandle) {
    tray::window_opening(app);
    let open = app
        .webview_windows()
        .into_iter()
        .find_map(|(label, window)| label.starts_with(LABEL_PREFIX).then_some(window));
    if let Some(window) = open {
        let _ = window.unminimize();
        let _ = window.show();
        let _ = window.set_focus();
        return;
    }
    #[cfg(windows)]
    let opened = webview2::open(app, &app.state::<Arc<Locator>>());
    #[cfg(not(windows))]
    let opened = open_window(app, WebviewUrl::CustomProtocol(start_url()), true).map(drop);
    if let Err(err) = opened {
        eprintln!("Dagu Desktop: cannot open the window: {err}");
    }
}

/// Loads the page of each window of Dagu again, as when the server it
/// shows changed.
pub(crate) fn reload(app: &AppHandle) {
    for (label, window) in app.webview_windows() {
        if label.starts_with(LABEL_PREFIX) {
            let _ = window.reload();
        }
    }
}

/// Reports whether a window shows the page saying Dagu is not available.
pub(crate) fn is_stranded(app: &AppHandle) -> bool {
    !app.state::<Arc<Stranded>>().0.lock().unwrap().is_empty()
}

/// Loads again each window that shows the page saying Dagu is not
/// available, once Dagu answers again.
pub(crate) fn recover(app: &AppHandle) {
    for label in app.state::<Arc<Stranded>>().take() {
        if let Some(window) = app.get_webview_window(&label) {
            let _ = window.reload();
        }
    }
}

impl Stranded {
    /// Records what the window labeled label loaded, and reports whether
    /// that window shows Dagu unavailable now and did not before.
    fn note(&self, label: &str, shown: Shown) -> bool {
        let mut labels = self.0.lock().unwrap();
        match shown {
            Shown::Unavailable => labels.insert(label.to_owned()),
            Shown::Dagu => {
                labels.remove(label);
                false
            }
        }
    }

    /// Forgets the window labeled label, which closed.
    fn forget(&self, label: &str) {
        self.0.lock().unwrap().remove(label);
    }

    /// Returns the labels, and forgets them.
    fn take(&self) -> Vec<String> {
        self.0.lock().unwrap().drain().collect()
    }
}

/// Gives builder the WebView2 settings that every window of the app shares:
/// WebView2 runs the windows of one data folder with one set of them.
#[cfg(windows)]
pub(crate) fn shared_settings(
    builder: WebviewWindowBuilder<'_, tauri::Wry, AppHandle>,
) -> WebviewWindowBuilder<'_, tauri::Wry, AppHandle> {
    builder
        .use_https_scheme(true)
        .additional_browser_args(webview2::BROWSER_ARGUMENTS)
}

/// Returns the address that the window opens first.
fn start_url() -> Url {
    Url::parse(&format!("{ORIGIN}/")).expect("the origin is a URL")
}

/// Reports whether url is on the window's origin.
fn is_window_url(url: &Url) -> bool {
    let start = start_url();
    url.scheme() == start.scheme()
        && url.host_str() == start.host_str()
        && url.port_or_known_default() == start.port_or_known_default()
}

/// Opens a window of Dagu at url.
fn open_window(app: &AppHandle, url: WebviewUrl, visible: bool) -> tauri::Result<WebviewWindow> {
    let label = format!(
        "{LABEL_PREFIX}{}",
        NEXT_WINDOW.fetch_add(1, Ordering::Relaxed)
    );
    let origin = serde_json::to_string(ORIGIN).expect("a string is JSON");
    let (navigating, opening) = (app.clone(), app.clone());
    let builder = WebviewWindowBuilder::new(app, label, url)
        .title(TITLE)
        .inner_size(SIZE.0, SIZE.1)
        .min_inner_size(MIN_SIZE.0, MIN_SIZE.1)
        .center()
        .visible(visible)
        .devtools(cfg!(debug_assertions))
        .initialization_script(BRIDGE.replace("__ORIGIN__", &origin))
        .on_navigation(move |url| match policy::destination(url) {
            // The first page of the window on Windows is blank, until the
            // runtime check navigates it to the UI.
            _ if cfg!(windows) && url.as_str() == "about:blank" => true,
            Destination::Window => true,
            Destination::Browser => {
                policy::offer_browser(&navigating, url);
                false
            }
            Destination::Nowhere => false,
        })
        .on_new_window(move |url, _| {
            match policy::destination(&url) {
                Destination::Window => {
                    let app = opening.clone();
                    thread::spawn(move || {
                        if let Err(err) = open_window(&app, WebviewUrl::CustomProtocol(url), true) {
                            eprintln!("Dagu Desktop: cannot open a window: {err}");
                        }
                    });
                }
                Destination::Browser => policy::offer_browser(&opening, &url),
                Destination::Nowhere => {}
            }
            NewWindowResponse::Deny
        });
    #[cfg(windows)]
    let builder = shared_settings(builder);
    let window = builder.build()?;
    // WebKitGTK has settings for WebRTC and DNS prefetching; the window
    // needs neither.
    #[cfg(target_os = "linux")]
    window.with_webview(|webview| {
        use webkit2gtk::{SettingsExt, WebViewExt};
        if let Some(settings) = webview.inner().settings() {
            settings.set_enable_webrtc(false);
            settings.set_enable_dns_prefetching(false);
        }
    })?;
    Ok(window)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn stranded_tracks_windows_until_they_show_dagu() {
        let stranded = Stranded::default();

        assert!(stranded.note("dagu-0", Shown::Unavailable));
        assert!(!stranded.note("dagu-0", Shown::Unavailable));
        assert!(stranded.note("dagu-1", Shown::Unavailable));
        assert!(!stranded.note("dagu-1", Shown::Dagu));
        stranded.forget("dagu-2");

        assert_eq!(stranded.take(), ["dagu-0"]);
        assert!(stranded.take().is_empty());
    }
}
