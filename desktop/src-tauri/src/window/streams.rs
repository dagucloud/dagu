// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The stream adapter: server-sent events, WebSockets, and streamed
//! responses of the window's pages, relayed between the local socket and a
//! Tauri channel, since the custom protocol cannot stream (RFC 033 §Desktop
//! window).
//!
//! ```text
//! page --- open_event_source / open_web_socket ---> relay thread ---> socket
//!   |      post_stream, then pull_stream per chunk      |
//!   ^                                                   |
//!   +------------- channel: events ---------------------+
//! ```
//!
//! The core closes the streams of a page when the page closes them, when it
//! starts loading another page, and when its window closes; nothing else
//! tells the core that a page went away.

use std::collections::HashMap;
use std::io::{self, BufRead, BufReader, Read};
use std::net::Shutdown;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::mpsc::{self, Receiver, Sender, SyncSender, TrySendError};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;

use serde::Serialize;
use tauri::http::HeaderValue;
use tauri::ipc::{Channel, InvokeResponseBody};
use tauri::{State, Url, Webview};
use tungstenite::Message;
use tungstenite::client::IntoClientRequest;
use tungstenite::protocol::frame::CloseFrame;
use tungstenite::protocol::{Role, WebSocket};

use super::http;
use super::os::Socket;
use super::policy;
use super::protocol::DROPPED_RESPONSE_HEADERS;
use super::socket::Locator;

/// The header that carries the generation a page pinned (Spec 110,
/// Generation), the only header a page passes to a stream.
pub(super) const GENERATION_HEADER: &str = "dagu-desktop-generation";
/// The routes under the API path that answer a POST with a stream, the only
/// ones that post_stream sends: node events and the screens of workers.
const STREAMED_ROUTES: &[&str] = &[
    "/node-connection-tests",
    "/node-host-keys",
    "/inventories/*/node-tests",
    "/workers/screens",
];
/// The only query parameter of a streamed route, under its name and the
/// name that pages of releases with projects send.
const NAMESPACE_PARAMETERS: &[&str] = &["namespace", "project"];
/// The most bytes of a response body that one pull of a page reads.
const CHUNK_SIZE: usize = 16 << 10;
const CLOSED: &str = "The stream is closed";
/// How long the core waits for the server to answer the close of a
/// WebSocket before it shuts the connection down.
const CLOSE_TIMEOUT: Duration = Duration::from_secs(5);
/// The close code of a WebSocket that ended without a close frame.
const ABNORMAL_CLOSURE: u16 = 1006;
/// The close code that the core sends for a code a page may not send.
const NORMAL_CLOSURE: u16 = 1000;

/// What a page learns of one of its streams.
#[derive(Clone, Debug, PartialEq, Serialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase"
)]
pub(super) enum StreamEvent {
    Open,
    /// An event of a server-sent event stream.
    Event {
        name: String,
        data: String,
        last_event_id: String,
    },
    /// A text message of a WebSocket.
    Message {
        data: String,
    },
    Error,
    Close {
        code: u16,
        reason: String,
    },
}

/// What a page learns of a streamed response, besides the chunks of its
/// body, which arrive as bytes.
#[derive(Clone, Debug, PartialEq, Serialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase"
)]
enum ResponseEvent {
    /// The status and headers, which come first.
    Head {
        status: u16,
        headers: Vec<(String, String)>,
    },
    /// The end of the body.
    End,
    Error {
        message: String,
    },
}

/// The open streams of every page.
#[derive(Default)]
pub(super) struct Streams {
    next: AtomicU32,
    open: Mutex<HashMap<u32, Entry>>,
}

/// A stream of a page.
struct Entry {
    /// The label of the page's webview.
    webview: String,
    /// The connection, once the relay made it.
    socket: Option<Socket>,
    /// What the page sends on a WebSocket.
    outgoing: Option<Sender<Outgoing>>,
    /// The pulls of a streamed response, each of which asks for a chunk.
    pulls: Option<SyncSender<()>>,
}

