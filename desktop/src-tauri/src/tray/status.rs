// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! What the tray shows of Dagu: the status line of its menu, from the
//! states of the web UI and the scheduler, and the failures of RFC 033
//! §Failures, from what the host and the server report.

use std::time::Duration;

use crate::i18n::{t, tf};
use crate::runs::Attention;
use crate::service::{Registration, State, Status};
use crate::update::Offer;
use crate::window::Report;

/// How long Dagu has to be ready after a handoff before the tray says it
/// is not.
pub(super) const HANDOFF_READY: Duration = Duration::from_secs(60);
const ADMISSION_CLOSED: &str = "closed";

/// The state of the web UI.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Web {
    Ready,
    Starting,
    Stopping,
    Stopped,
    Failed,
}

/// The state of the scheduler.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Scheduler {
    Active,
    Starting,
    Standby,
    NotRunning,
    /// The server does not answer on the local socket, so the app cannot
    /// tell.
    Unknown,
}

/// The color of the dot before the status line.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Dot {
    Green,
    Yellow,
    Gray,
    Red,
}

/// What the Stop or Start item does.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Control {
    Start,
    Stop,
}

/// What the tray and its menu show after a poll.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct View {
    pub(super) web: Web,
    pub(super) scheduler: Scheduler,
    /// Lines that explain a failure or a wait.
    pub(super) notices: Vec<String>,
    /// Whether the web port failed, so that the menu offers Retry and
    /// another port.
    pub(super) port_failed: bool,
    /// Stop or Start, or None while the host does not answer.
    pub(super) control: Option<Control>,
    /// Whether the schedules are paused, while Dagu runs and tells the
    /// desktop user; None disables Pause and Resume.
    pub(super) paused: Option<bool>,
    pub(super) data_dir: Option<String>,
    /// Whether Dagu runs the separate profile, so that the menu offers the
    /// shell's.
    pub(super) separate: bool,
    /// How the OS service manager runs the host, so that the menu offers
    /// to switch to this installation or says that quitting stops Dagu.
    pub(super) registration: Registration,
    /// What the menu offers for updates.
    pub(super) update: Offer,
    /// Whether the server waits to migrate its state.
    pub(super) migrating: bool,
    /// The release that the menu offers in place of an update that is not
    /// ready.
    pub(super) previous_release: Option<String>,
    /// The runs that need the user, while Dagu runs.
    pub(super) runs: Attention,
}

/// What a poll found.
pub(super) struct Observation<'a> {
    /// The status of the service, or why the host did not answer.
    pub(super) host: Result<&'a Status, &'a str>,
    /// The report of the server on the local socket, when one answered.
    pub(super) server: Option<&'a Report>,
    /// The saved port of the service.
    pub(super) port: Option<u16>,
    /// The program that holds the port, when TCP failed and it is known.
    pub(super) holder: Option<&'a str>,
    pub(super) data_dir: Option<&'a str>,
    /// The address of another Dagu that serves the profile without the
    /// local socket, which the app leaves alone.
    pub(super) other: Option<&'a str>,
    pub(super) registration: Registration,
}

impl Default for View {
    /// The view before the first poll.
    fn default() -> Self {
        Self {
            web: Web::Starting,
            scheduler: Scheduler::Unknown,
            notices: Vec::new(),
            port_failed: false,
            control: None,
            paused: None,
            data_dir: None,
            separate: false,
            registration: Registration::default(),
            update: Offer::default(),
            migrating: false,
            previous_release: None,
            runs: Attention::default(),
        }
    }
}

impl View {
    /// Returns the first line of the menu, with the color of its dot.
    pub(super) fn status(&self) -> (Dot, &'static str) {
        match self.web {
            Web::Ready if self.paused == Some(true) => (Dot::Yellow, t("status.running")),
            Web::Ready => (Dot::Green, t("status.running")),
            Web::Starting => (Dot::Yellow, t("status.starting")),
            Web::Stopping => (Dot::Yellow, t("status.stopping")),
            Web::Stopped => (Dot::Gray, t("status.stopped")),
            Web::Failed => (Dot::Red, t("status.failed")),
        }
    }

