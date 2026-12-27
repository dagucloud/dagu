// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Updates of the app (RFC 033 §Updates). The DMG, Windows and AppImage
//! installs update themselves; apt and dnf installs update with the system.
//!
//! ```text
//! at start, daily, and on Check for Updates
//!   feed: latest.json + latest.json.sig --verify--> release for this app
//!   payload --download, check signature and SHA-256--> Desktop folder/updates
//!   ready --> the window, or without one a notification
//! Restart to Update --> install the payload, restart
//!
//! status --> the menu, and the pages of the window that follow it
//! ```
//!
//! The new app hands the service over to its Dagu when it starts; until
//! then the service keeps running the previous Dagu.

mod manifest;
mod payload;
mod status;

use std::convert::Infallible;
use std::path::PathBuf;
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, Sender};
use std::sync::{Arc, Mutex, PoisonError};
use std::thread;
use std::time::{Duration, Instant, SystemTime};

use rfd::MessageButtons;
use semver::Version;
use tauri::ipc::Channel;
use tauri::{AppHandle, Manager, Runtime, Webview};
use tauri_plugin_updater::{Update, UpdaterExt};

use crate::i18n::{t, tf};
use crate::notify::{self, Action, Notice, Target};
#[cfg(target_os = "linux")]
use crate::service;
use crate::tray;
use crate::window::{self, Locator};
pub(crate) use payload::Installed;
use payload::Payloads;
use status::{Board, Stage, Status};

/// The updater key, which release builds pin. Without it the app does not
/// update itself.
const PUBLIC_KEY: Option<&str> = option_env!("DAGU_DESKTOP_UPDATER_KEY");
/// The channel the app follows, which release builds set.
const CHANNEL: Option<&str> = option_env!("DAGU_DESKTOP_CHANNEL");
const DEFAULT_CHANNEL: &str = "stable";
/// Where each channel's manifest is, by channel.
const FEED: &str = "https://github.com/dagucloud/dagu/releases/download/desktop-";
const MANIFEST: &str = "latest.json";
/// How often the app checks for an update.
const CHECK_EVERY: Duration = Duration::from_secs(24 * 60 * 60);
/// How soon the app checks again after a failure. The wait grows by
/// RETRY_FACTOR with each failure in a row.
const RETRY_AFTER: Duration = Duration::from_secs(60);
const RETRY_FACTOR: u32 = 4;
/// The longest wait after the feed failed, which costs little to read.
const RETRY_FEED_WITHIN: Duration = Duration::from_secs(60 * 60);
/// How often the app looks whether a check is due.
const LOOK_EVERY: Duration = Duration::from_secs(5 * 60);
/// How long a request of the feed may take.
const FEED_TIMEOUT: Duration = Duration::from_secs(30);
/// How long a payload's download may take.
const DOWNLOAD_TIMEOUT: Duration = Duration::from_secs(60 * 60);
/// How much of a download of unknown size the pages learn of at a time.
const UNSIZED_STEP: u64 = 1 << 20;
/// How long a window that opens may take to show the update, and how often
/// the app looks whether it does.
const PAGE_WAIT: Duration = Duration::from_secs(15);
const PAGE_POLL: Duration = Duration::from_millis(100);
/// The kind of the notices of updates, which is also the key of their
/// switch in Settings.
pub(crate) const NOTICE_KIND: &str = "update";
/// The file in the app's folder that names the package manager that
/// installed it.
#[cfg(target_os = "linux")]
const INSTALL_OWNER: &str = "install-owner";

/// What the menu offers for updates.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub(crate) enum Offer {
    /// The app does not update itself, as in a build without the updater
    /// key: the menu opens the releases page.
    #[default]
    Releases,
    /// The package manager, apt or dnf, updates the app.
    #[cfg_attr(not(target_os = "linux"), allow(dead_code))]
    PackageManager(String),
    /// The app checks for updates.
    Check,
    /// A check is under way.
    Checking,
    /// The update of this version downloads.
    Downloading(String),
    /// A downloaded update of this version waits for a restart.
    Restart(String),
    /// The update of this version installs, and the app then restarts.
    Installing(String),
}