enum Outgoing {
    Text(String),
    Close(u16, String),
}

/// A stream request of a page.
pub(super) struct StreamRequest {
    /// The path and query of the stream.
    pub(super) target: String,
    pub(super) generation: Option<HeaderValue>,
}

/// Opens the server-sent event stream of url for the page, and returns the
/// ID of the stream. Its events arrive on events.
#[tauri::command]
pub(super) fn open_event_source(
    webview: Webview,
    streams: State<'_, Arc<Streams>>,
    locator: State<'_, Arc<Locator>>,
    url: String,
    headers: HashMap<String, String>,
    events: Channel<StreamEvent>,
) -> Result<u32, String> {
    let request = StreamRequest::new(&url, &headers)?;
    let id = streams.reserve(webview.label(), None, None);
    let (streams, locator) = (streams.inner().clone(), locator.inner().clone());
    thread::spawn(move || {
        let result = relay_events(&streams, &locator, id, &request, &events);
        if streams.end(id) {
            if let Err(err) = result {
                eprintln!("Dagu Desktop: event stream: {err}");
            }
            let _ = events.send(StreamEvent::Error);
        }
    });
    Ok(id)
}

/// Opens the WebSocket of url for the page, and returns the ID of the
/// stream. Its messages arrive on events.
#[tauri::command]
pub(super) fn open_web_socket(
    webview: Webview,
    streams: State<'_, Arc<Streams>>,
    locator: State<'_, Arc<Locator>>,
    url: String,
    headers: HashMap<String, String>,
    events: Channel<StreamEvent>,
) -> Result<u32, String> {
    let request = StreamRequest::new(&url, &headers)?;
    let (sender, outgoing) = mpsc::channel();
    let id = streams.reserve(webview.label(), Some(sender), None);
    let (streams, locator) = (streams.inner().clone(), locator.inner().clone());
    thread::spawn(move || {
        let result = relay_messages(&streams, &locator, id, &request, outgoing, &events);
        if streams.end(id) {
            let (code, reason) = match result {
                Ok(Some(frame)) => (u16::from(frame.code), frame.reason.as_str().to_owned()),
                Ok(None) => (ABNORMAL_CLOSURE, String::new()),
                Err(err) => {
                    eprintln!("Dagu Desktop: WebSocket: {err}");
                    let _ = events.send(StreamEvent::Error);
                    (ABNORMAL_CLOSURE, String::new())
                }
            };
            let _ = events.send(StreamEvent::Close { code, reason });
        }
    });
    Ok(id)
}

/// Sends a POST of body, JSON, to url, a streamed route on the window's
/// origin, and returns the ID of its stream. The response arrives on
/// events: its head, then a chunk of its body, as bytes, for each
/// pull_stream of the page, and then its end. A refusal arrives the same
/// way, with the status and body that the server gave.
#[tauri::command]
pub(super) fn post_stream(
    webview: Webview,
    streams: State<'_, Arc<Streams>>,
    locator: State<'_, Arc<Locator>>,
    url: String,
    headers: HashMap<String, String>,
    body: String,
    events: Channel,
) -> Result<u32, String> {
    let request = StreamRequest::new(&url, &headers)?;
    serde_json::from_str::<serde::de::IgnoredAny>(&body)
        .map_err(|err| format!("The body is not JSON: {err}"))?;
    let (pulls, pulled) = mpsc::sync_channel(1);
    let id = streams.reserve(webview.label(), None, Some(pulls));
    let (streams, locator) = (streams.inner().clone(), locator.inner().clone());
    thread::spawn(move || {
        stream_response(
            &streams,
            &locator,
            id,
            &request,
            body.as_bytes(),
            &pulled,
            &events,
        );
    });
    Ok(id)
}

/// Asks for the next chunk of the body of the streamed response id of the
/// page.
#[tauri::command]
pub(super) fn pull_stream(
    webview: Webview,
    streams: State<'_, Arc<Streams>>,
    id: u32,
) -> Result<(), String> {
    streams.pull(webview.label(), id)
}

