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

use std::sync::Arc;
use std::sync::atomic::{AtomicU32, Ordering};
use std::thread;

use tauri::webview::{NewWindowResponse, PageLoadEvent};
use tauri::{AppHandle, Url, WebviewUrl, WebviewWindow, WebviewWindowBuilder, WindowEvent};

use policy::Destination;
use socket::Locator;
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

/// Numbers the windows, whose labels the capability of the stream adapter
/// names.
static NEXT_WINDOW: AtomicU32 = AtomicU32::new(0);

/// Runs the app until the user closes its last window.
pub(crate) fn run() {
    #[cfg(windows)]
    webview2::clear_arguments_variable();
    let locator = Arc::new(Locator::open());
    let open_streams = Arc::new(Streams::default());
    let protocol_locator = Arc::clone(&locator);
    let (loading, closing) = (Arc::clone(&open_streams), Arc::clone(&open_streams));
    tauri::Builder::default()
        .manage(Arc::clone(&locator))
        .manage(open_streams)
        .register_asynchronous_uri_scheme_protocol(SCHEME, move |_, request, responder| {
            let locator = Arc::clone(&protocol_locator);
            thread::spawn(move || responder.respond(protocol::answer(&locator, &request)));
        })
        .invoke_handler(tauri::generate_handler![
            streams::open_event_source,
            streams::open_web_socket,
            streams::send_web_socket,
            streams::close_stream,
        ])
        .on_page_load(move |webview, payload| {
            if matches!(payload.event(), PageLoadEvent::Started) {
                loading.close_page(webview.label());
            }
        })
        .on_window_event(move |window, event| {
            if matches!(event, WindowEvent::Destroyed) {
                closing.close_page(window.label());
            }
        })
        .setup(move |app| {
            #[cfg(windows)]
            webview2::open(app.handle(), &locator)?;
            #[cfg(not(windows))]
            open_window(app.handle(), WebviewUrl::CustomProtocol(start_url()), true)?;
            Ok(())
        })
        .run(tauri::generate_context!())
        .expect("Dagu Desktop failed to start");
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
    let label = format!("dagu-{}", NEXT_WINDOW.fetch_add(1, Ordering::Relaxed));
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
    let builder = builder
        .use_https_scheme(true)
        .additional_browser_args(webview2::BROWSER_ARGUMENTS);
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
