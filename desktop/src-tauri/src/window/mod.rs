// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The Dagu Desktop window, which shows the web UI of the desktop service
//! over the local socket (RFC 033 §Desktop window).
//!
//! ```text
//! page --- dagu://localhost/... ---> protocol ---> checked connection ---> <key>.sock
//!          (https://dagu.localhost on Windows)
//! ```
//!
//! Nothing listens on the network for the window.

mod http;
#[cfg_attr(unix, path = "os_unix.rs")]
#[cfg_attr(windows, path = "os_windows.rs")]
mod os;
mod protocol;
mod socket;

use std::sync::Arc;
use std::thread;

use tauri::{Url, WebviewUrl, WebviewWindowBuilder};

use socket::Locator;

/// The custom protocol that serves the window's pages.
const SCHEME: &str = "dagu";
/// The origin of the window's pages. WebView2 serves a custom protocol as
/// `https://<name>.localhost`.
#[cfg(not(windows))]
const ORIGIN: &str = "dagu://localhost";
#[cfg(windows)]
const ORIGIN: &str = "https://dagu.localhost";
/// The title of the window.
const TITLE: &str = "Dagu";
/// The label of the window.
const LABEL: &str = "dagu";
/// The size of a new window, and the least it shrinks to.
const SIZE: (f64, f64) = (1280.0, 800.0);
const MIN_SIZE: (f64, f64) = (800.0, 600.0);

/// Runs the app until the user closes its window.
pub(crate) fn run() {
    let locator = Arc::new(Locator::open());
    tauri::Builder::default()
        .register_asynchronous_uri_scheme_protocol(SCHEME, move |_, request, responder| {
            let locator = Arc::clone(&locator);
            thread::spawn(move || responder.respond(protocol::answer(&locator, &request)));
        })
        .setup(|app| {
            let url = WebviewUrl::CustomProtocol(start_url());
            let builder = WebviewWindowBuilder::new(app, LABEL, url)
                .title(TITLE)
                .inner_size(SIZE.0, SIZE.1)
                .min_inner_size(MIN_SIZE.0, MIN_SIZE.1)
                .center();
            #[cfg(windows)]
            let builder = builder.use_https_scheme(true);
            builder.build()?;
            Ok(())
        })
        .run(tauri::generate_context!())
        .expect("Dagu Desktop failed to start");
}

/// Returns the address that the window opens first.
fn start_url() -> Url {
    Url::parse(&format!("{ORIGIN}/")).expect("the origin is a URL")
}