/// Sends data as a text message on the WebSocket id of the page.
#[tauri::command]
pub(super) fn send_web_socket(
    webview: Webview,
    streams: State<'_, Arc<Streams>>,
    id: u32,
    data: String,
) -> Result<(), String> {
    streams.send(webview.label(), id, Outgoing::Text(data))
}

/// Closes the stream id of the page. A WebSocket closes with code and
/// reason once the server answers.
#[tauri::command]
pub(super) fn close_stream(
    webview: Webview,
    streams: State<'_, Arc<Streams>>,
    id: u32,
    code: Option<u16>,
    reason: Option<String>,
) {
    streams
        .inner()
        .close(webview.label(), id, code, reason.unwrap_or_default());
}

impl Streams {
    /// Closes every stream of the page of webview.
    pub(super) fn close_page(&self, webview: &str) {
        let mut open = self.open.lock().unwrap();
        open.retain(|_, entry| {
            if entry.webview != webview {
                return true;
            }
            entry.shut_down();
            false
        });
    }

    /// Records a new stream of webview and returns its ID.
    fn reserve(
        &self,
        webview: &str,
        outgoing: Option<Sender<Outgoing>>,
        pulls: Option<SyncSender<()>>,
    ) -> u32 {
        let id = self.next.fetch_add(1, Ordering::Relaxed);
        let entry = Entry {
            webview: webview.to_owned(),
            socket: None,
            outgoing,
            pulls,
        };
        self.open.lock().unwrap().insert(id, entry);
        id
    }

    /// Records socket as the connection of stream id, and reports whether
    /// the stream is still open.
    fn attach(&self, id: u32, socket: &Socket) -> io::Result<bool> {
        let mut open = self.open.lock().unwrap();
        let Some(entry) = open.get_mut(&id) else {
            return Ok(false);
        };
        entry.socket = Some(socket.try_clone()?);
        Ok(true)
    }

    /// Forgets stream id, which ended, and reports whether the page still
    /// had it open.
    fn end(&self, id: u32) -> bool {
        let Some(entry) = self.open.lock().unwrap().remove(&id) else {
            return false;
        };
        entry.shut_down();
        true
    }

    fn send(&self, webview: &str, id: u32, message: Outgoing) -> Result<(), String> {
        let open = self.open.lock().unwrap();
        let sender = open
            .get(&id)
            .filter(|entry| entry.webview == webview)
            .and_then(|entry| entry.outgoing.as_ref())
            .ok_or("The WebSocket is closed")?;
        sender
            .send(message)
            .map_err(|_| "The WebSocket is closed".to_owned())
    }

    /// Asks the relay of the streamed response id of webview for a chunk.
    fn pull(&self, webview: &str, id: u32) -> Result<(), String> {
        let open = self.open.lock().unwrap();
        let pulls = open
            .get(&id)
            .filter(|entry| entry.webview == webview)
            .and_then(|entry| entry.pulls.as_ref())
            .ok_or(CLOSED)?;
        match pulls.try_send(()) {
            // A pull that the relay has not taken yet asks for the chunk.
            Ok(()) | Err(TrySendError::Full(())) => Ok(()),
            Err(TrySendError::Disconnected(())) => Err(CLOSED.to_owned()),
        }
    }

    fn close(self: &Arc<Self>, webview: &str, id: u32, code: Option<u16>, reason: String) {
        let mut open = self.open.lock().unwrap();
        let sender = match open.get(&id) {
            Some(entry) if entry.webview == webview => entry.outgoing.clone(),
            _ => return,
        };
        match sender {
            Some(sender) => {
                let code = code
                    .filter(|&code| code == NORMAL_CLOSURE || (3000..5000).contains(&code))
                    .unwrap_or(NORMAL_CLOSURE);
                let _ = sender.send(Outgoing::Close(code, reason));
                // A server that does not answer, even during the opening
                // handshake, leaves the relay to the deadline.
                let streams = Arc::clone(self);
                thread::spawn(move || {
                    thread::sleep(CLOSE_TIMEOUT);
                    if let Some(entry) = streams.open.lock().unwrap().get(&id) {
                        entry.shut_down();
                    }
                });
            }
            None => {
                if let Some(entry) = open.remove(&id) {
                    entry.shut_down();
                }
            }
        }
    }
}

