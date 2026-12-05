// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Release builds run without a console window on Windows.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod service;
#[cfg(target_os = "macos")]
mod tray;

fn main() {
    let arg = std::env::args_os().nth(1);
    if arg.as_deref().is_some_and(|arg| arg == service::FLAG) {
        std::process::exit(service::run());
    }
    #[cfg(target_os = "macos")]
    if let Some(code) = arg.as_deref().and_then(service::agent::run_command) {
        std::process::exit(code);
    }
    let builder = tauri::Builder::default();
    #[cfg(target_os = "macos")]
    let builder = builder.setup(|app| Ok(tray::setup(app.handle())?));
    builder
        .run(tauri::generate_context!())
        .expect("Dagu Desktop failed to start");
}
