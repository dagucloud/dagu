// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Registration of the service with Task Scheduler on Windows (RFC 033).
//!
//! ```text
//! %LOCALAPPDATA%\Dagu Desktop\       the Desktop folder, where the app installs
//!   dagu-desktop.exe ------------+   the app, which the installer replaces
//!   bin\dagu.exe ------------+   |
//!                            v   v
//!   versions\<version>\
//!     dagu-desktop.exe           the host, which the task starts with --service
//!     dagu.exe                   the service, which the host starts
//!     install-owner              managed-copy
//! ```
//!
//! The task of the user starts the host at logon. The task's process starts
//! the host outside the task's job, waits on it, and starts it again when
//! it exits, while the copy stays the active version. Should the task's
//! process die, the task starts again within a minute. The settings file
//! names the version whose copy the task starts, so the installer replaces
//! only files that nothing holds open.
//!
//! An app of another version hands the service over when it starts:
//!
//! ```text
//! copy the app to versions\<new>
//! activeVersion = <new>      the old task's process starts no host again
//! end the hosts of <old>     runs started from <old> keep running
//! register the task for <new>, which starts its host
//! remove <old> once nothing runs from it
//! ```
//!
//! The settings file records the handoff: a start that stops part way is
//! finished by the next one.

use std::ffi::OsString;
use std::fs;
use std::io;
use std::os::windows::io::{AsRawHandle, FromRawHandle, OwnedHandle};
use std::os::windows::process::CommandExt;
use std::path::{Component, Path, PathBuf};
use std::process::{Command, Output, Stdio};
use std::thread;
use std::time::{Duration, Instant};

use serde::Deserialize;
use windows_sys::Win32::Foundation::INVALID_HANDLE_VALUE;
use windows_sys::Win32::System::Diagnostics::ToolHelp::{
    CreateToolhelp32Snapshot, PROCESSENTRY32W, Process32FirstW, Process32NextW, TH32CS_SNAPPROCESS,
};
use windows_sys::Win32::System::Threading::{
    CREATE_NO_WINDOW, OpenProcess, PROCESS_NAME_WIN32, PROCESS_QUERY_LIMITED_INFORMATION,
    PROCESS_TERMINATE, QueryFullProcessImageNameW, TerminateProcess,
};

use super::{FLAG, ipc, os, settings, settings_file};

/// The folder of the copies in the Desktop folder.
const VERSIONS: &str = "versions";
/// The member of the settings file that names the version whose copy the
/// task starts.
const ACTIVE_VERSION: &str = "activeVersion";
/// The version of this app, which names its copy.
const VERSION: &str = env!("CARGO_PKG_VERSION");
const HOST: &str = "dagu-desktop.exe";
const DAGU: &str = "dagu.exe";
/// The marker that leaves updating the copied `dagu` to Dagu Desktop
/// (Spec 110, Install Ownership).
const INSTALL_OWNER: &str = "install-owner";
const MANAGED_COPY: &[u8] = b"managed-copy\n";
/// The task of a user is this, then the user's SID: the names of tasks are
/// shared by every user of the computer.
const TASK_PREFIX: &str = "Dagu Desktop-";
const SCHTASKS: &str = "schtasks.exe";
/// How long removing the service waits for its processes to exit.
const STOP_WAIT: Duration = Duration::from_secs(30);
const STOP_POLL: Duration = Duration::from_millis(200);
/// Another process, such as a virus scanner, may hold a file of a copy
/// briefly after the copy stops; removing it retries this often.
const REMOVE_ATTEMPTS: u32 = 25;
const REMOVE_RETRY: Duration = Duration::from_millis(200);
/// The longest image path that the removal reads of a process.
const MAX_IMAGE_PATH: usize = 32 * 1024;
/// A host that exits after running this long starts again at once. One that
/// exits sooner starts again after RESTART_DELAY, doubled for each such exit
/// in a row, up to MAX_RESTART_DELAY.
const STEADY_RUN: Duration = Duration::from_secs(60);
const RESTART_DELAY: Duration = Duration::from_secs(1);
const MAX_RESTART_DELAY: Duration = Duration::from_secs(60);

