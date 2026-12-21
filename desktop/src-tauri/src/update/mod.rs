// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! Updates of the app (RFC 033 §Updates). The DMG, Windows and AppImage
//! installs update themselves; apt and dnf installs update with the system.
//!
//! ```text
//! at start, daily, and on Check for Updates
//!   feed: latest.json + latest.json.sig --verify--> release for this app
//!   payload --download, check signature and SHA-256--> Desktop folder/update
//!   ready --> notification, or on Check for Updates a dialog
//! Restart to Update --> install the payload, restart
//! ```
//!
//! The new app hands the service over to its Dagu when it starts; until
//! then the service keeps running the previous Dagu.

mod manifest;

use std::path::PathBuf;
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, Sender};
use std::sync::{Mutex, PoisonError};
use std::thread;
use std::time::Duration;

use rfd::MessageButtons;
use semver::Version;
use tauri::{AppHandle, Manager, Runtime};
use tauri_plugin_updater::{Update, UpdaterExt};

use crate::i18n::{t, tf};
use crate::notify::{self, Action, Notice, Target};
use crate::{service, tray, window};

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
/// How long a request of the feed may take.
const FEED_TIMEOUT: Duration = Duration::from_secs(30);
/// How long a payload's download may take.
const DOWNLOAD_TIMEOUT: Duration = Duration::from_secs(60 * 60);
/// The folder in the Desktop folder that holds the downloaded payload.
const PAYLOADS: &str = "updates";
/// The kind of the notice that an update is ready, which is also the key
/// of its switch in Settings.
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
    /// A downloaded update of this version waits for a restart.
    Restart(String),
}

/// The update state of the app, which the app manages.
struct Updates {
    /// Asks the checker to check at once, and with true to tell the user
    /// what it found.
    checks: Sender<bool>,
    /// The checker's end of checks, until it starts.
    requests: Mutex<Option<Receiver<bool>>>,
    ready: Mutex<Option<Ready>>,
    /// Why the last check failed, until one succeeds.
    failure: Mutex<Option<String>>,
}

/// A downloaded update.
struct Ready {
    update: Update,
    release: manifest::Release,
    payload: PathBuf,
}

/// Makes the update state available to app.
pub(crate) fn setup(app: &AppHandle) {
    // A payload that an earlier start kept is downloaded again if it is
    // still the newest.
    if let Ok(desktop) = service::desktop_folder() {
        let _ = std::fs::remove_dir_all(desktop.join(PAYLOADS));
    }
    let (checks, requests) = mpsc::channel();
    app.manage(Updates {
        checks,
        requests: Mutex::new(Some(requests)),
        ready: Mutex::default(),
        failure: Mutex::default(),
    });
}

