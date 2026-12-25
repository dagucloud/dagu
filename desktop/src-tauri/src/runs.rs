// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! The changes of runs that the user hears of, and the runs that need the
//! user: those that wait for an approval, and the latest runs of DAGs that
//! failed. A notification tells of each change whose status the user did
//! not turn off, and the tray lists the runs (RFC 033 §Everyday use).
//!
//! ```text
//! server --- events/stream, topic dagrunnotices:allnamespaces, as the
//!   |        desktop user (the latest changes of the runs of every
//!   |        namespace, from the run events: it reads no runs, and only a
//!   |        change of a run sends it)
//!   v
//! watcher --> notifications of the changes after the last one seen
//!        \--> refresher: GET namespaces once, then GET dag-run-activity of
//!               |        each, once a change may change the lists, at
//!               |        most every 5 seconds
//!               v
//!             tray: Waiting for Approval, Failed Runs
//! ```

use std::cmp::Reverse;
use std::collections::HashMap;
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
use crate::service::settings::{DEFAULT_NAMESPACE, Notifications};
use crate::tray;
use crate::window::Locator;

/// The topic of the latest changes of the runs of every namespace, without
/// the runs of service DAGs.
const TOPIC: &str = "dagrunnotices:allnamespaces";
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
    /// The namespace of its DAG, by name.
    pub(crate) namespace: String,
    /// The name of its DAG.
    pub(crate) name: String,
    /// What the tray calls the run: the name of its DAG, with the display
    /// name of its namespace while the user sees more than one.
    pub(crate) label: String,
    pub(crate) dag_run_id: String,
    /// The first step that waits or failed, when known.
    pub(crate) step: Option<String>,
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
    /// The name of the run's namespace.
    namespace: Option<String>,
    /// The display name of the run's namespace, which text shows.
    namespace_display_name: Option<String>,
}

impl Change {
    /// Returns the name and the display name of the run's namespace. A change
    /// that names none is of the default namespace.
    fn namespace(&self) -> (&str, &str) {
        let name = self.namespace.as_deref().unwrap_or(DEFAULT_NAMESPACE);
        (name, self.namespace_display_name.as_deref().unwrap_or(name))
    }
}

/// The namespaces that the desktop user can see (NamespaceListResponse of the
/// REST API).
#[derive(Deserialize)]
struct Namespaces {
    namespaces: Vec<Namespace>,
}

#[derive(Clone, Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
struct Namespace {
    name: String,
    display_name: String,
    #[serde(default)]
    state: String,
}

/// The state of a namespace that is being deleted, whose runs no longer
/// count.
const DELETING: &str = "deleting";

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
    waiting_step: Option<String>,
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
    /// The namespaces whose runs the tray lists, which the refresher reads
    /// again when it holds none: once the stream opens, and after a change
    /// of a namespace that it lacks or a namespace's activity that it could
    /// not read.
    namespaces: Mutex<Option<Vec<Namespace>>>,
}

impl Lists {
    /// Reports whether the namespace is one of those whose runs the tray
    /// lists, or that the refresher reads at its next read.
    fn knows(&self, namespace: &str) -> bool {
        self.namespaces
            .lock()
            .unwrap()
            .as_ref()
            .is_none_or(|namespaces| namespaces.iter().any(|known| known.name == namespace))
    }

    /// Reports whether text names the run of the namespace with its namespace,
    /// as while the user sees more than one. Before the namespaces are read,
    /// only the runs of the default namespace go without.
    fn names_namespace(&self, namespace: &str) -> bool {
        match self.namespaces.lock().unwrap().as_ref() {
            Some(namespaces) => namespaces.len() > 1,
            None => namespace != DEFAULT_NAMESPACE,
        }
    }
}