/// Task Scheduler, as far as the task of the user goes.
trait Scheduler {
    /// Registers the task to start host as the service host at logon and
    /// every minute, replacing an earlier registration, and starts it now.
    fn register(&self, host: &Path) -> io::Result<()>;
    /// Deletes the task, unless there is none.
    fn delete(&self) -> io::Result<()>;
}

/// The task of the user, which `schtasks.exe` manages.
struct UserTask {
    name: String,
    sid: String,
    /// Where the definition of the task is written for `schtasks.exe`.
    definition: PathBuf,
}

/// The member of the settings file that the registration reads.
#[derive(Default, Deserialize)]
#[serde(rename_all = "camelCase")]
struct Recorded {
    active_version: Option<String>,
}

/// A process that runs from the copies: a host, or a service that a host
/// started.
struct Running {
    process: OwnedHandle,
    host: bool,
}

/// The hosts that the task's process keeps running.
trait Hosts {
    type Process;
    /// Returns the host that runs, if any.
    fn running(&self) -> io::Result<Option<Self::Process>>;
    /// Starts a host.
    fn start(&self) -> io::Result<Self::Process>;
    /// Waits until process exits, and returns how long it waited.
    fn wait(&self, process: Self::Process) -> io::Result<Duration>;
    /// Waits for delay before the next start.
    fn pause(&self, delay: Duration);
}

/// The hosts of the copy at executable, which run outside the task's job.
struct Relaunched<'a> {
    executable: &'a Path,
}

/// Registers the task that starts the host of this app's version at logon,
/// and starts it now. Unless that version is active, it first copies the
/// host and `dagu` of this app to `versions\<version>` and hands the service
/// over to it.
pub(crate) fn ensure() -> io::Result<()> {
    let desktop = os::desktop_folder()?;
    let task = UserTask::new(&desktop)?;
    install(&std::env::current_exe()?, &desktop, VERSION, &task)
}

/// Stops the service and removes its task and every copy, for the
/// uninstaller. Runs in progress keep running; the data and the settings
/// stay, without the active version.
pub(crate) fn remove() -> io::Result<()> {
    let desktop = os::desktop_folder()?;
    remove_from(&desktop, &UserTask::new(&desktop)?)
}

/// Keeps the host at executable running from the process of the task:
/// it waits on the host that runs, or starts one, and starts it again after
/// it exits. It returns once the copy of executable is no longer the active
/// version, as after an uninstall.
pub(crate) fn watch(executable: &Path) -> io::Result<()> {
    let settings = settings_file(&os::desktop_folder()?);
    let version = executable
        .parent()
        .and_then(Path::file_name)
        .and_then(|name| name.to_str());
    keep_running(&settings, version, &Relaunched { executable })
}

/// Keeps a host of hosts running while the settings file at settings names
/// version as the active version.
fn keep_running<H: Hosts>(settings: &Path, version: Option<&str>, hosts: &H) -> io::Result<()> {
    let Some(version) = version else {
        return Ok(());
    };
    let mut early_exits = 0;
    while active_version(settings)?.as_deref() == Some(version) {
        let process = match hosts.running()? {
            Some(process) => process,
            None => hosts.start()?,
        };
        if hosts.wait(process)? >= STEADY_RUN {
            early_exits = 0;
            continue;
        }
        hosts.pause(restart_delay(early_exits));
        early_exits = early_exits.saturating_add(1);
    }
    Ok(())
}

/// Returns the delay before starting a host again after early_exits earlier
/// early exits in a row.
fn restart_delay(early_exits: u32) -> Duration {
    RESTART_DELAY
        .saturating_mul(2u32.saturating_pow(early_exits))
        .min(MAX_RESTART_DELAY)
}

/// Registers the task for the app at executable, as ensure does, with
/// version as the version of the app.
fn install(
    executable: &Path,
    desktop: &Path,
    version: &str,
    scheduler: &dyn Scheduler,
) -> io::Result<()> {
    let settings = settings_file(desktop);
    let versions = desktop.join(VERSIONS);
    let active = active_version(&settings)?.filter(|active| is_whole(&versions.join(active)));
    // The version becomes active before the hosts of other copies end, so
    // that their task's process does not start them again.
    if active.as_deref() != Some(version) {
        make_copy(executable, &versions, version)?;
        set_active_version(&settings, Some(version))?;
        if let Some(previous) = &active {
            super::handed_over(previous);
        }
    }
    for other in other_copies(&versions, version)? {
        end_hosts(&other)?;
    }
    scheduler.register(&versions.join(version).join(HOST))?;
    for other in other_copies(&versions, version)? {
        if running_in(&other)?.is_empty() {
            let _ = fs::remove_dir_all(&other);
        }
    }
    Ok(())
}

