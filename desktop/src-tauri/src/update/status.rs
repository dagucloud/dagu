// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! How far an update of the app is, which the menu and the windows of Dagu
//! show.
//!
//! ```text
//! checker, install --change--> status --+--> menu: update::offer
//!                                       +--> each page that follows it
//!
//!          +--> UpToDate
//! Checking +--> Downloading --> Ready --> Installing --> the app restarts
//!          +--> Failed <----------+-----------+
//! ```

use std::collections::HashMap;
use std::sync::{Mutex, MutexGuard, PoisonError};

use serde::Serialize;
use tauri::ipc::Channel;

/// How far the app is with an update.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize)]
#[serde(
    tag = "stage",
    rename_all = "camelCase",
    rename_all_fields = "camelCase"
)]
pub(super) enum Stage {
    /// The app has not checked yet.
    #[default]
    Idle,
    Checking,
    Downloading {
        version: String,
        downloaded_bytes: u64,
        /// The size of the download, when the server tells it.
        total_bytes: Option<u64>,
    },
    /// The update waits for a restart.
    Ready {
        version: String,
    },
    Installing {
        version: String,
    },
    /// The app, of this version, is the newest.
    UpToDate {
        version: String,
    },
    Failed {
        message: String,
    },
}

/// What a page learns of the update.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Status {
    #[serde(flatten)]
    stage: Stage,
    /// Whether the windows show the stage. A check that the user did not
    /// ask for stays out of them until an update is ready.
    shown: bool,
    /// The version that the last restart installed, until the user
    /// dismisses it.
    updated_to: Option<String>,
}

impl Status {
    /// Returns the status of an app that starts, after a restart that
    /// installed the version updated_to.
    pub(super) fn new(updated_to: Option<String>) -> Self {
        Self {
            updated_to,
            ..Self::default()
        }
    }

    pub(super) fn stage(&self) -> &Stage {
        &self.stage
    }

    /// Shows the stage in the windows, as the user asked for the update. A
    /// check follows unless one is under way or an update is ready.
    pub(super) fn ask(&mut self) {
        if matches!(
            self.stage,
            Stage::Idle | Stage::UpToDate { .. } | Stage::Failed { .. }
        ) {
            self.stage = Stage::Checking;
        }
        self.show();
    }

    /// Hides the stage from the windows, until another version is ready or
    /// the user asks again.
    pub(super) fn dismiss(&mut self) {
        self.shown = false;
        self.updated_to = None;
    }

    fn show(&mut self) {
        self.shown = true;
        self.updated_to = None;
    }

    /// Records what the checker does or found. An update that is ready
    /// stays on offer while the checker looks for a newer one, and an
    /// install ends in a restart or in fail_install.
    pub(super) fn check(&mut self, stage: Stage) {
        match (&self.stage, &stage) {
            (Stage::Installing { .. }, _) => return,
            (Stage::Ready { version: old }, Stage::Ready { version: new }) if old == new => return,
            (_, Stage::Ready { .. }) => self.show(),
            (Stage::Ready { .. }, _) => return,
            _ => {}
        }
        self.stage = stage;
    }

    pub(super) fn install(&mut self, version: String) {
        self.stage = Stage::Installing { version };
        self.show();
    }

    pub(super) fn fail_install(&mut self, message: String) {
        self.stage = Stage::Failed { message };
    }

    /// Forgets a result that the last page that showed it took along, so
    /// that a window opened later does not tell it again.
    fn close(&mut self) {
        if matches!(self.stage, Stage::UpToDate { .. } | Stage::Failed { .. }) {
            self.shown = false;
        }
    }
}

/// The status, and the pages that follow it.
#[derive(Default)]
pub(super) struct Board(Mutex<Followed>);

#[derive(Default)]
struct Followed {
    status: Status,
    /// The channel of each page, by the label of its webview.
    pages: HashMap<String, Channel<Status>>,
}

impl Board {
    pub(super) fn new(status: Status) -> Self {
        Self(Mutex::new(Followed {
            status,
            pages: HashMap::new(),
        }))
    }

