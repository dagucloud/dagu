// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The desktop user (RFC 033 §Local transport and the desktop user, Spec
//! 110 Setup and Bind). Once the service of the profile is ready, the first
//! setup creates an administrator over the local socket, with a browser
//! password that the keychain keeps. With existing users, a native dialog
//! asks once for an administrator's password. The binding records whether
//! setup created the user, as the app never changes the password of an
//! account that the user brought.
//!
//! ```text
//! the socket accepts the desktop user? -- yes --> done
//!   | no, also when settings.json records one that is gone
//!   v
//! POST <api>/desktop/setup (account name, browser password)
//!   200 -----------------> record the binding
//!   404 -----------------> no builtin sign-in: the browser shows Dagu
//!   403 Setup is complete -> POST <api>/desktop/bind with the kept password,
//!                           then with what the user types for one of the
//!                           administrators that GET <api>/desktop/
//!                           administrators names, until it binds or the
//!                           user cancels
//! ```

use std::io;
use std::path::Path;
use std::sync::{Mutex, PoisonError};
use std::thread;
use std::time::{Duration, Instant};

use super::prompt::{Typed, Username};
use crate::i18n::{t, tf};
use crate::service::credentials::{self, Store};
use crate::service::{self, Command, State, settings};
use crate::window::{Binding, DesktopRoute, Locator, Refusal};

/// How often the app checks whether the service answers on the local
/// socket: often while it starts, then as often as the tray polls, as while
/// a migration waits for runs.
const READY_POLL: Duration = Duration::from_millis(500);
const READY_QUICKLY: Duration = Duration::from_secs(60);
const READY_LATE_POLL: Duration = Duration::from_secs(10);
/// The username of the administrator that setup creates when the account
/// has no usable name.
const DEFAULT_USERNAME: &str = "admin";
/// The status of a route that the server does not serve: setup and bind
/// under another sign-in than builtin.
const NOT_FOUND: u16 = 404;
/// The status of a setup when the users folder holds a user, and of a bind
/// of a user who is not an enabled administrator.
const FORBIDDEN: u16 = 403;
/// The status of a bind with a wrong username or password.
const UNAUTHORIZED: u16 = 401;

/// Orders the binds of this process, so that a bind after a restart does not
/// race the first one with another browser password.
static BINDING: Mutex<()> = Mutex::new(());

/// Asks for the username of the second argument and a password, explaining
/// the first; None when the user cancels.
pub(super) type Ask<'a> = &'a mut dyn FnMut(&str, &Username) -> io::Result<Option<Typed>>;

/// How a bind ended.
#[derive(Debug, PartialEq, Eq)]
pub(super) enum Bind {
    /// It bound the desktop user with this username.
    Bound(String),
    /// It bound none: the socket accepts one already, the service did not
    /// become ready, or the user cancelled.
    Unbound,
    /// The service has no builtin sign-in, as under basic authentication,
    /// so no desktop user can sign in and only the browser shows Dagu.
    NoSignIn,
}

/// Binds the desktop user of the profile that locator finds, in the
/// Desktop folder desktop, unless the socket accepts one already. keys
/// keeps the browser password, and ask asks for an administrator's
/// password.
pub(super) fn bind(
    desktop: &Path,
    locator: &Locator,
    keys: &dyn Store,
    ask: Ask<'_>,
) -> Result<Bind, String> {
    let accepted = || {
        locator
            .report()
            .is_ok_and(|report| report.refused.is_none())
    };
    if !ready(locator) || accepted() {
        return Ok(Bind::Unbound);
    }
    let _binding = BINDING.lock().unwrap_or_else(PoisonError::into_inner);
    // The profile may have changed meanwhile, which restarts the service.
    if !ready(locator) || accepted() {
        return Ok(Bind::Unbound);
    }
    let Some(profile) = locator.profile_id() else {
        return Ok(Bind::Unbound);
    };
    let username = account_name();
    let password = browser_password(keys, &profile)?;
    let setup = locator.bind_desktop_user(DesktopRoute::Setup, &username, &password);
    let (binding, created) = match setup {
        Ok(binding) => (binding, true),
        Err(Refusal {
            status: NOT_FOUND, ..
        }) => {
            forget_browser_password(keys, &profile);
            return Ok(Bind::NoSignIn);
        }
        // A setup whose answer was lost made the user already.
        Err(Refusal {
            status: FORBIDDEN, ..
        }) => match locator.bind_desktop_user(DesktopRoute::Bind, &username, &password) {
            Ok(binding) => (binding, true),
            Err(Refusal {
                status: UNAUTHORIZED | FORBIDDEN,
                ..
            }) => {
                // The kept password is no user's; the administrator signs
                // in to browsers with their own.
                forget_browser_password(keys, &profile);
                let Some(binding) = bind_administrator(locator, &username, ask)? else {
                    return Ok(Bind::Unbound);
                };
                (binding, false)
            }
            // The kept password may still be the user's; the next start
            // tries again.
            Err(refusal) => return Err(tf("setup.cannotSetUp", &[("err", &refusal.message)])),
        },
        Err(refusal) => return Err(tf("setup.cannotSetUp", &[("err", &refusal.message)])),
    };
    settings::update(&service::settings_file(desktop), |settings| {
        settings::set_desktop_user(settings, &binding.store_id, &binding.user_id, created);
        true
    })
    .map_err(|err| err.to_string())?;
    Ok(Bind::Bound(binding.username))
}

