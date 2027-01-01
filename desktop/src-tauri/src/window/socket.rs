// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Finds the server of the desktop profile on the local socket, and checks
//! each connection before the window sends anything else on it (Spec 110,
//! Peer Checks).

use std::fs;
use std::io::{self, BufRead, BufReader};
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use percent_encoding::{NON_ALPHANUMERIC, utf8_percent_encode};
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};

use super::http;
use super::os::{self, Socket};
use super::streams::{EventParser, StreamEvent};
use crate::i18n::{t, tf};
use crate::service::State;

/// How long connecting and checking a connection may take.
const CHECK_TIMEOUT: Duration = Duration::from_secs(10);
/// The longest health reply that the check reads.
const MAX_HEALTH_SIZE: u64 = 64 << 10;
/// The longest error reply that the app reads for its own requests.
pub(super) const MAX_ERROR_SIZE: u64 = 64 << 10;
/// The most bytes that the run activity takes, which lists a few hundred
/// runs at most, or the list of namespaces.
const MAX_ACTIVITY_SIZE: u64 = 1 << 20;
/// A profile ID is the hexadecimal SHA-256 of the profile.
const PROFILE_ID_LENGTH: usize = 64;
/// The profile key, which names the socket, is the start of the profile ID.
const PROFILE_KEY_LENGTH: usize = 16;
/// The folder of the private discovery records in the runtime folder.
const RECORDS_FOLDER: &str = "web-servers";
const NOT_RUNNING: &str = "Dagu is not running.";
/// The route of the user that a request acts as.
const CURRENT_USER: &str = "auth/me";
/// The health status of a server that waits to migrate its state.
const MIGRATING: &str = "migrating";
/// Why the window cannot use a server that waits to migrate its state.
const UPDATING: &str = "Dagu is updating its data.";
/// The route by which the user asks a server that waits to migrate its
/// state to stop the runs that it waits for.
const STOP_MIGRATION_RUNS: &str = "desktop/migration/stop-runs";
/// The route of API keys in the REST API, which MCP setup uses.
const API_KEYS: &str = "api-keys";
/// The route of the scheduler pause, which holds back the schedules of
/// every DAG.
const SCHEDULER_PAUSE: &str = "services/scheduler/pause";
/// Why the app paused the scheduler, which the web UI shows.
const PAUSE_REASON: &str = "Paused from Dagu Desktop";
/// The route of the run activity of the last 24 hours without the runs of
/// service DAGs, as the web UI reads it.
const RUN_ACTIVITY: &str = "dag-run-activity?excludeServiceDAGRuns=true&hours=24";
/// The route of the namespaces that the caller can see.
const NAMESPACES: &str = "namespaces";
/// The route of the server's event stream, which carries the topics that
/// a request names.
const EVENT_STREAM: &str = "events/stream";
/// The first event of the stream, which says which topics it subscribed.
const STREAM_CONTROL: &str = "control";
/// The event of the stream that carries a payload of a topic.
const TOPIC_MESSAGE: &str = "message";
/// The event of the stream that ends a topic that the server closed.
const TOPIC_ERROR: &str = "topic_error";
/// How long the event stream may stay silent. The server sends a heartbeat
/// every 10 seconds.
const STREAM_TIMEOUT: Duration = Duration::from_secs(35);

/// Why the window cannot reach Dagu, in words for the user.
#[derive(Debug)]
pub(crate) struct Unavailable(pub(crate) String);

/// A checked connection to the server.
pub(super) struct Connection {
    pub(super) socket: Socket,
    /// The path of the server's REST API.
    pub(super) api_path: String,
    /// The path under which the server serves the UI, empty for the root.
    pub(super) base_path: String,
}

/// Finds and checks the server that serves the local socket of the desktop
/// profile.
pub(crate) struct Locator {
    desktop: PathBuf,
    run: PathBuf,
    /// The ID of the desktop profile, or why there is none.
    profile: Mutex<Result<String, String>>,
    /// The server that the latest check accepted.
    server: Mutex<Option<Server>>,
    /// Whether the window shows the splash in place of the server's pages.
    holds_pages: AtomicBool,
}

/// A server that a private discovery record of the profile names, whose
/// process runs.
pub(crate) struct Listed {
    /// The record, which the server removes when it exits.
    pub(crate) path: PathBuf,
    pub(crate) pid: u32,
    /// The address a browser opens, or None without a TCP listener.
    pub(crate) url: Option<String>,
    pub(crate) local_socket: bool,
}

/// The routes that set the desktop user (Spec 110, Setup and Bind).
#[derive(Clone, Copy, Debug)]
pub(crate) enum DesktopRoute {
    /// Creates the first administrator and binds it.
    Setup,
    /// Binds an enabled administrator by its password.
    Bind,
}

/// The administrators that a bind accepts.
#[derive(Deserialize)]
struct Administrators {
    usernames: Vec<String>,
}

/// The desktop user that a setup or bind bound.
#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Binding {
    pub(crate) store_id: String,
    pub(crate) user_id: String,
    pub(crate) username: String,
}

/// Why the server did not bind the desktop user: the status of its answer,
/// 0 when it gave none, and why.
#[derive(Debug)]
pub(crate) struct Refusal {
    pub(crate) status: u16,
    pub(crate) message: String,
}

/// A server that a private discovery record names.
#[derive(Clone)]
struct Server {
    instance_id: String,
    api_path: String,
    base_path: String,
    /// The address a browser opens, or None without a TCP listener.
    url: Option<String>,
    /// The address of the coordinator that the server runs, if any.
    coordinator: Option<String>,
}

/// What a server that a check accepted reports of itself.
#[derive(Clone, Debug, Default)]
pub(crate) struct Report {
    pub(crate) health: Health,
    /// The address a browser opens, or None without a TCP listener.
    pub(crate) url: Option<String>,
    /// The address of the coordinator that the server runs, if any.
    pub(crate) coordinator: Option<String>,
    /// Why the socket does not accept the desktop user, or None when it
    /// does or the server migrates, which answers only health.
    pub(crate) refused: Option<String>,
}

