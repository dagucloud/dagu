// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Launches of `dagu start-all` as the desktop service, and what each
//! launch leaves for the next host (Spec 110: Lifeline, Launch Record,
//! Report Pipe).

use std::ffi::{OsStr, OsString};
use std::fs::{self, File};
use std::io::{self, BufRead, BufReader, PipeReader, Read};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, TcpListener};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, Command, Stdio};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};

use super::credentials::Credentials;
use super::settings::Settings;
use super::{Paths, os};

/// The port that the first start takes when it is free.
pub(super) const FIRST_PORT: u16 = 8080;
/// The addresses at which another listener would share a port with the
/// service. macOS and Windows let a bind on one succeed beside a listener
/// on another, so each is probed.
const PROBED_ADDRESSES: [IpAddr; 4] = [
    IpAddr::V4(Ipv4Addr::LOCALHOST),
    IpAddr::V4(Ipv4Addr::UNSPECIFIED),
    IpAddr::V6(Ipv6Addr::LOCALHOST),
    IpAddr::V6(Ipv6Addr::UNSPECIFIED),
];
/// The prefix of the variables that Dagu reads.
const DAGU_PREFIX: &str = "DAGU_";
const COORDINATOR_ENABLED: &str = "DAGU_COORDINATOR_ENABLED";
/// Steps get the `PATH` of the login shell (Spec 109).
const LOGIN_SHELL_PATH: &str = "DAGU_LOGIN_SHELL_PATH";
/// The variables that the AppImage runtime sets for the app; `APPDIR` names
/// the mounted image, and `APPIMAGE` the image file.
const APPDIR: &str = "APPDIR";
const APPIMAGE: &str = "APPIMAGE";
const APPIMAGE_VARIABLES: [&str; 4] = [APPDIR, APPIMAGE, "ARGV0", "OWD"];
/// Separates the entries of a list of paths in a variable.
const PATH_LIST_SEPARATOR: &str = ":";
/// Ends the file name of a launch record in the runtime folder.
const LAUNCH_RECORD_SUFFIX: &str = ".launch.json";
/// A log larger than this moves to `<log>.1` when a launch starts.
const MAX_LOG_SIZE: u64 = 10 << 20;
/// The longest report line that the host reads.
const MAX_REPORT_SIZE: u64 = 64 << 10;

/// A started `dagu start-all`.
pub(super) struct Launch {
    pub(super) child: Child,
    /// The standard input of the service. Dropping it closes the lifeline.
    pub(super) lifeline: ChildStdin,
    /// The read end of the report pipe.
    pub(super) report: PipeReader,
}

/// What the service reports once its listeners are up.
#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(super) struct Report {
    pub(super) instance_id: String,
    /// The address a browser opens, or None when TCP does not listen.
    pub(super) url: Option<String>,
    pub(super) tcp_error: Option<String>,
    pub(super) socket_error: Option<String>,
    pub(super) store_key_fingerprint: Option<String>,
}

/// What a service that does not start reports in place of a Report.
#[derive(Deserialize)]
struct Failure {
    error: String,
}

/// The service of an earlier host, which may still be stopping.
pub(super) struct Predecessor {
    pid: u32,
    /// Its launch record, which it removes when it exits.
    record: PathBuf,
    deadline: Instant,
}

/// The host's record of the latest launch ID it gave the service.
#[derive(Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
struct HostRecord {
    launch_id: String,
}

/// The launch record that the service writes.
#[derive(Deserialize)]
struct ServiceRecord {
    pid: u32,
}

