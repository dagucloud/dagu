// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! The Dagu profile that Dagu Desktop takes on: as `dagu desktop report`
//! prints it, run with the environment of the user's login session, and
//! what the app records of it before the service first starts (RFC 033
//! §Profile resolution, Spec 110 Profile Report).

use std::collections::BTreeMap;
use std::ffi::OsString;
use std::fs::{self, File};
use std::io::{self, Write};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

use serde::Deserialize;
use serde_json::{Value, json};

use crate::i18n::{t, tf};
use crate::service::{self, settings};

/// The `paths.*` settings that the app reads.
pub(super) const DATA_DIR: &str = "paths.data_dir";
pub(super) const DAGS_DIR: &str = "paths.dags_dir";
const NAMESPACES_DIR: &str = "paths.namespaces_dir";
/// The setting of the folder of namespaces while they are off.
const PROJECTS_DIR: &str = "paths.projects_dir";
const SUSPEND_FLAGS_DIR: &str = "paths.suspend_flags_dir";
/// The folder of suspend flags in the data folder, unless the profile sets
/// `paths.suspend_flags_dir`.
const SUSPEND_FOLDER: &str = "suspend";
const SUSPEND_FLAG_EXTENSION: &str = "suspend";
const WORKFLOW_EXTENSIONS: [&str; 2] = ["yaml", "yml"];
/// The folder in the Desktop folder that holds the separate profile, as its
/// `DAGU_HOME`.
const SEPARATE_PROFILE: &str = "profile";
/// The variable of the home folder, where the report resolves relative paths
/// as the login shell does.
#[cfg(unix)]
const HOME: &str = "HOME";
#[cfg(windows)]
const HOME: &str = "USERPROFILE";
/// A profile ID is the hexadecimal SHA-256 of the profile.
const PROFILE_ID_LENGTH: usize = 64;

/// What `dagu desktop report` prints of a profile, with the values of the
/// credentials it names. It has no Debug, which would show them.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
pub(super) struct Report {
    pub(super) profile_id: String,
    config_file: String,
    /// The profile's folders by `paths.*` setting.
    pub(super) paths: BTreeMap<String, String>,
    /// The non-secret `DAGU_*` settings of the environment, by variable name.
    #[serde(default)]
    kept: BTreeMap<String, String>,
    /// The names of the `DAGU_*` variables of the environment that carry
    /// credentials.
    #[serde(default)]
    credentials: Vec<String>,
    /// The names of the other `DAGU_*` variables of the environment, which
    /// the profile leaves out.
    #[serde(default)]
    pub(super) unsupported: Vec<String>,
    /// The values of the credentials in the environment that the report ran
    /// with, by variable name, which only the host gets, to keep them.
    #[serde(skip)]
    pub(super) credential_values: BTreeMap<String, String>,
    store_key_fingerprint: Option<String>,
    /// A folder of legacy suspend flags that the profile reads, which a
    /// desktop profile does not.
    legacy_suspend_flags_dir: Option<String>,
    pub(super) eligibility: Eligibility,
}

/// Whether Dagu Desktop can run the profile (Spec 110, Eligibility).
#[derive(Debug, Deserialize)]
pub(super) struct Eligibility {
    pub(super) verdict: Verdict,
    /// The condition that decided the verdict.
    #[serde(default)]
    pub(super) reason: String,
    /// Why the profile does not open in the window, empty when it does.
    #[serde(default)]
    pub(super) message: String,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "lowercase")]
pub(super) enum Verdict {
    /// Dagu Desktop runs it, and the window and the browser show it.
    Window,
    /// Dagu Desktop runs it, and only the browser shows it.
    Browser,
    /// It stays with its existing service.
    None,
}

/// Returns the profile of the user's login session: the one that the
/// bundled `dagu` resolves in the environment of a login shell, or on
/// Windows of the registry.
pub(super) fn login_profile() -> Result<Report, String> {
    let env = service::environment::login_environment()
        .map_err(|err| tf("import.cannotReadShell", &[("err", &err)]))?;
    report(&service::bundled_dagu()?, &env, None)
}

/// Returns a separate, empty profile in the Desktop folder desktop, which
/// takes no `DAGU_*` setting from the environment.
pub(super) fn separate_profile(desktop: &Path) -> Result<Report, String> {
    let home = desktop.join(SEPARATE_PROFILE);
    service::create_private_dir(&home).map_err(|err| {
        tf(
            "import.cannotCreate",
            &[("path", &home.display()), ("err", &err)],
        )
    })?;
    let env: Vec<_> = std::env::vars_os()
        .filter(|(name, _)| !service::is_dagu_variable(name))
        .collect();
    report(&service::bundled_dagu()?, &env, Some(&home))
}