/// The members of the settings file that the window reads.
#[derive(Deserialize)]
struct Settings {
    profile: Option<SettingsProfile>,
}

#[derive(Deserialize)]
struct SettingsProfile {
    /// The profile ID that `dagu desktop report` printed for the profile.
    id: Option<String>,
}

/// A private discovery record (Spec 110, Discovery Records).
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Record {
    instance_id: String,
    profile_id: String,
    #[serde(default)]
    pid: u32,
    api_path: String,
    #[serde(default)]
    base_path: String,
    #[serde(default)]
    local_socket: bool,
    url: Option<String>,
    coordinator: Option<String>,
}

/// The fields of the health reply that the check and the tray read
/// (Spec 110, Health and Migration Wait).
#[derive(Clone, Debug, Default, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Health {
    instance_id: Option<String>,
    profile_id: Option<String>,
    /// `migrating` while a migration waits.
    status: Option<String>,
    /// `starting`, `standby`, or `active`, when the server runs a scheduler.
    pub(crate) scheduler: Option<String>,
    /// While `standby`, the host of the active scheduler, when known.
    pub(crate) active_scheduler: Option<String>,
    /// `open` or `closed`, in the desktop service.
    pub(crate) admission: Option<String>,
    pub(crate) admission_reason: Option<String>,
    pub(crate) migration: Option<Migration>,
}

impl Health {
    /// Reports whether the server waits to migrate its state, and answers
    /// only health until it has.
    pub(crate) fn migrating(&self) -> bool {
        self.status.as_deref() == Some(MIGRATING)
    }
}

/// The migration that a server waits to run, as the start page shows it.
#[derive(Clone, Debug, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Migration {
    /// Such as `waiting-for-runs`, or `moving`.
    #[serde(default)]
    phase: String,
    /// The running runs or v2 processes that the migration waits for.
    #[serde(default)]
    pub(crate) waiting_for: Vec<String>,
    /// How many of total moves are made.
    #[serde(default)]
    moved: u64,
    #[serde(default)]
    total: u64,
}

/// The scheduler pause state that the server reports.
#[derive(Deserialize)]
struct SchedulerPause {
    paused: bool,
}

/// The user that a request acts as, which the server reports.
#[derive(Deserialize)]
struct CurrentUser {
    user: User,
}

#[derive(Deserialize)]
struct User {
    username: String,
}

/// The error reply of the REST API, and the data of a topic error of the
/// event stream.
#[derive(Deserialize)]
struct ApiError {
    message: String,
}

/// The control event of the event stream: the topics it subscribed, as
/// the server names them, and why it refused the others.
#[derive(Deserialize)]
struct StreamControl {
    #[serde(default)]
    subscribed: Vec<String>,
    #[serde(default)]
    errors: Vec<ApiError>,
}

/// A message of the event stream: a payload of one of its topics.
#[derive(Deserialize)]
struct TopicMessage<T> {
    topic: String,
    payload: T,
}

/// The API keys that the server lists.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ApiKeys {
    api_keys: Vec<ListedKey>,
}

#[derive(Deserialize)]
struct ListedKey {
    id: String,
    name: String,
}

/// An API key that the server created. It has no Debug, which would show
/// the key.
#[derive(Deserialize)]
struct CreatedKey {
    key: String,
}

impl Locator {
    /// Returns a locator for the profile that the settings file of the
    /// user's Desktop folder records. It reads the file once.
    pub(crate) fn open() -> Self {
        match crate::service::desktop_folder() {
            Ok(desktop) => Self::new(desktop),
            Err(err) => Self {
                desktop: PathBuf::new(),
                run: PathBuf::new(),
                profile: Mutex::new(Err(tf("error.desktopFolder", &[("err", &err)]))),
                server: Mutex::default(),
                holds_pages: AtomicBool::default(),
            },
        }
    }

    fn new(desktop: PathBuf) -> Self {
        let profile = read_profile(&crate::service::settings_file(&desktop));
        Self {
            run: desktop.join("run"),
            desktop,
            profile: Mutex::new(profile),
            server: Mutex::default(),
            holds_pages: AtomicBool::default(),
        }
    }

    /// Keeps the window on the splash until release_pages, as while the
    /// server that answers is about to be replaced. The splash still shows
    /// the migration of a server that migrates.
    pub(crate) fn hold_pages(&self) {
        self.holds_pages.store(true, Ordering::Relaxed);
    }

    /// Lets the window load the pages of the server.
    pub(crate) fn release_pages(&self) {
        self.holds_pages.store(false, Ordering::Relaxed);
    }

    pub(super) fn holds_pages(&self) -> bool {
        self.holds_pages.load(Ordering::Relaxed)
    }

    /// Makes id the profile whose server the locator finds, in place of the
    /// one the settings file recorded when the app started.
    pub(crate) fn set_profile(&self, id: &str) {
        *self.profile.lock().unwrap() = Ok(id.to_owned());
        *self.server.lock().unwrap() = None;
    }

    /// Returns the ID of the profile whose server the locator finds, or
    /// None without one.
    pub(crate) fn profile_id(&self) -> Option<String> {
        self.profile.lock().unwrap().clone().ok()
    }

    /// Connects to the server and checks it. It fails while the server
    /// waits to migrate its state.
    pub(super) fn connect(&self) -> Result<Connection, Unavailable> {
        let (socket, server, health) = self.reach()?;
        if health.migrating() {
            return Err(Unavailable(UPDATING.to_owned()));
        }
        Ok(server.connection(socket))
    }

    /// Returns the health of the server of the profile that answers on the
    /// local socket and passes the check, and fails without one.
    pub(crate) fn verify(&self) -> Result<Health, Unavailable> {
        self.reach().map(|(_, _, health)| health)
    }

    /// Returns the servers that the private discovery records of the profile
    /// name, whose processes run, whether or not they serve the local socket.
    pub(crate) fn servers(&self) -> Result<Vec<Listed>, Unavailable> {
        let profile = self.profile()?;
        // The records count only in a private runtime folder.
        os::check_folders(&self.desktop, &self.run)?;
        let records = self.records(&profile).map_err(unreadable_records)?;
        Ok(records
            .into_iter()
            .filter(|(_, record)| crate::service::process_runs(record.pid))
            .map(|(path, record)| Listed {
                path,
                pid: record.pid,
                url: record.url,
                local_socket: record.local_socket,
            })
            .collect())
    }