/// Makes the profile `to`, which record writes to the settings file, the
/// desktop profile, which locator then finds. No bind runs meanwhile, so
/// that each binding and browser password goes to the profile it was made
/// for.
pub(super) fn change_profile<T>(
    locator: &Locator,
    to: &str,
    record: impl FnOnce() -> Result<T, String>,
) -> Result<T, String> {
    let _binding = BINDING.lock().unwrap_or_else(PoisonError::into_inner);
    let recorded = record()?;
    locator.set_profile(to);
    Ok(recorded)
}

/// Reports whether the service answers on the local socket and has no
/// migration to wait for, waiting while the host starts, restarts, or runs
/// it and its socket can listen. The OS service manager may start the host
/// after the app, so a host that does not answer yet is waited for during
/// READY_QUICKLY.
pub(super) fn ready(locator: &Locator) -> bool {
    let started = Instant::now();
    loop {
        if locator.verify().is_ok_and(|health| !health.migrating()) {
            return true;
        }
        let quickly = started.elapsed() < READY_QUICKLY;
        let waiting = match service::send(Command::Status) {
            Ok(status) => match status.state {
                State::Starting | State::Stopping => true,
                State::Running => status.socket_error.is_none(),
                State::Stopped | State::Failed => false,
            },
            Err(_) => quickly,
        };
        if !waiting {
            return false;
        }
        thread::sleep(if quickly { READY_POLL } else { READY_LATE_POLL });
    }
}

/// Returns the browser password that keys keeps for the profile `profile`,
/// or keeps a new one first, so that a setup whose answer is lost can still
/// bind with it. Without a keychain, the new password is kept nowhere: the
/// window still signs in, and Settings sets a browser password later.
fn browser_password(keys: &dyn Store, profile: &str) -> Result<String, String> {
    let account = credentials::browser_password(profile);
    let kept = keys.get(&account);
    if let Ok(Some(password)) = kept {
        return Ok(password);
    }
    let password = crate::tray::settings::new_password()?;
    // A keychain that cannot be read may keep a password that a lost setup
    // made; it stays.
    let kept = match kept {
        Ok(_) => keys.set(&account, &password),
        Err(err) => Err(err),
    };
    if let Err(err) = kept {
        eprintln!("Dagu Desktop: the keychain does not keep the browser password: {err}");
    }
    Ok(password)
}

/// Removes the browser password that keys keeps for the profile `profile`,
/// which no user has.
fn forget_browser_password(keys: &dyn Store, profile: &str) {
    if let Err(err) = keys.delete(&credentials::browser_password(profile)) {
        eprintln!("Dagu Desktop: cannot remove the browser password from the keychain: {err}");
    }
}

/// Asks for the username and password of an administrator until a bind
/// succeeds, and returns the binding, or None when the user cancels.
fn bind_administrator(
    locator: &Locator,
    account: &str,
    ask: Ask<'_>,
) -> Result<Option<Binding>, String> {
    // A server of an earlier version names no administrator.
    let administrators = locator.desktop_administrators().unwrap_or_default();
    let (introduction, mut username) = sign_in(&administrators, account);
    let mut message = introduction.clone();
    loop {
        let Some(typed) =
            ask(&message, &username).map_err(|err| tf("setup.cannotAsk", &[("err", &err)]))?
        else {
            return Ok(None);
        };
        match locator.bind_desktop_user(DesktopRoute::Bind, &typed.username, &typed.password) {
            Ok(binding) => return Ok(Some(binding)),
            Err(refusal) => {
                message = format!("{}\n\n{introduction}", refusal.message);
                if let Username::Suggested(suggested) = &mut username {
                    *suggested = typed.username;
                }
            }
        }
    }
}

