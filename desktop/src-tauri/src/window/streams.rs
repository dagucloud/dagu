// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The stream adapter: server-sent events and WebSockets of the window's
//! pages, relayed between the local socket and a Tauri channel, since the
//! custom protocol cannot stream (RFC 033 §Desktop window).
//!
//! ```text
//! page --- open_event_source / open_web_socket ---> relay thread ---> socket
//!   ^                                                   |
//!   +------------- channel: StreamEvent ----------------+
//! ```
//!
//! The core closes the streams of a page when the page closes them, when it
//! starts loading another page, and when its window closes; nothing else
//! tells the core that a page went away.

use std::collections::HashMap;
use std::io::{self, BufRead, BufReader};
use std::net::Shutdown;
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::mpsc::{self, Receiver, Sender};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;

use serde::Serialize;
use tauri::http::HeaderValue;
use tauri::ipc::Channel;
use tauri::{State, Url, Webview};
use tungstenite::Message;
use tungstenite::client::IntoClientRequest;
use tungstenite::protocol::frame::CloseFrame;
use tungstenite::protocol::{Role, WebSocket};

use super::http;
use super::os::Socket;
use super::socket::Locator;

/// The header that carries the generation a page pinned (Spec 110,
/// Generation), the only header a page passes to a stream.
const GENERATION_HEADER: &str = "dagu-desktop-generation";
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
}

enum Outgoing {
    Text(String),
    Close(u16, String),
}

/// A stream request of a page.
struct StreamRequest {
    /// The path and query of the stream.
    target: String,
    generation: Option<HeaderValue>,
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
    let id = streams.reserve(webview.label(), None);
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
    let id = streams.reserve(webview.label(), Some(sender));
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
    fn reserve(&self, webview: &str, outgoing: Option<Sender<Outgoing>>) -> u32 {
        let id = self.next.fetch_add(1, Ordering::Relaxed);
        let entry = Entry {
            webview: webview.to_owned(),
            socket: None,
            outgoing,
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
    fn new(url: &str, headers: &HashMap<String, String>) -> Result<Self, String> {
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
struct EventParser {
    name: String,
    data: String,
    /// The last event ID buffer, which lasts across events.
    last_event_id: String,
}

impl EventParser {
    /// Takes line, without its end, and returns the event that it
    /// dispatches.
    fn line(&mut self, line: &str) -> Option<StreamEvent> {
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
}
