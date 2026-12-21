// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! What the app does when it starts (RFC 033 §First launch, §Existing Dagu
//! install): it takes on the Dagu profile of the user's login session on
//! the first start, and decides on every start whether it runs the profile.
//!
//! ```text
//! settings.json records profile.id?
//!   no:  the profile of the login shell, from `dagu desktop report`
//!   yes: the recorded profile
//!     |
//!     v  under the start lock (decision)
//!   a server answers on the local socket ----> the window shows it
//!   a server answers without it -------------> left alone; the tray offers the browser
//!     |
//!     v
//!   not eligible, when imported -------------> says why; offers a separate profile
//!   signs of another Dagu -------------------> asks: use it, a separate profile, or cancel
//!   workflows, when imported ----------------> asks: run them, a separate profile, or cancel
//!     |
//!     v
//!   records an imported profile; the background service runs it, once
//!   registered with the OS service manager (Linux: service::systemd,
//!   macOS: service::agent, Windows: service::task), and starts again
//!   when Quit stopped it
//!     |
//!     v
//!   once it is ready, binds the desktop user (setup); the welcome panel
//!   opens after an import
//!     |
//!     v
//!   the socket accepts the desktop user -----> the window shows Dagu
//!   else the window closes, unless no tray holds the controls, and
//!     no bind can let it sign in ------------> the browser shows Dagu
//!     a bind can, as after a cancel ---------> Open Dagu binds again
//! ```
//!
//! Until Dagu Desktop runs a profile, settings.json records none, so each
//! start imports the profile again. Later, Settings switches the profile
//! (switch).

mod decision;
mod import;
mod prompt;
mod setup;
pub(crate) mod switch;
pub(crate) mod welcome;

use std::collections::BTreeMap;
use std::path::Path;
use std::sync::{Arc, Mutex, mpsc};
use std::thread;

use rfd::{MessageButtons, MessageDialogResult};
use tauri::{AppHandle, Manager};

use crate::i18n::{t, tf};
use crate::service::credentials::{self, Credentials, Keychain};
use crate::service::{self, Command, State, settings};
use crate::tray;
use crate::window::{self, Locator};
use decision::Decision;
use import::{Report, Verdict};
use setup::Bind;
use welcome::Welcome;

// The keys of the buttons of the questions at startup.
const USE_THIS_PROFILE: &str = "startup.useThisProfile";
const USE_SEPARATE_PROFILE: &str = "startup.useSeparateProfile";
const RUN_WORKFLOWS: &str = "startup.runWorkflows";
const CANCEL: &str = "dialog.cancel";

/// The instance of Dagu Desktop's service that has no builtin sign-in, as
/// setup found, so that only the browser shows Dagu (Spec 110,
/// Eligibility). A later instance may read a changed configuration.
static NO_SIGN_IN: Mutex<Option<String>> = Mutex::new(None);

/// The profile that the app considers.
enum Candidate {
    /// The profile that settings.json records, which Dagu Desktop runs.
    Recorded {
        id: String,
        paths: BTreeMap<String, String>,
        /// Whether it is the separate, empty profile of the Desktop folder.
        separate: bool,
    },
    /// A profile that the app took on at this start.
    Imported {
        report: Box<Report>,
        /// Whether it is the separate, empty profile of the Desktop folder.
        separate: bool,
    },
}

/// What the user chose, or the app decided, for the profile.
enum Choice {
    Run,
    Separate,
    Cancel,
}

/// Why the app quits at startup, before it runs or shows a profile.
enum Quit {
    /// The user cancelled a question.
    Cancelled,
    /// The start failed, for this reason in words for the user.
    Failed(String),
}

impl From<String> for Quit {
    fn from(reason: String) -> Self {
        Self::Failed(reason)
    }
}

/// Decides whether the app runs the profile. This waits for native dialogs
/// and must run off the main thread. Cancelling or failing quits the app
/// and leaves the background service running.
pub(crate) fn begin(app: &AppHandle) {
    // A switch from Settings or the menu waits for the profile that the
    // start decides.
    if let Err(quit) = switch::between_switches(|| start(app)) {
        if let Quit::Failed(reason) = quit {
            ask(app, reason, MessageButtons::Ok);
        }
        app.exit(0);
    }
}

