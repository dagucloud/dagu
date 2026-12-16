// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! MCP setup, a native action of Settings (RFC 033 §Port, discovery and
//! readiness): the app creates the client's API key over the local socket
//! and writes the client's configuration for the stdio bridge, `dagu mcp`
//! (Spec 110, MCP Bridge). The key goes only to that configuration, never
//! to the page, the settings file, or a log.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, PoisonError};

use serde::Serialize;
use serde_json::{Map, Value, json};
use tauri::State;

use crate::i18n::{t, tf};
use crate::service;
use crate::window::Locator;

/// The roles that a client's key may have (`UserRole` of the REST API).
const ROLES: [&str; 5] = ["viewer", "operator", "developer", "manager", "admin"];
/// The name of Dagu among the servers of a client.
const SERVER: &str = "dagu";
const KEY_VARIABLE: &str = "DAGU_MCP_API_KEY";
const MCP_SERVERS: &str = "mcpServers";

#[cfg(target_os = "macos")]
const CLAUDE_DESKTOP_FILE: &str = "Library/Application Support/Claude/claude_desktop_config.json";
#[cfg(not(target_os = "macos"))]
const CLAUDE_DESKTOP_FILE: &str = ".config/Claude/claude_desktop_config.json";
#[cfg(target_os = "macos")]
const VS_CODE_FILE: &str = "Library/Application Support/Code/User/mcp.json";
#[cfg(not(target_os = "macos"))]
const VS_CODE_FILE: &str = ".config/Code/User/mcp.json";

/// Orders the setups of this process, so that a setup never writes a key
/// that a later one deleted.
static SETTING_UP: Mutex<()> = Mutex::new(());

/// The clients whose configuration Dagu Desktop writes.
static CLIENTS: [Client; 4] = [
    Client {
        id: "claude-code",
        name: "Claude Code",
        file: ".claude.json",
        folder: Some(".claude"),
        servers: MCP_SERVERS,
        typed: true,
    },
    Client {
        id: "claude-desktop",
        name: "Claude Desktop",
        file: CLAUDE_DESKTOP_FILE,
        folder: None,
        servers: MCP_SERVERS,
        typed: false,
    },
    Client {
        id: "cursor",
        name: "Cursor",
        file: ".cursor/mcp.json",
        folder: None,
        servers: MCP_SERVERS,
        typed: false,
    },
    Client {
        id: "vscode",
        name: "VS Code",
        file: VS_CODE_FILE,
        folder: None,
        servers: "servers",
        typed: true,
    },
];

/// An MCP client whose configuration Dagu Desktop writes. The page gets its
/// ID and name.
#[derive(Debug, Serialize)]
pub(crate) struct Client {
    id: &'static str,
    name: &'static str,
    /// Its configuration file, relative to the home folder.
    #[serde(skip)]
    file: &'static str,
    /// The folder that the client makes when it first runs, relative to the
    /// home folder, when it is not the folder of the configuration file.
    #[serde(skip)]
    folder: Option<&'static str>,
    /// The member of the configuration that holds the servers by name.
    #[serde(skip)]
    servers: &'static str,
    /// Whether a server names its transport.
    #[serde(skip)]
    typed: bool,
}

impl Client {
    fn file(&self, home: &Path) -> PathBuf {
        home.join(self.file)
    }

    /// Returns the folder that the client makes when it first runs.
    fn folder(&self, home: &Path) -> PathBuf {
        match self.folder {
            Some(folder) => home.join(folder),
            None => self.file(home).parent().unwrap_or(home).to_owned(),
        }
    }

    /// Returns the server entry that runs the bridge command with key.
    fn entry(&self, command: &str, key: &str) -> Value {
        let mut entry = json!({
            "command": command,
            "args": ["mcp"],
            "env": {KEY_VARIABLE: key},
        });
        if self.typed {
            entry["type"] = "stdio".into();
        }
        entry
    }
}

/// Returns the clients that ran in the user's account, which the page
/// offers.
pub(crate) fn clients() -> Vec<&'static Client> {
    let Ok(home) = service::account_home() else {
        return Vec::new();
    };
    CLIENTS
        .iter()
        .filter(|client| client.folder(&home).is_dir())
        .collect()
}

/// Returns the names of the clients whose configuration runs the bridge of
/// the app's copy of `dagu`, with an API key of the profile that Dagu
/// served when Settings set them up.
pub(crate) fn set_up_clients() -> Vec<&'static str> {
    match (service::account_home(), service::desktop_folder()) {
        (Ok(home), Ok(desktop)) => set_up_in(&home, &desktop),
        _ => Vec::new(),
    }
}