/// Where the user was told up to: the time of the latest change seen of
/// each namespace, which the server orders apart.
#[derive(Default)]
struct Tracker {
    /// The time of the latest change of the first notices, before which
    /// a namespace that shows up later told the user of nothing. None before
    /// the first notices.
    start: Option<i64>,
    last: HashMap<String, i64>,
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
                    // A namespace that the tray lacks is read with the others.
                    let unknown = new.iter().any(|change| !lists.knows(change.namespace().0));
                    if unknown {
                        *lists.namespaces.lock().unwrap() = None;
                    }
                    let changed = !new.is_empty()
                        && (unknown
                            || lists.reading.load(Ordering::SeqCst)
                            || new
                                .iter()
                                .any(|change| changes_lists(change, &lists.runs.lock().unwrap())));
                    if first || changed {
                        let _ = refresh.send(());
                    }
                    if !new.is_empty() {
                        let named = |namespace: &str| lists.names_namespace(namespace);
                        for notice in notices_of(&new, &muted(), profile, named) {
                            notify::post(&notice);
                        }
                    }
                    true
                });
            }
            // Until the stream gives the runs again, the tray lists none
            // rather than ones that may have changed, and reads the namespaces
            // again, as another profile or a restart may have changed them.
            lists.following.store(false, Ordering::SeqCst);
            *lists.runs.lock().unwrap() = Attention::default();
            *lists.namespaces.lock().unwrap() = None;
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
            let read = read_attention(locator, lists);
            // The runs of a profile that no longer runs are not listed.
            if let Ok(runs) = &read
                && lists.following.load(Ordering::SeqCst)
                && locator.profile_id() == profile
            {
                *lists.runs.lock().unwrap() = runs.clone();
                tray::show_runs(app, runs.clone());
            }
            lists.reading.store(false, Ordering::SeqCst);
            thread::sleep(ACTIVITY_GAP);
            if read.is_ok() || !lists.following.load(Ordering::SeqCst) {
                break;
            }
        }
    }
}

/// Reads the runs that need the user in each namespace, and the namespaces
/// first when the lists hold none. A namespace whose activity cannot be read,
/// as one deleted since, lists no runs, and has the next read list the
/// namespaces again. The read fails only when no namespace's activity reads.
fn read_attention(locator: &Locator, lists: &Lists) -> Result<Attention, String> {
    let known = lists.namespaces.lock().unwrap().clone();
    let namespaces = match known {
        Some(namespaces) => namespaces,
        None => {
            let mut listed = locator.namespaces::<Namespaces>()?.namespaces;
            listed.retain(|namespace| namespace.state != DELETING);
            *lists.namespaces.lock().unwrap() = Some(listed.clone());
            listed
        }
    };
    let mut activities = Vec::with_capacity(namespaces.len());
    let mut failure = None;
    for namespace in &namespaces {
        match locator.run_activity::<Activity>(&namespace.name) {
            Ok(activity) => activities.push((namespace, activity)),
            Err(err) => failure = Some(err),
        }
    }
    if let Some(err) = failure {
        *lists.namespaces.lock().unwrap() = None;
        if activities.is_empty() {
            return Err(err);
        }
    }
    Ok(Attention::of(&activities))
}

impl Attention {
    /// Returns the runs that need the user in the activity of each namespace:
    /// those that wait, the longest waiting first, and those that failed,
    /// the newest first.
    fn of(activities: &[(&Namespace, Activity)]) -> Self {
        let named = activities.len() > 1;
        let listed = |namespace: &Namespace, run: &ActivityRun| Run {
            namespace: namespace.name.clone(),
            name: run.name.clone(),
            label: label(&run.name, named.then_some(namespace.display_name.as_str())),
            dag_run_id: run.dag_run_id.clone(),
            step: run.waiting_step.clone().or_else(|| run.failed_step.clone()),
        };
        let mut waiting = Vec::new();
        let mut failed = Vec::new();
        for (namespace, activity) in activities {
            for run in activity.active.iter().filter(|run| run.status == WAITING) {
                waiting.push((run.started_at, listed(namespace, run)));
            }
            for run in activity.attention.iter().filter(|run| run.status == FAILED) {
                failed.push((run.finished_at.or(run.started_at), listed(namespace, run)));
            }
        }
        // Each namespace's runs come in order; the sorts, which keep it,
        // merge the namespaces.
        waiting.sort_by_key(|(started_at, _)| *started_at);
        failed.sort_by_key(|(finished_at, _)| Reverse(*finished_at));
        Self {
            waiting: waiting.into_iter().map(|(_, run)| run).collect(),
            failed: failed.into_iter().map(|(_, run)| run).collect(),
        }
    }
}

/// Returns what text calls the run of the DAG name: the name, with the
/// display name of its namespace when one is given.
fn label(name: &str, namespace: Option<&str>) -> String {
    match namespace {
        Some(namespace) => format!("{name} ({namespace})"),
        None => name.to_owned(),
    }
}

/// Whether a change may change what the tray lists: a run that newly waits
/// or failed, a listed run that changes, or a new run of a DAG listed as
/// failed.
fn changes_lists(change: &Change, lists: &Attention) -> bool {
    let (namespace, run) = (change.namespace().0, &change.run);
    let listed = |listed: &Run| listed.namespace == namespace && listed.name == run.name;
    matches!(run.status, WAITING | FAILED)
        || lists
            .waiting
            .iter()
            .any(|waiting| listed(waiting) && waiting.dag_run_id == run.dag_run_id)
        || lists.failed.iter().any(listed)
}

