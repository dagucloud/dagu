// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The settings file in the Desktop folder, which the app writes and the
//! host and `dagu` read. It holds no credential.

use std::collections::BTreeMap;
use std::fmt::Display;
use std::fs::{self, File};
use std::io;
use std::path::Path;
use std::sync::{Mutex, PoisonError};

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

const DESIRED_STATE: &str = "desiredState";
const STARTUP: &str = "startup";
const PORT: &str = "port";
const STORE_KEYS: &str = "storeKeys";
const COORDINATOR: &str = "coordinator";
const ENABLED: &str = "enabled";
const STOPPED_BY_QUIT: &str = "stoppedByQuit";
/// The extension of the lock file beside the settings file.
const LOCK_EXTENSION: &str = "lock";
const PROFILE: &str = "profile";
const PROFILE_ID: &str = "id";
const PROFILE_CREDENTIALS: &str = "credentials";
const DESKTOP_USER: &str = "desktopUser";
/// What each profile that the app ran before keeps for its next run, by
/// profile ID.
const OTHER_PROFILES: &str = "otherProfiles";
const NOTIFICATIONS: &str = "notifications";
const LOCALE: &str = "locale";
const MUTED: &str = "muted";
/// The member that lists the muted workflows of each project, by project
/// name.
const MUTED_PROJECT_WORKFLOWS: &str = "mutedProjectWorkflows";
const MUTED_PROJECTS: &str = "mutedProjects";
/// The member in which an earlier version kept the muted workflows, which
/// were those of the default project.
const MUTED_WORKFLOWS: &str = "mutedWorkflows";
/// The member in which an earlier version kept the workspaces whose runs
/// had no notices. Migration names the project of each workspace after it,
/// so each name is that of a muted project.
const MUTED_WORKSPACES: &str = "mutedWorkspaces";
/// The members of the notifications that belong to the profile, as the
/// names that they hold are the profile's.
const PROFILE_MUTES: [&str; 4] = [
    MUTED_PROJECT_WORKFLOWS,
    MUTED_PROJECTS,
    MUTED_WORKFLOWS,
    MUTED_WORKSPACES,
];
/// The project of Dagu that each install has, which holds what an earlier
/// version knew of no project.
pub(crate) const DEFAULT_PROJECT: &str = "default";

/// Orders the updates of this process, which share a temporary file name.
static UPDATES: Mutex<()> = Mutex::new(());

/// The members of the settings file that the host and the app read. `dagu`
/// reads the profile's folders, the desktop user binding, and the store key
/// fingerprints itself (Spec 110).
#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Settings {
    #[serde(default)]
    pub(super) desired_state: DesiredState,
    #[serde(default)]
    pub(crate) startup: Startup,
    /// The port of the service, which its first start records.
    pub(crate) port: Option<u16>,
    #[serde(default)]
    pub(crate) coordinator: Coordinator,
    pub(crate) profile: Option<Profile>,
    /// The desktop user, which only the app reads here.
    pub(crate) desktop_user: Option<DesktopUser>,
    #[serde(default)]
    pub(crate) notifications: Notifications,
    /// The language that the user chose in the web UI of the window, for
    /// the app's own text.
    pub(crate) locale: Option<String>,
    /// What each profile that ran before keeps, which only the app reads.
    #[serde(default)]
    pub(super) other_profiles: Value,
}

impl Settings {
    /// Reports whether the profile id, which ran before, keeps the binding
    /// of its desktop user for its next run.
    pub(crate) fn keeps_desktop_user(&self, id: &str) -> bool {
        self.other_profiles
            .get(id)
            .and_then(|kept| kept.get(DESKTOP_USER))
            .is_some()
    }
}

/// The notifications that the user turned off.
#[derive(Debug, Default, Deserialize)]
#[serde(from = "StoredNotifications")]
pub(crate) struct Notifications {
    /// The keys of the statuses of the runs whose notices are off. A status
    /// that the app tells of later starts on.
    pub(crate) muted: Vec<String>,
    /// The workflows of the profile whose runs have no notices.
    pub(crate) muted_workflows: Vec<MutedWorkflow>,
    /// The projects of the profile whose runs have no notices, by name.
    pub(crate) muted_projects: Vec<String>,
}

