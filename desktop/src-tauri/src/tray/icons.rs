// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The images of the tray menu: the colored dot of the status line, and on
//! macOS the icons of the main actions, Lucide icons that macOS draws as
//! template images in the colors of the menu. GTK and Windows menus do not
//! tint images, and GNOME hides them, so the actions there have no icon.

use tauri::image::Image;
#[cfg(target_os = "macos")]
use tauri::menu::IconMenuItem;
#[cfg(not(target_os = "macos"))]
use tauri::menu::MenuItem;
use tauri::{AppHandle, Wry};

use super::status::Dot;

/// The side of a menu image in pixels: 18 points, the tallest image that
/// keeps a macOS menu row at its height, at 2x. Other OSes scale it down.
const SIZE: u32 = 36;
/// The radius of the dot in pixels.
const DOT_RADIUS: f32 = 8.0;

/// The icon of a main action of the menu.
#[derive(Clone, Copy)]
pub(super) enum Icon {
    AppWindow,
    Globe,
    Pause,
    Play,
    Square,
    Power,
}

/// Returns the menu item of an action, with icon on macOS.
#[cfg(target_os = "macos")]
pub(super) fn action(
    app: &AppHandle,
    id: &str,
    text: &str,
    enabled: bool,
    icon: Icon,
) -> tauri::Result<IconMenuItem<Wry>> {
    let png: &[u8] = match icon {
        Icon::AppWindow => include_bytes!("../../icons/menu/app-window.png"),
        Icon::Globe => include_bytes!("../../icons/menu/globe.png"),
        Icon::Pause => include_bytes!("../../icons/menu/pause.png"),
        Icon::Play => include_bytes!("../../icons/menu/play.png"),
        Icon::Square => include_bytes!("../../icons/menu/square.png"),
        Icon::Power => include_bytes!("../../icons/menu/power.png"),
    };
    let item = IconMenuItem::with_id(app, id, text, enabled, None, None::<&str>)?;
    item.set_icon_templated(Some(Image::from_bytes(png)?))?;
    Ok(item)
}

/// Returns the menu item of an action, with icon on macOS.
#[cfg(not(target_os = "macos"))]
pub(super) fn action(
    app: &AppHandle,
    id: &str,
    text: &str,
    enabled: bool,
    _: Icon,
) -> tauri::Result<MenuItem<Wry>> {
    MenuItem::with_id(app, id, text, enabled, None::<&str>)
}

/// Returns an image of a dot of the color of dot, centered and smoothed at
/// its edge.
pub(super) fn dot(dot: Dot) -> Image<'static> {
    let [red, green, blue] = match dot {
        Dot::Green => [52, 199, 89],
        Dot::Yellow => [255, 204, 0],
        Dot::Gray => [142, 142, 147],
        Dot::Red => [255, 59, 48],
    };
    let center = SIZE as f32 / 2.0;
    let rgba = (0..SIZE * SIZE)
        .flat_map(|pixel| {
            let x = (pixel % SIZE) as f32 + 0.5 - center;
            let y = (pixel / SIZE) as f32 + 0.5 - center;
            // The share of the pixel inside the circle, about one pixel
            // wide across its edge.
            let cover = (DOT_RADIUS + 0.5 - x.hypot(y)).clamp(0.0, 1.0);
            [red, green, blue, (cover * 255.0).round() as u8]
        })
        .collect();
    Image::new_owned(rgba, SIZE, SIZE)
}
