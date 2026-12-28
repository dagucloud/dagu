// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Notifications on Linux, through the notification server of the desktop
//! on the session bus (Desktop Notifications Specification). One thread
//! owns the connection, since the server tells a click only to the
//! connection that posted the notice. The specification has no permission:
//! a desktop with a notification server shows the notices.

use std::cell::RefCell;
use std::collections::VecDeque;
use std::fs;
use std::io;
use std::path::Path;
use std::rc::Rc;
use std::sync::OnceLock;
use std::sync::mpsc::{self, Receiver, SyncSender, TryRecvError};
use std::thread;
use std::time::Duration;

use dbus::Message;
use dbus::arg::{PropMap, RefArg, Variant};
use dbus::blocking::LocalConnection;
use dbus::message::MatchRule;
use tauri::AppHandle;

use super::{Notice, Permission};
use crate::i18n::t;
use crate::service;

/// The desktop has no settings that turn the notices of the app on.
pub(super) const SETTINGS: Option<&'static str> = None;

const BUS: &str = "org.freedesktop.Notifications";
const PATH: &str = "/org/freedesktop/Notifications";
const APP_NAME: &str = "Dagu Desktop";
/// The icon and the desktop entry of the app, as its packages install them.
const APP_ID: &str = "dagu-desktop";
/// The icon in the theme, where the packages install it.
const THEME_ICON: &str = "/usr/share/icons/hicolor/128x128/apps/dagu-desktop.png";
/// The icon that the app writes in its Desktop folder where no package
/// installed one, as for the AppImage, and its file there.
const ICON: &[u8] = include_bytes!("../../icons/128x128.png");
const ICON_FILE: &str = "icon.png";
/// The action of a click on a notice. A button has the key of its action.
const DEFAULT_ACTION: &str = "default";
const CALL_TIMEOUT: Duration = Duration::from_secs(5);
/// How often the thread takes new notices while it waits for a click.
const CLICK_WAIT: Duration = Duration::from_secs(2);
/// The most notices whose clicks the thread waits for.
const MAX_SHOWN: usize = 100;
/// How long the thread waits to connect to the session bus again after
/// the connection failed, as when the notification server restarts.
const RECONNECT: Duration = Duration::from_secs(10);
/// The most notices that wait for the thread, as while it cannot connect.
/// Beyond it, new notices are dropped.
const MAX_QUEUED: usize = 100;

static NOTICES: OnceLock<SyncSender<Notice>> = OnceLock::new();
/// The icon of the notices: its name in the theme, or the path of its file.
static NOTICE_ICON: OnceLock<String> = OnceLock::new();

/// The shown notices, oldest first, each with its ID on the server.
type Shown = Rc<RefCell<VecDeque<(u32, Notice)>>>;

pub(super) fn setup(app: &AppHandle) {
    let (sender, notices) = mpsc::sync_channel(MAX_QUEUED);
    if NOTICES.set(sender).is_ok() {
        let app = app.clone();
        thread::spawn(move || {
            // A notice that a failed connection could not show waits for
            // the next one.
            let mut unsent = None;
            while let Err(err) = serve(&app, &notices, &mut unsent) {
                eprintln!("Dagu Desktop: notifications stopped: {err}");
                thread::sleep(RECONNECT);
            }
        });
    }
}

pub(super) fn post(notice: &Notice) {
    if let Some(notices) = NOTICES.get() {
        let _ = notices.try_send(notice.clone());
    }
}

pub(super) fn permission() -> Permission {
    let answered = LocalConnection::new_session().and_then(|bus| {
        bus.with_proxy(BUS, PATH, CALL_TIMEOUT)
            .method_call::<(String, String, String, String), _, _, _>(
                BUS,
                "GetServerInformation",
                (),
            )
    });
    match answered {
        Ok(_) => Permission::Allowed,
        Err(_) => Permission::Unavailable,
    }
}

/// Calls answered at once: the desktop asks nothing.
pub(super) fn request(answered: impl FnOnce(bool) + Send + 'static) {
    answered(permission() == Permission::Allowed);
}

pub(super) fn open_settings() -> io::Result<()> {
    Err(io::ErrorKind::Unsupported.into())
}

