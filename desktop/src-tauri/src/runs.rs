// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The changes of runs that the user hears of, and the runs that need the
//! user: those that wait for an approval, and the latest runs of DAGs that
//! failed. A notification tells of each change whose status the user did
//! not turn off, and the tray lists the runs (RFC 033 §Everyday use).
//!
//! ```text
//! server --- events/stream, topic dagrunnotices, as the desktop user
//!   |        (the latest changes of runs, from the run events: it reads
//!   |         no runs, and only a change of a run sends it)
//!   v
//! watcher --> notifications of the changes after the last one seen
//!        \--> refresher: GET dag-run-activity, once a change may change
//!               |        the lists, at most every 5 seconds
//!               v
//!             tray: Waiting for Approval, Failed Runs
//! ```

use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{self, Receiver};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;

use serde::Deserialize;
use tauri::{AppHandle, Manager};

use crate::i18n::{t, tf};
use crate::notify::{self, Action, Notice, Target};
use crate::service;
use crate::service::settings::Notifications;
use crate::tray;
use crate::window::Locator;

/// The topic of the latest changes of runs, without the runs of service
/// DAGs.
const TOPIC: &str = "dagrunnotices:all";
/// How long the watcher waits to follow the topic again after the stream
/// ended or failed, as when Dagu stops.
const RETRY: Duration = Duration::from_secs(10);
/// The shortest time between two reads of the activity, whose reads grow
/// with the DAGs.
const ACTIVITY_GAP: Duration = Duration::from_secs(5);
/// The most notices of one status that one change of the runs shows.
/// Beyond it, a single notice tells how many runs there are.
const MAX_NOTICES: usize = 3;
// The statuses of a run (the Status of the REST API).
const FAILED: u8 = 2;
const ABORTED: u8 = 3;
const SUCCEEDED: u8 = 4;
const PARTIALLY_SUCCEEDED: u8 = 6;
const WAITING: u8 = 7;
const REJECTED: u8 = 8;

/// The statuses that notices tell of, with the key that the settings save
/// for each, in the order of Settings.
pub(crate) const TOLD_STATUSES: [(u8, &str); 6] = [
    (FAILED, "failed"),
    (WAITING, "waiting"),
    (REJECTED, "rejected"),
    (ABORTED, "aborted"),
    (PARTIALLY_SUCCEEDED, "partiallySucceeded"),
    (SUCCEEDED, "succeeded"),
];

/// A run that the tray lists.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct Run {
    /// The name of its DAG.
    pub(crate) name: String,
    pub(crate) dag_run_id: String,
    /// The first step that failed, when known.
    pub(crate) failed_step: Option<String>,
}

/// The runs that need the user.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub(crate) struct Attention {
    /// The runs that wait for an approval, the longest waiting first.
    pub(crate) waiting: Vec<Run>,
    /// The latest run of each DAG whose latest run was created in the
    /// last 24 hours and failed, the newest first.
    pub(crate) failed: Vec<Run>,
}

