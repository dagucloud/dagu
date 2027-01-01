// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The service host, `dagu-desktop --service`, which the OS service manager
//! starts at login, or on Linux at boot (RFC 033).
//!
//! ```text
//! app --- private IPC: start, stop, status ---> service host <--- settings.json
//!                                                  |     ^
//!                       standard input: lifeline   |     |  report pipe: URL
//!                                                  v     |
//!                                               dagu start-all
//! ```
//!
//! The host owns no Dagu state. It keeps `dagu start-all` in the state the
//! app asks for, and ending the host closes the lifeline, which stops the
//! service without ending its runs.

#[cfg(target_os = "macos")]
pub(crate) mod agent;
pub(crate) mod credentials;
pub(crate) mod environment;
#[cfg(windows)]
pub(crate) mod installer;
mod ipc;
mod launch;
#[cfg_attr(unix, path = "os_unix.rs")]
#[cfg_attr(windows, path = "os_windows.rs")]
mod os;
#[cfg(target_os = "linux")]
mod secret_service;
pub(crate) mod settings;
mod supervisor;
#[cfg(target_os = "linux")]
pub(crate) mod systemd;
#[cfg(windows)]
pub(crate) mod task;

use std::fs::{self, File, TryLockError};
use std::io::{self, Write};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::time::{Instant, SystemTime};

pub(crate) use credentials::OTHER_PROFILE;
use credentials::{Credentials, Keychain, Store};
pub(crate) use ipc::{NOT_RUNNING, keep, send, status_in};
pub(crate) use launch::{is_dagu_variable, url_port};
#[cfg(all(unix, not(target_os = "macos")))]
pub(crate) use os::config_home;
pub(crate) use os::{
    account_home, create_private_dir, desktop_folder, private_options, process_runs,
};
#[cfg(unix)]
pub(crate) use os::{account_name, connect_as_user, owned_folder};
#[cfg(windows)]
pub(crate) use os::{local_data, roaming_data};
use supervisor::Supervisor;
pub(crate) use supervisor::{Command, State, Status};

/// The argument that runs the app as the service host.
pub(crate) const FLAG: &str = "--service";

/// A handoff of the service that this app made when it started.
#[derive(Clone, Debug)]
pub(crate) struct Handoff {
    /// The version that the service ran before.
    pub(crate) previous: String,
    pub(crate) at: Instant,
    /// The time of the handoff, to compare with file times.
    pub(crate) time: SystemTime,
}

/// The handoff that this app made, if any.
static HANDOFF: Mutex<Option<Handoff>> = Mutex::new(None);

/// Records that this app handed the service over from previous.
fn handed_over(previous: &str) {
    *HANDOFF.lock().unwrap_or_else(PoisonError::into_inner) = Some(Handoff {
        previous: previous.to_owned(),
        at: Instant::now(),
        time: SystemTime::now(),
    });
}

/// Returns the handoff of the service that this app made, if any.
pub(crate) fn handoff() -> Option<Handoff> {
    HANDOFF
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .clone()
}
/// The folder beside the app that holds the `dagu` it bundles on Windows,
/// which the installer can add to `PATH`.
const CLI_FOLDER: &str = "bin";

/// Runs the service host until the OS ends it, and returns its exit code.
pub(crate) fn run() -> i32 {
    match serve() {
        Ok(()) => 0,
        Err(err) => {
            eprintln!("Dagu Desktop service: {err}");
            1
        }
    }
}

