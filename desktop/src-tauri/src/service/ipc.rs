// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The private IPC of the host: a Unix socket in the runtime folder on
//! macOS and Linux, a named pipe that only the user can open on Windows.
//!
//! A connection carries one request line and one response line of JSON:
//!
//! ```text
//! -> {"command": "start" | "stop" | "restart" | "status"}
//! -> {"command": "restart", "keep": {"DAGU_AUTH_TOKEN_SECRET": "..."},
//!     "profile": "<profile ID>"}
//! <- {"status": {"state": "running", "url": "http://127.0.0.1:8080", ...}}
//! <- {"error": "Cannot read Dagu Desktop settings ..."}
//! ```
//!
//! `keep` hands the host shell credentials to keep in the keychain before
//! the command, so that the items belong to the host, which reads them.
//! `profile` names the profile whose shell they come from, which the host
//! keeps them for only while it is the desktop profile.

use std::collections::BTreeMap;
use std::io::{self, BufRead, BufReader, Read, Write};
use std::path::Path;
use std::thread;
use std::time::Duration;

use serde::{Deserialize, Serialize};

use super::os;
use super::supervisor::{Command, Status};

/// The longest request line that the host reads, with the credentials to
/// keep.
const MAX_REQUEST_SIZE: u64 = 64 << 10;
/// The longest response line that the app reads.
const MAX_RESPONSE_SIZE: u64 = 64 << 10;
/// The pause after a failed accept, so that a lasting error does not spin.
const ACCEPT_RETRY: Duration = Duration::from_millis(100);
/// What send returns when no host answers.
pub(crate) const NOT_RUNNING: &str = "The Dagu Desktop service is not running.";

#[derive(Deserialize, Serialize)]
struct Request {
    command: Command,
    /// Shell credentials to keep in the keychain, by variable name.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    keep: BTreeMap<String, String>,
    /// The ID of the profile whose shell the credentials come from.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    profile: Option<String>,
}

#[derive(Default, Deserialize, Serialize)]
struct Response {
    #[serde(skip_serializing_if = "Option::is_none")]
    status: Option<Status>,
    #[serde(skip_serializing_if = "Option::is_none")]
    error: Option<String>,
}

/// Answers each connection of listener with handle, which gets the command,
/// the credentials to keep and the profile they come from, on a thread of
/// its own, until the process ends.
pub(super) fn serve<H>(mut listener: os::Listener, handle: H)
where
    H: Fn(Command, BTreeMap<String, String>, Option<String>) -> Result<Status, String>
        + Clone
        + Send
        + 'static,
{
    thread::spawn(move || {
        loop {
            match listener.accept() {
                Ok(connection) => {
                    let handle = handle.clone();
                    thread::spawn(move || {
                        if let Err(err) = answer(connection, &handle) {
                            eprintln!("Dagu Desktop service: IPC: {err}");
                        }
                    });
                }
                Err(err) => {
                    eprintln!("Dagu Desktop service: IPC: {err}");
                    thread::sleep(ACCEPT_RETRY);
                }
            }
        }
    });
}

fn answer(
    mut connection: os::Connection,
    handle: &impl Fn(Command, BTreeMap<String, String>, Option<String>) -> Result<Status, String>,
) -> io::Result<()> {
    let mut line = String::new();
    BufReader::new(Read::by_ref(&mut connection).take(MAX_REQUEST_SIZE)).read_line(&mut line)?;
    let response = match serde_json::from_str::<Request>(&line) {
        Ok(request) => match handle(request.command, request.keep, request.profile) {
            Ok(status) => Response {
                status: Some(status),
                ..Response::default()
            },
            Err(err) => Response {
                error: Some(err),
                ..Response::default()
            },
        },
        Err(err) => Response {
            error: Some(format!("Invalid request: {err}")),
            ..Response::default()
        },
    };
    let mut data = serde_json::to_vec(&response)?;
    data.push(b'\n');
    connection.write_all(&data)
}

/// Sends command to the host of the user, and returns the status that
/// follows it, or why the host did not answer or refused.
pub(crate) fn send(command: Command) -> Result<Status, String> {
    send_request(Request {
        command,
        keep: BTreeMap::new(),
        profile: None,
    })
}

/// Has the host of the user keep credentials, by variable name, in the
/// keychain for the service of the profile `profile`, by profile ID, and
/// restart the service so that it gets them. The host refuses them once
/// another profile is the desktop profile.
pub(crate) fn keep(profile: &str, credentials: BTreeMap<String, String>) -> Result<Status, String> {
    send_request(Request {
        command: Command::Restart,
        keep: credentials,
        profile: Some(profile.to_owned()),
    })
}

/// Returns the status of the host whose runtime folder is run, or why it
/// did not answer.
pub(crate) fn status_in(run: &Path) -> Result<Status, String> {
    exchange(
        run,
        &Request {
            command: Command::Status,
            keep: BTreeMap::new(),
            profile: None,
        },
    )
}

