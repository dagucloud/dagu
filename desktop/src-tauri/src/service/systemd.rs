// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//! Registration of the service with the systemd user manager on Linux
//! (RFC 033 §Background service per OS).
//!
//! ```text
//! package   /usr/lib/systemd/user/dagu-desktop.service
//!             runs /usr/lib/dagu-desktop/dagu-desktop --service
//! AppImage  <config>/systemd/user/dagu-desktop-appimage.service
//!             runs <Desktop folder>/dagu-desktop.AppImage --service
//!
//! <Desktop folder>/
//!   dagu-desktop.AppImage ----------> versions/<version>/dagu-desktop.AppImage
//!   versions/<version>/dagu-desktop.AppImage   a copy of each version's image
//! ```
//!
//! One installation owns the service of the user: the one whose unit is
//! enabled. The app of the other leaves the service alone and offers to
//! take it over. `KillMode=process` limits a stop to the host, which closes
//! the lifeline, so runs in the unit's cgroup are never signaled. The
//! settings file names the active version, whose copy the link names, so
//! replacing or deleting the AppImage leaves the service as it is until the
//! app of another version starts. That app hands the service over: it moves
//! the link to its own copy, restarts the unit, which ends only the host,
//! and only then makes its version active and removes the other copies, so
//! a handoff that stops part way is done again by the next start. Without a user manager, the app
//! starts the host itself, and the host ends with the app. While the package scripts remove
//! the package, no host of the package starts.
//!
//! An update of an app that runs from a copy writes the copy of the new
//! version and restarts from it, so the copy that the unit runs stays as it
//! is until the handoff.
//!
//! Registration turns on lingering, so that logind starts the user manager
//! at boot and keeps it after logout, and the unit with it. Removing the
//! service of the AppImage turns it off again if registration turned it on.

