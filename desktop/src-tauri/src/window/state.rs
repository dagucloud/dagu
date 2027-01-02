// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! What the windows of Dagu keep between starts, in `window.json` of the
//! Desktop folder: their place, their zoom, and the look of the page, which
//! a new window has before its page loads.

use std::fs;
use std::sync::mpsc::{self, Receiver, Sender};
use std::sync::{Mutex, PoisonError};
use std::thread;
use std::time::Duration;

use serde::{Deserialize, Serialize};
use tauri::{
    AppHandle, LogicalPosition, LogicalSize, Manager, Monitor, PhysicalPosition, Position, State,
    Theme, WebviewWindow, Window,
};

use crate::service;

const FILE: &str = "window.json";
/// The zooms that Zoom In and Zoom Out step through, as browsers do.
const ZOOMS: [f64; 11] = [0.5, 0.67, 0.75, 0.8, 0.9, 1.0, 1.1, 1.25, 1.5, 1.75, 2.0];
/// How far a window opens from the one that is open already.
const CASCADE: f64 = 28.0;
/// The part of the title bar that a screen has to show, so that the user can
/// take hold of the window.
const GRIP: (f64, f64) = (80.0, 20.0);
/// How long a window has to keep its place before the place is kept. It is
/// longer than the steps of a drag and of the animation that maximizes.
const REST: Duration = Duration::from_millis(500);

/// The place of a window. Its size is in points, on macOS with the title bar,
/// which a page may cover. Its corner is in the unit in which the OS lays out
/// its screens: pixels on Windows, else points.
#[derive(Clone, Copy, Debug, PartialEq, Deserialize, Serialize)]
pub(super) struct Frame {
    x: f64,
    y: f64,
    width: f64,
    height: f64,
    /// Whether the window fills its screen. The rest is then the place to
    /// which it returns.
    #[serde(default)]
    maximized: bool,
}

/// The look of the page, which the bars of its window follow.
#[derive(Clone, Copy, Debug, Default, PartialEq, Deserialize, Serialize)]
#[serde(default)]
pub(super) struct Appearance {
    /// The theme that the user chose in the UI, or None for that of the OS.
    pub(super) theme: Option<Theme>,
    /// The color of the sidebar, which the title bar continues on macOS.
    pub(super) sidebar: Option<(u8, u8, u8)>,
}

#[derive(Clone, Copy, Debug, PartialEq, Deserialize, Serialize)]
#[serde(default)]
struct Kept {
    frame: Option<Frame>,
    zoom: f64,
    appearance: Appearance,
}

impl Default for Kept {
    fn default() -> Self {
        Self {
            frame: None,
            zoom: 1.0,
            appearance: Appearance::default(),
        }
    }
}

/// How a page changes its zoom.
#[derive(Clone, Copy, Debug, Deserialize)]
#[serde(rename_all = "lowercase")]
pub(crate) enum Zoom {
    In,
    Out,
    Reset,
}

/// What the windows keep, which the app manages.
pub(super) struct WindowState {
    kept: Mutex<Kept>,
    /// Takes each window that moves or changes its size.
    moved: Sender<Window>,
}

impl WindowState {
    pub(super) fn load() -> Self {
        let mut kept: Kept = service::desktop_folder()
            .and_then(|folder| fs::read(folder.join(FILE)))
            .ok()
            .and_then(|data| serde_json::from_slice(&data).ok())
            .unwrap_or_default();
        kept.zoom = kept.zoom.clamp(ZOOMS[0], ZOOMS[ZOOMS.len() - 1]);
        let (moved, moves) = mpsc::channel::<Window>();
        thread::spawn(move || at_rest(&moves, REST, |window| keep_frame(&window)));
        Self {
            kept: Mutex::new(kept),
            moved,
        }
    }

