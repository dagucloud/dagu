// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! What the host needs from Windows.

use std::ffi::{OsStr, OsString, c_void};
use std::fs::{self, File, OpenOptions};
use std::io::{self, PipeWriter};
use std::os::windows::ffi::{OsStrExt, OsStringExt};
use std::os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle};
use std::os::windows::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::mpsc::{self, RecvTimeoutError};
use std::time::{Duration, Instant};
use std::{mem, ptr, slice, thread};

use windows_sys::Win32::Foundation::{
    ERROR_ACCESS_DENIED, ERROR_PIPE_CONNECTED, HANDLE, HANDLE_FLAG_INHERIT, INVALID_HANDLE_VALUE,
    LocalFree, SetHandleInformation, WAIT_FAILED, WAIT_TIMEOUT,
};
use windows_sys::Win32::Security::Authorization::{
    ConvertSidToStringSidW, ConvertStringSecurityDescriptorToSecurityDescriptorW, SDDL_REVISION_1,
};
use windows_sys::Win32::Security::{
    GetTokenInformation, PSECURITY_DESCRIPTOR, SECURITY_ATTRIBUTES, TOKEN_QUERY, TOKEN_USER,
    TokenUser,
};
use windows_sys::Win32::Storage::FileSystem::{
    CreateDirectoryW, FILE_FLAG_FIRST_PIPE_INSTANCE, PIPE_ACCESS_DUPLEX,
};
use windows_sys::Win32::System::Com::CoTaskMemFree;
use windows_sys::Win32::System::IO::CancelSynchronousIo;
use windows_sys::Win32::System::JobObjects::IsProcessInJob;
use windows_sys::Win32::System::Pipes::{
    ConnectNamedPipe, CreateNamedPipeW, GetNamedPipeServerProcessId, PIPE_READMODE_BYTE,
    PIPE_REJECT_REMOTE_CLIENTS, PIPE_TYPE_BYTE, PIPE_UNLIMITED_INSTANCES, PIPE_WAIT,
};
use windows_sys::Win32::System::Threading::{
    CREATE_BREAKAWAY_FROM_JOB, CREATE_NEW_PROCESS_GROUP, CREATE_NO_WINDOW, CreateProcessW,
    DeleteProcThreadAttributeList, EXTENDED_STARTUPINFO_PRESENT, GetCurrentProcess, INFINITE,
    InitializeProcThreadAttributeList, OpenProcess, OpenProcessToken,
    PROC_THREAD_ATTRIBUTE_PARENT_PROCESS, PROCESS_ACCESS_RIGHTS, PROCESS_CREATE_PROCESS,
    PROCESS_INFORMATION, PROCESS_QUERY_LIMITED_INFORMATION, PROCESS_SYNCHRONIZE, STARTUPINFOEXW,
    UpdateProcThreadAttribute, WaitForSingleObject,
};
use windows_sys::Win32::UI::Shell::{
    FOLDERID_LocalAppData, FOLDERID_Profile, FOLDERID_RoamingAppData, FOLDERID_System,
    KF_FLAG_DEFAULT, SHGetKnownFolderPath,
};
use windows_sys::Win32::UI::WindowsAndMessaging::{GetShellWindow, GetWindowThreadProcessId};
use windows_sys::core::GUID;

/// The buffer size of each pipe instance.
const PIPE_BUFFER_SIZE: u32 = 4096;
/// Another process may hold a file briefly; a replace retries this often.
const REPLACE_ATTEMPTS: u32 = 20;
const REPLACE_RETRY: Duration = Duration::from_millis(50);
/// How long the app waits for the host to take its request and answer.
const RESPONSE_TIMEOUT: Duration = Duration::from_secs(10);
/// How long a host that relaunches waits for the window of the shell, which
/// a logon brings up after it starts the logon task.
const SHELL_WAIT: Duration = Duration::from_secs(120);
const SHELL_POLL: Duration = Duration::from_secs(1);

/// The argument after the service flag of a host that relaunched itself
/// outside the job it started in. Such a host does not relaunch again.
pub(super) const RELAUNCHED: &str = "--relaunched";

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
    Ok(local_data()?.join("Dagu Desktop"))
}