/// Records report as the desktop profile in the settings file of the
/// Desktop folder desktop, with the fingerprint of its store key, and
/// returns the profile it replaced, as it was recorded. It first copies the
/// legacy suspend flags of the profile into its suspend flags folder, so
/// that the workflows they suspend stay suspended.
pub(super) fn record(desktop: &Path, report: &Report) -> Result<Option<Value>, String> {
    if let Some(legacy) = &report.legacy_suspend_flags_dir {
        let flags = report.suspend_flags_dir()?;
        copy_suspend_flags(Path::new(legacy), &flags).map_err(|err| {
            tf(
                "import.cannotCopyFlags",
                &[("path", &legacy), ("err", &err)],
            )
        })?;
    }
    let profile = json!({
        "id": report.profile_id,
        "configFile": report.config_file,
        "paths": report.paths,
        "environment": report.kept,
    });
    let mut previous = None;
    settings::update(&service::settings_file(desktop), |settings| {
        previous = settings::set_profile(settings, profile);
        if let (Some(data_dir), Some(fingerprint)) = (
            report.paths.get(DATA_DIR),
            report.store_key_fingerprint.as_deref(),
        ) {
            settings::keep_store_key(settings, data_dir, fingerprint);
        }
        true
    })
    .map_err(|err| err.to_string())?;
    Ok(previous)
}

/// Reports whether id is a profile ID.
pub(super) fn is_profile_id(id: &str) -> bool {
    id.len() == PROFILE_ID_LENGTH && id.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// Reports whether the folders paths, by `paths.*` setting, are those of
/// the separate profile of the Desktop folder desktop.
pub(super) fn is_separate(desktop: &Path, paths: &BTreeMap<String, String>) -> bool {
    paths
        .get(DATA_DIR)
        .is_some_and(|data| Path::new(data).starts_with(desktop.join(SEPARATE_PROFILE)))
}

/// Reports whether the folder, or a folder in it, holds a workflow file.
/// Hidden folders do not count.
fn holds_workflows(folder: &Path) -> bool {
    let Ok(entries) = fs::read_dir(folder) else {
        return false;
    };
    entries.filter_map(Result::ok).any(|entry| {
        let path = entry.path();
        // A link is not followed, so no folder is read twice.
        match entry.file_type() {
            Ok(kind) if kind.is_dir() => {
                !entry.file_name().as_encoded_bytes().starts_with(b".") && holds_workflows(&path)
            }
            // Dagu matches the extension in any letter case.
            Ok(_) => path.extension().is_some_and(|ext| {
                WORKFLOW_EXTENSIONS
                    .iter()
                    .any(|known| ext.eq_ignore_ascii_case(known))
            }),
            Err(_) => false,
        }
    })
}

impl Report {
    /// Returns the folder of the profile's workflows that holds one: the
    /// DAGs folder of the default namespace, or the folder of the other
    /// namespaces (Spec 102).
    pub(super) fn workflow_folder(&self) -> Option<&str> {
        [DAGS_DIR, NAMESPACES_DIR, PROJECTS_DIR]
            .into_iter()
            .filter_map(|setting| self.paths.get(setting))
            .map(String::as_str)
            .find(|folder| holds_workflows(Path::new(folder)))
    }

    /// Returns the folder of the profile's suspend flags.
    fn suspend_flags_dir(&self) -> Result<PathBuf, String> {
        if let Some(flags) = self.paths.get(SUSPEND_FLAGS_DIR) {
            return Ok(PathBuf::from(flags));
        }
        self.paths
            .get(DATA_DIR)
            .map(|data| Path::new(data).join(SUSPEND_FOLDER))
            .ok_or_else(|| t("import.noDataFolder").to_owned())
    }
}

/// Runs `dagu desktop report` with env as its whole environment, and with
/// home as its `--dagu-home` when given, and returns the profile it prints.
fn report(
    dagu: &Path,
    env: &[(OsString, OsString)],
    home: Option<&Path>,
) -> Result<Report, String> {
    let mut command = Command::new(dagu);
    command
        .args(["desktop", "report"])
        .env_clear()
        .envs(env.iter().map(|(name, value)| (name, value)))
        .stdin(Stdio::null());
    if let Some(home) = home {
        command.arg("--dagu-home").arg(home);
    }
    if let Some((_, folder)) = env.iter().find(|(name, _)| name == HOME) {
        command.current_dir(folder);
    }
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        use windows_sys::Win32::System::Threading::CREATE_NO_WINDOW;
        command.creation_flags(CREATE_NO_WINDOW);
    }
    let output = command.output().map_err(|err| {
        tf(
            "import.cannotRun",
            &[("path", &dagu.display()), ("err", &err)],
        )
    })?;
    if !output.status.success() {
        return Err(tf(
            "import.cannotReadProfile",
            &[("err", &String::from_utf8_lossy(&output.stderr).trim())],
        ));
    }
    let mut report: Report = serde_json::from_slice(&output.stdout)
        .map_err(|err| format!("dagu desktop report printed no profile: {err}"))?;
    if !is_profile_id(&report.profile_id) {
        return Err("dagu desktop report printed an invalid profile ID.".to_owned());
    }
    report.credential_values = env
        .iter()
        .filter(|(name, _)| {
            report
                .credentials
                .iter()
                .any(|credential| name == credential.as_str())
        })
        .filter_map(|(name, value)| Some((name.to_str()?.to_owned(), value.to_str()?.to_owned())))
        .collect();
    Ok(report)
}