    fn profile(&self) -> Result<String, Unavailable> {
        self.profile.lock().unwrap().clone().map_err(Unavailable)
    }

    /// Reports whether Dagu Desktop's service is starting Dagu, or stopping
    /// it to start it again, and no attempt failed: a server that does not
    /// answer meanwhile is no failure.
    pub(crate) fn starting(&self) -> bool {
        crate::service::status_in(&self.run).is_ok_and(|status| match status.state {
            State::Starting => status.message.is_none(),
            State::Stopping => true,
            State::Stopped | State::Running | State::Failed => false,
        })
    }

    /// Returns why Dagu Desktop's service last failed to start Dagu, until
    /// it starts Dagu again.
    pub(crate) fn failure(&self) -> Option<String> {
        crate::service::status_in(&self.run).ok()?.message
    }

    /// Checks the server and returns its report, with whether the socket
    /// accepts the desktop user, which the window needs to load the UI (RFC
    /// 033 §Port, discovery and readiness).
    pub(crate) fn report(&self) -> Result<Report, Unavailable> {
        let (socket, server, health) = self.reach()?;
        let refused = if health.migrating() {
            None
        } else {
            let target = format!("{}/{CURRENT_USER}", server.api_path.trim_end_matches('/'));
            call(&socket, "GET", &target, &[]).err()
        };
        Ok(Report {
            health,
            url: server.url,
            coordinator: server.coordinator,
            refused,
        })
    }

    /// Asks the server to stop the runs that its migration waits for, as
    /// the user does in the window, over a checked connection. A server
    /// that no longer migrates waits for none.
    pub(super) fn stop_migration_runs(&self) -> Result<(), String> {
        let (socket, server, health) = self.reach().map_err(|err| err.0)?;
        if !health.migrating() {
            return Ok(());
        }
        let target = format!(
            "{}/{STOP_MIGRATION_RUNS}",
            server.api_path.trim_end_matches('/')
        );
        let (status, reply) = exchange(&socket, "POST", &target, &[], true)
            .map_err(|err| tf("socket.noAnswer", &[("err", &err)]))?;
        if status != 204 {
            return Err(api_message(&reply, status));
        }
        Ok(())
    }

    /// Returns the path under which the server that a check accepts serves
    /// the UI, empty for the root.
    pub(super) fn base_path(&self) -> Result<String, Unavailable> {
        self.reach().map(|(_, server, _)| server.base_path)
    }

    /// Returns the address a browser opens, of the server that a check
    /// accepts, or None when no server answers or it has no TCP listener.
    #[cfg(windows)]
    pub(super) fn browser_url(&self) -> Option<String> {
        self.report().ok()?.url
    }

    /// Returns the username of the desktop user, as the server reads it.
    pub(crate) fn desktop_username(&self) -> Result<String, String> {
        let connection = self.connect().map_err(|err| err.0)?;
        let target = format!(
            "{}/{CURRENT_USER}",
            connection.api_path.trim_end_matches('/')
        );
        let (status, reply) = exchange(&connection.socket, "GET", &target, &[], true)
            .map_err(|err| tf("socket.noAnswer", &[("err", &err)]))?;
        if status != 200 {
            return Err(api_message(&reply, status));
        }
        let current: CurrentUser = serde_json::from_slice(&reply)
            .map_err(|err| tf("socket.badAnswer", &[("err", &err)]))?;
        Ok(current.user.username)
    }

    /// Sets the password of the user user_id to password, as the desktop
    /// user, over a checked connection. Only the app sends this request;
    /// the window refuses it to pages.
    pub(crate) fn reset_password(&self, user_id: &str, password: &str) -> Result<(), String> {
        if !is_route_id(user_id) {
            return Err("The desktop user ID of the settings file is not valid.".to_owned());
        }
        let connection = self.connect().map_err(|err| err.0)?;
        let target = format!(
            "{}/users/{user_id}/reset-password",
            connection.api_path.trim_end_matches('/')
        );
        let body = serde_json::to_vec(&serde_json::json!({ "newPassword": password }))
            .map_err(|err| err.to_string())?;
        call(&connection.socket, "POST", &target, &body)
    }

    /// Reports whether the scheduler is paused, as the desktop user.
    pub(crate) fn scheduler_paused(&self) -> Result<bool, String> {
        let connection = self.connect().map_err(|err| err.0)?;
        let target = format!(
            "{}/{SCHEDULER_PAUSE}",
            connection.api_path.trim_end_matches('/')
        );
        let (status, reply) = exchange(&connection.socket, "GET", &target, &[], true)
            .map_err(|err| tf("socket.noAnswer", &[("err", &err)]))?;
        if status != 200 {
            return Err(api_message(&reply, status));
        }
        let pause: SchedulerPause = serde_json::from_slice(&reply)
            .map_err(|err| tf("socket.badAnswer", &[("err", &err)]))?;
        Ok(pause.paused)
    }

    /// Reads the run activity of the last 24 hours of the namespace as the
    /// desktop user, without the runs of service DAGs.
    pub(crate) fn run_activity<T: DeserializeOwned>(&self, namespace: &str) -> Result<T, String> {
        let namespace = utf8_percent_encode(namespace, NON_ALPHANUMERIC);
        self.read_api(&format!("{RUN_ACTIVITY}&namespace={namespace}"))
    }

    /// Reads the namespaces that the desktop user can see.
    pub(crate) fn namespaces<T: DeserializeOwned>(&self) -> Result<T, String> {
        self.read_api(NAMESPACES)
    }

