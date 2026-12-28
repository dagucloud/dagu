// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Registration of the service with launchd on macOS (RFC 033).
//!
//! ```text
//! Dagu Desktop.app/Contents/
//!   Helpers/Dagu Desktop Service.app ---+  copied as signed
//!   MacOS/dagu ---------------------+   |
//!                                   v   v
//! <Desktop folder>/versions/<version>/
//!   Dagu Desktop Service.app        registers its own launchd agent
//!   dagu                            which the host in that bundle starts
//!   install-owner                   managed-copy
//! ```
//!
//! The settings file names the version whose copy is registered. Replacing
//! the app leaves that copy registered until the new app starts and hands
//! the service over: it unregisters the old copy, which ends its host,
//! registers its own copy, and removes the old one. Should its copy fail to
//! register, the old copy is registered again.
//!
//! Only the process of a bundle can register the agent of that bundle, so
//! the app runs the host of a copy with one of the commands below, and the
//! host prints the status of its agent.

use std::ffi::OsStr;
use std::fs;
use std::io;
use std::os::unix::fs::PermissionsExt;
use std::path::{Component, Path, PathBuf};
use std::process::Command;
use std::sync::{Mutex, PoisonError};
use std::time::{Duration, Instant};

use objc2_foundation::NSString;
use objc2_service_management::{SMAppService, SMAppServiceStatus};
use serde_json::Value;

use super::{Registration, host_lock_file, lock_host, os, settings, settings_file};

/// Registers the agent of the running bundle.
const REGISTER: &str = "--register-service";
/// Unregisters the agent of the running bundle, which stops its host.
const UNREGISTER: &str = "--unregister-service";
/// Reads the status of the agent of the running bundle.
const STATUS: &str = "--service-status";

/// The service bundle, which the app holds in `Contents/Helpers`.
const SERVICE_BUNDLE: &str = "Dagu Desktop Service.app";
/// The property list of the agent in `Contents/Library/LaunchAgents` of the
/// service bundle.
const AGENT_PLIST: &str = "sh.dagu.desktop.service.plist";
/// The host in the service bundle.
const HOST: &str = "Contents/MacOS/dagu-desktop";
const DAGU: &str = "dagu";
/// The marker that leaves updating the copied `dagu` to Dagu Desktop
/// (Spec 110, Install Ownership).
const INSTALL_OWNER: &str = "install-owner";
const MANAGED_COPY: &[u8] = b"managed-copy\n";
const COPY_MODE: u32 = 0o700;
/// The programs of sandboxes, which the app holds in `Contents/Resources`
/// and `dagu` runs beside it (Spec 117, Hosts).
const SANDBOX_PROGRAMS: &str = "dagu-sandbox";
/// The folder of the copies in the Desktop folder.
const VERSIONS: &str = "versions";
/// The member of the settings file that names the registered version.
const ACTIVE_VERSION: &str = "activeVersion";
/// The version of this app, which names its copy.
const VERSION: &str = env!("CARGO_PKG_VERSION");
const DITTO: &str = "/usr/bin/ditto";
// launchd normally gives the old host five seconds to exit.
const HANDOFF_TIMEOUT: Duration = Duration::from_secs(10);
const HANDOFF_POLL: Duration = Duration::from_millis(100);

/// Orders registering and removing in this process. It turns true once the
/// service is removed, after which the process registers nothing.
static REMOVED: Mutex<bool> = Mutex::new(false);

/// The status of the agent, as `SMAppService` reports it.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum AgentStatus {
    NotRegistered,
    Enabled,
    /// Registered, but the user has not allowed it in Login Items.
    RequiresApproval,
    NotFound,
}

impl AgentStatus {
    const ALL: [Self; 4] = [
        Self::NotRegistered,
        Self::Enabled,
        Self::RequiresApproval,
        Self::NotFound,
    ];

    fn name(self) -> &'static str {
        match self {
            Self::NotRegistered => "not-registered",
            Self::Enabled => "enabled",
            Self::RequiresApproval => "requires-approval",
            Self::NotFound => "not-found",
        }
    }

    fn from_name(name: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|status| status.name() == name)
    }
}

