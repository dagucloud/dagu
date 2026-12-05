// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The startup decision (RFC 033 §Port, discovery and readiness): whether
//! another Dagu serves the profile, and whether the app can tell. It reads
//! the discovery records under the start lock of the profile (Spec 110,
//! Start Lock).

use std::collections::BTreeMap;
use std::fs::{self, File};
use std::io;
use std::path::{Path, PathBuf};
use std::time::Duration;

use serde::Deserialize;

use super::import::DATA_DIR;
use crate::service;
use crate::window::{Listed, Locator};

/// The profile key, which names the locks, is the start of the profile ID.
const PROFILE_KEY_LENGTH: usize = 16;
const SERVICE_REGISTRY_DIR: &str = "paths.service_registry_dir";
/// The folders in the data folder of the service registry, unless the
/// profile sets `paths.service_registry_dir`, and of the scheduler lock.
const SERVICE_REGISTRY_FOLDER: &str = "service-registry";
const SCHEDULER_LOCK: [&str; 3] = ["scheduler", "locks", ".dagu_lock"];
/// The folder of the shared discovery records in the data folder.
const RECORDS_FOLDER: &str = "web-servers";
/// A service registry entry or a scheduler lock renewed within this time
/// shows a running Dagu: both renew far more often, and a reader of either
/// counts one older than this as stale.
const FRESH: Duration = Duration::from_secs(30);

/// What the app does with the profile.
#[derive(Debug, PartialEq, Eq)]
pub(super) enum Decision {
    /// A server of the profile answers on the local socket; the window shows
    /// it.
    Open,
    /// A server of the profile without the local socket, the process pid,
    /// answers at url; the app leaves it alone and offers it in the browser
    /// while it runs and its discovery record, at record, remains.
    Browser {
        url: String,
        pid: u32,
        record: PathBuf,
    },
    /// Another Dagu may serve the profile, as these signs, in words for the
    /// user, show.
    Ask(Vec<String>),
    /// Nothing else serves the profile.
    Run,
}

/// A shared discovery record (Spec 110, Discovery Records).
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct SharedRecord {
    profile_id: String,
    #[serde(default)]
    pid: u32,
}

/// A service in the service registry.
#[derive(Deserialize)]
struct Instance {
    #[serde(default)]
    host: String,
    #[serde(default)]
    pid: u32,
}

/// Decides what the app does with the profile id, whose folders paths holds,
/// with the runtime folder run. locator finds the profile's servers. With
/// definitions, the services that other installs of Dagu set up count as
/// signs of another Dagu.
pub(super) fn decide(
    run: &Path,
    id: &str,
    paths: &BTreeMap<String, String>,
    definitions: bool,
    locator: &Locator,
) -> io::Result<Decision> {
    let _lock = lock_start(run, id)?;
    if locator.verify().is_ok() {
        return Ok(Decision::Open);
    }
    // Records in a runtime folder that is not private count for nothing; the
    // service then refuses to start too.
    let servers = locator.servers().unwrap_or_default();
    let mut signs = shared_servers(id, paths, &servers);
    signs.extend(self::signs(paths));
    if definitions {
        signs.extend(installed_services());
    }
    Ok(choose(servers, signs, crate::tray::listens))
}

/// Returns the decision when no server answers on the local socket, from
/// the servers that private discovery records name and the other signs of
/// another Dagu. listens reports whether a process listens on a TCP port.
fn choose(servers: Vec<Listed>, signs: Vec<String>, listens: fn(u32, u16) -> bool) -> Decision {
    let mut found = Vec::new();
    for server in servers {
        // A server without the local socket is verified when the OS
        // attributes the listener of its address to its process.
        if !server.local_socket
            && let Some(url) = &server.url
            && service::url_port(url).is_some_and(|port| listens(server.pid, port))
        {
            return Decision::Browser {
                url: url.clone(),
                pid: server.pid,
                record: server.path,
            };
        }
        found.push(format!(
            "A Dagu server of this profile runs as process {}, and Dagu Desktop cannot check it",
            server.pid
        ));
    }
    found.extend(signs);
    if found.is_empty() {
        Decision::Run
    } else {
        Decision::Ask(found)
    }
}