    /// Reads the route of the REST API as the desktop user.
    fn read_api<T: DeserializeOwned>(&self, route: &str) -> Result<T, String> {
        let connection = self.connect().map_err(|err| err.0)?;
        let target = format!("{}/{route}", connection.api_path.trim_end_matches('/'));
        let (status, reply) = exchange_up_to(
            &connection.socket,
            "GET",
            &target,
            &[],
            true,
            MAX_ACTIVITY_SIZE,
        )
        .map_err(|err| tf("socket.noAnswer", &[("err", &err)]))?;
        if status != 200 {
            return Err(api_message(&reply, status));
        }
        serde_json::from_slice(&reply).map_err(|err| tf("socket.badAnswer", &[("err", &err)]))
    }

    /// Pauses or resumes the scheduler as the desktop user, which needs
    /// admin authority. A pause gives Dagu Desktop as its reason.
    pub(crate) fn set_scheduler_paused(&self, paused: bool) -> Result<(), String> {
        let connection = self.connect().map_err(|err| err.0)?;
        let target = format!(
            "{}/{SCHEDULER_PAUSE}",
            connection.api_path.trim_end_matches('/')
        );
        let body = if paused {
            serde_json::json!({ "paused": true, "reason": PAUSE_REASON })
        } else {
            serde_json::json!({ "paused": false })
        };
        let body = serde_json::to_vec(&body).map_err(|err| err.to_string())?;
        call(&connection.socket, "POST", &target, &body)
    }

    /// Follows topic on the event stream of the server of the profile
    /// `profile` as the desktop user, and gives receive each payload of the
    /// topic until receive returns false. It returns when the stream ends,
    /// as when Dagu stops or restarts, or once the locator finds another
    /// profile, and fails when the server refuses the stream or the topic,
    /// or closes the topic.
    pub(crate) fn follow<T: DeserializeOwned>(
        &self,
        topic: &str,
        profile: &str,
        mut receive: impl FnMut(T) -> bool,
    ) -> Result<(), String> {
        let followed = || self.profile_id().as_deref() == Some(profile);
        if !followed() {
            return Ok(());
        }
        let connection = self.connect().map_err(|err| err.0)?;
        let socket = &connection.socket;
        let target = format!(
            "{}/{EVENT_STREAM}?topic={}&remoteNode=local",
            connection.api_path.trim_end_matches('/'),
            utf8_percent_encode(topic, NON_ALPHANUMERIC)
        );
        let unanswered = |err: io::Error| tf("socket.noAnswer", &[("err", &err)]);
        let badly = |err: serde_json::Error| tf("socket.badAnswer", &[("err", &err)]);
        socket
            .set_read_timeout(Some(STREAM_TIMEOUT))
            .map_err(unanswered)?;
        socket
            .set_write_timeout(Some(CHECK_TIMEOUT))
            .map_err(unanswered)?;
        let accept: &[(&str, &[u8])] = &[("Accept", b"text/event-stream")];
        http::write_request(&mut &*socket, "GET", &target, accept, &[], true)
            .map_err(unanswered)?;
        let mut reader = BufReader::new(socket);
        let head = http::read_head(&mut reader).map_err(unanswered)?;
        let body = http::body(reader, &head, "GET").map_err(unanswered)?;
        if head.status != 200 {
            let reply = http::read_limited(body, MAX_ERROR_SIZE).map_err(unanswered)?;
            return Err(api_message(&reply, head.status));
        }
        let mut parser = EventParser::default();
        // The topic as the server names it, once the stream subscribed it.
        let mut subscribed = None;
        for line in BufReader::new(body).lines() {
            let line = line.map_err(unanswered)?;
            // The heartbeats of an idle server end the stream too.
            if !followed() {
                return Ok(());
            }
            let Some(StreamEvent::Event { name, data, .. }) = parser.line(&line) else {
                continue;
            };
            match name.as_str() {
                STREAM_CONTROL => {
                    let control: StreamControl = serde_json::from_str(&data).map_err(badly)?;
                    if let Some(error) = control.errors.into_iter().next() {
                        return Err(error.message);
                    }
                    // The stream asked for the topic alone.
                    subscribed = control.subscribed.into_iter().next();
                    if subscribed.is_none() {
                        return Err(format!("Dagu did not subscribe to {topic}"));
                    }
                }
                TOPIC_MESSAGE => {
                    let message: TopicMessage<T> = serde_json::from_str(&data).map_err(badly)?;
                    if subscribed.as_ref() == Some(&message.topic) && !receive(message.payload) {
                        return Ok(());
                    }
                }
                TOPIC_ERROR => {
                    let error: ApiError = serde_json::from_str(&data).map_err(badly)?;
                    return Err(error.message);
                }
                // The heartbeats.
                _ => {}
            }
        }
        Ok(())
    }

    /// Creates an API key named name for the MCP surface with role, as the
    /// desktop user, and returns its secret. It first deletes the keys of
    /// that name, which earlier setups of the client made, and of the names
    /// retired. Only the app sends these requests; the window refuses them
    /// to pages.
    pub(crate) fn create_mcp_key(
        &self,
        name: &str,
        role: &str,
        retired: &[&str],
    ) -> Result<String, String> {
        let send = |method: &str, route: &str, body: &[u8]| -> Result<(u16, Vec<u8>), String> {
            let connection = self.connect().map_err(|err| err.0)?;
            let target = format!("{}/{route}", connection.api_path.trim_end_matches('/'));
            exchange(&connection.socket, method, &target, body, true)
                .map_err(|err| tf("socket.noAnswer", &[("err", &err)]))
        };
        let badly = |err: serde_json::Error| tf("socket.badAnswer", &[("err", &err)]);
        let (status, reply) = send("GET", API_KEYS, &[])?;
        if status != 200 {
            return Err(api_message(&reply, status));
        }
        let keys: ApiKeys = serde_json::from_slice(&reply).map_err(badly)?;
        for key in keys
            .api_keys
            .iter()
            .filter(|key| key.name == name || retired.contains(&key.name.as_str()))
        {
            if !is_route_id(&key.id) {
                return Err("Dagu listed an API key with an invalid ID.".to_owned());
            }
            let (status, reply) = send("DELETE", &format!("{API_KEYS}/{}", key.id), &[])?;
            if status != 204 {
                return Err(api_message(&reply, status));
            }
        }
        let body = serde_json::to_vec(&serde_json::json!({
            "name": name,
            "description": "An MCP client that Dagu Desktop set up",
            "role": role,
            "allowedSurfaces": ["mcp"],
            "attributionClass": "service_account",
            "serviceAccountName": name,
        }))
        .map_err(badly)?;
        let (status, reply) = send("POST", API_KEYS, &body)?;
        if status != 201 {
            return Err(api_message(&reply, status));
        }
        let created: CreatedKey = serde_json::from_slice(&reply).map_err(badly)?;
        Ok(created.key)
    }