/// The latest changes of runs (DAGRunNotices of the REST API), the newest
/// first.
#[derive(Deserialize)]
struct Notices {
    changes: Vec<Change>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Change {
    /// When the server read the change, later for each change.
    changed_at: i64,
    run: ActivityRun,
    /// The name of the run's project.
    project: Option<String>,
    /// The display name of the run's project, which text shows.
    project_display_name: Option<String>,
}

impl Change {
    /// Returns the name and the display name of the run's project, when
    /// the change names it.
    fn project(&self) -> Option<(&str, &str)> {
        let name = self.project.as_deref()?;
        Some((name, self.project_display_name.as_deref().unwrap_or(name)))
    }
}

/// The members of the activity (DAGRunActivity of the REST API) that the
/// tray lists.
#[derive(Deserialize)]
struct Activity {
    /// The latest run of each DAG whose latest run did not succeed.
    attention: Vec<ActivityRun>,
    /// The runs that run, wait, or are queued.
    active: Vec<ActivityRun>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ActivityRun {
    name: String,
    dag_run_id: String,
    status: u8,
    failed_step: Option<String>,
    error: Option<String>,
    started_at: Option<i64>,
    finished_at: Option<i64>,
}

/// What the tray lists, shared by the watcher and the refresher.
#[derive(Default)]
struct Lists {
    runs: Mutex<Attention>,
    /// Set while the refresher reads the activity, which a change during
    /// the read may leave stale.
    reading: AtomicBool,
    /// Set while the stream of changes is open, outside which the tray
    /// lists no runs.
    following: AtomicBool,
}

/// Where the user was told up to: the time of the latest change seen,
/// which is None before the first notices.
#[derive(Default)]
struct Tracker {
    last: Option<i64>,
}

/// Follows the changes of runs, and has the OS notify the user of them and
/// the tray list the runs that need the user, until the app exits.
pub(crate) fn watch(app: &AppHandle) {
    let locator = Arc::clone(&app.state::<Arc<Locator>>());
    let lists = Arc::new(Lists::default());
    let (refresh, wanted) = mpsc::channel();
    thread::spawn({
        let (app, locator, lists) = (app.clone(), Arc::clone(&locator), Arc::clone(&lists));
        move || refresh_lists(&app, &locator, &lists, &wanted)
    });
    let app = app.clone();
    thread::spawn(move || {
        let mut tracker = Tracker::default();
        let mut tracked = locator.profile_id();
        loop {
            let profile = locator.profile_id();
            // The changes of another profile's runs are no news: its first
            // notices show where the user starts again.
            if profile != tracked {
                tracker = Tracker::default();
                tracked.clone_from(&profile);
            }
            // The stream ends when Dagu stops or restarts, or the app runs
            // another profile, and fails while Dagu does not run or refuses
            // the topic.
            if let Some(profile) = &profile {
                let _ = locator.follow(TOPIC, profile, |notices: Notices| {
                    let first = !lists.following.swap(true, Ordering::SeqCst);
                    let new = tracker.update(&notices);
                    let changed = !new.is_empty()
                        && (lists.reading.load(Ordering::SeqCst)
                            || new.iter().any(|change| {
                                changes_lists(&change.run, &lists.runs.lock().unwrap())
                            }));
                    if first || changed {
                        let _ = refresh.send(());
                    }
                    if !new.is_empty() {
                        for notice in notices_of(&new, &muted(), profile) {
                            notify::post(&notice);
                        }
                    }
                    true
                });
            }
            // Until the stream gives the runs again, the tray lists none
            // rather than ones that may have changed.
            lists.following.store(false, Ordering::SeqCst);
            *lists.runs.lock().unwrap() = Attention::default();
            tray::show_runs(&app, Attention::default());
            thread::sleep(RETRY);
        }
    });
}

/// Reads the activity once wanted asks, and has the tray list its runs.
/// The asks that arrive while it reads or waits ACTIVITY_GAP take one more
/// read. A read that fails is tried again while the stream stays open.
fn refresh_lists(app: &AppHandle, locator: &Locator, lists: &Lists, wanted: &Receiver<()>) {
    while wanted.recv().is_ok() {
        loop {
            while wanted.try_recv().is_ok() {}
            lists.reading.store(true, Ordering::SeqCst);
            let profile = locator.profile_id();
            let read = locator.run_activity::<Activity>();
            // The runs of a profile that no longer runs are not listed.
            if let Ok(activity) = &read
                && lists.following.load(Ordering::SeqCst)
                && locator.profile_id() == profile
            {
                let runs = Attention::of(activity);
                *lists.runs.lock().unwrap() = runs.clone();
                tray::show_runs(app, runs);
            }
            lists.reading.store(false, Ordering::SeqCst);
            thread::sleep(ACTIVITY_GAP);
            if read.is_ok() || !lists.following.load(Ordering::SeqCst) {
                break;
            }
        }
    }
}

impl Attention {
    fn of(activity: &Activity) -> Self {
        let listed = |runs: &[ActivityRun], status: u8| {
            runs.iter()
                .filter(|run| run.status == status)
                .map(|run| Run {
                    name: run.name.clone(),
                    dag_run_id: run.dag_run_id.clone(),
                    failed_step: run.failed_step.clone(),
                })
                .collect()
        };
        Self {
            waiting: listed(&activity.active, WAITING),
            failed: listed(&activity.attention, FAILED),
        }
    }
}

/// Whether a change of run may change what the tray lists: a run that
/// newly waits or failed, a listed run that changes, or a new run of a DAG
/// listed as failed.
fn changes_lists(run: &ActivityRun, lists: &Attention) -> bool {
    matches!(run.status, WAITING | FAILED)
        || lists
            .waiting
            .iter()
            .any(|listed| listed.name == run.name && listed.dag_run_id == run.dag_run_id)
        || lists.failed.iter().any(|listed| listed.name == run.name)
}

impl Tracker {
    /// Takes the next notices, and returns the changes after the latest one
    /// seen, the oldest first. The first notices tell of nothing: they show
    /// what happened before.
    fn update<'a>(&mut self, notices: &'a Notices) -> Vec<&'a Change> {
        let latest = notices.changes.iter().map(|change| change.changed_at).max();
        let new = match self.last {
            Some(last) => notices
                .changes
                .iter()
                .rev()
                .filter(|change| change.changed_at > last)
                .collect(),
            None => Vec::new(),
        };
        self.last = Some(self.last.into_iter().chain(latest).max().unwrap_or(0));
        new
    }
}