/// Runs the command that arg names on the agent of the running bundle,
/// prints its status after, and returns the exit code. It returns None
/// when arg names no such command.
pub(crate) fn run_command(arg: &OsStr) -> Option<i32> {
    let command = [REGISTER, UNREGISTER, STATUS]
        .into_iter()
        .find(|command| arg == *command)?;
    Some(match manage(command) {
        Ok(status) => {
            println!("{}", status.name());
            0
        }
        Err(err) => {
            eprintln!("Dagu Desktop service: {err}");
            1
        }
    })
}

fn manage(command: &str) -> Result<AgentStatus, String> {
    let plist = NSString::from_str(AGENT_PLIST);
    // SAFETY: the agent methods take no pointer the caller keeps; the
    // property list must exist in the running bundle, else the status
    // reports it not found.
    let agent = unsafe { SMAppService::agentServiceWithPlistName(&plist) };
    let done = match command {
        REGISTER => unsafe { agent.registerAndReturnError() },
        UNREGISTER => unsafe { agent.unregisterAndReturnError() },
        _ => Ok(()),
    };
    let status = match unsafe { agent.status() } {
        SMAppServiceStatus::NotRegistered => AgentStatus::NotRegistered,
        SMAppServiceStatus::Enabled => AgentStatus::Enabled,
        SMAppServiceStatus::RequiresApproval => AgentStatus::RequiresApproval,
        _ => AgentStatus::NotFound,
    };
    // Registering an agent that is registered, or that the user has not
    // allowed, and unregistering one that is not registered, can fail with
    // the status the command asked for already in place.
    let reached = match command {
        REGISTER => matches!(status, AgentStatus::Enabled | AgentStatus::RequiresApproval),
        UNREGISTER => status == AgentStatus::NotRegistered,
        _ => true,
    };
    match done {
        Err(err) if !reached => Err(err.localizedDescription().to_string()),
        _ => Ok(status),
    }
}

/// Registers the service of this app's version, and returns how launchd
/// runs it. It copies the service bundle and `dagu` of this app to
/// `versions/<version>/` and registers that copy. With another version
/// active, it first unregisters that version's copy, which ends its host,
/// and once its own copy registers, it removes the other copies. It
/// registers nothing for an app outside its bundle, as a development build
/// runs, or once remove succeeded in this process.
pub(crate) fn register() -> Result<Registration, String> {
    let removed = REMOVED.lock().unwrap_or_else(PoisonError::into_inner);
    let Some(contents) = app_contents().filter(|_| !*removed) else {
        return Ok(Registration::Registered);
    };
    let not_registered = |err: io::Error| format!("Cannot register the background service: {err}");
    let desktop = os::desktop_folder().map_err(not_registered)?;
    match install(&contents, &desktop, VERSION, wait_for_host).map_err(not_registered)? {
        AgentStatus::Enabled => Ok(Registration::Registered),
        AgentStatus::RequiresApproval => Ok(Registration::NeedsApproval),
        status => Err(format!(
            "Cannot register the background service: launchd reports it {}",
            status.name()
        )),
    }
}

/// Reports whether the service of the active version still waits for the
/// user to allow it in Login Items.
pub(crate) fn needs_approval() -> bool {
    let Ok(desktop) = os::desktop_folder() else {
        return false;
    };
    match active_version(&settings_file(&desktop)) {
        Ok(Some(active)) => matches!(
            run(&desktop.join(VERSIONS).join(active), STATUS),
            Ok(AgentStatus::RequiresApproval)
        ),
        _ => false,
    }
}

/// Unregisters the service, which stops its host, and deletes every copy.
/// Runs in progress keep running, and the data stays.
pub(crate) fn remove() -> Result<(), String> {
    let mut removed = REMOVED.lock().unwrap_or_else(PoisonError::into_inner);
    os::desktop_folder()
        .and_then(|desktop| remove_from(&desktop))
        .map_err(|err| format!("Cannot remove the background service: {err}"))?;
    *removed = true;
    Ok(())
}

/// Opens the Login Items of System Settings, where the user allows the
/// service.
pub(crate) fn open_login_items() {
    // SAFETY: the method takes no argument and only opens System Settings.
    unsafe { SMAppService::openSystemSettingsLoginItems() };
}