/// Starts checking for updates when the app updates itself. The checker
/// refreshes the tray, so the tray is set up first.
pub(crate) fn start(app: &AppHandle) {
    let requests = app
        .state::<Updates>()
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
    let updates = app.state::<Updates>();
    match updates
        .ready
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .as_ref()
    {
        Some(ready) => Offer::Restart(ready.update.version.clone()),
        None => own_offer(),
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

/// Checks for an update at once, and tells the user what it found.
pub(crate) fn check_now(app: &AppHandle) {
    let _ = app.state::<Updates>().checks.send(true);
}

/// Asks whether to restart with the downloaded update, as a click on its
/// notice does. With none downloaded, as after the app restarted since the
/// notice, it checks for one, which asks once it finds one. An app that
/// does not check does what the update item of the menu does.
pub(crate) fn ask_to_restart(app: &AppHandle) {
    match offer(app) {
        Offer::Restart(version) => confirm_restart(app, &version),
        Offer::Check => check_now(app),
        Offer::Releases | Offer::PackageManager(_) => update_now(app),
    }
}

/// Does what the update item of the menu does, on a thread of its own as
/// from the menu, since an install reads and checks the payload first.
pub(crate) fn update_now(app: &AppHandle) {
    let app = app.clone();
    thread::spawn(move || tray::update_app(app));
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

/// Installs the downloaded update and restarts the app with it. An update
/// that cannot be installed is dropped, so the next check downloads it
/// again.
pub(crate) fn restart(app: &AppHandle) -> Result<(), String> {
    // One install at a time: a check during an install may offer another
    // update. The guard holds until the app restarts or the install fails.
    static INSTALLING: Mutex<()> = Mutex::new(());
    let Ok(_installing) = INSTALLING.try_lock() else {
        return Ok(());
    };
    let taken = app
        .state::<Updates>()
        .ready
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .take();
    let Some(ready) = taken else {
        return Ok(());
    };
    tray::poll_now(app);
    let payload =
        std::fs::read(&ready.payload).map_err(|err| tf("update.cannotRead", &[("err", &err)]))?;
    // The file may have changed since the download: install only the
    // payload that the signed manifest names.
    if !ready.release.holds(&payload) {
        return Err(t("update.changed").to_owned());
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
fn restart_from(app: &AppHandle, image: PathBuf) -> Result<(), String> {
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
    // As with AppHandle::restart, the caller's guard holds until the exit.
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

/// Checks at once, then every CHECK_EVERY and when asked, until the app
/// exits. A check the user asked for, also while it ran, tells what it
/// found in a dialog; another tells of a new download in a notice.
fn run_checker(app: &AppHandle, public_key: &str, requests: &Receiver<bool>) {
    let mut asked = false;
    loop {
        let checked = check(app, public_key);
        // A request made during the check takes its result.
        for request in requests.try_iter() {
            asked |= request;
        }
        if asked {
            match (&checked, offer(app)) {
                (Err(err), _) => window::ask(app, err.clone(), MessageButtons::Ok, |_| {}),
                (Ok(_), Offer::Restart(version)) => confirm_restart(app, &version),
                (Ok(_), _) => {
                    let told = t("update.upToDate").to_owned();
                    window::ask(app, told, MessageButtons::Ok, |_| {});
                }
            }
        } else if let Ok(Some(version)) = &checked
            && notify::notified(NOTICE_KIND)
        {
            notify::post(&ready_notice(version));
        }
        let updates = app.state::<Updates>();
        *updates
            .failure
            .lock()
            .unwrap_or_else(PoisonError::into_inner) = checked.err();
        tray::poll_now(app);
        asked = match requests.recv_timeout(CHECK_EVERY) {
            Ok(asked) => asked,
            Err(RecvTimeoutError::Timeout) => false,
            Err(RecvTimeoutError::Disconnected) => return,
        };
    }
}

/// Downloads the update that the feed offers when it is newer than the app
/// and than the update that is ready, and returns its version.
fn check(app: &AppHandle, public_key: &str) -> Result<Option<String>, String> {
    let updates = app.state::<Updates>();
    let target = tauri_plugin_updater::target().ok_or(t("update.notOffered"))?;
    let channel = CHANNEL.unwrap_or(DEFAULT_CHANNEL);
    let mut current = Version::parse(&app.package_info().version.to_string())
        .map_err(|err| tf("update.invalidVersion", &[("err", &err)]))?;
    let ready_version = updates
        .ready
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .as_ref()
        .and_then(|ready| Version::parse(&ready.update.version).ok());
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
    let mut update = prepare(app, public_key, &target, &feed, &release)?;
    update.timeout = Some(DOWNLOAD_TIMEOUT);
    let payload = tauri::async_runtime::block_on(update.download(|_, _| {}, || {}))
        .map_err(|err| tf("update.cannotDownload", &[("err", &err)]))?;
    // The download checked the payload's signature; the hash ties it to the
    // manifest, which names the release's channels.
    if !release.holds(&payload) {
        return Err(t("update.mismatch").to_owned());
    }
    let path = service::desktop_folder()
        .map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?
        .join(PAYLOADS)
        .join(&update.version);
    service::write_private(&path, &payload)
        .map_err(|err| tf("update.cannotKeep", &[("err", &err)]))?;
    let version = update.version.clone();
    let replaced = updates
        .ready
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .replace(Ready {
            update,
            release,
            payload: path,
        });
    if let Some(replaced) = replaced {
        let _ = std::fs::remove_file(replaced.payload);
    }
    Ok(Some(version))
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
    let failed = |err: reqwest::Error| tf("update.cannotCheck", &[("err", &err)]);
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