    /// Sets up or binds the desktop user with username and password, by
    /// route, over a checked connection. Only the app sends these requests;
    /// the window refuses them to pages.
    pub(crate) fn bind_desktop_user(
        &self,
        route: DesktopRoute,
        username: &str,
        password: &str,
    ) -> Result<Binding, Refusal> {
        let unanswered = |message: String| Refusal { status: 0, message };
        let connection = self.connect().map_err(|err| unanswered(err.0))?;
        let route = match route {
            DesktopRoute::Setup => "desktop/setup",
            DesktopRoute::Bind => "desktop/bind",
        };
        let target = format!("{}/{route}", connection.api_path.trim_end_matches('/'));
        let body = serde_json::to_vec(&serde_json::json!({
            "username": username,
            "password": password,
        }))
        .map_err(|err| unanswered(err.to_string()))?;
        let (status, reply) = exchange(&connection.socket, "POST", &target, &body, true)
            .map_err(|err| unanswered(tf("socket.noAnswer", &[("err", &err)])))?;
        if status != 200 {
            return Err(Refusal {
                status,
                message: api_message(&reply, status),
            });
        }
        serde_json::from_slice(&reply)
            .map_err(|err| unanswered(tf("socket.badAnswer", &[("err", &err)])))
    }

    /// Returns the usernames of the administrators that a bind accepts, or
    /// why the server does not name them, as a server of an earlier version
    /// does not.
    pub(crate) fn desktop_administrators(&self) -> Result<Vec<String>, String> {
        let connection = self.connect().map_err(|err| err.0)?;
        let target = format!(
            "{}/desktop/administrators",
            connection.api_path.trim_end_matches('/')
        );
        let (status, reply) = exchange(&connection.socket, "GET", &target, &[], true)
            .map_err(|err| tf("socket.noAnswer", &[("err", &err)]))?;
        if status != 200 {
            return Err(api_message(&reply, status));
        }
        serde_json::from_slice::<Administrators>(&reply)
            .map(|administrators| administrators.usernames)
            .map_err(|err| tf("socket.badAnswer", &[("err", &err)]))
    }

    /// Returns a checked connection to the server, with the server and its
    /// health. It tries the server it found before first, and reads the
    /// discovery records again when that one no longer answers. A server
    /// that waits to migrate is not kept: its record names no coordinator,
    /// and the record it writes once migrated may.
    fn reach(&self) -> Result<(Socket, Server, Health), Unavailable> {
        let profile = self.profile()?;
        let known = self.server.lock().unwrap().clone();
        if let Some(server) = known
            && let Ok((socket, health)) = self.dial(&profile, &server)
        {
            return Ok((socket, server, health));
        }
        let (socket, server, health) = self.locate(&profile)?;
        if !health.migrating() {
            *self.server.lock().unwrap() = Some(server.clone());
        }
        Ok((socket, server, health))
    }

    /// Returns a checked connection to the server that a discovery record of
    /// profile names, with that server and its health.
    fn locate(&self, profile: &str) -> Result<(Socket, Server, Health), Unavailable> {
        // The records count only in a private runtime folder.
        os::check_folders(&self.desktop, &self.run)?;
        let records = self.records(profile).map_err(unreadable_records)?;
        let mut last = Unavailable(NOT_RUNNING.to_owned());
        for (_, record) in records {
            if !record.local_socket {
                continue;
            }
            let server = Server {
                instance_id: record.instance_id,
                api_path: record.api_path,
                base_path: record.base_path,
                url: record.url,
                coordinator: record.coordinator,
            };
            match self.dial(profile, &server) {
                Ok((socket, health)) => return Ok((socket, server, health)),
                Err(err) => last = err,
            }
        }
        Err(last)
    }

    /// Returns the private discovery records of profile, with their paths.
    /// Records that cannot be read are left out, as their server may be
    /// removing them.
    fn records(&self, profile: &str) -> io::Result<Vec<(PathBuf, Record)>> {
        let entries = match fs::read_dir(self.run.join(RECORDS_FOLDER)) {
            Ok(entries) => entries,
            Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(Vec::new()),
            Err(err) => return Err(err),
        };
        let mut records = Vec::new();
        for entry in entries {
            let entry = entry?;
            // Only a regular file is read: a pipe would block the read.
            if !entry.file_type()?.is_file()
                || entry.path().extension().is_none_or(|ext| ext != "json")
            {
                continue;
            }
            let Ok(data) = fs::read(entry.path()) else {
                continue;
            };
            if let Ok(record) = serde_json::from_slice::<Record>(&data)
                && record.profile_id == profile
            {
                records.push((entry.path(), record));
            }
        }
        Ok(records)
    }

    /// Connects to the local socket of profile and checks that server
    /// answers on it, with the health it reports.
    fn dial(&self, profile: &str, server: &Server) -> Result<(Socket, Health), Unavailable> {
        let path = self
            .run
            .join(format!("{}.sock", &profile[..PROFILE_KEY_LENGTH]));
        os::check_folders(&self.desktop, &self.run)?;
        let socket = os::connect(&path)?;
        Ok(check(socket, profile, server, &path)?)
    }
}

fn unreadable_records(err: io::Error) -> Unavailable {
    Unavailable(format!(
        "Cannot read the Dagu Desktop runtime folder: {err}"
    ))
}

impl From<io::Error> for Unavailable {
    fn from(err: io::Error) -> Self {
        match err.kind() {
            io::ErrorKind::NotFound | io::ErrorKind::ConnectionRefused => {
                Self(NOT_RUNNING.to_owned())
            }
            _ => Self(err.to_string()),
        }
    }
}

