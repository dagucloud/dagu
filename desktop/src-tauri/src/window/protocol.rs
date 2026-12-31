// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The custom protocol of the window. The core sends each request of a page
//! to the server over a checked connection to the local socket, and answers
//! the page with the whole response (RFC 033 §Desktop window). A page loads
//! only once the socket accepts the desktop user; until then the window
//! shows the splash page.

use std::io::{self, BufReader, Read};
use std::time::{Duration, Instant};

use tauri::http::header::{ACCEPT, ALLOW, CACHE_CONTROL, CONTENT_SECURITY_POLICY, CONTENT_TYPE};
use tauri::http::{HeaderValue, Method, Request, Response, StatusCode};

use super::http;
use super::os::Socket;
use super::policy;
use super::socket::{Locator, Report, Unavailable};
use crate::i18n::{self, t, tf};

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
pub(super) const DROPPED_RESPONSE_HEADERS: &[&str] = &[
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
/// The route by which the splash stops the runs that the migration of the
/// data waits for.
const STOP_RUNS: &str = "/.dagu-desktop/stop-runs";
/// Give the service time to start before showing a connection error.
const STARTUP_GRACE: Duration = Duration::from_secs(3);
const SPLASH: &str = include_str!("../../../splash/index.html");
const MASCOT: &[u8] = include_bytes!("../../../../assets/images/mascot.png");

/// Answers request, a request of a page of the window.
pub(super) fn answer(locator: &Locator, request: &Request<Vec<u8>>) -> Response<Vec<u8>> {
    let mut response = respond(locator, request);
    response.headers_mut().insert(
        CONTENT_SECURITY_POLICY,
        HeaderValue::from_static(policy::CONTENT_SECURITY_POLICY),
    );
    response
}

/// Returns the response to request, before the policy headers.
fn respond(locator: &Locator, request: &Request<Vec<u8>>) -> Response<Vec<u8>> {
    // The splash must load before there is a server to serve images.
    if request.method() == Method::GET && request.uri().path() == "/.dagu-desktop/mascot.png" {
        return Response::builder()
            .header(CONTENT_TYPE, "image/png")
            .header(CACHE_CONTROL, "private, max-age=86400")
            .body(MASCOT.to_vec())
            .expect("the response is valid");
    }
    // Readiness changes must not replace the splash and restart its animation.
    if request.method() == Method::GET && request.uri().path() == "/.dagu-desktop/startup" {
        let connecting = || serde_json::json!({ "stage": t("splash.connecting") });
        let state = match locator.report() {
            // Held pages wait for the service that an update of the app
            // hands over to. v2 never migrates, so a service that does is
            // that one, and the splash shows its migration.
            Ok(report) if report.health.migrating() => serde_json::json!({
                "stage": t("status.migrating"),
                "migration": report.health.migration.unwrap_or_default(),
            }),
            _ if locator.holds_pages() => connecting(),
            Ok(report) if report.refused.is_some() => {
                serde_json::json!({ "stage": t("splash.preparing") })
            }
            Ok(_) => serde_json::json!({ "ready": true }),
            Err(_) if locator.starting() => connecting(),
            Err(err) => serde_json::json!({ "error": locator.failure().unwrap_or(err.0) }),
        };
        return Response::builder()
            .header(CONTENT_TYPE, "application/json")
            .header(CACHE_CONTROL, "no-store")
            .body(state.to_string().into_bytes())
            .expect("the response is valid");
    }
    if request.uri().path() == STOP_RUNS {
        return stop_runs(locator, request);
    }
    if wants_page(request) {
        let wait = |stage| {
            html(
                StatusCode::SERVICE_UNAVAILABLE,
                splash().replace("<!-- stage -->", t(stage)),
            )
        };
        match locator.report() {
            // The splash names the runs once it has read them, also while
            // the pages are held, as above.
            Ok(report) if report.health.migrating() => {
                let page = splash().replace("<!-- stage -->", t("status.migrating"));
                return html(
                    StatusCode::SERVICE_UNAVAILABLE,
                    page.replacen("<body>", r#"<body class="migrating">"#, 1),
                );
            }
            _ if locator.holds_pages() => return wait("splash.connecting"),
            // The web UI would show its sign-in forms, whose passwords the
            // window refuses.
            Ok(Report {
                refused: Some(_), ..
            }) => return wait("splash.preparing"),
            Ok(_) => {}
            Err(err) => return unavailable(locator, request, &err),
        }
    }
    let connection = match locator.connect() {
        Ok(connection) => connection,
        Err(err) => return unavailable(locator, request, &err),
    };
    let path = request.uri().path();
    let base_path = connection.base_path.trim_end_matches('/');
    if request.method() == Method::GET && path == "/" && !base_path.is_empty() {
        return to_base_path(base_path);
    }
    if is_refused(request.method(), path, &connection.api_path) {
        return json_error(StatusCode::FORBIDDEN, "forbidden", t("splash.refused"));
    }
    forward(connection.socket, request).unwrap_or_else(|err| {
        unavailable(
            locator,
            request,
            &Unavailable(tf("socket.noAnswer", &[("err", &err)])),
        )
    })
}

/// Answers the splash's request to stop the runs that the migration of the
/// data waits for. Only POST stops them: any page of the window may load an
/// image from the window's origin.
fn stop_runs(locator: &Locator, request: &Request<Vec<u8>>) -> Response<Vec<u8>> {
    if request.method() != Method::POST {
        return Response::builder()
            .status(StatusCode::METHOD_NOT_ALLOWED)
            .header(ALLOW, Method::POST.as_str())
            .body(Vec::new())
            .expect("the response is valid");
    }
    match locator.stop_migration_runs() {
        Ok(()) => Response::builder()
            .status(StatusCode::NO_CONTENT)
            .body(Vec::new())
            .expect("the response is valid"),
        Err(err) => json_error(StatusCode::BAD_GATEWAY, "bad_gateway", &err),
    }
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
    method == Method::POST && policy::is_api_route(path, api_path, REFUSED_ROUTES)
}

/// Reports whether request loads a page, rather than what a page uses.
fn wants_page(request: &Request<Vec<u8>>) -> bool {
    request
        .headers()
        .get(ACCEPT)
        .and_then(|accept| accept.to_str().ok())
        .is_some_and(|accept| accept.contains("text/html"))
}

/// Returns the splash for a page and an API error for other requests.
fn unavailable(
    locator: &Locator,
    request: &Request<Vec<u8>>,
    reason: &Unavailable,
) -> Response<Vec<u8>> {
    if !wants_page(request) {
        return json_error(StatusCode::BAD_GATEWAY, "bad_gateway", &reason.0);
    }
    // Service setup may still be waiting for launchd or a user decision
    // when the window first opens.
    let elapsed = super::STARTED.get().map_or(Duration::MAX, Instant::elapsed);
    let starting = elapsed < STARTUP_GRACE || locator.starting();
    let reason = locator.failure().unwrap_or_else(|| reason.0.clone());
    html(
        StatusCode::BAD_GATEWAY,
        retry_page(&Unavailable(reason), starting),
    )
}

/// Returns the splash that says Dagu starts, else why it is not available.
fn retry_page(reason: &Unavailable, starting: bool) -> String {
    let page = splash().replace("<!-- stage -->", t("splash.connecting"));
    if starting {
        page
    } else {
        page.replace("<!-- reason -->", &escape(&reason.0))
    }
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

/// Returns the splash page in the language of the app: each `{{key}}` mark
/// holds its text, escaped.
fn splash() -> String {
    let mut page = String::with_capacity(SPLASH.len());
    let mut rest = SPLASH;
    while let Some(start) = rest.find("{{")
        && let Some(length) = rest[start..].find("}}")
    {
        let key = &rest[start + 2..start + length];
        page.push_str(&rest[..start]);
        page.push_str(&escape(i18n::lookup(key).unwrap_or(key)));
        rest = &rest[start + length + 2..];
    }
    page.push_str(rest);
    page.replacen(
        r#"<html lang="en">"#,
        &format!(r#"<html lang="{}">"#, i18n::locale()),
        1,
    )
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
    use std::io::{BufRead, Write};
    use std::os::unix::net::UnixListener;

    use super::super::socket::testing::{Desktop, PROFILE, Received, WAITING_FOR};
    use super::*;

    fn echo(request: &Received) -> Vec<u8> {
        // The socket accepts the desktop user.
        if request.head.starts_with("GET /api/v1/auth/me ") {
            return b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{}".to_vec();
        }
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

    fn page(path: &str) -> Request<Vec<u8>> {
        Request::get(format!("{}{path}", super::super::ORIGIN))
            .header("Accept", "text/html,application/xhtml+xml")
            .body(Vec::new())
            .unwrap()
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

        let response = answer(&desktop.locator(), &post("/api/v1/dags?x=1", b"{}"));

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
            let response = answer(&locator, &post(path, br#"{"password": "secret"}"#));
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
            let response = answer(&locator, &post(path, b"{}"));
            assert_eq!(response.status(), StatusCode::CREATED, "{path}");
            assert!(desktop.received.try_recv().is_ok(), "{path}");
        }
        let list = Request::get(format!("{}/api/v1/users", super::super::ORIGIN))
            .body(Vec::new())
            .unwrap();
        assert_eq!(answer(&locator, &list).status(), StatusCode::CREATED);
    }

    // Before the desktop user is bound, a page shows the splash, not the
    // web UI's sign-in forms, whose passwords the window refuses.
    #[test]
    fn answer_shows_the_splash_before_bind() {
        let desktop = Desktop::new(PROFILE, |request| {
            if !request.head.starts_with("GET /api/v1/auth/me ") {
                return echo(request);
            }
            let body = r#"{"message": "Authentication required"}"#;
            format!(
                "HTTP/1.1 401 Unauthorized\r\nContent-Length: {}\r\n\r\n{body}",
                body.len()
            )
            .into_bytes()
        });

        let response = answer(&desktop.locator(), &page("/dags"));

        assert_eq!(response.status(), StatusCode::SERVICE_UNAVAILABLE);
        assert_eq!(
            startup_state(&desktop.locator())["stage"],
            t("splash.preparing")
        );
        let body = String::from_utf8(response.body().clone()).unwrap();
        assert!(body.contains("Starting Dagu"), "{body}");
        assert!(
            desktop
                .received
                .try_iter()
                .all(|request| !request.head.starts_with("GET /dags ")),
            "the page reached Dagu"
        );
    }

    /// Answers as the migration gate of the desktop service does.
    fn gate(request: &Received) -> Vec<u8> {
        if request
            .head
            .starts_with("POST /api/v1/desktop/migration/stop-runs ")
        {
            return b"HTTP/1.1 204 No Content\r\n\r\n".to_vec();
        }
        refuse(request)
    }

    fn refuse(_: &Received) -> Vec<u8> {
        let body = "Dagu is migrating state to namespaces; retry later\n";
        format!(
            "HTTP/1.1 503 Service Unavailable\r\nContent-Length: {}\r\n\r\n{body}",
            body.len()
        )
        .into_bytes()
    }

    fn stop_request(method: Method) -> Request<Vec<u8>> {
        Request::builder()
            .method(method)
            .uri(format!("{}{STOP_RUNS}", super::super::ORIGIN))
            .body(Vec::new())
            .unwrap()
    }

    // While the service migrates, the splash shows the migration that its
    // health reports, with a stage that brings an open page of the web UI
    // back to the splash. It does so also while the pages wait for the
    // service that an update of the app hands over to: v2 never migrates,
    // so a service that does is that one. The service answers nothing
    // else meanwhile, so the splash asks it nothing else.
    #[test]
    fn startup_shows_the_migration() {
        for held in [true, false] {
            let desktop = Desktop::migrating(gate);
            let locator = desktop.locator();
            if held {
                locator.hold_pages();
            }

            let response = answer(&locator, &page("/dags"));

            assert_eq!(response.status(), StatusCode::SERVICE_UNAVAILABLE);
            let body = String::from_utf8(response.body().clone()).unwrap();
            assert!(body.contains(r#"<body class="migrating">"#), "{body}");
            assert_eq!(
                startup_state(&locator),
                serde_json::json!({
                    "stage": t("status.migrating"),
                    "migration": {
                        "phase": "waiting-for-runs",
                        "waitingFor": WAITING_FOR,
                        "moved": 0,
                        "total": 0,
                    },
                }),
                "held {held}"
            );
            assert_eq!(
                answer(&locator, &stop_request(Method::POST)).status(),
                StatusCode::NO_CONTENT
            );
            let received = desktop.received.try_recv().unwrap();
            assert!(received.head.starts_with("POST "), "{received:?}");
            assert!(
                desktop.received.try_recv().is_err(),
                "another request reached Dagu"
            );
        }
    }

    // The splash stops the runs by POST alone, which the core sends on to
    // the service while it migrates. A service that has migrated waits for
    // no run.
    #[test]
    fn stop_runs_asks_the_service_that_migrates() {
        let desktop = Desktop::migrating(gate);
        let locator = desktop.locator();

        for method in [Method::GET, Method::HEAD] {
            let response = answer(&locator, &stop_request(method.clone()));
            assert_eq!(
                response.status(),
                StatusCode::METHOD_NOT_ALLOWED,
                "{method}"
            );
            assert_eq!(response.headers()[ALLOW], "POST", "{method}");
        }
        assert!(
            desktop.received.try_recv().is_err(),
            "a request reached Dagu"
        );
        let response = answer(&locator, &stop_request(Method::POST));

        assert_eq!(response.status(), StatusCode::NO_CONTENT);
        let received = desktop.received.try_recv().unwrap();
        assert!(
            received
                .head
                .starts_with("POST /api/v1/desktop/migration/stop-runs "),
            "{received:?}"
        );
        let migrated = Desktop::new(PROFILE, echo);
        let response = answer(&migrated.locator(), &stop_request(Method::POST));
        assert_eq!(response.status(), StatusCode::NO_CONTENT);
        assert!(
            migrated.received.try_recv().is_err(),
            "a request reached Dagu"
        );
    }

    // A request that fails tells the splash why.
    #[test]
    fn stop_runs_explains_a_failure() {
        let desktop = Desktop::migrating(refuse);

        let response = answer(&desktop.locator(), &stop_request(Method::POST));

        assert_eq!(response.status(), StatusCode::BAD_GATEWAY);
        let error: serde_json::Value = serde_json::from_slice(response.body()).unwrap();
        assert_eq!(error["message"], "Dagu answered 503");
    }

    #[test]
    fn mascot_loads_without_a_service() {
        let desktop = Desktop::new(PROFILE, echo);
        let socket = desktop.run().join(format!("{}.sock", &PROFILE[..16]));
        std::fs::remove_file(socket).unwrap();
        let locator = desktop.locator();
        let request = Request::get(format!("{}/.dagu-desktop/mascot.png", super::super::ORIGIN))
            .body(Vec::new())
            .unwrap();
        let image = answer(&locator, &request);
        assert_eq!(image.status(), StatusCode::OK);
        assert_eq!(image.headers()[CONTENT_TYPE], "image/png");
        assert!(image.body().starts_with(b"\x89PNG\r\n\x1a\n"));
    }

    #[test]
    fn retry_during_startup() {
        let reason = Unavailable("Dagu is not running.".to_owned());
        let page = retry_page(&reason, true);
        assert!(page.contains("Starting Dagu"));
        assert!(page.contains("Connecting to the local service"));
        assert!(!page.contains(&reason.0));
    }

    #[test]
    fn startup_retry_explains_a_missing_service() {
        let reason = Unavailable("Dagu is not running.".to_owned());
        let page = retry_page(&reason, false);
        assert!(page.contains(&reason.0));
        assert!(page.contains("Try again"));
    }

    #[test]
    fn answer_explains_an_unavailable_server() {
        let desktop = Desktop::new(PROFILE, echo);
        std::fs::remove_file(desktop.run().join(format!("{}.sock", &PROFILE[..16]))).unwrap();

        let response = answer(&desktop.locator(), &page("/"));

        assert_eq!(response.status(), StatusCode::BAD_GATEWAY);
        let body = String::from_utf8(response.body().clone()).unwrap();
        assert!(body.contains("Dagu is not running."), "{body}");
        let response = answer(&desktop.locator(), &post("/api/v1/dags", b"{}"));
        let error: serde_json::Value = serde_json::from_slice(response.body()).unwrap();
        assert_eq!(error["code"], "bad_gateway");
    }

    fn startup_state(locator: &Locator) -> serde_json::Value {
        let response = answer(locator, &page("/.dagu-desktop/startup"));
        assert_eq!(response.headers()[CACHE_CONTROL], "no-store");
        serde_json::from_slice(response.body()).unwrap()
    }

    #[test]
    fn answer_retries_an_unavailable_server() {
        let desktop = Desktop::new(PROFILE, echo);
        let socket = desktop.run().join(format!("{}.sock", &PROFILE[..16]));
        let aside = socket.with_extension("aside");
        std::fs::rename(&socket, &aside).unwrap();
        let locator = desktop.locator();
        let dag = page("/dags/a");

        let response = answer(&locator, &dag);

        assert_eq!(response.status(), StatusCode::BAD_GATEWAY);
        assert_eq!(startup_state(&locator)["error"], "Dagu is not running.");
        // Dagu answers on its socket again: the same address shows the UI.
        std::fs::rename(&aside, &socket).unwrap();
        assert_eq!(startup_state(&locator)["ready"], true);
        assert_eq!(answer(&locator, &dag).status(), StatusCode::CREATED);
        // The check of the desktop user comes first.
        let received = desktop.received.try_iter().last().unwrap();
        assert!(received.head.starts_with("GET /dags/a "), "{received:?}");
    }

    // While Dagu Desktop's service starts Dagu, the splash says that Dagu
    // starts, not why the window cannot reach it, until an attempt fails,
    // and then why the attempt failed.
    #[test]
    fn startup_waits_while_the_service_starts_dagu() {
        let desktop = Desktop::new(PROFILE, echo);
        std::fs::remove_file(desktop.run().join(format!("{}.sock", &PROFILE[..16]))).unwrap();
        let locator = desktop.locator();
        let host = UnixListener::bind(desktop.run().join("host.sock")).unwrap();
        let failed = r#"{"state": "starting", "url": null, "message": "Dagu exited"}"#;
        let statuses = [r#"{"state": "starting", "url": null}"#, failed, failed];

        // Not joined: a check that never asks the host leaves it waiting.
        std::thread::spawn(move || {
            for status in statuses {
                let (connection, _) = host.accept().unwrap();
                BufReader::new(&connection)
                    .read_line(&mut String::new())
                    .unwrap();
                writeln!(&connection, r#"{{"status": {status}}}"#).unwrap();
            }
        });

        assert_eq!(
            startup_state(&locator),
            serde_json::json!({ "stage": t("splash.connecting") })
        );
        assert_eq!(startup_state(&locator)["error"], "Dagu exited");
    }

    // The previous Dagu still answers before the service is handed over.
    #[test]
    fn answer_shows_the_splash_until_the_handoff() {
        let desktop = Desktop::new(PROFILE, echo);
        let locator = desktop.locator();
        locator.hold_pages();

        let response = answer(&locator, &page("/dags/a"));

        let body = String::from_utf8(response.body().clone()).unwrap();
        assert!(body.contains("Starting Dagu"), "{body}");
        assert_eq!(
            startup_state(&locator),
            serde_json::json!({ "stage": t("splash.connecting") })
        );
        locator.release_pages();
        assert_eq!(startup_state(&locator)["ready"], true);
        assert_eq!(
            answer(&locator, &page("/dags/a")).status(),
            StatusCode::CREATED
        );
    }

    #[test]
    fn answer_sends_the_root_to_the_base_path() {
        let desktop = Desktop::with_base_path("/dagu", PROFILE, echo);
        let locator = desktop.locator();
        let get = |path: &str| {
            Request::get(format!("{}{path}", super::super::ORIGIN))
                .body(Vec::new())
                .unwrap()
        };

        let response = answer(&locator, &get("/"));

        assert_eq!(response.status(), StatusCode::OK);
        let page = String::from_utf8(response.body().clone()).unwrap();
        assert!(page.contains("url=/dagu\""), "{page}");
        assert!(desktop.received.try_recv().is_err());
        // The page goes where the server serves the UI.
        assert_eq!(
            answer(&locator, &get("/dagu")).status(),
            StatusCode::CREATED
        );
        let received = desktop.received.try_recv().unwrap();
        assert!(received.head.starts_with("GET /dagu "), "{received:?}");
    }
}