    pub(super) fn stage(&self) -> Stage {
        self.lock().status.stage().clone()
    }

    /// Returns the version that the last restart installed, until the user
    /// dismisses it.
    pub(super) fn updated_to(&self) -> Option<String> {
        self.lock().status.updated_to.clone()
    }

    /// Applies change to the status, and tells the pages when it changed.
    pub(super) fn change(&self, change: impl FnOnce(&mut Status)) {
        let mut followed = self.lock();
        let before = followed.status.clone();
        change(&mut followed.status);
        if followed.status == before {
            return;
        }
        // The lock keeps the statuses in order.
        let Followed { status, pages } = &mut *followed;
        pages.retain(|_, page| page.send(status.clone()).is_ok());
    }

    /// Tells the page of the webview label the status, now and after each
    /// change.
    pub(super) fn follow(&self, label: &str, page: Channel<Status>) {
        let mut followed = self.lock();
        if page.send(followed.status.clone()).is_ok() {
            followed.pages.insert(label.to_owned(), page);
        }
    }

    /// Forgets the page of the webview label, which went away.
    pub(super) fn leave(&self, label: &str) {
        let mut followed = self.lock();
        if followed.pages.remove(label).is_some() && followed.pages.is_empty() {
            followed.status.close();
        }
    }

    /// Reports whether a page follows the status.
    pub(super) fn followed(&self) -> bool {
        !self.lock().pages.is_empty()
    }

    fn lock(&self) -> MutexGuard<'_, Followed> {
        self.0.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

#[cfg(test)]
mod tests {
    use serde_json::json;

    use super::*;

    fn ready(version: &str) -> Stage {
        Stage::Ready {
            version: version.to_owned(),
        }
    }

    fn downloading(version: &str) -> Stage {
        Stage::Downloading {
            version: version.to_owned(),
            downloaded_bytes: 0,
            total_bytes: None,
        }
    }

    #[test]
    fn a_background_check_shows_once_ready() {
        let mut status = Status::default();
        for stage in [Stage::Checking, downloading("2.33.0")] {
            status.check(stage);
            assert!(!status.shown);
        }

        status.check(ready("2.33.0"));
        assert!(status.shown);
    }

    #[test]
    fn a_dismissed_update_returns_with_a_newer_one() {
        let mut status = Status::default();
        status.check(ready("2.33.0"));
        status.dismiss();

        // The daily check looks for a newer one and finds none.
        status.check(Stage::Checking);
        status.check(ready("2.33.0"));
        assert_eq!(status.stage(), &ready("2.33.0"));
        assert!(!status.shown);

        status.check(ready("2.34.0"));
        assert!(status.shown);
    }

    // A failed check leaves the update that is ready on offer.
    #[test]
    fn a_ready_update_outlives_a_failed_check() {
        let mut status = Status::default();
        status.check(ready("2.33.0"));

        status.check(Stage::Failed {
            message: "offline".to_owned(),
        });
        assert_eq!(status.stage(), &ready("2.33.0"));
    }

    #[test]
    fn a_failed_install_takes_the_next_check() {
        let mut status = Status::default();
        status.check(ready("2.33.0"));
        status.install("2.33.0".to_owned());
        status.check(Stage::Checking);
        assert!(matches!(status.stage(), Stage::Installing { .. }));

        status.fail_install("disk full".to_owned());
        status.check(Stage::Checking);
        assert_eq!(status.stage(), &Stage::Checking);
    }

    // The web UI reads these fields (ui/src/lib/desktopSession.ts).
    #[test]
    fn a_page_reads_the_status() {
        let mut status = Status::new(Some("2.33.0".to_owned()));
        status.check(Stage::Downloading {
            version: "2.34.0".to_owned(),
            downloaded_bytes: 73,
            total_bytes: Some(175),
        });

        assert_eq!(
            serde_json::to_value(&status).unwrap(),
            json!({
                "stage": "downloading",
                "version": "2.34.0",
                "downloadedBytes": 73,
                "totalBytes": 175,
                "shown": false,
                "updatedTo": "2.33.0",
            })
        );
    }
}
