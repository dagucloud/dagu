// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The tray icon and its menu, which show how Dagu is and hold the app's
//! controls, and Settings (RFC 033 §Everyday use). Without a tray, as on
//! GNOME without an indicator extension, the window's menu bar holds the
//! same controls.
//!
//! ```text
//! poller, every 10 s and after each action or change of the runs
//!   |--- status ----------> service host (IPC)
//!   |--- health ----------> server (local socket), unless the host stopped it
//!   |--- scheduler pause -> server, as the desktop user, while Dagu runs
//!   |--- runs ------------> the watcher's runs that need the user (crate::runs)
//!   v
//! view: web UI and scheduler states, pause, failures, runs --> menu and tooltip
//! ```

mod icons;
mod login;
mod port;
#[cfg(target_os = "macos")]
mod quit_event;
pub(crate) mod settings;
mod status;

use std::fs;
use std::io;
use std::net::{Ipv4Addr, TcpListener};
use std::path::{Path, PathBuf};
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, Sender};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant, SystemTime};

use rfd::MessageButtons;
use serde_json::{Map, Value};
use tauri::menu::{
    IconMenuItem, IsMenuItem, Menu, MenuEvent, MenuItem, PredefinedMenuItem, Submenu,
};
use tauri::tray::TrayIconBuilder;
use tauri::{AppHandle, Manager, RunEvent, Wry};

use crate::i18n::{t, tf};
use crate::notify::{self, Target};
use crate::runs::{Attention, Run};
use crate::service::{self, Command, Registration, State, Status};
use crate::startup;
use crate::update::{self, Offer};
#[cfg(target_os = "macos")]
use crate::window::Zoom;
use crate::window::{self, Locator};
use icons::Icon;
pub(crate) use port::listens;
use status::{Control, Observation, View, Web};

/// The argument with which the app starts in the tray, without a window.
pub(crate) const HIDDEN: &str = "--hidden";
const TRAY: &str = "dagu";
const TOOLTIP: &str = "Dagu Desktop";
/// How often the app asks the host and the server how Dagu is.
const POLL: Duration = Duration::from_secs(10);
/// How long a restart waits for the new service, and how often it asks.
const RESTART_WAIT: Duration = Duration::from_secs(60);
const RESTART_POLL: Duration = Duration::from_millis(500);
/// Where Dagu releases are, until the app updates itself.
const RELEASES: &str = "https://github.com/dagucloud/dagu/releases";
/// The most runs that a submenu of runs lists.
const MAX_LISTED_RUNS: usize = 10;

// The IDs of the menu items.
const OPEN: &str = "open";
const PAUSE: &str = "pause";
const RESUME: &str = "resume";
const START: &str = "start";
const RETRY: &str = "retry";
const OTHER_PORT: &str = "other-port";
const DATA_FOLDER: &str = "data-folder";
const LOGS: &str = "logs";
const UPDATES: &str = "updates";
const PREVIOUS_RELEASE: &str = "previous-release";
/// The folder of the data folder where Dagu journals a state migration.
const MIGRATION_JOURNAL: &str = "migration";
const RESTART_TO_UPDATE: &str = "restart-to-update";
const SWITCH: &str = "switch";
const ALLOW: &str = "allow-login-items";
const SETTINGS: &str = "settings";
const USE_SHELL_PROFILE: &str = "use-shell-profile";
const SHORTCUTS: &str = "shortcuts";
const QUIT: &str = "quit";
#[cfg(target_os = "macos")]
const CLOSE_WINDOWS: &str = "close-windows";
#[cfg(target_os = "macos")]
const NEW_WINDOW: &str = "new-window";
#[cfg(target_os = "macos")]
const ACTUAL_SIZE: &str = "actual-size";
#[cfg(target_os = "macos")]
const ZOOM_IN: &str = "zoom-in";
#[cfg(target_os = "macos")]
const ZOOM_OUT: &str = "zoom-out";
const SHOW_ALL_WAITING: &str = "show-all-waiting";
const SHOW_ALL_FAILED: &str = "show-all-failed";
/// The start of the ID of an item that opens a run, which the text of its
/// target follows (notify::Target::text).
const RUN_ITEM: &str = "target\n";

/// The tray of the app, which the app manages.
struct Tray {
    /// Whether the tray icon shows. Without it, the window's menu bar holds
    /// the controls.
    shown: bool,
    /// What the menu shows.
    view: Mutex<View>,
    /// Asks the poller to poll at once.
    poll: Sender<()>,
    /// Another Dagu that serves the profile without the local socket.
    other: Mutex<Option<OtherServer>>,
    /// How the OS service manager runs the host for this app.
    registration: Mutex<Registration>,
    /// The runs that need the user, as the watcher last found them.
    runs: Mutex<Attention>,
}