/// Returns the home folder of the user, which Windows keeps for the account.
pub(crate) fn account_home() -> io::Result<PathBuf> {
    known_folder(&FOLDERID_Profile)
}

/// Returns the folder of application data that stays on this computer.
pub(crate) fn local_data() -> io::Result<PathBuf> {
    known_folder(&FOLDERID_LocalAppData)
}

/// Returns the folder of application data that follows the user.
pub(crate) fn roaming_data() -> io::Result<PathBuf> {
    known_folder(&FOLDERID_RoamingAppData)
}

/// Returns the folder of the tools of Windows, such as `schtasks.exe`.
pub(super) fn system_folder() -> io::Result<PathBuf> {
    known_folder(&FOLDERID_System)
}

fn known_folder(id: &GUID) -> io::Result<PathBuf> {
    let mut path = ptr::null_mut();
    // SAFETY: the call stores a string in path that CoTaskMemFree releases.
    let result =
        unsafe { SHGetKnownFolderPath(id, KF_FLAG_DEFAULT as u32, ptr::null_mut(), &mut path) };
    let folder = if result >= 0 {
        // SAFETY: on success path is a NUL-terminated string.
        Ok(PathBuf::from(unsafe { wide_string(path) }))
    } else {
        Err(io::Error::from_raw_os_error(result))
    };
    // SAFETY: path is null or the string of the call above.
    unsafe { CoTaskMemFree(path as *const c_void) };
    folder
}

/// Creates folder and its missing parents, each with an access list that
/// grants access only to the user and that what they hold inherits
/// (Spec 110, Desktop Folder). A folder that exists keeps its access.
pub(crate) fn create_private_dir(folder: &Path) -> io::Result<()> {
    if folder.is_dir() {
        return Ok(());
    }
    if let Some(parent) = folder
        .parent()
        .filter(|parent| !parent.as_os_str().is_empty())
    {
        create_private_dir(parent)?;
    }
    let security = SecurityDescriptor::new(&format!("D:P(A;OICI;FA;;;{})", user_sid()?))?;
    let attributes = SECURITY_ATTRIBUTES {
        nLength: size_of::<SECURITY_ATTRIBUTES>() as u32,
        lpSecurityDescriptor: security.0,
        bInheritHandle: 0,
    };
    let path = wide_os(folder.as_os_str());
    // SAFETY: path is NUL-terminated and attributes outlive the call.
    if unsafe { CreateDirectoryW(path.as_ptr(), &attributes) } == 0 {
        let err = io::Error::last_os_error();
        // Another process may have created it meanwhile.
        if !folder.is_dir() {
            return Err(err);
        }
    }
    Ok(())
}