impl Server {
    fn connection(&self, socket: Socket) -> Connection {
        Connection {
            socket,
            api_path: self.api_path.clone(),
            base_path: self.base_path.clone(),
        }
    }
}

/// Reads the health endpoint of server on socket, the connection to the
/// local socket at path, without a credential. It fails unless the server
/// serves profile and is the instance of server, and leaves the connection
/// ready for the next request.
fn check(
    socket: Socket,
    profile: &str,
    server: &Server,
    path: &Path,
) -> io::Result<(Socket, Health)> {
    socket.set_read_timeout(Some(CHECK_TIMEOUT))?;
    socket.set_write_timeout(Some(CHECK_TIMEOUT))?;
    let target = format!("{}/health", server.api_path.trim_end_matches('/'));
    http::write_request(&mut &socket, "GET", &target, &[], &[], false)?;
    let mut reader = BufReader::new(&socket);
    let head = http::read_head(&mut reader)?;
    let body = http::read_limited(http::body(&mut reader, &head, "GET")?, MAX_HEALTH_SIZE)?;
    // The next response would start with whatever the reader holds beyond
    // this one.
    if !reader.buffer().is_empty() {
        return Err(io::Error::other(
            "the server sent more than the health reply",
        ));
    }
    drop(reader);
    if head.status != 200 {
        return Err(io::Error::other(format!(
            "The server of {} answered the health check with {}",
            path.display(),
            head.status
        )));
    }
    let health: Health = serde_json::from_slice(&body).map_err(io::Error::other)?;
    if health.profile_id.as_deref() != Some(profile) {
        return Err(io::Error::new(
            io::ErrorKind::PermissionDenied,
            format!(
                "The local socket {} belongs to another profile",
                path.display()
            ),
        ));
    }
    if health.instance_id.as_deref() != Some(server.instance_id.as_str()) {
        return Err(io::Error::other("Dagu is starting."));
    }
    socket.set_read_timeout(None)?;
    socket.set_write_timeout(None)?;
    Ok((socket, health))
}

/// Sends method for target on socket, with body as JSON unless it is empty,
/// and returns Ok when the server answers 200, else the server's message.
fn call(socket: &Socket, method: &str, target: &str, body: &[u8]) -> Result<(), String> {
    let (status, reply) = exchange(socket, method, target, body, false)
        .map_err(|err| tf("socket.noAnswer", &[("err", &err)]))?;
    if status == 200 {
        return Ok(());
    }
    Err(api_message(&reply, status))
}

/// Reports whether id can name a resource in a route.
fn is_route_id(id: &str) -> bool {
    !id.is_empty()
        && id
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
}

/// Returns the message of reply, an error reply of the REST API with
/// status.
pub(super) fn api_message(reply: &[u8], status: u16) -> String {
    serde_json::from_slice::<ApiError>(reply)
        .map(|err| err.message)
        .unwrap_or_else(|_| tf("socket.answered", &[("status", &status)]))
}

/// Sends a request on socket, and returns the status of the reply, with
/// its body unless the status is 200 and ok_body is false.
fn exchange(
    socket: &Socket,
    method: &str,
    target: &str,
    body: &[u8],
    ok_body: bool,
) -> io::Result<(u16, Vec<u8>)> {
    exchange_up_to(socket, method, target, body, ok_body, MAX_ERROR_SIZE)
}

/// Is exchange for a reply of at most limit bytes.
fn exchange_up_to(
    socket: &Socket,
    method: &str,
    target: &str,
    body: &[u8],
    ok_body: bool,
    limit: u64,
) -> io::Result<(u16, Vec<u8>)> {
    socket.set_read_timeout(Some(CHECK_TIMEOUT))?;
    socket.set_write_timeout(Some(CHECK_TIMEOUT))?;
    let json: &[(&str, &[u8])] = &[("Content-Type", b"application/json")];
    let headers: &[(&str, &[u8])] = if body.is_empty() { &[] } else { json };
    http::write_request(&mut &*socket, method, target, headers, body, true)?;
    let mut reader = BufReader::new(socket);
    let head = http::read_head(&mut reader)?;
    if head.status == 200 && !ok_body {
        return Ok((head.status, Vec::new()));
    }
    let reply = http::read_limited(http::body(reader, &head, method)?, limit)?;
    Ok((head.status, reply))
}

/// Reads the ID of the desktop profile from the settings file at path, or
/// returns why the window has none.
fn read_profile(path: &Path) -> Result<String, String> {
    let unreadable = |err: &dyn std::fmt::Display| {
        format!(
            "Cannot read Dagu Desktop settings {}: {err}",
            path.display()
        )
    };
    let no_profile = || t("socket.noProfile").to_owned();
    let data = match fs::read(path) {
        Ok(data) => data,
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Err(no_profile()),
        Err(err) => return Err(unreadable(&err)),
    };
    let settings: Settings = serde_json::from_slice(&data).map_err(|err| unreadable(&err))?;
    let id = settings
        .profile
        .and_then(|profile| profile.id)
        .ok_or_else(no_profile)?;
    if id.len() != PROFILE_ID_LENGTH || !id.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
    {
        return Err(unreadable(&"profile.id is not a profile ID"));
    }
    Ok(id)
}

#[cfg(test)]
#[cfg_attr(windows, allow(dead_code))]
pub(crate) mod testing {
    use std::io::{BufRead, BufReader, Read, Write};
    #[cfg(unix)]
    use std::os::unix::net::{UnixListener, UnixStream};
    use std::path::PathBuf;
    use std::sync::mpsc::{self, Receiver};
    use std::thread;

    #[cfg(windows)]
    use uds_windows::{UnixListener, UnixStream};

    use super::Locator;
    use crate::service::testing::TestDir;

    pub(crate) const PROFILE: &str =
        "3c9e000000000000000000000000000000000000000000000000000000000a41";
    pub(crate) const INSTANCE: &str = "4b3f6f8e-2d1c-4a9e-9f0e-6c5d4b3a2f10";
    /// The runs that the migration of a migrating server waits for.
    pub(crate) const WAITING_FOR: [&str; 2] = ["etl:0193f1c2", "nightly:0193f1c9"];