/// Returns what the sign-in of an administrator says and the username it
/// asks for: the only administrator, else one of administrators, the
/// account's name first, named with the others. Without administrators, as
/// from a server that names none, it suggests account.
fn sign_in(administrators: &[String], account: &str) -> (String, Username) {
    match administrators {
        [] => (
            t("setup.bindMessage").to_owned(),
            Username::Suggested(account.to_owned()),
        ),
        [only] => (
            tf("setup.bindAs", &[("username", only)]),
            Username::Known(only.clone()),
        ),
        _ => {
            let suggested = administrators
                .iter()
                .find(|name| *name == account)
                .unwrap_or(&administrators[0]);
            let message = format!(
                "{}\n\n{}",
                t("setup.bindMessage"),
                tf(
                    "setup.administrators",
                    &[("usernames", &administrators.join(", "))]
                )
            );
            (message, Username::Suggested(suggested.clone()))
        }
    }
}

/// Returns the name of the user's account, the username that setup gives
/// the administrator.
fn account_name() -> String {
    #[cfg(unix)]
    let name = service::account_name().ok();
    #[cfg(windows)]
    let name = std::env::var("USERNAME").ok();
    name.filter(|name| !name.trim().is_empty())
        .unwrap_or_else(|| DEFAULT_USERNAME.to_owned())
}

#[cfg(all(test, unix))]
mod tests {
    use std::fs;

    use serde_json::Value;

    use super::*;
    use crate::service::credentials::Credentials;
    use crate::service::testing::Keys;
    use crate::window::testing::{Desktop, PROFILE, Received};

    fn reply(status: &str, body: &str) -> Vec<u8> {
        format!(
            "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
            body.len()
        )
        .into_bytes()
    }

    const BOUND: &str = r#"{"storeId": "store-1", "userId": "user-1", "username": "alice"}"#;