/// A server of the profile that another Dagu runs, which the app leaves
/// alone and offers to open in the browser.
struct OtherServer {
    url: String,
    pid: u32,
    /// Its private discovery record, which it keeps while it serves.
    record: PathBuf,
    /// The ID of the profile that it serves.
    profile: Option<String>,
}

/// Adds the tray icon to app, or the same controls to the menu bar of its
/// windows when the desktop shows no tray, and starts polling. It returns
/// whether the tray icon shows.
pub(crate) fn setup(app: &AppHandle) -> bool {
    let view = View::default();
    let shown = tray_available()
        && add_tray(app, &view)
            .inspect_err(|err| eprintln!("Dagu Desktop: cannot add the tray icon: {err}"))
            .is_ok();
    if !shown && let Err(err) = menu(app, &view, true).and_then(|menu| app.set_menu(menu)) {
        eprintln!("Dagu Desktop: cannot add the menu: {err}");
    }
    let (poll, polls) = mpsc::channel();
    app.manage(Tray {
        shown,
        view: Mutex::new(view),
        poll,
        other: Mutex::default(),
        registration: Mutex::default(),
        runs: Mutex::default(),
    });
    app.on_menu_event(on_menu_event);
    #[cfg(target_os = "macos")]
    quit_event::route(app);
    let poller = app.clone();
    thread::spawn(move || run_poller(&poller, &polls));
    shown
}

/// Reports whether the tray icon of app shows.
pub(crate) fn shown(app: &AppHandle) -> bool {
    app.try_state::<Tray>().is_some_and(|tray| tray.shown)
}

/// Shows that another Dagu, the process pid, serves the profile at url
/// without the local socket, and shows its address while its
/// discovery record, at record, remains, until the process ends (RFC 033
/// §Existing Dagu install).
pub(crate) fn show_other_server(app: &AppHandle, url: String, pid: u32, record: PathBuf) {
    let profile = app.state::<Arc<Locator>>().profile_id();
    *app.state::<Tray>().other.lock().unwrap() = Some(OtherServer {
        url,
        pid,
        record,
        profile,
    });
    poll_now(app);
}

/// Refreshes the login item after registration creates the stable AppImage
/// link. Order the refresh with edits in Settings.
pub(crate) fn show_registration(app: &AppHandle, registration: Registration) {
    let tray = app.state::<Tray>();
    let mut current = tray.registration.lock().unwrap();
    *current = registration;
    if !matches!(registration, Registration::Other(_))
        && let Some(settings) = read_settings()
        && let Err(err) = login::apply(settings.startup)
    {
        eprintln!("Dagu Desktop: cannot update the login item: {err}");
    }
    drop(current);
    poll_now(app);
}

/// Lists runs, the runs that need the user, in the menu while Dagu runs.
pub(crate) fn show_runs(app: &AppHandle, runs: Attention) {
    let tray = app.state::<Tray>();
    let mut current = tray.runs.lock().unwrap();
    if *current != runs {
        *current = runs;
        drop(current);
        poll_now(app);
    }
}

/// Handles the events of the app that concern the tray.
pub(crate) fn on_run_event(app: &AppHandle, event: RunEvent) {
    match event {
        // Closing the last window leaves the app in the tray; Quit exits.
        RunEvent::ExitRequested {
            code: None, api, ..
        } if shown(app) => {
            api.prevent_exit();
            #[cfg(target_os = "macos")]
            window::activation::accessory();
        }
        #[cfg(target_os = "macos")]
        RunEvent::MainEventsCleared => window::activation::keep(),
        #[cfg(target_os = "macos")]
        RunEvent::Reopen { .. } => {
            let app = app.clone();
            thread::spawn(move || startup::open(&app));
        }
        _ => {}
    }
}

/// Reports whether the desktop shows tray icons. On Linux, tray icons need
/// a StatusNotifierWatcher on the session bus, which GNOME has only with an
/// indicator extension.
#[cfg(target_os = "linux")]
fn tray_available() -> bool {
    const BUS: &str = "org.freedesktop.DBus";
    let Ok(bus) = dbus::blocking::Connection::new_session() else {
        return false;
    };
    bus.with_proxy(BUS, "/org/freedesktop/DBus", Duration::from_secs(2))
        .method_call(BUS, "NameHasOwner", ("org.kde.StatusNotifierWatcher",))
        .is_ok_and(|(owned,): (bool,)| owned)
}

#[cfg(not(target_os = "linux"))]
fn tray_available() -> bool {
    true
}

fn add_tray(app: &AppHandle, view: &View) -> tauri::Result<()> {
    let builder = TrayIconBuilder::with_id(TRAY)
        .tooltip(tooltip(view))
        .menu(&menu(app, view, false)?);
    // macOS draws a template icon in the colors of the menu bar; other OSes
    // draw it as it is.
    builder
        .icon_templated(icons::tray(view.paused == Some(true))?)
        .build(app)?;
    Ok(())
}

