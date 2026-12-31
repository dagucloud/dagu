// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Keeps the desktop service in the state the app asks for.
//!
//! ```text
//!            start               report
//! stopped ---------> starting ---------> running
//!    ^                 |  ^                 |
//!    |                 |  +--- exit, then --+
//!    |                 |       1 s or 2 s
//!    |                 +--- third exit in a minute ---> failed
//!    |
//!    +--- exit --- stopping <--- stop, from starting or running
//! ```
//!
//! An exit that the host did not ask for, from `starting` or `running`,
//! counts as a failure, unless the service of an earlier host still runs
//! and no service of this host has reported: the earlier one keeps the
//! profile lock until it exits, so the host waits for it again. `start`
//! clears the failures and leaves `failed`.
//! `restart` stops the service and starts it again, so that it reads the
//! settings again, and leaves the desired state as it is. A service that
//! started without credentials that the keychain could not give restarts,
//! or starts again once failed, when the keychain gives one.

use std::collections::VecDeque;
use std::ffi::OsString;
use std::io;
use std::process::{ChildStdin, ExitStatus};
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, Sender};
use std::sync::{Arc, Mutex, PoisonError};
use std::thread;
use std::time::{Duration, Instant};

use serde::{Deserialize, Serialize};

use super::Paths;
use super::credentials::Credentials;
use super::launch::{self, Launch, Predecessor, Report};
use super::settings::{self, DesiredState};

/// How long `dagu start-all` waits, as it stops, for each of the start
/// lock, its web server, and its services: serviceStopTimeout in
/// internal/cmd/startall.go.
const SERVICE_STOP_TIMEOUT: Duration = Duration::from_secs(30);
/// How long `dagu start-all` waits for its agent sessions as it stops:
/// localAgentSessionShutdownTimeout in internal/cmd/server.go.
const AGENT_SESSIONS_STOP_TIMEOUT: Duration = Duration::from_secs(10);
/// How long a new host waits for the service of an earlier host to stop:
/// the time limits of the waits of `dagu start-all` as it stops once its
/// lifeline closes, all the while keeping the profile lock. A service that
/// takes longer makes the host wait again.
const PREDECESSOR_WAIT: Duration = SERVICE_STOP_TIMEOUT
    .saturating_mul(3)
    .saturating_add(AGENT_SESSIONS_STOP_TIMEOUT);
const PREDECESSOR_POLL: Duration = Duration::from_millis(200);
/// Failures within FAILURE_WINDOW that mark the service failed.
const MAX_FAILURES: usize = 3;
const FAILURE_WINDOW: Duration = Duration::from_secs(60);
/// The delay before a restart, doubled for each earlier failure in the
/// window.
const RESTART_DELAY: Duration = Duration::from_secs(1);
/// How long the host waits, once the service exits, for what the service
/// reported before it exited.
const REPORT_WAIT: Duration = Duration::from_secs(1);

/// A request of the app.
#[derive(Clone, Copy, Debug, Deserialize, Serialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum Command {
    Start,
    Stop,
    Restart,
    Status,
}

/// The state of the service.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum State {
    #[default]
    Stopped,
    Starting,
    Running,
    Stopping,
    Failed,
}

/// What the host reports to the app. It holds no credential.
#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Status {
    pub(crate) state: State,
    #[serde(skip_serializing_if = "Option::is_none")]
    pid: Option<u32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) instance_id: Option<String>,
    /// The address a browser opens, or None when TCP does not listen.
    pub(crate) url: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) tcp_error: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) socket_error: Option<String>,
    /// Why the service last stopped without being asked to.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(crate) message: Option<String>,
}

/// Sends the app's requests to the supervisor.
#[derive(Clone)]
pub(super) struct Requests(Sender<Event>);