    /// Returns the line under the status line while Dagu runs: whether its
    /// schedules run or are paused, with Some(paused), or else a scheduler
    /// that does not run as usual.
    pub(super) fn schedules_line(&self) -> Option<(&'static str, Option<bool>)> {
        if self.web != Web::Ready {
            return None;
        }
        let line = match (self.scheduler, self.paused) {
            (_, Some(true)) => (t("status.schedulesPaused"), Some(true)),
            (Scheduler::Active, _) => (t("status.schedulesRunning"), Some(false)),
            (Scheduler::Starting, _) => (t("status.schedulerStarting"), None),
            (Scheduler::Standby, _) => (t("status.schedulerStandby"), None),
            (Scheduler::NotRunning, _) => (t("status.schedulerNotRunning"), None),
            (Scheduler::Unknown, _) => (t("status.schedulerUnknown"), None),
        };
        Some(line)
    }

    /// Returns how many runs need the user, or None when none does.
    pub(super) fn runs_line(&self) -> Option<String> {
        let (waiting, failed) = (self.runs.waiting.len(), self.runs.failed.len());
        let line = match (waiting, failed) {
            (0, 0) => return None,
            (waiting, 0) => tf("status.runsWaiting", &[("waiting", &waiting)]),
            (0, failed) => tf("status.runsFailed", &[("failed", &failed)]),
            (waiting, failed) => tf(
                "status.runsWaitingAndFailed",
                &[("waiting", &waiting), ("failed", &failed)],
            ),
        };
        Some(line)
    }
}