/// A workflow whose runs have no notices. A name is unique only in its
/// project.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub(crate) struct MutedWorkflow {
    pub(crate) project: String,
    pub(crate) name: String,
}

/// The notifications as the settings file holds them.
#[derive(Default, Deserialize)]
#[serde(default, rename_all = "camelCase")]
struct StoredNotifications {
    muted: Vec<String>,
    muted_project_workflows: BTreeMap<String, Vec<String>>,
    muted_projects: Vec<String>,
    /// The workflows that an earlier version muted, each of the default
    /// project.
    muted_workflows: Vec<String>,
    /// The workspaces that an earlier version muted, each a muted project.
    muted_workspaces: Vec<String>,
}

impl From<StoredNotifications> for Notifications {
    fn from(stored: StoredNotifications) -> Self {
        let mut muted_projects = stored.muted_projects;
        for name in stored.muted_workspaces {
            if !muted_projects.contains(&name) {
                muted_projects.push(name);
            }
        }
        let earlier = stored
            .muted_workflows
            .into_iter()
            .map(|name| (DEFAULT_PROJECT.to_owned(), name));
        let listed = stored
            .muted_project_workflows
            .into_iter()
            .flat_map(|(project, names)| {
                names.into_iter().map(move |name| (project.clone(), name))
            });
        let mut muted_workflows: Vec<MutedWorkflow> = Vec::new();
        for (project, name) in earlier.chain(listed) {
            let workflow = MutedWorkflow { project, name };
            if !muted_workflows.contains(&workflow) {
                muted_workflows.push(workflow);
            }
        }
        Self {
            muted: stored.muted,
            muted_workflows,
            muted_projects,
        }
    }
}

/// The runs of a profile whose notices the user can mute together.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize, Serialize)]
#[serde(tag = "kind", rename_all = "camelCase")]
pub(crate) enum Source {
    /// The runs of the workflow name of the project.
    Workflow { project: String, name: String },
    /// The runs of the workflows of the project with the name.
    Project { name: String },
}

impl Notifications {
    /// Reports whether the user muted the notices of the runs of the
    /// workflow name of the project.
    pub(crate) fn mutes(&self, project: &str, name: &str) -> bool {
        self.muted_workflows
            .iter()
            .any(|muted| muted.project == project && muted.name == name)
            || self.muted_projects.iter().any(|muted| muted == project)
    }
}

/// Login preferences affect the window and tray only.
#[derive(Clone, Copy, Debug, Deserialize, Serialize)]
#[serde(default, rename_all = "camelCase")]
pub(crate) struct Startup {
    pub(crate) launch_at_login: bool,
    pub(crate) start_minimized: bool,
}

impl Default for Startup {
    fn default() -> Self {
        Self {
            launch_at_login: true,
            start_minimized: true,
        }
    }
}

/// Whether the app wants the service running. Stop lasts across logins.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Deserialize, Serialize)]
#[serde(rename_all = "lowercase")]
pub(super) enum DesiredState {
    #[default]
    Running,
    Stopped,
}

/// The coordinator choice of Settings.
#[derive(Debug, Default, Deserialize)]
pub(crate) struct Coordinator {
    #[serde(default)]
    pub(crate) enabled: bool,
}

/// The binding of the desktop user (Spec 110, Desktop User).
#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct DesktopUser {
    pub(crate) user_id: String,
    /// Whether setup created the user, whose password is then the browser
    /// password that the app keeps. False, or absent, for an account that
    /// the user brought, whose password the app never changes.
    #[serde(default)]
    pub(crate) created: bool,
}