impl Tracker {
    /// Takes the next notices, and returns the changes after the latest one
    /// seen of their namespace, the oldest first. The first notices tell of
    /// nothing: they show what happened before.
    fn update<'a>(&mut self, notices: &'a Notices) -> Vec<&'a Change> {
        let first = self.start.is_none();
        let start = *self.start.get_or_insert_with(|| {
            notices
                .changes
                .iter()
                .map(|change| change.changed_at)
                .max()
                .unwrap_or(0)
        });
        let mut new = Vec::new();
        let mut latest: HashMap<&str, i64> = HashMap::new();
        for change in notices.changes.iter().rev() {
            let namespace = change.namespace().0;
            if !first && change.changed_at > self.last.get(namespace).copied().unwrap_or(start) {
                new.push(change);
            }
            let seen = latest.entry(namespace).or_insert(change.changed_at);
            *seen = (*seen).max(change.changed_at);
        }
        for (namespace, seen) in latest {
            let last =
                self.last
                    .entry(namespace.to_owned())
                    .or_insert(if first { seen } else { start });
            *last = (*last).max(seen);
        }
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
/// profile, but those of muted statuses, workflows, and namespaces: for each
/// status, one for each run, which offers to mute its workflow and namespace,
/// or one for all when there are more than MAX_NOTICES. A notice names the
/// namespace of its run where named reports true for it.
fn notices_of(
    changes: &[&Change],
    muted: &Notifications,
    profile: &str,
    named: impl Fn(&str) -> bool,
) -> Vec<Notice> {
    let mut notices = Vec::new();
    for (status, kind) in TOLD_STATUSES {
        if muted.muted.iter().any(|muted| muted == kind) {
            continue;
        }
        let changes: Vec<&Change> = changes
            .iter()
            .copied()
            .filter(|change| {
                change.run.status == status && !muted.mutes(change.namespace().0, &change.run.name)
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
            let (namespace, display_name) = change.namespace();
            let name = label(&run.name, named(namespace).then_some(display_name));
            let (title, body) = one(status, &name, run);
            Notice {
                kind,
                title,
                body,
                target: Target::Run {
                    namespace: namespace.to_owned(),
                    name: run.name.clone(),
                    dag_run_id: run.dag_run_id.clone(),
                },
                actions: Action::mutes(profile, change.namespace(), &run.name),
            }
        }));
    }
    notices
}

