// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The Dagu Desktop window, which shows the web UI of the desktop service
//! over the local socket (RFC 033 §Desktop window).
//!
//! ```text
//! page --- dagu://localhost/... --------> protocol ---+
//!   |      (https://dagu.localhost on Windows)        |
//!   +----- IPC: the stream adapter -----> streams ----+--> checked connection --> <key>.sock
//!   +----- IPC: downloads --------------> downloads --+
//! ```
//!
//! Nothing listens on the network for the window. Pages may call only the
//! commands of the stream adapter and of downloads
//! (`capabilities/window.json`), and reach other origins only through the
//! default browser.
//!
//! This module also runs the app: the window, the tray and Settings of
//! [`crate::tray`], and the startup of [`crate::startup`].

#[cfg(target_os = "macos")]
pub(crate) mod activation;
mod downloads;
mod http;
#[cfg_attr(unix, path = "os_unix.rs")]
#[cfg_attr(windows, path = "os_windows.rs")]
mod os;
mod policy;
mod protocol;
mod shortcuts;
mod socket;
mod state;
mod streams;
#[cfg(windows)]
mod webview2;

use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, Mutex, OnceLock};
use std::thread;
use std::time::Instant;

use percent_encoding::{AsciiSet, NON_ALPHANUMERIC, utf8_percent_encode};
#[cfg(windows)]
use tauri::webview::ScrollBarStyle;
use tauri::webview::{NewWindowResponse, PageLoadEvent};
use tauri::{
    App, AppHandle, Manager, Url, WebviewUrl, WebviewWindow, WebviewWindowBuilder, WindowEvent, Wry,
};

use crate::{startup, tray};
use policy::Destination;
pub(crate) use policy::{ask, chose, open, reveal};
#[cfg(test)]
pub(crate) use socket::testing;
pub(crate) use socket::{Binding, DesktopRoute, Listed, Locator, Refusal, Report};
#[cfg(target_os = "macos")]
pub(crate) use state::{Zoom, zoom};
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
/// Where the buttons of the window start on macOS: in the middle of the first
/// row of a page that covers the title bar, which is 44 points high.
#[cfg(target_os = "macos")]
const WINDOW_BUTTONS: tauri::LogicalPosition<f64> = tauri::LogicalPosition::new(16.0, 24.0);

/// The start of the label of each window of Dagu, which the capability of
/// the stream adapter names.
const LABEL_PREFIX: &str = "dagu-";

/// Numbers the windows of Dagu.
static NEXT_WINDOW: AtomicU32 = AtomicU32::new(0);

/// The first window can open before the background service starts.
static STARTED: OnceLock<Instant> = OnceLock::new();

/// The page that the next window of Dagu opens, in place of the start page.
static FIRST_PAGE: Mutex<Option<String>> = Mutex::new(None);

/// The characters that a segment of a page's path escapes.
const PATH_SEGMENT: &AsciiSet = &NON_ALPHANUMERIC
    .remove(b'-')
    .remove(b'.')
    .remove(b'_')
    .remove(b'~');

/// The node whose runs the app follows. A run link names it, so that the UI
/// reads the run there whichever node the user chose.
const RUN_NODE: &str = "local";
/// What a run link asks the UI to show: the step that waits or failed, as
/// the run is when the link opens.
const RUN_FOCUS: &str = "attention";

/// Goes to the page __PATH__ as a link of the UI does, without a reload that
/// would lose unsaved edits. React Router reads the entry it finds on
/// popstate, as after Back, so the entry has the shape of its own.
const GO_TO_PAGE: &str = r"(() => {
  const to = __PATH__;
  if (location.pathname + location.search === to) return;
  const state = history.state;
  const idx = state && typeof state.idx === 'number' ? state.idx + 1 : 0;
  history.pushState({ usr: null, key: Math.random().toString(36).slice(2, 10), idx }, '', to);
  window.dispatchEvent(new PopStateEvent('popstate', { state: history.state }));
})();";

