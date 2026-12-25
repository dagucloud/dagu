// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Downloads of the window's pages, which the core saves to a file that the
//! user picks (RFC 033 §Desktop window): the custom protocol answers only
//! with a whole response, and the WebViews save no download without a
//! handler.
//!
//! ```text
//! page --- save_download ---> core --- GET ---> socket
//!   |                           |
//!   +----- save_file: bytes --->+---> save dialog ---> file
//! ```

use std::collections::HashMap;
use std::fs::{self, OpenOptions};
use std::io::{self, BufReader, Read};
use std::path::{Path, PathBuf};
use std::process;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{Arc, mpsc};

use percent_encoding::percent_decode_str;
use rfd::AsyncFileDialog;
use serde::Serialize;
use tauri::ipc::{InvokeBody, Request};
use tauri::{State, Window};

use super::http;
use super::policy;
use super::socket::{self, Locator};
use super::streams::{GENERATION_HEADER, StreamRequest};
use crate::i18n::tf;

/// The routes under the API path whose answers a page saves: the scheduler,
/// step, and all-step logs and the artifacts of a run and of a sub-run.
const DOWNLOAD_ROUTES: &[&str] = &[
    "/dag-runs/*/*/log/download",
    "/dag-runs/*/*/steps/log/download",
    "/dag-runs/*/*/steps/*/log/download",
    "/dag-runs/*/*/steps/*/foreach/*/steps/*/log/download",
    "/dag-runs/*/*/sub-dag-runs/*/log/download",
    "/dag-runs/*/*/sub-dag-runs/*/steps/log/download",
    "/dag-runs/*/*/sub-dag-runs/*/steps/*/log/download",
    "/dag-runs/*/*/sub-dag-runs/*/steps/*/foreach/*/steps/*/log/download",
    "/dag-runs/*/*/artifacts/download",
    "/dag-runs/*/*/sub-dag-runs/*/artifacts/download",
];
/// The header of save_file that names the file, percent-encoded.
const FILE_NAME_HEADER: &str = "dagu-file-name";
/// The parameter of Content-Disposition that names the file.
const FILENAME_PARAMETER: &str = "filename=";
/// The suffix of the file that holds a download until it is whole.
const PARTIAL_SUFFIX: &str = ".part";

/// Numbers the partial files of the process, so that no two saves share one.
static PARTIALS: AtomicU32 = AtomicU32::new(0);

/// What became of a download.
#[derive(Debug, PartialEq, Serialize)]
#[serde(rename_all = "camelCase")]
pub(super) enum Saved {
    /// The file that the user picked holds the data.
    Saved,
    /// The user closed the dialog without a file.
    Cancelled,
}

/// Saves the response to a GET of url, a download route on the window's
/// origin, in a file that the user picks. The dialog suggests the name that
/// the response gives, else filename. A refusal fails with the message of
/// the server, and a failure leaves no file.
#[tauri::command]
pub(super) async fn save_download(
    window: Window,
    locator: State<'_, Arc<Locator>>,
    url: String,
    headers: HashMap<String, String>,
    filename: String,
) -> Result<Saved, String> {
    let request = StreamRequest::new(&url, &headers)?;
    let locator = Arc::clone(locator.inner());
    tauri::async_runtime::spawn_blocking(move || {
        download(&locator, &request, &filename, |name| {
            choose_file(&window, name)
        })
    })
    .await
    .map_err(|err| err.to_string())?
}

/// Saves the bytes of the request in a file that the user picks. The dialog
/// suggests the name of the `Dagu-File-Name` header. A failure leaves no
/// file.
#[tauri::command]
pub(super) async fn save_file(window: Window, request: Request<'_>) -> Result<Saved, String> {
    let data: Vec<u8> = match request.body() {
        InvokeBody::Raw(data) => data.clone(),
        // Tauri's postMessage fallback sends the bytes as a JSON array.
        InvokeBody::Json(value) => serde_json::from_value(value.clone())
            .map_err(|_| "The file must be sent as bytes".to_owned())?,
    };
    let name = request
        .headers()
        .get(FILE_NAME_HEADER)
        .and_then(|name| name.to_str().ok())
        .map(|name| percent_decode_str(name).decode_utf8_lossy().into_owned())
        .unwrap_or_default();
    tauri::async_runtime::spawn_blocking(move || {
        save(data.as_slice(), &name, |name| choose_file(&window, name))
    })
    .await
    .map_err(|err| err.to_string())?
}