/// Returns the `Contents` folder of the app bundle that runs this process,
/// when the bundle holds the service.
fn app_contents() -> Option<PathBuf> {
    let executable = std::env::current_exe().ok()?;
    let contents = executable.parent()?.parent()?;
    contents
        .join("Helpers")
        .join(SERVICE_BUNDLE)
        .is_dir()
        .then(|| contents.to_owned())
}

fn wait_for_exit(desktop: &Path) -> io::Result<()> {
    let lock = host_lock_file(desktop);
    let deadline = Instant::now() + HANDOFF_TIMEOUT;
    while lock_host(&lock)?.is_none() {
        if Instant::now() >= deadline {
            return Err(io::Error::new(
                io::ErrorKind::TimedOut,
                "The previous Dagu Desktop service is still running.",
            ));
        }
        std::thread::sleep(HANDOFF_POLL);
    }
    Ok(())
}

/// Even a job that launchd cannot spawn can report enabled. The host
/// answers status requests independently of the scheduler and web UI.
fn wait_for_host() -> io::Result<()> {
    let deadline = Instant::now() + HANDOFF_TIMEOUT;
    loop {
        match super::send(super::Command::Status) {
            Ok(_) => return Ok(()),
            Err(err) if err == super::NOT_RUNNING && Instant::now() < deadline => {
                std::thread::sleep(HANDOFF_POLL);
            }
            Err(err) => return Err(io::Error::other(err)),
        }
    }
}

/// Hands the service over only once the replacement host answers.
fn install(
    contents: &Path,
    desktop: &Path,
    version: &str,
    confirm_host: impl FnOnce() -> io::Result<()>,
) -> io::Result<AgentStatus> {
    let settings = settings_file(desktop);
    let versions = desktop.join(VERSIONS);
    let active = active_version(&settings)?;
    let other = active.as_deref().filter(|active| *active != version);
    let kept = other
        .map(|other| versions.join(other))
        .filter(|kept| kept.join(SERVICE_BUNDLE).join(HOST).is_file());
    let copy = make_copy(contents, &versions, version)?;
    // Unregister can return while the old host still holds its lock.
    // A replacement that encounters that lock exits without starting Dagu.
    if other.is_some() {
        run(kept.as_deref().unwrap_or(&copy), UNREGISTER)?;
        if let Err(err) = wait_for_exit(desktop) {
            if let Some(kept) = kept.as_deref() {
                run(kept, REGISTER)?;
            }
            return Err(err);
        }
    }
    // The version becomes active before the host that registering starts
    // can write the settings file, and stops being active when its copy
    // fails to register, so that a later app registers its own.
    let activates = active.as_deref() != Some(version);
    if activates && let Err(err) = set_active_version(&settings, Some(version)) {
        if let Some(kept) = kept.as_deref() {
            run(kept, REGISTER)?;
        }
        return Err(err);
    }
    let status = run(&copy, REGISTER).and_then(|status| {
        if other.is_some()
            && status == AgentStatus::Enabled
            && let Err(err) = confirm_host()
        {
            run(&copy, UNREGISTER)?;
            return Err(err);
        }
        Ok(status)
    });
    if matches!(status, Ok(AgentStatus::RequiresApproval)) {
        // Keep the previous copy until the user allows the new one.
        return status;
    }
    if matches!(status, Ok(AgentStatus::Enabled)) {
        if let Some(other) = other {
            super::handed_over(other);
        }
        remove_other_copies(&versions, version)?;
    } else if let Some(kept) = kept.as_deref() {
        // The service stays on the old copy rather than on none.
        set_active_version(&settings, other)?;
        run(kept, REGISTER)?;
    } else if activates {
        set_active_version(&settings, None)?;
    }
    status
}

/// Removes the copies in versions other than the copy of version. Runs
/// started from a removed copy keep running.
fn remove_other_copies(versions: &Path, version: &str) -> io::Result<()> {
    for entry in fs::read_dir(versions)? {
        let entry = entry?;
        if entry.file_type()?.is_dir() && entry.file_name() != version {
            fs::remove_dir_all(entry.path())?;
        }
    }
    Ok(())
}

fn remove_from(desktop: &Path) -> io::Result<()> {
    let settings = settings_file(desktop);
    let versions = desktop.join(VERSIONS);
    if let Some(active) = active_version(&settings)? {
        let copy = versions.join(active);
        if copy.exists() {
            run(&copy, UNREGISTER)?;
        }
    }
    set_active_version(&settings, None)?;
    match fs::remove_dir_all(&versions) {
        Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(()),
        removed => removed,
    }
}

