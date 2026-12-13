// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The images of the tray: the menu bar icon, with a pause badge while the
//! schedules are paused; the colored dot of the status line; and on macOS
//! the icons of the main actions, Lucide icons that macOS draws as template
//! images in the colors of the menu. GTK and Windows menus do not tint
//! images, and GNOME hides them, so the actions there have no icon.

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
/// The menu bar icon: on macOS a template that the menu bar draws in its
/// own colors.
#[cfg(target_os = "macos")]
const TRAY: &[u8] = include_bytes!("../../icons/tray.png");
#[cfg(not(target_os = "macos"))]
const TRAY: &[u8] = include_bytes!("../../icons/32x32.png");
/// The color of the pause badge: the template's on macOS, elsewhere the
/// yellow of the dot of paused schedules.
#[cfg(target_os = "macos")]
const BADGE: [u8; 3] = [0, 0, 0];
#[cfg(not(target_os = "macos"))]
const BADGE: [u8; 3] = [255, 204, 0];
/// The radius of the pause badge, and the gap around it, as shares of the
/// side of the icon.
const BADGE_RADIUS: f32 = 0.24;
const BADGE_GAP: f32 = 0.06;

/// The icon of a main action of the menu.
#[derive(Clone, Copy)]
pub(super) enum Icon {
    AppWindow,
    Pause,
    Play,
    Power,
}

#[cfg(target_os = "macos")]
fn png_of(icon: Icon) -> &'static [u8] {
    match icon {
        Icon::AppWindow => include_bytes!("../../icons/menu/app-window.png"),
        Icon::Pause => include_bytes!("../../icons/menu/pause.png"),
        Icon::Play => include_bytes!("../../icons/menu/play.png"),
        Icon::Power => include_bytes!("../../icons/menu/power.png"),
    }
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
    let item = IconMenuItem::with_id(app, id, text, enabled, None, None::<&str>)?;
    item.set_icon_templated(Some(Image::from_bytes(png_of(icon))?))?;
    Ok(item)
}

/// Returns a line of the menu that says text, with icon on macOS. It takes
/// no click.
#[cfg(target_os = "macos")]
pub(super) fn note(app: &AppHandle, text: &str, icon: Icon) -> tauri::Result<IconMenuItem<Wry>> {
    let item = IconMenuItem::new(app, text, false, None, None::<&str>)?;
    item.set_icon_templated(Some(Image::from_bytes(png_of(icon))?))?;
    Ok(item)
}

/// Returns a line of the menu that says text, with icon on macOS. It takes
/// no click.
#[cfg(not(target_os = "macos"))]
pub(super) fn note(app: &AppHandle, text: &str, _: Icon) -> tauri::Result<MenuItem<Wry>> {
    MenuItem::new(app, text, false, None::<&str>)
}

/// Returns the menu bar icon, with a pause badge in its lower right corner
/// while the schedules are paused: a disc with two bars cut out of it, and
/// a gap cut out of the icon around it.
pub(super) fn tray(paused: bool) -> tauri::Result<Image<'static>> {
    let icon = Image::from_bytes(TRAY)?;
    if !paused {
        return Ok(icon);
    }
    let (width, height) = (icon.width(), icon.height());
    let radius = width.min(height) as f32 * BADGE_RADIUS;
    let gap = width.min(height) as f32 * BADGE_GAP;
    let (center_x, center_y) = (width as f32 - radius, height as f32 - radius);
    // The share of a pixel inside an edge at a signed distance, about one
    // pixel wide across the edge.
    let inside = |distance: f32| (distance + 0.5).clamp(0.0, 1.0);
    let mut rgba = icon.rgba().to_vec();
    for (pixel, color) in rgba.chunks_exact_mut(4).enumerate() {
        let x = (pixel as u32 % width) as f32 + 0.5 - center_x;
        let y = (pixel as u32 / width) as f32 + 0.5 - center_y;
        let distance = x.hypot(y);
        let bar =
            inside(radius * 0.5 - y.abs()) * inside(radius * 0.14 - (x.abs() - radius * 0.3).abs());
        let badge = inside(radius - distance) * (1.0 - bar);
        let below = f32::from(color[3]) / 255.0 * (1.0 - inside(radius + gap - distance));
        let alpha = badge + below * (1.0 - badge);
        for (channel, badged) in color.iter_mut().zip(BADGE) {
            let mixed = f32::from(badged) * badge + f32::from(*channel) * below * (1.0 - badge);
            *channel = (mixed / alpha.max(f32::EPSILON)).round() as u8;
        }
        color[3] = (alpha * 255.0).round() as u8;
    }
    Ok(Image::new_owned(rgba, width, height))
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

#[cfg(test)]
mod tests {
    use super::*;

    fn pixel(image: &Image<'_>, x: u32, y: u32) -> Vec<u8> {
        let at = ((y * image.width() + x) * 4) as usize;
        image.rgba()[at..at + 4].to_vec()
    }

    // Paused schedules put a badge of the badge color between two bars in
    // the corner of the icon, and leave the rest of the icon as it is.
    #[test]
    fn paused_schedules_badge_the_icon() {
        let (plain, paused) = (tray(false).unwrap(), tray(true).unwrap());
        let (width, height) = (paused.width(), paused.height());
        // The pixel at the center of the badge, between its bars, at any
        // size of the icon.
        let radius = width.min(height) as f32 * BADGE_RADIUS;
        let center = |side: u32| (side as f32 - radius).floor() as u32;

        let [red, green, blue] = BADGE;
        assert_eq!(
            pixel(&paused, center(width), center(height)),
            [red, green, blue, 255]
        );
        assert_eq!(pixel(&paused, 0, 0), pixel(&plain, 0, 0));
        assert_eq!((plain.width(), plain.height()), (width, height));
    }
}