/// Returns the copies in versions other than the copy of version.
fn other_copies(versions: &Path, version: &str) -> io::Result<Vec<PathBuf>> {
    let entries = match fs::read_dir(versions) {
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(Vec::new()),
        entries => entries?,
    };
    let mut others = Vec::new();
    for entry in entries {
        let entry = entry?;
        if entry.file_type()?.is_dir() && entry.file_name() != version {
            others.push(entry.path());
        }
    }
    Ok(others)
}

/// Ends the hosts that run from copy, which closes the lifeline of their
/// service, and waits up to STOP_WAIT until none runs. Runs that the
/// service started keep running.
fn end_hosts(copy: &Path) -> io::Result<()> {
    let deadline = Instant::now() + STOP_WAIT;
    loop {
        let hosts: Vec<Running> = running_in(copy)?
            .into_iter()
            .filter(|process| process.host)
            .collect();
        if hosts.is_empty() {
            return Ok(());
        }
        for host in &hosts {
            // SAFETY: the handle is open with PROCESS_TERMINATE.
            unsafe { TerminateProcess(host.process.as_raw_handle(), 1) };
        }
        if Instant::now() >= deadline {
            return Err(io::Error::new(
                io::ErrorKind::TimedOut,
                format!("A Dagu Desktop host still runs from {}", copy.display()),
            ));
        }
        thread::sleep(STOP_POLL);
    }
}

/// Removes the task and the copies in the Desktop folder desktop. The task
/// goes first, so that nothing starts a host again, and the active version
/// next, so that a later app registers its own copy should a copy outlast
/// the removal. A settings file that cannot be updated stops neither.
fn remove_from(desktop: &Path, scheduler: &dyn Scheduler) -> io::Result<()> {
    scheduler.delete()?;
    let cleared = set_active_version(&settings_file(desktop), None);
    let versions = desktop.join(VERSIONS);
    stop(&versions)?;
    remove_folder(&versions)?;
    cleared
}

/// Removes folder and what it holds, retrying while another process holds
/// a file in it.
fn remove_folder(folder: &Path) -> io::Result<()> {
    let mut attempt = 1;
    loop {
        match fs::remove_dir_all(folder) {
            Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(()),
            Err(_) if attempt < REMOVE_ATTEMPTS => {
                attempt += 1;
                thread::sleep(REMOVE_RETRY);
            }
            removed => return removed,
        }
    }
}

/// Returns the active version that the settings file at path names.
fn active_version(path: &Path) -> io::Result<Option<String>> {
    let recorded = match fs::read(path) {
        Ok(data) => serde_json::from_slice::<Recorded>(&data).map_err(|err| {
            io::Error::other(format!(
                "Cannot read Dagu Desktop settings {}: {err}",
                path.display()
            ))
        })?,
        Err(err) if err.kind() == io::ErrorKind::NotFound => Recorded::default(),
        Err(err) => return Err(err),
    };
    match recorded.active_version {
        Some(version) if !is_folder_name(&version) => Err(io::Error::other(format!(
            "Invalid {ACTIVE_VERSION} {version:?} in Dagu Desktop settings {}",
            path.display()
        ))),
        version => Ok(version),
    }
}

/// Records version as the active version in the settings file at path, or
/// with None, that no version is active.
fn set_active_version(path: &Path, version: Option<&str>) -> io::Result<()> {
    settings::update(path, |settings| match version {
        Some(version) => settings
            .insert(ACTIVE_VERSION.to_owned(), version.into())
            .is_none_or(|old| old != version),
        None => settings.remove(ACTIVE_VERSION).is_some(),
    })
}

fn is_folder_name(name: &str) -> bool {
    let mut components = Path::new(name).components();
    matches!(
        (components.next(), components.next()),
        (Some(Component::Normal(_)), None)
    )
}

