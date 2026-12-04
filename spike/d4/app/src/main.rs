//! D4 spike: a Tauri v2 window that loads Dagu through a custom protocol
//! forwarded to a Unix socket, and relays SSE and WebSocket streams over
//! IPC. It measures, prints the results, and exits. Spike code only.

use std::collections::HashMap;
use std::io::{self, BufRead, BufReader, Write};
use std::net::Shutdown;
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering::SeqCst};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde_json::{json, Map, Value};
use tauri::http::{Request, Response};
use tauri::ipc::Channel;
use tauri::webview::PageLoadEvent;
use tauri::{AppHandle, Manager, RunEvent, State, Webview, WebviewUrl, WebviewWindowBuilder, WindowEvent};
use tungstenite::protocol::Role;
use tungstenite::{Message, WebSocket};

#[cfg(unix)]
type Stream = std::os::unix::net::UnixStream;
#[cfg(windows)]
type Stream = uds_windows::UnixStream;

const PROBE_JS: &str = include_str!("probe.js");
const MAIN: &str = "main";
const HOP_HEADERS: &[&str] = &[
    "connection", "keep-alive", "transfer-encoding", "upgrade", "host", "content-length", "te", "trailer",
    "proxy-connection",
];

fn connect() -> io::Result<Stream> {
    Stream::connect(std::env::var("D4_SOCK").expect("D4_SOCK"))
}

fn now_us() -> i64 {
    SystemTime::now().duration_since(UNIX_EPOCH).unwrap().as_micros() as i64
}

fn log(msg: &str) {
    eprintln!("[d4 {:.3}] {msg}", now_us() as f64 / 1e6);
}

fn e2s(e: impl std::fmt::Display) -> String {
    e.to_string()
}

// ---- HTTP/1.1 over the socket ----

struct Head {
    status: u16,
    headers: Vec<(String, String)>,
}

impl Head {
    fn get(&self, name: &str) -> Option<&str> {
        self.headers.iter().find(|(k, _)| k.eq_ignore_ascii_case(name)).map(|(_, v)| v.as_str())
    }
}

fn write_request(s: &mut Stream, method: &str, target: &str, headers: &[(String, String)], body: &[u8]) -> io::Result<()> {
    let mut head = format!("{method} {target} HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n");
    for (k, v) in headers {
        head.push_str(&format!("{k}: {v}\r\n"));
    }
    if !body.is_empty() || matches!(method, "POST" | "PUT" | "PATCH") {
        head.push_str(&format!("Content-Length: {}\r\n", body.len()));
    }
    head.push_str("\r\n");
    s.write_all(head.as_bytes())?;
    s.write_all(body)?;
    s.flush()
}

fn bad(msg: String) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, msg)
}

fn read_head<R: BufRead>(r: &mut R) -> io::Result<Head> {
    let mut line = String::new();
    r.read_line(&mut line)?;
    let status = line
        .split_whitespace()
        .nth(1)
        .and_then(|s| s.parse().ok())
        .ok_or_else(|| bad(format!("bad status line {line:?}")))?;
    let mut headers = Vec::new();
    loop {
        line.clear();
        if r.read_line(&mut line)? == 0 {
            return Err(bad("eof in headers".into()));
        }
        let l = line.trim_end();
        if l.is_empty() {
            break;
        }
        if let Some((k, v)) = l.split_once(':') {
            headers.push((k.trim().to_string(), v.trim().to_string()));
        }
    }
    Ok(Head { status, headers })
}

/// Hands each piece of the body to `sink` as it arrives; stops early when
/// `sink` returns false.
fn read_body<R: BufRead>(r: &mut R, head: &Head, mut sink: impl FnMut(&[u8]) -> bool) -> io::Result<()> {
    if head.get("transfer-encoding").is_some_and(|v| v.eq_ignore_ascii_case("chunked")) {
        let mut line = String::new();
        loop {
            line.clear();
            r.read_line(&mut line)?;
            let size = usize::from_str_radix(line.trim().split(';').next().unwrap_or(""), 16)
                .map_err(|_| bad(format!("bad chunk size {line:?}")))?;
            if size == 0 {
                loop {
                    line.clear();
                    if r.read_line(&mut line)? == 0 || line.trim().is_empty() {
                        return Ok(());
                    }
                }
            }
            let mut buf = vec![0; size];
            r.read_exact(&mut buf)?;
            line.clear();
            r.read_line(&mut line)?;
            if !sink(&buf) {
                return Ok(());
            }
        }
    }
    let mut remaining = head.get("content-length").and_then(|v| v.parse::<usize>().ok());
    let mut buf = vec![0u8; 64 * 1024];
    loop {
        if remaining == Some(0) {
            return Ok(());
        }
        let want = remaining.map_or(buf.len(), |n| n.min(buf.len()));
        let n = r.read(&mut buf[..want])?;
        if n == 0 {
            return Ok(());
        }
        if let Some(rem) = remaining.as_mut() {
            *rem -= n;
        }
        if !sink(&buf[..n]) {
            return Ok(());
        }
    }
}

