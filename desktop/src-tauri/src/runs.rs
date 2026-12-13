// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The runs that need the user: those that wait for an approval, and the
//! latest runs of DAGs that failed. The tray lists them, and a notification
//! tells of each new one (RFC 033 §Everyday use).
//!
//! ```text
//! server --- events/stream, topic dagrunactivity, as the desktop user
//!   |        (the topic of the web UI's activity: one read for both,
//!   |         again only after runs change)
//!   v
//! watcher --> tray: Waiting for Approval, Failed Runs
//!        \--> notifications of the runs that newly wait or failed
//! ```

use std::collections::HashSet;
use std::sync::Arc;
use std::thread;
use std::time::Duration;

use serde::Deserialize;
use tauri::{AppHandle, Manager};

use crate::notify::{self, Notice, Target};
use crate::tray;
use crate::window::Locator;

/// The topic of the activity of the last 24 hours without the runs of
/// service DAGs, as the web UI names it, so that both share its reads.
const TOPIC: &str = "dagrunactivity:excludeServiceDAGRuns=true&hours=24";
/// How long the watcher waits to follow the topic again after the stream
/// ended or failed, as when Dagu stops.
const RETRY: Duration = Duration::from_secs(10);
/// The most notices of one kind that one change of the activity shows.
/// Beyond it, a single notice tells how many runs there are.
const MAX_NOTICES: usize = 3;
// The statuses of a run (the Status of the REST API).
const FAILED: u8 = 2;
const WAITING: u8 = 7;
// The kinds of notices.
const FAILED_KIND: &str = "failed";
const WAITING_KIND: &str = "waiting";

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

/// The members of the activity (DAGRunActivity of the REST API) that the
/// watcher reads.
#[derive(Deserialize)]
struct Activity {
    /// The newest runs created in the window.
    runs: Vec<ActivityRun>,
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
}

/// Identifies a run: the name of its DAG and its ID.
type Key = (String, String);

/// What the user was told of: the runs that waited and failed in the last
/// activity, which is None before the first one.
#[derive(Default)]
struct Tracker {
    seen: Option<Seen>,
}

struct Seen {
    waiting: HashSet<Key>,
    failed: HashSet<Key>,
}

/// Follows the activity of the server, and has the tray list the runs that
/// need the user and the OS notify the user of new ones, until the app
/// exits.
pub(crate) fn watch(app: &AppHandle) {
    let app = app.clone();
    thread::spawn(move || {
        let locator = Arc::clone(&app.state::<Arc<Locator>>());
        let mut tracker = Tracker::default();
        loop {
            // The stream ends when Dagu stops or restarts, and fails while
            // it does not run or the desktop user cannot read the activity.
            let _ = locator.follow(TOPIC, |activity: Activity| {
                let (attention, notices) = tracker.update(&activity);
                tray::show_runs(&app, attention);
                for notice in &notices {
                    notify::post(notice);
                }
                true
            });
            // Until the stream gives the runs again, the tray lists none
            // rather than ones that may have changed.
            tray::show_runs(&app, Attention::default());
            thread::sleep(RETRY);
        }
    });
}

impl Tracker {
    /// Takes the next activity, and returns the runs that need the user,
    /// with the notices of those that newly wait or failed. The first
    /// activity notifies of nothing: the tray lists what was there before.
    fn update(&mut self, activity: &Activity) -> (Attention, Vec<Notice>) {
        let waiting: Vec<&ActivityRun> = activity
            .active
            .iter()
            .filter(|run| run.status == WAITING)
            .collect();
        let failed: Vec<&ActivityRun> = activity
            .attention
            .iter()
            .filter(|run| run.status == FAILED)
            .collect();
        // A failed run that a newer run of its DAG followed is no longer in
        // attention, but still tells of a failure among the newest runs.
        let failures: Vec<&ActivityRun> = failed
            .iter()
            .copied()
            .chain(activity.runs.iter().filter(|run| run.status == FAILED))
            .collect();
        let seen = Seen {
            waiting: waiting.iter().map(|run| key(run)).collect(),
            failed: failures.iter().map(|run| key(run)).collect(),
        };
        let notices = match &self.seen {
            None => Vec::new(),
            Some(before) => {
                let new_waiting = unique_new(&waiting, &before.waiting);
                let new_failed = unique_new(&failures, &before.failed);
                let mut notices = notices_of(WAITING_KIND, &new_waiting);
                notices.extend(notices_of(FAILED_KIND, &new_failed));
                notices
            }
        };
        self.seen = Some(seen);
        let attention = Attention {
            waiting: waiting.into_iter().map(listed).collect(),
            failed: failed.into_iter().map(listed).collect(),
        };
        (attention, notices)
    }
}

fn key(run: &ActivityRun) -> Key {
    (run.name.clone(), run.dag_run_id.clone())
}

/// Returns the runs of runs that before does not hold, each once.
fn unique_new<'a>(runs: &[&'a ActivityRun], before: &HashSet<Key>) -> Vec<&'a ActivityRun> {
    let mut new = HashSet::new();
    runs.iter()
        .copied()
        .filter(|run| !before.contains(&key(run)) && new.insert(key(run)))
        .collect()
}

fn listed(run: &ActivityRun) -> Run {
    Run {
        name: run.name.clone(),
        dag_run_id: run.dag_run_id.clone(),
        failed_step: run.failed_step.clone(),
    }
}

