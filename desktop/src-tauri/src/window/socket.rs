// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Finds the server of the desktop profile on the local socket, and checks
//! each connection before the window sends anything else on it (Spec 110,
//! Peer Checks).

use std::fs;
use std::io::{self, BufReader};
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::Duration;

use serde::Deserialize;

use super::http;
use super::os::{self, Socket};

/// How long connecting and checking a connection may take.
const CHECK_TIMEOUT: Duration = Duration::from_secs(10);
/// The longest health reply that the check reads.
const MAX_HEALTH_SIZE: u64 = 64 << 10;
/// A profile ID is the hexadecimal SHA-256 of the profile.
const PROFILE_ID_LENGTH: usize = 64;
/// The profile key, which names the socket, is the start of the profile ID.
const PROFILE_KEY_LENGTH: usize = 16;
/// The folder of the private discovery records in the runtime folder.
const RECORDS_FOLDER: &str = "web-servers";
const NOT_RUNNING: &str = "Dagu is not running.";

/// Why the window cannot reach Dagu, in words for the user.
#[derive(Debug)]
pub(super) struct Unavailable(pub(super) String);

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
pub(super) struct Locator {
    desktop: PathBuf,
    run: PathBuf,
    /// The ID of the desktop profile, or why there is none.
    profile: Result<String, String>,
    /// The server that the latest check accepted.
    server: Mutex<Option<Server>>,
}

/// A server that a private discovery record names.
#[derive(Clone)]
struct Server {
    instance_id: String,
    api_path: String,
    base_path: String,
    /// The address a browser opens, or None without a TCP listener.
    #[cfg_attr(not(windows), allow(dead_code))]
    url: Option<String>,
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
    api_path: String,
    #[serde(default)]
    base_path: String,
    #[serde(default)]
    local_socket: bool,
    url: Option<String>,
}

/// The fields of the health reply that the check reads.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Health {
    instance_id: Option<String>,
    profile_id: Option<String>,
}

impl Locator {
    /// Returns a locator for the profile that the settings file of the
    /// user's Desktop folder records. It reads the file once.
    pub(super) fn open() -> Self {
        match crate::service::desktop_folder() {
            Ok(desktop) => Self::new(desktop),
            Err(err) => Self {
                desktop: PathBuf::new(),
                run: PathBuf::new(),
                profile: Err(format!("Cannot find the Dagu Desktop folder: {err}")),
                server: Mutex::default(),
            },
        }
    }

    fn new(desktop: PathBuf) -> Self {
        let profile = read_profile(&desktop.join("settings.json"));
        Self {
            run: desktop.join("run"),
            desktop,
            profile,
            server: Mutex::default(),
        }
    }

    /// Connects to the server and checks it. It tries the server it found
    /// before first, and reads the discovery records again when that one no
    /// longer answers.
    pub(super) fn connect(&self) -> Result<Connection, Unavailable> {
        let profile = self
            .profile
            .as_deref()
            .map_err(|err| Unavailable(err.clone()))?;
        let known = self.server.lock().unwrap().clone();
        if let Some(server) = known
            && let Ok(socket) = self.dial(profile, &server)
        {
            return Ok(server.connection(socket));
        }
        let (socket, server) = self.locate(profile)?;
        let connection = server.connection(socket);
        *self.server.lock().unwrap() = Some(server);
        Ok(connection)
    }

    /// Returns the address a browser opens, of the server that a check
    /// accepts, or None when no server answers or it has no TCP listener.
    // Only Windows offers the browser yet, when WebView2 cannot show the
    // window.
    #[cfg_attr(not(windows), allow(dead_code))]
    pub(super) fn browser_url(&self) -> Option<String> {
        self.connect().ok()?;
        self.server.lock().unwrap().as_ref()?.url.clone()
    }

    /// Returns a checked connection to the server that a discovery record of
    /// profile names, with that server.
    fn locate(&self, profile: &str) -> Result<(Socket, Server), Unavailable> {
        // The records count only in a private runtime folder.
        os::check_folders(&self.desktop, &self.run)?;
        let records = self.records(profile).map_err(|err| {
            Unavailable(format!(
                "Cannot read the Dagu Desktop runtime folder: {err}"
            ))
        })?;
        let mut last = Unavailable(NOT_RUNNING.to_owned());
        for record in records {
            let server = Server {
                instance_id: record.instance_id,
                api_path: record.api_path,
                base_path: record.base_path,
                url: record.url,
            };
            match self.dial(profile, &server) {
                Ok(socket) => return Ok((socket, server)),
                Err(err) => last = err,
            }
        }
        Err(last)
    }

