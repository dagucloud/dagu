// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Release builds run without a console window on Windows.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod service;
#[cfg(target_os = "macos")]
mod tray;

fn main() {
    if let Some(arg) = std::env::args_os().nth(1) {
        if arg == service::FLAG {
            std::process::exit(service::run());
        }
        #[cfg(target_os = "macos")]
        if let Some(code) = service::agent::run_command(&arg) {
            std::process::exit(code);
        }
    }
    let builder = tauri::Builder::default();
    #[cfg(target_os = "macos")]
    let builder = builder.setup(|app| Ok(tray::setup(app.handle())?));
    builder
        .run(tauri::generate_context!())
        .expect("Dagu Desktop failed to start");
}