impl Entry {
    fn shut_down(&self) {
        if let Some(socket) = &self.socket {
            let _ = socket.shutdown(Shutdown::Both);
        }
    }
}

impl StreamRequest {
    /// Returns the request for url, an address on the window's origin, with
    /// the generation of headers.
    pub(super) fn new(url: &str, headers: &HashMap<String, String>) -> Result<Self, String> {
        let url = Url::parse(url).map_err(|err| format!("Invalid stream URL: {err}"))?;
        if !super::is_window_url(&url) {
            return Err("A stream must be on the window's origin".to_owned());
        }
        let mut target = url.path().to_owned();
        if let Some(query) = url.query() {
            target.push('?');
            target.push_str(query);
        }
        let generation = headers
            .iter()
            .find(|(name, _)| name.eq_ignore_ascii_case(GENERATION_HEADER))
            .map(|(_, value)| HeaderValue::from_str(value))
            .transpose()
            .map_err(|_| format!("Invalid {GENERATION_HEADER} header"))?;
        Ok(Self { target, generation })
    }
}

/// Relays the server-sent event stream of request to events until it ends
/// or the page closes it.
fn relay_events(
    streams: &Streams,
    locator: &Locator,
    id: u32,
    request: &StreamRequest,
    events: &Channel<StreamEvent>,
) -> Result<(), String> {
    let connection = locator.connect().map_err(|err| err.0)?;
    let socket = connection.socket;
    if !streams.attach(id, &socket).map_err(|err| err.to_string())? {
        return Ok(());
    }
    let mut headers: Vec<(&str, &[u8])> = vec![("Accept", b"text/event-stream".as_slice())];
    if let Some(generation) = &request.generation {
        headers.push((GENERATION_HEADER, generation.as_bytes()));
    }
    let read = || -> io::Result<()> {
        http::write_request(&mut &socket, "GET", &request.target, &headers, &[], true)?;
        let mut reader = BufReader::new(&socket);
        let head = http::read_head(&mut reader)?;
        if head.status != 200 {
            return Err(io::Error::other(format!(
                "the server answered {}",
                head.status
            )));
        }
        let _ = events.send(StreamEvent::Open);
        let mut parser = EventParser::default();
        for line in BufReader::new(http::body(reader, &head, "GET")?).lines() {
            if let Some(event) = parser.line(&line?)
                && events.send(event).is_err()
            {
                break;
            }
        }
        Ok(())
    };
    read().map_err(|err| err.to_string())
}

/// Relays the response of stream id to events until it ends, and tells the
/// page why it failed unless the page closed it first.
fn stream_response(
    streams: &Streams,
    locator: &Locator,
    id: u32,
    request: &StreamRequest,
    body: &[u8],
    pulled: &Receiver<()>,
    events: &Channel,
) {
    let result = relay_response(streams, locator, id, request, body, pulled, events);
    if streams.end(id)
        && let Err(message) = result
    {
        send_response_event(events, &ResponseEvent::Error { message });
    }
}