/// What the host passes the service of the desktop profile.
#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct Profile {
    /// The profile ID that `dagu desktop report` printed, which only the app
    /// reads.
    pub(crate) id: Option<String>,
    /// The profile's config file, which `dagu` reads.
    pub(crate) config_file: Option<String>,
    /// The profile's folders by `paths.*` setting, which `dagu` applies.
    #[serde(default)]
    pub(crate) paths: BTreeMap<String, String>,
    /// Non-secret `DAGU_*` settings, by variable name.
    #[serde(default)]
    pub(super) environment: BTreeMap<String, String>,
    /// Names of the variables whose values the OS keychain keeps.
    #[serde(default)]
    pub(crate) credentials: Vec<String>,
}

impl Settings {
    /// Returns the data folder that the profile records.
    pub(crate) fn data_dir(&self) -> Option<&str> {
        let profile = self.profile.as_ref()?;
        profile.paths.get("paths.data_dir").map(String::as_str)
    }
}

/// Reads the settings file at path. A missing file gives the defaults.
pub(crate) fn read(path: &Path) -> io::Result<Settings> {
    match fs::read(path) {
        Ok(data) => serde_json::from_slice(&data).map_err(|err| unreadable(path, err)),
        Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(Settings::default()),
        Err(err) => Err(unreadable(path, err)),
    }
}

/// Applies change to the settings file at path, keeping every member the
/// host does not know. It writes the file only when change reports that it
/// changed something.
pub(crate) fn update(
    path: &Path,
    change: impl FnOnce(&mut Map<String, Value>) -> bool,
) -> io::Result<()> {
    let _updating = UPDATES.lock().unwrap_or_else(PoisonError::into_inner);
    // The app and the host both update the file; each holds the lock from
    // reading it to replacing it, so that neither drops the other's change.
    let _locked = lock_updates(path)?;
    let mut settings = match fs::read(path) {
        Ok(data) => match serde_json::from_slice(&data).map_err(|err| unreadable(path, err))? {
            Value::Object(settings) => settings,
            _ => return Err(unreadable(path, "not a JSON object")),
        },
        Err(err) if err.kind() == io::ErrorKind::NotFound => Map::new(),
        Err(err) => return Err(unreadable(path, err)),
    };
    if !change(&mut settings) {
        return Ok(());
    }
    let mut data = serde_json::to_vec_pretty(&settings)?;
    data.push(b'\n');
    super::write_private(path, &data)
}

/// Takes the lock beside the settings file at path that orders the updates
/// of all processes, and holds it while the returned file stays open.
fn lock_updates(path: &Path) -> io::Result<File> {
    if let Some(folder) = path.parent() {
        super::os::create_private_dir(folder)?;
    }
    let lock = super::os::private_options()
        .write(true)
        .create(true)
        .truncate(false)
        .open(path.with_extension(LOCK_EXTENSION))?;
    lock.lock()?;
    Ok(lock)
}

/// Records state as the desired state.
pub(super) fn set_desired_state(settings: &mut Map<String, Value>, state: DesiredState) {
    settings.insert(DESIRED_STATE.to_owned(), serde_json::json!(state));
}

/// Saves future startup choices without changing the running service.
pub(crate) fn set_startup(settings: &mut Map<String, Value>, startup: Startup) {
    settings.insert(STARTUP.to_owned(), serde_json::json!(startup));
}

/// Records port as the port of the service.
pub(crate) fn set_port(settings: &mut Map<String, Value>, port: u16) {
    settings.insert(PORT.to_owned(), port.into());
}

/// Records locale as the language of the app's own text.
pub(crate) fn set_locale(settings: &mut Map<String, Value>, locale: &str) {
    settings.insert(LOCALE.to_owned(), locale.into());
}

/// Turns the notifications of the status with key on or off.
pub(crate) fn set_notified(settings: &mut Map<String, Value>, key: &str, on: bool) {
    set_listed(object_in(settings, NOTIFICATIONS), MUTED, key, !on);
}

