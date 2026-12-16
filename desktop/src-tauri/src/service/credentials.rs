// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The shell credentials that Dagu Desktop keeps in the OS keychain for the
//! service. They reach `dagu start-all` only through its environment.

use std::collections::BTreeMap;
use std::ffi::OsStr;
use std::path::Path;

use super::settings;

/// The keychain service of Dagu Desktop's items. The account of an item is
/// the name of the variable that carries it.
pub(super) const KEYCHAIN_SERVICE: &str = "Dagu Desktop";
/// The account of the browser password: the password of the desktop user,
/// with which a browser signs in (RFC 033 §Local transport and the desktop
/// user).
pub(crate) const BROWSER_PASSWORD: &str = "browser-password";

/// What a watch of the keychain calls, with a keychain to read.
type Changed = Box<dyn Fn(&dyn Credentials) + Send>;

/// Finds credentials by the name of the variable that carries them.
pub(crate) trait Credentials: Send {
    /// Returns the value kept for name, or None when none is kept.
    fn get(&self, name: &str) -> Result<Option<String>, String>;

    /// Calls changed, from another thread and with a keychain to read, each
    /// time a value that get could not read may have become readable, and
    /// reports whether it will.
    fn watch(&self, changed: Changed) -> bool {
        let _ = changed;
        false
    }
}

/// Keeps credentials by the name of the variable that carries them.
pub(crate) trait Store: Credentials {
    /// Keeps value for name, in place of any value kept before.
    fn set(&self, name: &str, value: &str) -> Result<(), String>;

    /// Removes the value kept for name, if any.
    fn delete(&self, name: &str) -> Result<(), String>;
}

/// The OS keychain: the macOS Keychain, the Windows Credential Manager, or
/// the Secret Service on Linux.
pub(crate) struct Keychain;

impl Store for Keychain {
    fn set(&self, name: &str, value: &str) -> Result<(), String> {
        keyring::Entry::new(KEYCHAIN_SERVICE, name)
            .and_then(|entry| entry.set_password(value))
            .map_err(|err| err.to_string())
    }

    fn delete(&self, name: &str) -> Result<(), String> {
        match keyring::Entry::new(KEYCHAIN_SERVICE, name)
            .and_then(|entry| entry.delete_credential())
        {
            Ok(()) | Err(keyring::Error::NoEntry) => Ok(()),
            Err(err) => Err(err.to_string()),
        }
    }
}

impl Credentials for Keychain {
    fn get(&self, name: &str) -> Result<Option<String>, String> {
        match keyring::Entry::new(KEYCHAIN_SERVICE, name).and_then(|entry| entry.get_password()) {
            Ok(value) => Ok(Some(value)),
            Err(keyring::Error::NoEntry) => Ok(None),
            Err(err) => Err(err.to_string()),
        }
    }
}

/// Hands the browser password over from the profile `from` to the profile
/// `to`, by profile ID, as the desktop profile changes: each profile has its
/// own desktop user. `from` keeps its password under its own name, and the
/// one that `to` kept, if any, becomes the browser password. It fails when
/// the keychain cannot be read or changed, and the browser password then
/// stays the one of `from`.
pub(crate) fn hand_over_browser_password(
    keys: &dyn Store,
    from: &str,
    to: &str,
) -> Result<(), String> {
    let kept_by = |profile: &str| format!("{BROWSER_PASSWORD}.{profile}");
    let failed =
        |err: String| format!("Cannot hand over the browser password in the keychain: {err}");
    // A password that cannot be read may still be the only copy.
    let current = keys.get(BROWSER_PASSWORD).map_err(failed)?;
    let returning = keys.get(&kept_by(to)).map_err(failed)?;
    match current {
        Some(password) => keys.set(&kept_by(from), &password),
        // A password that from kept before is no longer its user's.
        None => keys.delete(&kept_by(from)),
    }
    .map_err(failed)?;
    match returning {
        Some(password) => {
            keys.set(BROWSER_PASSWORD, &password).map_err(failed)?;
            // A copy that stays is replaced when to is handed over again.
            if let Err(err) = keys.delete(&kept_by(to)) {
                eprintln!(
                    "Dagu Desktop: cannot remove {} from the keychain: {err}",
                    kept_by(to)
                );
            }
        }
        // Setup or bind gives to a password of its own.
        None => keys.delete(BROWSER_PASSWORD).map_err(failed)?,
    }
    Ok(())
}