/// Copies each suspend flag of the folder legacy that the folder flags
/// lacks into flags.
fn copy_suspend_flags(legacy: &Path, flags: &Path) -> io::Result<()> {
    let entries = match fs::read_dir(legacy) {
        Ok(entries) => entries,
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(()),
        Err(err) => return Err(err),
    };
    fs::create_dir_all(flags)?;
    for entry in entries {
        let entry = entry?;
        let path = entry.path();
        if entry.file_type()?.is_dir()
            || path
                .extension()
                .is_none_or(|ext| ext != SUSPEND_FLAG_EXTENSION)
        {
            continue;
        }
        let target = flags.join(entry.file_name());
        if target.exists() {
            continue;
        }
        let data = fs::read(&path)?;
        match File::create_new(&target) {
            // An empty flag holds when the suspension began in its time of
            // change, which the copy keeps.
            Ok(mut flag) => {
                flag.write_all(&data)?;
                flag.set_modified(entry.metadata()?.modified()?)?;
            }
            Err(err) if err.kind() == io::ErrorKind::AlreadyExists => {}
            Err(err) => return Err(err),
        }
    }
    Ok(())
}

#[cfg(all(test, unix))]
mod tests {
    use std::os::unix::fs::PermissionsExt;

    use serde_json::Value;

    use super::*;
    use crate::service::testing::TestDir;

    const PROFILE_ID: &str = "3c9e000000000000000000000000000000000000000000000000000000000a41";
    const SECRET: &str = "secret-value-1";

    /// Stands in for `dagu desktop report`: it saves its arguments and
    /// environment, and prints the profile of the folder it runs from.
    const DAGU: &str = r#"#!/bin/sh
folder=$(dirname "$0")
echo "$@" > "$folder/args"
env > "$folder/env"
cat <<EOF
{
  "profileId": "3c9e000000000000000000000000000000000000000000000000000000000a41",
  "configFile": "$folder/config.yaml",
  "paths": {
    "paths.dags_dir": "$folder/dags",
    "paths.data_dir": "$folder/data",
    "paths.projects_dir": "$folder/projects"
  },
  "basePath": "",
  "apiPath": "/api/v1",
  "kept": {"DAGU_TZ": "Asia/Tokyo"},
  "credentials": ["DAGU_AUTH_TOKEN_SECRET"],
  "unsupported": [],
  "storeKeyFingerprint": "fingerprint-1",
  "legacySuspendFlagsDir": "$folder/legacy",
  "eligibility": {"verdict": "window", "reason": "setup", "message": ""}
}
EOF
"#;