use std::fs::{self, File, OpenOptions};
use std::io::{self, Read};
use std::os::unix::fs::{OpenOptionsExt, symlink};
use std::os::unix::process::CommandExt;
use std::path::{Component, Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::{Mutex, PoisonError, mpsc};
use std::thread;
use std::time::Duration;

use dbus::blocking::Connection;
use dbus::blocking::stdintf::org_freedesktop_dbus::Properties;
use serde_json::Value;

use super::{FLAG, Registration, launch, os, settings, settings_file, write_private};

/// The unit that the packages install, and the one that the AppImage writes.
const PACKAGE_UNIT: &str = "dagu-desktop.service";
const APPIMAGE_UNIT: &str = "dagu-desktop-appimage.service";
/// The folder of the app that the packages install (RFC 033 §Linux packages
/// and repositories).
const PACKAGE_FOLDER: &str = "/usr/lib/dagu-desktop";
/// The marker that the package scripts keep while they remove the package
/// (`packaging/linux/package-service.sh`).
const REMOVAL_MARKER: &str = "/run/dagu-desktop-removal";
/// The name of each version's image, and of the link in the Desktop folder
/// that names the active one.
const IMAGE: &str = "dagu-desktop.AppImage";
const IMAGE_MODE: u32 = 0o700;
/// The folder of the copies in the Desktop folder.
const VERSIONS: &str = "versions";
/// The member of the settings file that names the active version.
const ACTIVE_VERSION: &str = "activeVersion";
/// The member of the settings file that records that registration turned
/// on lingering.
const ENABLED_LINGER: &str = "enabledLinger";
/// logind on the system bus.
const LOGIND: &str = "org.freedesktop.login1";
const LOGIND_PATH: &str = "/org/freedesktop/login1";
const LOGIND_MANAGER: &str = "org.freedesktop.login1.Manager";
const LOGIND_USER: &str = "org.freedesktop.login1.User";
/// The error of logind for a user who neither has a session nor lingers.
const NO_SUCH_USER: &str = "org.freedesktop.login1.NoSuchUser";
const LOGIND_TIMEOUT: Duration = Duration::from_secs(10);
/// The version of this app, which names its copy.
const VERSION: &str = env!("CARGO_PKG_VERSION");

/// Orders registering, installing updates, and removing in this process,
/// so that a handoff removes no copy that an update is writing. It turns
/// true once the service is removed, after which the process registers
/// nothing and writes no copy.
static REMOVED: Mutex<bool> = Mutex::new(false);

/// An installation of the app.
#[derive(Debug)]
enum Installation {
    /// The apt or dnf package.
    Package,
    /// An AppImage, the image at the path.
    AppImage(PathBuf),
}

/// The folders that registration writes to.
struct Places {
    /// The Desktop folder, with the copies and the link.
    desktop: PathBuf,
    /// The folder of the user's units.
    units: PathBuf,
}

/// The systemd user manager, and the lingering of logind that keeps it
/// without a session.
trait Manager {
    /// Runs `systemctl --user` with args, and returns why it failed.
    fn systemctl(&self, args: &[&str]) -> Result<(), String>;

    /// Reports whether the user lingers: logind starts the user manager at
    /// boot and keeps it after logout.
    fn lingers(&self) -> Result<bool, String>;

    /// Turns lingering on or off for the user, never asking for a password.
    fn set_linger(&self, on: bool) -> Result<(), String>;

    /// Reports whether a user manager answers.
    fn answers(&self) -> bool {
        self.systemctl(&["show", "--property=Version"]).is_ok()
    }

    /// Reports whether unit is enabled.
    fn enabled(&self, unit: &str) -> bool {
        self.systemctl(&["is-enabled", "--quiet", unit]).is_ok()
    }
}

/// The user manager that `systemctl --user` reaches, and logind on the
/// system bus.
struct Systemctl;

impl Manager for Systemctl {
    fn systemctl(&self, args: &[&str]) -> Result<(), String> {
        let output = Command::new("systemctl")
            .arg("--user")
            .args(args)
            .stdin(Stdio::null())
            .output()
            .map_err(|err| format!("Cannot run systemctl: {err}"))?;
        if output.status.success() {
            return Ok(());
        }
        Err(format!(
            "systemctl --user {} failed: {}",
            args.join(" "),
            String::from_utf8_lossy(&output.stderr).trim()
        ))
    }

    fn lingers(&self) -> Result<bool, String> {
        let bus = system_bus()?;
        let user = bus
            .with_proxy(LOGIND, LOGIND_PATH, LOGIND_TIMEOUT)
            .method_call(LOGIND_MANAGER, "GetUser", (uid(),));
        let (user,): (dbus::Path<'static>,) = match user {
            Ok(user) => user,
            Err(err) if err.name() == Some(NO_SUCH_USER) => return Ok(false),
            Err(err) => return Err(format!("Cannot ask logind about lingering: {err}")),
        };
        bus.with_proxy(LOGIND, user, LOGIND_TIMEOUT)
            .get(LOGIND_USER, "Linger")
            .map_err(|err| format!("Cannot ask logind about lingering: {err}"))
    }

    fn set_linger(&self, on: bool) -> Result<(), String> {
        // Not interactive: polkit lets users change their own lingering
        // without a password by default, and nothing waits on a prompt.
        system_bus()?
            .with_proxy(LOGIND, LOGIND_PATH, LOGIND_TIMEOUT)
            .method_call(LOGIND_MANAGER, "SetUserLinger", (uid(), on, false))
            .map_err(|err| format!("logind did not change lingering: {err}"))
    }
}

fn system_bus() -> Result<Connection, String> {
    Connection::new_system().map_err(|err| format!("Cannot reach the system bus: {err}"))
}

fn uid() -> u32 {
    // SAFETY: getuid has no preconditions.
    unsafe { libc::getuid() }
}

/// Registers the service of the running app with the systemd user manager,
/// starts it, and turns on lingering, unless the other installation owns
/// the service. Without a user manager, it starts the host as a child of
/// the app, which ends with the app. It returns how the service runs, and
/// registers nothing once remove succeeded in this process.
pub(crate) fn register() -> Result<Registration, String> {
    register_as(false)
}

/// Moves the service from the other installation to the running app, as
/// register does otherwise.
pub(crate) fn switch() -> Result<Registration, String> {
    register_as(true)
}

fn register_as(switching: bool) -> Result<Registration, String> {
    let removed = REMOVED.lock().unwrap_or_else(PoisonError::into_inner);
    let Some(installation) = Installation::current().filter(|_| !*removed) else {
        return Ok(Registration::Registered);
    };
    let registration = register_with(&installation, &places()?, &Systemctl, VERSION, switching)?;
    if registration == Registration::WhileOpen {
        run_while_open()?;
    }
    Ok(registration)
}

/// Reports whether the running app is an AppImage, which only Settings can
/// remove (RFC 033 §Uninstall).
pub(crate) fn removable() -> bool {
    matches!(Installation::current(), Some(Installation::AppImage(_)))
}

/// Reports whether the package scripts are removing the package of the
/// running app, whose host then does not start.
pub(crate) fn removing() -> bool {
    matches!(Installation::current(), Some(Installation::Package))
        && Path::new(REMOVAL_MARKER).exists()
}

/// Removes the service of the AppImage: it stops and disables the unit, and
/// deletes it, the link, and every copy. It turns off lingering that
/// registration turned on, unless the package owns the service. Runs in
/// progress keep running, and the data stays.
pub(crate) fn remove() -> Result<(), String> {
    let mut removed = REMOVED.lock().unwrap_or_else(PoisonError::into_inner);
    remove_with(&places()?, &Systemctl)?;
    *removed = true;
    Ok(())
}

/// Returns what launchers start for the running AppImage: the link to the
/// image of the active version, once there is one, in place of an image
/// that a handoff replaces, else the image. It returns None when the
/// running app is not an AppImage.
pub(crate) fn launcher() -> Option<PathBuf> {
    let Some(Installation::AppImage(image)) = Installation::current() else {
        return None;
    };
    let link = os::desktop_folder().map(|desktop| desktop.join(IMAGE));
    Some(link.ok().filter(|link| link.is_file()).unwrap_or(image))
}

/// Writes payload, the image of version that an update downloaded, as the
/// copy of version when the running AppImage is one of the copies, and
/// returns that copy for the app to restart from. Until the new app hands
/// the service over, the unit runs the copy that the link names, so an
/// update never replaces a copy. It returns None for an image elsewhere,
/// which the update replaces.
pub(crate) fn install_update(payload: &[u8], version: &str) -> Result<Option<PathBuf>, String> {
    let removed = REMOVED.lock().unwrap_or_else(PoisonError::into_inner);
    let Some(Installation::AppImage(image)) = Installation::current().filter(|_| !*removed) else {
        return Ok(None);
    };
    let versions = os::desktop_folder()
        .map_err(|err| format!("Cannot find the Dagu Desktop folder: {err}"))?
        .join(VERSIONS);
    install_copy(&image, &versions, payload, version)
        .map_err(|err| format!("Cannot install the update: {err}"))
}

impl Installation {
    /// Returns the installation of the running app, or None when neither a
    /// package nor an AppImage installed it, as for a development build.
    fn current() -> Option<Self> {
        let executable = std::env::current_exe().ok()?;
        if let Some(image) = launch::appimage(&executable) {
            return Some(Self::AppImage(image));
        }
        executable
            .starts_with(PACKAGE_FOLDER)
            .then_some(Self::Package)
    }

    fn unit(&self) -> &'static str {
        match self {
            Self::Package => PACKAGE_UNIT,
            Self::AppImage(_) => APPIMAGE_UNIT,
        }
    }

    /// Returns the unit of the other installation, and its name for the user.
    fn other(&self) -> (&'static str, &'static str) {
        match self {
            Self::Package => (APPIMAGE_UNIT, "the Dagu Desktop AppImage"),
            Self::AppImage(_) => (PACKAGE_UNIT, "the Dagu Desktop package"),
        }
    }
}