/// Copies the host at executable and the `dagu` it bundles to version in
/// versions. A copy appears whole or not at all, and a whole one stays as it
/// is. One that a failed removal left in part is made again.
fn make_copy(executable: &Path, versions: &Path, version: &str) -> io::Result<()> {
    let copy = versions.join(version);
    if is_whole(&copy) {
        return Ok(());
    }
    if copy.exists() {
        fs::remove_dir_all(&copy)?;
    }
    os::create_private_dir(versions)?;
    let temp = versions.join(format!(".{version}.{}.tmp", std::process::id()));
    let made = fill_copy(executable, &temp).and_then(|()| os::replace(&temp, &copy));
    if made.is_err() {
        let _ = fs::remove_dir_all(&temp);
    }
    made
}

/// Reports whether copy holds both executables, as each copy that make_copy
/// makes does.
fn is_whole(copy: &Path) -> bool {
    copy.join(HOST).is_file() && copy.join(DAGU).is_file()
}

fn fill_copy(executable: &Path, copy: &Path) -> io::Result<()> {
    os::create_private_dir(copy)?;
    fs::copy(executable, copy.join(HOST))?;
    fs::copy(super::dagu_of(executable), copy.join(DAGU))?;
    super::write_private(&copy.join(INSTALL_OWNER), MANAGED_COPY)
}

/// Stops the service that runs from versions: it ends each host there, which
/// closes the lifeline of its service, and waits until no process runs from
/// there, up to STOP_WAIT. Runs start from other copies and keep running.
fn stop(versions: &Path) -> io::Result<()> {
    let deadline = Instant::now() + STOP_WAIT;
    loop {
        let running = running_in(versions)?;
        if running.is_empty() {
            return Ok(());
        }
        for host in running.iter().filter(|process| process.host) {
            // SAFETY: the handle is open with PROCESS_TERMINATE.
            unsafe { TerminateProcess(host.process.as_raw_handle(), 1) };
        }
        if Instant::now() >= deadline {
            return Err(io::Error::new(
                io::ErrorKind::TimedOut,
                format!("Dagu still runs from {}", versions.display()),
            ));
        }
        thread::sleep(STOP_POLL);
    }
}

/// Returns the processes of the user whose executable is a host or a `dagu`
/// in folder.
fn running_in(folder: &Path) -> io::Result<Vec<Running>> {
    let mut prefix = folder.as_os_str().to_string_lossy().to_lowercase();
    prefix.push('\\');
    // SAFETY: the snapshot, if any, is owned below.
    let snapshot = unsafe { CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0) };
    if snapshot == INVALID_HANDLE_VALUE {
        return Err(io::Error::last_os_error());
    }
    // SAFETY: snapshot is an open handle that nothing else owns.
    let snapshot = unsafe { OwnedHandle::from_raw_handle(snapshot) };
    let mut entry = PROCESSENTRY32W {
        dwSize: size_of::<PROCESSENTRY32W>() as u32,
        ..PROCESSENTRY32W::default()
    };
    let mut running = Vec::new();
    // SAFETY: entry outlives the calls, and its size is set.
    let mut found = unsafe { Process32FirstW(snapshot.as_raw_handle(), &mut entry) } != 0;
    while found {
        let length = entry
            .szExeFile
            .iter()
            .position(|unit| *unit == 0)
            .unwrap_or(entry.szExeFile.len());
        let name = String::from_utf16_lossy(&entry.szExeFile[..length]);
        let host = name.eq_ignore_ascii_case(HOST);
        if (host || name.eq_ignore_ascii_case(DAGU))
            && let Some(process) = open_in(entry.th32ProcessID, &prefix)
        {
            running.push(Running { process, host });
        }
        // SAFETY: as above.
        found = unsafe { Process32NextW(snapshot.as_raw_handle(), &mut entry) } != 0;
    }
    Ok(running)
}