/// Takes the start lock of the profile id in the runtime folder run, and
/// holds it while the returned file stays open. Without a runtime folder,
/// no server of this version runs for the user, and there is nothing to
/// order.
fn lock_start(run: &Path, id: &str) -> io::Result<Option<File>> {
    if !run.is_dir() {
        return Ok(None);
    }
    let file = service::private_options()
        .write(true)
        .create(true)
        .truncate(false)
        .open(run.join(format!("{}.start.lock", &id[..PROFILE_KEY_LENGTH])))?;
    file.lock()?;
    Ok(Some(file))
}

/// Returns what shows another Dagu on the profile whose folders paths holds,
/// in its data folder: its entries in the service registry, and the
/// scheduler lock.
fn signs(paths: &BTreeMap<String, String>) -> Vec<String> {
    let mut signs = Vec::new();
    if let Some(data) = paths.get(DATA_DIR).map(Path::new) {
        let registry = paths
            .get(SERVICE_REGISTRY_DIR)
            .map_or_else(|| data.join(SERVICE_REGISTRY_FOLDER), PathBuf::from);
        signs.extend(registered(&registry));
        if fresh(
            &SCHEDULER_LOCK
                .iter()
                .fold(data.to_owned(), |path, part| path.join(part)),
        ) {
            signs.push("A Dagu scheduler holds the scheduler lock of this profile".to_owned());
        }
    }
    signs
}

/// Returns the servers of the profile id, whose folders paths holds, that
/// shared discovery records in its data folder name and that run, unless a
/// private record of servers names them. A server without a private record,
/// such as one started before the runtime folder existed, writes only the
/// shared one. Other accounts or hosts may write these records, so they
/// only show that another Dagu may serve the profile.
fn shared_servers(id: &str, paths: &BTreeMap<String, String>, servers: &[Listed]) -> Vec<String> {
    let Some(entries) = paths
        .get(DATA_DIR)
        .and_then(|data| fs::read_dir(Path::new(data).join(RECORDS_FOLDER)).ok())
    else {
        return Vec::new();
    };
    entries
        .filter_map(Result::ok)
        // Only a regular file is read: a pipe would block the read.
        .filter(|entry| {
            entry.file_type().is_ok_and(|kind| kind.is_file())
                && entry.path().extension().is_some_and(|ext| ext == "json")
        })
        .filter_map(|entry| {
            serde_json::from_slice::<SharedRecord>(&fs::read(entry.path()).ok()?).ok()
        })
        .filter(|record| {
            record.profile_id == id
                && !servers.iter().any(|server| server.pid == record.pid)
                && service::process_runs(record.pid)
        })
        .map(|record| {
            format!(
                "A Dagu server of this profile runs as process {}",
                record.pid
            )
        })
        .collect()
}

/// Returns the services that the service registry in the folder registry
/// lists as running.
fn registered(registry: &Path) -> Vec<String> {
    let Ok(services) = fs::read_dir(registry) else {
        return Vec::new();
    };
    let mut found = Vec::new();
    for service in services.filter_map(Result::ok) {
        let Ok(entries) = fs::read_dir(service.path()) else {
            continue;
        };
        for entry in entries.filter_map(Result::ok) {
            let path = entry.path();
            if path.extension().is_none_or(|ext| ext != "json") || !fresh(&path) {
                continue;
            }
            let Some(instance) = fs::read(&path)
                .ok()
                .and_then(|data| serde_json::from_slice::<Instance>(&data).ok())
            else {
                continue;
            };
            found.push(format!(
                "A Dagu {} runs on {} as process {}",
                service.file_name().to_string_lossy(),
                instance.host,
                instance.pid
            ));
        }
    }
    found
}

