// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The settings file in the Desktop folder, which the app writes and the
//! host and `dagu` read. It holds no credential.

use std::collections::BTreeMap;
use std::fmt::Display;
use std::fs;
use std::io;
use std::path::Path;

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

const DESIRED_STATE: &str = "desiredState";
const PORT: &str = "port";
const STORE_KEYS: &str = "storeKeys";

/// The members of the settings file that the host reads. `dagu` reads the
/// profile's folders, the desktop user binding, and the store key
/// fingerprints itself (Spec 110).
#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(super) struct Settings {
    #[serde(default)]
    pub(super) desired_state: DesiredState,
    /// The port of the service, which its first start records.
    pub(super) port: Option<u16>,
    #[serde(default)]
    pub(super) coordinator: Coordinator,
    pub(super) profile: Option<Profile>,
}

/// Whether the app wants the service running. Stop lasts across logins.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "lowercase")]
pub(super) enum DesiredState {
    #[default]
    Running,
    Stopped,
}

/// The coordinator choice of Settings.
#[derive(Debug, Default, Deserialize)]
pub(super) struct Coordinator {
    #[serde(default)]
    pub(super) enabled: bool,
}

/// What the host passes the service of the desktop profile.
#[derive(Debug, Default, Deserialize)]
pub(super) struct Profile {
    /// The profile's folders by `paths.*` setting, which `dagu` applies.
    #[serde(default)]
    pub(super) paths: BTreeMap<String, String>,
    /// Non-secret `DAGU_*` settings, by variable name.
    #[serde(default)]
    pub(super) environment: BTreeMap<String, String>,
    /// Names of the variables whose values the OS keychain keeps.
    #[serde(default)]
    pub(super) credentials: Vec<String>,
}

impl Settings {
    /// Returns the data folder that the profile records.
    pub(super) fn data_dir(&self) -> Option<&str> {
        let profile = self.profile.as_ref()?;
        profile.paths.get("paths.data_dir").map(String::as_str)
    }
}

/// Reads the settings file at path. A missing file gives the defaults.
pub(super) fn read(path: &Path) -> io::Result<Settings> {
    match fs::read(path) {
        Ok(data) => serde_json::from_slice(&data).map_err(|err| unreadable(path, err)),
        Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(Settings::default()),
        Err(err) => Err(unreadable(path, err)),
    }
}

/// Applies change to the settings file at path, keeping every member the
/// host does not know. It writes the file only when change reports that it
/// changed something.
pub(super) fn update(
    path: &Path,
    change: impl FnOnce(&mut Map<String, Value>) -> bool,
) -> io::Result<()> {
    let mut settings = read_object(path)?;
    if !change(&mut settings) {
        return Ok(());
    }
    let mut data = serde_json::to_vec_pretty(&settings)?;
    data.push(b'\n');
    super::write_private(path, &data)
}

/// Reads every member of the settings file at path. A missing file gives
/// none.
pub(super) fn read_object(path: &Path) -> io::Result<Map<String, Value>> {
    match fs::read(path) {
        Ok(data) => match serde_json::from_slice(&data).map_err(|err| unreadable(path, err))? {
            Value::Object(settings) => Ok(settings),
            _ => Err(unreadable(path, "not a JSON object")),
        },
        Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(Map::new()),
        Err(err) => Err(unreadable(path, err)),
    }
}

/// Records state as the desired state.
pub(super) fn set_desired_state(settings: &mut Map<String, Value>, state: DesiredState) {
    settings.insert(DESIRED_STATE.to_owned(), serde_json::json!(state));
}

/// Records port as the port of the service, unless one is recorded.
pub(super) fn keep_first_port(settings: &mut Map<String, Value>, port: u16) -> bool {
    if settings.get(PORT).is_some_and(|port| !port.is_null()) {
        return false;
    }
    settings.insert(PORT.to_owned(), port.into());
    true
}

/// Records fingerprint as the store key fingerprint of data_dir, unless one
/// is recorded for it (Spec 110).
pub(super) fn keep_store_key(
    settings: &mut Map<String, Value>,
    data_dir: &str,
    fingerprint: &str,
) -> bool {
    let keys = settings
        .entry(STORE_KEYS)
        .or_insert_with(|| Value::Object(Map::new()));
    match keys.as_object_mut() {
        Some(keys) if !keys.contains_key(data_dir) => {
            keys.insert(data_dir.to_owned(), fingerprint.into());
            true
        }
        _ => false,
    }
}

fn unreadable(path: &Path, err: impl Display) -> io::Error {
    io::Error::other(format!(
        "Cannot read Dagu Desktop settings {}: {err}",
        path.display()
    ))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::service::testing::TestDir;

    #[test]
    fn update_keeps_other_members() {
        let dir = TestDir::new();
        let path = dir.0.join("settings.json");
        let before = r#"{
            "profile": {"configFile": "/config.yaml", "paths": {"paths.data_dir": "/data"}},
            "desktopUser": {"storeId": "store-1", "userId": "user-1"},
            "storeKeys": {"/data": "fingerprint-1"},
            "activeVersion": "3.1.0"
        }"#;
        fs::write(&path, before).unwrap();

        update(&path, |settings| {
            // A recorded fingerprint stays.
            assert!(!keep_store_key(settings, "/data", "fingerprint-2"));
            set_desired_state(settings, DesiredState::Stopped);
            true
        })
        .unwrap();

        let after: Value = serde_json::from_slice(&fs::read(&path).unwrap()).unwrap();
        let mut expected: Value = serde_json::from_str(before).unwrap();
        expected[DESIRED_STATE] = "stopped".into();
        assert_eq!(after, expected);
        assert_eq!(read(&path).unwrap().desired_state, DesiredState::Stopped);
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let mode = fs::metadata(&path).unwrap().permissions().mode();
            assert_eq!(mode & 0o777, 0o600);
        }
    }
}