fn serve() -> io::Result<()> {
    #[cfg(target_os = "linux")]
    if systemd::removing() {
        eprintln!("Dagu Desktop service: the package is being removed");
        return Ok(());
    }
    let executable = std::env::current_exe()?;
    // Ending the logon task would end a host in its job, and with it the
    // lifeline, so the task's process keeps the host outside the job and
    // starts it again when it exits (RFC 033).
    #[cfg(windows)]
    if !std::env::args_os().any(|arg| arg == os::RELAUNCHED) && os::in_job()? {
        return task::watch(&executable);
    }
    let dagu = dagu_path(&executable);
    let paths = Paths::new(&os::desktop_folder()?, dagu);
    let Some(lock) = lock_host(&paths.lock)? else {
        eprintln!("Dagu Desktop service: another service host runs");
        return Ok(());
    };
    let listener = os::listen(&paths.run)?;
    let settings = paths.settings.clone();
    let inherited = std::env::vars_os().collect();
    // Only Linux runs AppImages.
    let inherited = if cfg!(target_os = "linux") {
        launch::without_appimage(inherited)
    } else {
        inherited
    };
    // The host on Linux may start at boot, before a login unlocks the
    // keychain.
    #[cfg(target_os = "linux")]
    let credentials: Box<dyn Credentials> = Box::new(secret_service::SecretService);
    #[cfg(not(target_os = "linux"))]
    let credentials: Box<dyn Credentials> = Box::new(Keychain);
    let (supervisor, requests) = Supervisor::new(paths, inherited, credentials);
    ipc::serve(listener, move |command, keep, profile| {
        // The host keeps the items it reads, so that the keychain lets it
        // read them without asking.
        if !keep.is_empty() {
            credentials::keep(&settings, profile.as_deref(), &keep, |name, value| {
                Keychain.set(name, value)
            })?;
        }
        requests.send(command)
    });
    supervisor.run();
    drop(lock);
    Ok(())
}

/// Returns the `dagu` that the host at executable starts: on macOS the one
/// beside the service bundle that holds the host, else the one beside the
/// host.
fn dagu_path(executable: &Path) -> PathBuf {
    let mut folder = executable.parent().unwrap_or(Path::new(""));
    // The host of a bundle runs from <bundle>.app/Contents/MacOS.
    if cfg!(target_os = "macos")
        && let Some(bundle) = folder.parent().and_then(Path::parent)
        && bundle
            .extension()
            .is_some_and(|extension| extension == "app")
    {
        folder = bundle.parent().unwrap_or(bundle);
    }
    folder.join(format!("dagu{}", std::env::consts::EXE_SUFFIX))
}

/// Returns the `dagu` that the app bundles.
pub(crate) fn bundled_dagu() -> Result<PathBuf, String> {
    let executable = std::env::current_exe()
        .map_err(|err| format!("Cannot find the Dagu Desktop executable: {err}"))?;
    Ok(dagu_of(&executable))
}

/// Returns the `dagu` that the app at executable bundles: beside it, or on
/// Windows in its CLI_FOLDER.
fn dagu_of(executable: &Path) -> PathBuf {
    let dagu = format!("dagu{}", std::env::consts::EXE_SUFFIX);
    if cfg!(windows) {
        executable.with_file_name(CLI_FOLDER).join(dagu)
    } else {
        executable.with_file_name(dagu)
    }
}