/// Returns options that create files with the access of their folder.
pub(crate) fn private_options() -> OpenOptions {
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
pub(crate) fn process_runs(pid: u32) -> bool {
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

/// Starts the child of command without a console window, in a process
/// group of its own, and outside the job of this process unless the job
/// refuses that. A service left inside a job admits no run (Spec 110,
/// Windows Run Isolation).
pub(super) fn spawn_detached(command: &mut Command) -> io::Result<Child> {
    command.creation_flags(CREATE_NO_WINDOW | CREATE_NEW_PROCESS_GROUP | CREATE_BREAKAWAY_FROM_JOB);
    match command.spawn() {
        Err(err) if err.raw_os_error() == Some(ERROR_ACCESS_DENIED as i32) => {
            command.creation_flags(CREATE_NO_WINDOW | CREATE_NEW_PROCESS_GROUP);
            command.spawn()
        }
        spawned => spawned,
    }
}

/// Reports whether this process runs inside a job object.
pub(super) fn in_job() -> io::Result<bool> {
    let mut inside = 0;
    // SAFETY: the pseudo handle needs no closing, and a null job asks about
    // any job.
    if unsafe { IsProcessInJob(GetCurrentProcess(), ptr::null_mut(), &mut inside) } == 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(inside != 0)
}

/// Starts host again as the service host outside the job of this process,
/// and returns its process once it started: with CREATE_BREAKAWAY_FROM_JOB,
/// or where the job refuses that, as the job of the logon task does, as a
/// child of Explorer, which runs in no job (RFC 033, Windows service check).
pub(super) fn relaunch(host: &Path) -> io::Result<OwnedHandle> {
    let spawned = Command::new(host)
        .args([super::FLAG, RELAUNCHED])
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .creation_flags(CREATE_NO_WINDOW | CREATE_BREAKAWAY_FROM_JOB)
        .spawn();
    match spawned {
        Ok(child) => Ok(child.into()),
        Err(err) if err.raw_os_error() == Some(ERROR_ACCESS_DENIED as i32) => {
            spawn_from_shell(host)
        }
        Err(err) => Err(err),
    }
}

/// Starts host, relaunched, as a child of the shell.
fn spawn_from_shell(host: &Path) -> io::Result<OwnedHandle> {
    let shell = shell_process()?;
    let mut size = 0;
    // SAFETY: a null list asks only for the size of a list of one attribute.
    unsafe { InitializeProcThreadAttributeList(ptr::null_mut(), 1, 0, &mut size) };
    // u64 elements keep the list aligned.
    let mut list = vec![0u64; size.div_ceil(size_of::<u64>())];
    let attributes = list.as_mut_ptr().cast::<c_void>();
    // SAFETY: attributes holds size bytes.
    if unsafe { InitializeProcThreadAttributeList(attributes, 1, 0, &mut size) } == 0 {
        return Err(io::Error::last_os_error());
    }
    let parent: HANDLE = shell.as_raw_handle();
    let started = start_child(host, attributes, &parent);
    // SAFETY: attributes was initialized above.
    unsafe { DeleteProcThreadAttributeList(attributes) };
    started
}

/// Starts host, relaunched, with parent as its parent process, through the
/// initialized attribute list attributes.
fn start_child(host: &Path, attributes: *mut c_void, parent: &HANDLE) -> io::Result<OwnedHandle> {
    // SAFETY: attributes is initialized, and parent outlives the list, which
    // CreateProcessW reads.
    if unsafe {
        UpdateProcThreadAttribute(
            attributes,
            0,
            PROC_THREAD_ATTRIBUTE_PARENT_PROCESS as usize,
            ptr::from_ref(parent).cast(),
            size_of::<HANDLE>(),
            ptr::null_mut(),
            ptr::null(),
        )
    } == 0
    {
        return Err(io::Error::last_os_error());
    }
    let mut startup = STARTUPINFOEXW::default();
    startup.StartupInfo.cb = size_of::<STARTUPINFOEXW>() as u32;
    startup.lpAttributeList = attributes;
    let application = wide_os(host.as_os_str());
    let mut command_line = relaunch_command_line(host);
    let mut process = PROCESS_INFORMATION::default();
    // SAFETY: the strings are NUL-terminated, command_line is writable, and
    // startup and process outlive the call. The host keeps the working
    // folder of this process, which the service and its runs inherit, so
    // that none holds the copy's folder open.
    if unsafe {
        CreateProcessW(
            application.as_ptr(),
            command_line.as_mut_ptr(),
            ptr::null(),
            ptr::null(),
            0,
            EXTENDED_STARTUPINFO_PRESENT | CREATE_NO_WINDOW,
            ptr::null(),
            ptr::null(),
            &startup.StartupInfo,
            &mut process,
        )
    } == 0
    {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: the call opened both handles, which nothing else owns.
    unsafe {
        drop(OwnedHandle::from_raw_handle(process.hThread));
        Ok(OwnedHandle::from_raw_handle(process.hProcess))
    }
}

/// Waits until process, opened with the right to synchronize, exits.
pub(super) fn wait_exit(process: &OwnedHandle) -> io::Result<()> {
    // SAFETY: process is an open handle.
    if unsafe { WaitForSingleObject(process.as_raw_handle(), INFINITE) } == WAIT_FAILED {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

/// Returns the command line of the host at host, relaunched. A Windows path
/// holds no quote.
fn relaunch_command_line(host: &Path) -> Vec<u16> {
    let mut line = OsString::from("\"");
    line.push(host.as_os_str());
    line.push(format!("\" {} {RELAUNCHED}", super::FLAG));
    wide_os(&line)
}

/// Opens the process of the shell's window, Explorer, to start a child of
/// it. It waits up to SHELL_WAIT for that window.
fn shell_process() -> io::Result<OwnedHandle> {
    let deadline = Instant::now() + SHELL_WAIT;
    loop {
        // SAFETY: GetShellWindow takes no argument.
        let window = unsafe { GetShellWindow() };
        let mut pid = 0;
        if !window.is_null() {
            // SAFETY: pid outlives the call; a window that closed meanwhile
            // names no process.
            unsafe { GetWindowThreadProcessId(window, &mut pid) };
        }
        if pid != 0 {
            // SAFETY: the handle, if any, is owned below.
            let process = unsafe { OpenProcess(PROCESS_CREATE_PROCESS, 0, pid) };
            if process.is_null() {
                return Err(io::Error::last_os_error());
            }
            // SAFETY: process is an open handle that nothing else owns.
            return Ok(unsafe { OwnedHandle::from_raw_handle(process) });
        }
        if Instant::now() >= deadline {
            return Err(io::Error::new(
                io::ErrorKind::TimedOut,
                "The Windows shell did not start",
            ));
        }
        thread::sleep(SHELL_POLL);
    }
}

/// Runs exchange, which talks to the host over the IPC pipe, and gives up
/// once it takes longer than RESPONSE_TIMEOUT: a pipe has no timeout of its
/// own.
pub(super) fn within_deadline<T: Send + 'static>(
    exchange: impl FnOnce() -> T + Send + 'static,
) -> io::Result<T> {
    within(RESPONSE_TIMEOUT, exchange)
}

/// Runs exchange on a thread of its own, and cancels the I/O that the thread
/// waits on once exchange takes longer than timeout.
fn within<T: Send + 'static>(
    timeout: Duration,
    exchange: impl FnOnce() -> T + Send + 'static,
) -> io::Result<T> {
    let (done, finished) = mpsc::channel();
    let worker = thread::spawn(move || {
        let _ = done.send(exchange());
    });
    match finished.recv_timeout(timeout) {
        Ok(result) => Ok(result),
        Err(RecvTimeoutError::Timeout) => {
            // SAFETY: worker keeps the handle of its thread open.
            unsafe { CancelSynchronousIo(worker.as_raw_handle()) };
            Err(io::Error::new(
                io::ErrorKind::TimedOut,
                format!("no answer within {} seconds", timeout.as_secs()),
            ))
        }
        Err(RecvTimeoutError::Disconnected) => {
            Err(io::Error::other("the request ended without an answer"))
        }
    }
}

/// Listens on the IPC pipe of the user, which only the user can open and
/// only from this computer. The caller holds the host lock, so a pipe of
/// that name that exists already is not the host's, and fails the call.
pub(super) fn listen(_run: &Path) -> io::Result<Listener> {
    let sid = user_sid()?;
    let name = wide(&pipe_name(&sid));
    let security = SecurityDescriptor::new(&format!("D:P(A;;GA;;;{sid})"))?;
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
    /// Returns the descriptor that the string sddl describes.
    fn new(sddl: &str) -> io::Result<Self> {
        let sddl = wide(sddl);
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
pub(super) fn user_sid() -> io::Result<String> {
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
    wide_os(OsStr::new(text))
}

/// Returns text NUL-terminated, as Windows takes it.
pub(super) fn wide_os(text: &OsStr) -> Vec<u16> {
    text.encode_wide().chain([0]).collect()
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
    let server = server_process(&pipe, PROCESS_QUERY_LIMITED_INFORMATION)?;
    if process_sid(server.as_raw_handle())? != sid {
        return Err(io::Error::new(
            io::ErrorKind::PermissionDenied,
            "The pipe of the Dagu Desktop service belongs to another account",
        ));
    }
    Ok(pipe)
}

/// Returns the process of the host that serves connection, opened with the
/// right to synchronize, so that wait_exit can wait on it.
pub(super) fn host_process(connection: &Connection) -> io::Result<OwnedHandle> {
    server_process(connection, PROCESS_SYNCHRONIZE)
}

/// Opens the process that serves pipe, the client end of a named pipe, with
/// access.
fn server_process(pipe: &File, access: PROCESS_ACCESS_RIGHTS) -> io::Result<OwnedHandle> {
    let mut pid = 0;
    // SAFETY: pipe is the open client end of a named pipe.
    if unsafe { GetNamedPipeServerProcessId(pipe.as_raw_handle(), &mut pid) } == 0 {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: the handle, if any, is owned below.
    let server = unsafe { OpenProcess(access, 0, pid) };
    if server.is_null() {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: server is an open process handle that nothing else owns.
    Ok(unsafe { OwnedHandle::from_raw_handle(server) })
}

#[cfg(test)]
mod tests {
    use std::io::Read;

    use windows_sys::Win32::Foundation::ERROR_SUCCESS;
    use windows_sys::Win32::Security::Authorization::{
        ConvertSecurityDescriptorToStringSecurityDescriptorW, GetNamedSecurityInfoW, SE_FILE_OBJECT,
    };
    use windows_sys::Win32::Security::DACL_SECURITY_INFORMATION;

    use super::*;
    use crate::service::testing::TestDir;

    /// Returns the access list of path in the string format of Windows.
    fn access_list(path: &Path) -> String {
        let name = wide_os(path.as_os_str());
        let (mut dacl, mut descriptor) = (ptr::null_mut(), ptr::null_mut());
        // SAFETY: name is NUL-terminated; the descriptor is released below.
        let code = unsafe {
            GetNamedSecurityInfoW(
                name.as_ptr(),
                SE_FILE_OBJECT,
                DACL_SECURITY_INFORMATION,
                ptr::null_mut(),
                ptr::null_mut(),
                &mut dacl,
                ptr::null_mut(),
                &mut descriptor,
            )
        };
        assert_eq!(code, ERROR_SUCCESS);
        let list = sddl(descriptor);
        // SAFETY: the descriptor came from LocalAlloc.
        unsafe { LocalFree(descriptor) };
        list
    }

    /// Returns the access list of descriptor in the string format of
    /// Windows, which abbreviates well-known accounts.
    fn sddl(descriptor: PSECURITY_DESCRIPTOR) -> String {
        let mut text = ptr::null_mut();
        // SAFETY: descriptor is valid; the string is released below.
        let converted = unsafe {
            ConvertSecurityDescriptorToStringSecurityDescriptorW(
                descriptor,
                SDDL_REVISION_1,
                DACL_SECURITY_INFORMATION,
                &mut text,
                ptr::null_mut(),
            )
        };
        assert_ne!(converted, 0);
        // SAFETY: text is NUL-terminated and came from LocalAlloc.
        unsafe {
            let list = wide_string(text).to_string_lossy().into_owned();
            LocalFree(text.cast());
            list
        }
    }

    #[test]
    fn create_private_dir_grants_only_the_user() {
        let dir = TestDir::new();
        let folder = dir.0.join("a").join("b");

        create_private_dir(&folder).unwrap();

        // One entry, protected from inheritance, grants the user full access.
        let only_user =
            SecurityDescriptor::new(&format!("D:P(A;OICI;FA;;;{})", user_sid().unwrap())).unwrap();
        let expected = sddl(only_user.0);
        assert_eq!(access_list(&dir.0.join("a")), expected);
        assert_eq!(access_list(&folder), expected);
    }

    #[test]
    fn within_gives_up_on_a_silent_pipe() {
        let (mut reader, _writer) = io::pipe().unwrap();

        let err = within(Duration::from_millis(100), move || reader.read(&mut [0; 1])).unwrap_err();

        assert_eq!(err.kind(), io::ErrorKind::TimedOut);
    }
}