/// Records version as the active version in the settings file at path,
/// or with None, that no version is active.
fn set_active_version(path: &Path, version: Option<&str>) -> io::Result<()> {
    settings::update(path, |settings| match version {
        Some(version) => {
            settings.insert(ACTIVE_VERSION.to_owned(), version.into());
            true
        }
        None => settings.remove(ACTIVE_VERSION).is_some(),
    })
}

/// Returns the active version that the settings file at path names.
fn active_version(path: &Path) -> io::Result<Option<String>> {
    let data = match fs::read(path) {
        Ok(data) => data,
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(err) => return Err(err),
    };
    match serde_json::from_slice::<Value>(&data)?.get(ACTIVE_VERSION) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(version)) if is_folder_name(version) => Ok(Some(version.clone())),
        Some(value) => Err(io::Error::other(format!(
            "Invalid {ACTIVE_VERSION} {value} in Dagu Desktop settings {}",
            path.display()
        ))),
    }
}

fn is_folder_name(name: &str) -> bool {
    let mut components = Path::new(name).components();
    matches!(
        (components.next(), components.next()),
        (Some(Component::Normal(_)), None)
    )
}

/// Copies the service bundle, `dagu`, and the programs of sandboxes of the
/// app whose bundle holds contents to version in versions, and returns the
/// copy. A copy appears whole or not at all, and one that exists stays as
/// it is.
fn make_copy(contents: &Path, versions: &Path, version: &str) -> io::Result<PathBuf> {
    let copy = versions.join(version);
    if copy.exists() {
        return Ok(copy);
    }
    os::create_private_dir(versions)?;
    let temp = versions.join(format!(".{version}.{}.tmp", std::process::id()));
    let made = fill_copy(contents, &temp).and_then(|()| fs::rename(&temp, &copy));
    if made.is_err() {
        let _ = fs::remove_dir_all(&temp);
    }
    made.map(|()| copy)
}

/// The marker lies beside `dagu`, outside the service bundle: a file that
/// is not code cannot be signed in the code folders of a bundle.
fn fill_copy(contents: &Path, copy: &Path) -> io::Result<()> {
    os::create_private_dir(copy)?;
    ditto(
        &contents.join("Helpers").join(SERVICE_BUNDLE),
        &copy.join(SERVICE_BUNDLE),
    )?;
    let dagu = copy.join(DAGU);
    ditto(&contents.join("MacOS").join(DAGU), &dagu)?;
    fs::set_permissions(&dagu, fs::Permissions::from_mode(COPY_MODE))?;
    ditto(
        &contents.join("Resources").join(SANDBOX_PROGRAMS),
        &copy.join(SANDBOX_PROGRAMS),
    )?;
    super::write_private(&copy.join(INSTALL_OWNER), MANAGED_COPY)
}

/// Copies from to to with ditto, which keeps the signature of a bundle.
/// The copy carries no quarantine: Gatekeeper checked it inside the app
/// before the app ran, and launchd starts it with no one to answer a
/// prompt.
fn ditto(from: &Path, to: &Path) -> io::Result<()> {
    let output = Command::new(DITTO)
        .arg("--noqtn")
        .arg(from)
        .arg(to)
        .output()?;
    if output.status.success() {
        return Ok(());
    }
    Err(io::Error::other(format!(
        "Cannot copy {}: {}",
        from.display(),
        String::from_utf8_lossy(&output.stderr).trim()
    )))
}