/// Relays the response to a POST of body for request to events: the head at
/// once, and then a chunk of the body for each pull, so that the core reads
/// no more of the body than the page asked for. It ends when the body ends
/// or the page closes the stream.
fn relay_response(
    streams: &Streams,
    locator: &Locator,
    id: u32,
    request: &StreamRequest,
    body: &[u8],
    pulled: &Receiver<()>,
    events: &Channel,
) -> Result<(), String> {
    let connection = locator.connect().map_err(|err| err.0)?;
    if !is_streamed_target(&request.target, &connection.api_path) {
        return Err(format!("{} does not stream its response", request.target));
    }
    let socket = connection.socket;
    if !streams.attach(id, &socket).map_err(|err| err.to_string())? {
        return Ok(());
    }
    let mut headers: Vec<(&str, &[u8])> = vec![
        ("Accept", b"text/event-stream".as_slice()),
        ("Content-Type", b"application/json".as_slice()),
    ];
    if let Some(generation) = &request.generation {
        headers.push((GENERATION_HEADER, generation.as_bytes()));
    }
    let read = || -> io::Result<()> {
        http::write_request(&mut &socket, "POST", &request.target, &headers, body, true)?;
        let mut reader = BufReader::new(&socket);
        let head = http::read_head(&mut reader)?;
        let headers = head
            .headers
            .iter()
            .filter(|(name, _)| {
                !DROPPED_RESPONSE_HEADERS
                    .iter()
                    .any(|dropped| name.eq_ignore_ascii_case(dropped))
            })
            .map(|(name, value)| (name.clone(), String::from_utf8_lossy(value).into_owned()))
            .collect();
        let status = head.status;
        if !send_response_event(events, &ResponseEvent::Head { status, headers }) {
            return Ok(());
        }
        let mut body = http::body(reader, &head, "POST")?;
        let mut chunk = vec![0; CHUNK_SIZE];
        while pulled.recv().is_ok() {
            let read = body.read(&mut chunk)?;
            if read == 0 {
                send_response_event(events, &ResponseEvent::End);
                break;
            }
            let data = InvokeResponseBody::Raw(chunk[..read].to_vec());
            if events.send(data).is_err() {
                break;
            }
        }
        Ok(())
    };
    read().map_err(|err| err.to_string())
}

/// Reports whether target, a path with its query, is a streamed route of
/// the API at api_path, with no query parameter but the namespace.
fn is_streamed_target(target: &str, api_path: &str) -> bool {
    let (path, query) = target.split_once('?').unwrap_or((target, ""));
    let mut parameters = query.split('&').filter(|parameter| !parameter.is_empty());
    let namespace = parameters.next().is_none_or(|parameter| {
        NAMESPACE_PARAMETERS.contains(&parameter.split('=').next().unwrap_or_default())
    });
    namespace
        && parameters.next().is_none()
        && policy::is_api_route(path, api_path, STREAMED_ROUTES)
}

/// Sends event as JSON on events, and reports whether the page still
/// listens.
fn send_response_event(events: &Channel, event: &ResponseEvent) -> bool {
    let json = serde_json::to_string(event).expect("an event is JSON");
    events.send(InvokeResponseBody::Json(json)).is_ok()
}

/// Relays the WebSocket of request between outgoing and events until it
/// closes, and returns the close frame of the server, if any.
fn relay_messages(
    streams: &Streams,
    locator: &Locator,
    id: u32,
    request: &StreamRequest,
    outgoing: Receiver<Outgoing>,
    events: &Channel<StreamEvent>,
) -> Result<Option<CloseFrame>, String> {
    let socket = locator.connect().map_err(|err| err.0)?.socket;
    if !streams.attach(id, &socket).map_err(|err| err.to_string())? {
        return Ok(None);
    }
    let mut handshake = format!("ws://localhost{}", request.target)
        .into_client_request()
        .map_err(|err| err.to_string())?;
    if let Some(generation) = &request.generation {
        handshake
            .headers_mut()
            .insert(GENERATION_HEADER, generation.clone());
    }
    let writer = socket.try_clone().map_err(|err| err.to_string())?;
    let (mut reader, _) = tungstenite::client(handshake, socket).map_err(|err| err.to_string())?;
    // The writer has a WebSocket of its own on the same connection, so that
    // a page sends while the reader waits. The server sends no pings to
    // answer; only the reader's answer to a close frame shares the
    // connection.
    thread::spawn(move || {
        write_messages(
            WebSocket::from_raw_socket(writer, Role::Client, None),
            outgoing,
        )
    });
    let _ = events.send(StreamEvent::Open);
    loop {
        match reader.read() {
            Ok(Message::Text(text)) => {
                let message = StreamEvent::Message {
                    data: text.as_str().to_owned(),
                };
                if events.send(message).is_err() {
                    return Ok(None);
                }
            }
            Ok(Message::Close(frame)) => {
                let _ = reader.flush();
                return Ok(frame);
            }
            // The terminal sends text only.
            Ok(_) => {}
            Err(err) => return Err(err.to_string()),
        }
    }
}

