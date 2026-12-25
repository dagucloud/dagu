# Spec 110: Desktop Mode

## Status

Partially implemented.

Behavior lands in parts, tracked in #4474. Each part implements the
sections the table names, marks them implemented here, and adds conformance
tests for what the binary shows. The rows of [Messages](#messages) and
[Cases](#cases) land with the section that raises them.

| Sections | Part | Status |
| --- | --- | --- |
| [Desktop Folder](#desktop-folder), [Settings File](#settings-file), [Profile Resolution](#profile-resolution) | D5 | Implemented |
| [Runtime Folder](#runtime-folder), [Profile ID](#profile-id), [Profile Locks](#profile-locks) | D6 | Implemented |
| [Lifeline](#lifeline), with its [Launch Record](#launch-record) and [Report Pipe](#report-pipe), and `admission` of [Health](#health) | D7 | Implemented |
| [Local Socket](#local-socket), and `server.local_socket` of [Socket Opt-In](#socket-opt-in) | D8 | Implemented |
| [Desktop User](#desktop-user), and the stream checks and generation of [Socket Opt-In](#socket-opt-in) | D9 | Implemented |
| [Profile Report](#profile-report), [Eligibility](#eligibility) except its runtime folder row | D10 | Implemented |
| [Service Overrides](#service-overrides), [Socket Opt-In](#socket-opt-in) except its stream checks and generation, the runtime folder row of [Eligibility](#eligibility) | D11 | Implemented |
| [Health](#health), [Discovery Records](#discovery-records), and their part of the [Start Lock](#start-lock) | D12 | Implemented |
| [Run Binaries](#run-binaries), [Run Folders](#run-folders) | D13 | Implemented |
| [Install Ownership](#install-ownership) | D14 | Implemented |
| [Store Key](#store-key) | D15 | Implemented |
| [Migration Wait](#migration-wait) | D16 | Implemented |
| [Web UI in a Desktop Session](#web-ui-in-a-desktop-session) | D17 | Implemented |
| [MCP Bridge](#mcp-bridge) | D18 | Implemented |
| [Coordinator](#coordinator) | D20 | Implemented |
| [Windows Run Isolation](#windows-run-isolation) | D21 | Implemented |

Until a part lands, its flags, keys, files, routes, and fields have no
effect, and Dagu behaves as it does without this spec.

## Scope

This spec defines what the `dagu` binary does for Dagu Desktop: the
sections that the [Status](#status) table names, from profile resolution
to run isolation on Windows, and their failure messages.

This spec does not define:

- the Dagu Desktop app: its window, tray, Settings, first launch, startup
  decision, service registration, updates, and packaging (RFC 033), the
  members of `settings.json` that the binary does not read, and how the app
  forwards window requests and which routes it refuses to forward
- the `PATH` of the service ([Spec 109](109-login-shell-path.md)) and OAuth
  callbacks without `public_url` ([Spec 107](107-connections.md))
- the peer transport ([Spec 108](108-peer-transport.md)), except what
  [Coordinator](#coordinator) overrides
- how Dagu admits and recovers runs, except where this spec closes admission

## Goal

Dagu Desktop runs the released `dagu` as a per-user service, and the app
reaches it only through a channel that the OS limits to the user. The app,
the `dagu` CLI it installs, editors, and MCP agents use one profile.
Stopping or updating the service never ends an admitted run. Installs
without Dagu Desktop see no change.

## Related Specs

- [RFC 033: Dagu Desktop](../rfcs/033-desktop-app.md) gives the design and
  its reasons.
- [Spec 020: MCP Server](020-mcp-server.md) defines the endpoint that the
  [MCP Bridge](#mcp-bridge) relays to.
- [Spec 102: Namespaces](102-namespaces.md) defines the state migration that
  [Migration Wait](#migration-wait) holds back.
- [Spec 108: Peer Transport](108-peer-transport.md) defines built-in TLS,
  the published CA certificate, and the peer token.

## Terms

The folder of an executable is the folder of the file it runs from, with
symbolic links resolved. A link such as `~/.local/bin/dagu` to a desktop
binary is a desktop binary.

A desktop binary is a `dagu` executable whose folder holds a file named
`desktop-profile`. The content of that file has no meaning.

The desktop CLI is a desktop binary that a person or a tool runs, from a
terminal, an editor, or an MCP client.

The desktop service is `dagu start-all --lifeline=stdin`. The service host
of Dagu Desktop starts it; this spec calls that process the host.

A process is in desktop mode when it runs from a desktop binary, when it is
the desktop service, or when it is a run or sub-run that a process in
desktop mode launched.

A socket server is a `start-all` or `server` that serves the
[local socket](#local-socket): the desktop service, or one with
`server.local_socket: true`.

The profile of a process is the config file and the `paths.*` settings it
resolves. The data folder is `paths.data_dir`, the DAGs folder
`paths.dags_dir`, and the users folder `paths.users_dir`.

A loopback address is an IP address in `127.0.0.0/8`, the address `::1`, or
the name `localhost`.

An admitted run is a run whose process has started, or that a worker has
accepted. A queued run is not admitted.

`<api>` is the path of the REST API, `/api/v1` unless `base_path` or
`api_base_path` changes it.

## Behavior

### Desktop Folder

| OS | Desktop folder |
| --- | --- |
| macOS | `~/Library/Application Support/Dagu Desktop` |
| Linux | `~/.local/share/dagu-desktop` |
| Windows | `%LOCALAPPDATA%\Dagu Desktop` |

- The binary finds the Desktop folder without reading an environment
  variable, so the host, the desktop service, `dagu server`, the desktop
  CLI, and runs agree whatever their environment. `~` is the home folder
  that the OS account database records for the user, not `HOME`;
  `XDG_DATA_HOME` has no effect; on Windows, `%LOCALAPPDATA%` is the Local
  AppData known folder of the user, not the variable.
- The binary creates the files and folders it writes there owner-only:
  `0600` for files, `0700` for folders and executables on macOS and Linux,
  and a DACL that grants access only to the user on Windows.

The parts of the Desktop folder that this spec defines:

```text
<Desktop folder>/
  settings.json                  the app's settings; the binary reads part
  run/                           the runtime folder
  run-binaries/<sha256>/dagu     run binaries (dagu.exe on Windows)
```

### Settings File

`settings.json` in the Desktop folder. The app writes it. The binary reads
it and never writes it.

The binary reads these members and ignores every other one:

| Member | Read by | Section |
| --- | --- | --- |
| `profile.configFile` | A desktop binary, the desktop service | [Profile Resolution](#profile-resolution) |
| `profile.paths` | A desktop binary, the desktop service | [Profile Resolution](#profile-resolution) |
| `desktopUser.storeId` | The desktop service | [Desktop User](#desktop-user) |
| `desktopUser.userId` | The desktop service | [Desktop User](#desktop-user) |
| `storeKeys` | A process in desktop mode | [Store Key](#store-key) |

```json
{
  "profile": {
    "configFile": "/Users/alice/.config/dagu/config.yaml",
    "paths": {
      "paths.dags_dir": "/Users/alice/.config/dagu/dags",
      "paths.data_dir": "/Users/alice/.local/share/dagu/data",
      "paths.users_dir": "/Users/alice/.local/share/dagu/data/users"
    }
  },
  "desktopUser": {"storeId": "c0b7e5d2f81a4e39", "userId": "7f3a91e0"},
  "storeKeys": {
    "/Users/alice/.local/share/dagu/data": "<fingerprint>"
  }
}
```

Rules:

- A missing file holds no profile, no binding, and no fingerprint.
- A process that reads the file, and finds it unreadable, not valid JSON, a
  member it reads of the wrong type, a `profile` without `configFile`, an
  empty fingerprint in `storeKeys`, or a path that is not absolute, exits
  with code 1 and `Cannot read Dagu Desktop settings <path>: <error>`.
- A process reads the file once, when it starts. A change applies to
  processes that start later.

### Profile Resolution

A desktop binary resolves its profile from the first row that applies:

| Case | Profile |
| --- | --- |
| `--dagu-home` or `--config` is given | As a binary without the marker resolves it with those flags |
| The settings file has `profile` | The desktop profile |
| Neither | As a binary without the marker resolves it |

With the desktop profile:

- The config file is `profile.configFile`. A missing file counts as an
  empty one.
- Each `paths.*` setting in `profile.paths` takes that value, over the
  config file and the environment. A flag that sets a folder, such as
  `start-all --dags`, still overrides it.
- A `paths.*` setting that `profile.paths` lacks takes its value from the
  config file, or its default.
- `DAGU_HOME`, the `DAGU_*` variables of `paths.*` settings, the deprecated
  path variables, `XDG_CONFIG_HOME`, and `XDG_DATA_HOME` have no effect on
  the profile. Defaults are those of an environment without them. The
  processes that the desktop binary starts do not inherit those `DAGU_*`
  variables.
- The other `DAGU_*` variables apply as before this spec.

When the environment sets a variable of the list above that, without the
desktop profile, would give a `paths.*` setting or the config file another
value, the desktop binary prints this line to standard error once per
variable, and goes on with the desktop profile:

```text
<NAME> is ignored: this dagu uses the Dagu Desktop profile. Pass --dagu-home or --config to use another profile.
```

Rules:

- The desktop service resolves its profile as a desktop binary does,
  whatever binary runs it.
- Another process of a binary without the marker resolves as before this
  spec, and does not read `profile`.
- `dagu desktop report` resolves as a binary without the marker, whatever
  binary runs it, as [Profile Report](#profile-report) states.
- A run in desktop mode takes its profile from the process that launched
  it, as [Run Folders](#run-folders) states.

### Runtime Folder

The runtime folder is `run/` in the Desktop folder.

- It is private: the user owns it, and on macOS and Linux group and others
  have no permission on it; on Windows its DACL is protected from
  inheritance and grants access only to the user.
- The Desktop folder that holds it is owned by the user, and no other
  account can write it. On Windows, SYSTEM and the Administrators group,
  which can take over any file, may own either folder and write the
  Desktop folder.
- It is on a file system that the OS reports as local. A network-mounted
  home is not managed.
- A process that uses the runtime folder creates it, and the Desktop
  folder, private when they are missing. A server that takes no
  [profile lock](#profile-lock), and the [MCP bridge](#mcp-bridge), use it
  only when it exists, so installs without Dagu Desktop get no new folder.
- A process that finds the runtime folder or the Desktop folder breaking a
  rule above does not use it:
  - A socket server and the [MCP bridge](#mcp-bridge) exit with code 1 and
    the message of [Messages](#messages), before they open a listener or a
    connection.
  - Another server writes no private
    [discovery record](#discovery-records), and logs why at level debug.

It holds, per profile:

| Path in the runtime folder | Holds | Section |
| --- | --- | --- |
| `<key>.sock` | The local socket | [Local Socket](#local-socket) |
| `<key>.lock` | The profile lock | [Profile Locks](#profile-locks) |
| `<key>.start.lock` | The start lock | [Profile Locks](#profile-locks) |
| `<key>.<launch ID>.launch.json` | A launch record | [Lifeline](#lifeline) |
| `web-servers/<instance ID>.json` | Private discovery records | [Discovery Records](#discovery-records) |

`<key>` is the profile key that [Profile ID](#profile-id) defines.

### Profile ID

The profile ID is the lowercase hexadecimal SHA-256 of these five UTF-8
fields, each followed by a NUL byte, which no path can hold:

```text
dagu-profile-v1
<data folder>
<DAGs folder>
<users folder>
<config file>
```

Rules:

- Each path is absolute, without `.` or `..` elements, with symbolic links
  resolved in the part of the path that exists. Two spellings of one folder
  that differ only in letter case, on a case-insensitive file system, give
  one ID. The config file is the one the process resolved, whether or not
  it exists.
- The profile key is the first 16 digits of the profile ID.
- Two servers that share a data folder and differ in another of the four
  paths have different profile IDs. Scheduler leadership stays on the data
  folder: a second scheduler on one data folder waits as standby, as before
  this spec.

### Profile Locks

Each lock is an exclusive lock on its file in the runtime folder: `flock`
on macOS and Linux, and on Windows `LockFileEx` over a range that holds the
first byte.

#### Profile Lock

- A `start-all` in desktop mode, and every socket server, takes the
  profile lock of its profile before it opens any listener or takes the
  scheduler lock, and holds it until it exits. So a `start-all` that a
  person runs through the desktop CLI cannot serve the profile of a running
  desktop service.
- When another process holds the lock, the server exits with code 1 and
  `Another Dagu serves this profile (process <pid>)`, where `<pid>` is the
  holder's process ID. It opens nothing.
- A lock ends when its holder exits, however it exits. A server that is
  killed frees the lock.
- Other servers take no profile lock, as before this spec.

#### Start Lock

The start lock orders the starts, stops, and discovery of one profile.

- Every server of this version that can use the runtime folder holds it
  while it opens its listeners and writes its
  [discovery records](#discovery-records), and again at exit while it
  closes its listeners and removes its records. It holds it at no other
  time.
- The listeners of the migration gate of a server whose state waits for a
  [migration](#migration-wait) count as its listeners: the server frees
  the start lock once the gate listens, its records are written, and a
  process, itself or another it waits for, holds the migration lock, so
  that a server that starts meanwhile cannot begin the migration. It takes
  the start lock again to close the gate and remove the records, then
  keeps it until its own listeners listen.
- A socket server takes the start lock before the profile lock. Under the
  start lock, before it opens a listener, a server that takes the profile
  lock exits with code 1 and
  `Another Dagu serves this profile (process <pid>)` when a private
  discovery record of its profile names a process that runs, so a server
  that started after the app's decision is not joined by a second one.
- A process that reads discovery records to decide whether to start a
  server, such as the app's startup decision, holds the start lock while it
  reads and decides.
- A process waits while another holds the start lock. A server that stops
  waits at most 30 seconds, then closes its listeners without it, so a
  stuck holder cannot keep it running. The start lock ends as the profile
  lock does.

### Lifeline

`start-all` takes these flags:

| Flag | Value |
| --- | --- |
| `--lifeline` | `stdin`, the only value |
| `--launch-id` | An ID the host chose for this launch: 1 to 64 letters, digits, and `-` |
| `--report-pipe` | The number of an inherited pipe: a file descriptor on macOS and Linux, a handle on Windows |

`--launch-id` and `--report-pipe` need `--lifeline=stdin`.

The host passes `--host=127.0.0.1` and `--port` with the port it chose.
Flags win over the config file and the environment, so the web server
listens on loopback whatever the profile's `host` says.

Rules:

- With `--lifeline=stdin`, `start-all` is the desktop service. It reads
  standard input and ignores what it reads. The lifeline closes when
  standard input reaches end of file or a read fails, which happens also
  when the host ends abruptly.
- A signal that stops `start-all` stops the desktop service as closing the
  lifeline does.
- With `--lifeline=stdin`, signal propagation to runs is off and there is
  no drain, whatever `signal_handling` says.

#### Closing the Lifeline

When the lifeline closes, the desktop service:

1. Closes every admission path, before anything else:
   - The scheduler fires no schedule and dequeues no queued run. Queued
     runs stay queued for the next start.
   - The API answers every request that would admit a run, such as a
     start, an enqueue, a retry, or a webhook trigger, with `503`, code
     `admission_closed`, and the message `Dagu is stopping and admits no
     new runs`. MCP `dagu_execute` returns that message as an error for a
     start, an enqueue, or a retry.
   - The queue dispatcher and the coordinator hand out no task: `Poll`
     returns none.
2. Shuts down: it closes its listeners, stops the scheduler and the
   coordinator, removes its discovery records, and exits with code 0.

Rules:

- The service never signals an admitted run and does not wait for runs.
  Runs keep running and write their status as usual.
- A `dagu start` that a person runs in a terminal still runs: it is no
  admission path of the service. A `dagu enqueue` queues its run for the
  next start.
- Admission and recovery of runs at the moment the lifeline closes, and at
  the next start, behave as when a `start-all` restarts before this spec.
- Closing the lifeline while a [migration waits](#migration-wait) ends the
  wait. Nothing is migrated.
- Outside this spec, these still end runs: a reboot, a logout on macOS
  and Windows or on Linux without lingering, the end of the session of a
  managed OpenCode host for its agent steps, and a worker that cancels a
  dispatched run when its coordinator stays away.

#### Launch Record

With `--launch-id`, the desktop service writes
`<key>.<launch ID>.launch.json` in the runtime folder before it takes the
profile lock:

```json
{"launchId": "<the --launch-id value>", "pid": 4242}
```

- Each launch has its own record, so a launch that fails on the profile
  lock leaves the record of the service that holds it in place.
- A host that finds the record of the launch ID it recorded knows the
  process ID of the service it started, and can wait for that process
  before it starts another.
- The service removes its record when it exits. A host may remove a
  record whose process no longer runs.

#### Report Pipe

With `--report-pipe=<n>`, once its local socket and its TCP listener each
listen or have failed, the service writes one line of JSON to the pipe and
closes it:

```json
{"instanceId": "4b3f6f8e-2d1c-4a9e-9f0e-6c5d4b3a2f10", "url": "http://127.0.0.1:8080", "storeKeyFingerprint": "<fingerprint>"}
```

| Field | Value |
| --- | --- |
| `instanceId` | The instance ID that [Health](#health) reports |
| `url` | The address a browser opens, with the base path, or `null` when TCP failed |
| `tcpError` | Why the TCP listener failed. Absent when it listens |
| `socketError` | Why the local socket does not listen. Absent when it listens |
| `storeKeyFingerprint` | The fingerprint of the [store key](#store-key) the service uses. The host records it in `storeKeys` when no fingerprint is recorded for the data folder |

Rules:

- The service writes the line also while a
  [migration waits](#migration-wait). A service that exits before it
  writes the line closes the pipe empty.
- When one listener fails, the desktop service keeps running on the other,
  with scheduling. When both fail, it keeps scheduling, and the line
  carries both errors. With port `0`, it listens on a port the OS picks
  and reports it in `url`.

### Local Socket

A socket server serves, on a Unix domain socket at `<key>.sock` in the
runtime folder, every route it serves on TCP: the web UI, the REST API,
server-sent events, the terminal, and the MCP endpoint.

- On Windows the socket needs Windows 10 version 1803 or later.
- The server creates the socket with mode `0600` on macOS and Linux. It
  removes a socket file left at that path before it listens, since the
  profile lock shows that no other server owns it, and removes the file at
  exit.
- When it cannot listen on the socket, such as on an older Windows or with
  a socket path longer than the OS allows (104 bytes on macOS, 108 on Linux
  and Windows), the server keeps serving TCP, logs
  `Local socket unavailable: <reason>`, and reports `socketError` on the
  [report pipe](#report-pipe).

#### Peer Checks

- On macOS and Linux, the server accepts a connection only when the
  effective user ID of the peer process equals its own (`LOCAL_PEERCRED`,
  `SO_PEERCRED`). It closes any other connection before it reads a request,
  and logs a warning that names the peer's user ID.
- On Windows the private DACL of the runtime folder is the check: only the
  user can create or connect to the socket.
- A client of this spec, such as the [MCP bridge](#mcp-bridge), connects
  only when the runtime folder is private, and on macOS and Linux only to a
  server whose effective user ID equals its own. It takes the paths of the
  server from the private [discovery record](#discovery-records) of its
  profile that names `localSocket: true`, since the server's environment
  may set `api_base_path` or `base_path` otherwise than the client's. It
  reads `GET <apiPath>/health` without a credential and checks that
  `profileId` is its own profile ID before it sends anything else.

#### Server Checks

| Check | TCP | Socket |
| --- | --- | --- |
| IP allowlist (`ip_access`) | As before this spec | Not applied |
| Host names (`allowed_hosts`) | As before this spec | Not applied |
| CORS (`cors_allowed_origins`) | As before this spec | Not applied |
| Trusted-proxy login | As before this spec, except as [Service Overrides](#service-overrides) states | Never |
| Authentication | As before this spec | As below |

A socket server's TCP behavior is unchanged, except as
[Service Overrides](#service-overrides) states.

A request on the socket is authenticated from the first row that matches:

| Request | Acts as |
| --- | --- |
| Carries a credential: an `Authorization` header, or the `token` query parameter | That credential, as over TCP. An API key acts with its role, grants, surfaces, and audit identity. An invalid credential gets `401`. |
| Carries none, and a binding applies ([Desktop User](#desktop-user), [Socket Opt-In](#socket-opt-in)) | The bound user |
| Carries none | A request without a credential over TCP: a public route such as health answers, and others get `401` |

A request that carries a credential never acts as the bound user. Public
routes, such as health, and the [setup and bind](#setup-and-bind) routes
answer a request without a credential whatever the state of the bound
user, so a gone or disabled user blocks neither the client check nor a new
bind.

### Desktop User

The desktop user is the Dagu user that socket requests without a
credential act as on the desktop service, under builtin authentication.

#### Binding

- The binding names the identity of the user store and the user ID.
- The user store identity is a random ID in the file `store-id` of the
  users folder. The first [setup or bind](#setup-and-bind) creates it when
  the folder has none. A users folder that is replaced or recreated gets a
  new identity. User records do not change.
- The desktop service takes the binding from `desktopUser` of the settings
  file when it starts, and from a successful setup or bind while it runs.
  A binding from setup or bind applies at once, until the service exits;
  the app records it in the settings file for later starts.
- A binding applies only when its `storeId` equals the identity of the
  service's users folder.

#### Requests

- Every request that acts as the desktop user reads the user and its role
  from the user store. A user that no longer exists or is disabled gets
  `401`. A user whose role or grants changed acts with the new ones at
  once.
- An open server-sent event stream or terminal that acts as the desktop
  user checks again every 30 seconds, and closes when the user is gone or
  disabled, when its role or grants changed, or when the generation
  changed.

#### Generation

- The generation is an opaque value. It changes when the server starts and
  when the binding changes.
- Every response to a request that acts as the bound user carries the
  header `Dagu-Desktop-Generation` with the current value.
- A request that acts as the bound user and carries
  `Dagu-Desktop-Generation` with another value gets `401`, code
  `auth.desktop_session_changed`, and the message
  `Dagu restarted. Reload to continue.`. A request without the header is
  served.
- The generation applies to the binding of
  [Socket Opt-In](#socket-opt-in) too.

#### Setup and Bind

Two routes set the binding, and a third names the admins that bind
accepts. The desktop service serves them on the socket only, under builtin
authentication. Elsewhere they answer `404`.

| Route | Body | Effect |
| --- | --- | --- |
| `POST <api>/desktop/setup` | `{"username": "...", "password": "..."}` | Creates an admin with that password when the users folder holds no user, and binds it |
| `POST <api>/desktop/bind` | `{"username": "...", "password": "..."}` | Binds the enabled admin with that username and password |
| `GET <api>/desktop/administrators` | None | Lists the usernames of the enabled admins who sign in with a password |

Setup and bind answer `200` with:

```json
{"storeId": "c0b7e5d2f81a4e39", "userId": "7f3a91e0", "username": "alice"}
```

Rules:

- Neither route issues a token or sets a cookie.
- Setup checks the password as `POST <api>/auth/setup` does, and answers
  `400` for a weak one.
- Setup answers `403` with `Setup is complete` when the users folder holds
  a user.
- Bind answers `401` for an unknown username or a wrong password, and `403`
  with `<username> is not an enabled administrator` for another user.
- A setup that created the user but whose response was lost can be
  completed with a bind of the same username and password.
- The listing answers `200` with `{"usernames": ["alice"]}`, sorted, and
  `{"usernames": []}` when no admin signs in with a password.
- In the desktop service, `POST <api>/auth/setup` answers `403` with
  `Set up Dagu in Dagu Desktop`, on TCP and on the socket.
- Setup never runs over TCP. While the users folder holds no user and the
  socket does not listen, the profile has no sign-in: the browser shows
  `Set up Dagu in Dagu Desktop`, and the app shows the `socketError`. The
  [runtime-folder](#eligibility) verdict rules out a socket path that the
  OS cannot take, so this happens only while the socket cannot listen for
  another reason, and ends when it can.

### Profile Report

`dagu desktop report`, a hidden command, prints the profile as JSON on
standard output and exits with code 0. Dagu Desktop runs it through the
login shell on first start and records what it needs.

- It resolves the profile as a binary without the marker does, with its
  flags and environment.
- It only reads: it creates no folder or file, generates no key, migrates
  nothing, and opens no listener.
- It prints no value of a credential. When a path it would print, in the
  report or in an error, shows the password of a URL that a `DAGU_*`
  variable holds, it exits with code 1 and the message of
  [Messages](#messages), and prints no report.
- A configuration error exits with code 1 and the error, as other commands
  do.

```json
{
  "profileId": "3c9e...a41f",
  "configFile": "/Users/alice/.config/dagu/config.yaml",
  "paths": {
    "paths.dags_dir": "/Users/alice/.config/dagu/dags",
    "paths.data_dir": "/Users/alice/.local/share/dagu/data",
    "paths.users_dir": "/Users/alice/.local/share/dagu/data/users"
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
| `profileId` | The [profile ID](#profile-id) |
| `configFile` | The absolute config file |
| `paths` | Every `paths.*` setting that has a value, with the absolute value it resolves to, except `paths.executable`, the deprecated `paths.docs_dir`, and those of `paths.dag_runs_dir`, `paths.dag_run_work_dir`, `paths.queue_dir`, `paths.suspend_flags_dir`, and `paths.proc_dir` that the configuration leaves to follow `paths.data_dir`. Setting one of those changes how Dagu reads it: where namespaces keep their runs, or, for `paths.suspend_flags_dir`, whether legacy suspend flags are read |
| `basePath` | `base_path` as the server resolves it |
| `apiPath` | `<api>` as the server resolves it, from `base_path` and `api_base_path` |
| `kept` | Each `DAGU_*` variable of the environment that the configuration reads and that is not a credential, with its value. A path is absolute, except a `browser.slots_dir` that holds a `$`, which stays unexpanded since the variable it names may hold a credential. The configuration reads the variables of the settings that `dagu config --values` lists, `DAGU_HOME`, and the deprecated path variables. |
| `credentials` | The names of the `DAGU_*` variables set that are credentials |
| `unsupported` | The names of the other `DAGU_*` variables set |
| `storeKeyFingerprint` | The fingerprint of the [store key](#store-key), or `null` when there is no key. Dagu Desktop records a fingerprint in `storeKeys` before the first start, so a key file left behind cannot stand in for the key of the environment |
| `legacySuspendFlagsDir` | The legacy folder of suspend flags that the profile also reads, such as `<DAGU_HOME>/suspend`, when it holds a flag that the folder of `paths.suspend_flags_dir` lacks; else `null`. A desktop profile looks for legacy flags only under its own default folders, so Dagu Desktop copies those flags into the folder of `paths.suspend_flags_dir` before the first start |
| `eligibility` | The verdict of [Eligibility](#eligibility) |

A credential is a variable whose setting `dagu config --values` masks,
`DAGU_ENCRYPTION_KEY`, `DAGU_LICENSE`, `DAGU_XLSX_PASSWORD`, and any
variable whose value holds a URL with a password in its user information,
such as `https://user:token@example.com/repo.git`.

### Eligibility

The verdict comes from the first row that matches. `message` is empty for
`window`.

| Condition | `verdict` | `reason` | `message` |
| --- | --- | --- | --- |
| The runtime folder or the Desktop folder exists and breaks a rule of [Runtime Folder](#runtime-folder); the nearest existing folder at or above the runtime folder is not on a local file system; or the socket path is longer than the OS allows | `none` | `runtime-folder` | `Dagu Desktop needs a private folder on a local disk with a short path: <path>` |
| The configuration merges a legacy `admin.yaml`, which a desktop profile does not read | `none` | `admin-yaml` | `This profile also reads the legacy <admin.yaml>: move its settings into <config file>` |
| `headless: true` | `none` | `headless` | `This profile runs without the web UI (headless: true)` |
| `default_execution_mode: distributed` | `none` | `distributed` | `This profile runs workflows on workers (default_execution_mode: distributed)` |
| `public_url` is set | `none` | `fixed-address` | `This profile is served at a fixed address (public_url)` |
| `auth.oidc.client_url` is set | `none` | `fixed-address` | `This profile is served at a fixed address (auth.oidc.client_url)` |
| OIDC is configured | `none` | `oidc` | `This profile signs in with OIDC` |
| `ip_access.trusted_proxies` is set | `none` | `trusted-proxies` | `This profile trusts proxy addresses (ip_access.trusted_proxies)` |
| `auth.mode: none` | `none` | `no-auth` | `This profile has no sign-in (auth.mode: none)` |
| `auth.mode: basic` | `browser` | `basic-auth` | `This profile uses basic authentication, so it opens in the browser` |
| Builtin authentication, and the users folder holds no user | `window` | `setup` | |
| Builtin authentication, and an enabled admin has a password | `window` | `password-admin` | |
| Builtin authentication with `auth.proxy.enabled: true` | `none` | `proxy-only` | `This profile signs in only through a trusted proxy` |
| Builtin authentication | `none` | `no-password-admin` | `No administrator of this profile signs in with a password` |

With `window`, Dagu Desktop runs the service, and the window and the
browser show it. With `browser`, only the browser shows it. With `none`,
the profile stays with its existing service, and the app shows the message
before it starts anything.

### Service Overrides

The desktop service applies these, whatever its configuration says:

- It starts only for a profile whose verdict is `window` or `browser`.
  Otherwise it exits with code 1 and
  `This profile cannot run in Dagu Desktop: <message>`.
- Trusted-proxy login is off, as with `auth.proxy.enabled: false`.
- It ignores `auth.builtin.initial_admin`, and logs
  `auth.builtin.initial_admin is ignored: set up the administrator in Dagu Desktop`
  when it is set.
- Every TCP listener it opens listens on a loopback address, in the final
  configuration after flags, environment, and config file: the web server
  (`host`) and the coordinator (`coordinator.host`). `tunnel.enabled` is
  `false`. Otherwise it exits with code 1, before it opens any listener,
  with `Dagu Desktop serves only on this computer: <key> is <value>`.
- It is a socket server whatever `server.local_socket` says, and
  `server.local_socket_user` has no effect on it.
- [Lifeline](#lifeline) sets signal propagation and drain, and
  [Coordinator](#coordinator) sets the coordinator.

A process in desktop mode that is not the desktop service applies none of
these.

### Socket Opt-In

| Key | Environment variable | Default |
| --- | --- | --- |
| `server.local_socket` | `DAGU_SERVER_LOCAL_SOCKET` | `false` |
| `server.local_socket_user` | `DAGU_SERVER_LOCAL_SOCKET_USER` | Unset |

Rules:

- `server.local_socket: true` makes a `start-all` or `server` a socket
  server: it takes the [profile lock](#profile-lock) and serves the
  [local socket](#local-socket) with its peer checks.
- `server.local_socket_user` names a user by username. A socket request
  without a credential acts as that user, with the per-request reads, the
  stream checks, and the generation of [Desktop User](#desktop-user). When
  no enabled user has that name, such a request gets `401`.
- Without `server.local_socket_user`, a socket request without a
  credential is handled as one over TCP: health answers, and other routes
  need a credential.
- `server.local_socket_user` without `server.local_socket: true` has no
  effect.
- Nothing else of this spec changes for such a server: its TCP listeners,
  authentication, setup, and `auth.builtin.initial_admin` behave as before
  this spec.

### Health

On the [local socket](#local-socket), `GET <api>/health` of every server of
this version adds these fields. Over TCP, which may face a network, health
needs no credential, so it answers as before this spec.

| Field | Value |
| --- | --- |
| `instanceId` | A random UUID, new each time the process starts |
| `profileId` | The [profile ID](#profile-id) |
| `scheduler` | `starting`, `standby`, or `active`. Present when the process runs a scheduler |
| `activeScheduler` | While `standby`, the host name of the scheduler that the service registry lists as active. Absent when it lists none |
| `admission` | `open` or `closed`. Present in the desktop service only |
| `admissionReason` | While `admission` is `closed`, the message that admission requests get |

Scheduler states:

| State | When |
| --- | --- |
| `standby` | The scheduler waits for the scheduler lock that another scheduler holds |
| `starting` | From the start of the process until the scheduler holds the lock and fires schedules, except while `standby` |
| `active` | The scheduler holds the lock and fires schedules |

Rules:

- The fields come from the process's memory. Only `activeScheduler` reads
  the service registry, and only while `standby`.
- After the lifeline closes, `admission` is `closed` and
  `admissionReason` is `Dagu is stopping and admits no new runs`.
- Over the socket, `GET <api>/auth/me` without a credential returns the
  bound user, which shows that the socket accepts it.

### Discovery Records

Every `start-all` and `server` of this version writes two discovery
records, once it listens:

- a shared record, `web-servers/<instance ID>.json` in the data folder
- a private record, `web-servers/<instance ID>.json` in the runtime folder
  of the OS account it runs as, when it can use that folder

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

| Field | Value |
| --- | --- |
| `host` | The host name |
| `pid`, `startedAt` | The process ID and the time the process started, so a reader can tell a reused process ID apart |
| `url` | As on the [report pipe](#report-pipe), or `null` without a TCP listener |
| `basePath`, `apiPath` | `base_path` and `<api>` of the server, on TCP and on the socket |
| `localSocket` | Whether it serves the local socket |
| `coordinator` | The address of the coordinator the process runs. Absent when it runs none |

Rules:

- A server writes its records once per start, with no heartbeat, and
  removes them when it exits. It writes and removes them under the
  [start lock](#start-lock).
- A server whose state waits for a [migration](#migration-wait) writes
  them also while its migration gate listens, without `coordinator`, and
  removes them when the gate closes.
- When it starts, a server removes the records in both folders that name
  its host and a process that no longer runs, and the shared records of
  other hosts whose process started more than 24 hours ago or that lack
  `startedAt`. A server cannot check a process of another host, and that
  host may never return, as with the pods of a shared volume.
- A reader treats a record whose process no longer runs as absent.
- The shared record is for information only. Other accounts or hosts may
  write its folder, so a reader never connects to a server because a shared
  record names it.
- Versions before this spec write no record and ignore the folder.

### Run Binaries

A process in desktop mode launches runs from a copy of its own executable
at `run-binaries/<sha256>/dagu` in the Desktop folder (`dagu.exe` on
Windows), where `<sha256>` is the lowercase hexadecimal SHA-256 of the
executable's content.

- The process makes the copy once per build and reuses a complete copy. A
  copy appears whole or not at all, and is owner-only and executable:
  `0700` on macOS and Linux. Its folder holds the `desktop-profile` marker
  and the `install-owner` marker `managed-copy`
  ([Install Ownership](#install-ownership)).
- The folder also holds a copy of the sandbox programs beside the executable
  ([Spec 117](117-sandbox.md)), when there are any. A process that has them
  copies them anew when it starts and the copy lacks them, or holds others.
  They appear whole or not at all.
- A process that cannot make or lease its copy exits with code 1 before
  it launches a run. When `paths.executable` names another executable,
  runs launch from it, as before this spec.
- Sub-runs launch from the same copy.
- Each run holds a lease on its copy until it exits, and passes it to its
  sub-runs: a shared lock on the file on macOS and Linux, an open handle on
  Windows, where a running copy also counts. A `start-all`, `server`, or
  `scheduler` in desktop mode, the desktop service among them, holds a
  lease on its own build's copy while it runs.
- When such a process starts, it removes each copy that no lease holds,
  other than its own build's. A copy that a lease holds stays.
- `run-binaries` in the data folder, which the Windows service uses, keeps
  its behavior. Desktop mode does not use it.

### Run Folders

- A run that a process in desktop mode launches uses that process's
  profile: its config file and every `paths.*` setting. It passes the same
  profile to its sub-runs.
- A change of the settings file, the config file, or the environment after
  the launch moves no run or sub-run to other folders.

### Install Ownership

A file named `install-owner` in the folder of the executable names who
installed it. For an executable in `Contents/MacOS` of a macOS app bundle,
which holds only code, the file is in `Contents/Resources` of the bundle.
Its content, without surrounding white space, is one of:

| Value | Installed by | Instruction |
| --- | --- | --- |
| `desktop` | Dagu Desktop, which updates it | `Update from Dagu Desktop` |
| `apt` | The `dagu-desktop` apt package | `Update with apt` |
| `dnf` | The `dagu-desktop` dnf package | `Update with dnf` |
| `managed-copy` | A copy that Dagu Desktop makes and replaces, such as a version folder or a run binary | `Update from Dagu Desktop` |

Rules:

- The install method is the marker's value. The marker comes before every
  other detection, such as Homebrew, Snap, a container, or `go install`.
- A marker with any other content has no effect.
- With a marker:
  - `dagu upgrade` exits with code 1 and prints the line of
    [Messages](#messages) for the value. It changes nothing.
  - Upgrading from the web UI is unavailable.
  - The web UI's update banner shows the instruction in place of a
    command, and the install method it receives is the value.

### Store Key

The fingerprint of a store key is an opaque string from which the key
cannot be recovered. One key always gives one fingerprint.

- A process in desktop mode resolves the store key from
  `DAGU_ENCRYPTION_KEY`, then `auth/encryption_key` in the data folder, as
  before this spec.
- When `storeKeys` of the settings file has a fingerprint for its data
  folder, it generates no key, and before it opens any store:
  - without a key, exits with code 1 and
    `Store key missing for <data folder>: set the key that encrypted it in DAGU_ENCRYPTION_KEY or <key file>`
  - with a key of another fingerprint, exits with code 1 and
    `Store key for <data folder> differs from the one Dagu Desktop recorded`
- Without a fingerprint for its data folder, it generates a key only when
  there is none and no store of the data folder that encrypts values with
  the store key, such as the secrets or the CLI contexts, holds a record.
  With such a record and no key, it exits with code 1 and the
  `Store key missing` message above, before it opens any store.
- Dagu Desktop records the fingerprint of the
  [profile report](#profile-report) before the first start. When the
  report had no key, the desktop service reports the fingerprint of the
  key it generated on the [report pipe](#report-pipe), and the host
  records that one. From then on a lost key stops Dagu instead of being
  replaced.
- `storeKeys` is keyed by the absolute data folder.
- Other processes resolve the key as before this spec.

### Migration Wait

A desktop service that finds state that needs a migration before it can
open it, such as the migration of [Spec 102](102-namespaces.md):

- keeps every admission path closed, as [Lifeline](#lifeline) states, and
  cancels no run
- migrates once no run is running, then starts as usual

While it waits, it answers `GET <api>/health` on TCP and on the socket
with `200`, and every other request with `503`, as the migration gate does
before this spec. On the socket, the answer adds the fields of
[Health](#health) that the gate knows; over TCP it holds only `status` and
`migration`:

```json
{
  "status": "migrating",
  "instanceId": "4b3f6f8e-2d1c-4a9e-9f0e-6c5d4b3a2f10",
  "profileId": "3c9e...a41f",
  "admission": "closed",
  "admissionReason": "Dagu is migrating state to namespaces; retry later",
  "migration": {
    "phase": "waiting-for-runs",
    "waitingFor": ["nightly-backup:0193f1c2", "etl:0193f1c9", "report:0193f1d0"],
    "moved": 0,
    "total": 0
  }
}
```

Rules:

- `waitingFor` names each running run as `<DAG name>:<run ID>`. Dagu
  Desktop shows `Update waiting for <n> runs`, where `<n>` is its length.
- A running run is one whose process, or a sub-run's, renews its heartbeat
  in the profile's folders, from any host. A run on a worker holds back no
  migration.
- The desktop CLI and runs in desktop mode never migrate. A command that
  would migrate exits with code 1 and
  `The data in <data folder> needs an update that Dagu Desktop runs. Start Dagu in Dagu Desktop, then try again.`
  It migrates nothing.
- Where the [runtime-folder](#eligibility) verdict rules out every
  profile, such as for a socket path longer than the OS allows, no desktop
  service runs, so the desktop CLI and runs in desktop mode migrate as
  other processes do.
- Other processes migrate as before this spec.

### Web UI in a Desktop Session

A page that the Dagu Desktop window loads is in a desktop session.

- The page loads the user from `GET <api>/auth/me` and opens streams
  without a token. It stores no token and sets no cookie.
- The page sends `GET <api>/auth/me` before any other API request, and
  pins the `Dagu-Desktop-Generation` of its response. Every later API
  request of the page, stream and terminal opens included, carries that
  value until the page reloads. So a page open across a restart or a new
  binding gets the `401` of [Generation](#generation).
- The page shows no Sign out, no password change, and no remote-node
  selection. Password changes and remote nodes are available in the
  browser.
- On `401` with code `auth.desktop_session_changed`, the page shows
  `Dagu restarted. Reload to continue.` with a Reload action, and reloads
  itself once, unless it holds unsaved edits; then it keeps what it shows
  until the user reloads. A page whose server-sent event stream fails
  sends `GET <api>/auth/me` with its pinned value, so an idle page learns
  of a restart without waiting for its next request.
- Server-sent events and the terminal go through the transport that the
  app gives the page, not `EventSource` or `WebSocket`.
- Node test results also go through that transport, so each result shows
  when its node finishes. A download asks where to save the file and
  saves nothing when the user cancels.
- Outside a desktop session, the web UI behaves as before this spec.

### MCP Bridge

`dagu mcp` relays MCP between its standard input and output and the MCP
endpoint of the server that serves the local socket of its profile.

- It resolves its profile as the binary does, so the desktop CLI uses the
  desktop profile.
- It reads the API key from `DAGU_MCP_API_KEY`. Without it, it exits with
  code 1 and `DAGU_MCP_API_KEY is not set` before it reads input. It never
  prints or logs the key.
- It connects to `<key>.sock` with the client checks of
  [Peer Checks](#peer-checks). It never uses TCP, so whatever holds the TCP
  port never sees the key.
- It sends each JSON-RPC message that it reads from standard input, one
  per line, as `POST <basePath>/mcp` with `Authorization: Bearer <key>`,
  where `basePath` comes from the discovery record.
- It passes the client's protocol revision through: each request carries
  `Mcp-Protocol-Version` with the revision the client uses, as its
  messages state it, so the server serves the bridge as it serves that
  client over HTTP, with or without a session.
  It writes each JSON-RPC message of the response, a JSON body or an event
  stream, to standard output, one per line.
- It keeps the `Mcp-Session-Id` the server assigns and sends it on later
  requests, as [Spec 020](020-mcp-server.md) states. On a protocol revision
  with sessions, it also relays the standalone event stream.
- When the server answers `404` for its session, as after a restart, the
  bridge opens a new session: it sends the client's `initialize` request
  and `notifications/initialized` again, reopens the event stream, and
  sends the failed request once more. It writes no reply to the replayed
  `initialize`. Subscriptions of the old session end.
- It writes nothing else to standard output. Diagnostics go to standard
  error.
- A request it cannot deliver gets a JSON-RPC error response with code
  `-32000` and the message of [Messages](#messages), and the bridge keeps
  running, so the client works again once Dagu is back.
- It exits with code 0 when standard input closes.
- The server authenticates each request as the key, never as a bound user.

### Coordinator

In the desktop service:

- `coordinator.enabled` is `false` unless it is set.
- A coordinator that runs listens on a loopback address, as
  [Service Overrides](#service-overrides) states, and advertises it
  whatever `coordinator.advertise` says. It serves built-in TLS only and
  requires the peer token: it acts as with
  `coordinator.require_tls: true` and `coordinator.require_token: true`
  ([Spec 108](108-peer-transport.md)).
- With `peer.cert_file` or `peer.key_file` set, the service exits with
  code 1 and
  `Dagu Desktop runs the coordinator with built-in TLS only: remove peer.cert_file and peer.key_file`.
- The coordinator does not register in the service registry. The
  scheduler and the server of the service, and the runs it launches, reach
  it at its address. The desktop CLI reaches it at the `coordinator`
  address of the private discovery record of a server of its profile.
- These clients use built-in TLS verified against the published CA
  certificate, as a client with `peer.ca_cert_file` set to it does, and
  send the peer token. They need no registry entry to select it.
- Its address is in the discovery records. Workers on the same machine
  join with that address, the published CA certificate, and the peer
  token of [Spec 108](108-peer-transport.md). The published CA
  certificate is `coordinator/peer-ca.crt` in the data folder. The peer
  token is `peer.token`, or without it `coordinator/peer-token` there.

### Windows Run Isolation

On Windows:

- The desktop service launches runs outside every job object that keeps
  the processes its members start, so ending the host's task or its job
  ends no run.
- When it starts, the desktop service checks whether it runs inside a job
  object. A job that sets `JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK`, which
  lets its processes start others outside it, does not count when it is
  the innermost job of the service; some Windows sessions place every
  process of the user in such a job. Windows shows a process only the
  limits of its innermost job, so a job that holds that one and keeps the
  processes its members start goes unseen. Inside any other job, the service
  keeps every admission path closed, as [Lifeline](#lifeline) states,
  with the message
  `Run isolation unavailable`, and logs
  `Run isolation unavailable: Dagu runs inside a job object, so ending that job would end its runs`.
  Health on the socket reports `admission: closed`. The web UI and the API
  keep working.

Other operating systems run no such check.

## Constraints

- Nothing in this spec runs on a timer except the 30-second check of each
  open stream and terminal that acts as a bound user. It ends when the
  stream closes.
- Each request that acts as a bound user reads the user store once.
- A process reads the settings file once, when it starts.
- A server writes its discovery records once per start and removes them
  at exit. Its start-up cleanup lists the two record folders once.
- A process that launches runs in desktop mode hashes its executable once
  per start and copies it once per build. Each run takes one lease.
- The health fields add no file read, except `activeScheduler` while
  `standby`.
- `dagu desktop report` reads the users folder once, and the suspend flag
  folders once when the profile has a legacy one.

## Versions

- A binary without the marker, a `start-all` without `--lifeline`, and a
  server without `server.local_socket` behave as before this spec, except
  that every server of this version writes
  [Discovery Records](#discovery-records).
- Older versions ignore the markers, the settings file, the runtime
  folder, `web-servers/` in the data folder, and `store-id` in the users
  folder.
- User records, run data, and indexes do not change.
- The `installMethod` of the web UI gains `desktop`, `apt`, `dnf`, and
  `managed-copy`.

## Errors

### Messages

| Case | Message |
| --- | --- |
| The settings file cannot be read | `Cannot read Dagu Desktop settings <path>: <error>` |
| `dagu desktop report` would show the password of a URL in a variable | `<NAME> holds a URL with a password, which the profile would show: remove it from the environment` |
| An ambient path variable is ignored | `<NAME> is ignored: this dagu uses the Dagu Desktop profile. Pass --dagu-home or --config to use another profile.` |
| The runtime folder is not private | `Runtime folder <path> must be private to this account` |
| The runtime folder is not on a local file system | `Runtime folder <path> is on a network file system; Dagu Desktop needs a local disk` |
| The profile lock is held | `Another Dagu serves this profile (process <pid>)` |
| The local socket does not listen | `Local socket unavailable: <reason>` |
| A request that would admit a run after the lifeline closed | `Dagu is stopping and admits no new runs` |
| An ineligible profile in the desktop service | `This profile cannot run in Dagu Desktop: <message>` |
| A listener that is not on loopback | `Dagu Desktop serves only on this computer: <key> is <value>` |
| `auth.builtin.initial_admin` in the desktop service | `auth.builtin.initial_admin is ignored: set up the administrator in Dagu Desktop` |
| A request of an older generation | `Dagu restarted. Reload to continue.` |
| `POST <api>/auth/setup` in the desktop service | `Set up Dagu in Dagu Desktop` |
| Desktop setup with users present | `Setup is complete` |
| Desktop bind of a user who is not an enabled admin | `<username> is not an enabled administrator` |
| No store key | `Store key missing for <data folder>: set the key that encrypted it in DAGU_ENCRYPTION_KEY or <key file>` |
| Another store key | `Store key for <data folder> differs from the one Dagu Desktop recorded` |
| A desktop CLI command that would migrate | `The data in <data folder> needs an update that Dagu Desktop runs. Start Dagu in Dagu Desktop, then try again.` |
| `dagu mcp` without a key | `DAGU_MCP_API_KEY is not set` |
| `dagu mcp` finds no server | `Dagu is not running` |
| `dagu mcp` finds a server of another account | `The local socket <path> belongs to another account` |
| `dagu mcp` finds a server of another profile | `The local socket <path> belongs to another profile` |
| The server refuses a request of `dagu mcp` without a JSON-RPC reply, as for an invalid key | `Dagu answered <status>`, then `: <reason>` when the server gives one |
| A coordinator with own certificates in the desktop service | `Dagu Desktop runs the coordinator with built-in TLS only: remove peer.cert_file and peer.key_file` |
| Windows, inside a job object that keeps the processes its members start | `Run isolation unavailable` |
| `dagu upgrade`, `desktop` | `Installed with Dagu Desktop. Update from Dagu Desktop.` |
| `dagu upgrade`, `apt` | `Installed with apt. Update with apt.` |
| `dagu upgrade`, `dnf` | `Installed with dnf. Update with dnf.` |
| `dagu upgrade`, `managed-copy` | `Managed by Dagu Desktop. Update from Dagu Desktop.` |

### Cases

| Case | Result |
| --- | --- |
| A settings file that cannot be read, for a process that reads it | Exits with code 1 at start |
| A runtime folder that is not private or not local | A socket server or `dagu mcp` exits with code 1 at start. Another server writes no private record |
| A profile lock that another process holds | The socket server exits with code 1, opening nothing |
| A start lock that another process holds | The server waits |
| A socket that cannot listen | The server keeps serving TCP and reports `socketError` |
| A socket connection from another account (macOS, Linux) | Closed before a request is read; a warning |
| `--lifeline` with a value other than `stdin` | Exits with code 1 at start |
| `--launch-id` or `--report-pipe` without `--lifeline=stdin` | Exits with code 1 at start |
| `--report-pipe` that names no open pipe | Exits with code 1 at start |
| A TCP port in use, in the desktop service | Serves on the socket alone, reports `url: null` |
| A run binary that cannot be made or leased | Exits with code 1 at start |
| A request that would admit a run after the lifeline closed, or while run isolation is unavailable | `503`, code `admission_closed` |
| An ineligible profile in the desktop service | Exits with code 1 at start |
| A listener that is not on loopback, or `tunnel.enabled: true`, in the desktop service | Exits with code 1 before it opens any listener |
| A socket request with an invalid credential | `401`; never the bound user |
| A bound user that is gone or disabled | `401` |
| A request of an older generation | `401`, code `auth.desktop_session_changed` |
| `POST <api>/desktop/setup` or `bind` over TCP, outside the desktop service, or without builtin authentication | `404` |
| A setup or bind that fails | `400`, `401`, or `403`, as [Setup and Bind](#setup-and-bind) states |
| `POST <api>/auth/setup` in the desktop service | `403` |
| A missing or different store key, with a recorded fingerprint; or a missing key while a store holds encrypted values | Exits with code 1 before it opens any store |
| State that needs a migration, in the desktop service | Admission stays closed until no run runs; then it migrates |
| State that needs a migration, in the desktop CLI | Exits with code 1, migrating nothing; migrates when the runtime folder rules out every profile |
| `dagu mcp` without `DAGU_MCP_API_KEY` | Exits with code 1 before it reads input |
| A request that `dagu mcp` cannot deliver | A JSON-RPC error with code `-32000`; the bridge keeps running |
| `peer.cert_file` or `peer.key_file` with the coordinator on, in the desktop service | Exits with code 1 at start |
| The desktop service inside a job object on Windows that keeps the processes its members start | Admission stays closed; health on the socket reports why |
| `dagu upgrade` with an `install-owner` marker | Exits with code 1, changing nothing |

## Examples

### Desktop CLI With an Ambient Variable

The settings file holds a desktop profile with
`paths.data_dir: /Users/alice/.local/share/dagu/data`.

```text
$ DAGU_DATA_DIR=/tmp/other ~/.local/bin/dagu status nightly-backup
DAGU_DATA_DIR is ignored: this dagu uses the Dagu Desktop profile. Pass --dagu-home or --config to use another profile.
...
```

The command reads the runs of the desktop profile.
`~/.local/bin/dagu --dagu-home /tmp/other status nightly-backup` reads
`/tmp/other` and prints no warning.

### Two Services on One Profile

```text
$ dagu start-all --lifeline=stdin < pipe-a &
$ dagu start-all --lifeline=stdin < pipe-b
Another Dagu serves this profile (process 4242)
```

The second exits with code 1 and opens no listener. A `start-all` with
`--dagu-home` of another folder has another profile ID and starts.

### Closing the Lifeline

A run of `nightly-backup` runs for ten minutes under the desktop service.
The host closes the service's standard input.

1. `POST /api/v1/dags/etl/start` answers `503` with
   `Dagu is stopping and admits no new runs`.
2. The service exits with code 0. No signal reaches the run.
3. The run finishes and records `succeeded`.
4. A new desktop service starts and shows the run's status.

### First Setup

The users folder is empty. The app sends over the socket:

```text
POST /api/v1/desktop/setup
{"username": "alice", "password": "<generated>"}
```

The answer holds `storeId`, `userId`, and `username`. A request over the
socket without a credential then acts as `alice`. The same request over
TCP answers `404`, and `POST /api/v1/auth/setup` over TCP answers `403`
with `Set up Dagu in Dagu Desktop`.

### Port in Use

Another process holds port 8080. The report pipe receives:

```json
{"instanceId": "4b3f6f8e-2d1c-4a9e-9f0e-6c5d4b3a2f10", "url": null, "tcpError": "listen tcp 127.0.0.1:8080: bind: address already in use", "storeKeyFingerprint": "<fingerprint>"}
```

Schedules keep firing, and the window works over the socket.

### Ineligible Profile

`config.yaml` sets `public_url: https://dagu.example.com`.
`dagu desktop report` prints:

```json
"eligibility": {"verdict": "none", "reason": "fixed-address", "message": "This profile is served at a fixed address (public_url)"}
```

`dagu start-all --lifeline=stdin` on that profile exits with code 1 and
`This profile cannot run in Dagu Desktop: This profile is served at a fixed address (public_url)`.

### MCP Client Configuration

```json
{
  "mcpServers": {
    "dagu": {
      "command": "/Users/alice/.local/bin/dagu",
      "args": ["mcp"],
      "env": {"DAGU_MCP_API_KEY": "<the client's API key>"}
    }
  }
}
```

The client's calls reach the desktop service over the socket and act as
that API key. While Dagu is stopped, each call returns `Dagu is not
running`, and calls work again once it is back.

## Conformance

Black-box tests go in `conformance/spec110_desktop_mode/`. Each part of
#4474 adds the tests for the sections it implements, where the binary
shows them, such as closing the lifeline without signaling a running run,
and a second socket server refused by the profile lock.
