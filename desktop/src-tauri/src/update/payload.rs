// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! What updates keep in the Desktop folder: the downloaded payload, so that
//! a later start of the app does not download it again, and the record that
//! an install leaves for the start that follows it.
//!
//! ```text
//! updates/
//!   2.33.0        the payload of the version
//!   install.json  Installed, from the install until the next start
//! ```

use std::fs::{self, File};
use std::io;
use std::path::{Path, PathBuf};

use semver::Version;
use serde::{Deserialize, Serialize};

use super::manifest::Release;
use crate::service;

/// The folder in the Desktop folder that holds the downloaded payload.
const FOLDER: &str = "updates";
const RECORD: &str = "install.json";

/// An install that restarts the app.
#[derive(Debug, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct Installed {
    pub(crate) version: String,
    /// Whether a window of Dagu was open, which the restart brings back.
    pub(crate) window: bool,
}

/// The folder of the updates.
pub(super) struct Payloads(PathBuf);

impl Payloads {
    pub(super) fn open() -> io::Result<Self> {
        Ok(Self(service::desktop_folder()?.join(FOLDER)))
    }

    /// Returns the kept payload of version when it is the one that release
    /// names.
    pub(super) fn find(&self, version: &str, release: &Release) -> Option<PathBuf> {
        let path = self.0.join(version);
        let payload = File::open(&path).ok()?;
        release.holds(payload).then_some(path)
    }

    /// Keeps data as the payload of version, in place of any other payload,
    /// and returns its path.
    pub(super) fn keep(&self, version: &str, data: &[u8]) -> io::Result<PathBuf> {
        let path = self.0.join(version);
        service::write_private(&path, data)?;
        // An earlier update may be installing, whose record the next start
        // reads.
        self.remove(|name| name != version && name != RECORD);
        Ok(path)
    }

    /// Records installed for the next start.
    pub(super) fn record(&self, installed: &Installed) -> io::Result<()> {
        let data = serde_json::to_vec(installed)?;
        service::write_private(&self.0.join(RECORD), &data)
    }

    /// Returns the record of the install that restarted the app as version,
    /// and removes it, with every payload that is not newer than version.
    pub(super) fn start(&self, version: &str) -> Option<Installed> {
        let installed = fs::read(self.0.join(RECORD))
            .ok()
            .and_then(|data| serde_json::from_slice::<Installed>(&data).ok())
            .filter(|installed| installed.version == version);
        let running = Version::parse(version).ok();
        self.remove(|name| {
            let kept = Version::parse(name).ok();
            kept.is_none() || kept <= running
        });
        installed
    }

    /// Removes the record, as when the install failed.
    pub(super) fn forget(&self) {
        let _ = fs::remove_file(self.0.join(RECORD));
    }

    /// Removes each file whose name goes.
    fn remove(&self, goes: impl Fn(&str) -> bool) {
        let entries = fs::read_dir(&self.0).into_iter().flatten().flatten();
        for path in entries.map(|entry| entry.path()) {
            if name(&path).is_some_and(&goes) {
                let _ = fs::remove_file(path);
            }
        }
    }
}

fn name(path: &Path) -> Option<&str> {
    path.file_name()?.to_str()
}

#[cfg(test)]
mod tests {
    use super::super::manifest::testing::release;
    use super::*;

    /// A folder of updates that the test removes.
    struct Folder(Payloads);

    impl Folder {
        fn new(test: &str) -> Self {
            let folder = std::env::temp_dir().join(format!("dagu-{test}-{}", std::process::id()));
            let _ = fs::remove_dir_all(&folder);
            Self(Payloads(folder))
        }
    }

    impl Drop for Folder {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0.0);
        }
    }

    // An app that quits before the restart finds its download again, unless
    // the file changed since.
    #[test]
    fn a_later_start_finds_the_payload() {
        let folder = Folder::new("payload");
        let payloads = &folder.0;
        let release = release("2.33.0", b"app");
        payloads.keep("2.32.1", b"old").unwrap();
        let path = payloads.keep("2.33.0", b"app").unwrap();

        assert_eq!(payloads.start("2.32.0"), None);
        assert_eq!(payloads.find("2.33.0", &release), Some(path.clone()));
        assert!(!payloads.0.join("2.32.1").exists());

        fs::write(&path, b"changed").unwrap();
        assert_eq!(payloads.find("2.33.0", &release), None);
    }

    #[test]
    fn the_start_after_an_install_reads_it_once() {
        let folder = Folder::new("install");
        let payloads = &folder.0;
        let installed = || Installed {
            version: "2.33.0".to_owned(),
            window: true,
        };
        payloads.keep("2.33.0", b"app").unwrap();
        payloads.record(&installed()).unwrap();

        assert_eq!(payloads.start("2.33.0"), Some(installed()));
        assert_eq!(payloads.start("2.33.0"), None);
        assert!(!payloads.0.join("2.33.0").exists());
    }

    // The checker may download a newer update while one installs.
    #[test]
    fn a_new_payload_leaves_the_record() {
        let folder = Folder::new("record");
        let payloads = &folder.0;
        let installed = || Installed {
            version: "2.33.0".to_owned(),
            window: true,
        };
        payloads.record(&installed()).unwrap();

        payloads.keep("2.34.0", b"app").unwrap();

        assert_eq!(payloads.start("2.33.0"), Some(installed()));
    }

    // An install that did not go through leaves the previous app.
    #[test]
    fn a_start_of_the_previous_app_was_not_updated() {
        let folder = Folder::new("previous");
        let payloads = &folder.0;
        payloads.keep("2.33.0", b"app").unwrap();
        payloads
            .record(&Installed {
                version: "2.33.0".to_owned(),
                window: false,
            })
            .unwrap();

        assert_eq!(payloads.start("2.32.0"), None);
        assert!(payloads.0.join("2.33.0").exists());
    }
}