    fn get(&self) -> Kept {
        *self.kept.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Changes what the windows keep, and writes it when it differs.
    fn update(&self, change: impl FnOnce(&mut Kept)) -> Kept {
        let mut kept = self.kept.lock().unwrap_or_else(PoisonError::into_inner);
        let before = *kept;
        change(&mut kept);
        if *kept != before
            && let Err(err) = write(&kept)
        {
            eprintln!("Dagu Desktop: cannot keep the state of the window: {err}");
        }
        *kept
    }

    pub(super) fn appearance(&self) -> Appearance {
        self.get().appearance
    }
}

fn write(kept: &Kept) -> std::io::Result<()> {
    let data = serde_json::to_vec(kept)?;
    service::write_private(&service::desktop_folder()?.join(FILE), &data)
}

/// Gives window, which does not show yet, the zoom of the others and the
/// place of the last one, or one beside open, a window that shows.
pub(super) fn restore(window: &WebviewWindow, open: Option<&WebviewWindow>) -> tauri::Result<()> {
    let kept = window.state::<WindowState>().get();
    if kept.zoom != 1.0 {
        window.set_zoom(kept.zoom)?;
    }
    let beside = match open {
        Some(open) => read_frame(&open.as_ref().window(), kept.frame)?.map(beside),
        None => None,
    };
    let Some(frame) = beside.or(kept.frame) else {
        return Ok(());
    };
    let screens: Vec<Area> = window.available_monitors()?.iter().map(area).collect();
    // A screen that is gone leaves the window at the center of another one,
    // no larger than that screen.
    if in_reach(&frame, &screens) {
        window.set_position(corner(frame.x, frame.y))?;
        let height = frame.height - title_bar_height(&window.as_ref().window())?;
        window.set_size(LogicalSize::new(frame.width, height))?;
    }
    if frame.maximized {
        window.maximize()?;
    }
    Ok(())
}

/// Keeps the place of window once it rests there, for an end of the app that
/// closes no window, and as the place to which a maximized window returns.
pub(super) fn keep_frame_at_rest(window: &Window) {
    let _ = window.state::<WindowState>().moved.send(window.clone());
}

/// Calls keep with the last of moves each time that none follows for rest.
fn at_rest<T>(moves: &Receiver<T>, rest: Duration, keep: impl Fn(T)) {
    while let Ok(mut last) = moves.recv() {
        while let Ok(next) = moves.recv_timeout(rest) {
            last = next;
        }
        keep(last);
    }
}

/// Keeps the place of window for the next one.
pub(super) fn keep_frame(window: &Window) {
    let state = window.state::<WindowState>();
    match read_frame(window, state.get().frame) {
        Ok(frame) => {
            state.update(|kept| kept.frame = frame);
        }
        Err(err) => eprintln!("Dagu Desktop: cannot read the place of the window: {err}"),
    }
}

/// Returns the place of window, or before while it has none of its own, as
/// in full screen.
fn read_frame(window: &Window, before: Option<Frame>) -> tauri::Result<Option<Frame>> {
    if window.is_minimized()? || window.is_fullscreen()? {
        return Ok(before);
    }
    let maximized = window.is_maximized()?;
    if maximized && let Some(before) = before {
        return Ok(Some(Frame {
            maximized,
            ..before
        }));
    }
    let scale = window.scale_factor()?;
    let size = window.inner_size()?.to_logical::<f64>(scale);
    let (x, y) = in_layout(window.outer_position()?, scale);
    Ok(Some(Frame {
        x,
        y,
        width: size.width,
        height: size.height + title_bar_height(window)?,
        maximized,
    }))
}

/// Returns the height of the title bar over the page of window on macOS, or 0
/// where the page covers it. The size of a window counts none elsewhere.
fn title_bar_height(window: &Window) -> tauri::Result<f64> {
    if !cfg!(target_os = "macos") {
        return Ok(0.0);
    }
    let scale = window.scale_factor()?;
    let outer = window.outer_size()?.to_logical::<f64>(scale);
    let inner = window.inner_size()?.to_logical::<f64>(scale);
    Ok(outer.height - inner.height)
}

fn beside(frame: Frame) -> Frame {
    Frame {
        x: frame.x + CASCADE,
        y: frame.y + CASCADE,
        maximized: false,
        ..frame
    }
}

/// An area of the layout of the screens, in the unit of a [`Frame`]'s corner.
#[derive(Clone, Copy)]
struct Area {
    x: f64,
    y: f64,
    width: f64,
    height: f64,
    /// The size of a point: the scale of the screen on Windows, else 1.
    point: f64,
}

fn area(monitor: &Monitor) -> Area {
    let area = monitor.work_area();
    let scale = monitor.scale_factor();
    let (x, y) = in_layout(area.position, scale);
    let (width, height) = in_layout(
        PhysicalPosition::new(area.size.width as i32, area.size.height as i32),
        scale,
    );
    Area {
        x,
        y,
        width,
        height,
        point: if cfg!(windows) { scale } else { 1.0 },
    }
}

/// Reports whether one of screens shows enough of the title bar of frame.
fn in_reach(frame: &Frame, screens: &[Area]) -> bool {
    screens.iter().any(|screen| {
        let right = frame.x + frame.width * screen.point;
        let shown = right.min(screen.x + screen.width) - frame.x.max(screen.x);
        let bottom = frame.y + GRIP.1 * screen.point;
        shown >= GRIP.0 * screen.point && frame.y >= screen.y && bottom <= screen.y + screen.height
    })
}

/// Converts position into the unit of a [`Frame`]'s corner.
fn in_layout(position: PhysicalPosition<i32>, scale: f64) -> (f64, f64) {
    if cfg!(windows) {
        (position.x.into(), position.y.into())
    } else {
        position.to_logical::<f64>(scale).into()
    }
}

fn corner(x: f64, y: f64) -> Position {
    if cfg!(windows) {
        PhysicalPosition::new(x, y).into()
    } else {
        LogicalPosition::new(x, y).into()
    }
}

/// Changes the zoom of every window of Dagu, which share it.
pub(crate) fn zoom(app: &AppHandle, change: Zoom) {
    let kept = app
        .state::<WindowState>()
        .update(|kept| kept.zoom = zoomed(kept.zoom, change));
    let told = format!(
        "window.dispatchEvent(new CustomEvent('dagu:zoom', {{ detail: {} }}))",
        kept.zoom
    );
    for window in super::dagu_windows(app) {
        let _ = window.set_zoom(kept.zoom);
        let _ = window.eval(&told);
    }
}

fn zoomed(zoom: f64, change: Zoom) -> f64 {
    let step = match change {
        Zoom::In => ZOOMS.into_iter().find(|step| *step > zoom),
        Zoom::Out => ZOOMS.into_iter().rev().find(|step| *step < zoom),
        Zoom::Reset => Some(1.0),
    };
    step.unwrap_or(zoom)
}

#[tauri::command]
pub(super) fn zoom_page(app: AppHandle, change: Zoom) {
    zoom(&app, change);
}

/// Shows the look of the page in the bars of its window, and keeps it for the
/// next window. Windows may differ, as an open page does not follow a theme
/// that the user chooses in another one.
#[tauri::command]
pub(super) fn set_appearance(
    window: WebviewWindow,
    state: State<'_, WindowState>,
    appearance: Appearance,
) {
    state.update(|kept| kept.appearance = appearance);
    // On macOS, a theme holds for the whole app: a page that follows the OS
    // in another window would take it for a change of the OS.
    #[cfg(target_os = "macos")]
    let _ = window.set_background_color(appearance.title_bar());
    #[cfg(not(target_os = "macos"))]
    let _ = window.set_theme(appearance.theme);
}

/// Lets the page of window reach under the title bar on macOS, where it then
/// draws the bar itself around the buttons of the window. Returns the zoom of
/// the page, which those buttons do not follow.
#[tauri::command]
pub(super) fn cover_title_bar(
    window: WebviewWindow,
    state: State<'_, WindowState>,
) -> tauri::Result<f64> {
    let zoom = state.get().zoom;
    // A page that reloads covers it already.
    if title_bar_height(&window.as_ref().window())? == 0.0 {
        return Ok(zoom);
    }
    let (corner, size) = (window.outer_position()?, window.outer_size()?);
    window.set_title_bar_style(tauri::TitleBarStyle::Overlay)?;
    // macOS keeps the size of the page, so the window would get smaller.
    window.set_size(size)?;
    window.set_position(corner)?;
    Ok(zoom)
}

#[cfg(target_os = "macos")]
impl Appearance {
    /// The color behind the transparent title bar, or None for that of the OS.
    pub(super) fn title_bar(&self) -> Option<tauri::window::Color> {
        self.sidebar
            .map(|(red, green, blue)| tauri::window::Color(red, green, blue, u8::MAX))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const FRAME: Frame = Frame {
        x: 100.0,
        y: 50.0,
        width: 1280.0,
        height: 800.0,
        maximized: false,
    };
    const LAPTOP: Area = Area {
        x: 0.0,
        y: 25.0,
        width: 1512.0,
        height: 920.0,
        point: 1.0,
    };
    /// A screen to the left of the laptop, which its layout gives negative
    /// coordinates.
    const LEFT: Area = Area {
        x: -1920.0,
        y: 0.0,
        width: 1920.0,
        height: 1080.0,
        point: 1.0,
    };

    #[test]
    fn frame_in_reach() {
        let at = |x, y| Frame { x, y, ..FRAME };
        assert!(in_reach(&FRAME, &[LAPTOP]));
        assert!(in_reach(&at(-1900.0, 10.0), &[LAPTOP, LEFT]));
        // The screen is gone.
        assert!(!in_reach(&at(-1900.0, 10.0), &[LAPTOP]));
        // Only an edge of the title bar shows, or none of it.
        assert!(!in_reach(&at(1500.0, 50.0), &[LAPTOP]));
        assert!(!in_reach(&at(100.0, 940.0), &[LAPTOP]));
        assert!(!in_reach(&at(100.0, -400.0), &[LAPTOP]));
        // On Windows at 200%, its 1280 points are 2560 of the layout.
        let scaled = Area {
            point: 2.0,
            ..LAPTOP
        };
        assert!(in_reach(&at(-1500.0, 50.0), &[scaled]));
        assert!(!in_reach(&at(-2450.0, 50.0), &[scaled]));
    }

    #[test]
    fn keeps_the_last_move_at_rest() {
        let (moved, moves) = mpsc::channel();
        let kept = Mutex::new(Vec::new());
        for place in [1, 2, 3] {
            moved.send(place).unwrap();
        }
        drop(moved);
        at_rest(&moves, Duration::ZERO, |place| {
            kept.lock().unwrap().push(place);
        });
        assert_eq!(*kept.lock().unwrap(), [3]);
    }

    #[test]
    fn zoom_steps() {
        assert_eq!(zoomed(1.0, Zoom::In), 1.1);
        assert_eq!(zoomed(1.0, Zoom::Out), 0.9);
        assert_eq!(zoomed(1.75, Zoom::Reset), 1.0);
        // The ends stay.
        assert_eq!(zoomed(2.0, Zoom::In), 2.0);
        assert_eq!(zoomed(0.5, Zoom::Out), 0.5);
    }

    #[test]
    fn kept_reads_what_it_wrote() {
        let kept = Kept {
            frame: Some(FRAME),
            zoom: 1.25,
            appearance: Appearance {
                theme: Some(Theme::Dark),
                sidebar: Some((10, 10, 12)),
            },
        };
        let data = serde_json::to_vec(&kept).unwrap();
        assert_eq!(serde_json::from_slice::<Kept>(&data).unwrap(), kept);
        assert_eq!(serde_json::from_str::<Kept>("{}").unwrap(), Kept::default());
    }
}
