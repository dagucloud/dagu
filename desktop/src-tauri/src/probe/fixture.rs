// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The fixture of the probe: a profile that Dagu Desktop records in the
//! user's Desktop folder, the `dagu` that serves it as the desktop service,
//! and two SSH nodes that never answer, one at once and one late.

use std::collections::BTreeMap;
use std::fs;
use std::io;
use std::net::{Ipv4Addr, TcpListener};
use std::path::{Path, PathBuf};
use std::process::{self, Child, Command, Stdio};
use std::thread;
use std::time::{Duration, Instant};

use serde::Deserialize;
use serde_json::{Value, json};

use crate::service::{self, settings};
use crate::window::{DesktopRoute, Locator};

/// The path under which the profile serves the UI, so that the window
/// shows a UI that is not at the root of its origin.
const BASE_PATH: &str = "/probe";
/// The configuration of the profile: builtin sign-in, which the window
/// needs, and the terminal.
const CONFIG: &str = "base_path: /probe\nauth:\n  mode: builtin\nterminal:\n  enabled: true\n";
/// The workflow whose run the scenario follows and whose logs it saves.
const DAG_NAME: &str = "probe";
const DAG: &str = "steps:\n  - name: output\n    run: echo probe-output\n";
/// The workflow whose runs fail, of which the app tells.
const FAILING_DAG_NAME: &str = "probe-fails";
const FAILING_DAG: &str = "steps:\n  - name: load\n    run: exit 3\n";
/// The administrator that the probe sets up as the desktop user.
const USERNAME: &str = "probe";
/// How long the late node keeps each connection before it closes it.
const SLOW_NODE_HOLD: Duration = Duration::from_secs(8);
/// How long the service may take to answer on the socket, and to stop.
const START_TIMEOUT: Duration = Duration::from_secs(90);
const STOP_TIMEOUT: Duration = Duration::from_secs(60);
const POLL: Duration = Duration::from_millis(250);

/// What `dagu desktop report` prints of the fixture profile.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Report {
    profile_id: String,
    config_file: String,
    paths: BTreeMap<String, String>,
    eligibility: Eligibility,
}

#[derive(Deserialize)]
struct Eligibility {
    verdict: String,
    #[serde(default)]
    message: String,
}

/// The fixture, prepared and served.
pub(super) struct Fixture {
    /// Where the saves of the window go.
    pub(super) saves: PathBuf,
    /// What the scenario needs to know of the fixture.
    pub(super) context: Value,
    pub(super) service: Service,
}

/// The `dagu start-all` that serves the profile as the desktop service.
pub(super) struct Service {
    dagu: PathBuf,
    child: Option<Child>,
}

impl Fixture {
    /// Records the fixture profile in the user's Desktop folder, starts its
    /// service, and sets up the desktop user.
    pub(super) fn prepare() -> Result<Self, String> {
        let desktop = service::desktop_folder().map_err(|err| err.to_string())?;
        let dagu = service::bundled_dagu()?;
        let folder = std::env::temp_dir().join(format!("dagu-probe-{}", process::id()));
        // A folder that exists already may hold links that another user put.
        fs::create_dir(&folder).map_err(|err| failed("create", &folder, err))?;
        let (home, saves) = (folder.join("home"), folder.join("saves"));
        for dir in [&home, &saves] {
            fs::create_dir(dir).map_err(|err| failed("create", dir, err))?;
        }
        write(&home.join("config.yaml"), CONFIG)?;

        let report = report(&dagu, &home)?;
        if report.eligibility.verdict != "window" {
            return Err(format!(
                "The fixture profile does not open in the window: {}",
                report.eligibility.message
            ));
        }
        let dags = report
            .paths
            .get("paths.dags_dir")
            .ok_or("The fixture profile has no DAGs folder")?;
        write(&Path::new(dags).join(format!("{DAG_NAME}.yaml")), DAG)?;
        write(
            &Path::new(dags).join(format!("{FAILING_DAG_NAME}.yaml")),
            FAILING_DAG,
        )?;
        let profile = json!({
            "id": report.profile_id,
            "configFile": report.config_file,
            "paths": report.paths,
        });
        let settings_file = service::settings_file(&desktop);
        settings::update(&settings_file, |settings| {
            settings::set_profile(settings, profile);
            true
        })
        .map_err(|err| failed("write", &settings_file, err))?;

        let key = folder.join("node-key");
        ssh_keygen(&key)?;
        let fast = silent_node(Duration::ZERO).map_err(|err| err.to_string())?;
        let slow = silent_node(SLOW_NODE_HOLD).map_err(|err| err.to_string())?;

        let mut service = Service { dagu, child: None };
        service.start()?;
        let password = crate::tray::settings::new_password()?;
        let binding = Locator::open()
            .bind_desktop_user(DesktopRoute::Setup, USERNAME, &password)
            .map_err(|refusal| format!("Cannot set up the desktop user: {}", refusal.message))?;
        settings::update(&settings_file, |settings| {
            settings::set_desktop_user(settings, &binding.store_id, &binding.user_id, true);
            true
        })
        .map_err(|err| failed("write", &settings_file, err))?;

        let context = json!({
            "basePath": BASE_PATH,
            "dag": DAG_NAME,
            "failingDag": FAILING_DAG_NAME,
            "username": USERNAME,
            "os": std::env::consts::OS,
            "key": key,
            "nodes": {
                "fast": fast,
                "slow": slow,
                "slowHoldSeconds": SLOW_NODE_HOLD.as_secs(),
            },
        });
        Ok(Self {
            saves,
            context,
            service,
        })
    }
}