fn start(app: &AppHandle) -> Result<(), Quit> {
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    let recorded = settings::read(&service::settings_file(&desktop))
        .map_err(|err| err.to_string())?
        .profile;
    // The browser password that an earlier version kept is the one of the
    // profile that it recorded.
    if let Some(id) = recorded.as_ref().and_then(|profile| profile.id.as_deref())
        && import::is_profile_id(id)
        && let Err(err) = credentials::adopt_browser_password(&Keychain, id)
    {
        eprintln!("Dagu Desktop: cannot keep the browser password for the profile: {err}");
    }
    let mut candidate = match recorded {
        Some(settings::Profile {
            id: Some(id),
            paths,
            ..
        }) if import::is_profile_id(&id) => Candidate::Recorded {
            separate: import::is_separate(&desktop, &paths),
            id,
            paths,
        },
        _ => Candidate::Imported {
            report: Box::new(import::login_profile()?),
            separate: false,
        },
    };
    let locator = Arc::clone(&app.state::<Arc<Locator>>());
    loop {
        let decision = decide(&desktop, &candidate, &locator)?;
        match decision {
            Decision::Open => {
                // The service may still be stopping after a Quit.
                start_after_quit(app);
                show_dagu(app, &locator, false);
                tray::poll_now(app);
                return Ok(());
            }
            Decision::Browser { url, pid, record } => {
                tray::show_other_server(app, url, pid, record);
                return Ok(());
            }
            Decision::Ask(_) | Decision::Run => {}
        }
        match ask_user(app, &candidate, &decision) {
            Choice::Run => break,
            Choice::Separate => {
                candidate = Candidate::Imported {
                    report: Box::new(import::separate_profile(&desktop)?),
                    separate: true,
                };
            }
            Choice::Cancel => return Err(Quit::Cancelled),
        }
    }
    if let Candidate::Imported { report, .. } = &candidate {
        setup::change_profile(&locator, &report.profile_id, || {
            import::record(&desktop, report)
        })?;
    }
    start_after_quit(app);
    // The background service runs the recorded profile once the OS service
    // manager starts its host.
    #[cfg(target_os = "linux")]
    match service::systemd::register() {
        Ok(registration) => tray::show_registration(app, registration),
        Err(err) => tell(app, tf("startup.cannotRegister", &[("err", &err)])),
    }
    #[cfg(target_os = "macos")]
    match service::agent::register() {
        Ok(registration) => tray::show_registration(app, registration),
        Err(err) => tell(app, err),
    }
    #[cfg(windows)]
    {
        service::task::ensure().map_err(|err| tf("startup.cannotRegister", &[("err", &err)]))?;
        tray::show_registration(app, service::Registration::Registered);
    }
    tray::poll_now(app);
    let username = bind_desktop_user(app, &desktop, &locator);
    // A window that opened before the handoff shows the web UI of the
    // previous version, whose files the new service no longer serves.
    if service::handoff().is_some() {
        window::reload(app);
    }
    show_dagu(app, &locator, false);
    if let Candidate::Imported { report, .. } = candidate {
        welcome::open(
            app,
            Welcome {
                browser_password: kept_browser_password(&report.profile_id),
                profile: report.profile_id,
                username,
                credentials: report.credential_values,
                unsupported: report.unsupported,
            },
        );
    }
    Ok(())
}

/// Opens Dagu, as Open Dagu does. While the socket does not accept the
/// desktop user, it binds one first, which asks an administrator to sign
/// in. A service that does not answer yet is waited for, so that what
/// shows Dagu is chosen once it answers.
pub(crate) fn open(app: &AppHandle) {
    let locator = Arc::clone(&app.state::<Arc<Locator>>());
    if locator.report().is_err() {
        // The window says why Dagu is not available meanwhile.
        window::show(app);
        if !setup::ready(&locator) {
            return;
        }
    }
    if locator
        .report()
        .is_ok_and(|report| report.refused.is_some())
        && can_bind()
        && let Ok(desktop) = service::desktop_folder()
        && bind_desktop_user(app, &desktop, &locator).is_some()
    {
        // A window may show the splash.
        window::refresh_splash(app);
    }
    show_dagu(app, &locator, true);
}

/// Shows Dagu where it works, with asked when the user asked for it. The
/// windows of Dagu show it once the socket accepts the desktop user, or say
/// why Dagu is not available. Otherwise none can sign in, so they close,
/// unless no tray holds the controls, and when no bind can let one sign
/// in, the browser shows Dagu.
fn show_dagu(app: &AppHandle, locator: &Locator, asked: bool) {
    match locator.report() {
        Ok(report) if report.refused.is_some() => {
            let shown = window::is_open(app);
            // Without a tray, closing the window would end the app, and
            // the service with it when the app runs it.
            if tray::shown(app) {
                window::close(app);
            }
            if (shown || asked) && !can_bind() {
                open_in_browser(app, report.url);
            }
        }
        _ if asked => window::show(app),
        Ok(_) => window::refresh_splash(app),
        Err(_) => {}
    }
}