fn tooltip(view: &View) -> String {
    let schedules = view.schedules_line().map(|(line, _)| line.to_owned());
    let lines: Vec<String> = [
        Some(view.status().1.to_owned()),
        schedules,
        view.runs_line(),
    ]
    .into_iter()
    .flatten()
    .collect();
    format!("{TOOLTIP}: {}", lines.join(t("status.join")))
}

/// Returns the menu that shows view: the tray's, or with in_window, the
/// menu bar of the windows, which holds the items in a submenu.
fn menu(app: &AppHandle, view: &View, in_window: bool) -> tauri::Result<Menu<Wry>> {
    let (menu, submenu) = (Menu::new(app)?, Submenu::new(app, "Dagu", true)?);
    if in_window {
        menu.append(&submenu)?;
    }
    let add = |item: &dyn IsMenuItem<Wry>| {
        if in_window {
            submenu.append(item)
        } else {
            menu.append(item)
        }
    };
    let item = |id: &str, text: &str, enabled: bool| {
        add(&MenuItem::with_id(app, id, text, enabled, None::<&str>)?)
    };
    let action = |id: &str, text: &str, enabled: bool, icon: Icon| {
        add(&icons::action(app, id, text, enabled, icon)?)
    };
    let line = |text: &str| add(&MenuItem::new(app, text, false, None::<&str>)?);
    let separator = || add(&PredefinedMenuItem::separator(app)?);
    let (dot, status) = view.status();
    add(&IconMenuItem::new(
        app,
        status,
        false,
        Some(icons::dot(dot)),
        None::<&str>,
    )?)?;
    if let Some((schedules, paused)) = view.schedules_line() {
        match paused {
            Some(true) => add(&icons::note(app, schedules, Icon::Pause)?)?,
            Some(false) => add(&icons::note(app, schedules, Icon::Play)?)?,
            None => line(schedules)?,
        }
    }
    for notice in &view.notices {
        line(notice)?;
    }
    if view.port_failed {
        item(RETRY, t("tray.retry"), true)?;
        item(OTHER_PORT, t("tray.otherPort"), true)?;
    }
    if let Some(previous) = &view.previous_release {
        item(
            PREVIOUS_RELEASE,
            &tf("tray.getRelease", &[("version", previous)]),
            true,
        )?;
    }
    if let Registration::Other(_) = view.registration {
        item(SWITCH, t("tray.switch"), true)?;
    }
    if view.registration == Registration::NeedsApproval {
        item(ALLOW, t("tray.allowLogin"), true)?;
    }
    // Dagu runs while the app runs, and Quit stops it. Only a service that
    // keeps failing waits for the user to try again.
    if view.control == Some(Control::Start) && !view.port_failed {
        item(START, t("tray.retry"), true)?;
    }
    // The order follows Docker Desktop's: open the app, its settings and
    // troubleshooting, what needs the user, then the controls and Quit.
    separator()?;
    action(OPEN, t("tray.open"), true, Icon::AppWindow)?;
    separator()?;
    item(SETTINGS, t("tray.settings"), true)?;
    if view.separate {
        item(USE_SHELL_PROFILE, t("tray.useShellProfile"), true)?;
    }
    add(&Submenu::with_items(
        app,
        t("tray.troubleshoot"),
        true,
        &[
            &MenuItem::with_id(app, LOGS, t("tray.showLogs"), true, None::<&str>)?,
            &MenuItem::with_id(
                app,
                DATA_FOLDER,
                t("tray.openDataFolder"),
                view.data_dir.is_some(),
                None::<&str>,
            )?,
        ],
    )?)?;
    let runs = [
        (
            t("tray.waitingForApproval"),
            SHOW_ALL_WAITING,
            &view.runs.waiting,
        ),
        (t("tray.failedRuns"), SHOW_ALL_FAILED, &view.runs.failed),
    ];
    if runs.iter().any(|(_, _, runs)| !runs.is_empty()) {
        separator()?;
    }
    for (label, show_all, runs) in runs {
        if !runs.is_empty() {
            add(&runs_menu(app, label, show_all, runs)?)?;
        }
    }
    separator()?;
    line(&tf(
        "tray.version",
        &[("version", &app.package_info().version)],
    ))?;
    match &view.update {
        Offer::Restart(version) => {
            item(
                RESTART_TO_UPDATE,
                &tf("tray.restartToUpdate", &[("version", version)]),
                true,
            )?;
        }
        Offer::PackageManager(manager) => line(&tf("tray.updateWith", &[("manager", manager)]))?,
        Offer::Releases | Offer::Check => item(UPDATES, t("tray.checkForUpdates"), true)?,
        // A click shows how far it is in the window.
        Offer::Checking => item(UPDATES, t("tray.checkingForUpdates"), true)?,
        Offer::Downloading(version) => item(
            UPDATES,
            &tf("tray.downloadingUpdate", &[("version", version)]),
            true,
        )?,
        Offer::Installing(version) => {
            line(&tf("tray.installingUpdate", &[("version", version)]))?;
        }
    }
    match view.paused {
        Some(true) => action(RESUME, t("tray.resumeSchedules"), true, Icon::Play)?,
        paused => action(
            PAUSE,
            t("tray.pauseSchedules"),
            paused.is_some(),
            Icon::Pause,
        )?,
    }
    // The tray's Quit stops Dagu; the window's only ends the app.
    let quit = if !in_window {
        t("tray.quit")
    } else if view.registration == Registration::WhileOpen {
        t("tray.quitStopsDagu")
    } else {
        t("tray.quitKeepsDagu")
    };
    action(QUIT, quit, true, Icon::Power)?;
    Ok(menu)
}