fn places() -> Result<Places, String> {
    let found = os::desktop_folder().and_then(|desktop| {
        Ok(Places {
            desktop,
            units: os::config_home()?.join("systemd").join("user"),
        })
    });
    found.map_err(|err| format!("Cannot find the folders of the service: {err}"))
}

/// Registers the service of installation, whose version is version, as
/// register does, with the folders places and the user manager manager.
/// With switching, it stops and disables the unit of the other installation,
/// when that one owns the service, once this one is ready to start.
fn register_with(
    installation: &Installation,
    places: &Places,
    manager: &dyn Manager,
    version: &str,
    switching: bool,
) -> Result<Registration, String> {
    if !manager.answers() {
        return Ok(Registration::WhileOpen);
    }
    let (other, owner) = installation.other();
    let other_owns = manager.enabled(other);
    if other_owns && !switching {
        return Ok(Registration::Other(owner));
    }
    let mut previous = None;
    if let Installation::AppImage(image) = installation {
        let owned = manager.enabled(APPIMAGE_UNIT);
        previous = install_image(image, &places.desktop, version, owned)
            .map_err(|err| format!("Cannot copy Dagu Desktop: {err}"))?;
        let path = places.units.join(APPIMAGE_UNIT);
        let unit = unit(&places.desktop.join(IMAGE));
        if !fs::read(&path).is_ok_and(|current| current == unit.as_bytes()) {
            write_private(&path, unit.as_bytes())
                .map_err(|err| format!("Cannot write {}: {err}", path.display()))?;
            manager.systemctl(&["daemon-reload"])?;
        }
    }
    // A host that finds another running exits without failing, and systemd
    // does not start it again, so the other one stops first; it stops once
    // this unit is ready to start. When the switch fails, the other
    // installation keeps the service.
    let switched = if other_owns {
        manager.systemctl(&["disable", "--now", other])
    } else {
        Ok(())
    }
    .and_then(|()| manager.systemctl(&["enable", "--now", installation.unit()]));
    if let Err(err) = switched {
        if other_owns {
            let _ = manager.systemctl(&["disable", installation.unit()]);
            let _ = manager.systemctl(&["enable", "--now", other]);
        }
        return Err(err);
    }
    if let Some(previous) = previous {
        hand_over(&places.desktop, manager, &previous, version)?;
    }
    match linger(manager, &settings_file(&places.desktop)) {
        Ok(true) => Ok(Registration::Registered),
        Ok(false) => Ok(Registration::UntilLogout),
        Err(err) => {
            eprintln!("Dagu Desktop: cannot turn on lingering, so Dagu stops at logout: {err}");
            Ok(Registration::UntilLogout)
        }
    }
}

