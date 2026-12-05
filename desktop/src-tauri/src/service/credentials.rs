// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The shell credentials that Dagu Desktop keeps in the OS keychain for the
//! service. They reach `dagu start-all` only through its environment.

/// The keychain service of Dagu Desktop's items. The account of an item is
/// the name of the variable that carries it.
const KEYCHAIN_SERVICE: &str = "Dagu Desktop";

/// Finds credentials by the name of the variable that carries them.
pub(super) trait Credentials: Send {
    /// Returns the value kept for name, or None when none is kept.
    fn get(&self, name: &str) -> Result<Option<String>, String>;
}

/// The OS keychain: the macOS Keychain, the Windows Credential Manager, or
/// the Secret Service on Linux.
pub(super) struct Keychain;

impl Credentials for Keychain {
    fn get(&self, name: &str) -> Result<Option<String>, String> {
        match keyring::Entry::new(KEYCHAIN_SERVICE, name).and_then(|entry| entry.get_password()) {
            Ok(value) => Ok(Some(value)),
            Err(keyring::Error::NoEntry) => Ok(None),
            Err(err) => Err(err.to_string()),
        }
    }
}
