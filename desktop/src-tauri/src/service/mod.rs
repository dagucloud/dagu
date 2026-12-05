// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The service host, `dagu-desktop --service`, which the OS service manager
//! starts at login (RFC 033).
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
mod credentials;
mod ipc;
mod launch;
#[cfg_attr(unix, path = "os_unix.rs")]
#[cfg_attr(windows, path = "os_windows.rs")]
mod os;
mod settings;
mod supervisor;

use std::fs::{self, File, TryLockError};
use std::io::{self, Write};
use std::path::{Path, PathBuf};

use credentials::Keychain;
use supervisor::Supervisor;

/// The argument that runs the app as the service host.
pub(crate) const FLAG: &str = "--service";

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
    let dagu = dagu_path(&std::env::current_exe()?);
    let paths = Paths::new(&os::desktop_folder()?, dagu);
    let Some(_lock) = lock_host(&paths.lock)? else {
        eprintln!("Dagu Desktop service: another service host runs");
        return Ok(());
    };
    let listener = os::listen(&paths.run)?;
    let (supervisor, requests) =
        Supervisor::new(paths, std::env::vars_os().collect(), Box::new(Keychain));
    ipc::serve(listener, move |command| requests.send(command));
    supervisor.run();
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
            settings: desktop.join("settings.json"),
            run: desktop.join("run"),
            launch: desktop.join("service-launch.json"),
            log: desktop.join("logs").join("service.log"),
            dagu,
            lock: desktop.join("service-host.lock"),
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
fn write_private(path: &Path, data: &[u8]) -> io::Result<()> {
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
mod testing {
    use std::fs;
    use std::path::PathBuf;
    use std::sync::atomic::{AtomicUsize, Ordering};

    /// A Desktop folder of a test, removed when the test ends.
    pub(super) struct TestDir(pub(super) PathBuf);

    impl TestDir {
        pub(super) fn new() -> Self {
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