/// Sends a GET of request, a download route, and saves its body in the file
/// that choose picks for the name of the response, else for fallback.
fn download(
    locator: &Locator,
    request: &StreamRequest,
    fallback: &str,
    choose: impl FnOnce(&str) -> Option<PathBuf>,
) -> Result<Saved, String> {
    let connection = locator.connect().map_err(|err| err.0)?;
    let path = request.target.split('?').next().unwrap_or_default();
    if !policy::is_api_route(path, &connection.api_path, DOWNLOAD_ROUTES) {
        return Err(format!("{path} is not a download"));
    }
    let socket = connection.socket;
    let mut headers: Vec<(&str, &[u8])> = Vec::new();
    if let Some(generation) = &request.generation {
        headers.push((GENERATION_HEADER, generation.as_bytes()));
    }
    let unanswered = |err: io::Error| tf("socket.noAnswer", &[("err", &err)]);
    http::write_request(&mut &socket, "GET", &request.target, &headers, &[], true)
        .map_err(unanswered)?;
    let mut reader = BufReader::new(&socket);
    let head = http::read_head(&mut reader).map_err(unanswered)?;
    let body = http::body(reader, &head, "GET").map_err(unanswered)?;
    // Anything but the file itself, a redirect included, is a refusal.
    if head.status != 200 {
        let reply = http::read_limited(body, socket::MAX_ERROR_SIZE).unwrap_or_default();
        return Err(socket::api_message(&reply, head.status));
    }
    let name = head
        .header("content-disposition")
        .and_then(attachment_name)
        .unwrap_or_else(|| fallback.to_owned());
    save(body, &name, choose)
}

/// Saves data in the file that choose picks for name.
fn save(
    data: impl Read,
    name: &str,
    choose: impl FnOnce(&str) -> Option<PathBuf>,
) -> Result<Saved, String> {
    let Some(path) = choose(&name.replace(['/', '\\'], "_")) else {
        return Ok(Saved::Cancelled);
    };
    write_file(&path, data).map_err(|err| {
        tf(
            "downloads.cannotSave",
            &[("path", &path.display()), ("err", &err)],
        )
    })?;
    Ok(Saved::Saved)
}

/// Writes data to the file at path through a file beside it, so that a
/// failed write leaves neither a partial file nor a lost one that path held.
fn write_file(path: &Path, mut data: impl Read) -> io::Result<()> {
    let mut partial = path.as_os_str().to_owned();
    let number = PARTIALS.fetch_add(1, Ordering::Relaxed);
    partial.push(format!(".{}-{number}{PARTIAL_SUFFIX}", process::id()));
    let partial = PathBuf::from(partial);
    // Only a new file: a link planted at the name must not take the write.
    let mut file = OpenOptions::new()
        .write(true)
        .create_new(true)
        .open(&partial)?;
    let copied = io::copy(&mut data, &mut file).and_then(|_| file.sync_all());
    drop(file);
    let written = copied.and_then(|()| fs::rename(&partial, path));
    if written.is_err() {
        let _ = fs::remove_file(&partial);
    }
    written
}