fn get_json(target: &str) -> Value {
    let run = || -> io::Result<Value> {
        let mut s = connect()?;
        write_request(&mut s, "GET", target, &[], &[])?;
        let mut r = BufReader::new(s);
        let head = read_head(&mut r)?;
        let mut body = Vec::new();
        read_body(&mut r, &head, |b| {
            body.extend_from_slice(b);
            true
        })?;
        serde_json::from_slice(&body).map_err(io::Error::other)
    };
    run().unwrap_or_else(|e| json!({ "error": e.to_string() }))
}

/// Forwards one custom-protocol request over the socket and returns the
/// whole response, as the protocol handler requires.
fn forward(req: &Request<Vec<u8>>) -> io::Result<Response<Vec<u8>>> {
    let target = req.uri().path_and_query().map_or("/", |p| p.as_str()).to_string();
    let headers: Vec<(String, String)> = req
        .headers()
        .iter()
        .filter(|(k, _)| !HOP_HEADERS.contains(&k.as_str()))
        .filter_map(|(k, v)| v.to_str().ok().map(|v| (k.as_str().to_string(), v.to_string())))
        .collect();
    let mut s = connect()?;
    write_request(&mut s, req.method().as_str(), &target, &headers, req.body())?;
    let mut r = BufReader::new(s);
    let head = read_head(&mut r)?;
    let mut body = Vec::new();
    read_body(&mut r, &head, |b| {
        body.extend_from_slice(b);
        true
    })?;
    let mut resp = Response::builder().status(head.status);
    for (k, v) in &head.headers {
        if !HOP_HEADERS.contains(&k.to_ascii_lowercase().as_str()) {
            resp = resp.header(k, v);
        }
    }
    resp.body(body).map_err(io::Error::other)
}

// ---- Stream registry: every relayed stream belongs to one webview ----

struct Entry {
    label: String,
    closer: Stream,
    ws: Option<Arc<Mutex<WebSocket<Stream>>>>,
}

#[derive(Default)]
struct Streams {
    next: AtomicU32,
    map: Mutex<HashMap<u32, Entry>>,
}

impl Streams {
    fn add(&self, e: Entry) -> u32 {
        let id = self.next.fetch_add(1, SeqCst) + 1;
        self.map.lock().unwrap().insert(id, e);
        id
    }

    fn close(&self, id: u32) {
        if let Some(e) = self.map.lock().unwrap().remove(&id) {
            let _ = e.closer.shutdown(Shutdown::Both);
        }
    }

    fn close_for(&self, label: &str) -> usize {
        let mut map = self.map.lock().unwrap();
        let ids: Vec<u32> = map.iter().filter(|(_, e)| e.label == label).map(|(id, _)| *id).collect();
        for id in &ids {
            if let Some(e) = map.remove(id) {
                let _ = e.closer.shutdown(Shutdown::Both);
            }
        }
        ids.len()
    }
}

#[derive(Default)]
struct Probe {
    results: Mutex<Map<String, Value>>,
    requests: AtomicU32,
    send_errors: AtomicU32,
    page1_seen: AtomicBool,
    finished: AtomicBool,
}

fn record(app: &AppHandle, key: &str, value: Value) {
    log(&format!("{key}: {value}"));
    app.state::<Probe>().results.lock().unwrap().insert(key.to_string(), value);
}

// ---- IPC commands ----

#[tauri::command(async)]
fn sse_open(webview: Webview, streams: State<'_, Streams>, path: String, on_event: Channel<Value>) -> Result<u32, String> {
    let mut s = connect().map_err(e2s)?;
    write_request(&mut s, "GET", &path, &[("Accept".into(), "text/event-stream".into())], &[]).map_err(e2s)?;
    let closer = s.try_clone().map_err(e2s)?;
    let id = streams.add(Entry { label: webview.label().to_string(), closer, ws: None });
    let app = webview.app_handle().clone();
    thread::spawn(move || {
        let mut r = BufReader::new(s);
        let result = read_head(&mut r).and_then(|head| {
            let _ = on_event.send(json!({ "type": "open", "status": head.status }));
            read_body(&mut r, &head, |chunk| {
                let sent = on_event.send(json!({ "type": "data", "data": String::from_utf8_lossy(chunk) }));
                if sent.is_err() {
                    app.state::<Probe>().send_errors.fetch_add(1, SeqCst);
                }
                sent.is_ok()
            })
        });
        let _ = on_event.send(json!({ "type": "end", "error": result.err().map(e2s) }));
        app.state::<Streams>().close(id);
    });
    Ok(id)
}