/// Reports whether a bind can let the window sign in: Dagu Desktop's
/// service runs the profile, and setup did not find that this instance of
/// it has no builtin sign-in.
fn can_bind() -> bool {
    service::send(Command::Status).is_ok_and(|status| {
        !matches!(status.state, State::Stopped | State::Failed)
            && NO_SIGN_IN
                .lock()
                .unwrap()
                .as_ref()
                .is_none_or(|instance| status.instance_id.as_ref() != Some(instance))
    })
}

/// Opens Dagu in the browser at url, the address of its server.
fn open_in_browser(app: &AppHandle, url: Option<String>) {
    let opened = match url {
        Some(url) => window::open(url).map_err(|err| tf("error.openBrowser", &[("err", &err)])),
        None => Err(t("startup.noBrowserAddress").to_owned()),
    };
    if let Err(err) = opened {
        tell(app, err);
    }
}

/// Starts Dagu again when Quit stopped it.
fn start_after_quit(app: &AppHandle) {
    if let Err(err) = tray::start_after_quit() {
        tell(app, tf("startup.cannotStartAgain", &[("err", &err)]));
    }
}

/// Binds the desktop user of the profile that locator finds in the Desktop
/// folder desktop once its service is ready, unless the socket accepts one.
/// It tells the user why it cannot, and returns the username it bound.
fn bind_desktop_user(app: &AppHandle, desktop: &Path, locator: &Locator) -> Option<String> {
    match setup::bind(desktop, locator, &Keychain, &mut prompt::credentials) {
        Ok(Bind::Bound(username)) => Some(username),
        Ok(Bind::Unbound) => None,
        Ok(Bind::NoSignIn) => {
            *NO_SIGN_IN.lock().unwrap() = service::send(Command::Status)
                .ok()
                .and_then(|status| status.instance_id);
            None
        }
        Err(err) => {
            tell(app, err);
            None
        }
    }
}

/// Binds the desktop user, on a thread of its own, once the service that
/// the host restarts is ready, as when the credentials it lacked to start
/// are kept now.
fn bind_after_restart(app: &AppHandle) {
    let app = app.clone();
    thread::spawn(move || {
        let locator = Arc::clone(&app.state::<Arc<Locator>>());
        let Ok(desktop) = service::desktop_folder() else {
            return;
        };
        let username = bind_desktop_user(&app, &desktop, &locator);
        show_dagu(&app, &locator, false);
        let Some(username) = username else {
            return;
        };
        if let Some(welcome) = app.try_state::<Mutex<Welcome>>() {
            let mut welcome = welcome.lock().unwrap();
            // The welcome panel of another profile keeps its own.
            if locator.profile_id().as_deref() == Some(welcome.profile.as_str()) {
                welcome.username = Some(username);
                welcome.browser_password = kept_browser_password(&welcome.profile);
            }
        }
    });
}

/// Reports whether the keychain keeps the browser password of the profile
/// `profile`, by profile ID.
fn kept_browser_password(profile: &str) -> bool {
    Keychain
        .get(&credentials::browser_password(profile))
        .is_ok_and(|password| password.is_some())
}

impl Candidate {
    /// Reports whether the candidate is the separate profile of the Desktop
    /// folder, which no other Dagu uses.
    fn is_separate(&self) -> bool {
        match self {
            Self::Recorded { separate, .. } | Self::Imported { separate, .. } => *separate,
        }
    }
}

/// Returns the decision for candidate, whose server locator then finds.
fn decide(desktop: &Path, candidate: &Candidate, locator: &Locator) -> Result<Decision, String> {
    let (id, paths, stopped) = match candidate {
        Candidate::Recorded { id, paths, .. } => {
            // The host answers once Dagu Desktop runs the profile, and then
            // the profile is the app's. While its service is stopped or
            // failed, another server may serve the profile.
            let stopped = match service::send(Command::Status) {
                Ok(status) if !matches!(status.state, State::Stopped | State::Failed) => {
                    locator.set_profile(id);
                    return Ok(Decision::Run);
                }
                Ok(_) => true,
                Err(_) => false,
            };
            (id, paths, stopped)
        }
        Candidate::Imported { report, .. } => (&report.profile_id, &report.paths, false),
    };
    locator.set_profile(id);
    // The services that installers set up use other folders than the
    // separate profile.
    let definitions = !candidate.is_separate();
    let decision = decision::decide(&desktop.join("run"), id, paths, definitions, locator)
        .map_err(|err| tf("startup.cannotCheckOther", &[("err", &err)]))?;
    // The host already has the profile, so there is nothing to ask.
    Ok(match decision {
        Decision::Ask(_) if stopped => Decision::Run,
        decision => decision,
    })
}

