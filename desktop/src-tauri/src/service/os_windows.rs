// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! What the host needs from Windows.

use std::ffi::{OsStr, OsString, c_void};
use std::fs::{self, File, OpenOptions};
use std::io::{self, PipeWriter};
use std::os::windows::ffi::{OsStrExt, OsStringExt};
use std::os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle};
use std::os::windows::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;
use std::{mem, ptr, slice, thread};

use windows_sys::Win32::Foundation::{
    ERROR_PIPE_CONNECTED, HANDLE, HANDLE_FLAG_INHERIT, INVALID_HANDLE_VALUE, LocalFree,
    SetHandleInformation, WAIT_TIMEOUT,
};
use windows_sys::Win32::Security::Authorization::{
    ConvertSidToStringSidW, ConvertStringSecurityDescriptorToSecurityDescriptorW, SDDL_REVISION_1,
};
use windows_sys::Win32::Security::{
    GetTokenInformation, PSECURITY_DESCRIPTOR, SECURITY_ATTRIBUTES, TOKEN_QUERY, TOKEN_USER,
    TokenUser,
};
use windows_sys::Win32::Storage::FileSystem::{FILE_FLAG_FIRST_PIPE_INSTANCE, PIPE_ACCESS_DUPLEX};
use windows_sys::Win32::System::Com::CoTaskMemFree;
use windows_sys::Win32::System::Pipes::{
    ConnectNamedPipe, CreateNamedPipeW, GetNamedPipeServerProcessId, PIPE_READMODE_BYTE,
    PIPE_REJECT_REMOTE_CLIENTS, PIPE_TYPE_BYTE, PIPE_UNLIMITED_INSTANCES, PIPE_WAIT,
};
use windows_sys::Win32::System::Threading::{
    CREATE_NEW_PROCESS_GROUP, CREATE_NO_WINDOW, GetCurrentProcess, OpenProcess, OpenProcessToken,
    PROCESS_QUERY_LIMITED_INFORMATION, PROCESS_SYNCHRONIZE, WaitForSingleObject,
};
use windows_sys::Win32::UI::Shell::{FOLDERID_LocalAppData, KF_FLAG_DEFAULT, SHGetKnownFolderPath};

/// The buffer size of each pipe instance.
const PIPE_BUFFER_SIZE: u32 = 4096;
/// Another process may hold a file briefly; a replace retries this often.
const REPLACE_ATTEMPTS: u32 = 20;
const REPLACE_RETRY: Duration = Duration::from_millis(50);

/// A connection of the IPC.
pub(super) type Connection = File;

/// The named pipe of the IPC, with the instance that waits for the next
/// client.
pub(super) struct Listener {
    /// The NUL-terminated pipe name.
    name: Vec<u16>,
    security: SecurityDescriptor,
    next: OwnedHandle,
}

/// A security descriptor that LocalFree releases.
struct SecurityDescriptor(PSECURITY_DESCRIPTOR);

// SAFETY: the descriptor is memory that the listener owns; no thread state
// is tied to it.
unsafe impl Send for SecurityDescriptor {}

impl Drop for SecurityDescriptor {
    fn drop(&mut self) {
        // SAFETY: the descriptor came from LocalAlloc, through
        // ConvertStringSecurityDescriptorToSecurityDescriptorW.
        unsafe { LocalFree(self.0) };
    }
}

/// Returns the Desktop folder of the user, in the Local AppData known
/// folder, not `%LOCALAPPDATA%` (Spec 110).
pub(crate) fn desktop_folder() -> io::Result<PathBuf> {
    let mut path = ptr::null_mut();
    // SAFETY: the call stores a string in path that CoTaskMemFree releases.
    let result = unsafe {
        SHGetKnownFolderPath(
            &FOLDERID_LocalAppData,
            KF_FLAG_DEFAULT as u32,
            ptr::null_mut(),
            &mut path,
        )
    };
    let folder = if result >= 0 {
        // SAFETY: on success path is a NUL-terminated string.
        Ok(PathBuf::from(unsafe { wide_string(path) }).join("Dagu Desktop"))
    } else {
        Err(io::Error::from_raw_os_error(result))
    };
    // SAFETY: path is null or the string of the call above.
    unsafe { CoTaskMemFree(path as *const c_void) };
    folder
}

/// Creates folder and its missing parents. They inherit the Desktop
/// folder's access, which only the user, SYSTEM, and administrators have.
pub(super) fn create_private_dir(folder: &Path) -> io::Result<()> {
    fs::create_dir_all(folder)
}