impl Service {
    /// Starts the service and waits until it answers on the local socket.
    pub(super) fn start(&mut self) -> Result<(), String> {
        let port = TcpListener::bind((Ipv4Addr::LOCALHOST, 0))
            .and_then(|listener| listener.local_addr())
            .map_err(|err| format!("Cannot find a free port: {err}"))?
            .port();
        let child = dagu_command(&self.dagu)
            .args(["start-all", "--lifeline=stdin"])
            .arg(format!("--host={}", Ipv4Addr::LOCALHOST))
            .arg(format!("--port={port}"))
            .stdin(Stdio::piped())
            .spawn()
            .map_err(|err| failed("start", &self.dagu, err))?;
        let child = self.child.insert(child);
        // A new locator, which reads the profile that the fixture recorded.
        let locator = Locator::open();
        let started = Instant::now();
        loop {
            let Err(unavailable) = locator.verify() else {
                return Ok(());
            };
            if let Ok(Some(status)) = child.try_wait() {
                return Err(format!("dagu start-all exited with {status}"));
            }
            if started.elapsed() > START_TIMEOUT {
                return Err(format!("Dagu did not answer: {}", unavailable.0));
            }
            thread::sleep(POLL);
        }
    }

    /// Stops the service by closing its lifeline, and waits until it exits.
    pub(super) fn stop(&mut self) {
        let Some(mut child) = self.child.take() else {
            return;
        };
        drop(child.stdin.take());
        let started = Instant::now();
        while matches!(child.try_wait(), Ok(None)) {
            if started.elapsed() > STOP_TIMEOUT {
                eprintln!("probe: dagu did not stop; killing it");
                let _ = child.kill();
                let _ = child.wait();
                return;
            }
            thread::sleep(POLL);
        }
    }
}

/// Returns a command of dagu without the inherited variables that Dagu
/// reads, as the app starts its service, so that it reads the fixture only.
fn dagu_command(dagu: &Path) -> Command {
    let mut command = Command::new(dagu);
    for (name, _) in std::env::vars_os().filter(|(name, _)| service::is_dagu_variable(name)) {
        command.env_remove(name);
    }
    command
}

/// Runs `dagu desktop report` for the profile at home.
fn report(dagu: &Path, home: &Path) -> Result<Report, String> {
    let output = dagu_command(dagu)
        .args(["desktop", "report", "--dagu-home"])
        .arg(home)
        .stdin(Stdio::null())
        .output()
        .map_err(|err| failed("run", dagu, err))?;
    if !output.status.success() {
        return Err(format!(
            "dagu desktop report failed: {}",
            String::from_utf8_lossy(&output.stderr).trim()
        ));
    }
    serde_json::from_slice(&output.stdout)
        .map_err(|err| format!("dagu desktop report printed no profile: {err}"))
}

/// Makes a key without a passphrase at path, which the nodes use: a test
/// reaches the node only with a key that loads.
fn ssh_keygen(path: &Path) -> Result<(), String> {
    let status = Command::new("ssh-keygen")
        .args(["-q", "-t", "ed25519", "-N", "", "-C", "dagu-probe", "-f"])
        .arg(path)
        .stdin(Stdio::null())
        .status()
        .map_err(|err| format!("Cannot run ssh-keygen: {err}"))?;
    if !status.success() {
        return Err(format!("ssh-keygen exited with {status}"));
    }
    Ok(())
}

/// Listens on a loopback port that it returns for a node that never
/// answers as an SSH server: it closes each connection after hold.
fn silent_node(hold: Duration) -> io::Result<u16> {
    let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0))?;
    let port = listener.local_addr()?.port();
    thread::spawn(move || {
        for connection in listener.incoming().flatten() {
            thread::spawn(move || {
                thread::sleep(hold);
                drop(connection);
            });
        }
    });
    Ok(port)
}

fn write(path: &Path, data: &str) -> Result<(), String> {
    if let Some(folder) = path.parent() {
        fs::create_dir_all(folder).map_err(|err| failed("create", folder, err))?;
    }
    fs::write(path, data).map_err(|err| failed("write", path, err))
}

fn failed(what: &str, path: &Path, err: io::Error) -> String {
    format!("Cannot {what} {}: {err}", path.display())
}
