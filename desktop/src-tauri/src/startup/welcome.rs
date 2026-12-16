// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The welcome panel of the first start (RFC 033 §First launch), a page of
//! the app that only its window may show and whose commands only it may
//! call (`capabilities/welcome.json`). It says that Dagu keeps running and
//! where, offers to install the command line tool, and offers to keep the
//! shell's credentials in the keychain. The values of the credentials never
//! reach the page.

use std::collections::BTreeMap;
use std::sync::{Arc, Mutex};

use serde::Serialize;
use tauri::{AppHandle, Manager, State, Url, WebviewUrl, WebviewWindowBuilder};

use crate::i18n::{t, tf};
use crate::service::{self, settings};
use crate::window::Locator;

const LABEL: &str = "welcome";
const PAGE: &str = "welcome.html";
const WIDTH: f64 = 560.0;

/// What the first start found for the welcome panel.
pub(crate) struct Welcome {
    /// The ID of the profile whose shell the credentials come from.
    pub(super) profile: String,
    /// The desktop user, as whom browsers sign in, when the app bound one.
    pub(super) username: Option<String>,
    /// Whether browsers sign in with the browser password that the keychain
    /// keeps, rather than with the user's own.
    pub(super) browser_password: bool,
    /// The shell credentials that the keychain does not keep yet, with
    /// their values, which go only to the host.
    pub(super) credentials: BTreeMap<String, String>,
    /// The `DAGU_*` variables of the shell that the profile leaves out.
    pub(super) unsupported: Vec<String>,
}

/// What the page shows. It holds no credential value.
#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct View {
    data_dir: Option<String>,
    /// The address a browser opens, while TCP listens.
    url: Option<String>,
    username: Option<String>,
    browser_password: bool,
    /// The names of the shell credentials that the keychain can keep.
    credentials: Vec<String>,
    unsupported: Vec<String>,
    /// Whether the app installs the command line tool, as on macOS and
    /// Linux; the Windows installer adds dagu to `PATH`.
    command_line_tool: bool,
}

/// Opens the welcome panel with what the first start found.
pub(super) fn open(app: &AppHandle, welcome: Welcome) {
    let height = if welcome.credentials.is_empty() && welcome.unsupported.is_empty() {
        520.0
    } else {
        740.0
    };
    match app.try_state::<Mutex<Welcome>>() {
        Some(state) => *state.lock().unwrap() = welcome,
        None => {
            app.manage(Mutex::new(welcome));
        }
    }
    let shown = crate::window::present(app.get_webview_window(LABEL), || {
        let builder = WebviewWindowBuilder::new(app, LABEL, WebviewUrl::App(PAGE.into()))
            .title(t("welcome.title"))
            .inner_size(WIDTH, height)
            .prevent_overflow()
            .resizable(false)
            .center()
            .devtools(cfg!(debug_assertions))
            // The page loads nothing but its own files.
            .on_navigation(is_page);
        #[cfg(windows)]
        let builder = crate::window::shared_settings(builder);
        builder.build()
    });
    if let Err(err) = shown {
        eprintln!("Dagu Desktop: cannot open the welcome panel: {err}");
    }
}

/// Closes the welcome panel, whose credentials are of a profile that no
/// longer runs, and forgets them.
pub(super) fn close(app: &AppHandle) {
    if let Some(state) = app.try_state::<Mutex<Welcome>>() {
        state.lock().unwrap().credentials.clear();
    }
    if let Some(window) = app.get_webview_window(LABEL)
        && let Err(err) = window.close()
    {
        eprintln!("Dagu Desktop: cannot close the welcome panel: {err}");
    }
}

/// Reports whether url is a file of the app's own pages.
fn is_page(url: &Url) -> bool {
    if cfg!(windows) {
        url.scheme() == "https" && url.host_str() == Some("tauri.localhost")
    } else {
        url.scheme() == "tauri" && url.host_str() == Some("localhost")
    }
}