/// Runs the app until the user quits it from the tray, or closes its last
/// window when it has no tray. With hidden, it starts in the tray without a
/// window.
pub(crate) fn run(hidden: bool) {
    #[cfg(windows)]
    webview2::clear_arguments_variable();
    let settings = crate::service::desktop_folder()
        .and_then(|desktop| {
            crate::service::settings::read(&crate::service::settings_file(&desktop))
        })
        .unwrap_or_default();
    crate::i18n::init(settings.locale.as_deref());
    let hands_over = settings.hands_over(env!("CARGO_PKG_VERSION"));
    let builder = tauri::Builder::default();
    #[cfg(target_os = "macos")]
    let builder = builder.menu(shortcuts::menu);
    #[cfg_attr(not(target_os = "macos"), allow(unused_mut))]
    let mut app = build(
        builder
            // A second start of the app opens Dagu as the first shows it.
            .plugin(tauri_plugin_single_instance::init(|app, args, _| {
                if !args.iter().any(|arg| arg == tray::HIDDEN) {
                    let app = app.clone();
                    thread::spawn(move || startup::open(&app));
                }
            }))
            .plugin(crate::update::plugin())
            .setup(move |app| {
                let installed = crate::update::setup(app.handle());
                STARTED.get_or_init(Instant::now);
                // A restart for an update leaves the window as it was.
                let hidden = installed.as_ref().map_or(hidden, |update| !update.window);
                // Without a tray, nothing but the window shows the app.
                let hidden = tray::setup(app.handle()) && hidden;
                // The start replaces the Dagu that answers now.
                if hands_over {
                    app.state::<Arc<Locator>>().hold_pages();
                }
                if !hidden {
                    show(app.handle());
                }
                #[cfg(target_os = "macos")]
                if hidden {
                    activation::accessory();
                }
                crate::notify::setup(app.handle());
                crate::runs::watch(app.handle());
                crate::update::start(app.handle());
                let handle = app.handle().clone();
                thread::spawn(move || startup::begin(&handle));
                #[cfg(unix)]
                thread::spawn(crate::tools::refresh);
                Ok(())
            }),
    );
    // Keep login launches in the menu bar until a window opens.
    #[cfg(target_os = "macos")]
    if hidden {
        app.set_activation_policy(tauri::ActivationPolicy::Accessory);
    }
    app.run(tray::on_run_event);
}

