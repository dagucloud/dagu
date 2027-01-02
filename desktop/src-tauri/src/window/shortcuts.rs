// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Desktop key bindings. Only the bundled shortcuts panel can write them.
//! A page receives the current bindings on load and after each change.

use std::collections::BTreeMap;
use std::fs;
use std::sync::Mutex;

use tauri::{AppHandle, Manager, State};

use crate::service;

type Bindings = BTreeMap<String, String>;
const FILE: &str = "shortcuts.json";

pub(super) struct Shortcuts(Mutex<Bindings>);

impl Shortcuts {
    pub(super) fn load() -> Self {
        let bindings = service::desktop_folder()
            .and_then(|folder| fs::read(folder.join(FILE)))
            .ok()
            .and_then(|data| serde_json::from_slice(&data).ok())
            .unwrap_or_default();
        Self(Mutex::new(bindings))
    }

    pub(super) fn script(&self) -> String {
        let bindings = self.0.lock().unwrap();
        let detail = serde_json::to_string(&*bindings).expect("string bindings are JSON");
        format!("window.dispatchEvent(new CustomEvent('dagu:shortcuts', {{detail:{detail}}}))")
    }
}

#[tauri::command]
pub(super) fn read_shortcuts(shortcuts: State<'_, Shortcuts>) -> Bindings {
    shortcuts.0.lock().unwrap().clone()
}

#[tauri::command]
pub(super) async fn save_shortcuts(
    app: AppHandle,
    shortcuts: State<'_, Shortcuts>,
    bindings: Bindings,
) -> Result<(), String> {
    let folder = service::desktop_folder().map_err(|err| err.to_string())?;
    {
        let mut current = shortcuts.0.lock().unwrap();
        let data = serde_json::to_vec(&bindings).map_err(|err| err.to_string())?;
        service::write_private(&folder.join(FILE), &data).map_err(|err| err.to_string())?;
        *current = bindings;
    }
    let script = shortcuts.script();
    for (label, window) in app.webview_windows() {
        if label.starts_with(super::LABEL_PREFIX) || label == "welcome" {
            let _ = window.eval(&script);
        }
    }
    Ok(())
}

#[cfg(target_os = "macos")]
pub(super) fn menu(app: &AppHandle) -> tauri::Result<tauri::menu::Menu<tauri::Wry>> {
    let bindings = read_shortcuts(app.state());
    crate::tray::app_menu(app, |id, default| match bindings.get(id) {
        Some(key) => Some(key.clone()),
        // The user gave the key to something else.
        None if bindings.values().any(|key| key == default) => None,
        None => Some(default.to_owned()),
    })
}

// Let the recorder see a conflicting chord before AppKit consumes it.
#[cfg(target_os = "macos")]
pub(super) fn on_window_event(app: &AppHandle, event: &tauri::WindowEvent) {
    // The fallback menu also owns service controls when no tray exists.
    if !crate::tray::shown(app) {
        return;
    }
    let next = match event {
        tauri::WindowEvent::Focused(true) => crate::tray::app_menu(app, |_, _| None),
        tauri::WindowEvent::Focused(false) | tauri::WindowEvent::Destroyed => menu(app),
        _ => return,
    };
    if let Err(err) = next.and_then(|menu| app.set_menu(menu)) {
        eprintln!("Dagu Desktop: cannot update shortcuts: {err}");
    }
}