/// Opens the process pid when its executable lies under prefix, a folder in
/// lowercase with a trailing separator. Processes of other users do not
/// open.
fn open_in(pid: u32, prefix: &str) -> Option<OwnedHandle> {
    // SAFETY: the handle, if any, is owned below.
    let process = unsafe {
        OpenProcess(
            PROCESS_QUERY_LIMITED_INFORMATION | PROCESS_TERMINATE,
            0,
            pid,
        )
    };
    if process.is_null() {
        return None;
    }
    // SAFETY: process is an open handle that nothing else owns.
    let process = unsafe { OwnedHandle::from_raw_handle(process) };
    let mut image = vec![0u16; MAX_IMAGE_PATH];
    let mut length = image.len() as u32;
    // SAFETY: image holds length units.
    let read = unsafe {
        QueryFullProcessImageNameW(
            process.as_raw_handle(),
            PROCESS_NAME_WIN32,
            image.as_mut_ptr(),
            &mut length,
        )
    };
    if read == 0 {
        return None;
    }
    String::from_utf16_lossy(&image[..length as usize])
        .to_lowercase()
        .starts_with(prefix)
        .then_some(process)
}

impl Hosts for Relaunched<'_> {
    type Process = OwnedHandle;

    fn running(&self) -> io::Result<Option<OwnedHandle>> {
        ipc::host_process()
    }

    fn start(&self) -> io::Result<OwnedHandle> {
        os::relaunch(self.executable)
    }

    fn wait(&self, process: OwnedHandle) -> io::Result<Duration> {
        let started = Instant::now();
        os::wait_exit(&process)?;
        Ok(started.elapsed())
    }

    fn pause(&self, delay: Duration) {
        thread::sleep(delay);
    }
}

impl UserTask {
    /// Returns the task of the user, whose definition goes to the Desktop
    /// folder desktop.
    fn new(desktop: &Path) -> io::Result<Self> {
        let sid = os::user_sid()?;
        Ok(Self {
            name: format!("{TASK_PREFIX}{sid}"),
            sid,
            definition: desktop.join(format!("task.{}.xml", std::process::id())),
        })
    }

    /// Runs `schtasks.exe` with args, and fails with its output unless it
    /// succeeds.
    fn schtasks<I>(&self, args: I) -> io::Result<()>
    where
        I: IntoIterator,
        I::Item: Into<OsString>,
    {
        let args: Vec<OsString> = args.into_iter().map(Into::into).collect();
        let Output {
            status,
            stdout,
            stderr,
        } = Command::new(os::system_folder()?.join(SCHTASKS))
            .args(&args)
            .stdin(Stdio::null())
            .creation_flags(CREATE_NO_WINDOW)
            .output()?;
        if status.success() {
            return Ok(());
        }
        let output = if stderr.is_empty() { stdout } else { stderr };
        Err(io::Error::other(format!(
            "schtasks {}: {} ({status})",
            args.first()
                .map(|arg| arg.to_string_lossy())
                .unwrap_or_default(),
            String::from_utf8_lossy(&output).trim()
        )))
    }
}

impl Scheduler for UserTask {
    fn register(&self, host: &Path) -> io::Result<()> {
        // Task Scheduler reads a definition in UTF-16 after a byte order
        // mark.
        let mut definition = vec![0xFF, 0xFE];
        definition.extend(
            task_definition(&self.sid, host)
                .encode_utf16()
                .flat_map(u16::to_le_bytes),
        );
        super::write_private(&self.definition, &definition)?;
        // Replacing the task leaves its process running, and while it runs,
        // IgnoreNew skips the start below, so the process ends first. The
        // host runs outside the task's job and stays; the started task waits
        // on it. Ending a task that does not exist yet fails harmlessly.
        let _ = self.schtasks(["/End", "/TN", self.name.as_str()]);
        let created = self.schtasks([
            OsString::from("/Create"),
            "/TN".into(),
            (&self.name).into(),
            "/XML".into(),
            self.definition.clone().into(),
            "/F".into(),
        ]);
        let _ = fs::remove_file(&self.definition);
        created?;
        // The registration trigger may have started the task already, which
        // makes this start a no-op.
        self.schtasks(["/Run", "/TN", self.name.as_str()])
    }

    fn delete(&self) -> io::Result<()> {
        match self.schtasks(["/Delete", "/TN", self.name.as_str(), "/F"]) {
            // schtasks fails alike for a task that does not exist, so a
            // failed delete counts only while a query still finds the task.
            Err(err) if self.schtasks(["/Query", "/TN", self.name.as_str()]).is_ok() => Err(err),
            _ => Ok(()),
        }
    }
}