/// Returns what the tray shows for what a poll found.
pub(super) fn describe(seen: &Observation<'_>) -> View {
    let health = seen.server.map(|server| &server.health);
    let migrating = health.is_some_and(|health| health.migrating());
    let refused = seen.server.and_then(|server| server.refused.as_deref());
    // Dagu runs whether or not the window can sign in, which only the
    // notice below tells.
    let answered = match health {
        Some(_) if migrating => Web::Starting,
        Some(_) => Web::Ready,
        None => Web::Stopped,
    };
    let mut notices = Vec::new();
    let mut port_failed = false;
    let (web, control) = match (seen.host, seen.other) {
        // Another server serves the profile while Dagu Desktop's service is
        // stopped or failed.
        (Ok(status), Some(url)) if matches!(status.state, State::Stopped | State::Failed) => {
            notices.push(tf("status.otherServer", &[("url", &url)]));
            let web = if status.state == State::Failed {
                Web::Failed
            } else {
                Web::Stopped
            };
            (web, Some(Control::Start))
        }
        (Ok(status), _) => {
            let web = match status.state {
                State::Stopped => Web::Stopped,
                State::Stopping => Web::Stopping,
                State::Failed => Web::Failed,
                State::Starting => Web::Starting,
                State::Running if health.is_some() => answered,
                // The window needs the socket; browsers may still reach Dagu.
                State::Running if status.socket_error.is_some() => Web::Failed,
                State::Running => Web::Starting,
            };
            let control = match status.state {
                State::Stopped | State::Stopping | State::Failed => Control::Start,
                State::Starting | State::Running => Control::Stop,
            };
            if status.state == State::Failed {
                notices.push(t("status.keepsStopping").to_owned());
                notices.extend(status.message.clone());
            }
            if status.state == State::Running {
                if let (None, Some(err)) = (&status.url, &status.tcp_error) {
                    port_failed = true;
                    notices.push(match (seen.port, seen.holder) {
                        (Some(port), Some(holder)) => {
                            tf("status.portInUse", &[("port", &port), ("holder", &holder)])
                        }
                        _ => tf("error.browsersCannotReach", &[("err", &err)]),
                    });
                }
                if let Some(err) = &status.socket_error {
                    notices.push(tf("status.windowCannotReach", &[("err", &err)]));
                }
            }
            (web, Some(control))
        }
        (Err(_), Some(url)) if health.is_none() => {
            notices.push(tf("status.otherServer", &[("url", &url)]));
            (Web::Ready, None)
        }
        (Err(why), _) => {
            if health.is_none() {
                notices.push(why.to_owned());
            }
            (answered, None)
        }
    };
    let scheduler = match health {
        Some(health) => match health.scheduler.as_deref() {
            Some("active") => Scheduler::Active,
            Some("starting") => Scheduler::Starting,
            Some("standby") => Scheduler::Standby,
            _ => Scheduler::NotRunning,
        },
        None => match web {
            Web::Starting => Scheduler::Starting,
            Web::Ready => Scheduler::Unknown,
            Web::Stopping | Web::Stopped | Web::Failed => Scheduler::NotRunning,
        },
    };
    if let Some(health) = health {
        if scheduler == Scheduler::Standby {
            notices.push(match &health.active_scheduler {
                Some(host) => tf("status.schedulerOnHost", &[("host", &host)]),
                None => t("status.otherScheduler").to_owned(),
            });
        }
        if let Some(reason) = refused
            && !migrating
        {
            notices.push(tf("status.windowCannotSignIn", &[("reason", &reason)]));
        }
        if migrating {
            let runs = health
                .migration
                .as_ref()
                .map_or(0, |migration| migration.waiting_for.len());
            notices.push(match runs {
                0 => t("status.migrating").to_owned(),
                1 => t("status.updateWaitingForOne").to_owned(),
                runs => tf("status.updateWaitingFor", &[("runs", &runs)]),
            });
        } else if web != Web::Stopping
            && health.admission.as_deref() == Some(ADMISSION_CLOSED)
            && let Some(reason) = &health.admission_reason
        {
            notices.push(tf("status.admissionClosed", &[("reason", &reason)]));
        }
    }
    match seen.registration {
        Registration::Registered | Registration::NeedsApproval => {}
        Registration::Other(owner) => notices.push(tf("status.runsFrom", &[("owner", &t(owner))])),
        Registration::WhileOpen => notices.push(t("status.whileOpen").to_owned()),
        Registration::UntilLogout => notices.push(t("status.untilLogout").to_owned()),
    }
    View {
        web,
        scheduler,
        notices,
        port_failed,
        control,
        paused: None,
        data_dir: seen.data_dir.map(str::to_owned),
        separate: false,
        registration: seen.registration,
        update: Offer::default(),
        migrating,
        previous_release: None,
        runs: Attention::default(),
    }
}

/// Adds to view what a handoff from previous calls for once it is overdue
/// and Dagu is still starting or failed: a notice, and an offer of the
/// previous release unless Dagu may have migrated its data since the
/// handoff, as that release cannot read migrated data. A migration that
/// waits, and a stop, are no failure.
pub(super) fn after_handoff(view: &mut View, previous: &str, overdue: bool, migrated: bool) {
    if !overdue || !matches!(view.web, Web::Starting | Web::Failed) || view.migrating {
        return;
    }
    view.notices.push(t("status.notReady").to_owned());
    if !migrated {
        view.previous_release = Some(previous.to_owned());
    }
}

#[cfg(test)]
mod tests {
    use serde_json::{Value, json};

    use super::*;

    // An update whose Dagu is not ready a minute after the handoff offers
    // the previous release, unless its data was migrated meanwhile.
    #[test]
    fn after_handoff_offers_the_previous_release() {
        let failed = View {
            web: Web::Failed,
            ..View::default()
        };

        let mut view = failed.clone();
        after_handoff(&mut view, "2.25.0", false, false);
        assert_eq!(view, failed);

        let mut view = failed.clone();
        after_handoff(&mut view, "2.25.0", true, false);
        assert_eq!(view.notices, [t("status.notReady")]);
        assert_eq!(view.previous_release.as_deref(), Some("2.25.0"));

        let mut view = failed.clone();
        after_handoff(&mut view, "2.25.0", true, true);
        assert_eq!(view.notices, [t("status.notReady")]);
        assert_eq!(view.previous_release, None);

        for web in [Web::Ready, Web::Starting, Web::Stopped] {
            let mut view = View {
                web,
                migrating: web == Web::Starting,
                ..View::default()
            };
            let before = view.clone();
            after_handoff(&mut view, "2.25.0", true, false);
            assert_eq!(view, before);
        }
    }