/// Reports whether path was modified within FRESH, or in the future.
fn fresh(path: &Path) -> bool {
    fs::metadata(path)
        .and_then(|metadata| metadata.modified())
        .is_ok_and(|modified| !matches!(modified.elapsed(), Ok(age) if age >= FRESH))
}

/// The service definitions that installers of Dagu set up, by path in the
/// home folder, with what the user reads of each. An absolute path
/// replaces the home folder.
#[cfg(target_os = "macos")]
const DEFINITIONS: &[(&str, &str)] = &[
    (
        "Library/LaunchAgents/local.dagu.server.plist",
        "The launchd agent local.dagu.server of the Dagu installer",
    ),
    (
        "Library/LaunchAgents/homebrew.mxcl.dagu.plist",
        "The Homebrew service of Dagu",
    ),
];
#[cfg(all(unix, not(target_os = "macos")))]
const DEFINITIONS: &[(&str, &str)] = &[
    (
        "/etc/systemd/system/dagu.service",
        "The systemd service dagu.service of the Dagu installer",
    ),
    (
        ".config/systemd/user/dagu.service",
        "The systemd user service dagu.service of the Dagu installer",
    ),
    (
        ".config/systemd/user/homebrew.dagu.service",
        "The Homebrew service of Dagu",
    ),
];

/// Returns the service definitions of other installs of Dagu that exist.
#[cfg(unix)]
fn installed_services() -> Vec<String> {
    let Ok(home) = service::account_home() else {
        return Vec::new();
    };
    defined(&home, DEFINITIONS)
}

/// Returns what the user reads of each of definitions that exists in home.
#[cfg(unix)]
fn defined(home: &Path, definitions: &[(&str, &str)]) -> Vec<String> {
    definitions
        .iter()
        .filter(|(path, _)| home.join(path).exists())
        .map(|(_, what)| (*what).to_owned())
        .collect()
}

/// Returns the service definitions of other installs of Dagu that exist:
/// the service that the machine-wide installer registers
/// (`scripts/installer.iss`).
#[cfg(windows)]
fn installed_services() -> Vec<String> {
    use std::ffi::OsStr;
    use std::os::windows::ffi::OsStrExt;
    use std::ptr;

    use windows_sys::Win32::Foundation::ERROR_SUCCESS;
    use windows_sys::Win32::System::Registry::{HKEY_LOCAL_MACHINE, RRF_RT_ANY, RegGetValueW};

    const SERVICE_KEY: &str = r"SYSTEM\CurrentControlSet\Services\Dagu";
    const IMAGE_PATH: &str = "ImagePath";

    let wide = |text: &str| -> Vec<u16> { OsStr::new(text).encode_wide().chain([0]).collect() };
    let (key, value) = (wide(SERVICE_KEY), wide(IMAGE_PATH));
    // SAFETY: key and value are NUL-terminated; null outputs ask only
    // whether the value exists.
    let found = unsafe {
        RegGetValueW(
            HKEY_LOCAL_MACHINE,
            key.as_ptr(),
            value.as_ptr(),
            RRF_RT_ANY,
            ptr::null_mut(),
            ptr::null_mut(),
            ptr::null_mut(),
        )
    } == ERROR_SUCCESS;
    if found {
        vec!["The Windows service Dagu of the Dagu installer".to_owned()]
    } else {
        Vec::new()
    }
}

#[cfg(all(test, unix))]
mod tests {
    use std::time::SystemTime;

    use super::*;
    use crate::service::testing::TestDir;

    fn listed(pid: u32, url: Option<&str>, local_socket: bool) -> Listed {
        Listed {
            path: PathBuf::from(format!("/run/web-servers/{pid}.json")),
            pid,
            url: url.map(str::to_owned),
            local_socket,
        }
    }

    const ID: &str = "3c9e000000000000000000000000000000000000000000000000000000000a41";