/// Returns the title and body of the notice of run, which reached status
/// and which name calls.
fn one(status: u8, name: &str, run: &ActivityRun) -> (String, String) {
    match status {
        WAITING => (
            tf("notice.waiting", &[("name", &name)]),
            match &run.waiting_step {
                Some(step) => tf("notice.stepWaiting", &[("step", step)]),
                None => t("notice.waitingBody").to_owned(),
            },
        ),
        SUCCEEDED => (tf("notice.succeeded", &[("name", &name)]), finished(run)),
        PARTIALLY_SUCCEEDED => (
            tf("notice.partiallySucceeded", &[("name", &name)]),
            failure(run),
        ),
        ABORTED => (tf("notice.aborted", &[("name", &name)]), failure(run)),
        REJECTED => (tf("notice.rejected", &[("name", &name)]), failure(run)),
        _ => (tf("notice.failed", &[("name", &name)]), failure(run)),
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
    use crate::service::settings::MutedWorkflow;

    /// The ID of the profile whose runs the tests tell of.
    const PROFILE: &str = "0b1c";

    fn change(at: i64, name: &str, id: &str, status: u8) -> serde_json::Value {
        serde_json::json!({
            "changedAt": at,
            "run": {"name": name, "dagRunId": id, "status": status},
        })
    }

    /// change of a run of the namespace, whose display name is display.
    fn change_in(
        namespace: &str,
        display: &str,
        at: i64,
        name: &str,
        status: u8,
    ) -> serde_json::Value {
        let mut change = change(at, name, &at.to_string(), status);
        change["namespace"] = namespace.into();
        change["namespaceDisplayName"] = display.into();
        change
    }

    /// Notices of changes, the newest first, as the server gives them.
    fn notices(changes: &[serde_json::Value]) -> Notices {
        serde_json::from_value(serde_json::json!({ "changes": changes })).unwrap()
    }

    fn titles(notices: &[Notice]) -> Vec<&str> {
        notices.iter().map(|notice| notice.title.as_str()).collect()
    }

    /// Names no namespace in a notice.
    fn unnamed(_: &str) -> bool {
        false
    }

    // The first notices only show where the user starts; each later change
    // is told once, also when the stream gives it again after a restart. A
    // change that names no namespace is one of the default namespace.
    #[test]
    fn each_change_after_the_first_notices_is_told_once() {
        let mut tracker = Tracker::default();
        let before = [change(1, "etl", "1", FAILED)];
        assert!(tracker.update(&notices(&before)).is_empty());

        let mut failed = change(3, "etl", "2", FAILED);
        failed["run"]["failedStep"] = "load".into();
        failed["run"]["error"] = "exit status 1".into();
        let mut waiting = change(2, "deploy", "3", WAITING);
        waiting["run"]["waitingStep"] = "approve-prod".into();
        let later = notices(&[failed, waiting, before[0].clone()]);
        let new = tracker.update(&later);
        let told = notices_of(&new, &Notifications::default(), PROFILE, unnamed);
        assert_eq!(
            titles(&told),
            ["etl failed", "deploy is waiting for approval"]
        );
        assert_eq!(told[0].body, "load: exit status 1");
        assert_eq!(told[1].body, "Step approve-prod is waiting for you.");
        assert_eq!(
            told[1].target,
            Target::Run {
                namespace: DEFAULT_NAMESPACE.to_owned(),
                name: "deploy".to_owned(),
                dag_run_id: "3".to_owned(),
            }
        );
        assert!(tracker.update(&later).is_empty());
    }

    // The changes of each namespace are told after the latest one seen of
    // that namespace, as the server orders each namespace's changes apart; a
    // namespace that shows up later tells of what changed after the start.
    // A notice names the namespace of its run where asked, and opens the run
    // there.
    #[test]
    fn the_changes_of_each_namespace_are_told() {
        let mut tracker = Tracker::default();
        let before = [
            change_in("ops", "Operations", 5, "sync", FAILED),
            change_in("data", "Data", 2, "etl", FAILED),
        ];
        assert!(tracker.update(&notices(&before)).is_empty());

        let later = notices(&[
            change_in("ml", "ML", 7, "train", FAILED),
            before[0].clone(),
            change_in("ml", "ML", 4, "score", FAILED),
            change_in("data", "Data", 3, "etl", FAILED),
            before[1].clone(),
        ]);
        let new = tracker.update(&later);
        let told = notices_of(&new, &Notifications::default(), PROFILE, |namespace| {
            namespace != "data"
        });
        assert_eq!(titles(&told), ["etl failed", "train (ML) failed"]);
        assert_eq!(
            told[1].target,
            Target::Run {
                namespace: "ml".to_owned(),
                name: "train".to_owned(),
                dag_run_id: "7".to_owned(),
                approval: false,
            }
        );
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

        let told = notices_of(&new, &Notifications::default(), PROFILE, unnamed);
        assert_eq!(titles(&told), ["etl was aborted", "report succeeded"]);
        assert_eq!(told[1].body, "Finished in 1m 5s.");
        let muted = Notifications {
            muted: vec!["succeeded".to_owned()],
            ..Notifications::default()
        };
        let told = notices_of(&new, &muted, PROFILE, unnamed);
        assert_eq!(titles(&told), ["etl was aborted"]);
    }

    // The runs of a muted workflow or namespace tell nothing, nor count
    // towards the notice of many runs. A workflow is muted in its namespace
    // alone. The notice of one run offers to mute its workflow and its
    // namespace, which it names by its display name.
    #[test]
    fn muted_workflows_and_namespaces_tell_nothing() {
        let mut tracker = Tracker::default();
        tracker.update(&notices(&[]));
        let later = notices(&[
            change_in("ops", "Operations", 6, "sync", FAILED),
            change_in("ops", "Operations", 5, "backup", FAILED),
            change(4, "etl", "4", FAILED),
            change_in("data", "Data", 3, "etl", FAILED),
            change(2, "etl", "2", FAILED),
            change(1, "report", "1", FAILED),
        ]);
        let new = tracker.update(&later);

        let told = notices_of(&new, &Notifications::default(), PROFILE, unnamed);
        assert_eq!(titles(&told), ["6 runs failed"]);
        assert!(told[0].actions.is_empty());

        let workflow = |namespace: &str, name: &str| MutedWorkflow {
            namespace: namespace.to_owned(),
            name: name.to_owned(),
        };
        let muted = Notifications {
            muted_workflows: vec![workflow(DEFAULT_NAMESPACE, "etl")],
            muted_namespaces: vec!["ops".to_owned()],
            ..Notifications::default()
        };
        let told = notices_of(&new, &muted, PROFILE, unnamed);
        assert_eq!(titles(&told), ["report failed", "etl failed"]);
        assert_eq!(
            told[1].actions,
            [
                Action::Mute {
                    profile: PROFILE.to_owned(),
                    source: Source::Workflow {
                        namespace: "data".to_owned(),
                        name: "etl".to_owned(),
                    },
                    label: "etl".to_owned(),
                },
                Action::Mute {
                    profile: PROFILE.to_owned(),
                    source: Source::Namespace {
                        name: "data".to_owned(),
                    },
                    label: "Data".to_owned(),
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
        let told = notices_of(&new, &Notifications::default(), PROFILE, unnamed);

        assert_eq!(titles(&told), ["4 runs failed"]);
        assert_eq!(told[0].target, Target::Dagu);
    }

    // The tray reads the activity again for a run that newly waits or
    // failed, and for a change of a run or DAG of a namespace that it lists.
    #[test]
    fn changes_of_listed_runs_change_the_lists() {
        let run = |namespace: &str, name: &str, id: &str| Run {
            namespace: namespace.to_owned(),
            name: name.to_owned(),
            label: name.to_owned(),
            dag_run_id: id.to_owned(),
            step: None,
        };
        let lists = Attention {
            waiting: vec![run("ops", "deploy", "1")],
            failed: vec![run(DEFAULT_NAMESPACE, "etl", "2")],
        };
        let change = |namespace: &str, name: &str, id: &str, status: u8| -> Change {
            let mut change = change(1, name, id, status);
            change["namespace"] = namespace.into();
            serde_json::from_value(change).unwrap()
        };

        assert!(changes_lists(&change("ops", "report", "3", FAILED), &lists));
        assert!(changes_lists(&change("ops", "deploy", "1", 1), &lists));
        assert!(!changes_lists(
            &change(DEFAULT_NAMESPACE, "deploy", "1", 1),
            &lists
        ));
        assert!(changes_lists(
            &change(DEFAULT_NAMESPACE, "etl", "4", 5),
            &lists
        ));
        assert!(!changes_lists(&change("ops", "etl", "4", 5), &lists));
        assert!(!changes_lists(
            &change("ops", "report", "3", SUCCEEDED),
            &lists
        ));
    }

    // The tray lists the runs of every namespace, each namespace's in its
    // order, and names the namespace of each while there is more than one.
    #[test]
    fn the_runs_of_every_namespace_are_listed() {
        let activity = |active: serde_json::Value, attention: serde_json::Value| -> Activity {
            serde_json::from_value(serde_json::json!({"active": active, "attention": attention}))
                .unwrap()
        };
        let run = |name: &str, status: u8, started: i64, finished: i64| serde_json::json!({"name": name, "dagRunId": name, "status": status, "startedAt": started, "finishedAt": finished});
        let namespace = |name: &str, display_name: &str| Namespace {
            name: name.to_owned(),
            display_name: display_name.to_owned(),
            state: "active".to_owned(),
        };
        let (ops, data) = (namespace("ops", "Operations"), namespace("data", "Data"));
        let activities = [
            (
                &ops,
                activity(
                    serde_json::json!([run("deploy", WAITING, 20, 0)]),
                    serde_json::json!([run("sync", FAILED, 1, 50), run("backup", FAILED, 1, 10)]),
                ),
            ),
            (
                &data,
                activity(
                    serde_json::json!([run("review", WAITING, 10, 0)]),
                    serde_json::json!([run("etl", FAILED, 1, 30)]),
                ),
            ),
        ];

        let runs = Attention::of(&activities);
        let labels = |runs: &[Run]| runs.iter().map(|run| run.label.clone()).collect::<Vec<_>>();
        assert_eq!(
            labels(&runs.waiting),
            ["review (Data)", "deploy (Operations)"]
        );
        assert_eq!(
            labels(&runs.failed),
            ["sync (Operations)", "etl (Data)", "backup (Operations)"]
        );
        assert_eq!(runs.failed[1].namespace, "data");

        let runs = Attention::of(&activities[..1]);
        assert_eq!(labels(&runs.failed), ["sync", "backup"]);
    }
}