/// Returns the notifications that the user turned off.
fn muted() -> Notifications {
    service::desktop_folder()
        .and_then(|desktop| service::settings::read(&service::settings_file(&desktop)))
        .map(|settings| settings.notifications)
        .unwrap_or_default()
}

/// Returns the notices of changes of the runs of the profile with the ID
/// profile, but those of muted statuses, workflows, and projects: for each
/// status, one for each run, which offers to mute its workflow and project,
/// or one for all when there are more than MAX_NOTICES.
fn notices_of(changes: &[&Change], muted: &Notifications, profile: &str) -> Vec<Notice> {
    let mut notices = Vec::new();
    for (status, kind) in TOLD_STATUSES {
        if muted.muted.iter().any(|muted| muted == kind) {
            continue;
        }
        let changes: Vec<&Change> = changes
            .iter()
            .copied()
            .filter(|change| {
                change.run.status == status
                    && !muted.mutes(&change.run.name, change.project.as_deref())
            })
            .collect();
        if changes.len() > MAX_NOTICES {
            notices.push(Notice {
                kind,
                title: many(status, changes.len()),
                body: t("notice.openDagu").to_owned(),
                target: Target::Dagu,
                actions: Vec::new(),
            });
            continue;
        }
        notices.extend(changes.into_iter().map(|change| {
            let run = &change.run;
            let (title, body) = one(status, run);
            Notice {
                kind,
                title,
                body,
                target: Target::Run {
                    name: run.name.clone(),
                    dag_run_id: run.dag_run_id.clone(),
                    approval: status == WAITING,
                },
                actions: Action::mutes(profile, &run.name, change.project()),
            }
        }));
    }
    notices
}

/// Returns the title and body of the notice of run, which reached status.
fn one(status: u8, run: &ActivityRun) -> (String, String) {
    let name = &run.name;
    match status {
        WAITING => (
            tf("notice.waiting", &[("name", name)]),
            t("notice.waitingBody").to_owned(),
        ),
        SUCCEEDED => (tf("notice.succeeded", &[("name", name)]), finished(run)),
        PARTIALLY_SUCCEEDED => (
            tf("notice.partiallySucceeded", &[("name", name)]),
            failure(run),
        ),
        ABORTED => (tf("notice.aborted", &[("name", name)]), failure(run)),
        REJECTED => (tf("notice.rejected", &[("name", name)]), failure(run)),
        _ => (tf("notice.failed", &[("name", name)]), failure(run)),
    }
}