/// The update state of the app, which the app manages.
struct Updates {
    /// Asks the checker to check at once and to tell the user what it
    /// found.
    checks: Sender<()>,
    /// The checker's end of checks, until it starts.
    requests: Mutex<Option<Receiver<()>>>,
    /// The update that waits for a restart. The lock is held while it
    /// installs and while a newer one takes its place, so that neither
    /// removes the payload of the other, and only one installs.
    ready: Mutex<Option<Ready>>,
    /// Why the last check failed, until one succeeds.
    failure: Mutex<Option<String>>,
    board: Board,
}

/// A downloaded update.
struct Ready {
    update: Update,
    release: manifest::Release,
    payload: PathBuf,
}

/// Why a check failed.
enum Failure {
    /// The feed offered no release that the app can read.
    Feed(String),
    /// The payload of the release could not be downloaded or kept.
    Payload(String),
}

impl Failure {
    fn message(&self) -> &str {
        match self {
            Self::Feed(message) | Self::Payload(message) => message,
        }
    }

    /// Returns how long the app waits before it checks again after
    /// failures in a row. A payload is large, so a download that keeps
    /// failing soon waits as long as a daily check.
    fn retry_after(&self, failures: u32) -> Duration {
        let longest = match self {
            Self::Feed(_) => RETRY_FEED_WITHIN,
            Self::Payload(_) => CHECK_EVERY,
        };
        let factor = RETRY_FACTOR.saturating_pow(failures.saturating_sub(1));
        RETRY_AFTER.saturating_mul(factor).min(longest)
    }
}

/// Makes the update state available to app, and returns the install that
/// restarted it, if one did.
pub(crate) fn setup(app: &AppHandle) -> Option<Installed> {
    let version = app.package_info().version.to_string();
    let installed = Payloads::open()
        .ok()
        .and_then(|payloads| payloads.start(&version));
    let updated_to = installed.as_ref().map(|install| install.version.clone());
    let (checks, requests) = mpsc::channel();
    app.manage(Updates {
        checks,
        requests: Mutex::new(Some(requests)),
        ready: Mutex::default(),
        failure: Mutex::default(),
        board: Board::new(Status::new(updated_to)),
    });
    installed
}

/// Starts checking for updates when the app updates itself, and tells of the
/// install that restarted the app in a notice when no window does. The
/// checker refreshes the tray, so the tray is set up first.
pub(crate) fn start(app: &AppHandle) {
    let updates = app.state::<Updates>();
    if let Some(version) = updates.board.updated_to()
        && !window::is_open(app)
        && notify::notified(NOTICE_KIND)
    {
        notify::post(&updated_notice(&version));
    }
    let requests = updates
        .requests
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .take();
    if let (Some(public_key), Offer::Check, Some(requests)) = (PUBLIC_KEY, own_offer(), requests) {
        let checker = app.clone();
        thread::spawn(move || run_checker(&checker, public_key, &requests));
    }
}

/// Returns what the menu offers for updates.
pub(crate) fn offer(app: &AppHandle) -> Offer {
    match app.state::<Updates>().board.stage() {
        Stage::Checking => Offer::Checking,
        Stage::Downloading { version, .. } => Offer::Downloading(version),
        Stage::Ready { version } => Offer::Restart(version),
        Stage::Installing { version } => Offer::Installing(version),
        Stage::Idle | Stage::UpToDate { .. } | Stage::Failed { .. } => own_offer(),
    }
}

/// Reports whether the app tells of its updates, which only an app that
/// checks for them does.
pub(crate) fn notifies() -> bool {
    own_offer() == Offer::Check
}

/// Returns why the last check failed, which the tray shows.
pub(crate) fn failure(app: &AppHandle) -> Option<String> {
    app.state::<Updates>()
        .failure
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .clone()
}

/// Checks for an update at once, and shows how it goes in the window, or
/// without one what it found in a dialog.
pub(crate) fn check_now(app: &AppHandle) {
    change(app, Status::ask);
    open_window(app);
    let _ = app.state::<Updates>().checks.send(());
}

