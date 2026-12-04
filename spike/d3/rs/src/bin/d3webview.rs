// Spike D3 WebView2 probe: does a wry custom protocol served at
// https://dagu.localhost intercept requests from every source?
use std::collections::BTreeMap;
use std::io::Read;
use std::net::TcpListener;
use std::sync::{Arc, Mutex};
use std::{thread, time::Duration};

use tao::event::Event;
use tao::event_loop::{ControlFlow, EventLoopBuilder};
use tao::window::WindowBuilder;
use webview2_com::Microsoft::Web::WebView2::Win32::ICoreWebView2_22;
use windows_core::Interface;
use wry::http::{header::CONTENT_TYPE, Response};
use wry::{WebViewBuilder, WebViewBuilderExtWindows, WebViewExtWindows};

enum UserEvent {
    Done,
    Timeout,
}

// Sources that must reach the protocol handler.
const EXPECTED: &[&str] = &[
    "page-fetch",
    "xhr",
    "img",
    "iframe",
    "dedicated-worker",
    "dedicated-import",
    "nested-worker",
    "shared-worker",
    "sw-registered",
    "page-via-sw",
    "service-worker",
];

const INDEX: &str = r#"<!doctype html><meta charset="utf-8"><title>d3</title>
<body><iframe src="/frame.html"></iframe><script src="/main.js"></script></body>"#;

const FRAME: &str = r#"<!doctype html><meta charset="utf-8"><script>
fetch('/probe?src=iframe').then(r => r.text()).then(t => parent.postMessage(['iframe', t], '*'), e => parent.postMessage(['iframe', 'ERR ' + e], '*'));
</script>"#;

const MAIN: &str = r#"
const report = (k, v) => fetch('/result?k=' + encodeURIComponent(k) + '&v=' + encodeURIComponent(v)).catch(() => {});
const get = async (src) => { try { const r = await fetch('/probe?src=' + src); return await r.text(); } catch (e) { return 'ERR ' + e; } };
const sleep = ms => new Promise(r => setTimeout(r, ms));
window.addEventListener('message', e => report(e.data[0], e.data[1]));
(async () => {
  report('phase', 'A');
  report('page-fetch', await get('page-fetch'));
  const x = new XMLHttpRequest(); x.open('GET', '/probe?src=xhr');
  x.onload = () => report('xhr', x.responseText); x.onerror = () => report('xhr', 'ERR'); x.send();
  const img = new Image(); img.onload = () => report('img', 'ok:img'); img.onerror = () => report('img', 'ERR'); img.src = '/probe.svg?src=img';
  const w = new Worker('/dedicated.js'); w.onmessage = e => report(e.data[0], e.data[1]); w.onerror = e => report('dedicated-worker', 'ERR ' + e.message);
  try { const s = new SharedWorker('/shared.js'); s.port.onmessage = e => report('shared-worker', e.data); s.onerror = e => report('shared-worker', 'ERR ' + e.message); s.port.start(); } catch (e) { report('shared-worker', 'ERR ' + e); }
  navigator.sendBeacon('/probe?src=beacon', 'x');
  try {
    await navigator.serviceWorker.register('/sw.js');
    await navigator.serviceWorker.ready;
    if (!navigator.serviceWorker.controller) {
      await new Promise(r => navigator.serviceWorker.addEventListener('controllerchange', r, { once: true }));
    }
    report('sw-registered', 'ok:sw-registered');
    report('page-via-sw', await get('page-via-sw'));
    navigator.serviceWorker.onmessage = e => report('service-worker', e.data);
    navigator.serviceWorker.controller.postMessage('go');
  } catch (e) { report('sw-registered', 'ERR ' + e); }
  await sleep(2000);
  report('phase', 'B nested worker');
  w.postMessage('nested');
  await sleep(2500);
  report('phase', 'C websocket');
  try { const ws = new WebSocket('wss://dagu.localhost/ws'); ws.onopen = () => report('websocket', 'open'); ws.onerror = () => report('websocket', 'error'); } catch (e) { report('websocket', 'ERR ' + e); }
  await sleep(2500);
  report('done', '1');
})();
"#;

const DEDICATED: &str = r#"
const get = async (src) => { try { const r = await fetch('/probe?src=' + src); return await r.text(); } catch (e) { return 'ERR ' + e; } };
try { importScripts('/imported.js'); } catch (e) { postMessage(['dedicated-import', 'ERR ' + e]); }
get('dedicated-worker').then(t => postMessage(['dedicated-worker', t]));
onmessage = e => {
  if (e.data !== 'nested') return;
  postMessage(['nested-worker-supported', typeof Worker]);
  try {
    const n = new Worker('/nested.js');
    n.onmessage = ev => postMessage(['nested-worker', ev.data]);
    n.onerror = ev => { postMessage(['nested-worker', 'ERR onerror ' + (ev.message || '')]); ev.preventDefault(); };
  } catch (err) { postMessage(['nested-worker', 'ERR ' + err]); }
};
"#;

const IMPORTED: &str = "postMessage(['dedicated-import', 'ok:dedicated-import']);";

const NESTED: &str = r#"fetch('/probe?src=nested-worker').then(r => r.text()).then(t => postMessage(t), e => postMessage('ERR ' + e));"#;

const SHARED: &str = r#"
onconnect = e => { const port = e.ports[0];
  fetch('/probe?src=shared-worker').then(r => r.text()).then(t => port.postMessage(t), err => port.postMessage('ERR ' + err)); };
"#;