/// Returns the title of the notice of count runs that reached status.
fn many(status: u8, count: usize) -> String {
    match status {
        WAITING => tf("notice.manyWaiting", &[("count", &count)]),
        SUCCEEDED => tf("notice.manySucceeded", &[("count", &count)]),
        PARTIALLY_SUCCEEDED => tf("notice.manyPartiallySucceeded", &[("count", &count)]),
        ABORTED => tf("notice.manyAborted", &[("count", &count)]),
        REJECTED => tf("notice.manyRejected", &[("count", &count)]),
        _ => tf("notice.manyFailed", &[("count", &count)]),
    }
}

/// Returns what a notice says of how long run took.
fn finished(run: &ActivityRun) -> String {
    match (run.started_at, run.finished_at) {
        (Some(started), Some(finished)) if finished >= started => {
            let seconds = finished - started;
            match (seconds / 3600, seconds / 60 % 60, seconds % 60) {
                (0, 0, s) => tf("notice.finishedSeconds", &[("s", &s)]),
                (0, m, s) => tf("notice.finishedMinutes", &[("m", &m), ("s", &s)]),
                (h, m, _) => tf("notice.finishedHours", &[("h", &h), ("m", &m)]),
            }
        }
        _ => t("notice.seeOutput").to_owned(),
    }
}

