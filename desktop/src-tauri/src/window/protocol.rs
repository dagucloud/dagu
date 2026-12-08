// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The custom protocol of the window. The core sends each request of a page
//! to the server over a checked connection to the local socket, and answers
//! the page with the whole response (RFC 033 §Desktop window).

use std::io::{self, BufReader, Read};

use tauri::http::header::{ACCEPT, CONTENT_SECURITY_POLICY, CONTENT_TYPE};
use tauri::http::{HeaderValue, Method, Request, Response, StatusCode};

use super::http;
use super::os::Socket;
use super::policy;
use super::socket::{Locator, Unavailable};

/// Request headers that the core does not forward: those of the page's
/// connection, and Accept-Encoding, so that the server sends bodies as they
/// are.
const DROPPED_REQUEST_HEADERS: &[&str] = &[
    "accept-encoding",
    "connection",
    "content-length",
    "host",
    "keep-alive",
    "proxy-connection",
    "te",
    "trailer",
    "transfer-encoding",
    "upgrade",
];
/// Response headers of the connection to the socket, not of the response.
const DROPPED_RESPONSE_HEADERS: &[&str] = &[
    "connection",
    "content-length",
    "keep-alive",
    "proxy-connection",
    "trailer",
    "transfer-encoding",
    "upgrade",
];
/// The routes under the API path that take a password or issue a token.
/// The server serves them on the socket; the core refuses them, so that no
/// password or token passes through the window (Spec 110, Desktop User).
/// `*` stands for one path segment.
const REFUSED_ROUTES: &[&str] = &[
    "/api-keys",
    "/auth/change-password",
    "/auth/login",
    "/auth/setup",
    "/desktop/bind",
    "/desktop/setup",
    "/users",
    "/users/*/reset-password",
];
const REFUSED: &str = "The Dagu Desktop window does not take passwords or issue tokens. Open Dagu in your browser for this.";

/// The response to a request of a page of the window, with what the window
/// shows when the request loads a document.
pub(super) struct Answer {
    pub(super) response: Response<Vec<u8>>,
    /// None for a request that loads no document, such as an API call.
    pub(super) shows: Option<Shown>,
}

/// What a document that the window loads shows.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Shown {
    Dagu,
    /// The page that says Dagu is not available.
    Unavailable,
}

/// Answers request, a request of a page of the window.
pub(super) fn answer(locator: &Locator, request: &Request<Vec<u8>>) -> Answer {
    let (mut response, shown) = match respond(locator, request) {
        Ok(response) => (response, Shown::Dagu),
        Err(reason) => (unavailable(request, &reason), Shown::Unavailable),
    };
    response.headers_mut().insert(
        CONTENT_SECURITY_POLICY,
        HeaderValue::from_static(policy::CONTENT_SECURITY_POLICY),
    );
    Answer {
        response,
        shows: loads_document(request).then_some(shown),
    }
}

/// Returns the response to request, before the policy headers, or why Dagu
/// cannot answer it.
fn respond(
    locator: &Locator,
    request: &Request<Vec<u8>>,
) -> Result<Response<Vec<u8>>, Unavailable> {
    let connection = locator.connect()?;
    let path = request.uri().path();
    let base_path = connection.base_path.trim_end_matches('/');
    if request.method() == Method::GET && path == "/" && !base_path.is_empty() {
        return Ok(to_base_path(base_path));
    }
    if is_refused(request.method(), path, &connection.api_path) {
        return Ok(json_error(StatusCode::FORBIDDEN, "forbidden", REFUSED));
    }
    forward(connection.socket, request)
        .map_err(|err| Unavailable(format!("Dagu did not answer: {err}")))
}

/// Sends request to the server on socket and returns the whole response.
fn forward(socket: Socket, request: &Request<Vec<u8>>) -> io::Result<Response<Vec<u8>>> {
    let method = request.method().as_str();
    let target = request
        .uri()
        .path_and_query()
        .map_or("/", |target| target.as_str());
    let headers: Vec<(&str, &[u8])> = request
        .headers()
        .iter()
        .filter(|(name, _)| !DROPPED_REQUEST_HEADERS.contains(&name.as_str()))
        .map(|(name, value)| (name.as_str(), value.as_bytes()))
        .collect();
    http::write_request(&mut &socket, method, target, &headers, request.body(), true)?;
    let mut reader = BufReader::new(&socket);
    let head = http::read_head(&mut reader)?;
    let mut body = Vec::new();
    http::body(&mut reader, &head, method)?.read_to_end(&mut body)?;
    let mut response = Response::builder().status(head.status);
    for (name, value) in &head.headers {
        if !DROPPED_RESPONSE_HEADERS
            .iter()
            .any(|dropped| name.eq_ignore_ascii_case(dropped))
        {
            response = response.header(name.as_str(), value.as_slice());
        }
    }
    response.body(body).map_err(io::Error::other)
}