#[tauri::command(async)]
fn ws_open(webview: Webview, streams: State<'_, Streams>, path: String, on_message: Channel<Value>) -> Result<u32, String> {
    let s = connect().map_err(e2s)?;
    let closer = s.try_clone().map_err(e2s)?;
    let writer = s.try_clone().map_err(e2s)?;
    let (mut reader, _) = tungstenite::client(format!("ws://localhost{path}"), s).map_err(e2s)?;
    let writer = Arc::new(Mutex::new(WebSocket::from_raw_socket(writer, Role::Client, None)));
    let id = streams.add(Entry { label: webview.label().to_string(), closer, ws: Some(writer) });
    let _ = on_message.send(json!({ "type": "open" }));
    let app = webview.app_handle().clone();
    thread::spawn(move || {
        loop {
            let msg = match reader.read() {
                Ok(Message::Text(t)) => json!({ "type": "text", "data": t.as_str() }),
                Ok(Message::Binary(b)) => json!({ "type": "binary", "len": b.len() }),
                Ok(Message::Close(_)) | Err(_) => break,
                Ok(_) => continue,
            };
            if on_message.send(msg).is_err() {
                app.state::<Probe>().send_errors.fetch_add(1, SeqCst);
                break;
            }
        }
        let _ = on_message.send(json!({ "type": "end" }));
        app.state::<Streams>().close(id);
    });
    Ok(id)
}

#[tauri::command(async)]
fn ws_send(streams: State<'_, Streams>, id: u32, data: String) -> Result<(), String> {
    let writer = streams.map.lock().unwrap().get(&id).and_then(|e| e.ws.clone()).ok_or("no such socket")?;
    let mut ws = writer.lock().unwrap();
    ws.send(Message::text(data)).map_err(e2s)
}

#[tauri::command(async)]
fn note(msg: String) {
    log(&msg);
}

#[tauri::command(async)]
fn stream_close(streams: State<'_, Streams>, id: u32) {
    streams.close(id);
}

#[tauri::command(async)]
fn phase(webview: Webview, name: String, data: Value) {
    let app = webview.app_handle().clone();
    let probe = app.state::<Probe>();
    let name = if name == "page1-ready" && probe.page1_seen.swap(true, SeqCst) {
        record(&app, "sessionStorageLost", json!(true));
        "page2-ready".to_string()
    } else {
        name
    };
    record(&app, &name, data);
    match name.as_str() {
        "page1-ready" => {
            thread::spawn(move || {
                thread::sleep(Duration::from_millis(300));
                record(&app, "statsBeforeReload", get_json("/__probe/stats"));
                let _ = webview.eval("location.reload()");
            });
        }
        "page2-ready" => {
            thread::spawn(move || {
                thread::sleep(Duration::from_millis(300));
                let stats = get_json("/__probe/stats");
                let hook_at = app.state::<Probe>().results.lock().unwrap().get("reloadHook").and_then(|v| v["at"].as_i64());
                if let Some(at) = hook_at {
                    record(&app, "reloadCloseLatencyMs", close_latency(&stats, at));
                }
                record(&app, "statsAfterReload", stats);
                if let Some(w) = app.get_webview_window(MAIN) {
                    let _ = w.close();
                }
            });
        }
        "fail" => finish(&app),
        _ => {}
    }
}

/// Milliseconds from `since` to the last stream close the server saw.
fn close_latency(stats: &Value, since: i64) -> Value {
    let max = stats["closes"]
        .as_array()
        .into_iter()
        .flatten()
        .filter_map(|c| c["at"].as_i64())
        .max();
    json!(max.map(|at| (at - since) as f64 / 1000.0))
}

fn on_window_destroyed(app: AppHandle) {
    thread::spawn(move || {
        // Leave the streams alone for a second to see whether anything
        // closes them without the hook.
        thread::sleep(Duration::from_secs(1));
        record(&app, "statsAfterCloseWithoutHook", get_json("/__probe/stats"));
        record(&app, "sendErrorsAfterClose", json!(app.state::<Probe>().send_errors.load(SeqCst)));
        let at = now_us();
        let n = app.state::<Streams>().close_for(MAIN);
        record(&app, "closeHook", json!({ "closed": n, "at": at }));
        thread::sleep(Duration::from_millis(300));
        let stats = get_json("/__probe/stats");
        record(&app, "windowCloseLatencyMs", close_latency(&stats, at));
        record(&app, "statsAfterClose", stats);
        finish(&app);
    });
}

