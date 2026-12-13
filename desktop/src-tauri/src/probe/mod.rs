// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The probe of a test build (feature `probe`, `--probe`): it serves a
//! fixture profile with `dagu` as the desktop service, opens the window of
//! Dagu on it as the app does, and runs the scenario of `probe.js` in its
//! pages. Only the save dialog is stood in for, saves going to a folder of
//! the probe, and on Linux the desktop's notification server, which keeps
//! the notices of the app and clicks one. It never runs in a release build. It replaces the profile and
//! the desktop user of the Desktop folder, so it runs only on a machine
//! kept for it, such as a CI runner.
//!
//! ```text
//! probe.js (each page) --- IPC: probe ---> step, data, saves, restart
//!   |                                                          |
//!   +--- the window: bridge, protocol, streams, downloads      v
//!                                  fixture profile <--- dagu start-all
//! ```
//!
//! A step that fails does not stop the scenario. The probe prints the
//! outcome of each step, and exits with 0 once all pass, and with 1 when
//! one fails or the scenario runs out of time.

mod fixture;
#[cfg(target_os = "linux")]
mod notifications;

use std::fmt::Write as _;
use std::fs::{self, OpenOptions};
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::thread;
use std::time::Duration;

use serde::Deserialize;
use serde_json::{Map, Value, json};
use tauri::ipc::CapabilityBuilder;
use tauri::{AppHandle, Manager, RunEvent, Window};

use crate::window;
use fixture::{Fixture, Service};

/// The argument that runs the probe.
pub(crate) const FLAG: &str = "--probe";
/// The script that runs the scenario in each page of the window, after the
/// bridge.
pub(crate) const SCRIPT: &str = include_str!("probe.js");
/// How long the whole scenario may take.
const TIMEOUT: Duration = Duration::from_secs(600);
/// The step that the first page of the UI runs.
const FIRST_STEP: &str = "load";
/// How long a page may wait for a notice when it does not say.
const NOTICE_TIMEOUT: Duration = Duration::from_secs(30);

/// The state of the probe that outlives each page.
struct Probe {
    saves: PathBuf,
    context: Value,
    service: Mutex<Service>,
    progress: Mutex<Progress>,
    /// The notification server that the probe stands in for on Linux.
    #[cfg(target_os = "linux")]
    notifications: notifications::Server,
}

#[derive(Default)]
struct Progress {
    /// The step that the next page runs.
    step: Option<String>,
    /// What the scenario keeps from page to page.
    data: Map<String, Value>,
    /// The files of the saves, in order.
    saved: Vec<PathBuf>,
    /// The outcome of each step that ended, as a line of the summary.
    outcomes: Vec<String>,
    failed: bool,
}

/// What a page asks of the probe.
#[derive(Deserialize)]
#[serde(tag = "kind", rename_all = "camelCase")]
enum Action {
    /// The step to run, the data, and the fixture.
    Context,
    /// Records the outcome of step, detail when it passed or error when it
    /// failed, and makes next the step that runs next; without next, the
    /// scenario ends.
    Done {
        step: String,
        detail: Option<String>,
        error: Option<String>,
        next: Option<String>,
        #[serde(default)]
        data: Map<String, Value>,
    },
    /// Adds data to what the scenario keeps, as a step that waits for its
    /// page to reload does.
    Keep {
        #[serde(default)]
        data: Map<String, Value>,
    },
    /// Restarts the service, as a new generation, and answers once it
    /// answers on the socket again.
    Restart,
    /// The files that saves completed, with their bytes.
    Saves,
    /// Prints message.
    Log { message: String },
    /// The notice whose summary is summary that the app showed, once it
    /// does within seconds; on Linux only.
    Notified {
        summary: String,
        seconds: Option<u64>,
    },
    /// Clicks the notice id; on Linux only.
    Click { id: u32 },
}

/// Runs the probe, and returns its exit code when it cannot finish.
pub(crate) fn run() -> i32 {
    let fixture = match Fixture::prepare() {
        Ok(fixture) => fixture,
        Err(err) => {
            eprintln!("probe: {err}");
            return 1;
        }
    };
    // The server takes its name before the app looks for it.
    #[cfg(target_os = "linux")]
    let notifications = match notifications::Server::start() {
        Ok(server) => server,
        Err(err) => {
            eprintln!("probe: {err}");
            return 1;
        }
    };
    let probe = Probe {
        #[cfg(target_os = "linux")]
        notifications,
        saves: fixture.saves,
        context: fixture.context,
        service: Mutex::new(fixture.service),
        progress: Mutex::new(Progress {
            step: Some(FIRST_STEP.to_owned()),
            ..Progress::default()
        }),
    };
    let app = window::build(tauri::Builder::default().manage(probe).setup(|app| {
        // The window's own capability does not grant the probe's command.
        app.add_capability(
            CapabilityBuilder::new("probe")
                .window("dagu-*")
                .permission("allow-probe"),
        )?;
        let handle = app.handle().clone();
        thread::spawn(move || {
            thread::sleep(TIMEOUT);
            let step = handle.state::<Probe>().progress().step.clone();
            finish(&handle, Some(format!("timed out in step {step:?}")));
        });
        window::show(app.handle());
        // The app tells of the runs that change, as it does outside the
        // probe.
        crate::notify::setup(app.handle());
        crate::runs::watch(app.handle());
        Ok(())
    }));
    app.run(|app, event| {
        if let RunEvent::Exit = event {
            finish(
                app,
                Some("the app exited before the scenario ended".to_owned()),
            );
        }
    });
    1
}