/// Sends what the page sends on writer, until the page closes the
/// WebSocket or the stream ends.
fn write_messages(mut writer: WebSocket<Socket>, outgoing: Receiver<Outgoing>) {
    while let Ok(message) = outgoing.recv() {
        match message {
            Outgoing::Text(text) => {
                if writer.send(Message::text(text)).is_err() {
                    return;
                }
            }
            Outgoing::Close(code, reason) => {
                let frame = CloseFrame {
                    code: code.into(),
                    reason: reason.into(),
                };
                let _ = writer.close(Some(frame));
                let _ = writer.flush();
                return;
            }
        }
    }
}

/// Reads the event stream format, a line at a time.
#[derive(Default)]
pub(super) struct EventParser {
    name: String,
    data: String,
    /// The last event ID buffer, which lasts across events.
    last_event_id: String,
}

impl EventParser {
    /// Takes line, without its end, and returns the event that it
    /// dispatches.
    pub(super) fn line(&mut self, line: &str) -> Option<StreamEvent> {
        if line.is_empty() {
            return self.dispatch();
        }
        let (field, value) = match line.split_once(':') {
            Some((field, value)) => (field, value.strip_prefix(' ').unwrap_or(value)),
            None => (line, ""),
        };
        match field {
            "event" => value.clone_into(&mut self.name),
            "data" => {
                self.data.push_str(value);
                self.data.push('\n');
            }
            "id" if !value.contains('\0') => value.clone_into(&mut self.last_event_id),
            // Comments, retry, and unknown fields.
            _ => {}
        }
        None
    }