/// Starts `dagu start-all` as the desktop service under the launch ID id,
/// listening on loopback at port, with env as its whole environment. Its
/// output goes to the log, a file that its runs can keep writing after the
/// host exits.
pub(super) fn start(
    paths: &Paths,
    id: &str,
    port: u16,
    env: Vec<(OsString, OsString)>,
) -> io::Result<Launch> {
    let log = open_log(&paths.log)?;
    let (report, report_end) = io::pipe()?;
    let mut command = Command::new(&paths.dagu);
    let pipe = os::pass_pipe(&mut command, &report_end)?;
    command
        .args(["start-all", "--lifeline=stdin"])
        .arg(format!("--launch-id={id}"))
        .arg(format!("--report-pipe={pipe}"))
        // Flags win over the profile's config file and environment.
        .arg(format!("--host={}", Ipv4Addr::LOCALHOST))
        .arg(format!("--port={port}"))
        .env_clear()
        .envs(env)
        .stdin(Stdio::piped())
        .stdout(log.try_clone()?)
        .stderr(log);
    let mut child = os::spawn_detached(&mut command)?;
    // The service then holds the only write end, so the pipe ends once it
    // reports or exits.
    drop(report_end);
    let lifeline = child.stdin.take().expect("standard input is piped");
    Ok(Launch {
        child,
        lifeline,
        report,
    })
}

/// Returns the environment of the service: the host's own without the
/// variables Dagu reads, then the profile's settings and the credentials
/// that credentials keeps, then the settings the host decides. It also
/// returns the names of the credentials that credentials could not read.
pub(super) fn service_env(
    inherited: &[(OsString, OsString)],
    settings: &Settings,
    credentials: &dyn Credentials,
) -> (Vec<(OsString, OsString)>, Vec<String>) {
    let mut env: Vec<(OsString, OsString)> = inherited
        .iter()
        .filter(|(name, _)| !is_dagu_variable(name))
        .cloned()
        .collect();
    let mut unreadable = Vec::new();
    if let Some(profile) = &settings.profile {
        env.extend(
            profile
                .environment
                .iter()
                .map(|(name, value)| (name.into(), value.into())),
        );
        for name in &profile.credentials {
            match credentials.get(name) {
                Ok(Some(value)) => env.push((name.into(), value.into())),
                Ok(None) => eprintln!("Dagu Desktop service: the keychain keeps no {name}"),
                Err(err) => {
                    eprintln!("Dagu Desktop service: cannot read {name} from the keychain: {err}");
                    unreadable.push(name.clone());
                }
            }
        }
    }
    let coordinator = if settings.coordinator.enabled {
        "true"
    } else {
        "false"
    };
    env.push((COORDINATOR_ENABLED.into(), coordinator.into()));
    if cfg!(unix) {
        env.push((LOGIN_SHELL_PATH.into(), "always".into()));
    }
    (env, unreadable)
}

/// Reports whether Dagu reads the variable name.
pub(crate) fn is_dagu_variable(name: &OsStr) -> bool {
    let Some(prefix) = name.as_encoded_bytes().get(..DAGU_PREFIX.len()) else {
        return false;
    };
    // Windows matches variable names in any letter case.
    if cfg!(windows) {
        prefix.eq_ignore_ascii_case(DAGU_PREFIX.as_bytes())
    } else {
        prefix == DAGU_PREFIX.as_bytes()
    }
}

/// Returns inherited without what an AppImage adds for the app it runs: the
/// variables of its runtime, and each entry that names the mounted image,
/// such as `PYTHONHOME` and the folders that its AppRun puts first in
/// `LD_LIBRARY_PATH`. Runs then see the environment of the user's session.
/// A variable left with no entry goes.
pub(super) fn without_appimage(inherited: Vec<(OsString, OsString)>) -> Vec<(OsString, OsString)> {
    let image = inherited
        .iter()
        .find(|(name, _)| name == APPDIR)
        .and_then(|(_, image)| image.to_str())
        .map(|image| image.trim_end_matches('/').to_owned())
        .filter(|image| image.starts_with('/'));
    let Some(image) = image else {
        return inherited;
    };
    let in_image = |entry: &str| {
        entry
            .strip_prefix(&image)
            .is_some_and(|rest| rest.is_empty() || rest.starts_with('/'))
    };
    inherited
        .into_iter()
        .filter(|(name, _)| !APPIMAGE_VARIABLES.iter().any(|variable| name == variable))
        .filter_map(|(name, value)| {
            let Some(entries) = value.to_str() else {
                return Some((name, value));
            };
            if !entries.split(PATH_LIST_SEPARATOR).any(in_image) {
                return Some((name, value));
            }
            let kept: Vec<&str> = entries
                .split(PATH_LIST_SEPARATOR)
                .filter(|entry| !in_image(entry))
                .collect();
            if kept.iter().all(|entry| entry.is_empty()) {
                return None;
            }
            Some((name, kept.join(PATH_LIST_SEPARATOR).into()))
        })
        .collect()
}