/// Returns the submenu label of runs, with how many there are. Each item
/// opens its run; show_all is the ID of the item that opens Dagu when more
/// runs need the user than the submenu lists.
fn runs_menu(
    app: &AppHandle,
    label: &str,
    show_all: &str,
    runs: &[Run],
) -> tauri::Result<Submenu<Wry>> {
    let submenu = Submenu::new(app, format!("{label} ({})", runs.len()), true)?;
    for run in runs.iter().take(MAX_LISTED_RUNS) {
        let text = match &run.step {
            Some(step) => format!("{} — {step}", run.label),
            None => run.label.clone(),
        };
        // A menu reads & as the mark of a mnemonic, and && as an &.
        let text = text.replace('&', "&&");
        submenu.append(&MenuItem::with_id(
            app,
            run_item(run),
            text,
            true,
            None::<&str>,
        )?)?;
    }
    if runs.len() > MAX_LISTED_RUNS {
        submenu.append(&PredefinedMenuItem::separator(app)?)?;
        submenu.append(&MenuItem::with_id(
            app,
            show_all,
            t("tray.showAll"),
            true,
            None::<&str>,
        )?)?;
    }
    Ok(submenu)
}

/// Returns the ID of the item that opens run.
fn run_item(run: &Run) -> String {
    let target = Target::Run {
        namespace: run.namespace.clone(),
        name: run.name.clone(),
        dag_run_id: run.dag_run_id.clone(),
    };
    format!("{RUN_ITEM}{}", target.text())
}

/// Returns what the item id opens, or None when it opens no run.
fn item_target(id: &str) -> Option<Target> {
    Target::read(id.strip_prefix(RUN_ITEM)?)
}

/// Returns the macOS app menu. Cmd+Q closes all windows and leaves the
/// menu bar icon running until the user quits from its menu. key returns the
/// key of an item by the item's name and its default key, or None for an item
/// that has none now.
#[cfg(target_os = "macos")]
pub(crate) fn app_menu(
    app: &AppHandle,
    key: impl Fn(&str, &str) -> Option<String>,
) -> tauri::Result<Menu<Wry>> {
    Menu::with_items(
        app,
        &[
            &Submenu::with_items(
                app,
                app.package_info().name.clone(),
                true,
                &[
                    &PredefinedMenuItem::about(app, Some(t("menu.about")), None)?,
                    &MenuItem::with_id(
                        app,
                        UPDATES,
                        t("tray.checkForUpdates"),
                        true,
                        None::<&str>,
                    )?,
                    &PredefinedMenuItem::separator(app)?,
                    &MenuItem::with_id(
                        app,
                        SETTINGS,
                        t("tray.settings"),
                        true,
                        key("settings", "Meta+,"),
                    )?,
                    &PredefinedMenuItem::separator(app)?,
                    &PredefinedMenuItem::hide(app, Some(t("menu.hide")))?,
                    &MenuItem::with_id(
                        app,
                        CLOSE_WINDOWS,
                        t("menu.closeAllWindows"),
                        true,
                        Some("CmdOrCtrl+Q"),
                    )?,
                ],
            )?,
            &Submenu::with_items(
                app,
                t("menu.file"),
                true,
                &[
                    &MenuItem::with_id(
                        app,
                        NEW_WINDOW,
                        t("menu.newWindow"),
                        true,
                        key(NEW_WINDOW, "Meta+N"),
                    )?,
                    &PredefinedMenuItem::separator(app)?,
                    &PredefinedMenuItem::close_window(app, Some(t("menu.closeWindow")))?,
                ],
            )?,
            &Submenu::with_items(
                app,
                t("menu.edit"),
                true,
                &[
                    &PredefinedMenuItem::undo(app, Some(t("menu.undo")))?,
                    &PredefinedMenuItem::redo(app, Some(t("menu.redo")))?,
                    &PredefinedMenuItem::cut(app, Some(t("menu.cut")))?,
                    &PredefinedMenuItem::copy(app, Some(t("menu.copy")))?,
                    &PredefinedMenuItem::paste(app, Some(t("menu.paste")))?,
                    &PredefinedMenuItem::select_all(app, Some(t("menu.selectAll")))?,
                ],
            )?,
            &Submenu::with_items(
                app,
                t("menu.view"),
                true,
                &[
                    &MenuItem::with_id(
                        app,
                        ACTUAL_SIZE,
                        t("menu.actualSize"),
                        true,
                        key(ACTUAL_SIZE, "Meta+0"),
                    )?,
                    &MenuItem::with_id(
                        app,
                        ZOOM_IN,
                        t("menu.zoomIn"),
                        true,
                        key(ZOOM_IN, "Meta+="),
                    )?,
                    &MenuItem::with_id(
                        app,
                        ZOOM_OUT,
                        t("menu.zoomOut"),
                        true,
                        key(ZOOM_OUT, "Meta+-"),
                    )?,
                    &PredefinedMenuItem::separator(app)?,
                    &PredefinedMenuItem::fullscreen(app, Some(t("menu.fullScreen")))?,
                ],
            )?,
            &Submenu::with_items(
                app,
                t("menu.window"),
                true,
                &[&PredefinedMenuItem::minimize(
                    app,
                    Some(t("menu.minimize")),
                )?],
            )?,
            &Submenu::with_items(
                app,
                t("menu.help"),
                true,
                &[&MenuItem::with_id(
                    app,
                    SHORTCUTS,
                    t("tray.shortcuts"),
                    true,
                    key("help", "Meta+/"),
                )?],
            )?,
        ],
    )
}