/// Reports whether a request with method for path is for a refused route
/// of the API at api_path.
fn is_refused(method: &Method, path: &str, api_path: &str) -> bool {
    if method != Method::POST {
        return false;
    }
    let Some(route) = path.strip_prefix(api_path.trim_end_matches('/')) else {
        return false;
    };
    let route = route.strip_suffix('/').unwrap_or(route);
    REFUSED_ROUTES.iter().any(|pattern| {
        let mut segments = route.split('/');
        let matched = pattern.split('/').all(|expected| {
            segments.next().is_some_and(|segment| {
                segment == expected || (expected == "*" && !segment.is_empty())
            })
        });
        matched && segments.next().is_none()
    })
}

/// Answers a request that cannot reach Dagu: a page that says why, or an
/// API error for a request that is not for a page.
fn unavailable(request: &Request<Vec<u8>>, reason: &Unavailable) -> Response<Vec<u8>> {
    if !loads_document(request) {
        return json_error(StatusCode::BAD_GATEWAY, "bad_gateway", &reason.0);
    }
    let page = format!(
        "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><title>{}</title>\
         <style>:root{{color-scheme:light dark}}body{{font-family:-apple-system,BlinkMacSystemFont,\
         'Segoe UI',Roboto,sans-serif;margin:0;min-height:100vh;display:flex;flex-direction:column;\
         align-items:center;justify-content:center;gap:12px}}h1{{font-size:20px;margin:0}}\
         p{{margin:0;font-size:14px}}</style></head><body><h1>Dagu is not available</h1>\
         <p>{}</p><p><a href=\"/\">Try again</a></p></body></html>",
        super::TITLE,
        escape(&reason.0)
    );
    html(StatusCode::BAD_GATEWAY, page)
}

/// Reports whether request loads a document into the window, as a
/// navigation does, rather than data for the page.
fn loads_document(request: &Request<Vec<u8>>) -> bool {
    request
        .headers()
        .get(ACCEPT)
        .and_then(|accept| accept.to_str().ok())
        .is_some_and(|accept| accept.contains("text/html"))
}

/// Answers the root of the origin, where the window opens, with a page that
/// goes to the UI at base_path, since the UI shows nothing outside it. A
/// redirect would not do: the custom protocol hands it to the page
/// unfollowed on macOS and Linux. The path has no trailing slash, which
/// the server would redirect away.
fn to_base_path(base_path: &str) -> Response<Vec<u8>> {
    let page = format!(
        "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\">\
         <meta http-equiv=\"refresh\" content=\"0; url={}\"><title>{}</title></head></html>",
        escape(base_path),
        super::TITLE
    );
    html(StatusCode::OK, page)
}

fn html(status: StatusCode, page: String) -> Response<Vec<u8>> {
    Response::builder()
        .status(status)
        .header(CONTENT_TYPE, "text/html; charset=utf-8")
        .body(page.into_bytes())
        .expect("the response is valid")
}

/// Returns an error response with the body of an API error.
fn json_error(status: StatusCode, code: &str, message: &str) -> Response<Vec<u8>> {
    let body = serde_json::json!({ "code": code, "message": message });
    Response::builder()
        .status(status)
        .header(CONTENT_TYPE, "application/json")
        .body(body.to_string().into_bytes())
        .expect("the response is valid")
}

fn escape(text: &str) -> String {
    let mut escaped = String::with_capacity(text.len());
    for c in text.chars() {
        match c {
            '&' => escaped.push_str("&amp;"),
            '<' => escaped.push_str("&lt;"),
            '>' => escaped.push_str("&gt;"),
            '"' => escaped.push_str("&quot;"),
            '\'' => escaped.push_str("&#39;"),
            c => escaped.push(c),
        }
    }
    escaped
}

#[cfg(all(test, unix))]
mod tests {
    use super::super::socket::testing::{Desktop, PROFILE, Received};
    use super::*;

    fn echo(request: &Received) -> Vec<u8> {
        let mut body = request.head.clone().into_bytes();
        body.extend_from_slice(&request.body);
        let mut reply = format!(
            "HTTP/1.1 201 Created\r\nX-Test: 1\r\nTransfer-Encoding: chunked\r\n\r\n{:x}\r\n",
            body.len()
        )
        .into_bytes();
        reply.extend_from_slice(&body);
        reply.extend_from_slice(b"\r\n0\r\n\r\n");
        reply
    }

    fn post(path: &str, body: &[u8]) -> Request<Vec<u8>> {
        Request::post(format!("{}{path}", super::super::ORIGIN))
            .header("Accept-Encoding", "gzip")
            .header("Content-Type", "application/json")
            .body(body.to_vec())
            .unwrap()
    }