    fn dispatch(&mut self) -> Option<StreamEvent> {
        let name = std::mem::take(&mut self.name);
        let mut data = std::mem::take(&mut self.data);
        // The last data line added a newline that is not data.
        data.pop()?;
        Some(StreamEvent::Event {
            name: if name.is_empty() {
                "message".to_owned()
            } else {
                name
            },
            data,
            last_event_id: self.last_event_id.clone(),
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn event_parser_reads_the_event_stream_format() {
        let mut parser = EventParser::default();
        let stream = ": comment\nretry: 10\nid: 7\nevent: control\ndata: {\"a\":\ndata:1}\n\ndata: plain\n\nevent: empty\n\n";

        let events: Vec<_> = stream
            .lines()
            .filter_map(|line| parser.line(line))
            .collect();

        assert_eq!(
            events,
            [
                StreamEvent::Event {
                    name: "control".to_owned(),
                    data: "{\"a\":\n1}".to_owned(),
                    last_event_id: "7".to_owned(),
                },
                StreamEvent::Event {
                    name: "message".to_owned(),
                    data: "plain".to_owned(),
                    last_event_id: "7".to_owned(),
                },
            ]
        );
        assert_eq!(
            serde_json::to_value(&events[0]).unwrap(),
            serde_json::json!({
                "kind": "event",
                "name": "control",
                "data": "{\"a\":\n1}",
                "lastEventId": "7",
            })
        );
    }

    #[test]
    fn streamed_targets_are_the_streamed_routes() {
        for target in [
            "/api/v1/node-connection-tests",
            "/api/v1/node-host-keys?namespace=ops",
            "/api/v1/node-host-keys?project=ops",
            "/api/v1/inventories/inv1/node-tests?namespace=",
            "/api/v1/workers/screens",
        ] {
            assert!(is_streamed_target(target, "/api/v1"), "{target}");
        }
        assert!(is_streamed_target(
            "/dagu/api/v1/node-host-keys",
            "/dagu/api/v1/"
        ));
        for target in [
            "/api/v1/node-connection-tests?namespace=a&namespace=b",
            "/api/v1/node-connection-tests?namespace=a&project=a",
            "/api/v1/node-connection-tests?remoteNode=web01",
            "/api/v1/node-connection-tests?project=a&x=1",
            "/api/v1/inventories//node-tests",
            "/api/v1/inventories/a/b/node-tests",
            "/api/v1/auth/login",
            "/api/v1/dags",
            "/api/v1/workers",
            "/node-connection-tests",
        ] {
            assert!(!is_streamed_target(target, "/api/v1"), "{target}");
        }
    }
}

#[cfg(all(test, unix))]
mod socket_tests {
    use std::time::Duration;

    use serde_json::{Value, json};

    use super::super::socket::testing::{Desktop, PROFILE, Received};
    use super::*;

    /// The label of the page of the tests.
    const PAGE: &str = "dagu-0";
    /// How long a test waits for the relay.
    const TIMEOUT: Duration = Duration::from_secs(5);
    const RESULT: &str = "event: result\ndata: {\"node\":\"web01\"}\n\n";
    const DONE: &str = "event: done\ndata: {}\n\n";

    /// Answers with each event in a chunk of its own.
    fn node_events(_: &Received) -> Vec<u8> {
        format!(
            "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n{:x}\r\n{RESULT}\r\n{:x}\r\n{DONE}\r\n0\r\n\r\n",
            RESULT.len(),
            DONE.len()
        )
        .into_bytes()
    }

    /// Answers with a body of many chunks.
    fn large(_: &Received) -> Vec<u8> {
        let body = "x".repeat(64 * CHUNK_SIZE);
        format!(
            "HTTP/1.1 200 OK\r\nContent-Length: {}\r\n\r\n{body}",
            body.len()
        )
        .into_bytes()
    }

    /// Answers too late for any test.
    fn silent(_: &Received) -> Vec<u8> {
        thread::sleep(Duration::from_secs(60));
        Vec::new()
    }

    /// What the page of a test receives.
    #[derive(Debug, PartialEq)]
    enum Message {
        Event(Value),
        Chunk(Vec<u8>),
    }

    /// A page that posted to path, as post_stream does.
    struct Page {
        streams: Arc<Streams>,
        id: u32,
        received: Receiver<InvokeResponseBody>,
        /// Receives once the relay ends.
        ended: Receiver<()>,
    }

    impl Page {
        fn post(desktop: &Desktop, path: &str) -> Self {
            let streams = Arc::new(Streams::default());
            let (pulls, pulled) = mpsc::sync_channel(1);
            let id = streams.reserve(PAGE, None, Some(pulls));
            let (sender, received) = mpsc::channel();
            let events = Channel::new(move |body| {
                let _ = sender.send(body);
                Ok(())
            });
            let headers = HashMap::from([(GENERATION_HEADER.to_owned(), "g1".to_owned())]);
            let url = format!("{}{path}", super::super::ORIGIN);
            let request = StreamRequest::new(&url, &headers).unwrap();
            let (locator, relaying) = (desktop.locator(), Arc::clone(&streams));
            let (end, ended) = mpsc::channel();
            thread::spawn(move || {
                let body = br#"{"nodes":["web01"]}"#;
                stream_response(&relaying, &locator, id, &request, body, &pulled, &events);
                let _ = end.send(());
            });
            Self {
                streams,
                id,
                received,
                ended,
            }
        }

        fn next(&self) -> Message {
            match self.received.recv_timeout(TIMEOUT).unwrap() {
                InvokeResponseBody::Json(json) => {
                    Message::Event(serde_json::from_str(&json).unwrap())
                }
                InvokeResponseBody::Raw(data) => Message::Chunk(data),
            }
        }

        fn pull(&self) {
            self.streams.pull(PAGE, self.id).unwrap();
        }

        fn close(&self) {
            self.streams.close(PAGE, self.id, None, String::new());
        }

        /// Waits for the relay to end, and returns what the page received
        /// that it did not read.
        fn end(self) -> Vec<InvokeResponseBody> {
            self.ended
                .recv_timeout(TIMEOUT)
                .expect("the relay did not end");
            self.received.try_iter().collect()
        }
    }

    #[test]
    fn post_stream_relays_the_head_then_a_chunk_per_pull() {
        let desktop = Desktop::new(PROFILE, node_events);
        let page = Page::post(&desktop, "/api/v1/node-connection-tests?project=ops");

        let Message::Event(head) = page.next() else {
            panic!("the head comes first");
        };
        assert_eq!(head["kind"], "head");
        assert_eq!(head["status"], 200);
        let headers = head["headers"].as_array().unwrap();
        assert!(headers.contains(&json!(["Content-Type", "text/event-stream"])));
        assert!(
            !headers
                .iter()
                .any(|header| header[0].as_str() == Some("Transfer-Encoding"))
        );
        let mut chunks = Vec::new();
        loop {
            page.pull();
            match page.next() {
                Message::Chunk(data) => chunks.push(String::from_utf8(data).unwrap()),
                Message::Event(event) => {
                    assert_eq!(event, json!({ "kind": "end" }));
                    break;
                }
            }
        }
        assert_eq!(chunks, [RESULT, DONE]);
        assert!(page.end().is_empty());

        let request = desktop.received.recv().unwrap();
        assert!(
            request
                .head
                .starts_with("POST /api/v1/node-connection-tests?project=ops "),
            "{}",
            request.head
        );
        for header in [
            "Accept: text/event-stream\r\n",
            "Content-Type: application/json\r\n",
            "dagu-desktop-generation: g1\r\n",
        ] {
            assert!(request.head.contains(header), "{}", request.head);
        }
        assert_eq!(request.body, br#"{"nodes":["web01"]}"#);
    }

    // A page that does not read holds the server back: the core reads a
    // chunk of the body for each pull, however much the server has sent.
    #[test]
    fn post_stream_reads_only_what_the_page_pulls() {
        let desktop = Desktop::new(PROFILE, large);
        let page = Page::post(&desktop, "/api/v1/inventories/inv1/node-tests");
        assert!(matches!(page.next(), Message::Event(head) if head["kind"] == "head"));

        for _ in 0..2 {
            page.pull();
            let Message::Chunk(data) = page.next() else {
                panic!("a pull reads a chunk");
            };
            assert!(!data.is_empty() && data.len() <= CHUNK_SIZE);
        }
        page.close();

        assert!(page.end().is_empty());
    }

    // A page that aborts while the server has not answered gets nothing
    // more, and the relay ends at once.
    #[test]
    fn post_stream_closes_before_the_response_starts() {
        let desktop = Desktop::new(PROFILE, silent);
        let page = Page::post(&desktop, "/api/v1/node-host-keys");
        while page.streams.open.lock().unwrap()[&page.id].socket.is_none() {
            thread::sleep(Duration::from_millis(5));
        }

        page.close();

        assert!(page.end().is_empty());
    }

    #[test]
    fn post_stream_refuses_other_routes() {
        let desktop = Desktop::new(PROFILE, node_events);
        let page = Page::post(&desktop, "/api/v1/dags?project=ops");

        let Message::Event(error) = page.next() else {
            panic!("a refusal is an event");
        };
        assert_eq!(error["kind"], "error");
        assert!(
            error["message"]
                .as_str()
                .unwrap()
                .contains("does not stream its response")
        );
        assert!(page.end().is_empty());
        assert!(desktop.received.try_recv().is_err());
    }
}