/// Turns on lingering unless the user lingers, and records that it did in
/// the settings file at path, so that removal turns it off again. Lingering
/// that the user turned off after registration turned it on stays off. It
/// reports whether the user lingers.
fn linger(manager: &dyn Manager, path: &Path) -> Result<bool, String> {
    if manager.lingers()? {
        return Ok(true);
    }
    if enabled_linger(path)? {
        return Ok(false);
    }
    manager.set_linger(true)?;
    if let Err(err) = set_enabled_linger(path, true) {
        eprintln!("Dagu Desktop: cannot record that it turned on lingering: {err}");
    }
    Ok(true)
}

/// Turns off lingering if the settings file at path records that
/// registration turned it on.
fn unlinger(manager: &dyn Manager, path: &Path) -> Result<(), String> {
    if !enabled_linger(path)? {
        return Ok(());
    }
    manager.set_linger(false)?;
    set_enabled_linger(path, false).map_err(|err| format!("Cannot record lingering: {err}"))
}

/// Reports whether the settings file at path records that registration
/// turned on lingering.
fn enabled_linger(path: &Path) -> Result<bool, String> {
    let enabled = member(path, ENABLED_LINGER)
        .map_err(|err| format!("Cannot read Dagu Desktop settings: {err}"))?;
    Ok(enabled == Some(Value::Bool(true)))
}

/// Restarts the unit of the AppImage, whose link names version now in
/// place of previous, so that its host runs the new image, and then makes
/// version active. A restart ends only the host, so runs keep running. When
/// the restart fails, the link goes back to previous.
fn hand_over(
    desktop: &Path,
    manager: &dyn Manager,
    previous: &str,
    version: &str,
) -> Result<(), String> {
    if let Err(err) = manager.systemctl(&["restart", APPIMAGE_UNIT]) {
        let _ = link(desktop, previous);
        let _ = manager.systemctl(&["restart", APPIMAGE_UNIT]);
        return Err(err);
    }
    super::handed_over(previous);
    set_active_version(&settings_file(desktop), Some(version))
        .and_then(|()| remove_other_copies(&desktop.join(VERSIONS), version))
        .map_err(|err| format!("Cannot finish the update of Dagu Desktop: {err}"))
}

/// Removes the copies in versions other than the copy of version. Runs
/// started from a removed image keep running.
fn remove_other_copies(versions: &Path, version: &str) -> io::Result<()> {
    for entry in fs::read_dir(versions)? {
        let entry = entry?;
        if entry.file_type()?.is_dir() && entry.file_name() != version {
            fs::remove_dir_all(entry.path())?;
        }
    }
    Ok(())
}

/// Points the link in the Desktop folder desktop at image, of version,
/// copied to `versions/<version>` unless that copy exists. While the
/// AppImage owns the service and another version whose copy exists is
/// active, it returns that version, which stays active until the service
/// restarts on the new image; otherwise version becomes active.
fn install_image(
    image: &Path,
    desktop: &Path,
    version: &str,
    owned: bool,
) -> io::Result<Option<String>> {
    let path = settings_file(desktop);
    let versions = desktop.join(VERSIONS);
    let active = if owned { active_version(&path)? } else { None };
    let previous = active
        .filter(|previous| previous != version && versions.join(previous).join(IMAGE).is_file());
    copy_image(|| File::open(image), &versions, version)?;
    if previous.is_none() {
        set_active_version(&path, Some(version))?;
    }
    link(desktop, version)?;
    Ok(previous)
}

/// Writes payload as the copy of version in versions, as install_update
/// does, when image is one of the copies there.
fn install_copy(
    image: &Path,
    versions: &Path,
    payload: &[u8],
    version: &str,
) -> io::Result<Option<PathBuf>> {
    // The AppImage runtime names the image with its links resolved.
    if !fs::canonicalize(versions).is_ok_and(|copies| image.starts_with(copies)) {
        return Ok(None);
    }
    copy_image(|| Ok(payload), versions, version)?;
    Ok(Some(versions.join(version).join(IMAGE)))
}

/// Writes the image that open reads to `<version>/` in versions, whole or
/// not at all, unless that copy exists.
fn copy_image<R: Read>(
    open: impl FnOnce() -> io::Result<R>,
    versions: &Path,
    version: &str,
) -> io::Result<()> {
    let copy = versions.join(version);
    if copy.exists() {
        return Ok(());
    }
    os::create_private_dir(versions)?;
    let temp = versions.join(format!(".{version}.{}.tmp", std::process::id()));
    let made = fill_copy(open, &temp).and_then(|()| fs::rename(&temp, &copy));
    if made.is_err() {
        let _ = fs::remove_dir_all(&temp);
    }
    made
}