/// Returns the file name that value, a Content-Disposition header, gives.
fn attachment_name(value: &[u8]) -> Option<String> {
    let value = String::from_utf8_lossy(value);
    let start = value.find(FILENAME_PARAMETER)? + FILENAME_PARAMETER.len();
    let rest = &value[start..];
    let Some(quoted) = rest.strip_prefix('"') else {
        let name = rest.split(';').next().unwrap_or_default().trim();
        return Some(name.to_owned()).filter(|name| !name.is_empty());
    };
    let mut name = String::new();
    let mut chars = quoted.chars();
    while let Some(c) = chars.next() {
        match c {
            '"' => return Some(name).filter(|name| !name.is_empty()),
            '\\' => name.push(chars.next()?),
            c => name.push(c),
        }
    }
    None
}

/// Asks the user where to save a file, in a dialog over window that suggests
/// name, and returns the path that they picked, or None when they cancel.
fn choose_file(window: &Window, name: &str) -> Option<PathBuf> {
    // The probe of a test build picks the file in place of the user.
    #[cfg(feature = "probe")]
    if let Some(path) = crate::probe::save_path(window, name) {
        return Some(path);
    }
    let (sender, dialog) = mpsc::channel();
    let name = name.to_owned();
    let parent = window.clone();
    // Dialogs start on the main thread, as the OS toolkits require.
    window
        .run_on_main_thread(move || {
            let file = AsyncFileDialog::new()
                .set_parent(&parent)
                .set_file_name(name)
                .save_file();
            let _ = sender.send(file);
        })
        .ok()?;
    let file = tauri::async_runtime::block_on(dialog.recv().ok()?)?;
    Some(file.path().to_owned())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn download_routes_are_the_log_and_artifact_downloads() {
        let allowed = |path: &str| policy::is_api_route(path, "/api/v1", DOWNLOAD_ROUTES);

        for path in [
            "/api/v1/dag-runs/etl/r1/log/download",
            "/api/v1/dag-runs/etl/r1/steps/log/download",
            "/api/v1/dag-runs/etl/r1/steps/load/log/download",
            "/api/v1/dag-runs/etl/r1/steps/each/foreach/0/steps/load/log/download",
            "/api/v1/dag-runs/etl/r1/sub-dag-runs/s1/log/download",
            "/api/v1/dag-runs/etl/r1/sub-dag-runs/s1/steps/log/download",
            "/api/v1/dag-runs/etl/r1/sub-dag-runs/s1/steps/load/log/download",
            "/api/v1/dag-runs/etl/r1/sub-dag-runs/s1/steps/each/foreach/0/steps/load/log/download",
            "/api/v1/dag-runs/etl/r1/artifacts/download",
            "/api/v1/dag-runs/etl/r1/sub-dag-runs/s1/artifacts/download",
        ] {
            assert!(allowed(path), "{path}");
        }
        for path in [
            "/api/v1/dags/etl/spec",
            "/api/v1/dag-runs/etl/r1/artifacts/preview",
            "/api/v1/dag-runs/etl/r1/log/download/more",
            "/api/v1/dag-runs/etl//log/download",
            "/api/v1/skills-download",
            "/api/v1/wiki/page/attachment",
            "/dag-runs/etl/r1/log/download",
        ] {
            assert!(!allowed(path), "{path}");
        }
    }

    #[test]
    fn attachment_name_reads_the_filename_parameter() {
        let name = |value: &str| attachment_name(value.as_bytes());

        assert_eq!(
            name(r#"attachment; filename="etl-r1.log""#).as_deref(),
            Some("etl-r1.log")
        );
        assert_eq!(
            name(r#"attachment; filename="a \"b\".zip"; size=3"#).as_deref(),
            Some(r#"a "b".zip"#)
        );
        assert_eq!(
            name("attachment; filename=plain.log; size=3").as_deref(),
            Some("plain.log")
        );
        assert_eq!(name("attachment"), None);
        assert_eq!(name(r#"attachment; filename="""#), None);
    }
}

#[cfg(all(test, unix))]
mod socket_tests {
    use std::cell::RefCell;

    use super::super::socket::testing::{Desktop, PROFILE, Received};
    use super::*;
    use crate::service::testing::TestDir;

    const LOG: &str = "line 1\nline 2\n";

    fn log(_: &Received) -> Vec<u8> {
        format!(
            "HTTP/1.1 200 OK\r\nContent-Disposition: attachment; filename=\"etl-r1.log\"\r\nContent-Length: {}\r\n\r\n{LOG}",
            LOG.len()
        )
        .into_bytes()
    }

    fn cut_short(_: &Received) -> Vec<u8> {
        b"HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nonly some".to_vec()
    }

    fn not_found(_: &Received) -> Vec<u8> {
        let body = r#"{"code":"not_found","message":"no run r9"}"#;
        format!(
            "HTTP/1.1 404 Not Found\r\nContent-Length: {}\r\n\r\n{body}",
            body.len()
        )
        .into_bytes()
    }

    fn request(path: &str) -> StreamRequest {
        let headers = HashMap::from([("Dagu-Desktop-Generation".to_owned(), "g1".to_owned())]);
        StreamRequest::new(&format!("{}{path}", super::super::ORIGIN), &headers).unwrap()
    }

    #[test]
    fn download_saves_the_response_to_the_picked_file() {
        let desktop = Desktop::new(PROFILE, log);
        let dir = TestDir::new();
        let path = dir.0.join("picked.log");
        let suggested = RefCell::new(String::new());

        let saved = download(
            &desktop.locator(),
            &request("/api/v1/dag-runs/etl/r1/log/download?remoteNode=local"),
            "fallback.log",
            |name| {
                suggested.replace(name.to_owned());
                Some(path.clone())
            },
        );

        assert_eq!(saved, Ok(Saved::Saved));
        assert_eq!(suggested.into_inner(), "etl-r1.log");
        assert_eq!(fs::read_to_string(&path).unwrap(), LOG);
        let received = desktop.received.recv().unwrap();
        assert!(
            received
                .head
                .starts_with("GET /api/v1/dag-runs/etl/r1/log/download?remoteNode=local "),
            "{}",
            received.head
        );
        assert!(
            received.head.contains("dagu-desktop-generation: g1\r\n"),
            "{}",
            received.head
        );
    }

    // A cancel and a failure leave the folder as it was: a cut-short log
    // must neither pass for a whole one nor replace the file that the user
    // picked.
    #[test]
    fn download_leaves_no_file_unless_saved() {
        let dir = TestDir::new();
        let path = dir.0.join("picked.log");
        let target = "/api/v1/dag-runs/etl/r1/log/download";
        let cut = || {
            let desktop = Desktop::new(PROFILE, cut_short);
            download(&desktop.locator(), &request(target), "a.log", |_| {
                Some(path.clone())
            })
        };

        let desktop = Desktop::new(PROFILE, log);
        let saved = download(&desktop.locator(), &request(target), "a.log", |_| None);
        assert_eq!(saved, Ok(Saved::Cancelled));
        let saved = cut();
        assert!(saved.is_err(), "{saved:?}");
        assert_eq!(fs::read_dir(&dir.0).unwrap().count(), 0);

        fs::write(&path, "kept").unwrap();
        let saved = cut();
        assert!(saved.is_err(), "{saved:?}");
        assert_eq!(fs::read_to_string(&path).unwrap(), "kept");
        assert_eq!(fs::read_dir(&dir.0).unwrap().count(), 1);
    }

    #[test]
    fn download_refuses_other_routes_and_reports_refusals() {
        let desktop = Desktop::new(PROFILE, not_found);
        let locator = desktop.locator();
        let pick = |_: &str| -> Option<PathBuf> { panic!("a refusal asks for no file") };

        let err = download(&locator, &request("/api/v1/dags/etl/spec"), "a", pick).unwrap_err();
        assert!(err.contains("is not a download"), "{err}");
        assert!(desktop.received.try_recv().is_err());

        let target = "/api/v1/dag-runs/etl/r9/log/download";
        let err = download(&locator, &request(target), "a", pick).unwrap_err();
        assert_eq!(err, "no run r9");
    }
}
