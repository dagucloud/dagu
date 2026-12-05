// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

/// The commands of the window's stream adapter. Pages may call only those
/// that `capabilities/window.json` grants (RFC 033 §Desktop window).
const COMMANDS: &[&str] = &[
    "open_event_source",
    "open_web_socket",
    "send_web_socket",
    "close_stream",
];

fn main() {
    let manifest = tauri_build::AppManifest::new().commands(COMMANDS);
    tauri_build::try_build(tauri_build::Attributes::new().app_manifest(manifest))
        .expect("failed to run the Tauri build script");
}