    fn host(status: Value) -> Status {
        serde_json::from_value(status).unwrap()
    }

    fn server(health: Value) -> Report {
        Report {
            health: serde_json::from_value(health).unwrap(),
            url: Some("http://127.0.0.1:8080".to_owned()),
            coordinator: None,
            refused: None,
        }
    }

    fn running() -> Status {
        host(json!({"state": "running", "url": "http://127.0.0.1:8080"}))
    }

    #[test]
    fn describe_a_ready_service() {
        let status = running();
        let report = server(json!({"scheduler": "active", "admission": "open"}));

        let mut seen = Observation {
            host: Ok(&status),
            server: Some(&report),
            port: Some(8080),
            holder: None,
            data_dir: Some("/data"),
            other: None,
            registration: Registration::Registered,
        };

        let view = describe(&seen);

        let ready = View {
            web: Web::Ready,
            scheduler: Scheduler::Active,
            notices: Vec::new(),
            port_failed: false,
            control: Some(Control::Stop),
            paused: None,
            data_dir: Some("/data".to_owned()),
            separate: false,
            registration: Registration::Registered,
            update: Offer::default(),
            migrating: false,
            previous_release: None,
            runs: Attention::default(),
        };
        assert_eq!(view, ready);

        // The tray says how the service runs when this app does not own it
        // (RFC 033 §Background service per OS).
        seen.registration = Registration::WhileOpen;
        let view = describe(&seen);
        assert_eq!(view.registration, Registration::WhileOpen);
        assert_eq!(view.notices, [t("status.whileOpen")]);
        seen.registration = Registration::Other("registration.package");
        let view = describe(&seen);
        assert_eq!(view.notices, ["Dagu runs from the Dagu Desktop package"]);
        assert_eq!((view.web, view.control), (ready.web, ready.control));
    }