/// Shows the update that is ready and asks whether to restart with it, or
/// checks for one. It never restarts the app by itself, since an update may
/// get ready as the user asks for a check. An app that does not check does
/// what the update item of the menu does.
pub(crate) fn show(app: &AppHandle) {
    match offer(app) {
        Offer::Restart(version) => {
            change(app, Status::ask);
            open_window(app);
            if !shows(app) {
                confirm_restart(app, &version);
            }
        }
        Offer::Check | Offer::Checking | Offer::Downloading(_) => check_now(app),
        Offer::Installing(_) => {}
        Offer::Releases | Offer::PackageManager(_) => update_now(app),
    }
}

/// Does what Restart to Update in the menu does, on a thread of its own as
/// from the menu, since it waits for a window or an install.
pub(crate) fn update_now(app: &AppHandle) {
    let app = app.clone();
    thread::spawn(move || tray::update_app(&app));
}

/// Does what Restart to Update in the menu does, for the web UI in its
/// window.
#[tauri::command]
pub(crate) fn update_app(app: AppHandle) {
    update_now(&app);
}

/// Shows the update that is ready or checks for one, for the web UI in its
/// window.
#[tauri::command]
pub(crate) fn show_update(app: AppHandle) {
    thread::spawn(move || show(&app));
}

/// Tells the page the status of the update, now and after each change.
#[tauri::command]
pub(crate) fn follow_update(app: AppHandle, webview: Webview, events: Channel<Status>) {
    app.state::<Updates>().board.follow(webview.label(), events);
}

/// Stops telling the page the status, as it shows none.
#[tauri::command]
pub(crate) fn leave_update(app: AppHandle, webview: Webview) {
    leave(&app, webview.label());
}

/// Hides the update from the windows, as the user dismissed it.
#[tauri::command]
pub(crate) fn dismiss_update(app: AppHandle) {
    change(&app, Status::dismiss);
}

/// Forgets the page of the webview label, which went away.
pub(crate) fn leave(app: &AppHandle, label: &str) {
    app.state::<Updates>().board.leave(label);
}

/// Shows a download of version to the pages, which is ready with ready, for
/// the probe of a test build.
#[cfg(feature = "probe")]
pub(crate) fn stand_in(app: &AppHandle, version: String, ready: bool) {
    change(app, |status| {
        status.ask();
        status.check(if ready {
            Stage::Ready { version }
        } else {
            Stage::Downloading {
                version,
                downloaded_bytes: 1,
                total_bytes: Some(2),
            }
        });
    });
}

/// Applies change to the status, and has the menu follow once it offers
/// something else.
fn change(app: &AppHandle, change: impl FnOnce(&mut Status)) {
    let before = offer(app);
    app.state::<Updates>().board.change(change);
    if offer(app) != before {
        tray::poll_now(app);
    }
}

/// Brings the window to the front, and opens one when Dagu can show its UI
/// there. The splash of a Dagu that is not available shows no update.
fn open_window(app: &AppHandle) {
    let available = || {
        app.state::<Arc<Locator>>()
            .report()
            .is_ok_and(|report| report.refused.is_none() && !report.health.migrating())
    };
    if app.state::<Updates>().board.followed() || available() {
        window::show(app);
    }
}

/// Reports whether a page shows the update, waiting for the page of a
/// window that opens.
fn shows(app: &AppHandle) -> bool {
    let board = &app.state::<Updates>().board;
    let deadline = Instant::now() + PAGE_WAIT;
    while !board.followed() && window::is_open(app) && Instant::now() < deadline {
        thread::sleep(PAGE_POLL);
    }
    board.followed()
}

/// Asks the user to confirm a restart with the downloaded update of
/// version.
fn confirm_restart(app: &AppHandle, version: &str) {
    let restart = t("notify.restartToUpdate");
    let buttons = MessageButtons::OkCancelCustom(restart.to_owned(), t("dialog.later").to_owned());
    let message = tf("update.restartQuestion", &[("version", &version)]);
    let restarting = app.clone();
    window::ask(app, message, buttons, move |answer| {
        if window::chose(&answer, restart) {
            update_now(&restarting);
        }
    });
}

