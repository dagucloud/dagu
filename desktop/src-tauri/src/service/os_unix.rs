// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! What the host needs from macOS and Linux.

use std::ffi::{CStr, OsStr};
use std::fs::{self, DirBuilder, OpenOptions};
use std::io::{self, PipeWriter};
use std::mem::MaybeUninit;
use std::os::fd::AsRawFd;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::{DirBuilderExt, MetadataExt, OpenOptionsExt};
use std::os::unix::net::{UnixListener, UnixStream};
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

/// The socket of the host's IPC in the runtime folder.
const SOCKET_NAME: &str = "host.sock";
/// How long the host waits for a client to send its request.
const REQUEST_TIMEOUT: Duration = Duration::from_secs(5);
const PRIVATE_FOLDER_MODE: u32 = 0o700;
const PRIVATE_FILE_MODE: u32 = 0o600;
/// The largest buffer the host offers getpwuid_r.
const MAX_ACCOUNT_BUFFER: usize = 1 << 20;

/// A connection of the IPC.
pub(super) type Connection = UnixStream;

/// The listening socket of the IPC.
pub(super) struct Listener(UnixListener);

/// Returns the Desktop folder of the user. It reads no environment
/// variable, so that the host and `dagu` agree on it (Spec 110).
pub(super) fn desktop_folder() -> io::Result<PathBuf> {
    let home = account_home()?;
    if cfg!(target_os = "macos") {
        Ok(home.join("Library/Application Support/Dagu Desktop"))
    } else {
        Ok(home.join(".local/share/dagu-desktop"))
    }
}

/// Returns the home folder that the account database records for the user,
/// never `HOME`.
fn account_home() -> io::Result<PathBuf> {
    // SAFETY: getuid has no preconditions.
    let uid = unsafe { libc::getuid() };
    let mut buffer: Vec<libc::c_char> = vec![0; 1024];
    loop {
        let mut account = MaybeUninit::<libc::passwd>::uninit();
        let mut found = std::ptr::null_mut();
        // SAFETY: account and buffer outlive the call, which fills account
        // with strings in buffer.
        let code = unsafe {
            libc::getpwuid_r(
                uid,
                account.as_mut_ptr(),
                buffer.as_mut_ptr(),
                buffer.len(),
                &mut found,
            )
        };
        if code == libc::ERANGE && buffer.len() < MAX_ACCOUNT_BUFFER {
            buffer.resize(buffer.len() * 2, 0);
            continue;
        }
        if code != 0 {
            return Err(io::Error::from_raw_os_error(code));
        }
        if found.is_null() {
            return Err(io::Error::other(format!("user {uid} has no account")));
        }
        // SAFETY: getpwuid_r found the account, so pw_dir points to a
        // string in buffer.
        let home = unsafe { CStr::from_ptr((*found).pw_dir) };
        if home.is_empty() {
            return Err(io::Error::other(format!("user {uid} has no home folder")));
        }
        return Ok(PathBuf::from(OsStr::from_bytes(home.to_bytes())));
    }
}

/// Creates folder and its missing parents, owner-only.
pub(super) fn create_private_dir(folder: &Path) -> io::Result<()> {
    DirBuilder::new()
        .recursive(true)
        .mode(PRIVATE_FOLDER_MODE)
        .create(folder)
}

/// Returns options that create files owner-only.
pub(super) fn private_options() -> OpenOptions {
    let mut options = OpenOptions::new();
    options.mode(PRIVATE_FILE_MODE);
    options
}

/// Replaces to with from.
pub(super) fn replace(from: &Path, to: &Path) -> io::Result<()> {
    fs::rename(from, to)
}

/// Reports whether the process pid runs.
pub(super) fn process_runs(pid: u32) -> bool {
    // Zero and negative IDs name process groups.
    let Ok(pid) = libc::pid_t::try_from(pid) else {
        return false;
    };
    if pid <= 0 {
        return false;
    }
    // SAFETY: signal 0 checks for the process without signaling it.
    let found = unsafe { libc::kill(pid, 0) } == 0;
    found || io::Error::last_os_error().raw_os_error() == Some(libc::EPERM)
}

/// Lets the child of command inherit pipe, and returns the number that
/// names it there.
pub(super) fn pass_pipe(command: &mut Command, pipe: &PipeWriter) -> io::Result<String> {
    let fd = pipe.as_raw_fd();
    let inherit = move || {
        // SAFETY: fcntl is async-signal-safe and changes only the child's
        // descriptor.
        if unsafe { libc::fcntl(fd, libc::F_SETFD, 0) } == -1 {
            return Err(io::Error::last_os_error());
        }
        Ok(())
    };
    // SAFETY: the closure only calls fcntl, which is safe between fork and
    // exec.
    unsafe { command.pre_exec(inherit) };
    Ok(fd.to_string())
}

/// Starts the child of command in a process group of its own, so that only
/// the lifeline stops it, as runs are started.
pub(super) fn detach(command: &mut Command) {
    command.process_group(0);
}

/// Listens on the IPC socket in run, the runtime folder, which it creates
/// private. It returns None when another host answers there.
pub(super) fn listen(run: &Path) -> io::Result<Option<Listener>> {
    create_private_dir(run)?;
    let desktop = run.parent().unwrap_or(run);
    if !owned_folder(desktop, 0o022)? || !owned_folder(run, 0o077)? {
        return Err(io::Error::new(
            io::ErrorKind::PermissionDenied,
            format!(
                "Runtime folder {} must be private to this account",
                run.display()
            ),
        ));
    }
    let path = run.join(SOCKET_NAME);
    match UnixListener::bind(&path) {
        Ok(listener) => Ok(Some(Listener(listener))),
        Err(err) if err.kind() == io::ErrorKind::AddrInUse => {
            if UnixStream::connect(&path).is_ok() {
                return Ok(None);
            }
            // A host that ended left its socket.
            fs::remove_file(&path)?;
            UnixListener::bind(&path).map(|listener| Some(Listener(listener)))
        }
        Err(err) => Err(err),
    }
}

/// Reports whether folder is a folder, not a link to one, that the user
/// owns and that grants none of the forbidden permission bits.
fn owned_folder(folder: &Path, forbidden: u32) -> io::Result<bool> {
    let metadata = fs::symlink_metadata(folder)?;
    // SAFETY: geteuid has no preconditions.
    let uid = unsafe { libc::geteuid() };
    Ok(metadata.is_dir() && metadata.uid() == uid && metadata.mode() & forbidden == 0)
}

impl Listener {
    /// Waits for the next connection.
    pub(super) fn accept(&mut self) -> io::Result<Connection> {
        let (connection, _) = self.0.accept()?;
        connection.set_read_timeout(Some(REQUEST_TIMEOUT))?;
        Ok(connection)
    }
}

/// Connects to the IPC socket in run.
#[cfg(test)]
pub(super) fn connect(run: &Path) -> io::Result<Connection> {
    UnixStream::connect(run.join(SOCKET_NAME))
}