fn fill_copy<R: Read>(open: impl FnOnce() -> io::Result<R>, folder: &Path) -> io::Result<()> {
    os::create_private_dir(folder)?;
    let mut copy = OpenOptions::new()
        .write(true)
        .create_new(true)
        .mode(IMAGE_MODE)
        .open(folder.join(IMAGE))?;
    io::copy(&mut open()?, &mut copy)?;
    copy.sync_all()
}

/// Points the link in desktop at the image of version, replacing the link
/// in one step.
fn link(desktop: &Path, version: &str) -> io::Result<()> {
    let target = Path::new(VERSIONS).join(version).join(IMAGE);
    let link = desktop.join(IMAGE);
    if fs::read_link(&link).is_ok_and(|current| current == target) {
        return Ok(());
    }
    let temp = desktop.join(format!(".{IMAGE}.{}.tmp", std::process::id()));
    let _ = fs::remove_file(&temp);
    symlink(&target, &temp)?;
    fs::rename(&temp, &link).inspect_err(|_| {
        let _ = fs::remove_file(&temp);
    })
}

/// Returns the unit that runs the host at executable as the service.
fn unit(executable: &Path) -> String {
    format!(
        "[Unit]
Description=Dagu Desktop service

[Service]
ExecStart={} {FLAG}
# A stop ends only the host, which closes the lifeline of Dagu; runs keep
# running.
KillMode=process
Restart=on-failure

[Install]
WantedBy=default.target
",
        quote(executable)
    )
}

/// Quotes path for the command line of a unit, in which systemd expands `%`
/// and `$` also between quotes.
fn quote(path: &Path) -> String {
    let mut quoted = String::from('"');
    for c in path.to_string_lossy().chars() {
        match c {
            '"' | '\\' => {
                quoted.push('\\');
                quoted.push(c);
            }
            '%' => quoted.push_str("%%"),
            '$' => quoted.push_str("$$"),
            c => quoted.push(c),
        }
    }
    quoted.push('"');
    quoted
}

/// Removes the service of the AppImage, as remove does, from places with
/// the user manager manager.
fn remove_with(places: &Places, manager: &dyn Manager) -> Result<(), String> {
    let unit = places.units.join(APPIMAGE_UNIT);
    let registered = unit.exists();
    // Only the user manager stops the host of the unit and removes the links
    // that enable it.
    if registered {
        if !manager.answers() {
            return Err(
                "Cannot stop the Dagu Desktop service: the systemd user manager does not answer."
                    .to_owned(),
            );
        }
        manager.systemctl(&["disable", "--now", APPIMAGE_UNIT])?;
    }
    let removed = gone(fs::remove_file(&unit))
        .and_then(|()| gone(fs::remove_file(places.desktop.join(IMAGE))))
        .and_then(|()| gone(fs::remove_dir_all(places.desktop.join(VERSIONS))))
        .and_then(|()| set_active_version(&settings_file(&places.desktop), None));
    removed.map_err(|err| format!("Cannot remove Dagu Desktop: {err}"))?;
    if registered {
        manager.systemctl(&["daemon-reload"])?;
    }
    // The service of the package, when it owns the service, still needs
    // lingering. Lingering left on keeps only an idle user manager, so a
    // failure does not fail the removal, whose files are gone already.
    if !manager.enabled(PACKAGE_UNIT)
        && let Err(err) = unlinger(manager, &settings_file(&places.desktop))
    {
        eprintln!("Dagu Desktop: cannot turn off lingering: {err}");
    }
    Ok(())
}

/// Counts a path that is already gone as removed.
fn gone(removed: io::Result<()>) -> io::Result<()> {
    match removed {
        Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(()),
        removed => removed,
    }
}

/// Returns the active version that the settings file at path names, when
/// it is one folder name.
fn active_version(path: &Path) -> io::Result<Option<String>> {
    Ok(member(path, ACTIVE_VERSION)?
        .as_ref()
        .and_then(Value::as_str)
        .filter(|version| is_folder_name(version))
        .map(str::to_owned))
}

/// Returns the member name of the settings file at path, if any.
fn member(path: &Path, name: &str) -> io::Result<Option<Value>> {
    let data = match fs::read(path) {
        Ok(data) => data,
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(err) => return Err(err),
    };
    let mut settings: Value = serde_json::from_slice(&data)?;
    Ok(settings.get_mut(name).map(Value::take))
}

/// Records version as the active version in the settings file at path, or
/// with None, that none is.
fn set_active_version(path: &Path, version: Option<&str>) -> io::Result<()> {
    settings::update(path, |settings| match version {
        Some(version) => {
            let before = settings.insert(ACTIVE_VERSION.to_owned(), version.into());
            before.as_ref().and_then(Value::as_str) != Some(version)
        }
        None => settings.remove(ACTIVE_VERSION).is_some(),
    })
}