/// Returns the names of the clients of the home folder home whose
/// configuration runs the copy in the Desktop folder desktop.
fn set_up_in(home: &Path, desktop: &Path) -> Vec<&'static str> {
    let copy = desktop.join(super::FOLDER).join(super::DAGU);
    CLIENTS
        .iter()
        .filter(|client| {
            fs::read(client.file(home))
                .ok()
                .and_then(|data| serde_json::from_slice::<Value>(&data).ok())
                .and_then(|config| {
                    let command = config.get(client.servers)?.get(SERVER)?.get("command")?;
                    Some(command.as_str()? == copy.to_str()?)
                })
                .unwrap_or(false)
        })
        .map(|client| client.name)
        .collect()
}

/// Creates an API key with role for the client id, and adds Dagu to the
/// client's configuration with it. It returns what to tell the user.
#[tauri::command]
pub(crate) async fn set_up_mcp_client(
    locator: State<'_, Arc<Locator>>,
    client: String,
    role: String,
) -> Result<String, String> {
    let home = service::account_home().map_err(|err| tf("error.homeFolder", &[("err", &err)]))?;
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    set_up(
        &home,
        &desktop,
        &service::bundled_dagu()?,
        &locator,
        &client,
        &role,
    )
}

/// Sets up the client id in the home folder home, with a key of role that
/// locator creates, to run the copy of source, the app's `dagu`, in the
/// Desktop folder desktop.
fn set_up(
    home: &Path,
    desktop: &Path,
    source: &Path,
    locator: &Locator,
    id: &str,
    role: &str,
) -> Result<String, String> {
    let _setting_up = SETTING_UP.lock().unwrap_or_else(PoisonError::into_inner);
    let client = CLIENTS
        .iter()
        .find(|client| client.id == id)
        .ok_or(t("mcp.chooseClient"))?;
    if !ROLES.contains(&role) {
        return Err(t("mcp.chooseRole").to_owned());
    }
    let folder = client.folder(home);
    if !folder.is_dir() {
        return Err(format!(
            "{} is not set up on this computer: {} is missing.",
            client.name,
            folder.display()
        ));
    }
    // A link, as from a folder of dotfiles, keeps naming the file.
    let file = client.file(home);
    let file = fs::canonicalize(&file).unwrap_or(file);
    let unusable = |err: String| tf("mcp.cannotAdd", &[("path", &file.display()), ("err", &err)]);
    let read = || {
        let data = match fs::read(&file) {
            Ok(data) => Some(data),
            Err(err) if err.kind() == io::ErrorKind::NotFound => None,
            Err(err) => return Err(unusable(err.to_string())),
        };
        parse(data.as_deref(), client.servers).map_err(unusable)
    };
    // The configuration is checked before the key exists, so that a file
    // that cannot take Dagu leaves no key behind.
    read()?;
    let command =
        super::copy(desktop, source).map_err(|err| tf("error.copyDagu", &[("err", &err)]))?;
    let command = command.to_str().ok_or(t("mcp.notUtf8"))?;
    let key = locator
        .create_mcp_key(&format!("{} (Dagu Desktop)", client.name), role)
        .map_err(|err| {
            tf(
                "mcp.cannotCreateKey",
                &[("client", &client.name), ("err", &err)],
            )
        })?;
    // Read again, so that what the client saved meanwhile stays.
    let mut config = read()?;
    if let Some(servers) = config
        .get_mut(client.servers)
        .and_then(Value::as_object_mut)
    {
        servers.insert(SERVER.to_owned(), client.entry(command, &key));
    }
    let mut data = serde_json::to_vec_pretty(&config).map_err(|err| unusable(err.to_string()))?;
    data.push(b'\n');
    // The file holds the key, so only the user may read it.
    service::write_private(&file, &data).map_err(|err| {
        tf(
            "error.cannotWrite",
            &[("path", &file.display()), ("err", &err)],
        )
    })?;
    Ok(tf(
        "mcp.ready",
        &[("client", &client.name), ("role", &role)],
    ))
}