/// Installs the downloaded update and restarts the app with it. The window
/// shows how it goes, and without one a dialog tells why it failed. An
/// update that cannot be installed is dropped, so the next check prepares
/// it again.
pub(crate) fn restart(app: &AppHandle) {
    let updates = app.state::<Updates>();
    let mut waiting = updates.ready.lock().unwrap_or_else(PoisonError::into_inner);
    // Another click may have started the install.
    let Some(ready) = waiting.take() else {
        return;
    };
    change(app, |status| status.install(ready.update.version.clone()));
    if updates.board.followed() {
        window::show(app);
    }
    let Err(err) = install(app, &ready);
    if let Ok(payloads) = Payloads::open() {
        payloads.forget();
    }
    change(app, |status| status.fail_install(err.clone()));
    drop(waiting);
    if !shows(app) {
        window::ask(app, err, MessageButtons::Ok, |_| {});
    }
}

/// Installs ready and restarts the app, or returns why it cannot.
fn install(app: &AppHandle, ready: &Ready) -> Result<Infallible, String> {
    let payload =
        std::fs::read(&ready.payload).map_err(|err| tf("update.cannotRead", &[("err", &err)]))?;
    // The file may have changed since the download: install only the
    // payload that the signed manifest names.
    if !ready.release.holds(&payload[..]) {
        return Err(t("update.changed").to_owned());
    }
    let installed = Installed {
        version: ready.update.version.clone(),
        window: window::is_open(app),
    };
    // The record only words the next start, so the update goes on without.
    if let Err(err) = Payloads::open().and_then(|payloads| payloads.record(&installed)) {
        eprintln!("Dagu Desktop: cannot record the update: {err}");
    }
    #[cfg(target_os = "linux")]
    if let Some(copy) = service::systemd::install_update(&payload, &ready.update.version)? {
        return restart_from(app, copy);
    }
    // On Windows the installer takes over and the app exits here.
    ready
        .update
        .install(payload)
        .map_err(|err| tf("update.cannotInstall", &[("err", &err)]))?;
    app.restart()
}

/// Restarts the app from the AppImage image, as AppHandle::restart does from
/// the running one.
#[cfg(target_os = "linux")]
fn restart_from(app: &AppHandle, image: PathBuf) -> Result<Infallible, String> {
    let mut env = app.env();
    env.appimage = Some(image.into());
    let restarting = app.clone();
    // The cleanup frees the single-instance lock for the new app, and ends
    // the tray, which only the main thread may do.
    app.run_on_main_thread(move || {
        restarting.cleanup_before_exit();
        tauri::process::restart(&env)
    })
    .map_err(|err| tf("update.cannotRestart", &[("err", &err)]))?;
    // As with AppHandle::restart, the caller waits for the exit.
    loop {
        thread::park();
    }
}

/// What the app offers by how it was installed, before any download.
fn own_offer() -> Offer {
    #[cfg(target_os = "linux")]
    if let Some(manager) = package_manager() {
        return Offer::PackageManager(manager);
    }
    if PUBLIC_KEY.is_some() {
        Offer::Check
    } else {
        Offer::Releases
    }
}

/// Returns the package manager that installed the app, apt or dnf.
#[cfg(target_os = "linux")]
fn package_manager() -> Option<String> {
    let executable = std::env::current_exe().ok()?;
    let owner = std::fs::read_to_string(executable.parent()?.join(INSTALL_OWNER)).ok()?;
    let owner = owner.trim();
    matches!(owner, "apt" | "dnf").then(|| owner.to_owned())
}

/// Checks at once, then every CHECK_EVERY, sooner after a failure, and when
/// asked, until the app exits.
fn run_checker(app: &AppHandle, public_key: &str, requests: &Receiver<()>) {
    let mut asked = false;
    let mut failures = 0;
    loop {
        change(app, |status| status.check(Stage::Checking));
        let checked = check(app, public_key);
        // A request made during the check takes its result.
        asked |= requests.try_iter().count() > 0;
        report(app, &checked, asked);
        let wait = match &checked {
            Ok(_) => {
                failures = 0;
                CHECK_EVERY
            }
            Err(failure) => {
                failures = if asked { 1 } else { failures + 1 };
                failure.retry_after(failures)
            }
        };
        asked = match wait_for(requests, wait) {
            Some(asked) => asked,
            None => return,
        };
    }
}