/// Returns the image of the AppImage that runs the app at executable, a path
/// with its links resolved.
#[cfg(target_os = "linux")]
pub(super) fn appimage(executable: &Path) -> Option<PathBuf> {
    let mount = std::env::var_os(APPDIR).and_then(|mount| fs::canonicalize(mount).ok());
    image_of(executable, std::env::var_os(APPIMAGE), mount.as_deref())
}

/// Returns image, which the AppImage runtime names, when the app at
/// executable runs from mount, where the runtime mounted the image. An
/// AppImage also passes its variables to the programs it starts, such as
/// the shell of a terminal app, and those run outside its mount.
#[cfg(any(target_os = "linux", test))]
fn image_of(executable: &Path, image: Option<OsString>, mount: Option<&Path>) -> Option<PathBuf> {
    let (image, mount) = (image?, mount?);
    executable.starts_with(mount).then(|| image.into())
}

/// Returns a new launch ID: letters, digits, and hyphens, unique per host.
pub(super) fn new_id() -> String {
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default();
    format!("{:x}-{:x}", std::process::id(), now.as_nanos())
}

/// Records id as the latest launch ID, before the host starts the service
/// with it.
pub(super) fn record(paths: &Paths, id: &str) -> io::Result<()> {
    let record = HostRecord {
        launch_id: id.to_owned(),
    };
    super::write_private(&paths.launch, &serde_json::to_vec(&record)?)
}

/// Finds the service of the latest launch that an earlier host recorded,
/// when its launch record remains. The wait for it ends after wait.
pub(super) fn find_predecessor(paths: &Paths, wait: Duration) -> Option<Predecessor> {
    let HostRecord { launch_id } =
        serde_json::from_slice::<HostRecord>(&fs::read(&paths.launch).ok()?).ok()?;
    let suffix = format!(".{launch_id}{LAUNCH_RECORD_SUFFIX}");
    let record = fs::read_dir(&paths.run)
        .ok()?
        .filter_map(Result::ok)
        .map(|entry| entry.path())
        .find(|path| {
            path.file_name()
                .and_then(OsStr::to_str)
                .is_some_and(|name| name.ends_with(&suffix))
        })?;
    let ServiceRecord { pid } =
        serde_json::from_slice::<ServiceRecord>(&fs::read(&record).ok()?).ok()?;
    Some(Predecessor {
        pid,
        record,
        deadline: Instant::now() + wait,
    })
}

impl Predecessor {
    /// Reports whether the service still runs with its launch record, and so
    /// may hold the profile lock, which it keeps until it exits. It removes
    /// the record of a service that no longer runs.
    pub(super) fn runs(&self) -> bool {
        if !self.record.exists() {
            return false;
        }
        if !os::process_runs(self.pid) {
            let _ = fs::remove_file(&self.record);
            return false;
        }
        true
    }

    /// Reports whether the wait for the service has time left.
    pub(super) fn waits(&self) -> bool {
        Instant::now() < self.deadline
    }

    /// Waits for the service again, until wait from now.
    pub(super) fn wait_again(&mut self, wait: Duration) {
        self.deadline = Instant::now() + wait;
    }
}

/// Reads the line that the service reports: its report, or why it does
/// not start. It returns None when the pipe closes without a line.
pub(super) fn read_report(pipe: PipeReader) -> Option<Result<Report, String>> {
    let mut line = String::new();
    BufReader::new(pipe.take(MAX_REPORT_SIZE))
        .read_line(&mut line)
        .ok()?;
    if line.trim().is_empty() {
        return None;
    }
    if let Ok(Failure { error }) = serde_json::from_str(&line) {
        return Some(Err(error));
    }
    serde_json::from_str(&line)
        .inspect_err(|err| eprintln!("Dagu Desktop service: invalid report: {err}"))
        .ok()
        .map(Ok)
}