/// Runs one service at a time and answers requests about it.
pub(super) struct Supervisor {
    paths: Paths,
    inherited_env: Vec<(OsString, OsString)>,
    credentials: Box<dyn Credentials>,
    events: Receiver<Event>,
    sender: Sender<Event>,
    desired: DesiredState,
    status: Status,
    service: Option<Service>,
    predecessor: Option<Predecessor>,
    /// When the recent failures happened, oldest first.
    failures: VecDeque<Instant>,
    /// When to start the service next.
    start_at: Option<Instant>,
    /// Whether credentials tells when the keychain may give a credential
    /// that it could not, once the supervisor asked.
    watching: Option<bool>,
    /// The credentials that the keychain could not give the latest service.
    unreadable: Arc<Mutex<Vec<String>>>,
}

/// The service that the supervisor started.
struct Service {
    launch_id: String,
    /// The data folder that the profile recorded when the service started.
    data_dir: Option<String>,
    /// The lifeline, until the host closes it to stop the service.
    lifeline: Option<ChildStdin>,
    /// Why the service does not start, as it reported.
    failure: Option<String>,
}

enum Event {
    Request(Command, Sender<Result<Status, String>>),
    Reported {
        launch_id: String,
        report: Option<Result<Report, String>>,
    },
    Exited {
        launch_id: String,
        status: io::Result<ExitStatus>,
    },
    /// The keychain gives these credentials, which it could not give the
    /// latest service.
    KeychainOpened(Vec<String>),
}

impl Requests {
    /// Answers command with the status that follows it, or why it failed.
    pub(super) fn send(&self, command: Command) -> Result<Status, String> {
        let (reply, answer) = mpsc::channel();
        let stopped = || "The service host is stopping".to_owned();
        self.0
            .send(Event::Request(command, reply))
            .map_err(|_| stopped())?;
        answer.recv().map_err(|_| stopped())?
    }
}

impl Supervisor {
    /// Returns a supervisor that starts the service when the settings want
    /// it running, after the service of an earlier host stops, and the
    /// handle that sends it requests. The service gets inherited_env without
    /// the variables Dagu reads.
    pub(super) fn new(
        paths: Paths,
        inherited_env: Vec<(OsString, OsString)>,
        credentials: Box<dyn Credentials>,
    ) -> (Self, Requests) {
        let (sender, events) = mpsc::channel();
        // Unreadable settings leave the service to start and fail with why.
        let desired = settings::read(&paths.settings)
            .map(|settings| settings.desired_state)
            .unwrap_or_default();
        let predecessor = launch::find_predecessor(&paths, PREDECESSOR_WAIT);
        let mut supervisor = Self {
            paths,
            inherited_env,
            credentials,
            events,
            sender: sender.clone(),
            desired,
            status: Status::default(),
            service: None,
            predecessor,
            failures: VecDeque::new(),
            start_at: None,
            watching: None,
            unreadable: Arc::default(),
        };
        if desired == DesiredState::Running {
            supervisor.schedule_start(Instant::now());
        }
        (supervisor, Requests(sender))
    }

    /// Handles requests and the service's events until the process ends.
    pub(super) fn run(mut self) {
        loop {
            let event = match self.start_at {
                Some(at) => match self
                    .events
                    .recv_timeout(at.saturating_duration_since(Instant::now()))
                {
                    Ok(event) => event,
                    Err(RecvTimeoutError::Timeout) => {
                        self.start_at = None;
                        self.start();
                        continue;
                    }
                    Err(RecvTimeoutError::Disconnected) => return,
                },
                None => match self.events.recv() {
                    Ok(event) => event,
                    Err(_) => return,
                },
            };
            match event {
                Event::Request(command, reply) => {
                    let _ = reply.send(self.handle(command));
                }
                Event::Reported { launch_id, report } => self.reported(&launch_id, report),
                Event::Exited { launch_id, status } => self.exited(&launch_id, status),
                Event::KeychainOpened(opened) => self.keychain_opened(opened),
            }
        }
    }