/// Waits until the user asks for a check or wait passed, and returns
/// whether the user asked, or None once the app exits. The wait goes by the
/// wall clock, since the clock of recv_timeout may stand still while the
/// computer sleeps.
fn wait_for(requests: &Receiver<()>, wait: Duration) -> Option<bool> {
    let since = SystemTime::now();
    let mut left = wait;
    while !left.is_zero() {
        match requests.recv_timeout(left.min(LOOK_EVERY)) {
            Ok(()) => return Some(true),
            Err(RecvTimeoutError::Disconnected) => return None,
            // A clock that was set back says nothing of the wait: check.
            Err(RecvTimeoutError::Timeout) => {
                left = since
                    .elapsed()
                    .map_or(Duration::ZERO, |passed| wait.saturating_sub(passed));
            }
        }
    }
    Some(false)
}

/// Shows what a check found. Without a page that shows it, a dialog tells a
/// user who asked for the check, and a notice tells of a new download.
fn report(app: &AppHandle, checked: &Result<Option<String>, Failure>, asked: bool) {
    let updates = app.state::<Updates>();
    let found = match checked {
        Err(failure) => Stage::Failed {
            message: failure.message().to_owned(),
        },
        Ok(_) => match ready_version(&updates) {
            Some(version) => Stage::Ready { version },
            None => Stage::UpToDate {
                version: app.package_info().version.to_string(),
            },
        },
    };
    *updates
        .failure
        .lock()
        .unwrap_or_else(PoisonError::into_inner) =
        checked.as_ref().err().map(|err| err.message().to_owned());
    change(app, |status| status.check(found.clone()));
    tray::poll_now(app);
    if asked {
        if !shows(app) {
            change(app, Status::dismiss);
            tell(app, found);
        }
    } else if let Ok(Some(version)) = checked
        && !(updates.board.followed() && window::is_focused(app))
        && notify::notified(NOTICE_KIND)
    {
        notify::post(&ready_notice(version));
    }
}

/// Tells in a dialog what a check found.
fn tell(app: &AppHandle, found: Stage) {
    let message = match found {
        Stage::Ready { version } => return confirm_restart(app, &version),
        Stage::Failed { message } => message,
        _ => t("update.upToDate").to_owned(),
    };
    window::ask(app, message, MessageButtons::Ok, |_| {});
}

/// Returns the version of the update that is ready.
fn ready_version(updates: &Updates) -> Option<String> {
    updates
        .ready
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .as_ref()
        .map(|ready| ready.update.version.clone())
}

/// Prepares the update that the feed offers when it is newer than the app
/// and than the update that is ready, and returns its version. It downloads
/// the payload unless an earlier start of the app kept it.
fn check(app: &AppHandle, public_key: &str) -> Result<Option<String>, Failure> {
    let updates = app.state::<Updates>();
    let Some((update, release)) = offered(app, public_key).map_err(Failure::Feed)? else {
        return Ok(None);
    };
    let version = update.version.clone();
    let payloads = Payloads::open()
        .map_err(|err| Failure::Payload(tf("error.desktopFolder", &[("err", &err)])))?;
    let kept = payloads.find(&version, &release);
    let data = match kept {
        Some(_) => Vec::new(),
        None => download(app, &update, &release).map_err(Failure::Payload)?,
    };
    let mut ready = updates.ready.lock().unwrap_or_else(PoisonError::into_inner);
    let payload = match kept {
        Some(kept) => kept,
        None => payloads
            .keep(&version, &data)
            .map_err(|err| Failure::Payload(tf("update.cannotKeep", &[("err", &err)])))?,
    };
    *ready = Some(Ready {
        update,
        release,
        payload,
    });
    Ok(Some(version))
}

