// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The shell credentials that Dagu Desktop keeps in the OS keychain for the
//! service. They reach `dagu start-all` only through its environment.

/// The keychain service of Dagu Desktop's items. The account of an item is
/// the name of the variable that carries it.
const KEYCHAIN_SERVICE: &str = "Dagu Desktop";
/// The account of the browser password: the password of the desktop user,
/// with which a browser signs in (RFC 033 §Local transport and the desktop
/// user).
pub(crate) const BROWSER_PASSWORD: &str = "browser-password";

/// Finds credentials by the name of the variable that carries them.
pub(crate) trait Credentials: Send {
    /// Returns the value kept for name, or None when none is kept.
    fn get(&self, name: &str) -> Result<Option<String>, String>;
}

/// The OS keychain: the macOS Keychain, the Windows Credential Manager, or
/// the Secret Service on Linux.
pub(crate) struct Keychain;

impl Keychain {
    /// Keeps value for name, in place of any value kept before.
    pub(crate) fn set(&self, name: &str, value: &str) -> Result<(), String> {
        keyring::Entry::new(KEYCHAIN_SERVICE, name)
            .and_then(|entry| entry.set_password(value))
            .map_err(|err| err.to_string())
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
