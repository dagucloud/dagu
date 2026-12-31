# Spec 110: Desktop Mode

Dagu Desktop is an app that runs Dagu in the background on your own computer and shows it in a window. This spec
defines what you can rely on while the app is installed, and how the `dagu` program works together with it.

## Scope

This spec defines:

- what runs on your computer, where your files are, and what ends a run
- how the `dagu` command and MCP clients work beside the app
- which existing Dagu setups the app can run, and which of their settings and environment variables it uses
- who can reach Dagu, how the window signs in, and what is not protected
- the options, exit codes, files and endpoints of `dagu` that the app relies on

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The MCP endpoint and its tools | [Spec 020](020-mcp-server.md) |
| API keys and what they allow | [Spec 112](112-api-keys-and-service-accounts.md) |
| Schedules | [Spec 063](063-schedule.md) |
| How steps get the `PATH` of your login shell | [Spec 109](109-login-shell-path.md) |
| Sign-in to OAuth connections on a server without a public URL | [Spec 107](107-connections.md#localhost-callbacks) |
| The coordinator, its certificates and the peer token | [Spec 108](108-peer-transport.md) |
| The migration of the data of Dagu v2 | [Spec 102](102-namespaces.md#migration-from-v2) |
| Steps that run in a sandbox | [Spec 117](117-sandbox.md) |

This spec does not cover the look of the window and the menus, notifications, the installers, or how the app checks
an update before it installs it.

## Goal

A person installs an app, opens it, and has a working Dagu.

- **No setup.** The app starts Dagu, keeps it running and signs its window in.
- **Runs do not depend on the app.** You can close the app, stop Dagu or update it. A run in progress goes on.
- **One set of workflows.** The window, the `dagu` command, editors and MCP clients use the same DAGs and history.
- **Private to your computer.** Other devices cannot connect to Dagu.
- **No surprise for other installations.** A Dagu that was installed in another way works the same on a computer
  with the app and on one without it.

## Which part to read

| You want to | Read |
| --- | --- |
| Use Dagu Desktop | [For people who use the app](#for-people-who-use-the-app) |
| Know which settings it reads, run it beside another Dagu, or judge its security | [For administrators](#for-administrators) |
| Change the app, or write a program that talks to the Dagu it runs | [For developers](#for-developers) |

## Terms

- **DAG**: a workflow, written in a YAML file. A **run** is one execution of a DAG.
- **Run in progress**: a run whose process has started, or that a worker has accepted. A run that waits in a queue is
  not in progress.
- **Profile**: the configuration file and the folders that a Dagu process uses. The most important ones are the DAGs
  folder (`paths.dags_dir`), the data folder (`paths.data_dir`) and the users folder (`paths.users_dir`). It is not a
  [runtime profile](070-runtime-profiles.md), which holds variables for runs.
- **Desktop profile**: the profile that Dagu Desktop runs.
- **Desktop service**: the Dagu process that the app keeps running in the background. It is a `dagu start-all`.
- **Desktop CLI**: the `dagu` command that Dagu Desktop installs.
- **Desktop folder**: the folder in which the app keeps its own files.
- **Local socket**: a file through which programs on the same computer talk to a server without using the network.
- **Desktop user**: the Dagu user as whom the window acts.

## For people who use the app

### What runs on your computer

| Part | What it does | When it runs |
| --- | --- | --- |
| The app | Shows the window, and an icon in the menu bar or the tray | While it is open |
| The desktop service | Starts scheduled runs, and serves the web UI and the API | From login to logout. On Linux, from the start of the computer, and also after logout |
| One process for each run | Runs the steps of a DAG | Until the run ends |

All three run as your user account. Each goes on without the one above it.

On Linux, the desktop service needs systemd:

- On a system without systemd services for users, Dagu runs only while the app is open.
- To keep Dagu running after logout, the app turns on the systemd setting called lingering for your account. When
  the system refuses it, Dagu stops at logout.

### Where your files are

Your DAGs, runs and logs are in the desktop profile. On its first start, the app looks for the profile that `dagu` in
your terminal uses. When that profile already holds DAGs, the app asks you to choose:

- **Use this profile.** The app runs the DAGs that you have, with their history.
- **Use a separate profile.** The app starts with an empty profile, and leaves your other files alone.

You can switch between the two later, in the settings of the app.

The app keeps its own files in the Desktop folder:

| System | Desktop folder |
| --- | --- |
| macOS | `~/Library/Application Support/Dagu Desktop` |
| Linux | `~/.local/share/dagu-desktop` |
| Windows | `%LOCALAPPDATA%\Dagu Desktop` |

| In the Desktop folder | What it holds |
| --- | --- |
| `profile/` | The separate profile, with its DAGs and history, if you chose one |
| `settings.json` | The settings of the app. It holds no password and no key |
| `logs/service.log` | The log of the desktop service |
| `bin/` | The `dagu` command that the app installs |

Dagu and the app create these files so that only your account can open them.

**Do not delete the Desktop folder to reset the app:** a separate profile is inside it. When you remove the app, your
DAGs and their history stay, in either profile.

### What happens when you close the window, sleep, sign out or update

| Event | Dagu and its schedules | Runs in progress |
| --- | --- | --- |
| You close the window, or the app crashes | Go on | Go on |
| You quit the app from the menu of its icon | Stop, and stay stopped until the app opens again | Go on |
| You change the port, the coordinator or the profile in the app | Restart | Go on |
| Dagu itself crashes | Restart. After several crashes in a row, the app shows the failure | Go on |
| The computer sleeps | Pause | Pause, and go on after the wake |
| You sign out on macOS or Windows | Stop, and start at the next login | End |
| You sign out on Linux | Go on | Go on |
| You restart the computer or shut it down | Stop, and start at the next login. On Linux, at the next start of the computer | End |
| You update the app | Restart, which takes a few seconds | Go on, with the version that started them |
| You remove the app | Stop | Go on |

- **While Dagu is stopped**, it starts no run. Runs in a queue stay there until Dagu runs again.
- **On a Linux desktop without a tray**, quitting the app does not stop Dagu.
- **Two exceptions.** An agent step in a [managed OpenCode session](067-harness.md#managed-opencode) ends when Dagu
  stops or restarts. A run on a worker ends when the worker cannot reach Dagu for too long.

**Missed schedules.** After a wake, Dagu starts the runs of the current minute, and the runs for a single date and
time that has passed. Other times that it missed, asleep or stopped, run later only for a DAG with
[`catchup_window`](002-yaml-schema.md#root-fields). To hold schedules for a while after each wake, set
`scheduler.wake_hold` in the configuration file.

**Updates that change data.** Some versions of Dagu store their data in a new way. After such an update, Dagu waits
until no run is in progress on your computer, and then changes the data. Until then, it starts no run, and the window
says what it waits for, such as a process of Dagu v2 or disk space, and names the runs and processes. To update without
waiting for runs, choose **Stop 2 runs and update** there, with the number of runs that it names. Dagu stops them as
**Stop** in the web UI does, and lists them in the [report of the migration](102-namespaces.md#report), so that you
can retry them. Runs on workers go on. Runs in a v2 namespace cannot be stopped there: the window names them without
the button.

### Which user you are in the window

You do not sign in to the window. Everything that you do there is done by the desktop user, an administrator of Dagu:

- **When the profile has no users**, the app creates an administrator on the first start. It also creates a password
  for the browser, and keeps it in the keychain of the system.
- **When the profile has users**, the app asks once for the username and password of an administrator.

A change of this user in Dagu counts at once. When the user is disabled or deleted, the window loses its access.

To use a browser, open the address that the settings of the app show, and sign in with the username and password. The
address is `http://127.0.0.1:8080` when port 8080 is free on the first start. Otherwise the app takes another port,
and keeps it. When another program uses this port later, the window still works, but the browser does not.

Some things work differently in the window:

- It has no sign-out, no change of password, and no choice of a remote node. Use a browser for the last two.
- When Dagu restarts, the page loads again by itself. A page with unsaved edits stays, and shows a button to reload.
- A download asks where to save the file.

A profile that uses basic authentication opens only in the browser.

### How to use the `dagu` command beside the app

The app installs a `dagu` command that uses the desktop profile. So you see the same DAGs and runs as in the window:

```text
$ dagu status nightly-backup
```

On macOS and Linux, the app creates the link `~/.local/bin/dagu` when you ask for it. On Windows, the installer puts
`dagu.exe` in the folder `bin` of the Desktop folder, and offers to add that folder to your `PATH`. A `dagu` that you
installed in another way is not replaced.

- **Another profile.** Pass `--dagu-home` or `--config`. The desktop CLI ignores `DAGU_HOME` and the other variables
  that choose folders. When one of them names another folder, the command says so on stderr:

  ```text
  $ DAGU_DATA_DIR=/tmp/other dagu status nightly-backup
  DAGU_DATA_DIR is ignored: this dagu uses the Dagu Desktop profile. Pass --dagu-home or --config to use another profile.
  ...
  $ dagu --dagu-home /tmp/other status nightly-backup
  ...
  ```

- **While Dagu is stopped**, `dagu start` still runs a DAG. `dagu enqueue` puts it in the queue until Dagu runs again.
- **`dagu start-all` fails** while the desktop service runs, because
  [only one of them can serve a profile](#another-dagu-on-the-same-computer).
- **`dagu upgrade` changes nothing.** It fails, and the message says to update from Dagu Desktop.
- **Data that needs an update.** The command then fails and leaves the data as it is, since only the app updates it:

  ```text
  The data in <data folder> needs an update that Dagu Desktop runs. Start Dagu in Dagu Desktop, then try again.
  ```

- **Sandboxes.** The desktop CLI comes without the programs that a
  [sandbox](117-sandbox.md#hosts-that-can-run-a-sandbox) needs.

### How to connect an MCP client

`dagu mcp` connects an MCP client on your computer to the Dagu that runs there. The client starts the command itself.
On macOS and Linux, the app can write this configuration for several clients, with a new API key of the role that you
choose:

```json
{
  "mcpServers": {
    "dagu": {
      "command": "/Users/alice/.local/bin/dagu",
      "args": ["mcp"],
      "env": {"DAGU_MCP_API_KEY": "<an API key>"}
    }
  }
}
```

- **The API key is required.** Each call has the rights of this [key](112-api-keys-and-service-accounts.md), and never
  those of the desktop user.
- **The connection stays on your computer.** `dagu mcp` uses only the local socket. No program that listens on the
  port of Dagu can get the key.
- **Restarts do no harm.** While Dagu is stopped, each call returns the error `Dagu is not running`. Calls work again
  when Dagu is back. The client then has to renew its subscriptions.
- **Any server with a local socket works**, not only the desktop service. See [Giving another server a local
  socket](#giving-another-server-a-local-socket).

## For administrators

### Which profiles the app can run

Dagu Desktop is made for one person on one computer. It does not run a profile that a shared server uses. The first row
that matches decides:

| Profile | Verdict | Message |
| --- | --- | --- |
| The Desktop folder is on a network disk, is open to other accounts, or has a path that is too long | `none` | `Dagu Desktop needs a private folder on a local disk with a short path: <path>` |
| A legacy `admin.yaml` holds settings | `none` | `This profile also reads the legacy <admin.yaml>: move its settings into <config file>` |
| `headless: true` | `none` | `This profile runs without the web UI (headless: true)` |
| `default_execution_mode: distributed` | `none` | `This profile runs workflows on workers (default_execution_mode: distributed)` |
| `public_url` is set | `none` | `This profile is served at a fixed address (public_url)` |
| `auth.oidc.client_url` is set | `none` | `This profile is served at a fixed address (auth.oidc.client_url)` |
| Sign-in with OIDC | `none` | `This profile signs in with OIDC` |
| `ip_access.trusted_proxies` is set | `none` | `This profile trusts proxy addresses (ip_access.trusted_proxies)` |
| `auth.mode: none` | `none` | `This profile has no sign-in (auth.mode: none)` |
| `auth.mode: basic` | `browser` | `This profile uses basic authentication, so it opens in the browser` |
| Built-in authentication, without any user | `window` | |
| Built-in authentication, with an enabled administrator who has a password | `window` | |
| Built-in authentication, with `auth.proxy.enabled: true` | `none` | `This profile signs in only through a trusted proxy` |
| Any other profile | `none` | `No administrator of this profile signs in with a password` |

- `window`: the profile opens in the window and in the browser.
- `browser`: the profile opens only in the browser.
- `none`: the app does not run the profile. It shows the message, and offers a separate profile. The Dagu that serves
  the profile goes on.

The configuration file can change after the app has started to use the profile. When the verdict becomes `none`, the
desktop service does not start again.

### Which settings the app overrides

The desktop service reads the configuration file of the profile. These settings work differently there:

| Setting | In the desktop service |
| --- | --- |
| `host`, `port` | The app chooses them: `127.0.0.1`, and the port from its own settings |
| `coordinator.enabled` | The settings of the app decide. It is off by default |
| `coordinator.host` | With the coordinator on, the service starts only with an address that other devices cannot reach |
| `coordinator.advertise` | Ignored |
| `coordinator.require_tls`, `coordinator.require_token` | Always `true` |
| `peer.cert_file`, `peer.key_file` | With the coordinator on, the service does not start |
| `tunnel.enabled` | With `true`, the service does not start |
| `auth.proxy.enabled` | Always `false` |
| `auth.builtin.initial_admin` | Ignored. The app creates the first administrator |
| `signal_handling` | Ignored. A stop of the service sends no signal to runs and does not wait for them |
| `server.local_socket`, `server.local_socket_user` | Ignored. The service always has a local socket, and the app chooses the user |
| `login_shell_path` | `always` on macOS and Linux |

Other Dagu commands on the same profile, the desktop CLI included, use these settings as usual.

### Which environment variables Dagu gets

The desktop service does not start from your shell. So a variable that you export in a shell file does not simply
reach it. The app reads the variables of your login shell once, when it starts to use the profile of your shell. On
Windows, it reads those of your user account. A separate profile gets none of the `DAGU_*` variables.

| Variable | What happens |
| --- | --- |
| `DAGU_HOME`, and others that choose the configuration file or a folder | The app uses them to find your profile. Later changes have no effect |
| `DAGU_*` variables of other settings | The app stores their values, and passes them to the service |
| `DAGU_*` variables with a credential | The app shows their names. It stores those that you choose in the keychain of the system, and passes them to the service |
| `DAGU_*` variables that Dagu does not know | The app shows their names, and does not pass them |
| `PATH` | Steps get the `PATH` of your login shell. On Windows, they get that of your user account |
| All others, such as `AWS_PROFILE` | On macOS and Linux, they do not reach the service or its runs. Set them in the DAG or in the base config. On Windows, those of your user account reach both |

These `DAGU_*` variables count as credentials:

- the variable of each setting that `dagu config --values` hides
- `DAGU_ENCRYPTION_KEY`, `DAGU_LICENSE` and `DAGU_XLSX_PASSWORD`
- a variable whose value is a URL with a password, such as `https://user:token@example.com/repo.git`

The desktop CLI runs in your terminal, so it does read the `DAGU_*` variables of your shell. Only the ones that choose
the configuration file or a folder are ignored: `DAGU_HOME`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, and the variables of
the settings below `paths`. The runs that the command starts do not get the ignored `DAGU_*` variables either.

### The encryption key

Dagu encrypts the secrets that it stores. The key comes from `DAGU_ENCRYPTION_KEY`, or else from the file
`auth/encryption_key` in the data folder. When there is neither, Dagu creates the file.

A new key cannot read old secrets. So Dagu Desktop remembers which key belongs to a data folder, without storing the
key itself. The desktop service, the desktop CLI and their runs then never replace a lost key. They exit with one of
these messages before they open any secret:

```text
Store key missing for <data folder>: set the key that encrypted it in DAGU_ENCRYPTION_KEY or <key file>
Store key for <data folder> differs from the one Dagu Desktop recorded
```

The first message also appears when the data folder holds encrypted values, but no key was ever recorded or found.

### Another Dagu on the same computer

**When the app starts**, it looks for another Dagu that uses the profile:

- When a server already serves the profile, the app starts no second one. The window shows that server when it has a
  local socket. Otherwise the app gives its address for a browser.
- When there are only signs of another Dagu, such as an installed service, the app asks what to do.
- The app never starts, stops or updates a Dagu that it did not install.

**While the desktop service runs**, another server can start too:

| Another server | Result |
| --- | --- |
| Uses other folders | Both work, each for its own profile |
| Uses the desktop profile, and is `dagu start-all` of the desktop CLI or has a local socket | It exits, because one server already serves the profile |
| Is `dagu server` of the desktop CLI, without a local socket | It starts when its port is free |
| Uses the data folder of the desktop profile, and comes from another installation | It starts. Only one of the two schedulers is active, so no schedule runs twice |

The desktop service itself exits too when a server of your account already serves its profile. [Messages](#messages)
has the text that a refused server prints.

#### Giving another server a local socket

A server that you run without the app can also have a local socket, for example for `dagu mcp`:

| Key | Environment variable | Default | Effect |
| --- | --- | --- | --- |
| `server.local_socket` | `DAGU_SERVER_LOCAL_SOCKET` | `false` | Gives a `dagu start-all` or `dagu server` a local socket |
| `server.local_socket_user` | `DAGU_SERVER_LOCAL_SOCKET_USER` | Not set | The username of the user as whom requests on the socket act when they bring no credential |

- **Without `server.local_socket_user`**, a request on the socket needs a credential, as a request over the network
  does. The same is true when no enabled user has this name.
- `server.local_socket_user` works only with built-in authentication, and only together with `server.local_socket`.
- Only one server with a local socket can serve a profile. A second one exits.
- When the system cannot create the socket, the server works without it and logs `Local socket unavailable: <reason>`.
- The addresses, the sign-in and the other settings of the server stay as they are.

### What is exposed on the network

Nothing that other devices can connect to:

- **The web server** listens on `127.0.0.1`. Only programs on the same computer can open this address.
- **The coordinator** is off by default. When it is on, it also listens only for the same computer.
- **No setting opens them.** With an address that other devices can reach, or with a tunnel, the service exits before
  it listens anywhere.

This is about connections to Dagu. Dagu still opens connections to others: steps do, and so does remote access through
Dagu Cloud. When an administrator turns that on, people reach this Dagu through Dagu Cloud, with the rights that
`cloud.remote_access` allows.

Other accounts of the same computer can open `127.0.0.1` too. They see the sign-in page, and they need a username and
password or an API key, as on any server.

### Who can use the local socket

The window, the menu of the app and `dagu mcp` talk to Dagu through the local socket. **Only programs of your own user
account can use it:**

- On macOS and Linux, the server checks the account of each program that connects. It closes a connection from another
  account before it reads anything, also one from `root`, and logs a warning.
- On Windows, only your account can open the folder of the socket.
- The app and `dagu mcp` also check that the other side is the Dagu of your account and profile, before they send a
  credential.

The user of a request on the socket depends on what the request brings:

| Request | Acts as |
| --- | --- |
| With an `Authorization` header or a `token` query parameter | The owner of that credential, as over the network. A wrong credential gets `401` |
| Without a credential, when the server has a desktop user or `server.local_socket_user` | That user |
| Without a credential, otherwise | Nobody. Public routes answer, and all others get `401` |

- **With `auth.mode: none`**, every route answers.
- **A request with a credential never acts as the desktop user**, also when the credential is wrong.
- **Rights are read for each request.** A user that is disabled or deleted gets `401` at once, and a new role counts at
  once. Open event streams and terminals are checked again every 30 seconds, and close after such a change.
- **Some network rules do not apply on the socket:** the IP allowlist, `allowed_hosts`, CORS, and sign-in through a
  trusted proxy.

### What is not protected

- **Your own programs are trusted.** Every program that runs as you can use the local socket without a password, and
  acts as an administrator of Dagu. This includes the steps of your DAGs and the AI agents that you run.
- **A limited API key does not limit a program on your computer.** A client with a viewer key can do only what a viewer
  can through that key. The same program could also use the socket without the key.
- **Your files are open to your programs.** They can read and change the DAGs, the history and the encryption key file
  in the data folder.
- **Administrators of the computer can do everything.** `root` on macOS and Linux, and administrators on Windows, can
  read your files and run programs as you.
- **The web address is not encrypted.** It is plain HTTP, and it does not leave the computer.

To keep a step away from the socket, and from all files outside its working directory, run it in a
[sandbox](117-sandbox.md#what-a-sandbox-protects-against).

### Workers on the same computer

A worker on the same computer can take runs from the desktop service. Turn the coordinator on in the settings of the
app, and start the worker with:

- the address of the coordinator, which the app shows
- the certificate file `coordinator/peer-ca.crt` in the data folder, as `peer.ca_cert_file`
- the peer token, as `peer.token`. It is the `peer.token` of the profile, or else the content of
  `coordinator/peer-token` in the data folder

The connection is always encrypted, and the coordinator refuses a worker without a credential. The desktop CLI finds
this coordinator without any setting.

## For developers

This part defines what the app, or another program for the same user, can rely on. `<api>` is the path of the REST API:
`/api/v1`, unless `base_path` or `api_base_path` changes it. A command that exits with code 1 prints the reason to
stderr.

### Desktop mode

A `dagu` process is in desktop mode in three cases:

- **Its program belongs to Dagu Desktop.** A file named `desktop-profile` is in the folder of the program. The content
  of the file has no meaning. For a link, the folder of the target counts.
- **It is the desktop service**: a `dagu start-all --lifeline=stdin`, whatever program runs it.
- **It is a run**, or a child of a run, that a process in desktop mode started.

The desktop service, and a program with the marker file, take their profile from the first row that applies:

| Case | Profile |
| --- | --- |
| `--dagu-home` or `--config` is given | The one that these flags name |
| `settings.json` has a `profile` | The desktop profile |
| Neither | The one that any other `dagu` would use |

A run keeps the profile of the process that started it, and passes it to its child runs. A later change of
`settings.json`, the configuration file or the environment moves no run to other folders.

`dagu` finds the Desktop folder from the account of the user in the operating system. `HOME`, `XDG_DATA_HOME` and
`LOCALAPPDATA` do not change it.

### `settings.json`

The app writes this file. A process in desktop mode only reads it, once at its start. Any other `dagu` ignores it.
`dagu` uses these members and ignores the rest:

| Member | Meaning | Read by |
| --- | --- | --- |
| `profile.configFile` | The configuration file of the desktop profile. Required in `profile`. A missing file counts as empty | Desktop CLI, desktop service |
| `profile.paths` | The folders of the desktop profile, by their configuration key. They win over the configuration file. A folder that is not listed comes from the configuration file, or is the default | Desktop CLI, desktop service |
| `desktopUser.storeId`, `desktopUser.userId` | The [desktop user](#the-desktop-user) | Desktop service |
| `storeKeys` | The fingerprint of the encryption key for each data folder. A fingerprint does not reveal the key | Every process in desktop mode |

```json
{
  "profile": {
    "configFile": "/Users/alice/.config/dagu/config.yaml",
    "paths": {
      "paths.dags_dir": "/Users/alice/.config/dagu/dags",
      "paths.data_dir": "/Users/alice/.local/share/dagu/data"
    }
  },
  "desktopUser": {"storeId": "c0b7e5d2f81a4e39", "userId": "7f3a91e0"},
  "storeKeys": {"/Users/alice/.local/share/dagu/data": "<fingerprint>"}
}
```

All paths are absolute. The file can be missing. When it exists but is not valid, the process exits with code 1.

### Starting the desktop service

The app starts the service with this command. The first three flags do not appear in the help of `dagu`:

```text
dagu start-all --lifeline=stdin --launch-id=<id> --report-pipe=<n> --host=127.0.0.1 --port=<port>
```

| Flag | Value |
| --- | --- |
| `--lifeline` | `stdin`. The service runs until its stdin closes. It ignores what it reads there |
| `--launch-id` | An ID that the caller chooses for this start: 1 to 64 letters, digits and `-` |
| `--report-pipe` | The number of a pipe that the service inherits: a file descriptor, or a handle on Windows |
| `--port` | With `0`, the system chooses a free port |

`--launch-id` and `--report-pipe` work only together with `--lifeline=stdin`. The service exits with code 1 when a flag
is wrong, or when it cannot start for a reason in [Messages](#messages).

**The report pipe.** Once the service listens, it writes one line of JSON to the pipe and closes it. It does so before a
[migration wait](#migration-wait) ends. When the service cannot use its data folder, such as one that
[went back to v2](102-namespaces.md#data-that-went-back-to-v2), it writes `{"error": "<message>"}` in its place and
exits with code 1. When the service exits earlier for another reason, the pipe closes without a line. While the service
fails to start, the window of the app shows the message of the last failure, as its menu does.

```json
{"instanceId": "4b3f6f8e-2d1c-4a9e-9f0e-6c5d4b3a2f10", "url": "http://127.0.0.1:8080", "storeKeyFingerprint": "<fingerprint>"}
```

| Field | Value |
| --- | --- |
| `instanceId` | The ID of this process, also in its [health](#health) |
| `url` | The address for a browser, or `null` when the port cannot be used |
| `tcpError` | Why the port cannot be used. Absent otherwise |
| `socketError` | Why there is no local socket. Absent otherwise |
| `storeKeyFingerprint` | The fingerprint of the encryption key. The app records it in `storeKeys` when none is recorded |

When the port is in use, the service goes on with the local socket alone. When there is no local socket, such as on
Windows before version 1803 of Windows 10, it goes on with the port alone. Schedules run in both cases.

**The launch record.** With `--launch-id`, the service writes the file `<key>.<id>.launch.json` to the
[runtime folder](#the-runtime-folder), before it checks whether another server serves the profile. It removes the file
when it exits. A caller that lost track of the service finds its process there:

```json
{"launchId": "<id>", "pid": 4242}
```

### Stopping the desktop service

Close the stdin of the service, or send it a signal to stop. Both have the same effect. When the caller crashes, its
end of the pipe closes, so the service stops too.

1. The service starts no run any more, from any source: schedules, queues, the API, webhooks, MCP, or workers that ask
   for work. A request that would start or queue a run gets `503` with the code `admission_closed` and the message
   `Dagu is stopping and admits no new runs`. Queued runs stay queued.
2. The service stops listening, and exits with code 0. It sends no signal to runs and does not wait for them. They
   finish and record their result as usual.

### The runtime folder

The folder `run` in the Desktop folder holds the files that connect the processes of one user:

| File | Meaning |
| --- | --- |
| `<key>.sock` | The local socket of a profile |
| `<key>.start.lock` | The [start lock](#deciding-whether-to-start-a-server) of a profile |
| `<key>.lock` | Held while a server with a local socket, or a `start-all` in desktop mode, serves the profile |
| `<key>.<launch ID>.launch.json` | A launch record |
| `web-servers/<instance ID>.json` | A [discovery record](#discovery-records) |

`<key>` is the first 16 digits of the profile ID. The **profile ID** is 64 hexadecimal digits, and the same for all
processes that use the same configuration file, DAGs folder, data folder and users folder. `dagu desktop report`, the
health and the discovery records show it.

The folder must belong to the user, be closed to all other accounts, and be on a local disk. A server that needs a local
socket, and `dagu mcp`, otherwise exit with code 1:

```text
Runtime folder <path> must be private to this account
Runtime folder <path> is on a network file system; Dagu Desktop needs a local disk
```

A server that needs no local socket works without the folder, and does not create it.

The path of the socket can have up to 104 bytes on macOS, and 108 bytes on Linux and Windows.

### Discovery records

Every `dagu start-all` and `dagu server`, with or without the app, writes a record while it runs. So a program can
find out which servers exist. The record is in two places:

- **Private**: `web-servers/` in the runtime folder, when that folder exists. Only the user can write it.
- **Shared**: `web-servers/` in the data folder. Other accounts and other hosts may be able to write there. So a
  program must never connect to a server because of a shared record.

```json
{
  "instanceId": "4b3f6f8e-2d1c-4a9e-9f0e-6c5d4b3a2f10",
  "profileId": "3c9e...a41f",
  "version": "3.1.0",
  "host": "alice-mbp",
  "pid": 4242,
  "startedAt": "2026-12-04T09:00:00Z",
  "url": "http://127.0.0.1:8080",
  "basePath": "",
  "apiPath": "/api/v1",
  "localSocket": true,
  "coordinator": "127.0.0.1:50055"
}
```

- `url` is `null` when the server has no web address. `coordinator` is absent when the server runs none.
- `pid` and `startedAt` name the process. The system can give the same process ID to a later program, so compare both.
- A server that was killed leaves its record behind. Treat a record as absent when its process no longer runs. The next
  server on the host removes it.

### Deciding whether to start a server

A program that reads the records in order to start a server or not must hold the start lock from the first read until
its decision. Servers take the same lock while they start and stop, so the records cannot change in between.

The start lock is an exclusive lock on the file `<key>.start.lock`: `flock` on macOS and Linux, and `LockFileEx` over
the first byte on Windows. A server that starts waits for the lock. A server that stops waits for at most 30 seconds.

### Connecting to the local socket

The socket serves HTTP with the same routes as the web address: the web UI, the API, event streams, the terminal and
the MCP endpoint. A client connects in this order:

1. Check that the [runtime folder](#the-runtime-folder) is private.
2. Find the private discovery record of the profile that has `localSocket: true`. Take `apiPath` and `basePath` from
   it, since the server may use other paths than the client.
3. On macOS and Linux, check that the process behind the socket has the same effective user ID.
4. Read `GET <apiPath>/health` without a credential, and compare `profileId`. Send credentials and other requests only
   when it matches.

`GET <api>/auth/me` without a credential then shows which user the socket acts as.

### Health

`GET <api>/health` on the local socket has these additional fields. Over the network, the answer never holds them,
because health needs no credential there.

| Field | Value |
| --- | --- |
| `instanceId` | A new random ID for each start of the server |
| `profileId` | The profile ID |
| `scheduler` | `starting`, `active`, or `standby` while another scheduler works for the same data folder. Absent when the process has no scheduler |
| `activeScheduler` | With `standby`, the host name of the other scheduler, if known |
| `admission` | `open`, or `closed` while the service starts no runs. Only in the desktop service |
| `admissionReason` | With `closed`, the message that a refused request gets |

### Migration wait

Some updates change how Dagu stores its data, such as the [migration from v2](102-namespaces.md#migration-from-v2). In
the desktop service, such a migration cancels no run until the user asks. The service waits until no run is in
progress on the computer, migrates the data, and then starts as usual. A run on a worker does not hold the migration
back, and goes on. A run whose process was killed holds it back until the service sees that the process has ended, as
[Spec 102](102-namespaces.md#first-start) says.

During the wait and the migration, the service starts no run. It answers `GET <api>/health` with `200` and the
progress, the route below on the local socket, and every other request with `503`:

```json
{
  "status": "migrating",
  "instanceId": "4b3f6f8e-2d1c-4a9e-9f0e-6c5d4b3a2f10",
  "profileId": "3c9e...a41f",
  "admission": "closed",
  "admissionReason": "Dagu is migrating state to namespaces; retry later",
  "migration": {
    "phase": "waiting-for-runs",
    "waitingFor": ["nightly-backup:0193f1c2", "etl:0193f1c9"],
    "moved": 0,
    "total": 0
  }
}
```

- `waitingFor` names each run for which the service waits, as `<DAG name>:<run ID>`.
- `migration` has the [phases of a migration from v2](102-namespaces.md#first-start), and a browser gets its page.
- Over the network, the answer holds only `status` and `migration`.
- Stopping the service ends the wait. Nothing is migrated then.
- [`dagu migrate undo`](102-namespaces.md#going-back-to-v2) refuses while the desktop service runs, and says to
  stop Dagu in the app. Once it is stopped, the command works as on a server.
- The desktop CLI and runs do not migrate. They exit with code 1, as in [How to use the `dagu` command beside the
  app](#how-to-use-the-dagu-command-beside-the-app). They do migrate, as [other commands
  do](102-namespaces.md#first-start), when the desktop service can never run on this computer, because its folder
  is on a network disk, is not private or has a path that is too long.

`POST <api>/desktop/migration/stop-runs` makes the waiting migration cancel the runs as a server does: it cancels each
run that it waits for, and waits until their processes end. The [report](102-namespaces.md#report) lists them as
cancelled. The route answers `204`. From then on, health reports `stopping-runs`, and the migration cancels the runs
at its next check. It checks every second.

- Runs on workers go on, as do the runs of `waiting-for-legacy-runs`.
- A run that `dagu` of v2 starts before the data moves, such as from a step of a run in progress, is cancelled too.
  Nothing else starts a run during the wait.
- A second request changes nothing. Nor does a request after the wait, while the data moves.
- It takes no credential: only the OS user who owns the socket can send it.
- Another method gets `405` with `Allow: POST`.
- Only the local socket has the route, and only during the migration. Over TCP the request gets `503`, as any other,
  and after the migration `404`, as a route that does not exist.

### The desktop user

The desktop service accepts one user for requests without a credential. It takes this user from `desktopUser` in
`settings.json`, or from one of the first two routes below. They work only on the local socket of the desktop service,
and only with built-in authentication. Everywhere else they answer `404`.

| Route | Effect |
| --- | --- |
| `POST <api>/desktop/setup` | Creates an administrator when the profile has no users, and makes this user the desktop user |
| `POST <api>/desktop/bind` | Makes an existing, enabled administrator the desktop user |
| `GET <api>/desktop/administrators` | Lists the enabled administrators who have a password, as `{"usernames": ["alice"]}` |

Both `POST` routes take `{"username": "...", "password": "..."}`. They answer `200` with the values that the app records
for the next start:

```json
{"storeId": "c0b7e5d2f81a4e39", "userId": "7f3a91e0", "username": "alice"}
```

| Status | When |
| --- | --- |
| `400` | Setup: the username is not valid, or the password is too weak |
| `401` | Bind: the username or the password is wrong |
| `403` | Setup: the profile already has a user, with `Setup is complete`. Bind: `<username> is not an enabled administrator` |

- The change counts at once. These routes return no token and set no cookie.
- When the answer of a setup got lost, a bind with the same username and password completes it.
- `storeId` names the set of users of a profile. When the users folder is replaced, the recorded user no longer counts,
  and the socket has no desktop user until the next bind.
- The first administrator can only be created this way. In the desktop service, `POST <api>/auth/setup` answers `403`
  with `Set up Dagu in Dagu Desktop`.

### Noticing a restart

A page can stay open while the desktop service restarts or changes its desktop user. The page then has to load again,
because it shows the state of the earlier service or user.

- Each answer to a request that acts as the desktop user has the header `Dagu-Desktop-Generation`. Its value changes
  with each start of the server, and when another user becomes the desktop user.
- A client can send the value back in the same header. When it is no longer the current one, the request gets `401` with
  the code `auth.desktop_session_changed` and the message `Dagu restarted. Reload to continue.`
- A request without the header is served.

The web UI in the window reads `GET <api>/auth/me` first, and sends the value of that answer with every later request.
Outside the window, the web UI does not use the header. `server.local_socket_user` works the same way.

### `dagu desktop report`

This command describes a profile, so that the app can decide what to do with it. It does not appear in the help. It
takes `--dagu-home` and `--config`, and reads the profile as a `dagu` without the app does, also when the program belongs
to Dagu Desktop.

The command only reads. It creates no file and no key, migrates nothing and opens no port.

```json
{
  "profileId": "3c9e...a41f",
  "configFile": "/Users/alice/.config/dagu/config.yaml",
  "paths": {
    "paths.dags_dir": "/Users/alice/.config/dagu/dags",
    "paths.data_dir": "/Users/alice/.local/share/dagu/data"
  },
  "basePath": "",
  "apiPath": "/api/v1",
  "kept": {"DAGU_TZ": "Asia/Tokyo"},
  "credentials": ["DAGU_AUTH_TOKEN_SECRET"],
  "unsupported": ["DAGU_EXPERIMENT"],
  "storeKeyFingerprint": "<fingerprint>",
  "legacySuspendFlagsDir": null,
  "eligibility": {"verdict": "window", "reason": "password-admin", "message": ""}
}
```

| Field | Value |
| --- | --- |
| `configFile`, `paths` | The configuration file and the folders of the profile, as absolute paths. The app can record both in `settings.json` as they are. `paths.executable` is missing. So are `dag_runs_dir`, `dag_run_work_dir`, `queue_dir`, `suspend_flags_dir` and `proc_dir`, unless the configuration sets them |
| `basePath`, `apiPath` | The paths of the web UI and of the API |
| `kept` | The `DAGU_*` variables that set something and hold no credential, with their values |
| `credentials` | The names of the `DAGU_*` variables that hold a [credential](#which-environment-variables-dagu-gets) |
| `unsupported` | The names of all other `DAGU_*` variables |
| `storeKeyFingerprint` | The fingerprint of the encryption key, or `null` without a key. The app records it before the first start |
| `legacySuspendFlagsDir` | A folder of an old version that still suspends DAGs of this profile, or `null`. The app has to copy its files to the folder of `paths.suspend_flags_dir`, or those DAGs are no longer suspended |
| `eligibility` | The verdict and the message of [Which profiles the app can run](#which-profiles-the-app-can-run), and a `reason` for programs |

The values of `reason`, in the order of the rows of that table: `runtime-folder`, `admin-yaml`, `headless`,
`distributed`, `fixed-address` for both addresses, `oidc`, `trusted-proxies`, `no-auth`, `basic-auth`, `setup`,
`password-admin`, `proxy-only` and `no-password-admin`.

The exit code is 0 for every verdict. It is 1 when the configuration has an error. It is also 1 when the report would
show a password, because a `DAGU_*` variable holds a URL with a password and the URL would appear in a path:

```text
<NAME> holds a URL with a password, which the profile would show: remove it from the environment
```

### Copies of `dagu` for runs

An update replaces the program of the desktop service while runs still use it. So a process in desktop mode first copies
its own program to `run-binaries/<SHA-256 of the program>/` in the Desktop folder, and starts runs from the copy.

- A run and all its child runs use the same copy until they end.
- A later start of Dagu removes the copies that no run uses.
- A process that cannot make its copy exits with code 1, before it starts a run.
- When `paths.executable` names another program, runs start from that one.

### Who updates `dagu`

A file named `install-owner` in the folder of the `dagu` program says who installed it. In a macOS app bundle, the file
is in `Contents/Resources`. The app and its installers write one of these values:

| Value | Installed by | Output of `dagu upgrade` |
| --- | --- | --- |
| `desktop` | Dagu Desktop | `Installed with Dagu Desktop. Update from Dagu Desktop.` |
| `managed-copy` | Dagu Desktop, as a copy that it replaces by itself | `Managed by Dagu Desktop. Update from Dagu Desktop.` |
| `apt` | The apt package `dagu-desktop` | `Installed with apt. Update with apt.` |
| `dnf` | The dnf package `dagu-desktop` | `Installed with dnf. Update with dnf.` |

With one of these values, `dagu upgrade` exits with code 1 and changes nothing. The web UI cannot upgrade Dagu either.
Its notice about a new version shows how to update instead of a command, and its `installMethod` is the value. Any
other content has no effect.

### Job objects on Windows

On Windows, a program can put its child processes in a job object, which can end them all together. The desktop service
starts runs outside such a job, so that a run goes on when the service or the app ends.

When the job of the service does not allow this, the service refuses to start runs, with the message
`Run isolation unavailable`. The web UI and the API work, and the health reports `admission: closed`.

### The protocol of `dagu mcp`

`dagu mcp` reads MCP messages from stdin, one JSON-RPC message per line. It sends them to the [MCP
endpoint](020-mcp-server.md#endpoint) of the server with the local socket, and writes the answers to stdout in the same
form. It writes everything else to stderr, and never the API key.

- **MCP version.** The server sees the protocol version that the client uses.
- **After a restart of the server**, the command starts a new session by itself and repeats the request that failed.
- **Exit codes.** It exits with 0 when stdin closes. It exits with 1, before it reads stdin, when `DAGU_MCP_API_KEY` is
  not set or the runtime folder is not private.

A request that does not reach the server gets a JSON-RPC error with the code `-32000`. The command goes on, so later
requests can succeed:

| Message | Cause |
| --- | --- |
| `Dagu is not running` | No server with a local socket serves the profile |
| `The local socket <path> belongs to another account` | The process behind the socket has another user |
| `The local socket <path> belongs to another profile` | The server serves another profile |
| `Dagu answered <status>: <reason>` | The server refused the request, for example because the key is wrong. The reason can be missing |

### Dagu versions without desktop mode

An older `dagu` ignores all files of this spec. It writes no discovery record and takes no lock, so the app has to look
for other signs of it. Desktop mode does not change how users and runs are stored.

## Messages

These messages appear when a process does not start. The process exits with code 1. [The encryption
key](#the-encryption-key) and [The runtime folder](#the-runtime-folder) list the messages about a wrong key or folder.

| Message | What to do |
| --- | --- |
| `This profile cannot run in Dagu Desktop: <message>` | Change the setting that the message names, or use a separate profile. See [Which profiles the app can run](#which-profiles-the-app-can-run) |
| `Another Dagu serves this profile (process <pid>)` | Use the server that runs, or stop it first. The process ID can be missing |
| `Dagu Desktop serves only on this computer: <key> is <value>` | Remove the setting that `<key>` names |
| `Dagu Desktop runs the coordinator with built-in TLS only: remove peer.cert_file and peer.key_file` | Remove both settings, or turn the coordinator off |
| `Cannot read Dagu Desktop settings <path>: <error>` | Repair `settings.json` in the Desktop folder |
| `DAGU_MCP_API_KEY is not set` | Give `dagu mcp` an API key |