/// Records in the settings file at path whether registration turned on
/// lingering.
fn set_enabled_linger(path: &Path, enabled: bool) -> io::Result<()> {
    settings::update(path, |settings| {
        if enabled {
            settings.insert(ENABLED_LINGER.to_owned(), true.into()) != Some(Value::Bool(true))
        } else {
            settings.remove(ENABLED_LINGER).is_some()
        }
    })
}

fn is_folder_name(name: &str) -> bool {
    let mut components = Path::new(name).components();
    matches!(
        (components.next(), components.next()),
        (Some(Component::Normal(_)), None)
    )
}

/// Starts the host as a child of the app, and ends it when the app exits.
fn run_while_open() -> Result<(), String> {
    let executable = std::env::current_exe()
        .map_err(|err| format!("Cannot find Dagu Desktop to start its service: {err}"))?;
    let (started, result) = mpsc::channel();
    // The OS signals the host when the thread that started it ends, so the
    // thread waits for the host, which leaves it running until the app
    // exits.
    thread::spawn(move || {
        let mut command = Command::new(executable);
        command.arg(FLAG).stdin(Stdio::null());
        // SAFETY: prctl is async-signal-safe and changes only the child.
        unsafe {
            command.pre_exec(|| {
                let signal = libc::SIGTERM as libc::c_ulong;
                if libc::prctl(libc::PR_SET_PDEATHSIG, signal) == -1 {
                    return Err(io::Error::last_os_error());
                }
                Ok(())
            });
        }
        match command.spawn() {
            Ok(mut host) => {
                let _ = started.send(Ok(()));
                let _ = host.wait();
            }
            Err(err) => {
                let _ = started.send(Err(err));
            }
        }
    });
    result
        .recv()
        .unwrap_or_else(|_| Err(io::Error::other("the starting thread ended")))
        .map_err(|err| format!("Cannot start the Dagu Desktop service: {err}"))
}

#[cfg(test)]
mod tests {
    use std::cell::{Cell, RefCell};
    use std::collections::BTreeSet;
    use std::os::unix::fs::PermissionsExt;

    use super::*;
    use crate::service::testing::TestDir;

    /// A user manager that records each command, with the units it enables,
    /// and whether the user lingers.
    struct Fake {
        answers: bool,
        /// A unit that fails to start.
        refused: Option<&'static str>,
        enabled: RefCell<BTreeSet<String>>,
        commands: RefCell<Vec<String>>,
        lingering: Cell<bool>,
        /// Whether logind refuses to change lingering.
        linger_refused: bool,
    }

    impl Fake {
        fn new(enabled: &[&str]) -> Self {
            Self {
                answers: true,
                refused: None,
                enabled: RefCell::new(enabled.iter().map(|unit| (*unit).to_owned()).collect()),
                commands: RefCell::default(),
                lingering: Cell::new(false),
                linger_refused: false,
            }
        }

        /// Returns the commands since the last call.
        fn commands(&self) -> Vec<String> {
            self.commands.take()
        }
    }

    impl Manager for Fake {
        fn systemctl(&self, args: &[&str]) -> Result<(), String> {
            self.commands.borrow_mut().push(args.join(" "));
            let mut enabled = self.enabled.borrow_mut();
            let done = match args {
                ["show", ..] => self.answers,
                ["is-enabled", "--quiet", unit] => enabled.contains(*unit),
                ["enable", "--now", unit] if self.refused == Some(*unit) => false,
                ["enable", "--now", unit] => {
                    enabled.insert((*unit).to_owned());
                    true
                }
                ["disable", "--now", unit] => {
                    enabled.remove(*unit);
                    true
                }
                ["daemon-reload"] => true,
                ["restart", unit] => self.refused != Some(*unit),
                _ => false,
            };
            done.then_some(()).ok_or_else(|| "failed".to_owned())
        }

        fn lingers(&self) -> Result<bool, String> {
            Ok(self.lingering.get())
        }

        fn set_linger(&self, on: bool) -> Result<(), String> {
            if self.linger_refused {
                return Err("refused".to_owned());
            }
            self.lingering.set(on);
            Ok(())
        }
    }

    fn fixture(dir: &TestDir) -> (Places, Installation) {
        let image = dir.0.join("Downloads").join("Dagu Desktop.AppImage");
        fs::create_dir_all(image.parent().unwrap()).unwrap();
        fs::write(&image, "image-1").unwrap();
        let places = Places {
            desktop: dir.0.join("desktop"),
            units: dir.0.join("config/systemd/user"),
        };
        (places, Installation::AppImage(image))
    }

    fn read_json(path: &Path) -> Value {
        serde_json::from_slice(&fs::read(path).unwrap()).unwrap()
    }

