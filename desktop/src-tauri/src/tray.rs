// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The menu bar icon on macOS. It registers the background service when the
//! app starts, asks the user to allow it in Login Items when macOS waits
//! for that, and removes it.

use std::thread;
use std::time::Duration;

use rfd::{MessageButtons, MessageDialog, MessageDialogResult, MessageLevel};
use tauri::image::Image;
use tauri::menu::{Menu, MenuBuilder, MenuEvent};
use tauri::tray::TrayIconBuilder;
use tauri::{AppHandle, Wry};

use crate::service::agent::{self, AgentStatus};

const TRAY: &str = "dagu";
const TOOLTIP: &str = "Dagu Desktop";
const ALLOW_ITEM: &str = "allow-login-items";
const ALLOW_TEXT: &str = "Allow Dagu Desktop in Login Items";
const REMOVE_ITEM: &str = "remove-service";
const REMOVE_BUTTON: &str = "Remove";
/// How often the app checks again whether the user allowed the service.
const APPROVAL_CHECK: Duration = Duration::from_secs(10);

/// Adds the menu bar icon to app and registers the service.
pub(crate) fn setup(app: &AppHandle) -> tauri::Result<()> {
    TrayIconBuilder::with_id(TRAY)
        .icon_templated(Image::from_bytes(include_bytes!("../icons/tray.png"))?)
        .tooltip(TOOLTIP)
        .menu(&menu(app, false)?)
        .on_menu_event(on_menu_event)
        .build(app)?;
    let app = app.clone();
    thread::spawn(move || watch(&app));
    Ok(())
}

fn menu(app: &AppHandle, needs_approval: bool) -> tauri::Result<Menu<Wry>> {
    let mut menu = MenuBuilder::new(app);
    if needs_approval {
        menu = menu.text(ALLOW_ITEM, ALLOW_TEXT).separator();
    }
    menu.text(REMOVE_ITEM, "Remove Background Service…").build()
}

/// Registers the service and, while macOS waits for the user to allow it,
/// offers Login Items and checks again every APPROVAL_CHECK.
fn watch(app: &AppHandle) {
    let mut status = agent::ensure();
    let mut asked = false;
    while matches!(status, Ok(AgentStatus::RequiresApproval)) {
        if !asked {
            show_approval(app, true);
            asked = true;
        }
        thread::sleep(APPROVAL_CHECK);
        status = agent::status();
        if !matches!(status, Ok(AgentStatus::RequiresApproval)) {
            // Registering again starts the host once the user allowed it.
            status = agent::ensure();
        }
    }
    if asked {
        show_approval(app, false);
    }
    if let Err(err) = status {
        eprintln!("Dagu Desktop: cannot register the background service: {err}");
    }
}

fn show_approval(app: &AppHandle, needs_approval: bool) {
    let Some(tray) = app.tray_by_id(TRAY) else {
        return;
    };
    let tooltip = if needs_approval { ALLOW_TEXT } else { TOOLTIP };
    let shown = menu(app, needs_approval)
        .and_then(|menu| tray.set_menu(Some(menu)))
        .and_then(|()| tray.set_tooltip(Some(tooltip)));
    if let Err(err) = shown {
        eprintln!("Dagu Desktop: cannot update the menu bar icon: {err}");
    }
}

fn on_menu_event(app: &AppHandle, event: MenuEvent) {
    match event.id().as_ref() {
        ALLOW_ITEM => agent::open_login_items(),
        REMOVE_ITEM => {
            let app = app.clone();
            thread::spawn(move || remove(&app));
        }
        _ => {}
    }
}

/// Removes the service once the user confirms, then quits, since the app
/// has nothing to show without it. Opening the app again registers it.
fn remove(app: &AppHandle) {
    let answer = MessageDialog::new()
        .set_level(MessageLevel::Warning)
        .set_title("Remove the background service?")
        .set_description(
            "Dagu stops running in the background and no longer starts at login. \
             Runs in progress finish, and your workflows and data stay. \
             Dagu Desktop then quits; open it again to bring the service back.",
        )
        .set_buttons(MessageButtons::OkCancelCustom(
            REMOVE_BUTTON.to_owned(),
            "Cancel".to_owned(),
        ))
        .show();
    if answer != MessageDialogResult::Custom(REMOVE_BUTTON.to_owned()) {
        return;
    }
    match agent::remove() {
        Ok(()) => app.exit(0),
        Err(err) => {
            MessageDialog::new()
                .set_level(MessageLevel::Error)
                .set_title("Cannot remove the background service")
                .set_description(err.to_string())
                .show();
        }
    }
}