    // Each failure of RFC 033 §Failures that the tray reports, with the
    // states and the notice it shows.
    #[test]
    fn describe_failures() {
        let failed = host(
            json!({"state": "failed", "url": null, "message": "Dagu exited (exit status: 1)"}),
        );
        let port_taken = host(json!({
            "state": "running",
            "url": null,
            "tcpError": "listen tcp 127.0.0.1:8080: bind: address already in use"
        }));
        let running = running();
        let standby = server(json!({"scheduler": "standby", "activeScheduler": "alice-mbp"}));
        let migrating = server(json!({
            "status": "migrating",
            "admission": "closed",
            "admissionReason": "Dagu is migrating state to namespaces; retry later",
            "migration": {"waitingFor": ["a:1", "b:2", "c:3"]}
        }));
        let isolation = server(json!({
            "scheduler": "active",
            "admission": "closed",
            "admissionReason": "Run isolation unavailable"
        }));
        let active = server(json!({"scheduler": "active"}));
        let check = |host: &Status,
                     server: Option<&Report>,
                     holder: Option<&str>,
                     states: (Web, Scheduler),
                     notice: &str| {
            let view = describe(&Observation {
                host: Ok(host),
                server,
                port: Some(8080),
                holder,
                data_dir: None,
                other: None,
                registration: Registration::Registered,
            });

            assert_eq!((view.web, view.scheduler), states, "{notice}");
            assert!(
                view.notices.iter().any(|line| line.starts_with(notice)),
                "{notice}: {:?}",
                view.notices
            );
        };

        let stopped = (Web::Failed, Scheduler::NotRunning);
        check(&failed, None, None, stopped, "Dagu keeps stopping");
        let ready = (Web::Ready, Scheduler::Active);
        let in_use = "Port 8080 is in use by nginx";
        check(&port_taken, Some(&active), Some("nginx"), ready, in_use);
        let no_tcp = "Browsers cannot reach Dagu: listen tcp";
        check(&port_taken, Some(&active), None, ready, no_tcp);
        let standby_on = "The scheduler on alice-mbp runs the schedules";
        check(
            &running,
            Some(&standby),
            None,
            (Web::Ready, Scheduler::Standby),
            standby_on,
        );
        let waiting = "Update waiting for 3 runs";
        let starting = (Web::Starting, Scheduler::NotRunning);
        check(&running, Some(&migrating), None, starting, waiting);
        let no_runs = "Dagu starts no runs: Run isolation unavailable";
        check(&running, Some(&isolation), None, ready, no_runs);
        // Dagu runs while the window cannot sign in, as under basic
        // authentication or before the desktop user is bound.
        let refused = Report {
            refused: Some("Unauthorized".to_owned()),
            ..active.clone()
        };
        let no_user = "The window cannot sign in: Unauthorized";
        check(&running, Some(&refused), None, ready, no_user);

        let mut unreachable = Observation {
            host: Err("The Dagu Desktop service is not running."),
            server: None,
            port: None,
            holder: None,
            data_dir: None,
            other: None,
            registration: Registration::Registered,
        };
        let view = describe(&unreachable);
        assert_eq!(view.web, Web::Stopped);
        assert_eq!(view.control, None);
        assert_eq!(view.notices, ["The Dagu Desktop service is not running."]);

        // The address remains visible even while the desktop service is stopped.
        unreachable.other = Some("http://127.0.0.1:8090");
        let notice = "Another Dagu serves this profile at http://127.0.0.1:8090";
        let view = describe(&unreachable);
        assert_eq!(view.web, Web::Ready);
        assert_eq!(view.notices, [notice]);
        let stopped = host(json!({"state": "stopped", "url": null}));
        unreachable.host = Ok(&stopped);
        let view = describe(&unreachable);
        assert_eq!(
            (view.web, view.control),
            (Web::Stopped, Some(Control::Start))
        );
        assert_eq!(view.notices, [notice]);
    }

    // The status line names the state of Dagu with the color of its dot,
    // and while Dagu runs a second line tells whether its schedules run,
    // or names a scheduler that does not run as usual.
    #[test]
    fn status_line() {
        let check = |web, scheduler, paused, status, line| {
            let view = View {
                web,
                scheduler,
                paused,
                ..View::default()
            };

            assert_eq!(view.status(), status, "{web:?}");
            assert_eq!(view.schedules_line(), line, "{web:?}");
        };

        let running = (Dot::Green, "Dagu is running");
        let scheduled = Some(("Schedules are running", Some(false)));
        check(
            Web::Ready,
            Scheduler::Active,
            Some(false),
            running,
            scheduled,
        );
        let paused = (Dot::Yellow, "Dagu is running");
        let held = Some(("Schedules are paused", Some(true)));
        check(Web::Ready, Scheduler::Active, Some(true), paused, held);
        let standby = Some(("Scheduler: on standby", None));
        check(Web::Ready, Scheduler::Standby, None, running, standby);
        let starting = (Dot::Yellow, "Dagu is starting");
        check(Web::Starting, Scheduler::Starting, None, starting, None);
        let stopping = (Dot::Yellow, "Dagu is stopping");
        check(Web::Stopping, Scheduler::NotRunning, None, stopping, None);
        let stopped = (Dot::Gray, "Dagu is stopped");
        check(Web::Stopped, Scheduler::NotRunning, None, stopped, None);
        let failed = (Dot::Red, "Dagu failed");
        check(Web::Failed, Scheduler::NotRunning, None, failed, None);
    }
}