/// Runs the host of the copy with command, and returns the status of its
/// agent that the host prints.
fn run(copy: &Path, command: &str) -> io::Result<AgentStatus> {
    let host = copy.join(SERVICE_BUNDLE).join(HOST);
    let output = Command::new(&host).arg(command).output()?;
    let printed = String::from_utf8_lossy(&output.stdout);
    match AgentStatus::from_name(printed.trim()) {
        Some(status) if output.status.success() => Ok(status),
        _ => Err(io::Error::other(format!(
            "{} {command}: {}",
            host.display(),
            String::from_utf8_lossy(&output.stderr).trim()
        ))),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::service::testing::TestDir;

    /// Makes an app bundle in dir whose service host records each command
    /// in dir/calls and prints status, and returns its `Contents` folder.
    fn fake_app(dir: &Path, status: AgentStatus) -> PathBuf {
        let contents = dir.join("Dagu Desktop.app").join("Contents");
        let host = contents.join("Helpers").join(SERVICE_BUNDLE).join(HOST);
        fs::create_dir_all(host.parent().unwrap()).unwrap();
        let script = format!(
            "#!/bin/sh\necho \"$1\" >> '{}'\necho {}\n",
            dir.join("calls").display(),
            status.name()
        );
        fs::write(&host, script).unwrap();
        fs::set_permissions(&host, fs::Permissions::from_mode(0o755)).unwrap();
        fs::create_dir_all(contents.join("MacOS")).unwrap();
        fs::write(contents.join("MacOS").join(DAGU), "dagu").unwrap();
        let programs = contents.join("Resources").join(SANDBOX_PROGRAMS);
        fs::create_dir_all(&programs).unwrap();
        fs::write(programs.join("vm-kernel"), "kernel").unwrap();
        contents
    }

    fn install(contents: &Path, desktop: &Path, version: &str) -> io::Result<AgentStatus> {
        super::install(contents, desktop, version, || Ok(()))
    }

    fn calls(dir: &Path) -> String {
        fs::read_to_string(dir.join("calls")).unwrap_or_default()
    }

    fn settings_of(desktop: &Path) -> Value {
        serde_json::from_slice(&fs::read(settings_file(desktop)).unwrap()).unwrap()
    }

    #[test]
    fn install_registers_a_copy_of_the_app() {
        let dir = TestDir::new();
        let contents = fake_app(&dir.0, AgentStatus::RequiresApproval);
        let desktop = dir.0.join("desktop");
        fs::create_dir(&desktop).unwrap();
        fs::write(settings_file(&desktop), r#"{"desiredState": "stopped"}"#).unwrap();

        let status = install(&contents, &desktop, "1.0.0").unwrap();

        assert_eq!(status, AgentStatus::RequiresApproval);
        assert_eq!(calls(&dir.0), format!("{REGISTER}\n"));
        let copy = desktop.join(VERSIONS).join("1.0.0");
        assert!(copy.join(SERVICE_BUNDLE).join(HOST).is_file());
        let dagu = fs::metadata(copy.join(DAGU)).unwrap();
        assert_eq!(dagu.permissions().mode() & 0o777, COPY_MODE);
        let kernel = copy.join(SANDBOX_PROGRAMS).join("vm-kernel");
        assert_eq!(fs::read(kernel).unwrap(), b"kernel");
        assert_eq!(fs::read(copy.join(INSTALL_OWNER)).unwrap(), MANAGED_COPY);
        let expected = serde_json::json!({"desiredState": "stopped", "activeVersion": "1.0.0"});
        assert_eq!(settings_of(&desktop), expected);
    }

    /// An app of a new version unregisters the old copy, registers its
    /// own, and removes the old copy.
    #[test]
    fn install_hands_the_service_to_a_new_version() {
        let dir = TestDir::new();
        let old = fake_app(&dir.0.join("1.0.0"), AgentStatus::Enabled);
        let new = fake_app(&dir.0.join("1.1.0"), AgentStatus::Enabled);
        let desktop = dir.0.join("desktop");
        install(&old, &desktop, "1.0.0").unwrap();

        let status = install(&new, &desktop, "1.1.0").unwrap();

        assert_eq!(status, AgentStatus::Enabled);
        let old_calls = format!("{REGISTER}\n{UNREGISTER}\n");
        assert_eq!(calls(&dir.0.join("1.0.0")), old_calls);
        assert_eq!(calls(&dir.0.join("1.1.0")), format!("{REGISTER}\n"));
        assert_eq!(settings_of(&desktop)[ACTIVE_VERSION], "1.1.0");
        assert!(!desktop.join(VERSIONS).join("1.0.0").exists());
    }

    #[test]
    fn handoff_keeps_the_old_copy_until_the_host_stops() {
        let dir = TestDir::new();
        let old = fake_app(&dir.0.join("1.0.0"), AgentStatus::Enabled);
        let new = fake_app(&dir.0.join("1.1.0"), AgentStatus::Enabled);
        let desktop = dir.0.join("desktop");
        install(&old, &desktop, "1.0.0").unwrap();
        let host = lock_host(&host_lock_file(&desktop)).unwrap().unwrap();

        std::thread::scope(|scope| {
            let update = scope.spawn(|| install(&new, &desktop, "1.1.0"));
            let deadline = Instant::now() + Duration::from_secs(3);
            while !calls(&dir.0.join("1.0.0")).contains(UNREGISTER) {
                assert!(Instant::now() < deadline);
                std::thread::sleep(Duration::from_millis(10));
            }
            std::thread::sleep(HANDOFF_POLL);
            let old_available = desktop.join(VERSIONS).join("1.0.0").join(DAGU).is_file();
            drop(host);
            update.join().unwrap().unwrap();
            assert!(old_available, "the running host lost its dagu");
        });
    }

    /// A new copy that fails to register leaves the service on the old one.
    #[test]
    fn install_keeps_the_old_version_when_the_new_one_fails() {
        let dir = TestDir::new();
        let old = fake_app(&dir.0.join("1.0.0"), AgentStatus::Enabled);
        let failing = fake_app(&dir.0.join("1.1.0"), AgentStatus::NotFound);
        let desktop = dir.0.join("desktop");
        install(&old, &desktop, "1.0.0").unwrap();

        install(&failing, &desktop, "1.1.0").unwrap();

        let old_calls = format!("{REGISTER}\n{UNREGISTER}\n{REGISTER}\n");
        assert_eq!(calls(&dir.0.join("1.0.0")), old_calls);
        assert_eq!(settings_of(&desktop)[ACTIVE_VERSION], "1.0.0");
        assert!(desktop.join(VERSIONS).join("1.0.0").exists());
    }

    #[test]
    fn handoff_restores_the_old_copy_when_launch_fails() {
        let dir = TestDir::new();
        let old = fake_app(&dir.0.join("1.0.0"), AgentStatus::Enabled);
        let new = fake_app(&dir.0.join("1.1.0"), AgentStatus::Enabled);
        let desktop = dir.0.join("desktop");
        install(&old, &desktop, "1.0.0").unwrap();

        let status = super::install(&new, &desktop, "1.1.0", || Err(io::Error::other("no host")));

        assert!(status.is_err());
        assert_eq!(settings_of(&desktop)[ACTIVE_VERSION], "1.0.0");
        assert!(desktop.join(VERSIONS).join("1.0.0").join(DAGU).is_file());
        assert_eq!(
            calls(&dir.0.join("1.1.0")),
            format!("{REGISTER}\n{UNREGISTER}\n")
        );
        assert_eq!(
            calls(&dir.0.join("1.0.0")),
            format!("{REGISTER}\n{UNREGISTER}\n{REGISTER}\n")
        );
    }

    /// A copy that fails to register stays inactive, so the app of a
    /// later version registers its own.
    #[test]
    fn install_leaves_a_failed_copy_inactive() {
        let dir = TestDir::new();
        let desktop = dir.0.join("desktop");
        let failing = fake_app(&dir.0.join("1.0.0"), AgentStatus::NotFound);
        let fixed = fake_app(&dir.0.join("1.1.0"), AgentStatus::Enabled);
        install(&failing, &desktop, "1.0.0").unwrap();

        let status = install(&fixed, &desktop, "1.1.0").unwrap();

        assert_eq!(status, AgentStatus::Enabled);
        assert_eq!(calls(&dir.0.join("1.1.0")), format!("{REGISTER}\n"));
        assert_eq!(settings_of(&desktop)[ACTIVE_VERSION], "1.1.0");
    }

    #[test]
    fn remove_unregisters_and_deletes_the_copies() {
        let dir = TestDir::new();
        let contents = fake_app(&dir.0, AgentStatus::Enabled);
        let desktop = dir.0.join("desktop");
        install(&contents, &desktop, "1.0.0").unwrap();

        remove_from(&desktop).unwrap();

        assert_eq!(calls(&dir.0), format!("{REGISTER}\n{UNREGISTER}\n"));
        assert!(!desktop.join(VERSIONS).exists());
        assert_eq!(settings_of(&desktop), serde_json::json!({}));
    }
}