/// Mutes or unmutes the notifications of the runs of source in the profile
/// with the ID profile, also while another profile runs, or in the running
/// profile without one.
pub(crate) fn set_muted(
    settings: &mut Map<String, Value>,
    profile: Option<&str>,
    source: &Source,
    muted: bool,
) {
    let resting = profile
        .filter(|profile| Some(*profile) != profile_id(settings))
        .map(str::to_owned);
    let mutes = match resting {
        // A profile that does not run keeps its mutes for its next run.
        Some(id) => object_in(object_in(settings, OTHER_PROFILES), &id),
        None => object_in(settings, NOTIFICATIONS),
    };
    // What an earlier version muted moves to the members of projects, so
    // that an unmute leaves no mute of it behind: a workspace becomes the
    // project of its name, and a workflow one of the default project.
    if let Some(Value::Array(workspaces)) = mutes.remove(MUTED_WORKSPACES) {
        for workspace in workspaces.iter().filter_map(Value::as_str) {
            set_listed(mutes, MUTED_PROJECTS, workspace, true);
        }
    }
    if let Some(Value::Array(workflows)) = mutes.remove(MUTED_WORKFLOWS) {
        let listed = object_in(mutes, MUTED_PROJECT_WORKFLOWS);
        for workflow in workflows.iter().filter_map(Value::as_str) {
            set_listed(listed, DEFAULT_PROJECT, workflow, true);
        }
    }
    match source {
        Source::Workflow { project, name } => {
            let listed = object_in(mutes, MUTED_PROJECT_WORKFLOWS);
            set_listed(listed, project, name, muted);
            let names = listed.get(project.as_str()).and_then(Value::as_array);
            if names.is_some_and(Vec::is_empty) {
                listed.remove(project.as_str());
            }
        }
        Source::Project { name } => set_listed(mutes, MUTED_PROJECTS, name, muted),
    }
}

/// Returns the object member of map, which it adds in place of any other
/// value.
fn object_in<'a>(map: &'a mut Map<String, Value>, member: &str) -> &'a mut Map<String, Value> {
    let value = map
        .entry(member)
        .or_insert_with(|| Value::Object(Map::new()));
    if !value.is_object() {
        *value = Value::Object(Map::new());
    }
    match value {
        Value::Object(object) => object,
        _ => unreachable!("the member was made an object"),
    }
}

/// Adds name to the end of the list member of object, or removes it when
/// listed is false.
fn set_listed(object: &mut Map<String, Value>, member: &str, name: &str, listed: bool) {
    let mut names: Vec<String> = object
        .get(member)
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .filter(|listed| *listed != name)
        .map(str::to_owned)
        .collect();
    if listed {
        names.push(name.to_owned());
    }
    object.insert(member.to_owned(), names.into());
}

/// Records whether the service runs the coordinator.
pub(crate) fn set_coordinator(settings: &mut Map<String, Value>, enabled: bool) {
    let coordinator = settings
        .entry(COORDINATOR)
        .or_insert_with(|| Value::Object(Map::new()));
    if !coordinator.is_object() {
        *coordinator = Value::Object(Map::new());
    }
    if let Some(coordinator) = coordinator.as_object_mut() {
        coordinator.insert(ENABLED.to_owned(), enabled.into());
    }
}

/// Stops the service until the next start of the app, as Quit does.
pub(crate) fn stop_for_quit(settings: &mut Map<String, Value>) {
    if settings.get(DESIRED_STATE) == Some(&serde_json::json!(DesiredState::Stopped)) {
        return;
    }
    set_desired_state(settings, DesiredState::Stopped);
    settings.insert(STOPPED_BY_QUIT.to_owned(), true.into());
}

/// Wants the service running again when Quit, or the Stop of an earlier
/// version, stopped it, and clears the record of Quit. It reports whether
/// the service was meant to stay stopped.
pub(crate) fn start_after_quit(settings: &mut Map<String, Value>) -> bool {
    let quit = settings.remove(STOPPED_BY_QUIT) == Some(Value::Bool(true));
    let stopped = settings
        .get(DESIRED_STATE)
        .and_then(|state| serde_json::from_value(state.clone()).ok())
        == Some(DesiredState::Stopped);
    if !quit && !stopped {
        return false;
    }
    set_desired_state(settings, DesiredState::Running);
    true
}