/// Returns the update that the feed offers when it is newer than the app
/// and than the update that is ready.
fn offered(
    app: &AppHandle,
    public_key: &str,
) -> Result<Option<(Update, manifest::Release)>, String> {
    let target = tauri_plugin_updater::target().ok_or(t("update.notOffered"))?;
    let channel = CHANNEL.unwrap_or(DEFAULT_CHANNEL);
    let mut current = Version::parse(&app.package_info().version.to_string())
        .map_err(|err| tf("update.invalidVersion", &[("err", &err)]))?;
    let ready_version =
        ready_version(&app.state::<Updates>()).and_then(|ready| Version::parse(&ready).ok());
    current = current.max(ready_version.unwrap_or(Version::new(0, 0, 0)));
    let feed = format!("{FEED}{channel}/{MANIFEST}");
    let (data, signature) = tauri::async_runtime::block_on(async {
        let data = fetch(&feed).await?;
        let signature = fetch(&format!("{feed}.sig")).await?;
        Ok::<_, String>((data, signature))
    })?;
    let signature =
        String::from_utf8(signature).map_err(|_| t("update.invalidSignature").to_owned())?;
    let Some(release) =
        manifest::verify(&data, &signature, public_key, channel, &target, &current)?
    else {
        return Ok(None);
    };
    let update = prepare(app, public_key, &target, &feed, &release)?;
    Ok(Some((update, release)))
}

/// Downloads the payload of update, which release names, and shows how far
/// it is.
fn download(
    app: &AppHandle,
    update: &Update,
    release: &manifest::Release,
) -> Result<Vec<u8>, String> {
    let tell = |downloaded_bytes, total_bytes| {
        change(app, |status| {
            status.check(Stage::Downloading {
                version: update.version.clone(),
                downloaded_bytes,
                total_bytes,
            });
        });
    };
    tell(0, None);
    let (mut downloaded, mut told) = (0, 0);
    let on_chunk = |size: usize, total: Option<u64>| {
        downloaded += size as u64;
        // The pages learn of each percent rather than of each chunk.
        let step = total.map_or(UNSIZED_STEP, |total| total / 100);
        if downloaded - told >= step || Some(downloaded) == total {
            told = downloaded;
            tell(downloaded, total);
        }
    };
    let payload = tauri::async_runtime::block_on(update.download(on_chunk, || {}))
        .map_err(|err| cannot_download(&err))?;
    // The download checked the payload's signature; the hash ties it to the
    // manifest, which names the release's channels.
    if !release.holds(&payload[..]) {
        return Err(t("update.mismatch").to_owned());
    }
    Ok(payload)
}

/// Returns why a download failed with err, in words for the user.
fn cannot_download(err: &tauri_plugin_updater::Error) -> String {
    match err {
        tauri_plugin_updater::Error::Reqwest(reason) => {
            eprintln!("Dagu Desktop: cannot download the update: {reason}");
            t("update.interrupted").to_owned()
        }
        _ => tf("update.cannotDownload", &[("err", err)]),
    }
}

/// Returns the notice that the update of version is ready: its button
/// restarts with it, and a click asks first.
fn ready_notice(version: &str) -> Notice {
    Notice {
        kind: NOTICE_KIND,
        title: tf("notice.updateReady", &[("version", &version)]),
        body: t("notice.updateReadyBody").to_owned(),
        target: Target::Update,
        actions: vec![Action::RestartToUpdate],
    }
}

/// Returns the notice that the app was updated to version. A click opens
/// Dagu, whose window tells it too.
fn updated_notice(version: &str) -> Notice {
    Notice {
        kind: NOTICE_KIND,
        title: tf("notice.updated", &[("version", &version)]),
        body: t("notice.updatedBody").to_owned(),
        target: Target::Dagu,
        actions: Vec::new(),
    }
}