/// Returns the definition of the task of the user whose SID is sid, which
/// starts host at logon and again every minute while the user stays logged
/// on, never a second time while one runs, with no time limit and on
/// battery too. A repetition starts only once its trigger fires, so the
/// task also starts on registration and repeats from there, for the logon
/// in which the app registers it.
fn task_definition(sid: &str, host: &Path) -> String {
    let host = host
        .to_string_lossy()
        .replace('&', "&amp;")
        .replace('<', "&lt;")
        .replace('>', "&gt;");
    format!(
        r#"<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Starts the background service of Dagu Desktop.</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Repetition>
        <Interval>PT1M</Interval>
        <StopAtDurationEnd>false</StopAtDurationEnd>
      </Repetition>
      <Enabled>true</Enabled>
      <UserId>{sid}</UserId>
    </LogonTrigger>
    <RegistrationTrigger>
      <Repetition>
        <Interval>PT1M</Interval>
        <StopAtDurationEnd>false</StopAtDurationEnd>
      </Repetition>
      <Enabled>true</Enabled>
    </RegistrationTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>{sid}</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>"{host}"</Command>
      <Arguments>{FLAG}</Arguments>
    </Exec>
  </Actions>
</Task>
"#
    )
}

#[cfg(test)]
mod tests {
    use std::cell::{Cell, RefCell};
    use std::collections::VecDeque;

    use serde_json::Value;

    use super::*;
    use crate::service::testing::TestDir;

    /// Records what the app asks of Task Scheduler.
    #[derive(Default)]
    struct FakeScheduler {
        registered: RefCell<Vec<PathBuf>>,
        deleted: RefCell<bool>,
    }

    impl Scheduler for FakeScheduler {
        fn register(&self, host: &Path) -> io::Result<()> {
            self.registered.borrow_mut().push(host.to_owned());
            Ok(())
        }

        fn delete(&self) -> io::Result<()> {
            *self.deleted.borrow_mut() = true;
            Ok(())
        }
    }

    /// Hosts that run for the given times, one after another. Once the last
    /// exits, the settings name no active version, as an uninstall leaves
    /// them.
    struct FakeHosts {
        settings: PathBuf,
        /// Whether a host runs when the watch begins.
        running: Cell<bool>,
        runs: RefCell<VecDeque<Duration>>,
        started: Cell<usize>,
        pauses: RefCell<Vec<Duration>>,
    }

    impl FakeHosts {
        fn new(settings: &Path, running: bool, runs: &[Duration]) -> Self {
            Self {
                settings: settings.to_owned(),
                running: Cell::new(running),
                runs: RefCell::new(runs.iter().copied().collect()),
                started: Cell::default(),
                pauses: RefCell::default(),
            }
        }
    }

    impl Hosts for FakeHosts {
        type Process = ();

        fn running(&self) -> io::Result<Option<()>> {
            Ok(self.running.take().then_some(()))
        }

        fn start(&self) -> io::Result<()> {
            self.started.set(self.started.get() + 1);
            Ok(())
        }

        fn wait(&self, (): ()) -> io::Result<Duration> {
            let mut runs = self.runs.borrow_mut();
            let run = runs.pop_front().expect("no host should start again");
            if runs.is_empty() {
                set_active_version(&self.settings, None)?;
            }
            Ok(run)
        }

        fn pause(&self, delay: Duration) {
            self.pauses.borrow_mut().push(delay);
        }
    }

    /// Returns the settings file of a Desktop folder in dir whose active
    /// version is version.
    fn settings_with(dir: &TestDir, version: &str) -> PathBuf {
        let settings = settings_file(&dir.0);
        set_active_version(&settings, Some(version)).unwrap();
        settings
    }

    const STEADY: Duration = Duration::from_secs(3600);

    #[test]
    fn keep_running_starts_a_host_again_after_it_exits() {
        let dir = TestDir::new();
        let settings = settings_with(&dir, "1.0.0");
        let hosts = FakeHosts::new(&settings, false, &[STEADY, STEADY]);

        keep_running(&settings, Some("1.0.0"), &hosts).unwrap();

        assert_eq!(hosts.started.get(), 2);
        assert!(hosts.pauses.borrow().is_empty());
    }