const SW: &str = r#"
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', e => e.waitUntil(self.clients.claim()));
self.addEventListener('fetch', e => { if (new URL(e.request.url).pathname === '/probe') e.respondWith(fetch(e.request)); });
self.addEventListener('message', async e => {
  try { const r = await fetch('/probe?src=service-worker'); e.source.postMessage(await r.text()); }
  catch (err) { e.source.postMessage('ERR ' + err); }
});
"#;

const SVG: &str = r#"<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>"#;

fn now_ms() -> u128 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap()
        .as_millis()
        % 100_000_000
}

fn decode(s: &str) -> String {
    let b = s.as_bytes();
    let mut out = Vec::new();
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'%' && i + 2 < b.len() {
            if let Ok(v) = u8::from_str_radix(&s[i + 1..i + 3], 16) {
                out.push(v);
                i += 3;
                continue;
            }
        }
        out.push(if b[i] == b'+' { b' ' } else { b[i] });
        i += 1;
    }
    String::from_utf8_lossy(&out).into_owned()
}

fn param<'a>(query: &'a str, key: &str) -> &'a str {
    query
        .split('&')
        .find_map(|kv| kv.strip_prefix(key).and_then(|r| r.strip_prefix('=')))
        .unwrap_or("")
}

fn route(path: &str, query: &str) -> (&'static str, String) {
    match path {
        "/" | "/index.html" => ("text/html", INDEX.into()),
        "/frame.html" => ("text/html", FRAME.into()),
        "/main.js" => ("text/javascript", MAIN.into()),
        "/dedicated.js" => ("text/javascript", DEDICATED.into()),
        "/imported.js" => ("text/javascript", IMPORTED.into()),
        "/nested.js" => ("text/javascript", NESTED.into()),
        "/shared.js" => ("text/javascript", SHARED.into()),
        "/sw.js" => ("text/javascript", SW.into()),
        "/probe.svg" => ("image/svg+xml", SVG.into()),
        "/probe" => ("text/plain", format!("ok:{}", param(query, "src"))),
        _ => ("text/plain", String::new()),
    }
}

// escape_listeners accept what leaves WebView2 for dagu.localhost:443, which
// Chromium resolves to loopback.
fn escape_listeners() {
    for addr in ["127.0.0.1:443", "[::1]:443"] {
        match TcpListener::bind(addr) {
            Ok(l) => {
                println!("ESCAPE_LISTENER {addr}");
                thread::spawn(move || {
                    for conn in l.incoming().flatten() {
                        let mut buf = [0u8; 512];
                        let n = (&conn).read(&mut buf).unwrap_or(0);
                        println!(
                            "{} ESCAPE {addr} from {:?}: {n} bytes, tls_handshake={}",
                            now_ms(),
                            conn.peer_addr(),
                            n > 0 && buf[0] == 0x16
                        );
                    }
                });
            }
            Err(e) => println!("ESCAPE_LISTENER {addr} unavailable: {e}"),
        }
    }
}

fn main() -> wry::Result<()> {
    println!(
        "webview2_runtime={}",
        wry::webview_version().unwrap_or_else(|e| format!("err:{e}"))
    );
    escape_listeners();

    let event_loop = EventLoopBuilder::<UserEvent>::with_user_event().build();
    // The protocol handler must be Sync.
    let proxy = Mutex::new(event_loop.create_proxy());
    let timeout = event_loop.create_proxy();
    let window = WindowBuilder::new()
        .with_title("d3webview")
        .build(&event_loop)
        .expect("window");

    let results: Arc<Mutex<BTreeMap<String, String>>> = Arc::default();
    let handler_results = results.clone();
    let webview = WebViewBuilder::new()
        .with_https_scheme(true)
        .with_custom_protocol("dagu".into(), move |_id, req| {
            let uri = req.uri().clone();
            println!("{} INTERCEPTED {} {}", now_ms(), req.method(), uri);
            let path = uri.path().to_string();
            let query = uri.query().unwrap_or("").to_string();
            if path == "/result" {
                let k = decode(param(&query, "k"));
                let v = decode(param(&query, "v"));
                println!("{} RESULT {k} = {v}", now_ms());
                handler_results.lock().unwrap().insert(k.clone(), v);
                if k == "done" {
                    let _ = proxy.lock().unwrap().send_event(UserEvent::Done);
                }
            }
            let (ctype, body) = route(&path, &query);
            Response::builder()
                .header(CONTENT_TYPE, ctype)
                .header("Cache-Control", "no-store")
                .body(body.into_bytes())
                .unwrap()
                .map(Into::into)
        })
        .with_url("dagu://localhost/")
        .build(&window)?;

    let has_22 = webview.webview().cast::<ICoreWebView2_22>().is_ok();
    println!("ICoreWebView2_22={has_22}");

    thread::spawn(move || {
        thread::sleep(Duration::from_secs(90));
        let _ = timeout.send_event(UserEvent::Timeout);
    });

    event_loop.run(move |event, _, control_flow| {
        *control_flow = ControlFlow::Wait;
        let timed_out = match event {
            Event::UserEvent(UserEvent::Done) => false,
            Event::UserEvent(UserEvent::Timeout) => true,
            _ => return,
        };
        let results = results.lock().unwrap();
        let mut failed = timed_out;
        for k in EXPECTED {
            let v = results.get(*k).cloned().unwrap_or_else(|| "MISSING".into());
            let ok = v.starts_with("ok:");
            failed |= !ok;
            println!("SUMMARY {k}: {} ({v})", if ok { "intercepted" } else { "FAILED" });
        }
        println!(
            "SUMMARY websocket: {} (not covered by WebResourceRequested)",
            results.get("websocket").cloned().unwrap_or_else(|| "no event".into())
        );
        println!("SUMMARY timed_out={timed_out} ICoreWebView2_22={has_22}");
        std::process::exit(if failed { 1 } else { 0 });
    });
}