/// Polls every POLL, and at once when asked, until the app exits.
/// Reports whether Dagu may have journaled a state migration in data_dir
/// since time. A migration can start and end between two polls, and an
/// unknown data folder may hold one.
fn journaled_since(data_dir: Option<&Path>, time: SystemTime) -> bool {
    let Some(data_dir) = data_dir else {
        return true;
    };
    match fs::metadata(data_dir.join(MIGRATION_JOURNAL)).and_then(|meta| meta.modified()) {
        Ok(modified) => modified >= time,
        Err(err) => err.kind() != io::ErrorKind::NotFound,
    }
}

fn run_poller(app: &AppHandle, polls: &Receiver<()>) {
    let locator = Arc::clone(&app.state::<Arc<Locator>>());
    let tray = app.state::<Tray>();
    let mut holders = port::Holders::default();
    // Whether the server may have migrated its data since this app's
    // handoff, and whether Dagu became ready after it.
    let (mut migrated, mut settled) = (false, false);
    loop {
        let other = {
            let mut other = tray.other.lock().unwrap();
            // It no longer concerns the app once the app runs another
            // profile.
            if other.as_ref().is_some_and(|other| {
                !service::process_runs(other.pid) || other.profile != locator.profile_id()
            }) {
                *other = None;
            }
            // A server that has migrated its state removes its record while
            // it opens its own listeners, then writes it again.
            other
                .as_ref()
                .filter(|other| other.record.exists())
                .map(|other| other.url.clone())
        };
        #[cfg(target_os = "macos")]
        recheck_approval(&tray.registration);
        let registration = *tray.registration.lock().unwrap();
        let mut view = observe(&locator, &mut holders, other.as_deref(), registration);
        if let Some(handoff) = service::handoff().filter(|_| !settled) {
            settled = view.web == Web::Ready;
            migrated |= view.migrating
                || journaled_since(view.data_dir.as_deref().map(Path::new), handoff.time);
            let overdue = handoff.at.elapsed() >= status::HANDOFF_READY;
            status::after_handoff(&mut view, &handoff.previous, overdue, migrated);
        }
        if view.web == Web::Ready {
            view.runs = tray.runs.lock().unwrap().clone();
        }
        view.update = update::offer(app);
        view.notices.extend(update::failure(app));
        show_view(app, view);
        if let Err(RecvTimeoutError::Disconnected) = polls.recv_timeout(POLL) {
            return;
        }
    }
}

/// Registers the service again once the user allowed it in Login Items, so
/// that launchd runs its host.
#[cfg(target_os = "macos")]
fn recheck_approval(registration: &Mutex<Registration>) {
    let waiting = *registration.lock().unwrap() == Registration::NeedsApproval;
    if waiting
        && !service::agent::needs_approval()
        && let Ok(registered) = service::agent::register()
    {
        *registration.lock().unwrap() = registered;
    }
}