    fn listens_on_8090(pid: u32, port: u16) -> bool {
        pid == 42 && port == 8090
    }

    #[test]
    fn choose_verifies_servers_without_the_socket() {
        let browser = choose(
            vec![
                listed(7, Some("http://127.0.0.1:8080"), true),
                listed(42, Some("http://127.0.0.1:8090"), false),
            ],
            Vec::new(),
            listens_on_8090,
        );
        assert_eq!(
            browser,
            Decision::Browser {
                url: "http://127.0.0.1:8090".to_owned(),
                pid: 42,
                record: PathBuf::from("/run/web-servers/42.json"),
            }
        );

        // A process that does not hold the port of its record is not the
        // server it names.
        let unverified = choose(
            vec![listed(43, Some("http://127.0.0.1:8090"), false)],
            vec!["sign".to_owned()],
            listens_on_8090,
        );
        let Decision::Ask(signs) = unverified else {
            panic!("{unverified:?}");
        };
        assert!(signs[0].contains("process 43"), "{signs:?}");
        assert_eq!(signs[1], "sign");
        assert_eq!(
            choose(Vec::new(), Vec::new(), listens_on_8090),
            Decision::Run
        );
    }

    // A running scheduler shows in the registry and the scheduler lock; a
    // service that stopped renewing them does not.
    #[test]
    fn signs_show_running_services() {
        let dir = TestDir::new();
        let data = dir.0.join("data");
        let schedulers = data.join(SERVICE_REGISTRY_FOLDER).join("scheduler");
        fs::create_dir_all(&schedulers).unwrap();
        fs::write(
            schedulers.join("a.json"),
            r#"{"id": "a", "host": "alice-mbp", "pid": 4242}"#,
        )
        .unwrap();
        let stale = schedulers.join("b.json");
        fs::write(&stale, r#"{"id": "b", "host": "alice-mbp", "pid": 4343}"#).unwrap();
        File::options()
            .write(true)
            .open(&stale)
            .unwrap()
            .set_modified(SystemTime::now() - FRESH * 2)
            .unwrap();
        let lock = SCHEDULER_LOCK
            .iter()
            .fold(data.clone(), |path, part| path.join(part));
        fs::create_dir_all(&lock).unwrap();
        let paths = BTreeMap::from([(DATA_DIR.to_owned(), data.to_str().unwrap().to_owned())]);

        let found = signs(&paths);

        assert!(found.contains(&"A Dagu scheduler runs on alice-mbp as process 4242".to_owned()));
        assert!(
            found.contains(&"A Dagu scheduler holds the scheduler lock of this profile".to_owned())
        );
        assert!(!found.iter().any(|sign| sign.contains("4343")), "{found:?}");

        // A shared record counts while its process runs and no private
        // record names it.
        let records = data.join(RECORDS_FOLDER);
        fs::create_dir_all(&records).unwrap();
        let pid = std::process::id();
        let record =
            |profile: &str, pid: u32| format!(r#"{{"profileId": "{profile}", "pid": {pid}}}"#);
        fs::write(records.join("a.json"), record(ID, pid)).unwrap();
        fs::write(records.join("b.json"), record("other", pid)).unwrap();
        fs::write(records.join("c.json"), record(ID, 0)).unwrap();
        let shared = format!("A Dagu server of this profile runs as process {pid}");
        assert_eq!(shared_servers(ID, &paths, &[]), [shared]);
        let private = listed(pid, None, true);
        assert!(shared_servers(ID, &paths, &[private]).is_empty());

        let home = dir.0.join("home");
        let definition = home.join(".config/dagu.service");
        fs::create_dir_all(definition.parent().unwrap()).unwrap();
        fs::write(&definition, "").unwrap();
        let definitions = [
            (".config/dagu.service", "the unit"),
            (".config/other.service", "another unit"),
        ];
        assert_eq!(defined(&home, &definitions), ["the unit"]);
    }
}
