// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The private IPC of the host: a Unix socket in the runtime folder on
//! macOS and Linux, a named pipe that only the user can open on Windows.
//!
//! A connection carries one request line and one response line of JSON:
//!
//! ```text
//! -> {"command": "start" | "stop" | "restart" | "status"}
//! <- {"status": {"state": "running", "url": "http://127.0.0.1:8080", ...}}
//! <- {"error": "Cannot read Dagu Desktop settings ..."}
//! ```

use std::io::{self, BufRead, BufReader, Read, Write};
use std::path::Path;
use std::thread;
use std::time::Duration;

use serde::{Deserialize, Serialize};

use super::os;
use super::supervisor::{Command, Status};

/// The longest request line that the host reads.
const MAX_REQUEST_SIZE: u64 = 4 << 10;
/// The longest response line that the app reads.
const MAX_RESPONSE_SIZE: u64 = 64 << 10;
/// The pause after a failed accept, so that a lasting error does not spin.
const ACCEPT_RETRY: Duration = Duration::from_millis(100);
/// What send returns when no host answers.
pub(crate) const NOT_RUNNING: &str = "The Dagu Desktop service is not running.";

#[derive(Deserialize, Serialize)]
struct Request {
    command: Command,
}

#[derive(Default, Deserialize, Serialize)]
struct Response {
    #[serde(skip_serializing_if = "Option::is_none")]
    status: Option<Status>,
    #[serde(skip_serializing_if = "Option::is_none")]
    error: Option<String>,
}

/// Answers each connection of listener with handle, on a thread of its
/// own, until the process ends.
pub(super) fn serve<H>(mut listener: os::Listener, handle: H)
where
    H: Fn(Command) -> Result<Status, String> + Clone + Send + 'static,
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
    handle: &impl Fn(Command) -> Result<Status, String>,
) -> io::Result<()> {
    let mut line = String::new();
    BufReader::new(Read::by_ref(&mut connection).take(MAX_REQUEST_SIZE)).read_line(&mut line)?;
    let response = match serde_json::from_str::<Request>(&line) {
        Ok(request) => match handle(request.command) {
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
    let desktop = os::desktop_folder()
        .map_err(|err| format!("Cannot find the Dagu Desktop folder: {err}"))?;
    exchange(&desktop.join("run"), command)
}

/// Sends command to the host whose runtime folder is run.
fn exchange(run: &Path, command: Command) -> Result<Status, String> {
    let unreachable = |err: io::Error| match err.kind() {
        io::ErrorKind::NotFound | io::ErrorKind::ConnectionRefused => NOT_RUNNING.to_owned(),
        _ => format!("Cannot reach the Dagu Desktop service: {err}"),
    };
    let mut connection = os::connect(run).map_err(unreachable)?;
    let mut data = serde_json::to_vec(&Request { command }).map_err(|err| err.to_string())?;
    data.push(b'\n');
    connection.write_all(&data).map_err(unreachable)?;
    let mut line = String::new();
    BufReader::new(connection.take(MAX_RESPONSE_SIZE))
        .read_line(&mut line)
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

    #[test]
    fn serve_answers_requests() {
        let dir = TestDir::new();
        let run = dir.0.join("run");
        assert_eq!(exchange(&run, Command::Status).unwrap_err(), NOT_RUNNING);
        let listener = os::listen(&run).unwrap();
        serve(listener, |command| match command {
            Command::Status => Ok(Status::default()),
            _ => Err("refused".to_owned()),
        });

        let status = request(&run, r#"{"command": "status"}"#);
        assert_eq!(
            status,
            serde_json::json!({"status": {"state": "stopped", "url": null}})
        );
        assert_eq!(request(&run, r#"{"command": "stop"}"#)["error"], "refused");
        let status = exchange(&run, Command::Status).unwrap();
        assert_eq!(status.state, State::Stopped);
        assert_eq!(exchange(&run, Command::Stop).unwrap_err(), "refused");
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
