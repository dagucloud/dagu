// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//! MCP setup, a native action of Settings and of the Dagu window (RFC 033
//! §Port, discovery and readiness): the app creates the client's API key
//! over the local socket and writes the client's configuration for the
//! stdio bridge, `dagu mcp` (Spec 110, MCP Bridge). The key goes only to
//! that configuration, never to a page, the settings file, or a log.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, PoisonError};

use jsonc_parser::ParseOptions;
use jsonc_parser::cst::{CstInputValue, CstObject, CstRootNode};
use serde::Serialize;
use serde_json::{Value, json};
use tauri::State;
use toml_edit::{Array, DocumentMut, InlineTable, Item, Table};

use crate::i18n::{t, tf};
use crate::service;
use crate::window::Locator;

/// The roles that a client's key may have (`UserRole` of the REST API).
const ROLES: [&str; 5] = ["viewer", "operator", "developer", "manager", "admin"];
/// The name of Dagu among the servers of a client.
const SERVER: &str = "dagu";
const KEY_VARIABLE: &str = "DAGU_MCP_API_KEY";
/// The arguments of the bridge.
const BRIDGE_ARGS: [&str; 1] = ["mcp"];
const MCP_SERVERS: &str = "mcpServers";
/// The table that holds the servers in the TOML of Codex and Grok Build.
const CODEX_SERVERS: &str = "mcp_servers";

/// Where a path of a client's configuration below the folders of application
/// data starts on Windows, whose folders the user can move out of the home
/// folder.
#[cfg(windows)]
const ROAMING_DATA: &str = "AppData/Roaming";
#[cfg(windows)]
const LOCAL_DATA: &str = "AppData/Local";

#[cfg(target_os = "macos")]
const CLAUDE_DESKTOP_FILES: &[&str] =
    &["Library/Application Support/Claude/claude_desktop_config.json"];
#[cfg(target_os = "linux")]
const CLAUDE_DESKTOP_FILES: &[&str] = &[".config/Claude/claude_desktop_config.json"];
/// The app of the Windows package moves its data out of the package, where
/// Windows kept it at first. Only the app without a package reads the last.
#[cfg(windows)]
const CLAUDE_DESKTOP_FILES: &[&str] = &[
    "AppData/Local/Claude-Data/claude_pzs8sxrjxfjjc/claude_desktop_config.json",
    "AppData/Local/Packages/Claude_pzs8sxrjxfjjc/LocalCache/Roaming/Claude/claude_desktop_config.json",
    "AppData/Roaming/Claude/claude_desktop_config.json",
];
#[cfg(unix)]
const DEVIN_FILE: &str = ".config/devin/mcp_config.json";
#[cfg(windows)]
const DEVIN_FILE: &str = "AppData/Roaming/devin/mcp_config.json";
#[cfg(target_os = "macos")]
const VS_CODE_FOLDER: &str = "Library/Application Support/Code/User";
#[cfg(target_os = "linux")]
const VS_CODE_FOLDER: &str = ".config/Code/User";
#[cfg(windows)]
const VS_CODE_FOLDER: &str = "AppData/Roaming/Code/User";
const COPILOT: &str = "copilot";
/// What releases before VS Code read GitHub Copilot's servers set up for
/// VS Code: a key of this name, and the `dagu` server of VS_CODE_FILE in
/// VS_CODE_FOLDER. Setting up GitHub Copilot retires both, so that VS Code
/// calls Dagu only with that setup's key and role.
const VS_CODE_KEY: &str = "VS Code (Dagu Desktop)";
const VS_CODE_FILE: &str = "mcp.json";
const VS_CODE_SERVERS: &str = "servers";

/// Orders the setups of this process, so that a setup never writes a key
/// that a later one deleted.
static SETTING_UP: Mutex<()> = Mutex::new(());