/// Returns what a notice says of why run did not succeed.
fn failure(run: &ActivityRun) -> String {
    match (&run.failed_step, &run.error) {
        (Some(step), Some(error)) => format!("{step}: {error}"),
        (Some(step), None) => tf("notice.stepFailed", &[("step", step)]),
        (None, Some(error)) => error.clone(),
        (None, None) => t("notice.seeWhy").to_owned(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::notify::Source;

    /// The ID of the profile whose runs the tests tell of.
    const PROFILE: &str = "0b1c";

    fn change(at: i64, name: &str, id: &str, status: u8) -> serde_json::Value {
        serde_json::json!({
            "changedAt": at,
            "run": {"name": name, "dagRunId": id, "status": status},
        })
    }

    /// Notices of changes, the newest first, as the server gives them.
    fn notices(changes: &[serde_json::Value]) -> Notices {
        serde_json::from_value(serde_json::json!({ "changes": changes })).unwrap()
    }

    fn titles(notices: &[Notice]) -> Vec<&str> {
        notices.iter().map(|notice| notice.title.as_str()).collect()
    }

    // The first notices only show where the user starts; each later change
    // is told once, also when the stream gives it again after a restart.
    #[test]
    fn each_change_after_the_first_notices_is_told_once() {
        let mut tracker = Tracker::default();
        let before = [change(1, "etl", "1", FAILED)];
        assert!(tracker.update(&notices(&before)).is_empty());

        let mut failed = change(3, "etl", "2", FAILED);
        failed["run"]["failedStep"] = "load".into();
        failed["run"]["error"] = "exit status 1".into();
        let later = notices(&[failed, change(2, "deploy", "3", WAITING), before[0].clone()]);
        let new = tracker.update(&later);
        let told = notices_of(&new, &Notifications::default(), PROFILE);
        assert_eq!(
            titles(&told),
            ["etl failed", "deploy is waiting for approval"]
        );
        assert_eq!(told[0].body, "load: exit status 1");
        assert_eq!(
            told[1].target,
            Target::Run {
                name: "deploy".to_owned(),
                dag_run_id: "3".to_owned(),
                approval: true,
            }
        );
        assert!(tracker.update(&later).is_empty());
    }

    // A status that the user turned off tells nothing, and the others still
    // tell.
    #[test]
    fn muted_statuses_tell_nothing() {
        let mut tracker = Tracker::default();
        tracker.update(&notices(&[]));
        let mut succeeded = change(2, "report", "1", SUCCEEDED);
        succeeded["run"]["startedAt"] = 100.into();
        succeeded["run"]["finishedAt"] = 165.into();
        let later = notices(&[succeeded, change(1, "etl", "2", ABORTED)]);
        let new = tracker.update(&later);

        let told = notices_of(&new, &Notifications::default(), PROFILE);
        assert_eq!(titles(&told), ["etl was aborted", "report succeeded"]);
        assert_eq!(told[1].body, "Finished in 1m 5s.");
        let muted = Notifications {
            muted: vec!["succeeded".to_owned()],
            ..Notifications::default()
        };
        let told = notices_of(&new, &muted, PROFILE);
        assert_eq!(titles(&told), ["etl was aborted"]);
    }

    // The runs of a muted workflow or project tell nothing, nor count
    // towards the notice of many runs. The notice of one run offers to
    // mute its workflow, and its project when the change names it.
    #[test]
    fn muted_workflows_and_projects_tell_nothing() {
        let mut tracker = Tracker::default();
        tracker.update(&notices(&[]));
        let mut in_ops = change(5, "sync", "5", FAILED);
        in_ops["project"] = "ops".into();
        in_ops["projectDisplayName"] = "Operations".into();
        let mut also_in_ops = change(4, "backup", "4", FAILED);
        also_in_ops["project"] = "ops".into();
        let later = notices(&[
            in_ops,
            also_in_ops,
            change(3, "etl", "3", FAILED),
            change(2, "etl", "2", FAILED),
            change(1, "report", "1", FAILED),
        ]);
        let new = tracker.update(&later);

        let told = notices_of(&new, &Notifications::default(), PROFILE);
        assert_eq!(titles(&told), ["5 runs failed"]);
        assert!(told[0].actions.is_empty());

        let muted = Notifications {
            muted_workflows: vec!["etl".to_owned()],
            muted_projects: vec!["ops".to_owned()],
            ..Notifications::default()
        };
        let told = notices_of(&new, &muted, PROFILE);
        assert_eq!(titles(&told), ["report failed"]);
        assert_eq!(told[0].actions, Action::mutes(PROFILE, "report", None));

        let muted = Notifications {
            muted_workflows: vec!["etl".to_owned(), "report".to_owned()],
            ..Notifications::default()
        };
        let told = notices_of(&new, &muted, PROFILE);
        assert_eq!(titles(&told), ["backup failed", "sync failed"]);
        assert_eq!(
            told[1].actions,
            [
                Action::Mute {
                    profile: PROFILE.to_owned(),
                    source: Source::Workflow("sync".to_owned()),
                    label: "sync".to_owned(),
                },
                Action::Mute {
                    profile: PROFILE.to_owned(),
                    source: Source::Project("ops".to_owned()),
                    label: "Operations".to_owned(),
                },
            ]
        );
    }

    #[test]
    fn many_changes_are_told_in_one_notice() {
        let mut tracker = Tracker::default();
        tracker.update(&notices(&[]));
        let failed: Vec<_> = (0..=MAX_NOTICES as i64)
            .map(|i| change(i + 1, &format!("dag{i}"), "1", FAILED))
            .collect();

        let failed = notices(&failed);
        let new = tracker.update(&failed);
        let told = notices_of(&new, &Notifications::default(), PROFILE);

        assert_eq!(titles(&told), ["4 runs failed"]);
        assert_eq!(told[0].target, Target::Dagu);
    }

    // The tray reads the activity again for a run that newly waits or
    // failed, and for a change of a run or DAG that it lists.
    #[test]
    fn changes_of_listed_runs_change_the_lists() {
        let lists = Attention {
            waiting: vec![Run {
                name: "deploy".to_owned(),
                dag_run_id: "1".to_owned(),
                failed_step: None,
            }],
            failed: vec![Run {
                name: "etl".to_owned(),
                dag_run_id: "2".to_owned(),
                failed_step: None,
            }],
        };
        let run = |name: &str, id: &str, status: u8| -> ActivityRun {
            serde_json::from_value(change(1, name, id, status)["run"].clone()).unwrap()
        };

        assert!(changes_lists(&run("report", "3", FAILED), &lists));
        assert!(changes_lists(&run("deploy", "1", 1), &lists));
        assert!(changes_lists(&run("etl", "4", 5), &lists));
        assert!(!changes_lists(&run("report", "3", SUCCEEDED), &lists));
    }
}