/// Asks the host and the server how Dagu is. other is the address of
/// another Dagu that serves the profile without the local socket, and
/// registration how the OS service manager runs the host.
fn observe(
    locator: &Locator,
    holders: &mut port::Holders,
    other: Option<&str>,
    registration: Registration,
) -> View {
    let settings = read_settings();
    let host = service::send(Command::Status);
    // A stopped service has no server to ask, but another Dagu may serve
    // the profile while the host does not answer.
    let server = match &host {
        Ok(status) if matches!(status.state, State::Stopped | State::Failed) => None,
        _ => locator.report().ok(),
    };
    let port = settings.as_ref().and_then(|settings| settings.port);
    let holder = match (&host, port) {
        (Ok(status), Some(port)) if status.url.is_none() && status.tcp_error.is_some() => {
            holders.find(status.instance_id.as_deref().unwrap_or_default(), port)
        }
        _ => None,
    };
    let mut view = status::describe(&Observation {
        host: host.as_ref().map_err(String::as_str),
        server: server.as_ref(),
        port,
        holder: holder.as_deref(),
        data_dir: settings.as_ref().and_then(|settings| settings.data_dir()),
        other,
        registration,
    });
    view.separate = settings
        .as_ref()
        .is_some_and(startup::switch::runs_separate);
    // Health does not report the scheduler pause, which Pause and Resume
    // need only while Dagu runs, and which only the desktop user reads.
    if view.web == Web::Ready && server.is_some_and(|server| server.refused.is_none()) {
        view.paused = locator.scheduler_paused().ok();
    }
    view
}

/// Shows the menu and the tooltip again in the language of the app.
pub(crate) fn relabel(app: &AppHandle) {
    let tray = app.state::<Tray>();
    let view = tray.view.lock().unwrap().clone();
    let shown = if tray.shown {
        let Some(icon) = app.tray_by_id(TRAY) else {
            return;
        };
        menu(app, &view, false)
            .and_then(|menu| icon.set_menu(Some(menu)))
            .and_then(|()| icon.set_tooltip(Some(tooltip(&view))))
    } else {
        menu(app, &view, true).and_then(|menu| app.set_menu(menu).map(drop))
    };
    if let Err(err) = shown {
        eprintln!("Dagu Desktop: cannot update the menu: {err}");
    }
    // The notices of the view were written in the language before.
    poll_now(app);
}

/// Shows view in the menu and the tooltip, when it changed.
fn show_view(app: &AppHandle, view: View) {
    let tray = app.state::<Tray>();
    if *tray.view.lock().unwrap() == view {
        return;
    }
    let shown = if tray.shown {
        let Some(icon) = app.tray_by_id(TRAY) else {
            return;
        };
        let badge = |paused: bool| -> tauri::Result<()> {
            if paused == (tray.view.lock().unwrap().paused == Some(true)) {
                return Ok(());
            }
            icon.set_icon_templated(Some(icons::tray(paused)?))
        };
        let replaced = replace_menu(app, &view);
        // An open menu keeps what it shows, and a later poll shows view.
        if let Ok(false) = replaced {
            return;
        }
        replaced
            .and_then(|_| icon.set_tooltip(Some(tooltip(&view))))
            .and_then(|()| badge(view.paused == Some(true)))
    } else {
        menu(app, &view, true).and_then(|menu| app.set_menu(menu).map(drop))
    };
    match shown {
        // The menu holds what the view says; a failed update is tried again.
        Ok(()) => *tray.view.lock().unwrap() = view,
        Err(err) => eprintln!("Dagu Desktop: cannot update the menu: {err}"),
    }
}

/// Gives the tray icon the menu that shows view, and returns whether it
/// did. It does not while a menu is open: the menu that it replaces closes
/// as it goes, also when that is the open one.
fn replace_menu(app: &AppHandle, view: &View) -> tauri::Result<bool> {
    let (handle, view) = (app.clone(), view.clone());
    let (sender, replaced) = mpsc::channel();
    // The main thread handles the clicks that open a menu, so none opens
    // between the check and the swap.
    app.run_on_main_thread(move || {
        let result = match handle.tray_by_id(TRAY) {
            Some(icon) if !menu_open() => menu(&handle, &view, false)
                .and_then(|menu| icon.set_menu(Some(menu)))
                .map(|()| true),
            _ => Ok(false),
        };
        let _ = sender.send(result);
    })?;
    replaced
        .recv()
        .map_err(|_| tauri::Error::FailedToReceiveMessage)?
}

/// Reports, on the main thread, whether a menu of the app is open: AppKit
/// tracks one in the event tracking mode of the run loop, as it does a
/// drag.
#[cfg(target_os = "macos")]
fn menu_open() -> bool {
    // SAFETY: AppKit, which the app links, defines the constant.
    let tracking = unsafe { objc2_app_kit::NSEventTrackingRunLoopMode };
    objc2_foundation::NSRunLoop::currentRunLoop()
        .currentMode()
        .is_some_and(|mode| mode.isEqualToString(tracking))
}