/// Returns the configuration data, or an empty one without data, with an
/// object as its member servers, or why it cannot take Dagu.
fn parse(data: Option<&[u8]>, servers: &str) -> Result<Map<String, Value>, String> {
    let mut config = match data {
        Some(data) if !data.trim_ascii().is_empty() => match serde_json::from_slice(data) {
            Ok(Value::Object(config)) => config,
            Ok(_) => return Err("it is not a JSON object".to_owned()),
            Err(err) => return Err(err.to_string()),
        },
        _ => Map::new(),
    };
    if !config
        .entry(servers)
        .or_insert_with(|| Value::Object(Map::new()))
        .is_object()
    {
        return Err(format!("{servers} is not a JSON object"));
    }
    Ok(config)
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::PermissionsExt;

    use super::*;
    use crate::service::testing::TestDir;
    use crate::window::testing::{Desktop, PROFILE, Received};

    const KEY: &str = "dagu_secret-key-1";

    /// Lists a key that an earlier setup of Cursor made, deletes it, and
    /// creates KEY.
    fn api_keys(request: &Received) -> Vec<u8> {
        let reply = |status: &str, body: &str| {
            format!(
                "HTTP/1.1 {status}\r\nContent-Length: {}\r\n\r\n{body}",
                body.len()
            )
            .into_bytes()
        };
        let head = request.head.as_str();
        if head.starts_with("GET /api/v1/api-keys ") {
            reply(
                "200 OK",
                r#"{"apiKeys": [{"id": "old-1", "name": "Cursor (Dagu Desktop)"}, {"id": "k2", "name": "CI"}]}"#,
            )
        } else if head.starts_with("DELETE /api/v1/api-keys/old-1 ") {
            reply("204 No Content", "")
        } else if head.starts_with("POST /api/v1/api-keys ") {
            reply(
                "201 Created",
                &format!(r#"{{"apiKey": {{"id": "new-1"}}, "key": "{KEY}"}}"#),
            )
        } else {
            reply("404 Not Found", r#"{"message": "not found"}"#)
        }
    }

    // The key reaches the client's configuration only, which keeps every
    // other member.
    #[test]
    fn set_up_writes_the_key_to_the_client_only() {
        let desktop = Desktop::new(PROFILE, api_keys);
        let home = TestDir::new();
        let source = home.0.join("app-dagu");
        fs::write(&source, "dagu").unwrap();
        let config = home.0.join(".cursor/mcp.json");
        fs::create_dir(config.parent().unwrap()).unwrap();
        fs::write(
            &config,
            r#"{"theme": "dark", "mcpServers": {"other": {"command": "other"}}}"#,
        )
        .unwrap();
        assert!(set_up_in(&home.0, &desktop.dir.0).is_empty());

        let told = set_up(
            &home.0,
            &desktop.dir.0,
            &source,
            &desktop.locator(),
            "cursor",
            "developer",
        )
        .unwrap();

        let requests: Vec<_> = desktop.received.try_iter().collect();
        let heads: Vec<_> = requests
            .iter()
            .map(|request| request.head.lines().next().unwrap())
            .collect();
        assert_eq!(
            heads,
            [
                "GET /api/v1/api-keys HTTP/1.1",
                "DELETE /api/v1/api-keys/old-1 HTTP/1.1",
                "POST /api/v1/api-keys HTTP/1.1"
            ]
        );
        let created: Value = serde_json::from_slice(&requests[2].body).unwrap();
        assert_eq!(created["name"], "Cursor (Dagu Desktop)");
        assert_eq!(created["role"], "developer");
        assert_eq!(created["allowedSurfaces"], json!(["mcp"]));
        let written: Value = serde_json::from_slice(&fs::read(&config).unwrap()).unwrap();
        let copy = desktop.dir.0.join("bin/dagu");
        assert_eq!(
            written,
            json!({
                "theme": "dark",
                "mcpServers": {
                    "other": {"command": "other"},
                    "dagu": {
                        "command": copy.to_str().unwrap(),
                        "args": ["mcp"],
                        "env": {"DAGU_MCP_API_KEY": KEY}
                    }
                }
            })
        );
        let mode = fs::metadata(&config).unwrap().permissions().mode();
        assert_eq!(mode & 0o777, 0o600);
        assert!(!told.contains(KEY), "{told}");
        let settings = fs::read_to_string(desktop.dir.0.join("settings.json")).unwrap();
        assert!(!settings.contains(KEY));
        // A switch of profile names the client, whose key stays with the
        // profile before.
        assert_eq!(set_up_in(&home.0, &desktop.dir.0), ["Cursor"]);
    }

    // A configuration that cannot take Dagu, such as one with comments,
    // stays as it is, and no key is created.
    #[test]
    fn set_up_leaves_an_unreadable_configuration() {
        let desktop = Desktop::new(PROFILE, api_keys);
        let home = TestDir::new();
        fs::create_dir(home.0.join(".claude")).unwrap();
        let config = home.0.join(".claude.json");
        let before = "// my settings\n{}";
        fs::write(&config, before).unwrap();

        let err = set_up(
            &home.0,
            &desktop.dir.0,
            &home.0.join("app-dagu"),
            &desktop.locator(),
            "claude-code",
            "viewer",
        )
        .unwrap_err();

        assert!(err.starts_with("Cannot add Dagu to"), "{err}");
        assert_eq!(fs::read_to_string(&config).unwrap(), before);
        assert!(desktop.received.try_recv().is_err());
    }
}