    fn handle(&mut self, command: Command) -> Result<Status, String> {
        match command {
            Command::Status => {}
            Command::Start => {
                self.set_desired(DesiredState::Running)?;
                self.failures.clear();
                // A stopping service starts again once it exits.
                if self.service.is_none() && self.start_at.is_none() {
                    self.schedule_start(Instant::now());
                }
            }
            // A stopped service starts again once it exits.
            Command::Restart if self.desired == DesiredState::Running => {
                self.failures.clear();
                match &mut self.service {
                    Some(service) => {
                        service.lifeline = None;
                        self.status.state = State::Stopping;
                    }
                    None if self.start_at.is_none() => self.schedule_start(Instant::now()),
                    None => {}
                }
            }
            Command::Restart => {}
            Command::Stop => {
                self.set_desired(DesiredState::Stopped)?;
                self.start_at = None;
                self.status = match &mut self.service {
                    Some(service) => {
                        service.lifeline = None;
                        Status {
                            state: State::Stopping,
                            ..self.status.clone()
                        }
                    }
                    None => Status::default(),
                };
            }
        }
        Ok(self.status.clone())
    }

    fn set_desired(&mut self, desired: DesiredState) -> Result<(), String> {
        settings::update(&self.paths.settings, |settings| {
            settings::set_desired_state(settings, desired);
            true
        })
        .map_err(|err| err.to_string())?;
        self.desired = desired;
        Ok(())
    }

    fn schedule_start(&mut self, at: Instant) {
        self.start_at = Some(at);
        if self.status.state != State::Starting {
            self.status = Status {
                state: State::Starting,
                ..Status::default()
            };
        }
    }

    /// Starts the service once the service of an earlier host stopped, or
    /// the wait for it ended. The earlier one is kept while it runs, until
    /// a service reports, since the service exits on the profile lock that
    /// the earlier one keeps.
    fn start(&mut self) {
        if self.desired != DesiredState::Running || self.service.is_some() {
            return;
        }
        if let Some(predecessor) = &self.predecessor {
            if !predecessor.runs() {
                self.predecessor = None;
            } else if predecessor.waits() {
                self.start_at = Some(Instant::now() + PREDECESSOR_POLL);
                return;
            }
        }
        if let Err(err) = self.launch() {
            self.failed(format!("Cannot start Dagu: {err}"));
        }
    }

    fn launch(&mut self) -> io::Result<()> {
        let settings = settings::read(&self.paths.settings)?;
        let port = settings
            .port
            .unwrap_or_else(|| launch::free_port_or_any(launch::FIRST_PORT));
        let id = launch::new_id();
        launch::record(&self.paths, &id)?;
        let (env, unreadable) =
            launch::service_env(&self.inherited_env, &settings, self.credentials.as_ref());
        let Launch {
            mut child,
            lifeline,
            report,
        } = launch::start(&self.paths, &id, port, env)?;
        *self
            .unreadable
            .lock()
            .unwrap_or_else(PoisonError::into_inner) = unreadable.clone();
        if !unreadable.is_empty() {
            self.watch_keychain(&unreadable);
        }
        self.status = Status {
            state: State::Starting,
            pid: Some(child.id()),
            ..Status::default()
        };
        self.service = Some(Service {
            launch_id: id.clone(),
            data_dir: settings.data_dir().map(str::to_owned),
            lifeline: Some(lifeline),
            failure: None,
        });
        let sender = self.sender.clone();
        let launch_id = id.clone();
        // The exit waits until the report is sent, so that the host learns
        // why a service does not start before it counts the failure.
        let (read, reading) = mpsc::channel::<()>();
        thread::spawn(move || {
            let report = launch::read_report(report);
            let _ = sender.send(Event::Reported { launch_id, report });
            drop(read);
        });
        let sender = self.sender.clone();
        thread::spawn(move || {
            let status = child.wait();
            let _ = reading.recv_timeout(REPORT_WAIT);
            let _ = sender.send(Event::Exited {
                launch_id: id,
                status,
            });
        });
        Ok(())
    }