fn finish(app: &AppHandle) {
    let probe = app.state::<Probe>();
    if probe.finished.swap(true, SeqCst) {
        return;
    }
    let mut results = probe.results.lock().unwrap().clone();
    results.insert("platform".into(), json!({ "os": std::env::consts::OS, "arch": std::env::consts::ARCH }));
    results.insert("forwardedRequests".into(), json!(probe.requests.load(SeqCst)));
    results.insert("webviewVersion".into(), json!(tauri::webview_version().ok()));
    let all = Value::Object(results.clone());
    let p = |ptr: &str| all.pointer(ptr).cloned().unwrap_or(Value::Null);
    let lt = |ptr: &str, max: f64| p(ptr).as_f64().is_some_and(|v| v < max);
    let checks = json!({
        "uiLoaded": p("/page1-ready/ui/rendered") == json!(true) && p("/page1-ready/ui/apiStatus") == json!(200),
        "sseLatency": p("/page1-ready/sse/latencyMs/n") == json!(200) && lt("/page1-ready/sse/latencyMs/p95", 50.0),
        "wsLatency": p("/page1-ready/ws/echoRttMs/n") == json!(200) && lt("/page1-ready/ws/echoRttMs/p95", 50.0),
        "daguStream": p("/page1-ready/sse/daguStream/ok") == json!(true),
        "explicitClose": p("/page1-ready/sse/explicitClose/ok") == json!(true) && p("/page1-ready/ws/explicitClose/ok") == json!(true),
        "reloadCloses": p("/statsAfterReload/sseOpen") == json!(1) && p("/statsAfterReload/wsOpen") == json!(1),
        "windowCloses": p("/statsAfterClose/sseOpen") == json!(0) && p("/statsAfterClose/wsOpen") == json!(0),
    });
    let pass = checks.as_object().unwrap().values().all(|v| v == &json!(true));
    results.insert("checks".into(), checks);
    results.insert("pass".into(), json!(pass));
    let text = serde_json::to_string_pretty(&Value::Object(results)).unwrap();
    println!("D4-RESULT\n{text}");
    if let Ok(path) = std::env::var("D4_OUT") {
        let _ = std::fs::write(path, &text);
    }
    app.exit(if pass { 0 } else { 1 });
}

fn main() {
    let app = tauri::Builder::default()
        .manage(Streams::default())
        .manage(Probe::default())
        .register_asynchronous_uri_scheme_protocol("dagu", |ctx, req, responder| {
            let app = ctx.app_handle().clone();
            thread::spawn(move || {
                app.state::<Probe>().requests.fetch_add(1, SeqCst);
                let resp = forward(&req).unwrap_or_else(|e| {
                    log(&format!("forward {} failed: {e}", req.uri()));
                    Response::builder().status(502).body(e.to_string().into_bytes()).unwrap()
                });
                responder.respond(resp);
            });
        })
        .on_page_load(|webview, payload| {
            log(&format!("page load {:?} {}", payload.event(), payload.url()));
            if matches!(payload.event(), PageLoadEvent::Started) {
                let at = now_us();
                let n = webview.state::<Streams>().close_for(webview.label());
                if n > 0 {
                    record(webview.app_handle(), "reloadHook", json!({ "closed": n, "at": at }));
                }
            }
        })
        .on_window_event(|window, event| {
            if matches!(event, WindowEvent::Destroyed) && window.label() == MAIN {
                log("window destroyed");
                on_window_destroyed(window.app_handle().clone());
            }
        })
        .invoke_handler(tauri::generate_handler![sse_open, ws_open, ws_send, stream_close, note, phase])
        .setup(|app| {
            let handle = app.handle().clone();
            thread::spawn(move || {
                thread::sleep(Duration::from_secs(240));
                log("watchdog: timed out");
                record(&handle, "timedOut", json!(true));
                finish(&handle);
                thread::sleep(Duration::from_secs(5));
                std::process::exit(3);
            });
            let skip: Vec<String> = std::env::var("D4_SKIP")
                .unwrap_or_default()
                .split(',')
                .filter(|s| !s.is_empty())
                .map(str::to_string)
                .collect();
            let script = format!("window.__d4skip = {};\n{PROBE_JS}", json!(skip));
            let url = if cfg!(windows) { "https://dagu.localhost/" } else { "dagu://localhost/" };
            let builder = WebviewWindowBuilder::new(app, MAIN, WebviewUrl::CustomProtocol(url.parse()?))
                .title("D4 probe")
                .inner_size(1280.0, 800.0)
                .initialization_script(&script);
            #[cfg(windows)]
            let builder = builder.use_https_scheme(true);
            builder.build()?;
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("build app");
    app.run(|_, event| {
        if let RunEvent::ExitRequested { code: None, api, .. } = event {
            api.prevent_exit();
        }
    });
}
