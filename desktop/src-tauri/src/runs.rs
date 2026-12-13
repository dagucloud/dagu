// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The runs that need the user: those that wait for an approval, and the
//! latest runs of DAGs that failed. The tray lists them, and a notification
//! tells of each new one (RFC 033 §Everyday use).
//!
//! ```text
//! server --- events/stream, topic dagrunattention, as the desktop user
//!   |        (kept from the run events: a change of the runs wakes it,
//!   |         and it reads no runs)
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

/// The topic of the runs that need the user, without the runs of service
/// DAGs.
const TOPIC: &str = "dagrunattention:all";
/// How long the watcher waits to follow the topic again after the stream
/// ended or failed, as when Dagu stops.
const RETRY: Duration = Duration::from_secs(10);
/// The most notices of one kind that one change of the runs shows. Beyond
/// it, a single notice tells how many runs there are.
const MAX_NOTICES: usize = 3;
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
    /// The newest runs that wait for an approval.
    pub(crate) waiting: Vec<Run>,
    /// Every run that waits for an approval, also beyond the list.
    pub(crate) waiting_count: usize,
    /// The newest of the failed latest runs of the DAGs, of the last 24
    /// hours.
    pub(crate) failed: Vec<Run>,
    /// Every DAG whose latest run failed in the last 24 hours.
    pub(crate) failed_count: usize,
}

/// The runs that need the user (DAGRunAttention of the REST API), the
/// newest first.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Lists {
    waiting: Vec<ListedRun>,
    waiting_count: usize,
    failed: Vec<ListedRun>,
    failed_count: usize,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ListedRun {
    name: String,
    dag_run_id: String,
    failed_step: Option<String>,
    error: Option<String>,
}

/// Identifies a run: the name of its DAG and its ID.
type Key = (String, String);

/// What the user was told of: the runs that waited and failed in the last
/// lists, which is None before the first ones.
#[derive(Default)]
struct Tracker {
    seen: Option<Seen>,
}

struct Seen {
    waiting: HashSet<Key>,
    failed: HashSet<Key>,
}

/// Follows the runs that need the user, and has the tray list them and the
/// OS notify the user of new ones, until the app exits.
pub(crate) fn watch(app: &AppHandle) {
    let app = app.clone();
    thread::spawn(move || {
        let locator = Arc::clone(&app.state::<Arc<Locator>>());
        let mut tracker = Tracker::default();
        loop {
            // The stream ends when Dagu stops or restarts, and fails while
            // it does not run or refuses the topic.
            let _ = locator.follow(TOPIC, |lists: Lists| {
                let (attention, notices) = tracker.update(&lists);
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
    /// Takes the next lists, and returns the runs that need the user, with
    /// the notices of those that newly wait or failed. The first lists
    /// notify of nothing: the tray lists what was there before.
    fn update(&mut self, lists: &Lists) -> (Attention, Vec<Notice>) {
        let seen = Seen {
            waiting: lists.waiting.iter().map(key).collect(),
            failed: lists.failed.iter().map(key).collect(),
        };
        let notices = match &self.seen {
            None => Vec::new(),
            Some(before) => {
                let new_waiting = new_runs(&lists.waiting, &before.waiting);
                let new_failed = new_runs(&lists.failed, &before.failed);
                let mut notices = notices_of(WAITING_KIND, &new_waiting);
                notices.extend(notices_of(FAILED_KIND, &new_failed));
                notices
            }
        };
        self.seen = Some(seen);
        let attention = Attention {
            waiting: lists.waiting.iter().map(listed).collect(),
            waiting_count: lists.waiting_count,
            failed: lists.failed.iter().map(listed).collect(),
            failed_count: lists.failed_count,
        };
        (attention, notices)
    }
}

fn key(run: &ListedRun) -> Key {
    (run.name.clone(), run.dag_run_id.clone())
}

/// Returns the runs of runs that before does not hold.
fn new_runs<'a>(runs: &'a [ListedRun], before: &HashSet<Key>) -> Vec<&'a ListedRun> {
    runs.iter()
        .filter(|run| !before.contains(&key(run)))
        .collect()
}

fn listed(run: &ListedRun) -> Run {
    Run {
        name: run.name.clone(),
        dag_run_id: run.dag_run_id.clone(),
        failed_step: run.failed_step.clone(),
    }
}

/// Returns the notices of kind for runs: one for each, or one for all when
/// there are more than MAX_NOTICES.
fn notices_of(kind: &'static str, runs: &[&ListedRun]) -> Vec<Notice> {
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
fn failure(run: &ListedRun) -> String {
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

    fn run(name: &str, id: &str) -> serde_json::Value {
        serde_json::json!({"name": name, "dagRunId": id, "status": 0})
    }

    fn lists(waiting: &[serde_json::Value], failed: &[serde_json::Value]) -> Lists {
        serde_json::from_value(serde_json::json!({
            "waiting": waiting,
            "waitingCount": waiting.len(),
            "failed": failed,
            "failedCount": failed.len(),
        }))
        .unwrap()
    }

    fn titles(notices: &[Notice]) -> Vec<&str> {
        notices.iter().map(|notice| notice.title.as_str()).collect()
    }

    // The first lists are listed, but only what changes after them is
    // told.
    #[test]
    fn notices_tell_of_runs_that_newly_wait_or_failed() {
        let mut tracker = Tracker::default();
        let mut failed = run("etl", "1");
        failed["failedStep"] = "load".into();
        failed["error"] = "exit status 1".into();

        let (attention, notices) = tracker.update(&lists(&[run("deploy", "2")], &[failed]));
        assert!(notices.is_empty());
        assert_eq!(
            attention,
            Attention {
                waiting: vec![Run {
                    name: "deploy".to_owned(),
                    dag_run_id: "2".to_owned(),
                    failed_step: None,
                }],
                waiting_count: 1,
                failed: vec![Run {
                    name: "etl".to_owned(),
                    dag_run_id: "1".to_owned(),
                    failed_step: Some("load".to_owned()),
                }],
                failed_count: 1,
            }
        );

        let mut newer = run("etl", "4");
        newer["failedStep"] = "load".into();
        let (_, notices) = tracker.update(&lists(
            &[run("report", "3"), run("deploy", "2")],
            &[newer, run("backup", "5")],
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
        assert_eq!(notices[2].body, "Open the run to see why.");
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
        tracker.update(&lists(&[], &[]));
        let (_, notices) = tracker.update(&lists(&[run("deploy", "2")], &[]));
        assert_eq!(titles(&notices), ["deploy is waiting for approval"]);
    }

    #[test]
    fn many_new_runs_are_told_in_one_notice() {
        let mut tracker = Tracker::default();
        tracker.update(&lists(&[], &[]));
        let failed: Vec<_> = (0..=MAX_NOTICES)
            .map(|i| run(&format!("dag{i}"), "1"))
            .collect();

        let (_, notices) = tracker.update(&lists(&[], &failed));

        assert_eq!(titles(&notices), ["4 runs failed"]);
        assert_eq!(notices[0].target, Target::Dagu);
    }
}