#[cfg(not(target_os = "macos"))]
fn menu_open() -> bool {
    false
}

fn on_menu_event(app: &AppHandle, event: MenuEvent) {
    let (app, id) = (app.clone(), event.id().as_ref().to_owned());
    // The actions wait for the host, a dialog, or a window.
    thread::spawn(move || {
        if let Err(err) = act(&app, &id) {
            tell(&app, err);
        }
    });
}

fn act(app: &AppHandle, id: &str) -> Result<(), String> {
    if let Some(target) = item_target(id) {
        notify::show(app, &target);
        return Ok(());
    }
    let view = app.state::<Tray>().view.lock().unwrap().clone();
    match id {
        OPEN => startup::open(app),
        SHOW_ALL_WAITING | SHOW_ALL_FAILED => window::show_activity(app),
        START => {
            service::send(Command::Start)?;
            poll_now(app);
        }
        PAUSE | RESUME => set_schedules_paused(app, id == PAUSE)?,
        RETRY => {
            restart()?;
            poll_now(app);
        }
        OTHER_PORT => {
            let port = TcpListener::bind((Ipv4Addr::LOCALHOST, 0))
                .and_then(|listener| listener.local_addr())
                .map_err(|err| tf("error.noFreePort", &[("err", &err)]))?
                .port();
            save(|settings| service::settings::set_port(settings, port))?;
            restart()?;
            poll_now(app);
        }
        DATA_FOLDER => {
            if let Some(data) = view.data_dir {
                window::open(data).map_err(|err| tf("error.openDataFolder", &[("err", &err)]))?;
            }
        }
        LOGS => {
            let desktop = service::desktop_folder()
                .map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
            window::open(service::log_file(&desktop))
                .map_err(|err| tf("error.openLogs", &[("err", &err)]))?;
        }
        PREVIOUS_RELEASE => {
            let previous = app
                .state::<Tray>()
                .view
                .lock()
                .unwrap()
                .previous_release
                .clone();
            if let Some(previous) = previous {
                window::open(format!("{RELEASES}/tag/v{previous}"))
                    .map_err(|err| tf("error.openBrowser", &[("err", &err)]))?;
            }
        }
        // An update may have got ready since the menu opened, and only
        // Restart to Update restarts the app.
        UPDATES => update::show(app),
        RESTART_TO_UPDATE => update(app)?,
        #[cfg(target_os = "linux")]
        SWITCH => show_registration(app, service::systemd::switch()?),
        #[cfg(target_os = "macos")]
        ALLOW => service::agent::open_login_items(),
        SETTINGS => settings::open(app),
        USE_SHELL_PROFILE => {
            if let Some(message) = startup::switch::use_shell_profile(app)? {
                tell(app, message);
            }
        }
        SHORTCUTS => settings::open_shortcuts(app),
        QUIT => quit(app),
        #[cfg(target_os = "macos")]
        CLOSE_WINDOWS => close_windows(app),
        #[cfg(target_os = "macos")]
        NEW_WINDOW if window::is_open(app) => window::open_another(app),
        #[cfg(target_os = "macos")]
        NEW_WINDOW => startup::open(app),
        #[cfg(target_os = "macos")]
        ACTUAL_SIZE => window::zoom(app, Zoom::Reset),
        #[cfg(target_os = "macos")]
        ZOOM_IN => window::zoom(app, Zoom::In),
        #[cfg(target_os = "macos")]
        ZOOM_OUT => window::zoom(app, Zoom::Out),
        _ => {}
    }
    Ok(())
}

/// Updates the app: it restarts with a downloaded update, checks for one and
/// shows what it finds, or opens the releases page where the app does not
/// update itself.
fn update(app: &AppHandle) -> Result<(), String> {
    match update::offer(app) {
        Offer::Restart(_) => update::restart(app),
        Offer::Check | Offer::Checking | Offer::Downloading(_) => update::check_now(app),
        Offer::Installing(_) => {}
        Offer::PackageManager(manager) => {
            return Err(tf("tray.updateWith", &[("manager", &manager)]));
        }
        Offer::Releases => {
            window::open(RELEASES).map_err(|err| tf("error.openBrowser", &[("err", &err)]))?;
        }
    }
    Ok(())
}

/// Updates the app as Restart to Update does. A failure shows in a dialog, as
/// from the menu.
pub(crate) fn update_app(app: &AppHandle) {
    if let Err(err) = update(app) {
        tell(app, err);
    }
}

fn set_schedules_paused(app: &AppHandle, paused: bool) -> Result<(), String> {
    let failed = if paused {
        "error.pauseSchedules"
    } else {
        "error.resumeSchedules"
    };
    app.state::<Arc<Locator>>()
        .set_scheduler_paused(paused)
        .map_err(|err| tf(failed, &[("err", &err)]))?;
    poll_now(app);
    Ok(())
}