/// Returns options that create files with the access of their folder.
pub(super) fn private_options() -> OpenOptions {
    OpenOptions::new()
}

/// Replaces to with from, retrying while another process holds to.
pub(super) fn replace(from: &Path, to: &Path) -> io::Result<()> {
    let mut attempt = 1;
    loop {
        match fs::rename(from, to) {
            Err(_) if attempt < REPLACE_ATTEMPTS => {
                attempt += 1;
                thread::sleep(REPLACE_RETRY);
            }
            result => return result,
        }
    }
}

/// Reports whether the process pid runs.
pub(super) fn process_runs(pid: u32) -> bool {
    // SAFETY: the handle, if any, is owned below.
    let handle = unsafe { OpenProcess(PROCESS_SYNCHRONIZE, 0, pid) };
    if handle.is_null() {
        return false;
    }
    // SAFETY: handle is an open process handle that nothing else owns.
    let handle = unsafe { OwnedHandle::from_raw_handle(handle) };
    // SAFETY: handle is open; a zero timeout only tests whether it exited.
    unsafe { WaitForSingleObject(handle.as_raw_handle(), 0) == WAIT_TIMEOUT }
}

/// Lets the child of command inherit pipe, and returns the number that
/// names it there.
pub(super) fn pass_pipe(_command: &mut Command, pipe: &PipeWriter) -> io::Result<String> {
    let handle = pipe.as_raw_handle();
    // SAFETY: handle is the open pipe; only its inherit flag changes.
    if unsafe { SetHandleInformation(handle, HANDLE_FLAG_INHERIT, HANDLE_FLAG_INHERIT) } == 0 {
        return Err(io::Error::last_os_error());
    }
    Ok((handle as usize).to_string())
}

/// Starts the child of command without a console window and in a process
/// group of its own.
pub(super) fn detach(command: &mut Command) {
    command.creation_flags(CREATE_NO_WINDOW | CREATE_NEW_PROCESS_GROUP);
}

/// Listens on the IPC pipe of the user, which only the user can open and
/// only from this computer. The caller holds the host lock, so a pipe of
/// that name that exists already is not the host's, and fails the call.
pub(super) fn listen(_run: &Path) -> io::Result<Listener> {
    let sid = user_sid()?;
    let name = wide(&pipe_name(&sid));
    let security = SecurityDescriptor::user_only(&sid)?;
    let next = create_pipe(&name, &security, true)?;
    Ok(Listener {
        name,
        security,
        next,
    })
}

impl Listener {
    /// Waits for the next connection.
    pub(super) fn accept(&mut self) -> io::Result<Connection> {
        // SAFETY: next is an open pipe instance; without OVERLAPPED the call
        // waits for a client.
        let connected =
            unsafe { ConnectNamedPipe(self.next.as_raw_handle(), ptr::null_mut()) } != 0;
        let err = io::Error::last_os_error();
        let next = create_pipe(&self.name, &self.security, false)?;
        let instance = mem::replace(&mut self.next, next);
        if connected || err.raw_os_error() == Some(ERROR_PIPE_CONNECTED as i32) {
            Ok(File::from(instance))
        } else {
            Err(err)
        }
    }
}

impl SecurityDescriptor {
    /// Returns a descriptor whose access list grants access only to sid.
    fn user_only(sid: &str) -> io::Result<Self> {
        let sddl = wide(&format!("D:P(A;;GA;;;{sid})"));
        let mut descriptor = ptr::null_mut();
        // SAFETY: sddl is NUL-terminated; the descriptor is owned by Self.
        let converted = unsafe {
            ConvertStringSecurityDescriptorToSecurityDescriptorW(
                sddl.as_ptr(),
                SDDL_REVISION_1,
                &mut descriptor,
                ptr::null_mut(),
            )
        };
        if converted == 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(Self(descriptor))
    }
}