/// Returns the file in which a save of a file named name goes, in place of
/// the one that the user would pick, or None outside the probe.
pub(crate) fn save_path(window: &Window, name: &str) -> Option<PathBuf> {
    let probe = window.try_state::<Probe>()?;
    let name = Path::new(name).file_name().unwrap_or_default();
    let mut progress = probe.progress();
    let path = probe.saves.join(format!(
        "{}-{}",
        progress.saved.len(),
        name.to_string_lossy()
    ));
    progress.saved.push(path.clone());
    Some(path)
}

/// Answers action, an [`Action`] from a page of the window.
#[tauri::command]
pub(crate) async fn probe(app: AppHandle, action: Value) -> Result<Value, String> {
    let action: Action = serde_json::from_value(action).map_err(|err| err.to_string())?;
    tauri::async_runtime::spawn_blocking(move || answer(&app, action))
        .await
        .map_err(|err| err.to_string())?
}

fn answer(app: &AppHandle, action: Action) -> Result<Value, String> {
    let probe = app.state::<Probe>();
    match action {
        Action::Context => {
            let progress = probe.progress();
            Ok(json!({
                "step": progress.step,
                "data": progress.data,
                "fixture": probe.context,
            }))
        }
        Action::Done {
            step,
            detail,
            error,
            next,
            data,
        } => {
            let mut progress = probe.progress();
            let outcome = match error {
                Some(error) => {
                    progress.failed = true;
                    format!("FAILED {step}: {error}")
                }
                None => format!("ok {step}: {}", detail.unwrap_or_default()),
            };
            println!("probe: {outcome}");
            progress.outcomes.push(outcome);
            progress.data.extend(data);
            progress.step.clone_from(&next);
            drop(progress);
            if next.is_none() {
                finish(app, None);
            }
            Ok(Value::Null)
        }
        Action::Keep { data } => {
            probe.progress().data.extend(data);
            Ok(Value::Null)
        }
        Action::Restart => {
            println!("probe: restarting dagu");
            let mut service = probe.service.lock().unwrap_or_else(PoisonError::into_inner);
            service.stop();
            service.start()?;
            println!("probe: dagu answers again");
            Ok(Value::Null)
        }
        Action::Saves => {
            let saved = probe.progress().saved.clone();
            // A save writes a partial file and renames it, so a file that
            // exists is whole.
            let files: Vec<Value> = saved
                .iter()
                .filter_map(|path| {
                    let bytes = fs::read(path).ok()?;
                    let name = path.file_name()?.to_string_lossy().into_owned();
                    Some(json!({ "name": name, "bytes": bytes }))
                })
                .collect();
            Ok(Value::Array(files))
        }
        Action::Log { message } => {
            println!("probe: {message}");
            Ok(Value::Null)
        }
        Action::Notified { summary, seconds } => {
            let timeout = seconds.map_or(NOTICE_TIMEOUT, Duration::from_secs);
            notified(&probe, &summary, timeout)
        }
        Action::Click { id } => click(&probe, id),
    }
}

#[cfg(target_os = "linux")]
fn notified(probe: &Probe, summary: &str, timeout: Duration) -> Result<Value, String> {
    Ok(probe
        .notifications
        .notified(summary, timeout)
        .unwrap_or(Value::Null))
}

#[cfg(target_os = "linux")]
fn click(probe: &Probe, id: u32) -> Result<Value, String> {
    probe.notifications.click(id).map(|()| Value::Null)
}

#[cfg(not(target_os = "linux"))]
fn notified(_: &Probe, _: &str, _: Duration) -> Result<Value, String> {
    Err(ONLY_LINUX.to_owned())
}

#[cfg(not(target_os = "linux"))]
fn click(_: &Probe, _: u32) -> Result<Value, String> {
    Err(ONLY_LINUX.to_owned())
}

/// Why the notification server answers on Linux only.
#[cfg(not(target_os = "linux"))]
const ONLY_LINUX: &str = "The probe stands in for the notification server on Linux only";

/// Stops the service, reports the outcomes of the steps and failure, a
/// failure of the scenario itself, and exits.
fn finish(app: &AppHandle, failure: Option<String>) -> ! {
    let probe = app.state::<Probe>();
    probe
        .service
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .stop();
    let mut progress = probe.progress();
    if let Some(failure) = failure {
        progress.failed = true;
        progress.outcomes.push(format!("FAILED {failure}"));
    }
    let verdict = if progress.failed { "failed" } else { "passed" };
    println!("probe: the scenario {verdict}");
    summarize(&progress.outcomes);
    std::process::exit(i32::from(progress.failed))
}

/// Adds outcomes to the summary of a GitHub Actions job.
fn summarize(outcomes: &[String]) {
    let Some(path) = std::env::var_os("GITHUB_STEP_SUMMARY") else {
        return;
    };
    let mut summary = format!("### Window probe on {}\n\n", std::env::consts::OS);
    for outcome in outcomes {
        let _ = writeln!(summary, "- {outcome}");
    }
    if let Ok(mut file) = OpenOptions::new().append(true).create(true).open(path) {
        let _ = file.write_all(summary.as_bytes());
    }
}

impl Probe {
    fn progress(&self) -> std::sync::MutexGuard<'_, Progress> {
        self.progress.lock().unwrap_or_else(PoisonError::into_inner)
    }
}