/// Records profile as the desktop profile. The binding of the desktop user
/// names the users folder of a profile, the kept credentials come from its
/// environment, and the muted workflows and projects are its own, so they
/// stay with their profile: when the profile ID changes, the profile before
/// keeps them in `otherProfiles` under its ID, and profile takes back those
/// that it kept there. It returns the profile before, as it was recorded.
pub(crate) fn set_profile(settings: &mut Map<String, Value>, mut profile: Value) -> Option<Value> {
    let id = |profile: &Value| {
        profile
            .get(PROFILE_ID)
            .and_then(Value::as_str)
            .map(str::to_owned)
    };
    let previous = settings.remove(PROFILE);
    let previous_id = previous.as_ref().and_then(id);
    let profile_id = id(&profile);
    if previous_id == profile_id {
        settings.insert(PROFILE.to_owned(), profile);
        return previous;
    }
    let mut others = match settings.remove(OTHER_PROFILES) {
        Some(Value::Object(others)) => others,
        _ => Map::new(),
    };
    let mut kept = Map::new();
    if let Some(binding) = settings.remove(DESKTOP_USER) {
        kept.insert(DESKTOP_USER.to_owned(), binding);
    }
    if let Some(credentials) = previous
        .as_ref()
        .and_then(|previous| previous.get(PROFILE_CREDENTIALS))
        .filter(|credentials| {
            credentials
                .as_array()
                .is_some_and(|names| !names.is_empty())
        })
    {
        kept.insert(PROFILE_CREDENTIALS.to_owned(), credentials.clone());
    }
    if let Some(Value::Object(notifications)) = settings.get_mut(NOTIFICATIONS) {
        for member in PROFILE_MUTES {
            if let Some(names) = notifications.remove(member).filter(|names| match names {
                Value::Array(names) => !names.is_empty(),
                Value::Object(names) => !names.is_empty(),
                _ => false,
            }) {
                kept.insert(member.to_owned(), names);
            }
        }
    }
    if let Some(previous_id) = previous_id
        && !kept.is_empty()
    {
        others.insert(previous_id, Value::Object(kept));
    }
    if let Some(Value::Object(mut kept)) = profile_id.and_then(|id| others.remove(&id)) {
        if let Some(binding) = kept.remove(DESKTOP_USER) {
            settings.insert(DESKTOP_USER.to_owned(), binding);
        }
        if let (Some(credentials), Some(profile)) =
            (kept.remove(PROFILE_CREDENTIALS), profile.as_object_mut())
        {
            profile.insert(PROFILE_CREDENTIALS.to_owned(), credentials);
        }
        for member in PROFILE_MUTES {
            if let Some(names) = kept.remove(member) {
                object_in(settings, NOTIFICATIONS).insert(member.to_owned(), names);
            }
        }
    }
    if !others.is_empty() {
        settings.insert(OTHER_PROFILES.to_owned(), Value::Object(others));
    }
    settings.insert(PROFILE.to_owned(), profile);
    previous
}

/// Returns the ID of the desktop profile that settings record.
pub(super) fn profile_id(settings: &Map<String, Value>) -> Option<&str> {
    settings.get(PROFILE)?.get(PROFILE_ID)?.as_str()
}

/// Records the binding of the desktop user, from a setup or bind (Spec 110,
/// Desktop User), and whether setup created the user.
pub(crate) fn set_desktop_user(
    settings: &mut Map<String, Value>,
    store_id: &str,
    user_id: &str,
    created: bool,
) {
    settings.insert(
        DESKTOP_USER.to_owned(),
        serde_json::json!({"storeId": store_id, "userId": user_id, "created": created}),
    );
}

