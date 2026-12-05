// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! What the window needs from macOS and Linux.

use std::io;
use std::os::fd::AsRawFd;
use std::os::unix::net::UnixStream;
use std::path::Path;

use crate::service::owned_folder;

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
    let socket = UnixStream::connect(path)?;
    // SAFETY: geteuid has no preconditions.
    if peer_uid(&socket)? != unsafe { libc::geteuid() } {
        return Err(io::Error::new(
            io::ErrorKind::PermissionDenied,
            format!(
                "The local socket {} belongs to another account",
                path.display()
            ),
        ));
    }
    Ok(socket)
}

/// Returns the effective user ID of the server of socket, as the OS
/// recorded it when the server listened.
#[cfg(target_os = "macos")]
fn peer_uid(socket: &UnixStream) -> io::Result<libc::uid_t> {
    let (mut uid, mut gid) = (0, 0);
    // SAFETY: the descriptor is open, and uid and gid outlive the call.
    if unsafe { libc::getpeereid(socket.as_raw_fd(), &mut uid, &mut gid) } != 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(uid)
}

/// Returns the effective user ID of the server of socket, as the OS
/// recorded it when the server listened.
#[cfg(not(target_os = "macos"))]
fn peer_uid(socket: &UnixStream) -> io::Result<libc::uid_t> {
    let mut credentials = libc::ucred {
        pid: 0,
        uid: 0,
        gid: 0,
    };
    let mut size = size_of::<libc::ucred>() as libc::socklen_t;
    // SAFETY: the descriptor is open, and credentials and size outlive the
    // call, which fills credentials.
    let read = unsafe {
        libc::getsockopt(
            socket.as_raw_fd(),
            libc::SOL_SOCKET,
            libc::SO_PEERCRED,
            (&raw mut credentials).cast(),
            &mut size,
        )
    };
    if read != 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(credentials.uid)
}