    #[test]
    fn keep_running_waits_on_a_running_host() {
        let dir = TestDir::new();
        let settings = settings_with(&dir, "1.0.0");
        let hosts = FakeHosts::new(&settings, true, &[STEADY, STEADY]);

        keep_running(&settings, Some("1.0.0"), &hosts).unwrap();

        assert_eq!(hosts.started.get(), 1);
    }

    /// Each early exit doubles the delay up to its limit, and a steady run
    /// resets it.
    #[test]
    fn keep_running_delays_a_host_that_keeps_exiting() {
        let dir = TestDir::new();
        let settings = settings_with(&dir, "1.0.0");
        let mut runs = vec![Duration::ZERO; 7];
        runs.extend([STEADY, Duration::ZERO, STEADY]);
        let hosts = FakeHosts::new(&settings, false, &runs);

        keep_running(&settings, Some("1.0.0"), &hosts).unwrap();

        let seconds: Vec<u64> = hosts
            .pauses
            .borrow()
            .iter()
            .map(Duration::as_secs)
            .collect();
        assert_eq!(seconds, [1, 2, 4, 8, 16, 32, 60, 1]);
    }

    /// After a handoff or an uninstall, the copy's host stays down.
    #[test]
    fn keep_running_leaves_a_copy_that_is_not_active() {
        let dir = TestDir::new();
        let settings = settings_with(&dir, "2.0.0");
        let hosts = FakeHosts::new(&settings, false, &[]);

        keep_running(&settings, Some("1.0.0"), &hosts).unwrap();

        assert_eq!(hosts.started.get(), 0);
    }

    /// Installs an app in dir as the installer does, and returns its
    /// executable.
    fn fake_app(dir: &Path) -> PathBuf {
        fs::create_dir_all(dir.join("bin")).unwrap();
        fs::write(dir.join(HOST), "host").unwrap();
        fs::write(dir.join("bin").join(DAGU), "dagu").unwrap();
        dir.join(HOST)
    }

    fn settings_of(desktop: &Path) -> Value {
        serde_json::from_slice(&fs::read(settings_file(desktop)).unwrap()).unwrap()
    }