fn create_pipe(
    name: &[u16],
    security: &SecurityDescriptor,
    first: bool,
) -> io::Result<OwnedHandle> {
    let attributes = SECURITY_ATTRIBUTES {
        nLength: size_of::<SECURITY_ATTRIBUTES>() as u32,
        lpSecurityDescriptor: security.0,
        bInheritHandle: 0,
    };
    let first = if first {
        FILE_FLAG_FIRST_PIPE_INSTANCE
    } else {
        0
    };
    // SAFETY: name is NUL-terminated and attributes outlive the call.
    let handle = unsafe {
        CreateNamedPipeW(
            name.as_ptr(),
            PIPE_ACCESS_DUPLEX | first,
            PIPE_TYPE_BYTE | PIPE_READMODE_BYTE | PIPE_WAIT | PIPE_REJECT_REMOTE_CLIENTS,
            PIPE_UNLIMITED_INSTANCES,
            PIPE_BUFFER_SIZE,
            PIPE_BUFFER_SIZE,
            0,
            &attributes,
        )
    };
    if handle == INVALID_HANDLE_VALUE {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: handle is a new pipe instance that nothing else owns.
    Ok(unsafe { OwnedHandle::from_raw_handle(handle) })
}

fn pipe_name(sid: &str) -> String {
    format!(r"\\.\pipe\dagu-desktop-{sid}")
}

/// Returns the security identifier of the user who runs this process.
fn user_sid() -> io::Result<String> {
    // SAFETY: the pseudo handle of the current process needs no closing.
    process_sid(unsafe { GetCurrentProcess() })
}

/// Returns the security identifier of the user who runs process, an open
/// process handle.
fn process_sid(process: HANDLE) -> io::Result<String> {
    let mut token = ptr::null_mut();
    // SAFETY: process is open; the token, if any, is owned below.
    if unsafe { OpenProcessToken(process, TOKEN_QUERY, &mut token) } == 0 {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: token is an open handle that nothing else owns.
    let token = unsafe { OwnedHandle::from_raw_handle(token) };
    let mut size: u32 = 0;
    // SAFETY: a null buffer asks only for the size.
    unsafe {
        GetTokenInformation(
            token.as_raw_handle(),
            TokenUser,
            ptr::null_mut(),
            0,
            &mut size,
        )
    };
    // u64 elements keep the TOKEN_USER aligned.
    let mut buffer = vec![0u64; (size as usize).div_ceil(size_of::<u64>())];
    // SAFETY: buffer holds size bytes.
    let filled = unsafe {
        GetTokenInformation(
            token.as_raw_handle(),
            TokenUser,
            buffer.as_mut_ptr().cast(),
            size,
            &mut size,
        )
    };
    if filled == 0 {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: GetTokenInformation filled buffer with a TOKEN_USER.
    let user = unsafe { &*buffer.as_ptr().cast::<TOKEN_USER>() };
    let mut string = ptr::null_mut();
    // SAFETY: the SID points into buffer; LocalFree releases the string.
    if unsafe { ConvertSidToStringSidW(user.User.Sid, &mut string) } == 0 {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: string is NUL-terminated.
    let sid = unsafe { wide_string(string) };
    // SAFETY: string came from LocalAlloc.
    unsafe { LocalFree(string.cast()) };
    Ok(sid.to_string_lossy().into_owned())
}

fn wide(text: &str) -> Vec<u16> {
    OsStr::new(text).encode_wide().chain([0]).collect()
}

/// Copies the NUL-terminated string at text.
///
/// # Safety
///
/// text points to a NUL-terminated UTF-16 string.
unsafe fn wide_string(text: *const u16) -> OsString {
    // SAFETY: the caller passes a NUL-terminated string.
    let len = (0..).take_while(|&i| unsafe { *text.add(i) } != 0).count();
    // SAFETY: the len units before the NUL are readable.
    OsString::from_wide(unsafe { slice::from_raw_parts(text, len) })
}

/// Connects to the IPC pipe of the user. It fails before anything is sent
/// when the process that serves the pipe runs as another account, which
/// could have created a pipe of that name before the host.
pub(super) fn connect(_run: &Path) -> io::Result<Connection> {
    let sid = user_sid()?;
    let pipe = OpenOptions::new()
        .read(true)
        .write(true)
        .open(pipe_name(&sid))?;
    let mut pid = 0;
    // SAFETY: pipe is the open client end of a named pipe.
    if unsafe { GetNamedPipeServerProcessId(pipe.as_raw_handle(), &mut pid) } == 0 {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: the handle, if any, is owned below.
    let server = unsafe { OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid) };
    if server.is_null() {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: server is an open process handle that nothing else owns.
    let server = unsafe { OwnedHandle::from_raw_handle(server) };
    if process_sid(server.as_raw_handle())? != sid {
        return Err(io::Error::new(
            io::ErrorKind::PermissionDenied,
            "The pipe of the Dagu Desktop service belongs to another account",
        ));
    }
    Ok(pipe)
}