/// Quits the app. With the tray, it first stops Dagu as Stop does, so that
/// Dagu never runs in the login session without the icon. A Dagu meant to
/// run, also one that restarts or failed, stays stopped until the next
/// start of the app: the settings file records that first, for a host that
/// does not answer yet. Without a tray, it only ends the app.
fn quit(app: &AppHandle) {
    if shown(app) {
        if let Err(err) = save(service::settings::stop_for_quit) {
            tell(app, err);
            return;
        }
        if let Err(err) = service::send(Command::Stop)
            && err != service::NOT_RUNNING
        {
            tell(app, err);
            return;
        }
    }
    app.exit(0);
}

/// Closes every window of the app, which keeps running in the menu bar.
#[cfg(target_os = "macos")]
fn close_windows(app: &AppHandle) {
    for window in app.webview_windows().into_values() {
        let _ = window.close();
    }
}

/// Starts the service again when Quit stopped it, as the app opens. A host
/// that does not answer yet reads the desired state when it starts.
pub(crate) fn start_after_quit() -> Result<(), String> {
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    let mut quit = false;
    service::settings::update(&service::settings_file(&desktop), |settings| {
        quit = service::settings::start_after_quit(settings);
        quit
    })
    .map_err(|err| err.to_string())?;
    if !quit {
        return Ok(());
    }
    match service::send(Command::Start) {
        Err(err) if err != service::NOT_RUNNING => Err(err),
        _ => Ok(()),
    }
}

/// Restarts the service so that it reads its settings again, and returns
/// once the new service runs or RESTART_WAIT passed, or why it fails to
/// start. A stopped service stays stopped, and without a host the settings
/// apply at its next start. Runs in progress keep running.
fn restart() -> Result<(), String> {
    let Some(status) = restart_by(|| service::send(Command::Restart))? else {
        return Ok(());
    };
    match status {
        Status {
            state: State::Failed,
            message,
            ..
        } => Err(tf(
            "error.keepsStopping",
            &[("message", &message.unwrap_or_default())],
        )),
        Status {
            state: State::Running,
            url: None,
            tcp_error: Some(err),
            ..
        } => Err(tf("error.browsersCannotReach", &[("err", &err)])),
        _ => Ok(()),
    }
}

/// Restarts the service with send, which sends the host a restart, and
/// returns the status once the new service started or stopped, or None when
/// no host runs. It fails once RESTART_WAIT passed.
pub(crate) fn restart_by(
    send: impl FnOnce() -> Result<Status, String>,
) -> Result<Option<Status>, String> {
    let before = match service::send(Command::Status) {
        Err(err) if err == service::NOT_RUNNING => return Ok(None),
        before => before?,
    };
    let mut status = send()?;
    let deadline = Instant::now() + RESTART_WAIT;
    while matches!(status.state, State::Stopping | State::Starting)
        || (status.state == State::Running && status.instance_id == before.instance_id)
    {
        if Instant::now() >= deadline {
            return Err(t("error.notRestartedYet").to_owned());
        }
        thread::sleep(RESTART_POLL);
        status = service::send(Command::Status)?;
    }
    Ok(Some(status))
}

/// Applies change to the settings file of the user.
fn save(change: impl FnOnce(&mut Map<String, Value>)) -> Result<(), String> {
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    service::settings::update(&service::settings_file(&desktop), |settings| {
        change(settings);
        true
    })
    .map_err(|err| err.to_string())
}

fn read_settings() -> Option<service::settings::Settings> {
    let desktop = service::desktop_folder().ok()?;
    service::settings::read(&service::settings_file(&desktop)).ok()
}

/// Asks the poller to poll at once. The probe of a test build has none.
pub(crate) fn poll_now(app: &AppHandle) {
    if let Some(tray) = app.try_state::<Tray>() {
        let _ = tray.poll.send(());
    }
}

/// Shows message in a native dialog.
fn tell(app: &AppHandle, message: String) {
    window::ask(app, message, MessageButtons::Ok, |_| {});
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_run_item_opens_its_run() {
        let run = Run {
            namespace: "ops".to_owned(),
            name: "etl-daily".to_owned(),
            label: "etl-daily (Operations)".to_owned(),
            dag_run_id: "019b1f6e-8a2c-7d41".to_owned(),
            step: Some("load".to_owned()),
        };

        assert_eq!(
            item_target(&run_item(&run)),
            Some(Target::Run {
                namespace: "ops".to_owned(),
                name: "etl-daily".to_owned(),
                dag_run_id: "019b1f6e-8a2c-7d41".to_owned(),
            })
        );
        assert_eq!(item_target(OPEN), None);
    }
}