/// Adds names to the variables of the profile whose values the keychain
/// keeps. It reports whether it added one.
pub(super) fn add_credentials<'a>(
    settings: &mut Map<String, Value>,
    names: impl IntoIterator<Item = &'a str>,
) -> bool {
    let Some(profile) = settings.get_mut(PROFILE).and_then(Value::as_object_mut) else {
        return false;
    };
    let kept = profile
        .entry(PROFILE_CREDENTIALS)
        .or_insert_with(|| Value::Array(Vec::new()));
    if !kept.is_array() {
        *kept = Value::Array(Vec::new());
    }
    let Some(kept) = kept.as_array_mut() else {
        return false;
    };
    let mut added = false;
    for name in names {
        if !kept.iter().any(|kept| kept == name) {
            kept.push(name.into());
            added = true;
        }
    }
    added
}

/// Records port as the port of the service, unless one is recorded.
pub(super) fn keep_first_port(settings: &mut Map<String, Value>, port: u16) -> bool {
    if settings.get(PORT).is_some_and(|port| !port.is_null()) {
        return false;
    }
    settings.insert(PORT.to_owned(), port.into());
    true
}

/// Records fingerprint as the store key fingerprint of data_dir, unless one
/// is recorded for it (Spec 110).
pub(crate) fn keep_store_key(
    settings: &mut Map<String, Value>,
    data_dir: &str,
    fingerprint: &str,
) -> bool {
    let keys = settings
        .entry(STORE_KEYS)
        .or_insert_with(|| Value::Object(Map::new()));
    match keys.as_object_mut() {
        Some(keys) if !keys.contains_key(data_dir) => {
            keys.insert(data_dir.to_owned(), fingerprint.into());
            true
        }
        _ => false,
    }
}