/// Keeps each of credentials, by the name of its variable, with set, and
/// records the names in the settings file at path, so that the service gets
/// them from its next start. Only variables that Dagu reads are kept.
pub(super) fn keep(
    path: &Path,
    credentials: &BTreeMap<String, String>,
    set: impl Fn(&str, &str) -> Result<(), String>,
) -> Result<(), String> {
    if let Some(name) = credentials
        .keys()
        .find(|name| !super::is_dagu_variable(OsStr::new(name)))
    {
        return Err(format!("{name} is not a variable that Dagu reads."));
    }
    for (name, value) in credentials {
        set(name, value).map_err(|err| format!("Cannot keep {name} in the keychain: {err}"))?;
    }
    settings::update(path, |settings| {
        settings::add_credentials(settings, credentials.keys().map(String::as_str))
    })
    .map_err(|err| err.to_string())
}

#[cfg(test)]
mod tests {
    use std::fs;
    use std::sync::Mutex;

    use serde_json::Value;

    use super::*;
    use crate::service::testing::{Keys, TestDir};

    const SECRET: &str = "secret-value-1";

    #[test]
    fn keep_records_names_only() {
        let dir = TestDir::new();
        let path = dir.0.join("settings.json");
        let before = r#"{"profile": {"id": "p", "credentials": ["DAGU_A"]}}"#;
        fs::write(&path, before).unwrap();
        let kept = Mutex::new(Vec::new());
        let set = |name: &str, value: &str| {
            kept.lock()
                .unwrap()
                .push((name.to_owned(), value.to_owned()));
            Ok(())
        };
        let credentials = BTreeMap::from([
            ("DAGU_A".to_owned(), "a".to_owned()),
            ("DAGU_AUTH_TOKEN_SECRET".to_owned(), SECRET.to_owned()),
        ]);

        keep(&path, &credentials, set).unwrap();

        assert_eq!(kept.lock().unwrap().len(), 2);
        let saved = fs::read_to_string(&path).unwrap();
        assert!(!saved.contains(SECRET));
        let saved: Value = serde_json::from_str(&saved).unwrap();
        assert_eq!(
            saved["profile"]["credentials"],
            serde_json::json!(["DAGU_A", "DAGU_AUTH_TOKEN_SECRET"])
        );
        let other = BTreeMap::from([("HOME".to_owned(), "/".to_owned())]);
        assert!(keep(&path, &other, set).is_err());
        assert_eq!(kept.lock().unwrap().len(), 2);
    }

    // Each profile signs browsers in with its own password: switching away
    // keeps it, and switching back restores it.
    #[test]
    fn browser_password_stays_with_its_profile() {
        let keys = Keys::default();
        keys.set(BROWSER_PASSWORD, "separate-password").unwrap();

        hand_over_browser_password(&keys, "separate", "shell").unwrap();

        assert_eq!(keys.get(BROWSER_PASSWORD).unwrap(), None);
        keys.set(BROWSER_PASSWORD, "shell-password").unwrap();

        hand_over_browser_password(&keys, "shell", "separate").unwrap();

        assert_eq!(
            keys.get(BROWSER_PASSWORD).unwrap().as_deref(),
            Some("separate-password")
        );
        // A profile whose user has no browser password keeps none.
        keys.delete(BROWSER_PASSWORD).unwrap();

        hand_over_browser_password(&keys, "separate", "shell").unwrap();

        assert_eq!(
            keys.get(BROWSER_PASSWORD).unwrap().as_deref(),
            Some("shell-password")
        );
        hand_over_browser_password(&keys, "shell", "separate").unwrap();
        assert_eq!(keys.get(BROWSER_PASSWORD).unwrap(), None);
    }

    /// A keychain that cannot be read, and fails a test that changes it.
    struct Locked;

    impl Credentials for Locked {
        fn get(&self, _: &str) -> Result<Option<String>, String> {
            Err("locked".to_owned())
        }
    }

    impl Store for Locked {
        fn set(&self, name: &str, _: &str) -> Result<(), String> {
            panic!("set {name} in a keychain that cannot be read")
        }

        fn delete(&self, name: &str) -> Result<(), String> {
            panic!("delete {name} from a keychain that cannot be read")
        }
    }

    // A password that cannot be read may be the only copy, so the handover
    // fails before it changes the keychain.
    #[test]
    fn unreadable_browser_password_stays() {
        let err = hand_over_browser_password(&Locked, "shell", "separate").unwrap_err();

        assert!(err.contains("locked"), "{err}");
    }
}