    #[test]
    fn install_copies_the_app_and_registers_its_host() {
        let dir = TestDir::new();
        let app = fake_app(&dir.0.join("app"));
        let desktop = dir.0.join("desktop");
        os::create_private_dir(&desktop).unwrap();
        fs::write(settings_file(&desktop), r#"{"desiredState": "stopped"}"#).unwrap();
        let scheduler = FakeScheduler::default();

        install(&app, &desktop, "1.0.0", &scheduler).unwrap();

        let copy = desktop.join(VERSIONS).join("1.0.0");
        assert_eq!(*scheduler.registered.borrow(), [copy.join(HOST)]);
        assert_eq!(fs::read(copy.join(HOST)).unwrap(), b"host");
        assert_eq!(fs::read(copy.join(DAGU)).unwrap(), b"dagu");
        assert_eq!(fs::read(copy.join(INSTALL_OWNER)).unwrap(), MANAGED_COPY);
        let expected = serde_json::json!({"desiredState": "stopped", "activeVersion": "1.0.0"});
        assert_eq!(settings_of(&desktop), expected);
    }

    /// An app of a new version hands the service over to its own copy, and
    /// the old copy goes once nothing runs from it.
    #[test]
    fn install_hands_the_service_to_a_new_version() {
        let dir = TestDir::new();
        let app = fake_app(&dir.0.join("app"));
        let desktop = dir.0.join("desktop");
        let scheduler = FakeScheduler::default();
        install(&app, &desktop, "1.0.0", &scheduler).unwrap();

        install(&app, &desktop, "1.1.0", &scheduler).unwrap();

        let versions = desktop.join(VERSIONS);
        assert_eq!(
            *scheduler.registered.borrow(),
            [
                versions.join("1.0.0").join(HOST),
                versions.join("1.1.0").join(HOST)
            ]
        );
        assert_eq!(settings_of(&desktop)[ACTIVE_VERSION], "1.1.0");
        assert!(is_whole(&versions.join("1.1.0")));
        assert!(!versions.join("1.0.0").exists());
    }

    /// A handoff that stopped after the switch of the active version is
    /// finished: the host of the old copy ends, while a run started from it
    /// keeps running and keeps the copy.
    #[test]
    fn install_ends_the_hosts_of_other_copies() {
        let dir = TestDir::new();
        let app = fake_app(&dir.0.join("app"));
        let desktop = dir.0.join("desktop");
        let scheduler = FakeScheduler::default();
        install(&app, &desktop, "1.1.0", &scheduler).unwrap();
        let old = desktop.join(VERSIONS).join("1.0.0");
        fs::create_dir_all(&old).unwrap();
        // A copy of cmd.exe named as the host, and one named as dagu.exe,
        // stand in for the old copy's host and a run started from it.
        let cmd = PathBuf::from(std::env::var_os("ComSpec").unwrap());
        let start = |name: &str| {
            fs::copy(&cmd, old.join(name)).unwrap();
            Command::new(old.join(name))
                .args(["/c", "ping -n 60 127.0.0.1 >nul"])
                .creation_flags(CREATE_NO_WINDOW)
                .spawn()
                .unwrap()
        };
        let (mut host, mut run) = (start(HOST), start(DAGU));

        install(&app, &desktop, "1.1.0", &scheduler).unwrap();

        assert!(
            host.try_wait().unwrap().is_some(),
            "the old host still runs"
        );
        assert!(run.try_wait().unwrap().is_none(), "the run ended");
        assert!(old.exists(), "the copy of a run was removed");
        run.kill().unwrap();
        run.wait().unwrap();
    }

    /// A version whose copy is gone cannot run, so the app runs its own.
    #[test]
    fn install_replaces_an_active_version_without_a_copy() {
        let dir = TestDir::new();
        let app = fake_app(&dir.0.join("app"));
        let desktop = dir.0.join("desktop");
        os::create_private_dir(&desktop).unwrap();
        fs::write(settings_file(&desktop), r#"{"activeVersion": "0.9.0"}"#).unwrap();
        let scheduler = FakeScheduler::default();

        install(&app, &desktop, "1.0.0", &scheduler).unwrap();

        let copy = desktop.join(VERSIONS).join("1.0.0");
        assert_eq!(*scheduler.registered.borrow(), [copy.join(HOST)]);
        assert_eq!(settings_of(&desktop)[ACTIVE_VERSION], "1.0.0");
    }

    /// A removal that failed part way leaves a copy without dagu.exe.
    #[test]
    fn install_makes_a_partial_copy_again() {
        let dir = TestDir::new();
        let app = fake_app(&dir.0.join("app"));
        let desktop = dir.0.join("desktop");
        let copy = desktop.join(VERSIONS).join("1.0.0");
        fs::create_dir_all(&copy).unwrap();
        fs::write(copy.join(HOST), "old host").unwrap();
        let scheduler = FakeScheduler::default();

        install(&app, &desktop, "1.0.0", &scheduler).unwrap();

        assert_eq!(fs::read(copy.join(HOST)).unwrap(), b"host");
        assert_eq!(fs::read(copy.join(DAGU)).unwrap(), b"dagu");
    }

    #[test]
    fn remove_deletes_the_task_and_the_copies() {
        let dir = TestDir::new();
        let app = fake_app(&dir.0.join("app"));
        let desktop = dir.0.join("desktop");
        let scheduler = FakeScheduler::default();
        install(&app, &desktop, "1.0.0", &scheduler).unwrap();
        settings::update(&settings_file(&desktop), |settings| {
            settings::set_port(settings, 8080);
            true
        })
        .unwrap();

        remove_from(&desktop, &scheduler).unwrap();

        assert!(*scheduler.deleted.borrow());
        assert!(!desktop.join(VERSIONS).exists());
        assert_eq!(settings_of(&desktop), serde_json::json!({"port": 8080}));
    }

    #[test]
    fn task_definition_quotes_the_host() {
        let definition =
            task_definition("S-1-5-21-1", Path::new(r"C:\Users\A & B\dagu-desktop.exe"));

        assert!(definition.contains(r#"<Command>"C:\Users\A &amp; B\dagu-desktop.exe"</Command>"#));
        assert!(definition.contains("<Arguments>--service</Arguments>"));
        assert!(definition.contains("<UserId>S-1-5-21-1</UserId>"));
    }
}