/// How the OS service manager runs the host for the running app, as the tray
/// tells it.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
// Other, WhileOpen and UntilLogout arise only on Linux.
#[cfg_attr(not(target_os = "linux"), allow(dead_code))]
pub(crate) enum Registration {
    /// The service manager runs the host of this installation, or the app
    /// registers none, as a development build does.
    #[default]
    Registered,
    /// The service manager runs the host of the other installation, whose
    /// name for the user this gives by its key; the running app can take
    /// the service over.
    Other(&'static str),
    /// No service manager: the app runs the host while it is open.
    WhileOpen,
    /// The service manager runs the host of this installation from login
    /// to logout only: lingering, which keeps it at boot and after logout,
    /// is off.
    UntilLogout,
    /// macOS runs the host only once the user allows it in Login Items.
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    NeedsApproval,
}

/// The settings file in the Desktop folder desktop.
pub(crate) fn settings_file(desktop: &Path) -> PathBuf {
    desktop.join("settings.json")
}

/// The log of the service in the Desktop folder desktop.
pub(crate) fn log_file(desktop: &Path) -> PathBuf {
    desktop.join("logs").join("service.log")
}

fn host_lock_file(desktop: &Path) -> PathBuf {
    desktop.join("service-host.lock")
}

/// The files of the host: those of the Desktop folder and the `dagu` it runs.
struct Paths {
    /// The settings file, which the app writes.
    settings: PathBuf,
    /// The runtime folder, where the service writes its launch records.
    run: PathBuf,
    /// The host's record of the latest launch ID it gave the service.
    launch: PathBuf,
    /// Where the standard output and error of the service go.
    log: PathBuf,
    /// The `dagu` executable that the host starts.
    dagu: PathBuf,
    /// The lock that the running host holds.
    lock: PathBuf,
}

impl Paths {
    fn new(desktop: &Path, dagu: PathBuf) -> Self {
        Self {
            settings: settings_file(desktop),
            run: desktop.join("run"),
            launch: desktop.join("service-launch.json"),
            log: log_file(desktop),
            dagu,
            lock: host_lock_file(desktop),
        }
    }
}

/// Takes the lock at path that makes this the user's only host, and holds
/// it while the returned file stays open. It returns None when another host
/// holds it.
fn lock_host(path: &Path) -> io::Result<Option<File>> {
    if let Some(folder) = path.parent() {
        os::create_private_dir(folder)?;
    }
    let file = os::private_options()
        .write(true)
        .create(true)
        .truncate(false)
        .open(path)?;
    match file.try_lock() {
        Ok(()) => Ok(Some(file)),
        Err(TryLockError::WouldBlock) => Ok(None),
        Err(TryLockError::Error(err)) => Err(err),
    }
}

/// Writes data to path owner-only, whole or not at all, creating its folder
/// owner-only when it is missing.
pub(crate) fn write_private(path: &Path, data: &[u8]) -> io::Result<()> {
    if let Some(folder) = path.parent() {
        os::create_private_dir(folder)?;
    }
    let mut name = path.file_name().unwrap_or_default().to_owned();
    name.push(format!(".{}.tmp", std::process::id()));
    let temp = path.with_file_name(name);
    let written = os::private_options()
        .write(true)
        .create(true)
        .truncate(true)
        .open(&temp)
        .and_then(|mut file| {
            file.write_all(data)?;
            file.sync_all()
        })
        .and_then(|()| os::replace(&temp, path));
    if written.is_err() {
        let _ = fs::remove_file(&temp);
    }
    written
}

#[cfg(test)]
pub(crate) mod testing {
    use std::collections::BTreeMap;
    use std::fs;
    use std::path::PathBuf;
    use std::sync::Mutex;
    use std::sync::atomic::{AtomicUsize, Ordering};

    use super::credentials::{Credentials, Store};

    /// Stands in for the keychain.
    #[derive(Default)]
    pub(crate) struct Keys(pub(crate) Mutex<BTreeMap<String, String>>);

    impl Credentials for Keys {
        fn get(&self, name: &str) -> Result<Option<String>, String> {
            Ok(self.0.lock().unwrap().get(name).cloned())
        }
    }

    impl Store for Keys {
        fn set(&self, name: &str, value: &str) -> Result<(), String> {
            self.0
                .lock()
                .unwrap()
                .insert(name.to_owned(), value.to_owned());
            Ok(())
        }

        fn delete(&self, name: &str) -> Result<(), String> {
            self.0.lock().unwrap().remove(name);
            Ok(())
        }
    }

    /// A Desktop folder of a test, removed when the test ends.
    pub(crate) struct TestDir(pub(crate) PathBuf);

    impl TestDir {
        pub(crate) fn new() -> Self {
            static NEXT: AtomicUsize = AtomicUsize::new(0);
            let name = format!(
                "dagu-desktop-{}-{}",
                std::process::id(),
                NEXT.fetch_add(1, Ordering::Relaxed)
            );
            let path = std::env::temp_dir().join(name);
            super::os::create_private_dir(&path).unwrap();
            Self(path)
        }
    }

    impl Drop for TestDir {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::service::testing::TestDir;

    #[test]
    fn lock_host_admits_one_host() {
        let dir = TestDir::new();
        let path = dir.0.join("service-host.lock");

        let first = lock_host(&path).unwrap();

        assert!(first.is_some());
        assert!(lock_host(&path).unwrap().is_none());
        drop(first);
        assert!(lock_host(&path).unwrap().is_some());
    }

    #[test]
    fn dagu_path_finds_the_dagu_of_the_host() {
        let dagu = format!("dagu{}", std::env::consts::EXE_SUFFIX);
        let host = Path::new("opt").join("dagu-desktop").join("dagu-desktop");
        assert_eq!(
            dagu_path(&host),
            Path::new("opt").join("dagu-desktop").join(&dagu)
        );
        #[cfg(target_os = "macos")]
        assert_eq!(
            dagu_path(Path::new(
                "/versions/1.0.0/Dagu Desktop Service.app/Contents/MacOS/dagu-desktop"
            )),
            Path::new("/versions/1.0.0/dagu")
        );
    }
}