/// Returns what the user chooses for candidate, which decision did not
/// leave to another server: whether a profile that is not eligible gives
/// way to the separate one, whether to use a profile that shows another
/// Dagu, and whether to run the workflows an imported profile holds.
fn ask_user(app: &AppHandle, candidate: &Candidate, decision: &Decision) -> Choice {
    if let Candidate::Imported { report, separate } = candidate
        && report.eligibility.verdict == Verdict::None
    {
        return not_eligible(app, &report.eligibility.message, *separate);
    }
    if let Decision::Ask(signs) = decision {
        let choice = other_dagu(app, signs, candidate.is_separate());
        if !matches!(choice, Choice::Run) {
            return choice;
        }
    }
    match candidate {
        Candidate::Imported {
            report,
            separate: false,
        } => match report.workflow_folder() {
            Some(folder) => workflows(app, folder),
            None => Choice::Run,
        },
        _ => Choice::Run,
    }
}

/// Says why the profile cannot run in Dagu Desktop, and offers a separate
/// profile unless it is the separate one.
fn not_eligible(app: &AppHandle, message: &str, separate: bool) -> Choice {
    if separate {
        // The app quits on Cancel, so the message waits for the user.
        ask(
            app,
            tf("startup.cannotRun", &[("message", &message)]),
            MessageButtons::Ok,
        );
        return Choice::Cancel;
    }
    let message = tf("startup.profileNotEligible", &[("message", &message)]);
    let buttons =
        MessageButtons::OkCancelCustom(t(USE_SEPARATE_PROFILE).to_owned(), t(CANCEL).to_owned());
    if window::chose(&ask(app, message, buttons), t(USE_SEPARATE_PROFILE)) {
        Choice::Separate
    } else {
        Choice::Cancel
    }
}

/// Asks the user to stop another Dagu of the profile first, or to give Dagu
/// Desktop a separate profile, unless it is the separate one.
fn other_dagu(app: &AppHandle, signs: &[String], separate: bool) -> Choice {
    let signs: String = signs.iter().map(|sign| format!("\n- {sign}")).collect();
    let mut message = tf(
        "startup.otherDagu",
        &[("signs", &signs), ("button", &t(USE_THIS_PROFILE))],
    );
    let buttons = if separate {
        MessageButtons::OkCancelCustom(t(USE_THIS_PROFILE).to_owned(), t(CANCEL).to_owned())
    } else {
        message.push(' ');
        message.push_str(t("startup.orSeparate"));
        MessageButtons::YesNoCancelCustom(
            t(USE_THIS_PROFILE).to_owned(),
            t(USE_SEPARATE_PROFILE).to_owned(),
            t(CANCEL).to_owned(),
        )
    };
    choice(&ask(app, message, buttons), t(USE_THIS_PROFILE))
}

/// Asks whether to run the workflows of the profile, in folder, or to start
/// with a separate profile.
fn workflows(app: &AppHandle, folder: &str) -> Choice {
    let message = tf("startup.workflows", &[("folder", &folder)]);
    let buttons = MessageButtons::YesNoCancelCustom(
        t(RUN_WORKFLOWS).to_owned(),
        t(USE_SEPARATE_PROFILE).to_owned(),
        t(CANCEL).to_owned(),
    );
    choice(&ask(app, message, buttons), t(RUN_WORKFLOWS))
}

/// Returns the choice of answer to a dialog whose first button, labeled
/// run, runs the profile, and whose second, of three, is the separate
/// profile. GTK reports these buttons by position.
fn choice(answer: &MessageDialogResult, run: &str) -> Choice {
    match answer {
        MessageDialogResult::Custom(label) if label == run => Choice::Run,
        MessageDialogResult::Custom(label) if label == t(USE_SEPARATE_PROFILE) => Choice::Separate,
        MessageDialogResult::Ok | MessageDialogResult::Yes => Choice::Run,
        MessageDialogResult::No => Choice::Separate,
        _ => Choice::Cancel,
    }
}

/// Shows message with buttons in a native dialog, and returns the answer.
pub(crate) fn ask(
    app: &AppHandle,
    message: String,
    buttons: MessageButtons,
) -> MessageDialogResult {
    let (answer, answered) = mpsc::channel();
    window::ask(app, message, buttons, move |result| {
        let _ = answer.send(result);
    });
    answered.recv().unwrap_or(MessageDialogResult::Cancel)
}

/// Shows message in a native dialog.
fn tell(app: &AppHandle, message: String) {
    window::ask(app, message, MessageButtons::Ok, |_| {});
}