/// The clients whose configuration Dagu Desktop writes, in the order that
/// the pages list them. Goose and DeepSeek Harness, whose configuration is
/// YAML, are set up from a browser.
static CLIENTS: &[Client] = &[
    Client {
        id: "claude-code",
        name: "Claude Code",
        files: &[".claude.json"],
        folders: &[".claude"],
        format: Format::Json(MCP_SERVERS, Entry::Stdio),
    },
    Client {
        id: "codex",
        name: "Codex",
        files: &[".codex/config.toml"],
        folders: &[".codex"],
        format: Format::CodexToml,
    },
    Client {
        id: "gemini",
        name: "Gemini CLI",
        files: &[".gemini/settings.json"],
        folders: &[".gemini"],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
    // Found by a folder of its own: Gemini CLI makes .gemini too, and the
    // Antigravity app and IDE, which share the file, make others there.
    Client {
        id: "antigravity",
        name: "Antigravity CLI",
        files: &[".gemini/config/mcp_config.json"],
        folders: &[".gemini/antigravity-cli"],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
    Client {
        id: "grok",
        name: "Grok Build",
        files: &[".grok/config.toml"],
        folders: &[".grok"],
        format: Format::CodexToml,
    },
    // VS Code reads the servers of GitHub Copilot CLI too.
    Client {
        id: COPILOT,
        name: "GitHub Copilot",
        files: &[".copilot/mcp-config.json"],
        folders: &[".copilot", VS_CODE_FOLDER],
        format: Format::Json(MCP_SERVERS, Entry::Copilot),
    },
    Client {
        id: "opencode",
        name: "opencode",
        files: &[
            ".config/opencode/opencode.json",
            ".config/opencode/opencode.jsonc",
        ],
        folders: &[".config/opencode"],
        format: Format::Json("mcp", Entry::OpenCode),
    },
    Client {
        id: "qwen",
        name: "Qwen Code",
        files: &[".qwen/settings.json"],
        folders: &[".qwen"],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
    Client {
        id: "kimi",
        name: "Kimi Code",
        files: &[".kimi-code/mcp.json"],
        folders: &[".kimi-code"],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
    Client {
        id: "droid",
        name: "Factory Droid",
        files: &[".factory/mcp.json"],
        folders: &[".factory"],
        format: Format::Json(MCP_SERVERS, Entry::Stdio),
    },
    Client {
        id: "amp",
        name: "Amp",
        files: &[".config/amp/settings.json", ".config/amp/settings.jsonc"],
        folders: &[".config/amp"],
        format: Format::Json("amp.mcpServers", Entry::Plain),
    },
    Client {
        id: "kilo",
        name: "Kilo CLI",
        files: &[
            ".config/kilo/kilo.json",
            ".config/kilo/kilo.jsonc",
            ".config/kilo/opencode.json",
            ".config/kilo/opencode.jsonc",
            ".config/kilo/config.json",
        ],
        folders: &[".config/kilo"],
        format: Format::Json("mcp", Entry::OpenCode),
    },
    Client {
        id: "cline",
        name: "Cline",
        files: &[".cline/data/settings/cline_mcp_settings.json"],
        folders: &[".cline"],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
    // The Kiro IDE and Kiro CLI share the folder and the file.
    Client {
        id: "kiro",
        name: "Kiro",
        files: &[".kiro/settings/mcp.json"],
        folders: &[".kiro"],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
    Client {
        id: "pi",
        name: "pi",
        files: &[".pi/agent/mcp.json"],
        folders: &[".pi/agent"],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
    Client {
        id: "cursor",
        name: "Cursor",
        files: &[".cursor/mcp.json"],
        folders: &[".cursor"],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
    Client {
        id: "claude-desktop",
        name: "Claude Desktop",
        files: CLAUDE_DESKTOP_FILES,
        folders: &[],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
    Client {
        id: "devin",
        name: "Devin Desktop",
        files: &[DEVIN_FILE],
        folders: &[],
        format: Format::Json(MCP_SERVERS, Entry::Plain),
    },
];

/// An MCP client whose configuration Dagu Desktop writes. Settings gets its
/// ID and name.
#[derive(Debug, Serialize)]
pub(crate) struct Client {
    id: &'static str,
    name: &'static str,
    /// The files that may hold its configuration, relative to the home
    /// folder, in the order that the client reads them. It reads those of
    /// the first folder that exists.
    #[serde(skip)]
    files: &'static [&'static str],
    /// The folders that the client makes when it first runs, relative to
    /// the home folder; without any, the folders of its files.
    #[serde(skip)]
    folders: &'static [&'static str],
    #[serde(skip)]
    format: Format,
}

/// How the configuration of a client holds its servers.
#[derive(Debug, Clone, Copy)]
enum Format {
    /// A JSON object whose member of that name holds the servers by name,
    /// each of that shape.
    Json(&'static str, Entry),
    /// The TOML of Codex, which Grok Build takes too.
    CodexToml,
}

/// The shape of a server in a JSON configuration.
#[derive(Debug, Clone, Copy)]
enum Entry {
    /// `command`, `args` and `env`.
    Plain,
    /// The same, with `"type": "stdio"`.
    Stdio,
    /// The same, with `"type": "local"` and `"tools": ["*"]`, which GitHub
    /// Copilot requires to offer any tool of the server.
    Copilot,
    /// The command and its arguments in `command`, with `environment`, as
    /// opencode and Kilo CLI take them.
    OpenCode,
}

/// A client as the Dagu window lists it.
#[derive(Debug, Serialize)]
pub(crate) struct ClientState {
    id: &'static str,
    name: &'static str,
    /// The name of the API key that setup creates for the client, by which
    /// the window follows its calls.
    #[serde(rename = "keyName")]
    key_name: String,
    /// Whether the client ran in the user's account, so that setup can add
    /// Dagu to it.
    found: bool,
    /// Whether its configuration runs the app's `dagu`, which the window
    /// learns from the client's key instead.
    #[serde(skip)]
    set_up: bool,
}

/// A configuration that setup changes, kept as written, comments included.
enum Config {
    Json(CstRootNode),
    Toml(DocumentMut),
}

/// The folders of the user's account that hold the configuration of clients.
struct Account {
    home: PathBuf,
    #[cfg(windows)]
    roaming_data: PathBuf,
    #[cfg(windows)]
    local_data: PathBuf,
}

impl Account {
    /// Returns the account of the user that runs the app.
    fn current() -> Result<Self, String> {
        let unknown = |err: io::Error| tf("error.homeFolder", &[("err", &err)]);
        Ok(Self {
            home: service::account_home().map_err(unknown)?,
            #[cfg(windows)]
            roaming_data: service::roaming_data().map_err(unknown)?,
            #[cfg(windows)]
            local_data: service::local_data().map_err(unknown)?,
        })
    }

    /// Returns the path of relative, a path of the client table.
    fn path(&self, relative: &str) -> PathBuf {
        let relative = Path::new(relative);
        #[cfg(windows)]
        for (start, folder) in [
            (ROAMING_DATA, &self.roaming_data),
            (LOCAL_DATA, &self.local_data),
        ] {
            if let Ok(rest) = relative.strip_prefix(start) {
                return folder.components().chain(rest.components()).collect();
            }
        }
        // The components join with the separator of the system.
        self.home
            .components()
            .chain(relative.components())
            .collect()
    }
}

impl Client {
    /// Returns the file of the client's configuration: of its files in the
    /// first folder that exists, the first that exists, else the first.
    fn file(&self, account: &Account) -> PathBuf {
        let files: Vec<_> = self.files.iter().map(|file| account.path(file)).collect();
        let first = files
            .iter()
            .find(|file| file.parent().is_some_and(Path::is_dir))
            .unwrap_or(&files[0]);
        files
            .iter()
            .find(|file| file.parent() == first.parent() && file.exists())
            .unwrap_or(first)
            .clone()
    }

    /// Reports whether the client ran in account.
    fn found(&self, account: &Account) -> bool {
        if self.folders.is_empty() {
            return self.file(account).parent().is_some_and(Path::is_dir);
        }
        self.folders
            .iter()
            .any(|folder| account.path(folder).is_dir())
    }

    /// Returns the name of the API key that setup creates for the client.
    fn key_name(&self) -> String {
        format!("{} (Dagu Desktop)", self.name)
    }

    /// Returns the configuration in data, or an empty one without data,
    /// which can take Dagu, or why it cannot.
    fn parse(&self, data: Option<&[u8]>) -> Result<Config, String> {
        let data = data.filter(|data| !data.trim_ascii().is_empty());
        match self.format {
            Format::Json(servers, _) => parse_json(data, servers).map(Config::Json),
            Format::CodexToml => parse_toml(data).map(Config::Toml),
        }
    }

    /// Returns the program that Dagu's server runs in the configuration
    /// data.
    fn command(&self, data: &[u8]) -> Option<String> {
        match self.format {
            Format::Json(servers, _) => {
                json_command(&parse_json(Some(data), servers).ok()?, servers)
            }
            Format::CodexToml => {
                let config = parse_toml(Some(data)).ok()?;
                let command = config.get(CODEX_SERVERS)?.get(SERVER)?.get("command")?;
                Some(command.as_str()?.to_owned())
            }
        }
    }
}

impl Entry {
    /// Returns the server that runs the bridge command with key.
    fn server(self, command: &str, key: &str) -> Value {
        let env = json!({KEY_VARIABLE: key});
        match self {
            Entry::Plain => json!({"command": command, "args": BRIDGE_ARGS, "env": env}),
            Entry::Stdio => json!({
                "type": "stdio",
                "command": command,
                "args": BRIDGE_ARGS,
                "env": env,
            }),
            Entry::Copilot => json!({
                "type": "local",
                "command": command,
                "args": BRIDGE_ARGS,
                "env": env,
                "tools": ["*"],
            }),
            Entry::OpenCode => json!({
                "type": "local",
                "command": [command, BRIDGE_ARGS[0]],
                "environment": env,
                "enabled": true,
            }),
        }
    }
}

impl Config {
    /// Adds Dagu as a server of the format format that runs the bridge
    /// command with key, in place of any server of that name.
    fn add(&mut self, format: Format, command: &str, key: &str) {
        match (self, format) {
            (Config::Json(config), Format::Json(servers, entry)) => {
                let server = input(entry.server(command, key));
                // parse_json lets through an object with an object of servers only.
                let Some(servers) = config
                    .object_value()
                    .and_then(|config| config.object_value_or_create(servers))
                else {
                    return;
                };
                match servers.get(SERVER) {
                    Some(dagu) => dagu.set_value(server),
                    None => {
                        servers.append(SERVER, server);
                    }
                }
            }
            (Config::Toml(config), Format::CodexToml) => {
                let mut server = Table::new();
                server.insert("command", toml_edit::value(command));
                server.insert("args", toml_edit::value(Array::from_iter(BRIDGE_ARGS)));
                let mut env = InlineTable::new();
                env.insert(KEY_VARIABLE, key.into());
                server.insert("env", toml_edit::value(env));
                // Without other servers, the file gains only [mcp_servers.dagu].
                let servers = config.entry(CODEX_SERVERS).or_insert_with(|| {
                    let mut servers = Table::new();
                    servers.set_implicit(true);
                    Item::Table(servers)
                });
                // parse_toml lets through a table of either kind only.
                if let Some(servers) = servers.as_inline_table_mut() {
                    servers.insert(SERVER, server.into_inline_table().into());
                } else if let Some(servers) = servers.as_table_mut() {
                    servers.insert(SERVER, Item::Table(server));
                }
            }
            _ => unreachable!("a configuration is parsed in its client's format"),
        }
    }

    fn into_bytes(self) -> Result<Vec<u8>, String> {
        let mut data = match self {
            Config::Json(config) => config.to_string().into_bytes(),
            Config::Toml(config) => config.to_string().into_bytes(),
        };
        if data.last() != Some(&b'\n') {
            data.push(b'\n');
        }
        Ok(data)
    }
}

/// Returns the clients that ran in the user's account, which Settings
/// offers.
pub(crate) fn clients() -> Vec<&'static Client> {
    let Ok(account) = Account::current() else {
        return Vec::new();
    };
    CLIENTS
        .iter()
        .filter(|client| client.found(&account))
        .collect()
}

/// Returns the names of the clients whose configuration runs the bridge of
/// the app's `dagu`, with an API key of the profile that Dagu served when
/// they were set up.
pub(crate) fn set_up_clients() -> Vec<&'static str> {
    read_states()
        .unwrap_or_default()
        .into_iter()
        .filter(|state| state.set_up)
        .map(|state| state.name)
        .collect()
}

/// Returns every client that the app sets up, with whether the user's
/// account has it.
#[tauri::command]
pub(crate) async fn read_mcp_clients() -> Result<Vec<ClientState>, String> {
    read_states()
}

fn read_states() -> Result<Vec<ClientState>, String> {
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    let program = program_path(&desktop, &service::bundled_dagu()?);
    Ok(states_in(&Account::current()?, &program))
}

/// Returns the path of the `dagu` that clients run for source, the app's
/// `dagu`: the copy in the Desktop folder desktop.
#[cfg(unix)]
fn program_path(desktop: &Path, _source: &Path) -> PathBuf {
    super::managed::path(desktop)
}

/// Returns the path of the `dagu` that clients run for source, the app's
/// `dagu`: source, which the installer sets up as the command line tool.
#[cfg(windows)]
fn program_path(_desktop: &Path, source: &Path) -> PathBuf {
    source.to_owned()
}

/// Returns the `dagu` of program_path, once it is there to run.
fn program(desktop: &Path, source: &Path) -> io::Result<PathBuf> {
    #[cfg(unix)]
    super::managed::copy(desktop, source)?;
    let program = program_path(desktop, source);
    fs::metadata(&program)?;
    Ok(program)
}

/// Returns the states of the clients of account, which are set up when their
/// configuration runs program.
fn states_in(account: &Account, program: &Path) -> Vec<ClientState> {
    CLIENTS
        .iter()
        .map(|client| ClientState {
            id: client.id,
            name: client.name,
            key_name: client.key_name(),
            found: client.found(account),
            set_up: fs::read(client.file(account))
                .ok()
                .and_then(|data| client.command(&data))
                .is_some_and(|command| Some(command.as_str()) == program.to_str()),
        })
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
    let desktop =
        service::desktop_folder().map_err(|err| tf("error.desktopFolder", &[("err", &err)]))?;
    set_up(
        &Account::current()?,
        &desktop,
        &service::bundled_dagu()?,
        &locator,
        &client,
        &role,
    )
}

/// Sets up the client id in account, with a key of role that locator
/// creates, to run the `dagu` of program for source, the app's `dagu`, and
/// the Desktop folder desktop.
fn set_up(
    account: &Account,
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
    if !client.found(account) {
        return Err(tf("mcp.notFound", &[("client", &client.name)]));
    }
    let file = linked(client.file(account));
    let unusable = |err: String| tf("mcp.cannotAdd", &[("path", &file.display()), ("err", &err)]);
    let read = || {
        let data = match fs::read(&file) {
            Ok(data) => Some(data),
            Err(err) if err.kind() == io::ErrorKind::NotFound => None,
            Err(err) => return Err(unusable(err.to_string())),
        };
        client.parse(data.as_deref()).map_err(unusable)
    };
    // The configuration is checked before the key exists, so that a file
    // that cannot take Dagu leaves no key behind.
    read()?;
    let command = program(desktop, source).map_err(|err| tf("error.copyDagu", &[("err", &err)]))?;
    let command = command.to_str().ok_or(t("mcp.notUtf8"))?;
    let retires_vs_code = client.id == COPILOT;
    let retired: &[&str] = if retires_vs_code { &[VS_CODE_KEY] } else { &[] };
    let key = locator
        .create_mcp_key(&client.key_name(), role, retired)
        .map_err(|err| {
            tf(
                "mcp.cannotCreateKey",
                &[("client", &client.name), ("err", &err)],
            )
        })?;
    // Read again, so that what the client saved meanwhile stays.
    let mut config = read()?;
    config.add(client.format, command, &key);
    let data = config.into_bytes().map_err(unusable)?;
    // The file holds the key, so only the user may read it. On Windows it
    // has the access of its folder, which other users cannot read.
    service::write_private(&file, &data).map_err(|err| {
        tf(
            "error.cannotWrite",
            &[("path", &file.display()), ("err", &err)],
        )
    })?;
    if retires_vs_code {
        retire_vs_code_server(account, command)?;
    }
    Ok(tf(
        "mcp.ready",
        &[("client", &client.name), ("role", &role)],
    ))
}

/// Returns the file that the link file names, as from a folder of dotfiles,
/// so that a write keeps the link, or file itself when it is no link.
fn linked(file: PathBuf) -> PathBuf {
    // On Windows, canonicalize returns a form of path that users do not know.
    if !file.is_symlink() {
        return file;
    }
    fs::canonicalize(&file).unwrap_or(file)
}

/// Removes the `dagu` server that runs command from VS Code's own servers
/// in account, as an earlier release wrote it. A server of the user's own
/// stays, as does a file that VS Code cannot read either.
fn retire_vs_code_server(account: &Account, command: &str) -> Result<(), String> {
    let file = linked(account.path(VS_CODE_FOLDER).join(VS_CODE_FILE));
    let Some(config) = fs::read(&file)
        .ok()
        .and_then(|data| parse_json(Some(&data), VS_CODE_SERVERS).ok())
    else {
        return Ok(());
    };
    if json_command(&config, VS_CODE_SERVERS).as_deref() != Some(command) {
        return Ok(());
    }
    if let Some(dagu) = config
        .object_value()
        .and_then(|config| config.object_value(VS_CODE_SERVERS))
        .and_then(|servers| servers.get(SERVER))
    {
        dagu.remove();
    }
    let data = Config::Json(config).into_bytes()?;
    service::write_private(&file, &data).map_err(|err| {
        tf(
            "error.cannotWrite",
            &[("path", &file.display()), ("err", &err)],
        )
    })
}

/// Returns the JSON configuration data, which may hold comments and
/// trailing commas, or an empty one without data, with an object or nothing
/// as its member servers, or why it cannot take Dagu.
fn parse_json(data: Option<&[u8]>, servers: &str) -> Result<CstRootNode, String> {
    let text = match data {
        Some(data) => std::str::from_utf8(data).map_err(|err| err.to_string())?,
        None => "{}",
    };
    // Comments and trailing commas only: the clients read the rest as JSON,
    // and an edit keeps a looser text as unreadable as it was.
    let options = ParseOptions {
        allow_comments: true,
        allow_trailing_commas: true,
        allow_loose_object_property_names: false,
        allow_missing_commas: false,
        allow_single_quoted_strings: false,
        allow_hexadecimal_numbers: false,
        allow_unary_plus_numbers: false,
        allow_bare_decimal_point_numbers: false,
        allow_non_finite_numbers: false,
        allow_extended_string_escapes: false,
    };
    let config = CstRootNode::parse(text, &options).map_err(|err| err.to_string())?;
    let Some(object) = config.object_value() else {
        return Err("it is not a JSON object".to_owned());
    };
    // A client takes the last of two members with one name, and an edit
    // changes the first.
    if members_named(&object, servers) > 1 {
        return Err(format!("it has {servers} twice"));
    }
    if object
        .get(servers)
        .is_some_and(|_| object.object_value(servers).is_none())
    {
        return Err(format!("{servers} is not a JSON object"));
    }
    if object
        .object_value(servers)
        .is_some_and(|servers| members_named(&servers, SERVER) > 1)
    {
        return Err(format!("{servers} has {SERVER} twice"));
    }
    Ok(config)
}

/// Returns the program that Dagu's server runs in the JSON configuration
/// config, whose member servers holds its servers.
fn json_command(config: &CstRootNode, servers: &str) -> Option<String> {
    let command = config
        .object_value()?
        .object_value(servers)?
        .object_value(SERVER)?
        .get("command")?
        .value()?;
    // opencode's command holds the arguments after the program.
    let program = match command.as_array() {
        Some(parts) => parts.elements().into_iter().next()?,
        None => command,
    };
    program.as_string_lit()?.decoded_value().ok()
}

/// Returns how many members of object have name.
fn members_named(object: &CstObject, name: &str) -> usize {
    object
        .properties()
        .iter()
        .filter(|member| member.decoded_name().as_deref() == Some(name))
        .count()
}

/// Returns value as a value of a JSON configuration.
fn input(value: Value) -> CstInputValue {
    match value {
        Value::Null => CstInputValue::Null,
        Value::Bool(value) => CstInputValue::Bool(value),
        Value::Number(value) => CstInputValue::Number(value.to_string()),
        Value::String(value) => CstInputValue::String(value),
        Value::Array(values) => CstInputValue::Array(values.into_iter().map(input).collect()),
        Value::Object(members) => CstInputValue::Object(
            members
                .into_iter()
                .map(|(name, value)| (name, input(value)))
                .collect(),
        ),
    }
}

/// Returns the TOML configuration data, or an empty one without data, whose
/// server table is a table where it is there, or why it cannot take Dagu.
fn parse_toml(data: Option<&[u8]>) -> Result<DocumentMut, String> {
    let Some(data) = data else {
        return Ok(DocumentMut::new());
    };
    let text = std::str::from_utf8(data).map_err(|err| err.to_string())?;
    // The error's own text quotes the line, which may hold a key.
    let config: DocumentMut = text.parse().map_err(|err: toml_edit::TomlError| {
        let line = err.span().map_or(0, |span| {
            text.as_bytes()[..span.start.min(text.len())]
                .iter()
                .filter(|byte| **byte == b'\n')
                .count()
                + 1
        });
        format!("{} at line {line}", err.message().trim_end())
    })?;
    if config
        .get(CODEX_SERVERS)
        .is_some_and(|servers| !servers.is_table_like())
    {
        return Err(format!("{CODEX_SERVERS} is not a table"));
    }
    Ok(config)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::service::testing::TestDir;
    use crate::window::testing::{Desktop, PROFILE, Received};

    const KEY: &str = "dagu_secret-key-1";

    impl Account {
        /// Returns an account whose folders are all in home.
        fn of(home: &TestDir) -> Self {
            Self {
                home: home.0.clone(),
                #[cfg(windows)]
                roaming_data: home.0.join(ROAMING_DATA),
                #[cfg(windows)]
                local_data: home.0.join(LOCAL_DATA),
            }
        }
    }

    /// Returns the names of the clients of home that run program.
    fn set_up_names(home: &TestDir, program: &Path) -> Vec<&'static str> {
        states_in(&Account::of(home), program)
            .into_iter()
            .filter(|state| state.set_up)
            .map(|state| state.name)
            .collect()
    }

    /// Sets up the client id in a new home folder whose file path, relative
    /// to it, holds before, and returns the home folder, the `dagu` that the
    /// client runs, and the text that setup wrote.
    fn set_up_file(id: &str, path: &str, before: &str) -> (TestDir, PathBuf, String) {
        let desktop = Desktop::new(PROFILE, api_keys);
        let home = TestDir::new();
        let source = home.0.join("app-dagu");
        fs::write(&source, "dagu").unwrap();
        let config = home.0.join(path);
        fs::create_dir_all(config.parent().unwrap()).unwrap();
        fs::write(&config, before).unwrap();
        set_up(
            &Account::of(&home),
            &desktop.dir.0,
            &source,
            &desktop.locator(),
            id,
            "viewer",
        )
        .unwrap();
        let written = fs::read_to_string(&config).unwrap();
        (home, program_path(&desktop.dir.0, &source), written)
    }

    /// Lists the keys that earlier setups of Cursor and of VS Code made,
    /// deletes them, and creates KEY.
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
                r#"{"apiKeys": [{"id": "old-1", "name": "Cursor (Dagu Desktop)"}, {"id": "k2", "name": "CI"}, {"id": "old-vs-code", "name": "VS Code (Dagu Desktop)"}]}"#,
            )
        } else if head.starts_with("DELETE /api/v1/api-keys/old-1 ")
            || head.starts_with("DELETE /api/v1/api-keys/old-vs-code ")
        {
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
        let program = program_path(&desktop.dir.0, &source);
        assert!(set_up_names(&home, &program).is_empty());

        let told = set_up(
            &Account::of(&home),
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
        // The window follows the key by the name that the app lists.
        let listed = states_in(&Account::of(&home), &program)
            .into_iter()
            .find(|state| state.id == "cursor")
            .unwrap();
        assert_eq!(json!(listed)["keyName"], created["name"]);
        let written: Value = serde_json::from_slice(&fs::read(&config).unwrap()).unwrap();
        assert_eq!(
            written,
            json!({
                "theme": "dark",
                "mcpServers": {
                    "other": {"command": "other"},
                    "dagu": {
                        "command": program.to_str().unwrap(),
                        "args": ["mcp"],
                        "env": {"DAGU_MCP_API_KEY": KEY}
                    }
                }
            })
        );
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let mode = fs::metadata(&config).unwrap().permissions().mode();
            assert_eq!(mode & 0o777, 0o600);
        }
        assert!(!told.contains(KEY), "{told}");
        let settings = fs::read_to_string(desktop.dir.0.join("settings.json")).unwrap();
        assert!(!settings.contains(KEY));
        // A switch of profile names the client, whose key stays with the
        // profile before.
        assert_eq!(set_up_names(&home, &program), ["Cursor"]);
    }

    // VS Code reads GitHub Copilot's servers, so setting up GitHub Copilot
    // retires what an earlier release set up for VS Code: its key, and the
    // server of the app's dagu in VS Code's own file. Other servers stay,
    // one of the user's own named dagu included.
    #[test]
    fn set_up_of_copilot_retires_the_vs_code_setup() {
        let desktop = Desktop::new(PROFILE, api_keys);
        let source = desktop.dir.0.join("app-dagu");
        fs::write(&source, "dagu").unwrap();
        let program = program_path(&desktop.dir.0, &source);
        let other = json!({"command": "other"});
        for (command, kept) in [(program.to_str().unwrap(), false), ("my-dagu", true)] {
            let home = TestDir::new();
            let vs_code = home.0.join(VS_CODE_FOLDER).join(VS_CODE_FILE);
            fs::create_dir_all(vs_code.parent().unwrap()).unwrap();
            let dagu = json!({"type": "stdio", "command": command, "args": ["mcp"]});
            let before = json!({"servers": {"other": other, "dagu": dagu}});
            fs::write(&vs_code, before.to_string()).unwrap();

            set_up(
                &Account::of(&home),
                &desktop.dir.0,
                &source,
                &desktop.locator(),
                COPILOT,
                "viewer",
            )
            .unwrap();

            let heads: Vec<_> = desktop
                .received
                .try_iter()
                .map(|request| request.head.lines().next().unwrap().to_owned())
                .collect();
            assert_eq!(
                heads,
                [
                    "GET /api/v1/api-keys HTTP/1.1",
                    "DELETE /api/v1/api-keys/old-vs-code HTTP/1.1",
                    "POST /api/v1/api-keys HTTP/1.1"
                ]
            );
            let after: Value = serde_json::from_slice(&fs::read(&vs_code).unwrap()).unwrap();
            let left = if kept {
                before
            } else {
                json!({"servers": {"other": other}})
            };
            assert_eq!(after, left, "{command}");
            let copilot: Value =
                serde_json::from_slice(&fs::read(home.0.join(".copilot/mcp-config.json")).unwrap())
                    .unwrap();
            assert_eq!(copilot["mcpServers"]["dagu"]["env"][KEY_VARIABLE], KEY);
        }
    }

    // A configuration that cannot take Dagu as its client reads it stays as
    // it is, and no key is created.
    #[test]
    fn set_up_leaves_an_unreadable_configuration() {
        for before in [
            // Its servers are not an object.
            "// my settings\n{\"mcpServers\": []}",
            // JSON.parse refuses a missing comma.
            "{\"theme\": \"dark\" \"mcpServers\": {}}",
            // The client reads the last of two members, an edit the first.
            "{\"mcpServers\": {}, \"mcpServers\": {}}",
            "{\"mcpServers\": {\"dagu\": {}, \"dagu\": {}}}",
        ] {
            let desktop = Desktop::new(PROFILE, api_keys);
            let home = TestDir::new();
            fs::create_dir(home.0.join(".claude")).unwrap();
            let config = home.0.join(".claude.json");
            fs::write(&config, before).unwrap();

            let err = set_up(
                &Account::of(&home),
                &desktop.dir.0,
                &home.0.join("app-dagu"),
                &desktop.locator(),
                "claude-code",
                "viewer",
            )
            .unwrap_err();

            assert!(err.starts_with("Cannot add Dagu to"), "{before}: {err}");
            assert_eq!(fs::read_to_string(&config).unwrap(), before);
            assert!(desktop.received.try_recv().is_err(), "{before}");
        }
    }

    // An error about a configuration names the line, never its text, which
    // may hold a key.
    #[test]
    fn set_up_hides_the_text_of_a_broken_configuration() {
        let desktop = Desktop::new(PROFILE, api_keys);
        let home = TestDir::new();
        let config = home.0.join(".codex/config.toml");
        fs::create_dir(config.parent().unwrap()).unwrap();
        fs::write(
            &config,
            "[mcp_servers.dagu]\nenv = { DAGU_MCP_API_KEY = \"old-secret\" }}\n",
        )
        .unwrap();

        let err = set_up(
            &Account::of(&home),
            &desktop.dir.0,
            &home.0.join("app-dagu"),
            &desktop.locator(),
            "codex",
            "viewer",
        )
        .unwrap_err();

        assert!(err.contains("line 2"), "{err}");
        assert!(!err.contains("old-secret"), "{err}");
    }

    // The TOML of Codex and Grok Build keeps its comments and other servers,
    // and gains Dagu.
    #[test]
    fn set_up_adds_dagu_to_toml() {
        let before = "# my model\nmodel = \"o5\"\n\n[mcp_servers.other]\ncommand = \"other\"\n";
        for (id, path, name) in [
            ("codex", ".codex/config.toml", "Codex"),
            ("grok", ".grok/config.toml", "Grok Build"),
        ] {
            let (home, program, written) = set_up_file(id, path, before);

            assert_eq!(
                written,
                format!(
                    "{before}\n[mcp_servers.dagu]\ncommand = {}\nargs = [\"mcp\"]\nenv = {{ DAGU_MCP_API_KEY = \"{KEY}\" }}\n",
                    toml_edit::Value::from(program.to_str().unwrap())
                )
            );
            assert_eq!(set_up_names(&home, &program), [name]);
        }
    }

    // Gemini CLI and the Antigravity app make .gemini too, so only the folder
    // of Antigravity CLI there shows that it ran. The file that it shares with
    // the app keeps its other servers.
    #[test]
    fn set_up_tells_antigravity_from_gemini() {
        let desktop = Desktop::new(PROFILE, api_keys);
        let home = TestDir::new();
        let source = home.0.join("app-dagu");
        fs::write(&source, "dagu").unwrap();
        let config = home.0.join(".gemini/config/mcp_config.json");
        fs::create_dir_all(config.parent().unwrap()).unwrap();
        let other = json!({"serverUrl": "https://example.com/mcp"});
        fs::write(&config, json!({"mcpServers": {"other": other}}).to_string()).unwrap();
        let set_up_antigravity = || {
            set_up(
                &Account::of(&home),
                &desktop.dir.0,
                &source,
                &desktop.locator(),
                "antigravity",
                "viewer",
            )
        };

        set_up_antigravity().unwrap_err();
        assert!(desktop.received.try_recv().is_err());

        fs::create_dir(home.0.join(".gemini/antigravity-cli")).unwrap();
        set_up_antigravity().unwrap();
        let written: Value = serde_json::from_slice(&fs::read(&config).unwrap()).unwrap();
        assert_eq!(written["mcpServers"]["other"], other);
        assert_eq!(written["mcpServers"]["dagu"]["env"][KEY_VARIABLE], KEY);
    }

    // The file that Kimi Code reads keeps its other servers, and gains Dagu.
    #[test]
    fn set_up_adds_dagu_to_kimi() {
        let other = json!({"command": "other"});
        let before = json!({"mcpServers": {"other": other}}).to_string();
        let (home, program, written) = set_up_file("kimi", ".kimi-code/mcp.json", &before);

        let dagu = json!({"command": program, "args": ["mcp"], "env": {KEY_VARIABLE: KEY}});
        assert_eq!(
            serde_json::from_str::<Value>(&written).unwrap(),
            json!({"mcpServers": {"other": other, "dagu": dagu}})
        );
        assert_eq!(set_up_names(&home, &program), ["Kimi Code"]);
    }

    // opencode runs the bridge from a command line of program and
    // arguments, in the file that it reads first, whose comments and
    // trailing commas stay.
    #[test]
    fn set_up_adds_dagu_to_opencode() {
        let before = "{\n  // my theme\n  \"theme\": \"dark\",\n}\n";
        let (home, program, written) =
            set_up_file("opencode", ".config/opencode/opencode.jsonc", before);

        assert_eq!(
            written,
            format!(
                r#"{{
  // my theme
  "theme": "dark",
  "mcp": {{
    "dagu": {{
      "command": [{}, "mcp"],
      "enabled": true,
      "environment": {{
        "DAGU_MCP_API_KEY": "{KEY}"
      }},
      "type": "local"
    }}
  }},
}}
"#,
                json!(program)
            )
        );
        assert!(!home.0.join(".config/opencode/opencode.json").exists());
        assert_eq!(set_up_names(&home, &program), ["opencode"]);
    }

    // Claude Desktop leaves its earlier folders behind when it moves its
    // data, so an old configuration never hides the folder that it reads.
    #[cfg(windows)]
    #[test]
    fn claude_desktop_reads_the_newest_folder() {
        let home = TestDir::new();
        let account = Account::of(&home);
        let client = CLIENTS
            .iter()
            .find(|client| client.id == "claude-desktop")
            .unwrap();
        assert!(!client.found(&account));

        for path in CLAUDE_DESKTOP_FILES.iter().rev() {
            let file = account.path(path);
            fs::create_dir_all(file.parent().unwrap()).unwrap();
            assert!(client.found(&account));
            assert_eq!(client.file(&account), file);
            fs::write(&file, "{}").unwrap();
        }
    }

    // The user can move the folder of roaming data, as to a network share.
    #[cfg(windows)]
    #[test]
    fn path_follows_a_moved_data_folder() {
        let home = TestDir::new();
        let moved = TestDir::new();
        let account = Account {
            roaming_data: moved.0.clone(),
            ..Account::of(&home)
        };

        assert_eq!(
            account.path(DEVIN_FILE),
            moved.0.join("devin").join("mcp_config.json")
        );
    }
}