    /// A request that the fake server received.
    #[derive(Debug)]
    pub(crate) struct Received {
        pub(crate) head: String,
        pub(crate) body: Vec<u8>,
    }

    /// A Desktop folder with the desktop profile, its private discovery
    /// record, and a server on its local socket that answers health as
    /// profile and every other request with respond.
    pub(crate) struct Desktop {
        pub(crate) dir: TestDir,
        pub(crate) received: Receiver<Received>,
    }

    impl Desktop {
        pub(crate) fn new(profile: &'static str, respond: fn(&Received) -> Vec<u8>) -> Self {
            Self::with_base_path("", profile, respond)
        }

        /// Returns a Desktop folder whose server serves the UI under
        /// base_path.
        pub(crate) fn with_base_path(
            base_path: &'static str,
            profile: &'static str,
            respond: fn(&Received) -> Vec<u8>,
        ) -> Self {
            Self::start(base_path, profile, "healthy", respond)
        }

        /// Returns a Desktop folder whose server waits to migrate its
        /// state until the runs of WAITING_FOR end.
        pub(crate) fn migrating(respond: fn(&Received) -> Vec<u8>) -> Self {
            Self::start("", PROFILE, super::MIGRATING, respond)
        }

        /// Returns a Desktop folder whose server reports status on health.
        fn start(
            base_path: &'static str,
            profile: &'static str,
            status: &'static str,
            respond: fn(&Received) -> Vec<u8>,
        ) -> Self {
            let dir = TestDir::new();
            let settings = format!(r#"{{"profile": {{"id": "{PROFILE}"}}}}"#);
            std::fs::write(dir.0.join("settings.json"), settings).unwrap();
            let run = dir.0.join("run");
            crate::service::create_private_dir(&run.join("web-servers")).unwrap();
            let record = format!(
                r#"{{"instanceId": "{INSTANCE}", "profileId": "{PROFILE}", "basePath": "{base_path}", "apiPath": "{base_path}/api/v1", "localSocket": true, "url": "http://127.0.0.1:8080", "coordinator": "127.0.0.1:50055"}}"#
            );
            std::fs::write(
                run.join("web-servers").join(format!("{INSTANCE}.json")),
                record,
            )
            .unwrap();
            let listener =
                UnixListener::bind(run.join(format!("{}.sock", &PROFILE[..16]))).unwrap();
            let (sender, received) = mpsc::channel();
            thread::spawn(move || {
                for connection in listener.incoming() {
                    let sender = sender.clone();
                    let health = format!("GET {base_path}/api/v1/health ");
                    thread::spawn(move || {
                        serve(
                            connection.unwrap(),
                            &health,
                            profile,
                            status,
                            respond,
                            &sender,
                        );
                    });
                }
            });
            Self { dir, received }
        }

        pub(crate) fn locator(&self) -> Locator {
            Locator::new(self.dir.0.clone())
        }

        pub(crate) fn run(&self) -> PathBuf {
            self.dir.0.join("run")
        }
    }

    fn serve(
        connection: UnixStream,
        health: &str,
        profile: &str,
        status: &str,
        respond: fn(&Received) -> Vec<u8>,
        sender: &mpsc::Sender<Received>,
    ) {
        let mut writer = connection.try_clone().unwrap();
        let mut reader = BufReader::new(connection);
        loop {
            let mut head = String::new();
            loop {
                let mut line = String::new();
                if reader.read_line(&mut line).unwrap_or(0) == 0 {
                    return;
                }
                head.push_str(&line);
                if line == "\r\n" {
                    break;
                }
            }
            let length = head
                .lines()
                .find_map(|line| line.strip_prefix("Content-Length: "))
                .map_or(0, |length| length.parse().unwrap());
            let mut body = vec![0; length];
            reader.read_exact(&mut body).unwrap();
            let request = Received { head, body };
            if request.head.starts_with(health) {
                let migration = if status == super::MIGRATING {
                    format!(
                        r#", "migration": {{"phase": "waiting-for-runs", "waitingFor": {:?}, "moved": 0, "total": 0}}"#,
                        WAITING_FOR
                    )
                } else {
                    String::new()
                };
                let health = format!(
                    r#"{{"status": "{status}", "instanceId": "{INSTANCE}", "profileId": "{profile}", "scheduler": "active"{migration}}}"#
                );
                let reply = format!(
                    "HTTP/1.1 200 OK\r\nContent-Length: {}\r\n\r\n{health}",
                    health.len()
                );
                writer.write_all(reply.as_bytes()).unwrap();
                continue;
            }
            let reply = respond(&request);
            sender.send(request).unwrap();
            let _ = writer.write_all(&reply);
            return;
        }
    }
}

#[cfg(all(test, unix))]
mod tests {
    use std::os::unix::fs::PermissionsExt;

    use super::testing::{Desktop, PROFILE};
    use super::*;

    fn no_reply(_: &testing::Received) -> Vec<u8> {
        Vec::new()
    }

    fn ok(_: &testing::Received) -> Vec<u8> {
        b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}".to_vec()
    }

    #[test]
    fn connect_checks_the_server() {
        let desktop = Desktop::new(PROFILE, ok);
        let connection = desktop.locator().connect().unwrap();
        assert_eq!(connection.api_path, "/api/v1");
        let report = desktop.locator().report().unwrap();
        assert_eq!(report.url.as_deref(), Some("http://127.0.0.1:8080"));
        assert_eq!(report.coordinator.as_deref(), Some("127.0.0.1:50055"));
        assert_eq!(report.health.scheduler.as_deref(), Some("active"));
        assert_eq!(report.refused, None);
        let request = desktop.received.recv().unwrap();
        assert!(
            request.head.starts_with("GET /api/v1/auth/me "),
            "{}",
            request.head
        );

        let other = Desktop::new(
            "0000000000000000000000000000000000000000000000000000000000000000",
            no_reply,
        );
        let err = other.locator().connect().err().unwrap();
        assert!(err.0.contains("belongs to another profile"), "{}", err.0);

        let shared = Desktop::new(PROFILE, no_reply);
        fs::set_permissions(shared.run(), fs::Permissions::from_mode(0o755)).unwrap();
        let err = shared.locator().connect().err().unwrap();
        assert!(err.0.contains("must be private"), "{}", err.0);
    }