/// Shows each notice of notices, and opens what a clicked one tells of,
/// until the app exits or the connection fails.
fn serve(
    app: &AppHandle,
    notices: &Receiver<Notice>,
    unsent: &mut Option<Notice>,
) -> Result<(), dbus::Error> {
    let bus = LocalConnection::new_session()?;
    let shown = Shown::default();
    let clicked = Rc::clone(&shown);
    let app = app.clone();
    bus.add_match(
        MatchRule::new_signal(BUS, "ActionInvoked"),
        move |(id, key): (u32, String), _: &LocalConnection, _: &Message| {
            if let Some(notice) = take(&clicked, id) {
                if key == DEFAULT_ACTION {
                    super::open(&app, notice.target);
                } else if let Some(action) = notice
                    .actions
                    .into_iter()
                    .find(|action| action.button() == key)
                {
                    super::act(&app, action);
                }
            }
            true
        },
    )?;
    let closed = Rc::clone(&shown);
    bus.add_match(
        MatchRule::new_signal(BUS, "NotificationClosed"),
        move |(id, _reason): (u32, u32), _: &LocalConnection, _: &Message| {
            take(&closed, id);
            true
        },
    )?;
    if let Some(notice) = unsent.take() {
        keep(&shown, &bus, notice, unsent)?;
    }
    loop {
        // No click comes while no notice shows, so the thread sleeps until
        // the next one.
        if shown.borrow().is_empty() {
            match notices.recv() {
                Ok(notice) => keep(&shown, &bus, notice, unsent)?,
                Err(_) => return Ok(()),
            }
        } else {
            bus.process(CLICK_WAIT)?;
        }
        // The notices that came meanwhile show at once.
        loop {
            match notices.try_recv() {
                Ok(notice) => keep(&shown, &bus, notice, unsent)?,
                Err(TryRecvError::Empty) => break,
                Err(TryRecvError::Disconnected) => return Ok(()),
            }
        }
    }
}

/// Shows notice, and keeps it in shown for its click and buttons. When the
/// connection failed, it keeps notice in unsent and returns the error.
fn keep(
    shown: &Shown,
    bus: &LocalConnection,
    notice: Notice,
    unsent: &mut Option<Notice>,
) -> Result<(), dbus::Error> {
    match show(bus, &notice) {
        Ok(id) => {
            let mut shown = shown.borrow_mut();
            // A server that restarted numbers its notices anew.
            shown.retain(|(shown, _)| *shown != id);
            if shown.len() == MAX_SHOWN {
                shown.pop_front();
            }
            shown.push_back((id, notice));
        }
        Err(err) if !bus.channel().is_connected() => {
            *unsent = Some(notice);
            return Err(err);
        }
        Err(err) => eprintln!("Dagu Desktop: cannot show a notification: {err}"),
    }
    Ok(())
}

/// Removes the notice id from shown, and returns it.
fn take(shown: &Shown, id: u32) -> Option<Notice> {
    let mut shown = shown.borrow_mut();
    let index = shown.iter().position(|(shown, _)| *shown == id)?;
    shown.remove(index).map(|(_, notice)| notice)
}

/// Shows notice, and returns its ID on the server.
fn show(bus: &LocalConnection, notice: &Notice) -> Result<u32, dbus::Error> {
    let mut hints = PropMap::new();
    let entry: Box<dyn RefArg> = Box::new(APP_ID.to_owned());
    hints.insert("desktop-entry".to_owned(), Variant(entry));
    // The actions are pairs of a key and a label.
    let mut actions = vec![DEFAULT_ACTION, t("notify.open")];
    for action in &notice.actions {
        actions.extend([action.button(), action.label()]);
    }
    let (id,): (u32,) = bus.with_proxy(BUS, PATH, CALL_TIMEOUT).method_call(
        BUS,
        "Notify",
        (
            APP_NAME,
            0u32,
            icon(),
            notice.title.as_str(),
            escape(&notice.body),
            actions,
            hints,
            // The server decides how long the notice shows.
            -1i32,
        ),
    )?;
    Ok(id)
}

/// Returns the icon of the notices: the one of the theme that the packages
/// install, else the app's own, which it writes in its Desktop folder.
fn icon() -> &'static str {
    NOTICE_ICON.get_or_init(|| {
        if Path::new(THEME_ICON).exists() {
            return APP_ID.to_owned();
        }
        own_icon().unwrap_or_else(|| APP_ID.to_owned())
    })
}

/// Writes the app's icon in its Desktop folder unless it is there, and
/// returns the path of the file.
fn own_icon() -> Option<String> {
    own_icon_in(&service::desktop_folder().ok()?)
}

/// Writes the app's icon in folder unless it is there, and returns the path
/// of the file.
fn own_icon_in(folder: &Path) -> Option<String> {
    let path = folder.join(ICON_FILE);
    if fs::read(&path).ok().as_deref() != Some(ICON) {
        service::write_private(&path, ICON).ok()?;
    }
    path.into_os_string().into_string().ok()
}

/// Escapes text for a body, which a server may read as markup.
fn escape(text: &str) -> String {
    text.replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;")
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::service::testing::TestDir;

    // The app writes its icon where no package installed one, keeps a file
    // that holds it, and replaces one that holds other bytes.
    #[test]
    fn own_icon_writes_the_icon_once() {
        let dir = TestDir::new();
        let path = own_icon_in(&dir.0).unwrap();
        assert_eq!(fs::read(&path).unwrap(), ICON);

        assert_eq!(own_icon_in(&dir.0).unwrap(), path);
        fs::write(&path, b"other").unwrap();
        assert_eq!(own_icon_in(&dir.0).unwrap(), path);
        assert_eq!(fs::read(&path).unwrap(), ICON);
    }
}