    /// Has credentials tell when the keychain may give unreadable, the
    /// credentials that the service started without, unless it tells
    /// already.
    fn watch_keychain(&mut self, unreadable: &[String]) {
        if self.watching.is_none() {
            let sender = self.sender.clone();
            let unreadable = Arc::clone(&self.unreadable);
            // It reads on the thread of the watch, so that a keychain that
            // does not answer delays no command.
            let changed = move |keychain: &dyn Credentials| {
                let names = unreadable
                    .lock()
                    .unwrap_or_else(PoisonError::into_inner)
                    .clone();
                let opened: Vec<String> = names
                    .into_iter()
                    .filter(|name| matches!(keychain.get(name), Ok(Some(_))))
                    .collect();
                if !opened.is_empty() {
                    let _ = sender.send(Event::KeychainOpened(opened));
                }
            };
            self.watching = Some(self.credentials.watch(Box::new(changed)));
        }
        if self.watching == Some(true) {
            eprintln!(
                "Dagu Desktop service: Dagu starts without {}, which the keychain cannot give yet, and restarts once it can",
                unreadable.join(", ")
            );
        }
    }

    /// Restarts the service, as the app's restart does, once the keychain
    /// gives opened, credentials that the latest service started without,
    /// also after it failed, as without a credential that Dagu needs.
    fn keychain_opened(&mut self, mut opened: Vec<String>) {
        // A service that stops to start again, or waits to start, reads the
        // keychain when it starts.
        let starting = self.start_at.is_some()
            || (self.service.as_ref()).is_some_and(|service| service.lifeline.is_none());
        if self.desired != DesiredState::Running || starting {
            return;
        }
        let unreadable = self
            .unreadable
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        opened.retain(|name| unreadable.contains(name));
        drop(unreadable);
        if opened.is_empty() {
            return;
        }
        eprintln!(
            "Dagu Desktop service: the keychain opened; Dagu restarts with {}",
            opened.join(", ")
        );
        let _ = self.handle(Command::Restart);
    }

    fn is_current(&self, launch_id: &str) -> bool {
        self.service
            .as_ref()
            .is_some_and(|service| service.launch_id == launch_id)
    }

    fn reported(&mut self, launch_id: &str, report: Option<Result<Report, String>>) {
        // A service that closes the pipe without a report, or says why it
        // does not start, exits next.
        let report = match report.filter(|_| self.is_current(launch_id)) {
            Some(Ok(report)) => report,
            Some(Err(failure)) => {
                if let Some(service) = &mut self.service {
                    service.failure = Some(failure);
                }
                return;
            }
            None => return,
        };
        // A service that reports holds the profile lock, so an earlier
        // service no longer does, and its later exits are failures, even
        // when the recorded process ID of the earlier one was reused.
        self.predecessor = None;
        self.keep_report(&report);
        let state = match self.status.state {
            State::Starting => State::Running,
            state => state,
        };
        self.status = Status {
            state,
            pid: self.status.pid,
            instance_id: Some(report.instance_id),
            url: report.url,
            tcp_error: report.tcp_error,
            socket_error: report.socket_error,
            message: None,
        };
    }

    /// Records the port of the first start and the fingerprint of a store
    /// key that the service generated, for the data folder it started with.
    fn keep_report(&self, report: &Report) {
        let port = report.url.as_deref().and_then(launch::url_port);
        let data_dir = self
            .service
            .as_ref()
            .and_then(|service| service.data_dir.as_deref());
        let fingerprint = report.store_key_fingerprint.as_deref();
        let kept = settings::update(&self.paths.settings, |settings| {
            let port_kept = port.is_some_and(|port| settings::keep_first_port(settings, port));
            let key_kept = match (data_dir, fingerprint) {
                (Some(data_dir), Some(fingerprint)) => {
                    settings::keep_store_key(settings, data_dir, fingerprint)
                }
                _ => false,
            };
            port_kept || key_kept
        });
        if let Err(err) = kept {
            eprintln!("Dagu Desktop service: {err}");
        }
    }