    #[test]
    fn register_runs_a_copy_of_the_image() {
        let dir = TestDir::new();
        let (places, appimage) = fixture(&dir);
        let manager = Fake::new(&[]);

        let registered = register_with(&appimage, &places, &manager, "1.0.0", false);

        assert_eq!(registered, Ok(Registration::Registered));
        assert_eq!(
            manager.commands(),
            [
                "show --property=Version",
                "is-enabled --quiet dagu-desktop.service",
                "is-enabled --quiet dagu-desktop-appimage.service",
                "daemon-reload",
                "enable --now dagu-desktop-appimage.service",
            ]
        );
        let copy = places.desktop.join("versions/1.0.0").join(IMAGE);
        assert_eq!(fs::read(&copy).unwrap(), b"image-1");
        assert_eq!(
            fs::metadata(&copy).unwrap().permissions().mode() & 0o777,
            0o700
        );
        let link = places.desktop.join(IMAGE);
        assert_eq!(
            fs::read_link(&link).unwrap(),
            Path::new("versions/1.0.0").join(IMAGE)
        );
        // The settings file gains the version and that registration turned
        // on lingering, and nothing else.
        assert!(manager.lingering.get());
        assert_eq!(
            read_json(&settings_file(&places.desktop)),
            serde_json::json!({"activeVersion": "1.0.0", "enabledLinger": true})
        );
        let unit = fs::read_to_string(places.units.join(APPIMAGE_UNIT)).unwrap();
        assert!(
            unit.contains(&format!("\nExecStart=\"{}\" --service\n", link.display())),
            "{unit}"
        );

        // A later version hands the owned service over: the link names its
        // copy, the unit restarts on it, and the old copy goes.
        let registered = register_with(&appimage, &places, &manager, "1.1.0", false);

        assert_eq!(registered, Ok(Registration::Registered));
        assert_eq!(
            fs::read_link(&link).unwrap(),
            Path::new("versions/1.1.0").join(IMAGE)
        );
        assert_eq!(
            read_json(&settings_file(&places.desktop))[ACTIVE_VERSION],
            "1.1.0"
        );
        assert!(!places.desktop.join("versions/1.0.0").exists());
        assert_eq!(
            manager.commands().last().map(String::as_str),
            Some("restart dagu-desktop-appimage.service")
        );
    }

    // An update of the app that runs from a copy writes the copy of the new
    // version, so the unit runs the previous image until the new app, started
    // from its copy, hands the service over.
    #[test]
    fn update_keeps_the_running_copy() {
        let dir = TestDir::new();
        let (places, appimage) = fixture(&dir);
        let manager = Fake::new(&[]);
        register_with(&appimage, &places, &manager, "1.0.0", false).unwrap();
        let versions = places.desktop.join(VERSIONS);
        let running = fs::canonicalize(versions.join("1.0.0").join(IMAGE)).unwrap();
        let link = places.desktop.join(IMAGE);

        let copy = install_copy(&running, &versions, b"image-2", "1.1.0").unwrap();

        assert_eq!(copy, Some(versions.join("1.1.0").join(IMAGE)));
        assert_eq!(fs::read(&link).unwrap(), b"image-1");
        assert_eq!(
            read_json(&settings_file(&places.desktop))[ACTIVE_VERSION],
            "1.0.0"
        );

        let updated = Installation::AppImage(copy.unwrap());
        register_with(&updated, &places, &manager, "1.1.0", false).unwrap();

        assert_eq!(fs::read(&link).unwrap(), b"image-2");
        assert_eq!(
            read_json(&settings_file(&places.desktop))[ACTIVE_VERSION],
            "1.1.0"
        );
        assert!(!versions.join("1.0.0").exists());

        // The update replaces any other image in place.
        let Installation::AppImage(downloaded) = &appimage else {
            unreachable!()
        };
        assert_eq!(
            install_copy(downloaded, &versions, b"image-3", "1.2.0").unwrap(),
            None
        );
    }