    /// A users folder without users: setup answers, and the socket accepts
    /// no desktop user.
    fn empty(request: &Received) -> Vec<u8> {
        if request.head.starts_with("POST /api/v1/desktop/setup ") {
            reply("200 OK", BOUND)
        } else {
            reply("500 Internal Server Error", r#"{"message": "unexpected"}"#)
        }
    }

    /// A users folder with users, whose only administrator is alice: only
    /// her password binds.
    fn existing(request: &Received) -> Vec<u8> {
        let body: Value = serde_json::from_slice(&request.body).unwrap_or_default();
        if request.head.starts_with("POST /api/v1/desktop/setup ") {
            reply("403 Forbidden", r#"{"message": "Setup is complete"}"#)
        } else if request
            .head
            .starts_with("GET /api/v1/desktop/administrators ")
        {
            reply("200 OK", r#"{"usernames": ["alice"]}"#)
        } else if body["password"] == "admin-password" {
            reply("200 OK", BOUND)
        } else {
            reply(
                "401 Unauthorized",
                r#"{"message": "Invalid username or password"}"#,
            )
        }
    }

    fn never_asked(_: &str, _: &Username) -> io::Result<Option<Typed>> {
        panic!("the user was asked");
    }

    fn saved(desktop: &Desktop) -> String {
        fs::read_to_string(desktop.dir.0.join("settings.json")).unwrap()
    }

    // The first setup keeps the browser password in the keychain, sends it
    // only to the socket, and records the binding without it.
    #[test]
    fn bind_sets_up_the_first_administrator() {
        let desktop = Desktop::new(PROFILE, empty);
        let keys = Keys::default();

        let bound = bind(&desktop.dir.0, &desktop.locator(), &keys, &mut never_asked).unwrap();

        assert_eq!(bound, Bind::Bound("alice".to_owned()));
        let password = keys
            .get(&credentials::browser_password(PROFILE))
            .unwrap()
            .unwrap();
        let request = desktop
            .received
            .try_iter()
            .find(|request| request.head.starts_with("POST "))
            .unwrap();
        let body: Value = serde_json::from_slice(&request.body).unwrap();
        assert_eq!(body["password"], password.as_str());
        let saved = saved(&desktop);
        assert!(!saved.contains(&password));
        let saved: Value = serde_json::from_str(&saved).unwrap();
        assert_eq!(
            saved["desktopUser"],
            serde_json::json!({"storeId": "store-1", "userId": "user-1", "created": true})
        );

        // A socket that accepts the desktop user asks nothing more.
        let signed_in = Desktop::new(PROFILE, |request| {
            if request.head.starts_with("GET /api/v1/auth/me ") {
                reply("200 OK", "{}")
            } else {
                empty(request)
            }
        });
        assert_eq!(
            bind(
                &signed_in.dir.0,
                &signed_in.locator(),
                &keys,
                &mut never_asked
            )
            .unwrap(),
            Bind::Unbound
        );
        assert!(
            signed_in
                .received
                .try_iter()
                .all(|request| !request.head.starts_with("POST "))
        );
    }

    // A recorded binding that the socket refuses, as when its user is gone,
    // binds again.
    #[test]
    fn bind_replaces_a_refused_binding() {
        let desktop = Desktop::new(PROFILE, empty);
        let path = desktop.dir.0.join("settings.json");
        settings::update(&path, |settings| {
            settings::set_desktop_user(settings, "store-0", "gone", true);
            true
        })
        .unwrap();

        let bound = bind(
            &desktop.dir.0,
            &desktop.locator(),
            &Keys::default(),
            &mut never_asked,
        )
        .unwrap();

        assert_eq!(bound, Bind::Bound("alice".to_owned()));
        let saved: Value = serde_json::from_str(&saved(&desktop)).unwrap();
        assert_eq!(saved["desktopUser"]["userId"], "user-1");
    }

    // With existing users, the user types the password of the only
    // administrator, whom the dialog names, once it is right; the generated
    // password, no user's, leaves the keychain, and the binding records that
    // the app did not create the user.
    #[test]
    fn bind_asks_for_an_administrator() {
        let desktop = Desktop::new(PROFILE, existing);
        let keys = Keys::default();
        let mut asked = Vec::new();
        let mut ask = |message: &str, username: &Username| -> io::Result<Option<Typed>> {
            assert_eq!(username, &Username::Known("alice".to_owned()));
            asked.push(message.to_owned());
            let password = if asked.len() == 1 {
                "wrong"
            } else {
                "admin-password"
            };
            Ok(Some(Typed {
                username: "alice".to_owned(),
                password: password.to_owned(),
            }))
        };

        let bound = bind(&desktop.dir.0, &desktop.locator(), &keys, &mut ask).unwrap();

        assert_eq!(bound, Bind::Bound("alice".to_owned()));
        assert_eq!(asked.len(), 2);
        assert!(
            asked[1].starts_with("Invalid username or password"),
            "{asked:?}"
        );
        assert_eq!(
            keys.get(&credentials::browser_password(PROFILE)).unwrap(),
            None
        );
        let saved = saved(&desktop);
        assert!(!saved.contains("admin-password"));
        let saved: Value = serde_json::from_str(&saved).unwrap();
        assert_eq!(saved["desktopUser"]["created"], false);
    }

    // The sign-in asks for the password of the only administrator, else
    // names them all and suggests the account's own, or the first, and
    // suggests the account's name to a server that names none.
    #[test]
    fn sign_in_names_the_administrators() {
        let names = |names: &[&str]| {
            names
                .iter()
                .map(|name| (*name).to_owned())
                .collect::<Vec<_>>()
        };
        let asked = |administrators: &[&str]| sign_in(&names(administrators), "carol").1;

        assert_eq!(asked(&[]), Username::Suggested("carol".to_owned()));
        assert_eq!(asked(&["alice"]), Username::Known("alice".to_owned()));
        assert_eq!(
            asked(&["alice", "carol"]),
            Username::Suggested("carol".to_owned())
        );
        assert_eq!(
            asked(&["alice", "bob"]),
            Username::Suggested("alice".to_owned())
        );
        let (message, _) = sign_in(&names(&["alice", "bob"]), "carol");
        assert!(message.contains("alice, bob"), "{message}");
    }

    // Under basic authentication the service serves no setup, so the app
    // learns that only the browser shows Dagu, and keeps no password.
    #[test]
    fn bind_finds_no_builtin_sign_in() {
        let desktop = Desktop::new(PROFILE, |_| {
            reply("404 Not Found", r#"{"message": "not found"}"#)
        });
        let keys = Keys::default();

        let bound = bind(&desktop.dir.0, &desktop.locator(), &keys, &mut never_asked).unwrap();

        assert_eq!(bound, Bind::NoSignIn);
        assert_eq!(
            keys.get(&credentials::browser_password(PROFILE)).unwrap(),
            None
        );
    }

    // The locator finds the new profile once the settings file records it.
    #[test]
    fn change_profile_moves_the_locator_once_recorded() {
        let desktop = Desktop::new(PROFILE, empty);
        let locator = desktop.locator();
        let other = "1".repeat(PROFILE.len());

        let failed = change_profile(&locator, &other, || {
            Err::<(), _>("cannot record".to_owned())
        });

        assert_eq!(failed, Err("cannot record".to_owned()));
        assert_eq!(locator.profile_id().as_deref(), Some(PROFILE));

        change_profile(&locator, &other, || Ok(())).unwrap();

        assert_eq!(locator.profile_id(), Some(other));
    }
}