    // The startup decision reads every record of the profile whose process
    // runs, with or without the local socket.
    #[test]
    fn servers_lists_running_servers() {
        let desktop = Desktop::new(PROFILE, no_reply);
        // The fixture's record names no process, so this one alone runs.
        let record = desktop.run().join(RECORDS_FOLDER).join("browser.json");
        let browser = format!(
            r#"{{"instanceId": "b", "profileId": "{PROFILE}", "pid": {}, "apiPath": "/api/v1", "url": "http://127.0.0.1:8090"}}"#,
            std::process::id()
        );
        fs::write(&record, browser).unwrap();
        let locator = desktop.locator();

        let servers = locator.servers().unwrap();

        assert_eq!(servers.len(), 1);
        assert_eq!(servers[0].path, record);
        assert_eq!(servers[0].url.as_deref(), Some("http://127.0.0.1:8090"));
        assert!(!servers[0].local_socket);
        locator.set_profile(&"0".repeat(PROFILE_ID_LENGTH));
        assert!(locator.servers().unwrap().is_empty());
        assert!(locator.verify().is_err());
    }

    // A service that waits to migrate is the server of the profile, which
    // the startup decision opens, but the window cannot use it until it has
    // migrated.
    #[test]
    fn connect_waits_for_a_migration() {
        let desktop = Desktop::migrating(ok);
        let locator = desktop.locator();

        assert!(locator.verify().unwrap().migrating());
        assert_eq!(locator.connect().err().unwrap().0, UPDATING);
    }

    fn topic_stream(_: &testing::Received) -> Vec<u8> {
        b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n\
        event: control\ndata: {\"sessionID\": \"s\", \"subscribed\": [\"t:1\"]}\n\n\
        : heartbeat\n\n\
        id: 1\nevent: message\ndata: {\"topic\": \"other:1\", \"payload\": 0}\n\n\
        id: 2\nevent: message\ndata: {\"topic\": \"t:1\", \"payload\": 1}\n\n\
        id: 3\nevent: message\ndata: {\"topic\": \"t:1\", \"payload\": 2}\n\n\
        event: topic_error\ndata: {\"topic\": \"t:1\", \"code\": \"forbidden\", \"message\": \"No access\"}\n\n"
            .to_vec()
    }

    fn refused_topic(_: &testing::Received) -> Vec<u8> {
        b"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n\
        event: control\ndata: {\"sessionID\": \"s\", \"subscribed\": [], \"errors\": [{\"topic\": \"t:1\", \"code\": \"invalid_namespace\", \"message\": \"Namespaces are unavailable\"}]}\n\n\
        : heartbeat\n\n"
            .to_vec()
    }

    #[test]
    fn follow_reads_the_payloads_of_a_topic() {
        let desktop = Desktop::new(PROFILE, topic_stream);
        let locator = desktop.locator();
        let mut payloads = Vec::new();

        let err = locator
            .follow("t:1", PROFILE, |payload: u32| {
                payloads.push(payload);
                true
            })
            .unwrap_err();

        assert_eq!(payloads, [1, 2]);
        assert_eq!(err, "No access");
        let request = desktop.received.recv().unwrap();
        assert!(
            request
                .head
                .starts_with("GET /api/v1/events/stream?topic=t%3A1&remoteNode=local "),
            "{}",
            request.head
        );
        payloads.clear();
        let stopped = locator.follow("t:1", PROFILE, |payload: u32| {
            payloads.push(payload);
            false
        });
        assert_eq!(stopped, Ok(()));
        assert_eq!(payloads, [1]);

        // The stream of a profile ends once the locator finds another one.
        payloads.clear();
        let other = "0".repeat(PROFILE_ID_LENGTH);
        let switched = locator.follow("t:1", PROFILE, |payload: u32| {
            payloads.push(payload);
            locator.set_profile(&other);
            true
        });
        assert_eq!(switched, Ok(()));
        assert_eq!(payloads, [1]);
        assert_eq!(locator.follow("t:1", PROFILE, |_: u32| true), Ok(()));

        // A stream that refuses the topic fails at once, rather than
        // waiting on its heartbeats.
        let refused = Desktop::new(PROFILE, refused_topic);
        let err = refused
            .locator()
            .follow("t:1", PROFILE, |_: u32| true)
            .unwrap_err();
        assert_eq!(err, "Namespaces are unavailable");
    }

    #[test]
    fn pause_and_resume_scheduled_runs() {
        let desktop = Desktop::new(PROFILE, ok);
        let locator = desktop.locator();
        for paused in [true, false] {
            locator.set_scheduler_paused(paused).unwrap();
            let request = desktop.received.recv().unwrap();
            assert!(
                request
                    .head
                    .starts_with("POST /api/v1/services/scheduler/pause ")
            );
            let body: serde_json::Value = serde_json::from_slice(&request.body).unwrap();
            assert_eq!(body["paused"], paused);
            if paused {
                assert_eq!(body["reason"], "Paused from Dagu Desktop");
            }
        }
    }

    #[test]
    fn reset_password_posts_the_password() {
        let desktop = Desktop::new(PROFILE, ok);

        desktop
            .locator()
            .reset_password("7f3a91e0", "password-1")
            .unwrap();

        let request = desktop.received.recv().unwrap();
        assert!(
            request
                .head
                .starts_with("POST /api/v1/users/7f3a91e0/reset-password "),
            "{}",
            request.head
        );
        let body: serde_json::Value = serde_json::from_slice(&request.body).unwrap();
        assert_eq!(body["newPassword"], "password-1");
        assert!(
            desktop
                .locator()
                .reset_password("../x", "password-1")
                .is_err()
        );
    }
}