    fn exited(&mut self, launch_id: &str, status: io::Result<ExitStatus>) {
        if !self.is_current(launch_id) {
            return;
        }
        let service = self.service.take();
        let asked_to_stop = service
            .as_ref()
            .is_some_and(|service| service.lifeline.is_none());
        if !asked_to_stop {
            let message = match (service.and_then(|service| service.failure), status) {
                (Some(failure), _) => failure,
                (None, Ok(status)) => format!("Dagu exited ({status})"),
                (None, Err(err)) => format!("Cannot wait for Dagu: {err}"),
            };
            match &mut self.predecessor {
                // The service of an earlier host keeps the profile lock
                // until it exits, so this one could not take it.
                Some(predecessor) if predecessor.runs() => {
                    eprintln!(
                        "Dagu Desktop service: {message} while the service of an earlier host still runs; Dagu starts once it stops"
                    );
                    predecessor.wait_again(PREDECESSOR_WAIT);
                    self.status = Status::default();
                    self.schedule_start(Instant::now());
                }
                _ => self.failed(message),
            }
        } else if self.desired == DesiredState::Running {
            self.status = Status::default();
            self.schedule_start(Instant::now());
        } else {
            self.status = Status::default();
        }
    }

    /// Counts a failure, and restarts the service after a delay unless it
    /// failed MAX_FAILURES times within FAILURE_WINDOW.
    fn failed(&mut self, message: String) {
        eprintln!("Dagu Desktop service: {message}");
        let now = Instant::now();
        self.failures
            .retain(|failure| now.duration_since(*failure) < FAILURE_WINDOW);
        self.failures.push_back(now);
        let state = if self.failures.len() >= MAX_FAILURES {
            State::Failed
        } else {
            self.start_at = Some(now + RESTART_DELAY * (1_u32 << (self.failures.len() - 1)));
            State::Starting
        };
        self.status = Status {
            state,
            message: Some(message),
            ..Status::default()
        };
    }
}

#[cfg(all(test, unix))]
mod tests {
    use std::fs;
    use std::os::unix::fs::PermissionsExt;
    use std::path::{Path, PathBuf};
    use std::sync::atomic::{AtomicBool, Ordering};

    use serde_json::Value;

    use super::*;
    use crate::service::testing::TestDir;
    use crate::service::{ipc, os};