    #[test]
    fn answer_forwards_requests() {
        let desktop = Desktop::new(PROFILE, echo);

        let response = answer(&desktop.locator(), &post("/api/v1/dags?x=1", b"{}")).response;

        assert_eq!(response.status(), StatusCode::CREATED);
        assert_eq!(response.headers()["x-test"], "1");
        assert_eq!(
            response.headers()[CONTENT_SECURITY_POLICY],
            policy::CONTENT_SECURITY_POLICY
        );
        assert!(!response.headers().contains_key("transfer-encoding"));
        let echoed = String::from_utf8(response.body().clone()).unwrap();
        assert!(
            echoed.starts_with("POST /api/v1/dags?x=1 HTTP/1.1\r\n"),
            "{echoed}"
        );
        assert!(
            echoed.contains("content-type: application/json\r\n"),
            "{echoed}"
        );
        assert!(echoed.contains("Content-Length: 2\r\n"), "{echoed}");
        assert!(
            !echoed.to_ascii_lowercase().contains("accept-encoding"),
            "{echoed}"
        );
        assert!(echoed.ends_with("\r\n\r\n{}"), "{echoed}");
    }

    // The routes that take a password or issue a token never reach the
    // server, so no password or token passes through the window.
    #[test]
    fn answer_refuses_password_and_token_routes() {
        let desktop = Desktop::new(PROFILE, echo);
        let locator = desktop.locator();
        for path in [
            "/api/v1/auth/login",
            "/api/v1/auth/setup",
            "/api/v1/auth/change-password",
            "/api/v1/desktop/setup",
            "/api/v1/desktop/bind",
            "/api/v1/users",
            "/api/v1/users/",
            "/api/v1/users/7f3a91e0/reset-password",
            "/api/v1/api-keys",
        ] {
            let response = answer(&locator, &post(path, br#"{"password": "secret"}"#)).response;
            assert_eq!(response.status(), StatusCode::FORBIDDEN, "{path}");
            assert!(
                desktop.received.try_recv().is_err(),
                "{path} reached the server"
            );
        }

        for path in [
            "/api/v1/users/7f3a91e0",
            "/api/v1/api-keys/k1/rotate",
            "/api/v1/dags",
        ] {
            let response = answer(&locator, &post(path, b"{}")).response;
            assert_eq!(response.status(), StatusCode::CREATED, "{path}");
            assert!(desktop.received.try_recv().is_ok(), "{path}");
        }
        let list = Request::get(format!("{}/api/v1/users", super::super::ORIGIN))
            .body(Vec::new())
            .unwrap();
        assert_eq!(
            answer(&locator, &list).response.status(),
            StatusCode::CREATED
        );
    }

    #[test]
    fn answer_explains_an_unavailable_server() {
        let desktop = Desktop::new(PROFILE, echo);
        std::fs::remove_file(desktop.run().join(format!("{}.sock", &PROFILE[..16]))).unwrap();
        let page = Request::get(format!("{}/", super::super::ORIGIN))
            .header("Accept", "text/html,application/xhtml+xml")
            .body(Vec::new())
            .unwrap();

        let answered = answer(&desktop.locator(), &page);

        assert_eq!(answered.shows, Some(Shown::Unavailable));
        assert_eq!(answered.response.status(), StatusCode::BAD_GATEWAY);
        let body = String::from_utf8(answered.response.body().clone()).unwrap();
        assert!(body.contains("Dagu is not running."), "{body}");
        let answered = answer(&desktop.locator(), &post("/api/v1/dags", b"{}"));
        assert_eq!(answered.shows, None);
        let error: serde_json::Value = serde_json::from_slice(answered.response.body()).unwrap();
        assert_eq!(error["code"], "bad_gateway");
    }

    #[test]
    fn answer_sends_the_root_to_the_base_path() {
        let desktop = Desktop::with_base_path("/dagu", PROFILE, echo);
        let locator = desktop.locator();
        let get = |path: &str| {
            Request::get(format!("{}{path}", super::super::ORIGIN))
                .header("Accept", "text/html")
                .body(Vec::new())
                .unwrap()
        };

        let answered = answer(&locator, &get("/"));

        assert_eq!(answered.shows, Some(Shown::Dagu));
        let response = answered.response;
        assert_eq!(response.status(), StatusCode::OK);
        let page = String::from_utf8(response.body().clone()).unwrap();
        assert!(page.contains("url=/dagu\""), "{page}");
        assert!(desktop.received.try_recv().is_err());
        // The page goes where the server serves the UI.
        assert_eq!(
            answer(&locator, &get("/dagu")).response.status(),
            StatusCode::CREATED
        );
        let received = desktop.received.try_recv().unwrap();
        assert!(received.head.starts_with("GET /dagu "), "{received:?}");
    }
}