/// Builds the app from builder, with the custom protocol and the commands
/// of the window and the app, and the closing of each page's streams.
pub(crate) fn build(builder: tauri::Builder<Wry>) -> App<Wry> {
    let locator = Arc::new(Locator::open());
    let open_streams = Arc::new(Streams::default());
    let protocol_locator = Arc::clone(&locator);
    let (loading, closing) = (Arc::clone(&open_streams), Arc::clone(&open_streams));
    builder
        .manage(locator)
        .manage(shortcuts::Shortcuts::load())
        .manage(state::WindowState::load())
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
            streams::post_stream,
            streams::pull_stream,
            downloads::save_download,
            downloads::save_file,
            shortcuts::read_shortcuts,
            shortcuts::save_shortcuts,
            state::cover_title_bar,
            state::set_appearance,
            state::zoom_page,
            tray::settings::read_settings,
            tray::settings::save_startup,
            tray::settings::set_schedules_paused,
            tray::settings::save_port,
            tray::settings::save_coordinator,
            tray::settings::save_open_links_without_asking,
            tray::settings::show_peer_token,
            tray::settings::show_browser_password,
            tray::settings::change_browser_password,
            tray::settings::remove_app,
            tray::settings::show_notices,
            tray::settings::show_shortcuts,
            crate::i18n::read_messages,
            crate::i18n::set_locale,
            crate::update::update_app,
            crate::update::show_update,
            crate::update::follow_update,
            crate::update::leave_update,
            crate::update::dismiss_update,
            crate::notify::read_notifications,
            crate::notify::set_up_notifications,
            crate::notify::set_notified,
            crate::notify::set_muted,
            startup::switch::switch_profile,
            startup::switch::show_profile_path,
            startup::welcome::read_welcome,
            startup::welcome::keep_credentials,
            #[cfg(unix)]
            crate::tools::cli::install_cli,
            crate::tools::mcp::set_up_mcp_client,
            crate::tools::mcp::read_mcp_clients,
            #[cfg(feature = "probe")]
            crate::probe::probe,
        ])
        .on_page_load(move |webview, payload| {
            if matches!(payload.event(), PageLoadEvent::Started) {
                loading.close_page(webview.label());
                crate::update::leave(webview.app_handle(), webview.label());
                return;
            }
            #[cfg(windows)]
            webview2::loaded(&webview.window(), payload.url());
            if webview.label().starts_with(LABEL_PREFIX) || webview.label() == "welcome" {
                let _ = webview.eval(webview.state::<shortcuts::Shortcuts>().script());
            }
        })
        .on_window_event(move |window, event| {
            #[cfg(target_os = "macos")]
            if window.label() == "shortcuts" {
                shortcuts::on_window_event(window.app_handle(), event);
            }
            if window.label().starts_with(LABEL_PREFIX) {
                match event {
                    WindowEvent::CloseRequested { .. } | WindowEvent::Focused(false) => {
                        state::keep_frame(window);
                    }
                    WindowEvent::Moved(_) | WindowEvent::Resized(_) => {
                        state::keep_frame_at_rest(window);
                    }
                    _ => {}
                }
            }
            if matches!(event, WindowEvent::Destroyed) {
                closing.close_page(window.label());
                crate::update::leave(window.app_handle(), window.label());
            }
        })
        .build(tauri::generate_context!())
        .expect("Dagu Desktop failed to start")
}

/// Shows the menus again in the language of the app: the tray's, and on
/// macOS the menu bar of the windows.
pub(crate) fn relabel(app: &AppHandle) {
    crate::tray::relabel(app);
    #[cfg(target_os = "macos")]
    if crate::tray::shown(app) {
        // The menu bar leaves its keys to the panel that records them.
        let records = app
            .get_webview_window("shortcuts")
            .is_some_and(|window| window.is_focused().unwrap_or(false));
        let menu = if records {
            crate::tray::app_menu(app, |_, _| None)
        } else {
            shortcuts::menu(app)
        };
        if let Err(err) = menu.and_then(|menu| app.set_menu(menu)) {
            eprintln!("Dagu Desktop: cannot update the menu bar: {err}");
        }
    }
}

/// Tells the pages of the Dagu windows the language of the app, which their
/// web UI then shows.
pub(crate) fn tell_locale(app: &AppHandle, locale: &str) {
    let detail = serde_json::to_string(locale).expect("a string is JSON");
    let script =
        format!("window.dispatchEvent(new CustomEvent('dagu:locale', {{ detail: {detail} }}))");
    for (label, window) in app.webview_windows() {
        if label.starts_with(LABEL_PREFIX) {
            let _ = window.eval(&script);
        }
    }
}

/// Shows the window of Dagu, and opens one when none is open.
pub(crate) fn show(app: &AppHandle) {
    let open = dagu_window(app);
    // WebView2 shows a new window once its runtime check passes.
    #[cfg(windows)]
    if open.is_none() {
        if let Err(err) = webview2::open(app, &app.state::<Arc<Locator>>()) {
            eprintln!("Dagu Desktop: cannot open the window: {err}");
        }
        return;
    }
    let shown = present(open, || {
        open_window(app, WebviewUrl::CustomProtocol(first_url()), true)
    });
    if let Err(err) = shown {
        eprintln!("Dagu Desktop: cannot open the window: {err}");
    }
}

