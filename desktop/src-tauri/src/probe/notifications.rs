// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The notification server of the probe on Linux: it stands in for the
//! desktop's on the session bus of the probe, keeps each notice that the
//! app shows, and clicks one when the scenario asks, as a person would.
//!
//! ```text
//! app --- Notify ----------------------> server (kept notices)
//!     <-- ActionInvoked (id, default) --  click, which the scenario asks
//! ```

use std::path::Path;
use std::sync::mpsc::{self, Receiver, Sender};
use std::sync::{Arc, Mutex, PoisonError};
use std::thread;
use std::time::{Duration, Instant};

use dbus::arg::{PropMap, RefArg};
use dbus::blocking::Connection;
use dbus::channel::{MatchingReceiver, Sender as _};
use dbus::message::MatchRule;
use dbus::{Message, MessageType};
use serde_json::{Value, json};

const BUS: &str = "org.freedesktop.Notifications";
const PATH: &str = "/org/freedesktop/Notifications";
/// How long the server waits for the bus between its clicks.
const WAIT: Duration = Duration::from_millis(200);
const POLL: Duration = Duration::from_millis(250);

/// A notice that the app showed.
struct Shown {
    id: u32,
    app_name: String,
    app_icon: String,
    summary: String,
    body: String,
    actions: Vec<String>,
    desktop_entry: Option<String>,
}

/// The server, which runs until the probe exits.
pub(super) struct Server {
    shown: Arc<Mutex<Vec<Shown>>>,
    clicks: Mutex<Sender<u32>>,
}

impl Server {
    /// Takes the name of the notification server on the session bus, and
    /// serves it on a thread.
    pub(super) fn start() -> Result<Self, String> {
        let bus = Connection::new_session()
            .map_err(|err| format!("Cannot connect to the session bus: {err}"))?;
        bus.request_name(BUS, false, true, true)
            .map_err(|err| format!("Cannot take the name {BUS}: {err}"))?;
        let shown = Arc::new(Mutex::new(Vec::new()));
        let (clicks, clicked) = mpsc::channel();
        let kept = Arc::clone(&shown);
        thread::spawn(move || serve(&bus, &kept, &clicked));
        Ok(Self {
            shown,
            clicks: Mutex::new(clicks),
        })
    }

    /// Waits up to timeout for a notice whose summary is summary, and
    /// returns it, or None when none came.
    pub(super) fn notified(&self, summary: &str, timeout: Duration) -> Option<Value> {
        let deadline = Instant::now() + timeout;
        loop {
            {
                let shown = self.shown.lock().unwrap_or_else(PoisonError::into_inner);
                if let Some(notice) = shown.iter().find(|notice| notice.summary == summary) {
                    return Some(json!({
                        "id": notice.id,
                        "appName": notice.app_name,
                        "appIcon": notice.app_icon,
                        // An icon that is not a name of the theme is a file.
                        "appIconFile": Path::new(&notice.app_icon).is_file(),
                        "summary": notice.summary,
                        "body": notice.body,
                        "actions": notice.actions,
                        "desktopEntry": notice.desktop_entry,
                    }));
                }
            }
            if Instant::now() >= deadline {
                return None;
            }
            thread::sleep(POLL);
        }
    }

    /// Clicks the notice id, as a person who clicks its body.
    pub(super) fn click(&self, id: u32) -> Result<(), String> {
        self.clicks
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .send(id)
            .map_err(|_| "The notification server stopped".to_owned())
    }
}

/// Answers the calls of the specification that the app makes, and sends
/// the clicks.
fn serve(bus: &Connection, shown: &Arc<Mutex<Vec<Shown>>>, clicked: &Receiver<u32>) {
    let kept = Arc::clone(shown);
    let mut next_id = 0u32;
    bus.start_receive(
        MatchRule::new_method_call(),
        Box::new(move |call: Message, bus: &Connection| {
            if call.msg_type() == MessageType::MethodCall
                && call.interface().as_deref() == Some(BUS)
            {
                let _ = bus.send(answer(&call, &kept, &mut next_id));
            }
            true
        }),
    );
    loop {
        if bus.process(WAIT).is_err() {
            return;
        }
        while let Ok(id) = clicked.try_recv() {
            let Ok(signal) = Message::new_signal(PATH, BUS, "ActionInvoked") else {
                continue;
            };
            let _ = bus.send(signal.append2(id, "default"));
        }
    }
}

/// Returns the reply to call, a method of the specification.
fn answer(call: &Message, shown: &Mutex<Vec<Shown>>, next_id: &mut u32) -> Message {
    match call.member().as_deref() {
        Some("GetServerInformation") => call
            .method_return()
            .append3("probe", "Dagu", "1")
            .append1("1.2"),
        Some("GetCapabilities") => call.method_return().append1(vec!["actions", "body"]),
        Some("Notify") => {
            *next_id += 1;
            if let Some(notice) = read_notify(call, *next_id) {
                shown
                    .lock()
                    .unwrap_or_else(PoisonError::into_inner)
                    .push(notice);
            }
            call.method_return().append1(*next_id)
        }
        Some("CloseNotification") => call.method_return(),
        _ => call.error(
            &"org.freedesktop.DBus.Error.UnknownMethod".into(),
            c"The probe does not serve this method",
        ),
    }
}

/// Reads the notice of a Notify call, which the server numbers id.
fn read_notify(call: &Message, id: u32) -> Option<Shown> {
    let (app_name, _replaces, app_icon, summary, body, actions, hints, _timeout): (
        String,
        u32,
        String,
        String,
        String,
        Vec<String>,
        PropMap,
        i32,
    ) = call.read_all().ok()?;
    let desktop_entry = hints
        .get("desktop-entry")
        .and_then(|entry| entry.0.as_str())
        .map(str::to_owned);
    Some(Shown {
        id,
        app_name,
        app_icon,
        summary,
        body,
        actions,
        desktop_entry,
    })
}
