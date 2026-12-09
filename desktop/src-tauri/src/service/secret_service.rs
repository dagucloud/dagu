// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The Secret Service, the keychain on Linux, as the host reads it. Under
//! lingering the host starts at boot, while the keychain is locked or not
//! running, so it never asks for an unlock, which would wait on a prompt
//! that no display shows. It reads the items that `keyring` keeps for
//! [`Keychain`](super::credentials::Keychain).
//!
//! ```text
//! watch        the subscriptions are in    a login may have gone unseen
//! system bus   SessionNew                  a login, at which PAM unlocks
//! session bus  NameOwnerChanged (secrets)  a Secret Service starts
//!              CollectionChanged           a collection unlocks
//!                    |
//!                    v
//!              changed, now and on each of RECHECKS
//! ```

use std::collections::HashMap;
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, Sender};
use std::thread;
use std::time::Duration;

use dbus::arg::{RefArg, Variant};
use dbus::blocking::Connection;
use dbus::{MessageType, Path};

use super::credentials::{Credentials, KEYCHAIN_SERVICE};

const SECRETS: &str = "org.freedesktop.secrets";
const SECRETS_PATH: &str = "/org/freedesktop/secrets";
const SERVICE: &str = "org.freedesktop.Secret.Service";
const ITEM: &str = "org.freedesktop.Secret.Item";
const SESSION: &str = "org.freedesktop.Secret.Session";
/// The session algorithm that sends secrets unencrypted over the bus, which
/// only the user can reach.
const PLAIN: &str = "plain";
/// The attribute that `keyring` adds to the service and the account of an
/// entry, with the collection that it names by default.
const KEYRING_TARGET: (&str, &str) = ("target", "default");
/// How long a call waits for an answer.
const CALL_TIMEOUT: Duration = Duration::from_secs(5);
/// The signals after which a value may have become readable.
const LOGIN: &str = "type='signal',sender='org.freedesktop.login1',\
    interface='org.freedesktop.login1.Manager',member='SessionNew'";
const SECRETS_STARTED: &str = "type='signal',sender='org.freedesktop.DBus',\
    interface='org.freedesktop.DBus',member='NameOwnerChanged',arg0='org.freedesktop.secrets'";
const COLLECTION_CHANGED: &str = "type='signal',sender='org.freedesktop.secrets',\
    interface='org.freedesktop.Secret.Service',member='CollectionChanged'";
/// The waits between the reads that follow a signal. PAM unlocks the
/// keychain after logind announces the session, and a Secret Service may
/// announce itself before it unlocks, neither with a signal of its own.
const RECHECKS: [Duration; 5] = [
    Duration::from_secs(2),
    Duration::from_secs(4),
    Duration::from_secs(8),
    Duration::from_secs(16),
    Duration::from_secs(32),
];

/// The Secret Service of the user's session bus, read without unlocking.
pub(super) struct SecretService;

/// A secret as the Secret Service sends it: its session, the parameters of
/// the algorithm, the value, and the content type.
type Secret = (Path<'static>, Vec<u8>, Vec<u8>, String);

impl Credentials for SecretService {
    /// A value in a locked collection, or a Secret Service that does not
    /// answer, is unreadable. Reading may start a Secret Service.
    fn get(&self, name: &str) -> Result<Option<String>, String> {
        let bus = Connection::new_session()
            .map_err(|err| format!("Cannot reach the session bus: {err}"))?;
        let service = bus.with_proxy(SECRETS, SECRETS_PATH, CALL_TIMEOUT);
        let attributes = HashMap::from([
            ("service", KEYCHAIN_SERVICE),
            ("username", name),
            KEYRING_TARGET,
        ]);
        let (unlocked, locked): (Vec<Path<'static>>, Vec<Path<'static>>) = service
            .method_call(SERVICE, "SearchItems", (attributes,))
            .map_err(|err| format!("Cannot search the Secret Service: {err}"))?;
        let Some(item) = unlocked.into_iter().next() else {
            return if locked.is_empty() {
                Ok(None)
            } else {
                Err("The keychain is locked".to_owned())
            };
        };
        let (_, session): (Variant<Box<dyn RefArg>>, Path<'static>) = service
            .method_call(SERVICE, "OpenSession", (PLAIN, Variant("")))
            .map_err(|err| format!("Cannot open a Secret Service session: {err}"))?;
        let item = bus.with_proxy(SECRETS, item, CALL_TIMEOUT);
        let secret: Result<(Secret,), _> = item.method_call(ITEM, "GetSecret", (session.clone(),));
        let session = bus.with_proxy(SECRETS, session, CALL_TIMEOUT);
        let _: Result<(), _> = session.method_call(SESSION, "Close", ());
        let ((_, _, value, _),) =
            secret.map_err(|err| format!("Cannot read the Secret Service: {err}"))?;
        String::from_utf8(value)
            .map(Some)
            .map_err(|_| "The kept value is not UTF-8".to_owned())
    }

    fn watch(&self, changed: Box<dyn Fn(&dyn Credentials) + Send>) -> bool {
        let (signal, signals) = mpsc::channel();
        let buses = [
            (Connection::new_system(), &[LOGIN][..]),
            (
                Connection::new_session(),
                &[SECRETS_STARTED, COLLECTION_CHANGED][..],
            ),
        ];
        let mut watching = false;
        for (bus, rules) in buses {
            match bus.and_then(|bus| watch_bus(bus, rules, signal.clone())) {
                Ok(()) => watching = true,
                Err(err) => eprintln!("Dagu Desktop service: cannot watch the keychain: {err}"),
            }
        }
        if watching {
            // A login while the host read the keychain and subscribed sent
            // its signal before the subscription, so the reads start now.
            let _ = signal.send(());
            thread::spawn(move || recheck(&signals, &|| changed(&SecretService)));
        }
        watching
    }
}

/// Sends on signal at each signal of rules on bus, from a thread that
/// lasts while the bus does.
fn watch_bus(bus: Connection, rules: &[&str], signal: Sender<()>) -> Result<(), dbus::Error> {
    for rule in rules {
        bus.add_match_no_cb(rule)?;
    }
    thread::spawn(move || {
        let channel = bus.channel();
        // The signals of the rules go to every listener; the bus addresses
        // its own to this connection.
        while channel.read_write(None).is_ok() {
            while let Some(message) = channel.pop_message() {
                let broadcast =
                    message.msg_type() == MessageType::Signal && message.destination().is_none();
                if broadcast && signal.send(()).is_err() {
                    return;
                }
            }
        }
    });
    Ok(())
}

/// Calls changed at each signal and after each of RECHECKS that follow it,
/// until no bus sends signals. A signal during the waits starts them over.
fn recheck(signals: &Receiver<()>, changed: &dyn Fn()) {
    while signals.recv().is_ok() {
        changed();
        let mut waits = RECHECKS.iter();
        while let Some(&wait) = waits.next() {
            match signals.recv_timeout(wait) {
                Ok(()) => waits = RECHECKS.iter(),
                Err(RecvTimeoutError::Timeout) => {}
                Err(RecvTimeoutError::Disconnected) => return,
            }
            changed();
        }
    }
}
