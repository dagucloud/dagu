// Copyright (C) 2026 Yota Hamada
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

use crate::notify::{self, Notifications};
use crate::service::{self, settings};
use crate::window::Locator;

const LABEL: &str = "welcome";
const PAGE: &str = "welcome.html";
const TITLE: &str = "Welcome to Dagu Desktop";
const WIDTH: f64 = 560.0;

/// What the first start found for the welcome panel.
pub(crate) struct Welcome {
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
    notifications: Notifications,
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
            .title(TITLE)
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
    let desktop = service::desktop_folder()
        .map_err(|err| format!("Cannot find the Dagu Desktop folder: {err}"))?;
    let settings =
        settings::read(&service::settings_file(&desktop)).map_err(|err| err.to_string())?;
    let url = locator.report().ok().and_then(|report| report.url);
    Ok(view(
        &welcome.lock().unwrap(),
        &settings,
        url,
        notify::notifications(),
    ))
}

/// Has the host keep the shell credentials names in the keychain, and
/// restart Dagu so that it gets them.
#[tauri::command]
pub(crate) async fn keep_credentials(
    app: AppHandle,
    welcome: State<'_, Mutex<Welcome>>,
    names: Vec<String>,
) -> Result<(), String> {
    let credentials: BTreeMap<String, String> = {
        let welcome = welcome.lock().unwrap();
        names
            .iter()
            .filter_map(|name| Some((name.clone(), welcome.credentials.get(name)?.clone())))
            .collect()
    };
    if credentials.is_empty() {
        return Err("Choose a credential to keep.".to_owned());
    }
    service::keep(credentials)?;
    welcome
        .lock()
        .unwrap()
        .credentials
        .retain(|name, _| !names.contains(name));
    crate::tray::poll_now(&app);
    // A service that lacked the credentials may start only now.
    super::bind_after_restart(&app);
    Ok(())
}

/// Returns what the page shows of welcome, with settings, the browser
/// address that the server reports, and the notifications.
fn view(
    welcome: &Welcome,
    settings: &settings::Settings,
    url: Option<String>,
    notifications: Notifications,
) -> View {
    View {
        data_dir: settings.data_dir().map(str::to_owned),
        url,
        username: welcome.username.clone(),
        browser_password: welcome.browser_password,
        credentials: welcome.credentials.keys().cloned().collect(),
        unsupported: welcome.unsupported.clone(),
        command_line_tool: cfg!(unix),
        notifications,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::notify::Permission;

    const SECRET: &str = "secret-value-1";

    // The page gets the names of the credentials, never their values.
    #[test]
    fn view_holds_no_credential() {
        let welcome = Welcome {
            username: Some("alice".to_owned()),
            browser_password: true,
            credentials: BTreeMap::from([("DAGU_AUTH_TOKEN_SECRET".to_owned(), SECRET.to_owned())]),
            unsupported: vec!["DAGU_EXPERIMENT".to_owned()],
        };
        let settings: settings::Settings = serde_json::from_value(serde_json::json!({
            "profile": {"paths": {"paths.data_dir": "/data"}}
        }))
        .unwrap();

        let notifications = Notifications {
            permission: Permission::NotAsked,
            settings: Some("System Settings"),
        };

        let page = serde_json::to_value(view(&welcome, &settings, None, notifications)).unwrap();

        assert_eq!(
            page,
            serde_json::json!({
                "dataDir": "/data",
                "url": null,
                "username": "alice",
                "browserPassword": true,
                "credentials": ["DAGU_AUTH_TOKEN_SECRET"],
                "unsupported": ["DAGU_EXPERIMENT"],
                "commandLineTool": cfg!(unix),
                "notifications": {"permission": "notAsked", "settings": "System Settings"}
            })
        );
        assert!(!page.to_string().contains(SECRET));
    }
}