    // The import records the profile that the report prints, with the
    // suspend flags it would lose, and no credential of the environment.
    #[test]
    fn report_and_record_the_profile() {
        let dir = TestDir::new();
        let dagu = dir.0.join("dagu");
        fs::write(&dagu, DAGU).unwrap();
        fs::set_permissions(&dagu, fs::Permissions::from_mode(0o755)).unwrap();
        let legacy = dir.0.join("legacy");
        fs::create_dir(&legacy).unwrap();
        fs::write(legacy.join("a.suspend"), "").unwrap();
        let since =
            std::time::SystemTime::UNIX_EPOCH + std::time::Duration::from_secs(1_700_000_000);
        File::options()
            .write(true)
            .open(legacy.join("a.suspend"))
            .unwrap()
            .set_modified(since)
            .unwrap();
        fs::write(legacy.join("b.suspend"), "legacy").unwrap();
        fs::write(legacy.join("notes.txt"), "").unwrap();
        let flags = dir.0.join("data").join("suspend");
        fs::create_dir_all(&flags).unwrap();
        fs::write(flags.join("b.suspend"), "current").unwrap();
        let env = [
            ("PATH", "/usr/bin:/bin"),
            ("DAGU_AUTH_TOKEN_SECRET", SECRET),
        ]
        .map(|(name, value)| (OsString::from(name), OsString::from(value)));
        let home = dir.0.join("home");
        // The binding of another profile's desktop user does not carry over.
        let before = r#"{"profile": {"id": "other"}, "desktopUser": {"storeId": "s", "userId": "u"}, "port": 8080}"#;
        fs::write(dir.0.join("settings.json"), before).unwrap();

        let mut report = report(&dagu, &env, Some(&home)).unwrap();
        record(&dir.0, &report).unwrap();

        let args = fs::read_to_string(dir.0.join("args")).unwrap();
        assert_eq!(
            args.trim(),
            format!("desktop report --dagu-home {}", home.display())
        );
        let seen = fs::read_to_string(dir.0.join("env")).unwrap();
        assert!(seen.contains(&format!("DAGU_AUTH_TOKEN_SECRET={SECRET}")));
        assert_eq!(report.eligibility.verdict, Verdict::Window);
        // The welcome panel may keep the credential; it stays in memory.
        let values = BTreeMap::from([("DAGU_AUTH_TOKEN_SECRET".to_owned(), SECRET.to_owned())]);
        assert_eq!(report.credential_values, values);
        let saved = fs::read_to_string(dir.0.join("settings.json")).unwrap();
        assert!(!saved.contains(SECRET));
        let saved: Value = serde_json::from_str(&saved).unwrap();
        let folder = dir.0.to_str().unwrap();
        assert_eq!(
            saved["profile"],
            json!({
                "id": PROFILE_ID,
                "configFile": format!("{folder}/config.yaml"),
                "paths": {
                    "paths.dags_dir": format!("{folder}/dags"),
                    "paths.data_dir": format!("{folder}/data"),
                    "paths.projects_dir": format!("{folder}/projects")
                },
                "environment": {"DAGU_TZ": "Asia/Tokyo"}
            })
        );
        assert_eq!(
            saved["storeKeys"][format!("{folder}/data")],
            "fingerprint-1"
        );
        assert_eq!(saved.get("desktopUser"), None);
        assert_eq!(saved["port"], 8080);
        assert_eq!(fs::read_to_string(flags.join("a.suspend")).unwrap(), "");
        let copied = fs::metadata(flags.join("a.suspend")).unwrap();
        assert_eq!(copied.modified().unwrap(), since);
        assert_eq!(
            fs::read_to_string(flags.join("b.suspend")).unwrap(),
            "current"
        );
        assert!(!flags.join("notes.txt").exists());
        assert_eq!(report.workflow_folder(), None);
        // The workflows of other namespaces count too (Spec 102).
        let weather = dir.0.join("projects").join("weather");
        fs::create_dir_all(&weather).unwrap();
        fs::write(weather.join("forecast.yaml"), "").unwrap();
        let projects = format!("{folder}/projects");
        assert_eq!(report.workflow_folder(), Some(projects.as_str()));
        // While namespaces are on, the report names their folder anew.
        let namespaces = report.paths.remove(PROJECTS_DIR).unwrap();
        report.paths.insert(NAMESPACES_DIR.to_owned(), namespaces);
        assert_eq!(report.workflow_folder(), Some(projects.as_str()));
        let team = dir.0.join("dags").join("team").join("jobs");
        fs::create_dir_all(&team).unwrap();
        fs::write(team.join("etl.YML"), "").unwrap();
        let dags = format!("{folder}/dags");
        assert_eq!(report.workflow_folder(), Some(dags.as_str()));
        assert!(!is_separate(&dir.0, &report.paths));
        let separate = dir.0.join(SEPARATE_PROFILE).join("data");
        let paths = BTreeMap::from([(DATA_DIR.to_owned(), separate.to_str().unwrap().to_owned())]);
        assert!(is_separate(&dir.0, &paths));
    }
}