    /// Stands in for `dagu start-all`: it saves its arguments and
    /// environment, reports on its report pipe, and runs until the lifeline
    /// closes.
    const SERVING_DAGU: &str = r#"#!/bin/sh
folder=$(dirname "$0")
echo "$@" > "$folder/args"
env > "$folder/env"
for arg in "$@"; do
  case $arg in
    --report-pipe=*) pipe=${arg#--report-pipe=} ;;
    --port=*) port=${arg#--port=} ;;
  esac
done
if [ "$port" = 0 ]; then port=49152; fi
printf '{"instanceId":"instance-1","url":"http://127.0.0.1:%s","storeKeyFingerprint":"fingerprint-1"}\n' "$port" > "/dev/fd/$pipe"
cat > /dev/null
"#;

    /// Stands in for a `dagu` that exits at once, counting its starts.
    const FAILING_DAGU: &str = r#"#!/bin/sh
echo start >> "$(dirname "$0")/starts"
exit 1
"#;

    /// Stands in for a `dagu` that says on its report pipe why it does not
    /// start, and exits.
    const REFUSING_DAGU: &str = r#"#!/bin/sh
for arg in "$@"; do
  case $arg in
    --report-pipe=*) pipe=${arg#--report-pipe=} ;;
  esac
done
printf '{"error": "The data went back.\\nRun: dagu migrate redo"}\n' > "/dev/fd/$pipe"
exit 1
"#;

    const SECRET: &str = "secret-value-1";

    /// Keeps SECRET as API_TOKEN.
    struct Secret;

    impl Credentials for Secret {
        fn get(&self, name: &str) -> Result<Option<String>, String> {
            Ok((name == "API_TOKEN").then(|| SECRET.to_owned()))
        }
    }

    type Changed = Box<dyn Fn(&dyn Credentials) + Send>;

    /// A keychain that keeps Secret's credentials, and gives them only once
    /// the test opens it and calls back.
    #[derive(Clone, Default)]
    struct Locked {
        open: Arc<AtomicBool>,
        changed: Arc<Mutex<Option<Changed>>>,
    }

    impl Credentials for Locked {
        fn get(&self, name: &str) -> Result<Option<String>, String> {
            if !self.open.load(Ordering::SeqCst) {
                return Err("locked".to_owned());
            }
            Secret.get(name)
        }

        fn watch(&self, changed: Changed) -> bool {
            *self.changed.lock().unwrap() = Some(changed);
            true
        }
    }

    /// Starts a host on the Desktop folder dir, with dagu as its `dagu` and
    /// settings as its settings file, and returns its runtime folder.
    fn start_host(dir: &Path, dagu: &str, settings: &str) -> PathBuf {
        start_host_with(dir, dagu, settings, Box::new(Secret))
    }

    /// Starts a host as start_host does, with credentials as its keychain.
    fn start_host_with(
        dir: &Path,
        dagu: &str,
        settings: &str,
        credentials: Box<dyn Credentials>,
    ) -> PathBuf {
        start_host_waiting(dir, dagu, settings, credentials, PREDECESSOR_WAIT)
    }

    /// Starts a host as start_host_with does, whose first wait for the
    /// service of an earlier host ends after predecessor_wait.
    fn start_host_waiting(
        dir: &Path,
        dagu: &str,
        settings: &str,
        credentials: Box<dyn Credentials>,
        predecessor_wait: Duration,
    ) -> PathBuf {
        let executable = dir.join("bin").join("dagu");
        fs::create_dir(dir.join("bin")).unwrap();
        fs::write(&executable, dagu).unwrap();
        fs::set_permissions(&executable, fs::Permissions::from_mode(0o755)).unwrap();
        fs::write(dir.join("settings.json"), settings).unwrap();
        let paths = Paths::new(dir, executable);
        let run = paths.run.clone();
        let listener = os::listen(&run).unwrap();
        let inherited = vec![
            ("PATH".into(), "/usr/bin:/bin".into()),
            ("DAGU_PORT".into(), "1".into()),
        ];
        let (mut supervisor, requests) = Supervisor::new(paths, inherited, credentials);
        if let Some(predecessor) = &mut supervisor.predecessor {
            predecessor.wait_again(predecessor_wait);
        }
        ipc::serve(listener, move |command, _, _| requests.send(command));
        thread::spawn(move || supervisor.run());
        run
    }

    /// Returns the status once the host reports state.
    fn wait_for(run: &Path, state: &str) -> Value {
        let deadline = Instant::now() + Duration::from_secs(10);
        loop {
            let status = ipc::request(run, r#"{"command": "status"}"#)["status"].clone();
            if status["state"] == state {
                return status;
            }
            assert!(Instant::now() < deadline, "the host stayed {status}");
            thread::sleep(Duration::from_millis(50));
        }
    }

    fn read_json(path: &Path) -> Value {
        serde_json::from_slice(&fs::read(path).unwrap()).unwrap()
    }

    #[test]
    fn serves_until_stopped() {
        let dir = TestDir::new();
        let settings = r#"{
            "profile": {
                "configFile": "/config.yaml",
                "paths": {"paths.data_dir": "/data"},
                "credentials": ["API_TOKEN"]
            },
            "desktopUser": {"storeId": "store-1", "userId": "user-1"}
        }"#;
        let run = start_host(&dir.0, SERVING_DAGU, settings);

        let status = wait_for(&run, "running");

        assert_eq!(status["instanceId"], "instance-1");
        let url = status["url"].as_str().unwrap();
        let saved = read_json(&dir.0.join("settings.json"));
        assert_eq!(saved["port"], launch::url_port(url).unwrap());
        assert_eq!(saved["storeKeys"]["/data"], "fingerprint-1");
        assert_eq!(saved["desktopUser"]["userId"], "user-1");
        let launch_id = read_json(&dir.0.join("service-launch.json"))["launchId"].clone();
        let args = fs::read_to_string(dir.0.join("bin").join("args")).unwrap();
        let expected = format!(
            "start-all --lifeline=stdin --launch-id={} --report-pipe=",
            launch_id.as_str().unwrap()
        );
        assert!(args.starts_with(&expected), "{args}");
        // The service listens on loopback whatever the profile's host says.
        assert!(
            args.split_whitespace().any(|arg| arg == "--host=127.0.0.1"),
            "{args}"
        );
        let env = fs::read_to_string(dir.0.join("bin").join("env")).unwrap();
        assert!(
            env.lines()
                .any(|line| line == format!("API_TOKEN={SECRET}"))
        );
        assert!(!env.lines().any(|line| line.starts_with("DAGU_PORT=")));
        // The credential reaches the service only through its environment.
        let saved = fs::read_to_string(dir.0.join("settings.json")).unwrap();
        assert!(!saved.contains(SECRET));
        assert!(!status.to_string().contains(SECRET));

        let restarting = ipc::request(&run, r#"{"command": "restart"}"#);

        assert_eq!(restarting["status"]["state"], "stopping");
        wait_for(&run, "running");
        let saved = read_json(&dir.0.join("settings.json"));
        assert_eq!(saved.get("desiredState"), None);
        let relaunched = read_json(&dir.0.join("service-launch.json"))["launchId"].clone();
        assert_ne!(relaunched, launch_id);

        let stopping = ipc::request(&run, r#"{"command": "stop"}"#);

        assert_eq!(stopping["status"]["state"], "stopping");
        wait_for(&run, "stopped");
        assert_eq!(
            read_json(&dir.0.join("settings.json"))["desiredState"],
            "stopped"
        );
    }

    // At boot the keychain is locked: the service starts without the
    // credential, and restarts with it once the keychain opens.
    #[test]
    fn restarts_once_the_keychain_opens() {
        let dir = TestDir::new();
        let keychain = Locked::default();
        let settings = r#"{"profile": {"credentials": ["API_TOKEN"]}}"#;
        let run = start_host_with(&dir.0, SERVING_DAGU, settings, Box::new(keychain.clone()));
        let env = || fs::read_to_string(dir.0.join("bin").join("env")).unwrap();
        let launch_id = || read_json(&dir.0.join("service-launch.json"))["launchId"].clone();

        wait_for(&run, "running");

        assert!(!env().contains(SECRET));
        let locked_launch = launch_id();
        keychain.open.store(true, Ordering::SeqCst);
        (keychain.changed.lock().unwrap().as_ref().unwrap())(&keychain);
        let deadline = Instant::now() + Duration::from_secs(10);
        while launch_id() == locked_launch {
            assert!(Instant::now() < deadline, "the host did not restart");
            thread::sleep(Duration::from_millis(50));
        }
        wait_for(&run, "running");
        assert!(
            env()
                .lines()
                .any(|line| line == format!("API_TOKEN={SECRET}"))
        );
    }

    // Dagu fails without a credential that it needs, such as the store key,
    // and starts again once the keychain gives it.
    #[test]
    fn starts_after_failing_once_the_keychain_opens() {
        let dir = TestDir::new();
        let keychain = Locked::default();
        let settings = r#"{"profile": {"credentials": ["API_TOKEN"]}}"#;
        let needs_token = SERVING_DAGU.replacen('\n', "\n[ -n \"$API_TOKEN\" ] || exit 1\n", 1);
        let run = start_host_with(&dir.0, &needs_token, settings, Box::new(keychain.clone()));

        wait_for(&run, "failed");
        keychain.open.store(true, Ordering::SeqCst);
        (keychain.changed.lock().unwrap().as_ref().unwrap())(&keychain);

        wait_for(&run, "running");
    }

    #[test]
    fn fails_after_three_exits_in_a_minute() {
        let dir = TestDir::new();
        let run = start_host(&dir.0, FAILING_DAGU, "{}");

        let status = wait_for(&run, "failed");

        assert_eq!(status["message"], "Dagu exited (exit status: 1)");
        let starts = fs::read_to_string(dir.0.join("bin").join("starts")).unwrap();
        assert_eq!(starts.lines().count(), 3);
        let started = ipc::request(&run, r#"{"command": "start"}"#);
        assert_eq!(started["status"]["state"], "starting");
    }

    #[test]
    fn fails_with_the_reason_that_dagu_reports() {
        let dir = TestDir::new();
        let run = start_host(&dir.0, REFUSING_DAGU, "{}");

        let status = wait_for(&run, "failed");

        assert_eq!(
            status["message"],
            "The data went back.\nRun: dagu migrate redo"
        );
    }

    /// Leaves in the Desktop folder dir the records of an earlier host whose
    /// service runs for seconds, and returns the launch record of that
    /// service and the thread that reaps it: once reaped, it no longer runs.
    fn earlier_service(
        dir: &Path,
        seconds: u32,
    ) -> (PathBuf, thread::JoinHandle<io::Result<ExitStatus>>) {
        let mut earlier = std::process::Command::new("sleep")
            .arg(seconds.to_string())
            .spawn()
            .unwrap();
        os::create_private_dir(&dir.join("run")).unwrap();
        let record = dir.join("run").join("0123456789abcdef.earlier.launch.json");
        let service_record = format!(r#"{{"launchId": "earlier", "pid": {}}}"#, earlier.id());
        fs::write(&record, service_record).unwrap();
        let host_record = r#"{"launchId": "earlier"}"#;
        fs::write(dir.join("service-launch.json"), host_record).unwrap();
        (record, thread::spawn(move || earlier.wait()))
    }

    #[test]
    fn waits_for_the_service_of_an_earlier_host() {
        let dir = TestDir::new();
        let (record, reaper) = earlier_service(&dir.0, 1);

        let run = start_host(&dir.0, SERVING_DAGU, "{}");

        wait_for(&run, "running");
        assert!(reaper.is_finished(), "the host did not wait");
        assert!(!record.exists());
    }

    // The service of an earlier host that stops more slowly than the host
    // waits keeps the profile lock, so Dagu exits: the host waits for that
    // service again rather than count failures, and starts Dagu once it
    // stops, which the removal of its launch record stands for.
    #[test]
    fn waits_again_for_a_slow_service_of_an_earlier_host() {
        let dir = TestDir::new();
        let (record, _reaper) = earlier_service(&dir.0, 10);
        let starts = dir.0.join("bin").join("starts");
        let locked = format!(
            "\necho start >> '{}'\n[ -e '{}' ] && exit 1\n",
            starts.display(),
            record.display()
        );
        let dagu = SERVING_DAGU.replacen('\n', &locked, 1);
        let run = start_host_waiting(&dir.0, &dagu, "{}", Box::new(Secret), Duration::ZERO);
        let count = || fs::read_to_string(&starts).map_or(0, |starts| starts.lines().count());
        let deadline = Instant::now() + Duration::from_secs(10);
        while count() == 0 {
            assert!(Instant::now() < deadline, "Dagu did not start");
            thread::sleep(Duration::from_millis(50));
        }

        // Restarts after 1 s and 2 s would have made three exits by now.
        thread::sleep(RESTART_DELAY * 4);

        assert_eq!(count(), 1);
        let status = ipc::request(&run, r#"{"command": "status"}"#)["status"].clone();
        assert_eq!(status["state"], "starting");
        fs::remove_file(&record).unwrap();
        wait_for(&run, "running");
    }
}