    /// Returns the private discovery records of profile that name the local
    /// socket. Records that cannot be read are left out, as their server
    /// may be removing them.
    fn records(&self, profile: &str) -> io::Result<Vec<Record>> {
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
                && record.local_socket
                && record.profile_id == profile
            {
                records.push(record);
            }
        }
        Ok(records)
    }

    /// Connects to the local socket of profile and checks that server
    /// answers on it.
    fn dial(&self, profile: &str, server: &Server) -> Result<Socket, Unavailable> {
        let path = self
            .run
            .join(format!("{}.sock", &profile[..PROFILE_KEY_LENGTH]));
        os::check_folders(&self.desktop, &self.run)?;
        let socket = os::connect(&path)?;
        Ok(check(socket, profile, server, &path)?)
    }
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
fn check(socket: Socket, profile: &str, server: &Server, path: &Path) -> io::Result<Socket> {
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
    Ok(socket)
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
    let no_profile = || "Dagu Desktop has no Dagu profile yet.".to_owned();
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

#[cfg(all(test, unix))]
pub(super) mod testing {
    use std::fs::DirBuilder;
    use std::io::{BufRead, BufReader, Read, Write};
    use std::os::unix::fs::DirBuilderExt;
    use std::os::unix::net::{UnixListener, UnixStream};
    use std::path::PathBuf;
    use std::sync::mpsc::{self, Receiver};
    use std::thread;

    use super::Locator;
    use crate::service::testing::TestDir;

    pub(in crate::window) const PROFILE: &str =
        "3c9e000000000000000000000000000000000000000000000000000000000a41";
    const INSTANCE: &str = "4b3f6f8e-2d1c-4a9e-9f0e-6c5d4b3a2f10";

    /// A request that the fake server received.
    #[derive(Debug)]
    pub(in crate::window) struct Received {
        pub(in crate::window) head: String,
        pub(in crate::window) body: Vec<u8>,
    }

    /// A Desktop folder with the desktop profile, its private discovery
    /// record, and a server on its local socket that answers health as
    /// profile and every other request with respond.
    pub(in crate::window) struct Desktop {
        pub(in crate::window) dir: TestDir,
        pub(in crate::window) received: Receiver<Received>,
    }

    impl Desktop {
        pub(in crate::window) fn new(
            profile: &'static str,
            respond: fn(&Received) -> Vec<u8>,
        ) -> Self {
            Self::with_base_path("", profile, respond)
        }

        /// Returns a Desktop folder whose server serves the UI under
        /// base_path.
        pub(in crate::window) fn with_base_path(
            base_path: &'static str,
            profile: &'static str,
            respond: fn(&Received) -> Vec<u8>,
        ) -> Self {
            let dir = TestDir::new();
            let settings = format!(r#"{{"profile": {{"id": "{PROFILE}"}}}}"#);
            std::fs::write(dir.0.join("settings.json"), settings).unwrap();
            let run = dir.0.join("run");
            DirBuilder::new()
                .recursive(true)
                .mode(0o700)
                .create(run.join("web-servers"))
                .unwrap();
            let record = format!(
                r#"{{"instanceId": "{INSTANCE}", "profileId": "{PROFILE}", "basePath": "{base_path}", "apiPath": "{base_path}/api/v1", "localSocket": true, "url": "http://127.0.0.1:8080"}}"#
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
                        serve(connection.unwrap(), &health, profile, respond, &sender);
                    });
                }
            });
            Self { dir, received }
        }

        pub(in crate::window) fn locator(&self) -> Locator {
            Locator::new(self.dir.0.clone())
        }

        pub(in crate::window) fn run(&self) -> PathBuf {
            self.dir.0.join("run")
        }
    }

    fn serve(
        connection: UnixStream,
        health: &str,
        profile: &str,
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
                let health = format!(r#"{{"instanceId": "{INSTANCE}", "profileId": "{profile}"}}"#);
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

    #[test]
    fn connect_checks_the_server() {
        let desktop = Desktop::new(PROFILE, no_reply);
        let connection = desktop.locator().connect().unwrap();
        assert_eq!(connection.api_path, "/api/v1");
        assert_eq!(
            desktop.locator().browser_url().as_deref(),
            Some("http://127.0.0.1:8080")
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
}
