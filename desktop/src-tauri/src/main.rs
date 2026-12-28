// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Release builds run without a console window on Windows.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod i18n;
mod notify;
#[cfg(feature = "probe")]
mod probe;
mod runs;
mod service;
mod startup;
#[cfg(unix)]
mod tools;
mod tray;
mod update;
mod window;

fn main() {
    let arg = std::env::args_os().nth(1);
    if arg.as_deref().is_some_and(|arg| arg == service::FLAG) {
        std::process::exit(service::run());
    }
    #[cfg(feature = "probe")]
    if arg.as_deref().is_some_and(|arg| arg == probe::FLAG) {
        std::process::exit(probe::run());
    }
    #[cfg(target_os = "macos")]
    if let Some(code) = arg.as_deref().and_then(service::agent::run_command) {
        std::process::exit(code);
    }
    #[cfg(windows)]
    if let Some(code) = arg.as_deref().and_then(service::installer::run_command) {
        std::process::exit(code);
    }
    window::run(arg.as_deref().is_some_and(|arg| arg == tray::HIDDEN));
}
