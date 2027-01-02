// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

/// The commands of the app. Each window may call only those that its
/// capability grants: the window of Dagu those of the stream adapter, of
/// downloads, of the language, of the look and zoom of the page, of the
/// title bar that it draws, of the update and of MCP setup
/// (`capabilities/window.json`, RFC 033 §Desktop window), every panel the one
/// that reads its texts, and
/// Settings and the welcome panel their own (`capabilities/settings.json`,
/// `capabilities/welcome.json`), both the commands that read and set up the
/// notifications, Settings alone the one that turns them off by status, and
/// only the shortcuts panel may save keyboard preferences. The app has `install_cli`
/// only on macOS and Linux.
const COMMANDS: &[&str] = &[
    "open_event_source",
    "open_web_socket",
    "send_web_socket",
    "close_stream",
    "post_stream",
    "pull_stream",
    "save_download",
    "save_file",
    "read_settings",
    "save_startup",
    "set_schedules_paused",
    "read_shortcuts",
    "save_shortcuts",
    "cover_title_bar",
    "set_appearance",
    "zoom_page",
    "save_port",
    "save_coordinator",
    "save_open_links_without_asking",
    "switch_profile",
    "show_profile_path",
    "show_peer_token",
    "show_browser_password",
    "change_browser_password",
    "remove_app",
    "show_notices",
    "show_shortcuts",
    "read_messages",
    "set_locale",
    "update_app",
    "show_update",
    "follow_update",
    "leave_update",
    "dismiss_update",
    "read_notifications",
    "set_up_notifications",
    "set_notified",
    "set_muted",
    "read_welcome",
    "keep_credentials",
    "install_cli",
    "set_up_mcp_client",
    "read_mcp_clients",
];

fn main() {
    let mut commands = COMMANDS.to_vec();
    // The probe of a test build (feature probe) adds its own.
    if std::env::var_os("CARGO_FEATURE_PROBE").is_some() {
        commands.push("probe");
    }
    let manifest = tauri_build::AppManifest::new().commands(commands.leak());
    tauri_build::try_build(tauri_build::Attributes::new().app_manifest(manifest))
        .expect("failed to run the Tauri build script");
}