fn send_request(request: Request) -> Result<Status, String> {
    let desktop = os::desktop_folder()
        .map_err(|err| format!("Cannot find the Dagu Desktop folder: {err}"))?;
    exchange(&desktop.join("run"), &request)
}

/// Sends request to the host whose runtime folder is run.
fn exchange(run: &Path, request: &Request) -> Result<Status, String> {
    let unreachable = |err: io::Error| match err.kind() {
        io::ErrorKind::NotFound | io::ErrorKind::ConnectionRefused => NOT_RUNNING.to_owned(),
        _ => format!("Cannot reach the Dagu Desktop service: {err}"),
    };
    let mut data = serde_json::to_vec(request).map_err(|err| err.to_string())?;
    data.push(b'\n');
    let run = run.to_owned();
    let line = os::within_deadline(move || -> io::Result<String> {
        let mut connection = os::connect(&run)?;
        connection.write_all(&data)?;
        let mut line = String::new();
        BufReader::new(connection.take(MAX_RESPONSE_SIZE)).read_line(&mut line)?;
        Ok(line)
    })
    .and_then(|line| line)
    .map_err(unreachable)?;
    match serde_json::from_str::<Response>(&line) {
        Ok(Response {
            status: Some(status),
            ..
        }) => Ok(status),
        Ok(Response {
            error: Some(err), ..
        }) => Err(err),
        Ok(_) => Err("The Dagu Desktop service sent an empty answer.".to_owned()),
        Err(err) => Err(format!("The Dagu Desktop service answered badly: {err}")),
    }
}

/// Returns the process of the host of the user, or None when no host serves
/// the IPC.
#[cfg(windows)]
pub(super) fn host_process() -> io::Result<Option<std::os::windows::io::OwnedHandle>> {
    let run = os::desktop_folder()?.join("run");
    let mut connection = match os::connect(&run) {
        Ok(connection) => connection,
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(err) => return Err(err),
    };
    let process = os::host_process(&connection)?;
    let request = Request {
        command: Command::Status,
        keep: BTreeMap::new(),
        profile: None,
    };
    let mut data = serde_json::to_vec(&request)?;
    data.push(b'\n');
    // A whole exchange leaves the host no failed connection to log. It
    // decides nothing: a host that exits or stalls meanwhile is still the
    // process to wait on.
    let _ = os::within_deadline(move || {
        connection.write_all(&data)?;
        BufReader::new(connection.take(MAX_RESPONSE_SIZE)).read_line(&mut String::new())
    });
    Ok(Some(process))
}

/// Sends request to the host whose runtime folder is run, and returns its
/// response.
#[cfg(test)]
pub(super) fn request(run: &std::path::Path, request: &str) -> serde_json::Value {
    let mut connection = os::connect(run).unwrap();
    writeln!(connection, "{request}").unwrap();
    let mut line = String::new();
    BufReader::new(connection).read_line(&mut line).unwrap();
    serde_json::from_str(&line).unwrap()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::service::supervisor::State;
    use crate::service::testing::TestDir;

    fn plain(command: Command) -> Request {
        Request {
            command,
            keep: BTreeMap::new(),
            profile: None,
        }
    }

    #[test]
    fn serve_answers_requests() {
        let dir = TestDir::new();
        let run = dir.0.join("run");
        let asking = plain(Command::Status);
        assert_eq!(exchange(&run, &asking).unwrap_err(), NOT_RUNNING);
        let listener = os::listen(&run).unwrap();
        serve(listener, |command, keep, profile| match command {
            Command::Status => Ok(Status::default()),
            Command::Restart
                if keep.get("DAGU_A").is_some_and(|value| value == "a")
                    && profile.as_deref() == Some("p") =>
            {
                Ok(Status::default())
            }
            _ => Err("refused".to_owned()),
        });

        let status = request(&run, r#"{"command": "status"}"#);
        assert_eq!(
            status,
            serde_json::json!({"status": {"state": "stopped", "url": null}})
        );
        assert_eq!(request(&run, r#"{"command": "stop"}"#)["error"], "refused");
        assert_eq!(exchange(&run, &asking).unwrap().state, State::Stopped);
        assert_eq!(
            exchange(&run, &plain(Command::Stop)).unwrap_err(),
            "refused"
        );
        let keep = Request {
            command: Command::Restart,
            keep: BTreeMap::from([("DAGU_A".to_owned(), "a".to_owned())]),
            profile: Some("p".to_owned()),
        };
        assert!(exchange(&run, &keep).is_ok());
        let invalid = request(&run, "stop");
        assert!(
            invalid["error"]
                .as_str()
                .unwrap()
                .starts_with("Invalid request")
        );
    }

    #[cfg(unix)]
    #[test]
    fn listen_refuses_a_shared_runtime_folder() {
        use std::os::unix::fs::PermissionsExt;
        let dir = TestDir::new();
        let run = dir.0.join("run");
        std::fs::create_dir(&run).unwrap();
        std::fs::set_permissions(&run, std::fs::Permissions::from_mode(0o755)).unwrap();

        let err = os::listen(&run).err().expect("a shared folder is refused");

        assert!(err.to_string().contains("must be private to this account"));
    }
}