/// Returns preferred when no process listens on it at a loopback or
/// wildcard address of either IP family, else 0, with which the service
/// listens on a port the OS picks.
pub(super) fn free_port_or_any(preferred: u16) -> u16 {
    let held = |address: IpAddr| {
        TcpListener::bind((address, preferred)).is_err_and(|err| {
            // Windows denies a port that another socket holds exclusively or
            // that the system reserves. Other errors, such as on a host
            // without IPv6, show no listener.
            matches!(
                err.kind(),
                io::ErrorKind::AddrInUse | io::ErrorKind::PermissionDenied
            )
        })
    };
    if PROBED_ADDRESSES.into_iter().any(held) {
        0
    } else {
        preferred
    }
}

/// Returns the port of a URL such as `http://127.0.0.1:8080/dagu`.
pub(crate) fn url_port(url: &str) -> Option<u16> {
    let (_, rest) = url.split_once("://")?;
    let authority = rest.split('/').next()?;
    authority.rsplit_once(':')?.1.parse().ok()
}

/// Opens the log for appending, owner-only, after moving a large one to
/// `<log>.1`.
fn open_log(path: &Path) -> io::Result<File> {
    if let Some(folder) = path.parent() {
        os::create_private_dir(folder)?;
    }
    if fs::metadata(path).is_ok_and(|log| log.len() > MAX_LOG_SIZE) {
        // Runs of an earlier launch may hold the log; it then keeps growing.
        let _ = fs::rename(path, path.with_extension("log.1"));
    }
    os::private_options().create(true).append(true).open(path)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::service::settings::{Coordinator, Profile};

    /// Keeps one credential, and cannot read LOCKED.
    struct OneCredential;

    impl Credentials for OneCredential {
        fn get(&self, name: &str) -> Result<Option<String>, String> {
            if name == "LOCKED" {
                return Err("locked".to_owned());
            }
            Ok((name == "API_TOKEN").then(|| "token-1".to_owned()))
        }
    }

    #[test]
    fn service_env_replaces_dagu_variables() {
        let inherited = [("PATH", "/usr/bin"), ("DAGU_HOME", "/elsewhere")]
            .map(|(name, value)| (OsString::from(name), OsString::from(value)));
        let settings = Settings {
            coordinator: Coordinator { enabled: true },
            profile: Some(Profile {
                environment: [("DAGU_TZ".to_owned(), "Asia/Tokyo".to_owned())].into(),
                credentials: ["API_TOKEN", "UNKEPT", "LOCKED"].map(str::to_owned).into(),
                ..Profile::default()
            }),
            ..Settings::default()
        };

        let (env, unreadable) = service_env(&inherited, &settings, &OneCredential);

        assert_eq!(unreadable, ["LOCKED"]);
        let mut expected = vec![
            ("PATH", "/usr/bin"),
            ("DAGU_TZ", "Asia/Tokyo"),
            ("API_TOKEN", "token-1"),
            ("DAGU_COORDINATOR_ENABLED", "true"),
        ];
        if cfg!(unix) {
            expected.push(("DAGU_LOGIN_SHELL_PATH", "always"));
        }
        let expected: Vec<_> = expected
            .into_iter()
            .map(|(name, value)| (OsString::from(name), OsString::from(value)))
            .collect();
        assert_eq!(env, expected);
    }

    // The variables are those that the AppRun of an AppImage sets.
    #[test]
    fn without_appimage_leaves_the_session_environment() {
        let env = |pairs: &[(&str, &str)]| -> Vec<(OsString, OsString)> {
            pairs
                .iter()
                .map(|(name, value)| (OsString::from(name), OsString::from(value)))
                .collect()
        };
        let session = env(&[("PATH", "/usr/bin:/bin"), ("LANG", "C.UTF-8")]);
        assert_eq!(without_appimage(session.clone()), session);

        let inherited = env(&[
            ("APPDIR", "/tmp/.mount_dagu"),
            ("APPIMAGE", "/home/a/Dagu.AppImage"),
            (
                "PATH",
                "/tmp/.mount_dagu/usr/bin/:/tmp/.mount_dagu/bin/:/usr/bin:/bin",
            ),
            ("LD_LIBRARY_PATH", "/tmp/.mount_dagu/usr/lib/:/opt/lib"),
            ("PYTHONHOME", "/tmp/.mount_dagu/usr/"),
            ("PYTHONPATH", "/tmp/.mount_dagu/usr/share/pyshared/:"),
            ("LANG", "C.UTF-8"),
            ("OTHER", "/tmp/.mount_dagu2/x"),
        ]);

        assert_eq!(
            without_appimage(inherited),
            env(&[
                ("PATH", "/usr/bin:/bin"),
                ("LD_LIBRARY_PATH", "/opt/lib"),
                ("LANG", "C.UTF-8"),
                ("OTHER", "/tmp/.mount_dagu2/x"),
            ])
        );
    }

    // The app of a package started from the terminal of another AppImage
    // inherits the variables of that AppImage.
    #[test]
    fn image_of_needs_the_app_in_the_mount() {
        let mount = Path::new("/tmp/.mount_dagu1");
        assert_eq!(
            image_of(
                &mount.join("usr/bin/dagu-desktop"),
                Some("/home/a/Dagu.AppImage".into()),
                Some(mount)
            ),
            Some(PathBuf::from("/home/a/Dagu.AppImage"))
        );

        assert_eq!(
            image_of(
                Path::new("/usr/lib/dagu-desktop/dagu-desktop"),
                Some("/home/a/WezTerm.AppImage".into()),
                Some(Path::new("/tmp/.mount_WezTer1"))
            ),
            None
        );
    }

    // A listener on either loopback or either wildcard holds the port, though
    // macOS and Windows let a bind on another of those addresses succeed.
    #[test]
    fn free_port_or_any_avoids_a_taken_port() {
        let addresses: [IpAddr; 4] = [
            Ipv4Addr::LOCALHOST.into(),
            Ipv4Addr::UNSPECIFIED.into(),
            Ipv6Addr::LOCALHOST.into(),
            Ipv6Addr::UNSPECIFIED.into(),
        ];
        for address in addresses {
            let port = free_port();
            let taken = match TcpListener::bind((address, port)) {
                Ok(listener) => listener,
                // A host without IPv6 lacks the address, so nothing holds it.
                Err(err) if err.kind() == io::ErrorKind::AddrNotAvailable => continue,
                Err(err) => panic!("bind {address}: {err}"),
            };
            assert_eq!(free_port_or_any(port), 0, "{address} holds the port");
            drop(taken);
            assert!(freed(port), "{address} freed the port");
        }
    }

    /// Reports whether the probe finds the port free within a second. A
    /// process that another test spawns holds a copy of each open socket
    /// until it starts its program, so a closed listener may keep the port
    /// for a moment.
    fn freed(port: u16) -> bool {
        let deadline = Instant::now() + Duration::from_secs(1);
        while free_port_or_any(port) != port {
            if Instant::now() > deadline {
                return false;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
        true
    }

    /// Returns a port that the OS picks and that the probe finds free, since
    /// a listener in the other IP family may hold the port the OS picks.
    fn free_port() -> u16 {
        (0..100)
            .map(|_| {
                let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).unwrap();
                listener.local_addr().unwrap().port()
            })
            .find(|&port| free_port_or_any(port) == port)
            .expect("no free port")
    }

    #[test]
    fn url_port_reads_the_authority() {
        assert_eq!(url_port("http://127.0.0.1:8080"), Some(8080));
        assert_eq!(url_port("http://[::1]:49152/dagu"), Some(49152));
        assert_eq!(url_port("http://localhost/dagu"), None);
    }
}