/// Shows the page of the run dag_run_id of the DAG name of the namespace in
/// the window of Dagu, at the step that needs the user. The link names the
/// namespace, so that the UI opens the run there whichever namespace the user
/// chose.
pub(crate) fn show_run(app: &AppHandle, namespace: &str, name: &str, dag_run_id: &str) {
    let page = format!(
        "/dag-runs/{}/{}?namespace={}&remoteNode={RUN_NODE}&focus={RUN_FOCUS}",
        utf8_percent_encode(name, PATH_SEGMENT),
        utf8_percent_encode(dag_run_id, PATH_SEGMENT),
        utf8_percent_encode(namespace, NON_ALPHANUMERIC)
    );
    show_page(app, &page);
}

/// Shows the activity of Dagu, which lists the runs that need the user, in
/// the namespace that the user last chose.
pub(crate) fn show_activity(app: &AppHandle) {
    // The overview at / opens the tab the user last chose, which may not
    // list runs.
    show_page(app, "/dashboard");
}

/// Shows page, a path under the base path of the server, in the window of
/// Dagu, and opens Dagu at that page when no window shows Dagu yet. While
/// the service starts, as during a restart, it waits for the service.
fn show_page(app: &AppHandle, page: &str) {
    let locator = app.state::<Arc<Locator>>();
    let base_path = match locator.base_path() {
        Ok(base_path) => base_path,
        Err(_) => {
            // Opening Dagu waits for the service, or says why it is not
            // available.
            startup::open(app);
            let Ok(base_path) = locator.base_path() else {
                return;
            };
            base_path
        }
    };
    let path = format!("{}{page}", base_path.trim_end_matches('/'));
    match dagu_window(app) {
        Some(window) if window.url().is_ok_and(|url| is_window_url(&url)) => {
            let path = serde_json::to_string(&path).expect("a string is JSON");
            if let Err(err) = window.eval(GO_TO_PAGE.replace("__PATH__", &path)) {
                eprintln!("Dagu Desktop: cannot show {page}: {err}");
            }
            show(app);
        }
        // A window that loads no page of Dagu yet, as WebView2 before its
        // runtime check, opens the page first.
        _ => {
            *FIRST_PAGE.lock().unwrap() = Some(path);
            startup::open(app);
        }
    }
}

/// Returns an open window of Dagu.
fn dagu_window(app: &AppHandle) -> Option<WebviewWindow> {
    dagu_windows(app).next()
}

fn dagu_windows(app: &AppHandle) -> impl Iterator<Item = WebviewWindow> {
    app.webview_windows()
        .into_iter()
        .filter_map(|(label, window)| label.starts_with(LABEL_PREFIX).then_some(window))
}

/// Opens one more window of Dagu, at the start page.
#[cfg(target_os = "macos")]
pub(crate) fn open_another(app: &AppHandle) {
    if let Err(err) = open_window(app, WebviewUrl::CustomProtocol(start_url()), true) {
        eprintln!("Dagu Desktop: cannot open a window: {err}");
    }
}

/// Brings window to the front of every app, or the one that open opens when
/// window is None.
pub(crate) fn present(
    window: Option<WebviewWindow>,
    open: impl FnOnce() -> tauri::Result<WebviewWindow>,
) -> tauri::Result<()> {
    let window = match window {
        Some(window) => window,
        None => open()?,
    };
    // Restore the Dock, app switcher and menu before requesting focus.
    #[cfg(target_os = "macos")]
    window.run_on_main_thread(activation::regular)?;
    let _ = window.unminimize();
    let _ = window.show();
    let _ = window.set_focus();
    Ok(())
}

/// Wakes waiting splash pages without interrupting an already loaded UI.
pub(crate) fn refresh_splash(app: &AppHandle) {
    for (label, window) in app.webview_windows() {
        if label.starts_with(LABEL_PREFIX) {
            let _ = window.eval("window.dispatchEvent(new Event('dagu:startup'))");
        }
    }
}

