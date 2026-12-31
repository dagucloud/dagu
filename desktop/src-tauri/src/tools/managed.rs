// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The copy of the app's `dagu` in the Desktop folder, which the command line
//! tool and the MCP clients run on macOS and Linux. It resolves the desktop
//! profile (Spec 110, Terms), and the app replaces it when its own `dagu`
//! changes.
//!
//! ```text
//! <Desktop folder>/bin/
//!   dagu              the copy, 0700
//!   desktop-profile   makes it a desktop binary
//!   install-owner     managed-copy: Dagu Desktop, not dagu upgrade, updates it
//!      ^                         ^
//!      |                         |
//! ~/.local/bin/dagu        an MCP client's configuration: `<copy> mcp`, with
//! (a link)                 the client's API key in its environment
//! ```

use std::fs::{self, File, Metadata, OpenOptions};
use std::io;
use std::os::unix::fs::OpenOptionsExt;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::time::UNIX_EPOCH;

use crate::service;

/// The folder of the copy in the Desktop folder.
const FOLDER: &str = "bin";
const DAGU: &str = "dagu";
/// The files beside the copy, by name, with their content.
const MARKERS: [(&str, &str); 2] = [("desktop-profile", ""), ("install-owner", "managed-copy\n")];
const EXECUTABLE_MODE: u32 = 0o700;

/// Orders the copies of this process, which share a temporary file name.
static COPYING: Mutex<()> = Mutex::new(());

/// Replaces the copy when the user installed it and the app's `dagu`
/// changed since, as after an update of the app.
pub(crate) fn refresh() {
    let Ok(desktop) = service::desktop_folder() else {
        return;
    };
    if !path(&desktop).is_file() {
        return;
    }
    let copied = service::bundled_dagu()
        .and_then(|source| copy(&desktop, &source).map_err(|err| err.to_string()));
    if let Err(err) = copied {
        eprintln!("Dagu Desktop: cannot update the command line tool: {err}");
    }
}

/// Returns the path of the copy in the Desktop folder desktop.
pub(super) fn path(desktop: &Path) -> PathBuf {
    desktop.join(FOLDER).join(DAGU)
}

/// Returns the copy of source, the app's `dagu`, in the Desktop folder
/// desktop, which it makes or replaces when it is missing or differs.
pub(super) fn copy(desktop: &Path, source: &Path) -> io::Result<PathBuf> {
    let _copying = COPYING.lock().unwrap_or_else(PoisonError::into_inner);
    let folder = desktop.join(FOLDER);
    let copy = folder.join(DAGU);
    let wanted = fs::metadata(source)?;
    if fs::metadata(&copy).is_ok_and(|copied| same(&copied, &wanted)) {
        return Ok(copy);
    }
    service::create_private_dir(&folder)?;
    // The markers come first, so that the copy never runs without them.
    for (name, content) in MARKERS {
        service::write_private(&folder.join(name), content.as_bytes())?;
    }
    let temp = folder.join(format!("{DAGU}.{}.tmp", std::process::id()));
    let written = File::open(source).and_then(|mut source| {
        // A new file carries none of the extended attributes of source,
        // such as the quarantine of macOS.
        let mut file = OpenOptions::new()
            .write(true)
            .create(true)
            .truncate(true)
            .mode(EXECUTABLE_MODE)
            .open(&temp)?;
        io::copy(&mut source, &mut file)?;
        // A later start compares the time of change with that of source.
        file.set_modified(wanted.modified()?)?;
        file.sync_all()?;
        fs::rename(&temp, &copy)
    });
    if written.is_err() {
        let _ = fs::remove_file(&temp);
    }
    written.map(|()| copy)
}

/// Reports whether the copy copied is of the file wanted: of its size and,
/// to the second, its time of change.
fn same(copied: &Metadata, wanted: &Metadata) -> bool {
    let seconds = |metadata: &Metadata| {
        metadata
            .modified()
            .ok()
            .and_then(|time| time.duration_since(UNIX_EPOCH).ok())
            .map(|time| time.as_secs())
    };
    copied.len() == wanted.len() && seconds(copied).is_some() && seconds(copied) == seconds(wanted)
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::PermissionsExt;

    use super::*;
    use crate::service::testing::TestDir;

    #[test]
    fn copy_makes_a_desktop_binary() {
        let dir = TestDir::new();
        let source = dir.0.join("app-dagu");
        fs::write(&source, "build-1").unwrap();
        let desktop = dir.0.join("desktop");

        let copied = copy(&desktop, &source).unwrap();

        let folder = desktop.join(FOLDER);
        assert_eq!(copied, folder.join(DAGU));
        assert_eq!(fs::read(&copied).unwrap(), b"build-1");
        let mode = |path: &Path| fs::metadata(path).unwrap().permissions().mode() & 0o777;
        assert_eq!(mode(&copied), EXECUTABLE_MODE);
        assert_eq!(mode(&folder), 0o700);
        assert!(folder.join("desktop-profile").is_file());
        assert_eq!(
            fs::read_to_string(folder.join("install-owner")).unwrap(),
            "managed-copy\n"
        );

        // A changed dagu of the app replaces the copy.
        fs::write(&source, "build-22").unwrap();
        copy(&desktop, &source).unwrap();
        assert_eq!(fs::read(&copied).unwrap(), b"build-22");
    }
}