    #[test]
    fn register_leaves_the_service_of_the_other_installation() {
        let dir = TestDir::new();
        let (places, appimage) = fixture(&dir);
        let manager = Fake::new(&[PACKAGE_UNIT]);

        let registered = register_with(&appimage, &places, &manager, "1.0.0", false);

        assert_eq!(
            registered,
            Ok(Registration::Other("the Dagu Desktop package"))
        );
        assert!(!places.desktop.exists());
        manager.commands();

        let switched = register_with(&appimage, &places, &manager, "1.0.0", true);

        assert_eq!(switched, Ok(Registration::Registered));
        let commands = manager.commands();
        let position = |command: &str| commands.iter().position(|run| run == command).unwrap();
        // The package's service stops only once the AppImage's unit is ready.
        let disabled = position("disable --now dagu-desktop.service");
        assert!(position("daemon-reload") < disabled, "{commands:?}");
        assert!(
            disabled < position("enable --now dagu-desktop-appimage.service"),
            "{commands:?}"
        );
        assert_eq!(
            *manager.enabled.borrow(),
            BTreeSet::from([APPIMAGE_UNIT.to_owned()])
        );

        // The app of the package then finds the AppImage the owner.
        let registered = register_with(&Installation::Package, &places, &manager, "1.0.0", false);
        assert_eq!(
            registered,
            Ok(Registration::Other("the Dagu Desktop AppImage"))
        );

        // A switch that fails leaves the service with the package.
        let other = TestDir::new();
        let (places, appimage) = fixture(&other);
        let refusing = Fake {
            refused: Some(APPIMAGE_UNIT),
            ..Fake::new(&[PACKAGE_UNIT])
        };
        assert!(register_with(&appimage, &places, &refusing, "1.0.0", true).is_err());
        assert_eq!(
            *refusing.enabled.borrow(),
            BTreeSet::from([PACKAGE_UNIT.to_owned()])
        );
    }

    #[test]
    fn register_without_a_user_manager() {
        let dir = TestDir::new();
        let (places, appimage) = fixture(&dir);
        let manager = Fake {
            answers: false,
            ..Fake::new(&[])
        };

        let registered = register_with(&appimage, &places, &manager, "1.0.0", false);

        assert_eq!(registered, Ok(Registration::WhileOpen));
        assert_eq!(manager.commands(), ["show --property=Version"]);
        assert!(!places.desktop.exists());
        assert!(!places.units.exists());
    }

    #[test]
    fn remove_deletes_the_unit_and_the_copies() {
        let dir = TestDir::new();
        let (places, appimage) = fixture(&dir);
        let manager = Fake::new(&[]);
        register_with(&appimage, &places, &manager, "1.0.0", false).unwrap();
        settings::update(&settings_file(&places.desktop), |settings| {
            settings::set_port(settings, 8080);
            true
        })
        .unwrap();
        manager.commands();
        // Without the user manager, nothing could stop the unit's host, so
        // nothing goes.
        let unreachable = Fake {
            answers: false,
            ..Fake::new(&[APPIMAGE_UNIT])
        };
        assert!(remove_with(&places, &unreachable).is_err());
        assert!(places.units.join(APPIMAGE_UNIT).exists());

        remove_with(&places, &manager).unwrap();

        assert_eq!(
            manager.commands(),
            [
                "show --property=Version",
                "disable --now dagu-desktop-appimage.service",
                "daemon-reload",
                "is-enabled --quiet dagu-desktop.service",
            ]
        );
        assert!(!places.units.join(APPIMAGE_UNIT).exists());
        assert!(fs::symlink_metadata(places.desktop.join(IMAGE)).is_err());
        assert!(!places.desktop.join(VERSIONS).exists());
        // Registration turned on lingering, so removal turns it off.
        assert!(!manager.lingering.get());
        assert_eq!(
            read_json(&settings_file(&places.desktop)),
            serde_json::json!({"port": 8080})
        );
    }

    // Lingering that was on before registration stays on after removal,
    // lingering that the user turned off after registration stays off, and
    // a registration that cannot turn it on still runs the service.
    #[test]
    fn registration_leaves_the_users_lingering() {
        let dir = TestDir::new();
        let (places, appimage) = fixture(&dir);
        let manager = Fake::new(&[]);
        manager.lingering.set(true);

        register_with(&appimage, &places, &manager, "1.0.0", false).unwrap();
        remove_with(&places, &manager).unwrap();

        assert!(manager.lingering.get());

        manager.lingering.set(false);
        register_with(&appimage, &places, &manager, "1.0.0", false).unwrap();
        manager.lingering.set(false);

        let registered = register_with(&appimage, &places, &manager, "1.0.0", false);

        assert_eq!(registered, Ok(Registration::UntilLogout));
        assert!(!manager.lingering.get());

        let dir = TestDir::new();
        let (places, appimage) = fixture(&dir);
        let refusing = Fake {
            linger_refused: true,
            ..Fake::new(&[])
        };

        let registered = register_with(&appimage, &places, &refusing, "1.0.0", false);

        assert_eq!(registered, Ok(Registration::UntilLogout));
        assert!(refusing.enabled(APPIMAGE_UNIT));
    }

    // The packages install the unit that the AppImage writes, with the
    // host of the packages.
    #[test]
    fn package_unit_runs_the_package_host() {
        let host = Path::new(PACKAGE_FOLDER).join("dagu-desktop");

        assert_eq!(
            include_str!("../../../packaging/linux/dagu-desktop.service"),
            unit(&host)
        );
        assert_eq!(
            quote(Path::new(r#"/home/a b/%h/$HOME/"q"\x"#)),
            r#""/home/a b/%%h/$$HOME/\"q\"\\x""#
        );
    }
}