fn unreadable(path: &Path, err: impl Display) -> io::Error {
    io::Error::other(format!(
        "Cannot read Dagu Desktop settings {}: {err}",
        path.display()
    ))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::service::testing::TestDir;

    #[test]
    fn startup_preserves_manual_stop_and_login_defaults() {
        let dir = TestDir::new();
        let path = dir.0.join("settings.json");
        fs::write(&path, r#"{"port":8080,"desiredState":"stopped"}"#).unwrap();
        let previous = read(&path).unwrap();
        assert!(previous.startup.launch_at_login);
        assert!(previous.startup.start_minimized);
        assert_eq!(previous.desired_state, DesiredState::Stopped);

        let mut startup = previous.startup;
        startup.launch_at_login = false;
        update(&path, |settings| {
            set_startup(settings, startup);
            true
        })
        .unwrap();
        let saved = read(&path).unwrap();
        assert!(!saved.startup.launch_at_login);
        assert!(saved.startup.start_minimized);
        assert_eq!(saved.desired_state, DesiredState::Stopped);
        assert_eq!(saved.port, Some(8080));
    }

    #[test]
    fn notifications_turn_off_and_on_by_status() {
        let dir = TestDir::new();
        let path = dir.0.join("settings.json");
        assert!(read(&path).unwrap().notifications.muted.is_empty());

        for (key, on) in [
            ("succeeded", false),
            ("aborted", false),
            ("succeeded", true),
        ] {
            update(&path, |settings| {
                set_notified(settings, key, on);
                true
            })
            .unwrap();
        }
        assert_eq!(read(&path).unwrap().notifications.muted, ["aborted"]);
    }

    /// Returns the notifications that settings hold, as the app reads them.
    fn notifications_of(settings: &Map<String, Value>) -> Notifications {
        serde_json::from_value::<Settings>(Value::Object(settings.clone()))
            .unwrap()
            .notifications
    }

    fn workflow(project: &str, name: &str) -> Source {
        Source::Workflow {
            project: project.to_owned(),
            name: name.to_owned(),
        }
    }

    fn project(name: &str) -> Source {
        Source::Project {
            name: name.to_owned(),
        }
    }

    fn settings_of(value: Value) -> Map<String, Value> {
        value.as_object().unwrap().clone()
    }

    // A run is muted by its workflow or its project, until the user
    // unmutes that one. A workflow's name holds only in its project.
    #[test]
    fn mutes_silence_a_workflow_or_a_project() {
        let mut settings = Map::new();
        set_muted(&mut settings, None, &workflow("data", "etl"), true);
        set_muted(&mut settings, None, &project("ops"), true);
        set_muted(&mut settings, None, &workflow("data", "etl"), true);

        let muted = notifications_of(&settings);
        assert_eq!(
            muted.muted_workflows,
            [MutedWorkflow {
                project: "data".to_owned(),
                name: "etl".to_owned()
            }]
        );
        assert!(muted.mutes("data", "etl"));
        assert!(!muted.mutes(DEFAULT_PROJECT, "etl"));
        assert!(muted.mutes("ops", "report"));
        assert!(!muted.mutes("data", "report"));

        set_muted(&mut settings, None, &workflow("data", "etl"), false);

        let muted = notifications_of(&settings);
        assert!(!muted.mutes("data", "etl"));
        assert!(muted.mutes("ops", "etl"));
        assert_eq!(
            settings[NOTIFICATIONS],
            serde_json::json!({"mutedProjectWorkflows": {}, "mutedProjects": ["ops"]})
        );
    }

    // A workflow that an earlier version muted is one of the default
    // project, which held every workflow then, until the user unmutes it.
    #[test]
    fn a_workflow_muted_earlier_is_of_the_default_project() {
        let mut settings = settings_of(serde_json::json!({"notifications": {
            "mutedWorkflows": ["etl", "report"],
        }}));

        let muted = notifications_of(&settings);
        assert!(muted.mutes(DEFAULT_PROJECT, "etl"));
        assert!(!muted.mutes("ops", "etl"));

        set_muted(
            &mut settings,
            None,
            &workflow(DEFAULT_PROJECT, "etl"),
            false,
        );

        assert_eq!(
            settings[NOTIFICATIONS],
            serde_json::json!({"mutedProjectWorkflows": {"default": ["report"]}})
        );
        let muted = notifications_of(&settings);
        assert!(!muted.mutes(DEFAULT_PROJECT, "etl"));
        assert!(muted.mutes(DEFAULT_PROJECT, "report"));
    }

    // A workspace that an earlier version muted mutes the project that
    // migration made of it, which has its name, until the user unmutes that
    // project.
    #[test]
    fn a_muted_workspace_mutes_its_project() {
        let mut settings = settings_of(serde_json::json!({"notifications": {
            "mutedProjects": ["data"],
            "mutedWorkspaces": ["ops", "data"],
        }}));

        let muted = notifications_of(&settings);
        assert_eq!(muted.muted_projects, ["data", "ops"]);
        assert!(muted.mutes("ops", "etl"));

        set_muted(&mut settings, None, &project("ops"), false);

        assert_eq!(
            settings[NOTIFICATIONS],
            serde_json::json!({"mutedProjects": ["data"]})
        );
        assert!(!notifications_of(&settings).mutes("ops", "etl"));
    }

    #[test]
    fn update_keeps_other_members() {
        let dir = TestDir::new();
        let path = dir.0.join("settings.json");
        let before = r#"{
            "profile": {"configFile": "/config.yaml", "paths": {"paths.data_dir": "/data"}},
            "desktopUser": {"storeId": "store-1", "userId": "user-1"},
            "storeKeys": {"/data": "fingerprint-1"},
            "activeVersion": "3.1.0"
        }"#;
        fs::write(&path, before).unwrap();

        update(&path, |settings| {
            // A recorded fingerprint stays.
            assert!(!keep_store_key(settings, "/data", "fingerprint-2"));
            set_desired_state(settings, DesiredState::Stopped);
            true
        })
        .unwrap();

        let after: Value = serde_json::from_slice(&fs::read(&path).unwrap()).unwrap();
        let mut expected: Value = serde_json::from_str(before).unwrap();
        expected[DESIRED_STATE] = "stopped".into();
        assert_eq!(after, expected);
        assert_eq!(read(&path).unwrap().desired_state, DesiredState::Stopped);

        update(&path, |settings| {
            set_port(settings, 9090);
            set_coordinator(settings, true);
            true
        })
        .unwrap();

        let settings = read(&path).unwrap();
        assert_eq!(settings.port, Some(9090));
        assert!(settings.coordinator.enabled);
        assert_eq!(settings.desktop_user.as_ref().unwrap().user_id, "user-1");
        // A binding that does not say setup created the user counts as bound.
        assert!(!settings.desktop_user.as_ref().unwrap().created);
        assert_eq!(settings.data_dir(), Some("/data"));
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let mode = fs::metadata(&path).unwrap().permissions().mode();
            assert_eq!(mode & 0o777, 0o600);
        }
    }

    // A profile keeps its desktop user, kept credentials, and mutes while
    // another one runs, and takes them back when it runs again.
    #[test]
    fn set_profile_keeps_what_each_profile_had() {
        use serde_json::json;

        let shell = json!({"id": "shell", "configFile": "/shell.yaml"});
        let separate = json!({"id": "separate", "configFile": "/separate.yaml"});
        let mut settings = Map::new();
        set_profile(&mut settings, shell.clone());
        set_desktop_user(&mut settings, "store-1", "user-1", false);
        assert!(add_credentials(&mut settings, ["DAGU_A"]));
        set_notified(&mut settings, "succeeded", false);
        set_muted(&mut settings, None, &workflow("data", "etl"), true);

        set_profile(&mut settings, separate.clone());

        assert_eq!(settings.get(DESKTOP_USER), None);
        assert_eq!(settings[PROFILE], separate);
        // The statuses are the user's own, and the same for every profile.
        assert_eq!(settings[NOTIFICATIONS], json!({"muted": ["succeeded"]}));
        set_desktop_user(&mut settings, "store-2", "user-2", true);
        // A notice of the shell profile mutes its runs, also after the
        // switch.
        set_muted(&mut settings, Some("shell"), &project("ops"), true);
        assert_eq!(settings[NOTIFICATIONS], json!({"muted": ["succeeded"]}));

        set_profile(&mut settings, shell);

        let shell_user = json!({"storeId": "store-1", "userId": "user-1", "created": false});
        assert_eq!(settings[DESKTOP_USER], shell_user);
        assert_eq!(settings[PROFILE]["credentials"], json!(["DAGU_A"]));
        assert_eq!(
            settings[NOTIFICATIONS],
            json!({
                "muted": ["succeeded"],
                "mutedProjectWorkflows": {"data": ["etl"]},
                "mutedProjects": ["ops"],
            })
        );
        assert_eq!(
            settings[OTHER_PROFILES],
            json!({"separate": {"desktopUser": {"storeId": "store-2", "userId": "user-2", "created": true}}})
        );
        let read: Settings = serde_json::from_value(Value::Object(settings.clone())).unwrap();
        assert!(read.keeps_desktop_user("separate"));
        assert!(!read.keeps_desktop_user("shell"));

        set_profile(&mut settings, separate);

        assert_eq!(settings[DESKTOP_USER]["userId"], "user-2");
        assert_eq!(
            settings[OTHER_PROFILES],
            json!({"shell": {
                "desktopUser": shell_user,
                "credentials": ["DAGU_A"],
                "mutedProjectWorkflows": {"data": ["etl"]},
                "mutedProjects": ["ops"],
            }})
        );
    }

    // The service runs whenever the app does: a start of the app undoes
    // Quit, and the Stop of an earlier version too.
    #[test]
    fn start_after_quit_undoes_every_stop() {
        let mut settings = Map::new();
        set_desired_state(&mut settings, DesiredState::Stopped);

        assert!(start_after_quit(&mut settings));
        assert_eq!(settings[DESIRED_STATE], "running");
        assert!(!start_after_quit(&mut settings));

        stop_for_quit(&mut settings);

        assert_eq!(settings[DESIRED_STATE], "stopped");
        assert!(start_after_quit(&mut settings));
        assert_eq!(settings[DESIRED_STATE], "running");
        assert!(!settings.contains_key(STOPPED_BY_QUIT));
    }
}