/// Returns the update to release, which the app verified from the manifest
/// at feed.
fn prepare<R: Runtime>(
    app: &AppHandle<R>,
    public_key: &str,
    target: &str,
    feed: &str,
    release: &manifest::Release,
) -> Result<Update, String> {
    let failed = |err: &dyn std::fmt::Display| tf("update.cannotPrepare", &[("err", err)]);
    // The updater refuses to build without an endpoint, though it reads only
    // the manifest it is handed: name the feed that manifest came from.
    let feed = feed.parse().map_err(|err| failed(&err))?;
    app.updater_builder()
        .pubkey(public_key)
        .target(target)
        .endpoints(vec![feed])
        .and_then(|builder| builder.build())
        .and_then(|updater| updater.restore_update(release.manifest.clone()))
        .map_err(|err| failed(&err))?
        .map(|mut update| {
            update.timeout = Some(DOWNLOAD_TIMEOUT);
            update
        })
        .ok_or_else(|| t("update.notNewer").to_owned())
}

/// Returns the body of url.
async fn fetch(url: &str) -> Result<Vec<u8>, String> {
    // The updater installs the same provider when none is set, so the app
    // carries one TLS provider.
    if rustls::crypto::CryptoProvider::get_default().is_none() {
        #[allow(deprecated)]
        let _ = rustls::crypto::ring::default_provider().install_default();
    }
    let failed = |err: reqwest::Error| {
        if !err.is_connect() && !err.is_timeout() {
            return tf("update.cannotCheck", &[("err", &err)]);
        }
        eprintln!("Dagu Desktop: cannot reach the update feed: {err}");
        t("update.unreachable").to_owned()
    };
    let client = reqwest::Client::builder()
        .timeout(FEED_TIMEOUT)
        .build()
        .map_err(failed)?;
    let response = client.get(url).send().await.map_err(failed)?;
    let response = response.error_for_status().map_err(failed)?;
    Ok(response.bytes().await.map_err(failed)?.to_vec())
}

/// Makes the app's update plugin available to builder.
pub(crate) fn plugin<R: Runtime>() -> tauri::plugin::TauriPlugin<R, tauri_plugin_updater::Config> {
    tauri_plugin_updater::Builder::new().build()
}

#[cfg(test)]
mod tests {
    use super::manifest::testing::{Signer, sha256};
    use super::*;

    const TARGET: &str = "darwin-aarch64";
    const FEED_URL: &str = "https://example.com/desktop-stable/latest.json";
    const PAYLOAD_URL: &str = "https://example.com/app.tar.gz";

    // A start before the network is up checks again soon, and a payload
    // that keeps failing is not downloaded over and over.
    #[test]
    fn a_failed_check_is_tried_again_soon() {
        let minutes = |failure: Failure| {
            [1, 2, 3, 4, 7, 40].map(|failures| failure.retry_after(failures).as_secs() / 60)
        };

        assert_eq!(
            minutes(Failure::Feed(String::new())),
            [1, 4, 16, 60, 60, 60]
        );
        assert_eq!(
            minutes(Failure::Payload(String::new())),
            [1, 4, 16, 64, 1440, 1440]
        );
    }

    // The app fetches and verifies the manifest itself, so the updater
    // must accept the verified release without fetching anything.
    #[test]
    fn prepare_offers_the_verified_release() {
        let mut context = tauri::test::mock_context(tauri::test::noop_assets());
        context
            .config_mut()
            .plugins
            .0
            .insert("updater".into(), serde_json::json!({"pubkey": ""}));
        let app = tauri::test::mock_builder()
            .plugin(plugin())
            .build(context)
            .unwrap();
        let signer = Signer::new();
        let data = serde_json::to_vec(&serde_json::json!({
            "version": "2.26.0",
            "channels": ["stable"],
            "platforms": {TARGET: {
                "url": PAYLOAD_URL,
                "signature": "payload-signature",
                "sha256": sha256(b"app"),
            }},
        }))
        .unwrap();
        let release = manifest::verify(
            &data,
            &signer.sign(&data),
            &signer.public_key(),
            "stable",
            TARGET,
            &Version::new(2, 25, 0),
        )
        .unwrap()
        .unwrap();

        let update = prepare(
            app.handle(),
            &signer.public_key(),
            TARGET,
            FEED_URL,
            &release,
        )
        .unwrap();

        assert_eq!(update.version, "2.26.0");
        assert_eq!(update.download_url.as_str(), PAYLOAD_URL);
    }
}