#[tauri::command]
pub(crate) async fn read_welcome(
    welcome: State<'_, Mutex<Welcome>>,
    locator: State<'_, Arc<Locator>>,
) -> Result<View, String> {
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    let settings =
        settings::read(&service::settings_file(&desktop)).map_err(|err| err.to_string())?;
    let url = locator.report().ok().and_then(|report| report.url);
    Ok(view(&welcome.lock().unwrap(), &settings, url))
}

/// Has the host keep the shell credentials names in the keychain, and
/// restart Dagu so that it gets them.
#[tauri::command]
pub(crate) async fn keep_credentials(app: AppHandle, names: Vec<String>) -> Result<(), String> {
    // A switch of the profile waits for dialogs, and the credentials for it.
    let kept = {
        let app = app.clone();
        tauri::async_runtime::spawn_blocking(move || {
            super::switch::between_switches(|| keep(&app, &names))
        })
        .await
        .map_err(|err| err.to_string())?
    };
    kept?;
    crate::tray::poll_now(&app);
    // A service that lacked the credentials may start only now.
    super::bind_after_restart(&app);
    Ok(())
}

/// Has the host keep the shell credentials names of the welcome panel, as
/// long as their profile runs.
fn keep(app: &AppHandle, names: &[String]) -> Result<(), String> {
    let welcome = app.state::<Mutex<Welcome>>();
    let (profile, credentials) = {
        let welcome = welcome.lock().unwrap();
        let credentials: BTreeMap<String, String> = names
            .iter()
            .filter_map(|name| Some((name.clone(), welcome.credentials.get(name)?.clone())))
            .collect();
        (welcome.profile.clone(), credentials)
    };
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    let running = settings::read(&service::settings_file(&desktop))
        .map_err(|err| err.to_string())?
        .profile
        .and_then(|profile| profile.id);
    if running.as_deref() != Some(profile.as_str()) {
        return Err(t("welcome.otherProfile").to_owned());
    }
    if credentials.is_empty() {
        return Err(t("welcome.chooseCredential").to_owned());
    }
    service::keep(credentials)?;
    welcome
        .lock()
        .unwrap()
        .credentials
        .retain(|name, _| !names.contains(name));
    Ok(())
}

/// Returns what the page shows of welcome, with settings and the browser
/// address that the server reports.
fn view(welcome: &Welcome, settings: &settings::Settings, url: Option<String>) -> View {
    View {
        data_dir: settings.data_dir().map(str::to_owned),
        url,
        username: welcome.username.clone(),
        browser_password: welcome.browser_password,
        credentials: welcome.credentials.keys().cloned().collect(),
        unsupported: welcome.unsupported.clone(),
        command_line_tool: cfg!(unix),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const SECRET: &str = "secret-value-1";

    // The page gets the names of the credentials, never their values.
    #[test]
    fn view_holds_no_credential() {
        let welcome = Welcome {
            profile: "profile-1".to_owned(),
            username: Some("alice".to_owned()),
            browser_password: true,
            credentials: BTreeMap::from([("DAGU_AUTH_TOKEN_SECRET".to_owned(), SECRET.to_owned())]),
            unsupported: vec!["DAGU_EXPERIMENT".to_owned()],
        };
        let settings: settings::Settings = serde_json::from_value(serde_json::json!({
            "profile": {"paths": {"paths.data_dir": "/data"}}
        }))
        .unwrap();

        let page = serde_json::to_value(view(&welcome, &settings, None)).unwrap();

        assert_eq!(
            page,
            serde_json::json!({
                "dataDir": "/data",
                "url": null,
                "username": "alice",
                "browserPassword": true,
                "credentials": ["DAGU_AUTH_TOKEN_SECRET"],
                "unsupported": ["DAGU_EXPERIMENT"],
                "commandLineTool": cfg!(unix)
            })
        );
        assert!(!page.to_string().contains(SECRET));
    }
}
