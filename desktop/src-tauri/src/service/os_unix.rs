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
use std::process::{Child, Command};
use std::time::Duration;

/// The socket of the host's IPC in the runtime folder.
const SOCKET_NAME: &str = "host.sock";
/// How long the host waits for a client to send its request.
const REQUEST_TIMEOUT: Duration = Duration::from_secs(5);
/// How long the app waits for the host to take its request and answer.
const RESPONSE_TIMEOUT: Duration = Duration::from_secs(10);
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
pub(crate) fn desktop_folder() -> io::Result<PathBuf> {
    let home = account_home()?;
    if cfg!(target_os = "macos") {
        Ok(home.join("Library/Application Support/Dagu Desktop"))
    } else {
        Ok(home.join(".local/share/dagu-desktop"))
    }
}

/// Returns the home folder that the account database records for the user,
/// never `HOME`.
pub(crate) fn account_home() -> io::Result<PathBuf> {
    account(|account| account.pw_dir, "home folder")
}

/// Returns the folder of the user's configuration: `XDG_CONFIG_HOME` when it
/// is an absolute path, else `.config` in the home folder.
#[cfg(not(target_os = "macos"))]
pub(crate) fn config_home() -> io::Result<PathBuf> {
    std::env::var_os("XDG_CONFIG_HOME")
        .map(PathBuf::from)
        .filter(|config| config.is_absolute())
        .map_or_else(|| account_home().map(|home| home.join(".config")), Ok)
}

/// Returns the login shell that the account database records for the user.
pub(super) fn account_shell() -> io::Result<PathBuf> {
    account(|account| account.pw_shell, "login shell")
}

/// Returns the name of the user's account in the account database.
pub(crate) fn account_name() -> io::Result<String> {
    account(|account| account.pw_name, "name")?
        .into_os_string()
        .into_string()
        .map_err(|_| io::Error::other("the account name is not UTF-8"))
}

/// Returns the path that field reads from the account database's record of
/// the user, which names it what.
fn account(field: fn(&libc::passwd) -> *mut libc::c_char, what: &str) -> io::Result<PathBuf> {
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
        // SAFETY: getpwuid_r found the account, so its fields point to
        // strings in buffer, or are null.
        let value = unsafe { field(&*found) };
        if value.is_null() {
            return Err(io::Error::other(format!("user {uid} has no {what}")));
        }
        // SAFETY: value points to a NUL-terminated string in buffer.
        let value = unsafe { CStr::from_ptr(value) };
        if value.is_empty() {
            return Err(io::Error::other(format!("user {uid} has no {what}")));
        }
        return Ok(PathBuf::from(OsStr::from_bytes(value.to_bytes())));
    }
}

/// Creates folder and its missing parents, owner-only.
pub(crate) fn create_private_dir(folder: &Path) -> io::Result<()> {
    DirBuilder::new()
        .recursive(true)
        .mode(PRIVATE_FOLDER_MODE)
        .create(folder)
}

/// Returns options that create files owner-only.
pub(crate) fn private_options() -> OpenOptions {
    let mut options = OpenOptions::new();
    options.mode(PRIVATE_FILE_MODE);
    options
}

/// Replaces to with from.
pub(super) fn replace(from: &Path, to: &Path) -> io::Result<()> {
    fs::rename(from, to)
}

/// Reports whether the process pid runs.
pub(crate) fn process_runs(pid: u32) -> bool {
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
pub(super) fn spawn_detached(command: &mut Command) -> io::Result<Child> {
    command.process_group(0).spawn()
}

/// Runs exchange, which talks to the host over the IPC socket, whose
/// timeouts bound it.
pub(super) fn within_deadline<T: Send + 'static>(
    exchange: impl FnOnce() -> T + Send + 'static,
) -> io::Result<T> {
    Ok(exchange())
}

/// Listens on the IPC socket in run, the runtime folder, which it creates
/// private. The caller holds the host lock.
pub(super) fn listen(run: &Path) -> io::Result<Listener> {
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
    // Under the host lock, a socket here is one that an ended host left.
    if let Err(err) = fs::remove_file(&path)
        && err.kind() != io::ErrorKind::NotFound
    {
        return Err(err);
    }
    UnixListener::bind(&path).map(Listener)
}

/// Reports whether folder is a folder, not a link to one, that the user
/// owns and that grants none of the forbidden permission bits.
pub(crate) fn owned_folder(folder: &Path, forbidden: u32) -> io::Result<bool> {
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

/// Connects to the IPC socket in run, the runtime folder.
pub(super) fn connect(run: &Path) -> io::Result<Connection> {
    let connection = connect_as_user(&run.join(SOCKET_NAME))?;
    connection.set_read_timeout(Some(RESPONSE_TIMEOUT))?;
    connection.set_write_timeout(Some(RESPONSE_TIMEOUT))?;
    Ok(connection)
}

/// Connects to the Unix socket at path. It fails before anything is sent
/// when the server runs as another account (Spec 110, Peer Checks).
pub(crate) fn connect_as_user(path: &Path) -> io::Result<UnixStream> {
    let socket = UnixStream::connect(path)?;
    // SAFETY: geteuid has no preconditions.
    if peer_uid(&socket)? != unsafe { libc::geteuid() } {
        return Err(io::Error::new(
            io::ErrorKind::PermissionDenied,
            format!("The socket {} belongs to another account", path.display()),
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
