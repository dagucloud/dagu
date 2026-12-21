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
/// What keep returns for credentials of a profile that is not the desktop
/// profile.
pub(crate) const OTHER_PROFILE: &str = "Dagu Desktop now runs another profile.";
/// The start of the account of each profile's browser password, and the
/// account under which versions before profile switching kept the one of
/// the desktop profile.
const BROWSER_PASSWORD: &str = "browser-password";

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

/// Returns the account of the browser password of the profile `profile`,
/// by profile ID: the password of its desktop user, with which a browser
/// signs in (RFC 033 §Local transport and the desktop user). Each profile
/// has its own desktop user.
pub(crate) fn browser_password(profile: &str) -> String {
    format!("{BROWSER_PASSWORD}.{profile}")
}

/// Makes the browser password that an earlier version kept, under no
/// profile, the one of the profile `profile`, which was the desktop profile
/// then. Only an earlier version writes that item, as after a downgrade, so
/// it is newer than the profile's own and replaces it.
pub(crate) fn adopt_browser_password(keys: &dyn Store, profile: &str) -> Result<(), String> {
    let Some(password) = keys.get(BROWSER_PASSWORD)? else {
        return Ok(());
    };
    keys.set(&browser_password(profile), &password)?;
    keys.delete(BROWSER_PASSWORD)
}

/// Keeps each of credentials, by the name of its variable, with set, and
/// records the names in the settings file at path, so that the service gets
/// them from its next start. Only variables that Dagu reads are kept. When
/// profile names the profile whose shell they come from, by profile ID,
/// they are kept only while it is the desktop profile.
pub(super) fn keep(
    path: &Path,
    profile: Option<&str>,
    credentials: &BTreeMap<String, String>,
    set: impl Fn(&str, &str) -> Result<(), String>,
) -> Result<(), String> {
    if let Some(name) = credentials
        .keys()
        .find(|name| !super::is_dagu_variable(OsStr::new(name)))
    {
        return Err(format!("{name} is not a variable that Dagu reads."));
    }
    let other = |recorded: Option<&str>| profile.is_some_and(|profile| recorded != Some(profile));
    let recorded = settings::read(path).map_err(|err| err.to_string())?;
    if other(recorded.profile.and_then(|recorded| recorded.id).as_deref()) {
        return Err(OTHER_PROFILE.to_owned());
    }
    for (name, value) in credentials {
        set(name, value).map_err(|err| format!("Cannot keep {name} in the keychain: {err}"))?;
    }
    // The profile may change meanwhile; the names go with the one they are of.
    let mut changed = false;
    settings::update(path, |settings| {
        changed = other(settings::profile_id(settings));
        !changed && settings::add_credentials(settings, credentials.keys().map(String::as_str))
    })
    .map_err(|err| err.to_string())?;
    if changed {
        return Err(OTHER_PROFILE.to_owned());
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use std::fs;
    use std::sync::Mutex;

    use serde_json::Value;

    use super::*;
    use crate::service::testing::{Keys, TestDir};

    const SECRET: &str = "secret-value-1";

    // The settings file gets the names alone, and only while the profile
    // that the credentials come from is the desktop profile.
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

        // Credentials of another profile are not kept.
        assert_eq!(
            keep(&path, Some("other"), &credentials, set),
            Err(OTHER_PROFILE.to_owned())
        );
        assert!(kept.lock().unwrap().is_empty());

        keep(&path, Some("p"), &credentials, set).unwrap();

        assert_eq!(kept.lock().unwrap().len(), 2);
        let saved = fs::read_to_string(&path).unwrap();
        assert!(!saved.contains(SECRET));
        let saved: Value = serde_json::from_str(&saved).unwrap();
        assert_eq!(
            saved["profile"]["credentials"],
            serde_json::json!(["DAGU_A", "DAGU_AUTH_TOKEN_SECRET"])
        );
        let other = BTreeMap::from([("HOME".to_owned(), "/".to_owned())]);
        assert!(keep(&path, None, &other, set).is_err());
        assert_eq!(kept.lock().unwrap().len(), 2);
    }

    // The browser password that an earlier version kept becomes the
    // profile's, also over one the profile has: an earlier version writes
    // it only after a downgrade, as when Settings set a new password there.
    #[test]
    fn adopt_the_browser_password_of_an_earlier_version() {
        let keys = Keys::default();
        keys.set(BROWSER_PASSWORD, "kept-before").unwrap();

        adopt_browser_password(&keys, "shell").unwrap();

        let shell = browser_password("shell");
        assert_eq!(keys.get(&shell).unwrap().as_deref(), Some("kept-before"));
        assert_eq!(keys.get(BROWSER_PASSWORD).unwrap(), None);
        keys.set(BROWSER_PASSWORD, "set-after-downgrade").unwrap();

        adopt_browser_password(&keys, "shell").unwrap();

        assert_eq!(
            keys.get(&shell).unwrap().as_deref(),
            Some("set-after-downgrade")
        );
        assert_eq!(keys.get(BROWSER_PASSWORD).unwrap(), None);
    }
}
