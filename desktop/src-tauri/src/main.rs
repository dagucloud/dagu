// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Release builds run without a console window on Windows.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod service;

fn main() {
    if std::env::args_os()
        .nth(1)
        .is_some_and(|arg| arg == service::FLAG)
    {
        std::process::exit(service::run());
    }
    tauri::Builder::default()
        .run(tauri::generate_context!())
        .expect("Dagu Desktop failed to start");
}