/// Reports whether a window of Dagu is open.
pub(crate) fn is_open(app: &AppHandle) -> bool {
    app.webview_windows()
        .keys()
        .any(|label| label.starts_with(LABEL_PREFIX))
}

/// Reports whether a window of Dagu has the focus.
pub(crate) fn is_focused(app: &AppHandle) -> bool {
    app.webview_windows().iter().any(|(label, window)| {
        label.starts_with(LABEL_PREFIX) && window.is_focused().unwrap_or(false)
    })
}

/// Opens the start page in each window of Dagu, as when Dagu serves another
/// profile, whose pages differ.
pub(crate) fn open_start_page(app: &AppHandle) {
    for (label, window) in app.webview_windows() {
        if label.starts_with(LABEL_PREFIX) {
            let _ = window.navigate(start_url());
        }
    }
}

/// Closes each window of Dagu, as when none can sign in.
pub(crate) fn close(app: &AppHandle) {
    for (label, window) in app.webview_windows() {
        if label.starts_with(LABEL_PREFIX) {
            let _ = window.close();
        }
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
        // The thin scroll bars of Windows 11 in place of the classic ones.
        .scroll_bar_style(ScrollBarStyle::FluentOverlay)
}

/// Returns the address of the start page of the window.
fn start_url() -> Url {
    Url::parse(&format!("{ORIGIN}/")).expect("the origin is a URL")
}

/// Returns the address that a new window opens: the page that a click on a
/// run asked for, or the start page.
fn first_url() -> Url {
    FIRST_PAGE
        .lock()
        .unwrap()
        .take()
        .and_then(|path| Url::parse(&format!("{ORIGIN}{path}")).ok())
        .unwrap_or_else(start_url)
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
    let appearance = app.state::<state::WindowState>().appearance();
    let open = dagu_windows(app).max_by_key(|window| window.is_focused().unwrap_or(false));
    let builder = WebviewWindowBuilder::new(app, label, url)
        .title(TITLE)
        .inner_size(SIZE.0, SIZE.1)
        .min_inner_size(MIN_SIZE.0, MIN_SIZE.1)
        .prevent_overflow()
        .center()
        // It shows once it has its place.
        .visible(false)
        .devtools(cfg!(debug_assertions))
        // Tauri's handler takes file drops from the page on every platform,
        // and the app uses none of its events: the page gets HTML5 drops.
        .disable_drag_drop_handler()
        .initialization_script(
            BRIDGE
                .replace("__ORIGIN__", &origin)
                .replace(
                    "__LOCALE__",
                    &serde_json::to_string(crate::i18n::locale()).expect("a string is JSON"),
                )
                .replace(
                    "/* desktop keys */",
                    include_str!("../../../splash/keys.js"),
                ),
        )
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
    // The title bar continues the sidebar. The page stays below it until it
    // covers it itself, so that a UI of another version than the app fits too.
    #[cfg(target_os = "macos")]
    let builder = {
        let builder = builder
            .title_bar_style(tauri::TitleBarStyle::Transparent)
            .traffic_light_position(WINDOW_BUTTONS)
            .hidden_title(true);
        match appearance.title_bar() {
            Some(color) => builder.background_color(color),
            None => builder,
        }
    };
    #[cfg(not(target_os = "macos"))]
    let builder = builder.theme(appearance.theme);
    // The probe of a test build runs its scenario in each page.
    #[cfg(feature = "probe")]
    let builder = builder.initialization_script(crate::probe::SCRIPT);
    #[cfg(windows)]
    let builder = shared_settings(builder);
    let window = builder.build()?;
    if let Err(err) = state::restore(&window, open.as_ref()) {
        eprintln!("Dagu Desktop: cannot place the window: {err}");
    }
    if visible {
        window.show()?;
    }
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
