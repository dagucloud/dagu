// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! What the window needs from macOS and Linux.

use std::io;
use std::os::unix::net::UnixStream;
use std::path::Path;

use crate::service::{connect_as_user, owned_folder};

/// A connection to the local socket.
pub(super) type Socket = UnixStream;

/// Fails unless desktop, the Desktop folder, is a folder of the user that
/// no other account can write, and run, the runtime folder in it, one that
/// no other account can use (Spec 110, Runtime Folder).
pub(super) fn check_folders(desktop: &Path, run: &Path) -> io::Result<()> {
    for (folder, forbidden) in [(desktop, 0o022), (run, 0o077)] {
        if !owned_folder(folder, forbidden)? {
            return Err(io::Error::new(
                io::ErrorKind::PermissionDenied,
                format!(
                    "Folder {} must be private to this account",
                    folder.display()
                ),
            ));
        }
    }
    Ok(())
}

/// Connects to the local socket at path. It fails before anything is sent
/// when the server runs as another account (Spec 110, Peer Checks).
pub(super) fn connect(path: &Path) -> io::Result<Socket> {
    connect_as_user(path)
}