/// Returns the notices of kind for runs: one for each, or one for all when
/// there are more than MAX_NOTICES.
fn notices_of(kind: &'static str, runs: &[&ActivityRun]) -> Vec<Notice> {
    if runs.len() > MAX_NOTICES {
        let title = match kind {
            WAITING_KIND => format!("{} runs are waiting for approval", runs.len()),
            _ => format!("{} runs failed", runs.len()),
        };
        return vec![Notice {
            kind,
            title,
            body: "Open Dagu to see them.".to_owned(),
            target: Target::Dagu,
        }];
    }
    runs.iter()
        .map(|run| {
            let (title, body) = match kind {
                WAITING_KIND => (
                    format!("{} is waiting for approval", run.name),
                    "Open the run to approve or reject it.".to_owned(),
                ),
                _ => (format!("{} failed", run.name), failure(run)),
            };
            Notice {
                kind,
                title,
                body,
                target: Target::Run {
                    name: run.name.clone(),
                    dag_run_id: run.dag_run_id.clone(),
                    approval: kind == WAITING_KIND,
                },
            }
        })
        .collect()
}

/// Returns what a notice says of why run failed.
fn failure(run: &ActivityRun) -> String {
    match (&run.failed_step, &run.error) {
        (Some(step), Some(error)) => format!("{step}: {error}"),
        (Some(step), None) => format!("Step {step} failed."),
        (None, Some(error)) => error.clone(),
        (None, None) => "Open the run to see why.".to_owned(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn run(name: &str, id: &str, status: u8) -> serde_json::Value {
        serde_json::json!({"name": name, "dagRunId": id, "status": status})
    }

    fn activity(
        runs: &[serde_json::Value],
        attention: &[serde_json::Value],
        active: &[serde_json::Value],
    ) -> Activity {
        serde_json::from_value(serde_json::json!({
            "from": 0,
            "to": 0,
            "runs": runs,
            "attention": attention,
            "active": active,
            "upcoming": [],
            "queues": [],
        }))
        .unwrap()
    }

    fn titles(notices: &[Notice]) -> Vec<&str> {
        notices.iter().map(|notice| notice.title.as_str()).collect()
    }

    // The first activity is listed, but only what changes after it is
    // told.
    #[test]
    fn notices_tell_of_runs_that_newly_wait_or_failed() {
        let mut tracker = Tracker::default();
        let mut failed = run("etl", "1", FAILED);
        failed["failedStep"] = "load".into();
        failed["error"] = "exit status 1".into();

        let (attention, notices) = tracker.update(&activity(
            &[],
            &[failed.clone()],
            &[run("deploy", "2", WAITING), run("report", "3", 1)],
        ));
        assert!(notices.is_empty());
        assert_eq!(
            attention,
            Attention {
                waiting: vec![Run {
                    name: "deploy".to_owned(),
                    dag_run_id: "2".to_owned(),
                    failed_step: None,
                }],
                failed: vec![Run {
                    name: "etl".to_owned(),
                    dag_run_id: "1".to_owned(),
                    failed_step: Some("load".to_owned()),
                }],
            }
        );

        let mut newer = run("etl", "4", FAILED);
        newer["failedStep"] = "load".into();
        let (_, notices) = tracker.update(&activity(
            &[run("backup", "5", FAILED)],
            &[newer],
            &[run("deploy", "2", WAITING), run("report", "3", WAITING)],
        ));
        assert_eq!(
            titles(&notices),
            [
                "report is waiting for approval",
                "etl failed",
                "backup failed"
            ]
        );
        assert_eq!(notices[1].body, "Step load failed.");
        assert_eq!(
            notices[1].target,
            Target::Run {
                name: "etl".to_owned(),
                dag_run_id: "4".to_owned(),
                approval: false,
            }
        );
        assert_eq!(
            notices[0].target,
            Target::Run {
                name: "report".to_owned(),
                dag_run_id: "3".to_owned(),
                approval: true,
            }
        );

        // A run that waits again, at a later approval, is told again.
        tracker.update(&activity(&[], &[], &[]));
        let (_, notices) = tracker.update(&activity(&[], &[], &[run("deploy", "2", WAITING)]));
        assert_eq!(titles(&notices), ["deploy is waiting for approval"]);
    }

    // A failed run listed both in attention and among the newest runs is
    // told once.
    #[test]
    fn a_failure_is_told_once() {
        let mut tracker = Tracker::default();
        tracker.update(&activity(&[], &[], &[]));

        let failed = [run("etl", "1", FAILED)];
        let (_, notices) = tracker.update(&activity(&failed, &failed, &[]));

        assert_eq!(titles(&notices), ["etl failed"]);
        assert_eq!(notices[0].body, "Open the run to see why.");
    }

    #[test]
    fn many_new_runs_are_told_in_one_notice() {
        let mut tracker = Tracker::default();
        tracker.update(&activity(&[], &[], &[]));
        let failed: Vec<_> = (0..=MAX_NOTICES)
            .map(|i| run(&format!("dag{i}"), "1", FAILED))
            .collect();

        let (_, notices) = tracker.update(&activity(&failed, &[], &[]));

        assert_eq!(titles(&notices), ["4 runs failed"]);
        assert_eq!(notices[0].target, Target::Dagu);
    }
}
