# RFC 033: Dagu Desktop

- **Status:** Proposed
- **Date:** 2026-12-01
- **Affected areas:** `desktop` (new Tauri project), `cmd` (`start-all`),
  `launcher` (run binaries), `upgrade` (install ownership),
  `serviceregistry`, `service/frontend` (local transport, desktop session,
  setup, terminal, update banner), `ui` (desktop session), `cmn/config`,
  `.github/workflows` (release, CI, package repositories), and `docs`

## Summary

Ship Dagu Desktop, one signed app for macOS, Windows and Linux. It installs
the released `dagu` binary as a per-user background service that starts at
login and keeps scheduling whether the app is open or not. The app is the
control surface: a menu bar or tray icon, a window that shows the web UI,
start and stop, and updates. A user installs it like any other app and is
working in the UI within seconds: no terminal, no service setup, no
`/setup` page.

Quitting Dagu Desktop closes the window and the tray icon only. Schedules
keep firing until the user stops Dagu on purpose, and admitted runs keep
running through stops and updates, within the limits stated below.

The app is built with Tauri v2. It reuses the web UI, and it does not
change how the existing installers, Homebrew, npm or Docker install Dagu.

## Problem statement

Dagu is easy to install on a server and hard to install on a workstation:

- macOS and Linux have no GUI install. The paths are `installer.sh`
  (`curl | bash`), Homebrew and npm. Each needs a terminal, and only
  `installer.sh` sets up a background service.
- Windows has a GUI installer (`scripts/installer.iss`), but it needs admin
  rights and installs a machine-wide Windows service. It has no tray icon
  and no app window; the Start menu entry opens a browser.
- A scheduler that stops when a window closes is useless. A workstation
  install must keep Dagu running in the background, and today only users
  who can set up a LaunchAgent, a systemd unit or a Windows service get
  that.
- A background Dagu started by launchd or systemd sees a minimal `PATH`, so
  steps miss tools from Homebrew, nvm or `~/.local/bin`. Spec 109 fixes that
  for services on macOS and Linux, but a user still cannot tell why a step
  failed.
- Nothing on the desktop shows whether Dagu is running, on which port, or
  where its data lives.
- The first visit to the UI asks for an admin account, a step a single user
  on their own laptop does not need.
- `dagu computer` steps need macOS Accessibility and Screen Recording. Today
  the user grants them to Terminal or to a bare `dagu` binary whose identity
  changes with each unsigned build.

## Goals

- One download per OS that opens to a working UI. The DMG, the Windows
  installer and the AppImage need no admin rights; the Linux packages use
  the system package manager.
- Dagu runs in the background from login to logout, whether the app is open
  or not, and restarts when it exits unexpectedly.
- The menu bar or tray shows whether the web UI is ready and what state the
  scheduler is in, and lets the user open, stop and start Dagu.
- Steps see the same commands as the user's terminal, within what each
  platform allows.
- Admitted runs survive Stop, updates, and crashes of the app, the
  supervisor and the server, with the exceptions in Supervisor and stop
  semantics.
- The app, the `dagu` CLI it installs, editors and MCP agents share one
  Dagu profile.
- The app updates itself and the Dagu it runs. On macOS, Windows and the
  AppImage, the previous version stays bootable until the new one has
  proven ready, without the GUI.
- Signed on macOS (Developer ID, notarized) and Windows (Artifact Signing);
  signed package repositories on Linux.
- x86_64 and arm64 on macOS and Windows.

## Non-goals

- Mac App Store, Microsoft Store, Flatpak or Snap. Their sandboxes block
  running arbitrary commands, which is what Dagu does.
- Running Dagu while nobody is logged in on macOS and Windows. That stays
  with the existing service installers.
- Keeping runs alive across logout or reboot. The OS ends the user's
  processes then, runs included, as it does for any per-user service.
- Rollback for the Linux packages. The package manager owns those files;
  `apt` and `dnf` downgrades are the recovery.
- Managing remote Dagu servers or several local profiles from the app.
- More than one Dagu Desktop per user.
- Replacing the Windows service installer, Docker images or the Helm chart.
- A UI built for the app. The window shows the existing web UI.

## User experience

### First launch

1. The user opens `Dagu-Desktop.dmg` and drags Dagu Desktop to
   Applications, runs `Dagu-Desktop-setup-x64.exe` (or `-arm64`), opens the
   AppImage, or installs the `dagu-desktop` package from the apt or yum
   repository.
2. Dagu Desktop reads the Dagu profile of the login shell, registers the
   background service and starts it. On macOS the system shows its usual
   notice that Dagu Desktop added a background item.
3. A window shows a splash page while Dagu starts. Within about three
   seconds it shows the workflows page, signed in.
4. A short welcome panel says that Dagu keeps running in the background
   after the window closes, shows the data folder and the web UI address,
   and offers "Install the command line tool". When the shell exported
   credentials, it lists them and offers to keep each one in the OS
   keychain for the service.

### Everyday use

- The menu bar or tray icon shows two states: the web UI (ready, starting,
  stopped, failed) and the scheduler (starting, active here, standby behind
  another process or host, or not running). Its menu has Open Dagu, Open in
  Browser, the URL, Stop Dagu or Start Dagu, Open Data Folder, Show Logs,
  Check for Updates, Settings and Quit Dagu Desktop.
- Closing the window hides it. Quit Dagu Desktop removes the tray icon;
  Dagu keeps running and scheduling. The menu item says so: "Quit Dagu
  Desktop (Dagu keeps running)".
- Stop Dagu stops admitting runs, after a confirmation: "Scheduled
  workflows will not run while Dagu is stopped. Runs in progress keep
  running." Dagu stays stopped across logins until Start Dagu.
- Dagu Desktop itself also starts at login by default, hidden in the tray,
  so the state stays visible. Settings can turn that off without affecting
  the background service.
- The desktop window has no Sign out: it acts as the desktop user. Open in
  Browser reaches the same server through its normal sign-in page for any
  other account.
- Links that leave Dagu open in the default browser.

### Existing Dagu install

When another Dagu already serves the selected profile, such as the
`installer.sh` LaunchAgent, a Homebrew service, a systemd unit, the Windows
service or a `dagu start-all` in a terminal, Dagu Desktop does not register
its own service, and it never starts, stops or updates that server.

- The tray reads "Run by launchd" (or Homebrew, systemd, the Windows
  service, another process) and shows the server's address.
- Dagu Desktop opens that server in its window only when the server has
  opted in to the local transport and bound the user's OS account to a
  Dagu user (see Account binding). Otherwise the window explains the
  situation and offers Open in Browser, which uses the default browser and
  its normal sign-in page. No desktop credential reaches that server.
- A later phase adds "Let Dagu Desktop run Dagu", which turns off the other
  service, registers Dagu Desktop's, and keeps the data folder.

### Command line tool

- macOS: "Install Command Line Tool..." creates `/usr/local/bin/dagu` as a
  link to the desktop CLI (see Profile and environment), after the system
  admin prompt.
- Windows: the installer offers "Add dagu to PATH" for the current user.
- Linux: the AppImage and the packages offer a link in `~/.local/bin`; the
  packages never write `/usr/bin/dagu`.
- The desktop CLI uses the desktop profile unless the caller sets
  `DAGU_HOME` or passes `--dagu-home`, so a terminal and the app agree after
  a folder change.
- The app never replaces a `dagu` installed by Homebrew, `installer.sh`,
  the Windows installer or a distribution package. When one exists, the
  welcome panel shows both versions.

### Updates

- The app checks for updates daily and downloads them in the background.
  The tray offers "Restart to Update".
- An update stages the new version next to the current one. When Dagu is
  running, the background service switches to it; scheduling pauses for a
  few seconds and admitted runs keep running. If the new version does not
  prove ready within 60 seconds, the service returns to the previous
  version on its own, and the tray says so the next time it runs.
- A stopped Dagu stays stopped; only its version changes.
- The web UI update banner inside the app is replaced by that prompt. In an
  outside browser it names the owner of the install, for example "Update
  from Dagu Desktop" or "Update with apt".
- `dagu upgrade` on any binary Dagu Desktop installed exits with the same
  message.

### Uninstall

- Windows: the uninstaller records the stopped state, stops Dagu through
  the supervisor, removes the logon task, the launcher and the per-user
  versions, and keeps the data folder.
- Linux packages: removal stops the user units of running user managers and
  keeps the data folder. The AppImage has "Remove Dagu Desktop" in
  Settings, which also removes the autostart entry, the unit and the CLI
  link.
- macOS: Settings has "Remove Background Service", which stops Dagu and
  unregisters it before the user deletes the app. An app deleted without it
  leaves an entry that fails to start, which System Settings lists under
  Login Items and can remove.

### Failures

| Failure | What the user sees |
| --- | --- |
| Port taken | The server binds another port and publishes it; the app follows. |
| Dagu exits repeatedly | The supervisor restarts it with backoff. After three failures in a minute the tray shows "Dagu keeps stopping" with Show Logs. |
| No readiness in 30 s | The splash page shows the last log lines, Retry and Show Logs. |
| Scheduler on standby | The UI works; the tray shows "Scheduler active on <host>" or "waiting for <pid>". |
| Background items not allowed (macOS) | The tray shows "Allow Dagu Desktop in Login Items" with a button that opens System Settings. |
| Another server for this profile | Dagu Desktop attaches to it when it has opted in and bound the user, else offers Open in Browser. With two candidates the app asks which one. |
| Local transport unsafe | The runtime folder or the socket is not private, or is a link: the app refuses to connect and shows why. |
| Desktop user disabled, deleted or unbound | The window says so and offers to bind another admin or create one. |
| Update fails to prove ready | The service is back on the previous version; the tray shows the reason and Show Logs. |
| Update signature invalid | The update is discarded and the tray says so. |
| Keychain unavailable | Signing in to the window does not need it. Credentials the service needs stay in the shell; Settings explains. |
| Login shell unreadable | Steps run with the fallback directories of Spec 109; Show Logs has the warning. |

## Design

### Overview

```
OS service manager (per user, at login)
 |  launchd agent (macOS) | systemd user unit (Linux) |
 |  Task Scheduler logon task (Windows) | XDG autostart (Linux fallback)
 |
 +-- launcher                          stable path, reads the transaction
      |                                state, picks a version, owns rollback
      +-- versions/<v>/dagu-desktop --supervise     supervisor
           |  holds the profile start lock; IPC on a private socket
           |
           +-- versions/<v>/dagu start-all          stdin = lifeline
                |  TCP listener for browsers (builtin auth)
                |  local socket for Dagu Desktop (peer-checked)
                |
                +-- dagu start ...    one per run, own process group,
                     from <data>/desktop-run-binaries/<sha256>/dagu

Dagu Desktop window and tray (Tauri, Rust)
 |  WebView -> app-owned proxy on 127.0.0.1 -> local socket
 |  stages updates; never owns the update transaction
```

Registrations point only at the launcher, which never moves, so they never
change after registration. The launcher picks the version to run from the
transaction state. The supervisor of that version reads the desktop
settings, starts `dagu start-all`, restarts it with backoff, and answers
`start`, `stop` and `status` from the app.

### Desktop settings and transaction state

Two per-user files live in a folder only the OS user can open:

| OS | Folder |
| --- | --- |
| macOS | `~/Library/Application Support/Dagu Desktop` |
| Linux | `~/.local/share/dagu-desktop` |
| Windows | `%LOCALAPPDATA%\Dagu Desktop` |

- `settings.json`: the desired state (running or stopped), the desktop
  profile (see Profile and environment), the port preference and
  coordinator choice. It holds no credential.
- `versions/state.json`: the update transaction (see Update transaction).

Writers replace each file atomically and hold a lock file while doing so.
The launcher, the supervisor and the app read them at each start.

### Background service per OS

The launcher has a stable path per OS: inside the bundle on macOS
(`Contents/MacOS/dagu-desktop --launch`), and `bin/` under the per-user
folder on Windows and the AppImage. Linux packages use
`/usr/lib/dagu-desktop/dagu-desktop --launch`.

| OS | Registration | Restart of the launcher | Start | Stop |
| --- | --- | --- | --- | --- |
| macOS 13+ | `SMAppService.agent` with a fixed plist in the bundle (`Contents/Library/LaunchAgents/sh.dagu.desktop.agent.plist`): `BundleProgram`, `RunAtLoad`, `KeepAlive` with `SuccessfulExit` false | launchd, on a non-zero exit | `register()` | stop intent, IPC stop, exit 0, `unregister()` |
| Linux with systemd | user unit `dagu-desktop.service`, `Restart=on-failure`, `KillMode=process` | systemd | `systemctl --user enable --now` | stop intent, IPC stop, `systemctl --user disable` |
| Windows | Task Scheduler task, below | the task's repetition trigger | enable and run the task | stop intent, IPC stop, disable the task |
| Linux without systemd | XDG autostart entry | none | write the entry and start the launcher now | stop intent, IPC stop, remove the entry |

"Stop intent" means `settings.json` records the stopped state first. The
launcher and the supervisor read it at start and exit 0 when it says
stopped, so a trigger racing with Stop cannot start Dagu again.

#### macOS registration lifecycle

- `settings.json` records the bundle path at registration and a phase
  (`registering`, `registered`, `unregistering`).
- On every launch the app compares the current bundle path with the
  recorded one. When they differ, it calls the asynchronous
  `unregister(completionHandler:)`, waits for completion, then registers
  from the current path. An interrupted phase is retried at the next
  launch.
- `requiresApproval`, at any time, shows the Login Items prompt; the agent
  runs once the user approves.
- An update replaces the bundle in place. The plist does not change, so the
  registration stays. To run the new launcher, the app asks the running
  launcher over IPC to exit with a restart code; launchd starts the new
  one.

#### Windows task lifecycle

- The task runs the launcher for the current user with `InteractiveToken`,
  `LeastPrivilege`, a logon trigger and a repetition trigger every five
  minutes, `IgnoreNew` for overlaps, start and keep running on battery, and
  an execution time limit of `PT0S`.
- The launcher is short-lived. It exits at once when the stop intent is
  set or a healthy supervisor already holds the profile start lock.
  Otherwise it starts the supervisor with `CREATE_BREAKAWAY_FROM_JOB`, so
  the supervisor, `start-all` and every run live outside the task's job and
  outside the task's lifetime, then exits. The repetition trigger is the
  restart: a crashed supervisor is back within five minutes, without the
  finite restart count of Task Scheduler.
- If the task's job does not allow breakaway, the launcher does not start
  Dagu. It records the reason, and the tray shows it. Dagu never runs with
  runs inside a job that ending the task would kill.
- This breakaway is new work. The Windows service path today uses a chosen
  parent process and `CREATE_NO_WINDOW` instead
  (`internal/launcher/service_windows.go`).

#### Linux

- With systemd, the unit runs the launcher; `Restart=on-failure` restarts
  it.
- Without systemd, an XDG autostart entry starts the launcher at desktop
  login, and Start Dagu starts it at once. Nothing restarts a crashed
  supervisor; the tray shows "Dagu is not running" and Start Dagu. That is
  the whole guarantee on such systems.

### Supervisor and stop semantics

- The supervisor holds the profile start lock (see Port, discovery and
  readiness) for its lifetime, so only one supervisor runs per profile.
- It listens on a socket in the private runtime folder for `start`, `stop`
  and `status`.
- It holds a pipe to `dagu start-all`'s standard input. New in `start-all`:
  with `--lifeline=stdin`, the server stops gracefully when its standard
  input closes, as on SIGTERM. Windows has no signal a windowless process
  can send to `dagu`, and a supervisor that dies abruptly still closes the
  pipe.
- Stop closes the lifeline and waits for `start-all` to exit, up to 30
  seconds, before it kills it.
- Admission ends when the lifeline closes: the scheduler stops creating and
  dequeuing runs. Queued runs stay queued and start after the next Start.
  Phase 0 makes the hand-off atomic: a queue item is removed only after its
  `dagu start` process exists, so a launch cut short by Stop leaves the
  item queued.
- Stop and Update must never end admitted runs. During shutdown `start-all`
  calls `launcher.StopRuns`, which signals runs when
  `signal_handling.enable_propagation` is set and waits for
  `signal_handling.drain_timeout` (`internal/cmd/startall.go`,
  `internal/cmd/context.go`). The supervisor starts `start-all` with
  propagation off and no drain, whatever the shared config says, and
  Settings notes the override.
- Exceptions to run survival:
  - Logout and reboot end runs.
  - Agent steps that use the managed OpenCode host lose their session,
    because `start-all` owns that host and stops it on shutdown
    (`internal/cmd/startall.go`, `internal/opencodehost`). Those steps fail
    and follow their retry policy. Moving the host out of the server's
    lifetime is an open question.
  - Runs started from an executable set with `DAGU_EXECUTABLE` keep running,
    but a sub-run they start after an update uses whatever is at that path.

### Local transport

The window never talks to the TCP port, and Dagu Desktop never sends a
password or token to a server it has not identified through the OS.

- The server serves its HTTP API, including server-sent events and the
  terminal WebSocket, on a Unix domain socket as well as on TCP. Windows 10
  1803 and later support Unix domain sockets.
- The socket lives in a runtime folder only the OS user can open:
  `$XDG_RUNTIME_DIR/dagu-desktop` on Linux, a `dagu-desktop` folder under
  the per-user `$TMPDIR` on macOS, and `run` under the per-user folder on
  Windows, with a protected DACL for the user.
- Socket paths are limited to about 100 bytes on macOS and Linux and 108 on
  Windows. When the path would be longer, the server uses a short fallback:
  `/tmp/dagu-<uid>/` on macOS and Linux, created with mode `0700` and
  checked for ownership, and `%TEMP%\dagu-<random>\` with a protected DACL
  on Windows. The chosen path goes into the registry entry.
- Before connecting, the app checks both the folder and the socket: owner
  is the OS user, no access for anyone else (mode bits, or the effective
  DACL on Windows, where the socket is itself a reparse point), and neither
  is a symbolic link or an unexpected reparse point. Any failure means no
  connection.
- The server checks the peer of each connection: `SO_PEERCRED` on Linux,
  `LOCAL_PEERCRED` on macOS. On Windows the folder and socket DACLs are the
  check.
- Stale sockets: a server removes an existing socket only while it holds
  the profile start lock and only after a connection attempt to it fails.
  A live listener is never removed.

### Account binding

A socket connection proves an OS account, not a Dagu user. The binding
between the two lives on the server:

- A Dagu user record may carry one bound OS account (UID on macOS and
  Linux, SID on Windows). A request over the local socket acts as the user
  bound to the peer's OS account, with that user's roles. Requests from an
  unbound account are refused.
- The local transport requires builtin auth. A server whose config selects
  another auth mode does not open the socket, and the window offers Open in
  Browser.
- The desktop-managed server runs with builtin auth whatever the shared
  config selects, and Settings notes the override.
- In desktop mode the setup endpoint is served only over the socket. When
  no user exists, Dagu Desktop calls it with the OS user name; setup creates
  the admin and binds the caller's OS account in one write. A crash after
  that write leaves a bound admin, which the next start finds through the
  socket, so no client-side state is needed to recover. The password setup
  generates goes to the OS keychain for outside browsers; without a
  keychain it is discarded, and Settings offers "Set a browser sign-in
  password".
- Desktop mode ignores `auth.builtin.initial_admin` from the environment
  and the config before secret files are loaded
  (`internal/cmn/config/loader.go`), so a leftover bootstrap setting cannot
  block a start.
- An existing server opts in with `server.local_socket: true`. Its admins
  bind an OS account to a Dagu user in the UI ("Use from Dagu Desktop on
  this computer"), which records the binding for that server only. A
  service running under another OS account cannot be reached through a
  socket in the user's folder and stays browser-only.
- Rebinding: an admin can move a binding to another user or remove it.
  Password changes do not affect the binding. A disabled or deleted bound
  user ends socket access at once.

### Desktop session in the web UI

The UI today loads the user and opens server-sent events with a JWT from
`localStorage` (`ui/src/contexts/AuthContext.tsx`,
`ui/src/hooks/SSEManager.ts`), and the terminal WebSocket takes a token in
its query (`internal/service/frontend/terminal/handler.go`).

- Responses over the local socket mark the page as a desktop session in the
  template config. In that mode the UI loads the current user from the
  server without a token, opens server-sent events without one, and hides
  Sign out.
- The server derives the principal of every socket request, REST, SSE and
  WebSocket upgrade alike, from the bound OS account. Roles apply as for
  any request.
- The terminal is supported. Its WebSocket upgrade over the socket is
  authenticated the same way and needs no token.
- Over TCP nothing changes: browsers use tokens as today.

### Desktop proxy

The WebView loads `http://127.0.0.1:<p>/` from a reverse proxy that Dagu
Desktop binds for its own lifetime, and the proxy forwards each request,
streaming responses and WebSocket upgrades included, to the socket.

- Access: the proxy accepts a request only with its own `Host` and an
  `HttpOnly`, `SameSite=Strict` cookie that it sets when the window opens a
  one-time URL. Unsafe methods and upgrades also need an `Origin` equal to
  the proxy origin.
- Isolation from other loopback listeners: cookies are scoped to a host,
  not a port, so a cookie for `127.0.0.1` would reach any port the page
  requested. The proxy therefore adds a Content Security Policy to every
  response that limits `connect-src`, `img-src`, `media-src`, `font-src`,
  `frame-src`, `form-action` and `base-uri` to `'self'`, and the WebView
  blocks navigation to any other origin. No request from the window can
  reach another port, so the cookie cannot either.
- Identity change: the proxy records the server's instance ID. When the
  socket answers with another instance, or the proxy restarts, the app
  closes open streams and WebSockets, clears the WebView's session data and
  reloads the window.

### Profile and environment

- The canonical profile inputs are the `DAGU_*` path settings
  (`DAGU_HOME`, `DAGU_CONFIG`, and the `paths` overrides such as the data,
  DAG, log and service registry folders), `XDG_CONFIG_HOME`,
  `XDG_DATA_HOME`, and `HOME`. Relative values resolve against the login
  shell's home folder.
- On the first start Dagu Desktop reads those inputs from the login shell,
  the same way Spec 109 reads `PATH`, resolves them to absolute values, and
  stores them as the desktop profile in `settings.json`. Precedence follows
  the CLI (`internal/cmn/config/path.go`, `loader.go`): explicit settings,
  then the legacy `~/.dagu`, then the XDG layout.
- Credentials are never captured. Variables that Dagu treats as secrets, and
  any `DAGU_*` name ending in `TOKEN`, `SECRET`, `PASSWORD` or `KEY`, are
  left out of the profile and out of any export lines. When the shell had
  them, the welcome panel lists them and offers to keep each in the OS
  keychain; the supervisor passes kept credentials to `start-all` in its
  environment at start. Settings can remove them.
- The desktop CLI is the bundled `dagu` behind the `install-owner: desktop`
  marker. When neither `DAGU_HOME` nor `--dagu-home` is given, it reads the
  desktop profile from `settings.json` and applies it as defaults. So a
  folder change in Settings reaches the CLI on every OS, without shell
  edits.
- The welcome panel and Settings show the effective folders as the server
  reports them.
- `PATH`: on macOS and Linux the supervisor sets `DAGU_LOGIN_SHELL_PATH` to
  `always`, since the server's parent is the supervisor, not launchd or
  systemd (Spec 109). On Windows a task gets the user's environment from
  the registry, user `PATH` included, so terminal parity there covers what
  Windows itself provides; Spec 109 does not apply.
- Other variables: `DAGU_HOST=127.0.0.1`, `DAGU_DESKTOP=1`, and
  `DAGU_COORDINATOR_ENABLED=false` unless Settings turns the coordinator
  on.

### Port, discovery and readiness

- Profile identity: a profile ID is the SHA-256 of the resolved data folder
  and config file paths. Each server has a random instance ID per start.
- Start lock: the supervisor holds `<data>/desktop/start.lock` for its
  lifetime, so two supervisors cannot run the same profile at once.
- The server binds the saved port, else 8080, else a port the OS picks, and
  only then writes its registry entry, so the published address is always
  the one in use.
- New in the server: the web server registers itself in the service
  registry (`internal/serviceregistry`, next to `coordinator` and
  `scheduler`) with its URL, host name, process ID, instance ID, profile
  ID, and socket path when it has one. The entry is discovery data only and
  holds no credential. The health endpoint returns the instance ID and the
  profile ID too, so a candidate is verified live, not only listed.
- Before registering its service, Dagu Desktop looks for a server of the
  selected profile:
  1. Registry entries with the same profile ID on this host, verified
     through the health endpoint. Entries from other hosts on a shared
     folder are reported, never attached.
  2. Known services without an entry: the `installer.sh` LaunchAgent and
     unit, Homebrew's default profile, and the Windows service. Their
     definitions give a candidate folder and port, but a config file can
     override both, so such a candidate counts only when its health
     endpoint reports the profile ID. Older versions report none and are
     offered as Open in Browser only.
  3. A held scheduler lock in `<data>/scheduler/locks`, reported with its
     holder even when no web server answers.
- With several candidates for one profile, the app lists them and asks.
- Readiness: web ready means the health endpoint of the expected instance
  answers. The scheduler reports `starting` until its queue watcher and
  entry reader are running, then `active` or `standby`
  (`internal/service/scheduler/scheduler.go` marks itself active earlier
  today; Phase 0 adds the `starting` state). An update proves ready when
  the web is ready and the scheduler is `active` or a valid `standby`.

### Run binaries

Runs relaunch Dagu from `Paths.Executable`. Inside an app bundle that path
changes when the app updates, an AppImage unmounts its files when it exits,
and on Windows a running binary blocks the update.

Today `start-all` copies its binary to `<data>/run-binaries/` only when the
Windows service runs it (`internal/cmd/startall_service.go`); elsewhere the
copy is a no-op (`internal/launcher/service_other.go`), and cleanup removes
every other `dagu-` entry by name (`internal/launcher/run_binary.go`).
Desktop mode uses a separate, content-addressed store that the old cleanup
never touches:

- `<data>/desktop-run-binaries/<sha256>/dagu`, written once and verified by
  hash.
- Each process that executes a copy holds a shared lock on
  `<sha256>/lock` for its lifetime. A parent opens the lock before
  spawning and passes the locked descriptor to the child (inherited on
  Unix; on Windows the running image itself cannot be deleted), so the
  claim never lapses between spawn and the child's start, even if the
  parent dies.
- Cleanup removes a copy only when it can take the exclusive lock without
  waiting and the copy is not the current build.
- Copies in the old `run-binaries` folder are left alone until no running
  process executes them, checked against the process table, and only then
  removed.

### Install ownership and upgrades

- Every folder that holds executables Dagu Desktop installs carries an
  `install-owner` marker: `desktop` for the app bundle, the per-user
  versions and the desktop CLI; `apt` or `dnf` for the package paths;
  `managed-copy` for the run-binary store.
- `DetectInstallMethod` (`internal/upgrade/upgrade.go`) resolves links,
  reads the marker of the executable's folder first, and only then applies
  today's rules. `CanSelfUpgrade` refuses each owner with its instruction:
  "Update from Dagu Desktop", "Update with apt" or "Update with dnf", or
  "This is a copy for runs". `canUpgradeFromWeb` checks `CanSelfUpgrade`
  first, so the web upgrade follows.
- `UpdateBanner.tsx` shows the instruction. Inside the desktop window the
  banner is hidden and the app shows its own prompt.

### Update transaction

The launcher owns the transaction, so it completes or rolls back without
the GUI.

- Installed versions live in `versions/<version>/` under the per-user folder
  on every OS: the supervisor and `dagu`, as signed in the release. On
  macOS the app copies them out of the bundle; on Windows and the AppImage
  the GUI copies them from the newly installed files. Registrations never
  point there; only the launcher does.
- `versions/state.json` holds `committed` (the last version that proved
  ready), `candidate`, a phase (`staged`, `testing`, `committed`,
  `failed`), an attempt count and a deadline.
- The GUI stages: it copies a new version, verifies its signature, and sets
  `candidate` with phase `staged`. When the desired state is running, it
  asks the launcher to switch.
- The launcher, at every start, runs `candidate` when the phase is `staged`
  or `testing` and the attempt count allows, setting `testing` and a
  60-second deadline. When the server proves ready (see readiness), the
  launcher sets `committed`. When the deadline passes, or the candidate
  exits three times, it sets `failed` and runs `committed` again.
- A stopped Dagu only stages; the switch happens at the next Start.
- The previous committed version stays installed until a newer one has
  committed. If the GUI never starts after an installer or updater
  replaced it, the launcher keeps running `committed`, which nothing
  replaced.
- Data compatibility: a release that changes persisted data in a way older
  versions cannot read, such as an index version bump, says so in its
  updater metadata. The launcher then treats a failed candidate as stop
  instead of rollback and reports it, since the previous version could not
  read the data.
- Linux packages: the package manager replaces `/usr/lib/dagu-desktop`, and
  the transaction does not apply; see Linux packages and repositories.

### WebView policy

- Pages from the proxy get no Tauri capabilities. Only the bundled splash
  page may call the app, and only `retry` and `open_logs`.
- Navigation is limited to the proxy origin. Other URLs, `target=_blank`
  links and downloads go to the default browser or the Downloads folder.
- DevTools are off in release builds.

### Packaging

- **macOS:** `Dagu Desktop.app`, bundle ID `sh.dagu.desktop`, in a
  universal DMG; macOS 13 or later for `SMAppService`. Tauri builds
  `universal-apple-darwin`; the `dagu` sidecar is a universal binary made
  with `lipo` from the two darwin archives and placed with Tauri's
  `externalBin` naming. The app, the sidecar and the DMG are signed with
  the Developer ID certificate, with the hardened runtime, notarized and
  stapled.
- **Windows:** NSIS installers for x64 and arm64, per user
  (`currentUser`), no admin rights, with the WebView2 bootstrapper. Tauri's
  MSI is per machine and needs admin, so it is not used. The Inno Setup
  installer stays as the "Windows service" install for machines that run
  Dagu without a logged-in user. The app, `dagu.exe` and the installers
  are signed with Azure Artifact Signing through jsign.
- **Linux:** an AppImage for x86_64 from Tauri, built on Ubuntu 22.04, which
  bundles WebKitGTK; `.deb` and `.rpm` built with nfpm, not Tauri's
  bundler, which would put the `dagu` sidecar in `/usr/bin`. arm64 follows.

### Linux packages and repositories

- Supported: Ubuntu 22.04 and later, Debian 12 and later, Fedora 40 and
  later, and other releases that ship WebKitGTK 4.1. RHEL 9 ships only the
  4.0 ABI and is not supported by the packages; the AppImage covers it.
- Layout: `/usr/lib/dagu-desktop/` holds `dagu-desktop` and `dagu` with an
  `install-owner` marker; `/usr/bin/dagu-desktop` starts the app; the user
  unit is `/usr/lib/systemd/user/dagu-desktop.service`. No `/usr/bin/dagu`.
- Dagu Desktop enables the unit for each user who runs it. On upgrade the
  package asks running user managers, lingering ones included, to restart
  the unit where it is active: `deb-systemd-invoke --user try-restart` on
  Debian and Ubuntu, `%systemd_user_postun_with_restart` on Fedora. A unit
  the user disabled with Stop stays disabled. Logged-out users get the new
  version at their next login.
- Removal stops the unit in every running user manager, lingering ones
  included. Users who were logged out keep an enablement link to a unit
  that no longer exists; systemd skips it, and reinstalling the package
  restores it. All data stays.
- The release publishes `dagu-desktop` to apt and yum repositories with
  `stable` and `preview` components, signed with a project GPG key, as
  static files on project hosting. Install docs show the one-time setup of
  the key and `/etc/apt/sources.list.d/dagu.list` or
  `/etc/yum.repos.d/dagu.repo`.
- AppImage: on first run Dagu Desktop copies the launcher, the supervisor
  and `dagu` out of the image into the per-user folder, and the CLI link
  points at that `dagu`. The unit and the autostart entry point at the
  launcher there, so moving or deleting the download breaks nothing.

### macOS privacy grants

`dagu computer` steps run in `dagu` processes started from the run-binary
store, whose path changes with each build. macOS should charge their
Accessibility and Screen Recording use to the responsible process, the
Dagu Desktop agent, but this RFC does not assume it. The signed alpha must
show which executable macOS names in the prompt, and that a grant survives
an update for a scheduled run. If it does not, computer steps run through a
stable, signed helper inside the bundle.

### Repository layout

```
desktop/
  src-tauri/        Rust app, launcher and supervisor, tauri.conf.json,
                    capabilities, icons, the launchd plist, systemd unit,
                    autostart and task templates
  packaging/        nfpm configs and package scripts for .deb and .rpm
  splash/           static splash page (HTML, CSS, no build step)
```

Icons come from `assets/images/brand-mark.png` (512x512). The macOS menu
bar template icon comes from the logo in `ui/src/components/DaguMark.tsx`.
The `dagu-desktop` binary name avoids a clash with `dagu` on
case-insensitive file systems.

### Build and release

- A new `desktop` job in `.github/workflows/release.yaml` runs after
  `goreleaser`, as `windows-installer` does, on `macos-15` (deployment
  target macOS 13), `windows-latest`, `windows-11-arm` and `ubuntu-22.04`.
  Each downloads the released archives of its OS and architecture, so the
  app wraps the exact published binaries.
- The `MACOS_*` secrets of the `release` environment map to Tauri's
  `APPLE_*` variables. Windows reuses `.github/actions/artifact-signing`
  through a Tauri `signCommand`. New secrets: `TAURI_SIGNING_PRIVATE_KEY`,
  `TAURI_SIGNING_PRIVATE_KEY_PASSWORD`, and the repository GPG key.
- Each target uploads immutable, versioned, signed updater payloads with
  their signatures: the `.app.tar.gz` for macOS, the NSIS installers, and
  the AppImage. Stable download names (`Dagu-Desktop.dmg`,
  `Dagu-Desktop-setup-x64.exe`, `Dagu-Desktop-setup-arm64.exe`,
  `Dagu-Desktop-x86_64.AppImage`) use the `.uploading` and `.previous` swap
  of the Windows installer job.
- The updater feed does not use GitHub's `releases/latest` alias, which can
  point at a release before its payloads exist and skips prereleases. A
  final job publishes each channel head only after every payload of the
  release is uploaded:
  - `stable` takes releases without a prerelease suffix; `preview` takes
    every release.
  - The job reads the channel's current head and writes the new one with a
    conditional write that fails when the head changed since the read, and
    only when the new version is greater. A release that finishes after a
    newer one therefore never moves the head back.
  - The apt and yum `stable` and `preview` components follow the same rule.
- `manual-release.yaml` gets the same jobs.

## Compatibility

- Release archives, `installer.sh`, Homebrew, npm, Docker and the Windows
  service installer do not change.
- `start-all` gains `--lifeline=stdin` and, in desktop mode or with
  `server.local_socket`, a socket listener. Without them it behaves as
  today.
- The health endpoint gains the instance ID, the profile ID and the
  scheduler state; existing fields stay.
- User records gain an optional bound OS account. Older versions ignore
  it.
- The desktop run-binary store is new; the old `run-binaries` folder keeps
  its behavior.
- Install detection reads ownership markers first; binaries without a
  marker are detected as today. The UI and API see new install method
  values: `desktop`, `apt`, `dnf`, `managed-copy`.
- Dagu Desktop and a separately installed CLI may share a profile while
  their versions differ, as two CLI versions can today.
- Removing Dagu Desktop keeps the data folder.

## Performance

- The window appears in under one second; the UI is ready in under three
  seconds on a cold start.
- The background service is `dagu start-all` as it runs today, plus a
  socket listener; Dagu Desktop adds no periodic work to it.
- The supervisor sleeps on its child and its IPC socket. On Windows the
  launcher wakes every five minutes, checks a lock and exits. The app polls
  one health endpoint every 10 seconds while open and reads no run or DAG
  directories. WebView memory is held only while the window is open.
- The proxy adds one local hop per request.
- Run-binary copies cost one hash and copy per new build, and one file lock
  per run process. Each kept version costs one copy of the binaries on
  disk.
- Sizes: the universal macOS binary is about twice a single-arch one; the
  AppImage adds WebKitGTK. Both are downloads, not runtime cost.

## Security

- The TCP listener stays on `127.0.0.1`, with builtin auth forced for the
  managed server.
- The window reaches the server only through the local socket. The OS
  limits the socket to the user, the app checks the folder and the socket
  before use, and the server checks the peer where the OS allows. A socket
  request acts only as the Dagu user bound to that OS account, with that
  user's roles.
- No password or token crosses TCP for the window, and the WebView stores
  none. The proxy accepts only its own cookie, `Host` and `Origin`, and its
  Content Security Policy keeps the window's requests on the proxy origin.
- Setup runs only over the socket in desktop mode, and binds the creating
  OS account.
- A server outside Dagu Desktop gets no desktop credential unless it opts
  in to the local transport and binds the user.
- Credentials from the shell are kept only in the OS keychain, never in
  settings files or generated exports.
- Updates are verified with a pinned minisign key, and Linux repositories
  with a GPG key. Losing either private key strands installed copies, so
  both are kept with an offline backup.
- macOS and Windows bundles are code signed; macOS bundles are notarized.
- The background service runs as the logged-in user, with that user's
  rights only.

## Rollout

1. Phase 0, core: the local socket transport with peer checks, account
   binding and `server.local_socket`; the desktop session in the UI and the
   terminal; setup over the socket only in desktop mode; the web server
   registry entry and the health fields; the scheduler `starting` state;
   `--lifeline=stdin`; desktop-mode overrides for auth, bootstrap and
   signal handling; atomic dequeue hand-off; the content-addressed run
   binary store; and install ownership markers.
2. Phase 1: macOS internal alpha, then a public preview on macOS, Windows
   (x64 and arm64) and Linux (AppImage, `.deb`, `.rpm`, repositories), with
   the updater on from the first public build.
3. Phase 2: "Let Dagu Desktop run Dagu" migration, Linux arm64, native
   notifications for failed runs, and the `dagu` CLI in the Linux
   repositories.
4. General availability: the docs recommend Dagu Desktop for workstations
   and the existing installers for servers.

## Verification and acceptance criteria

- Go tests:
  - the socket transport rejects another account's peer, an unbound
    account, an unsafe folder or socket, and a non-builtin auth mode;
  - a stale socket is replaced only under the start lock, and a live one
    never;
  - setup over TCP is refused in desktop mode; setup over the socket binds
    the caller and is idempotent after a crash;
  - the desktop session loads the user, SSE and the terminal without a
    token, with roles enforced;
  - desktop mode ignores the bootstrap settings and turns off signal
    propagation and drain; the lifeline stops `start-all` without signaling
    runs, also with propagation enabled in the config;
  - a queue item survives a launch cut short by Stop;
  - the run-binary lock survives a parent that dies right after spawn, and
    a sub-run started after a newer build arrived still finds its copy;
  - install ownership for every marker and for linked and copied binaries;
  - the registry entry and health endpoint carry the bound port, instance
    ID and profile ID; the scheduler reports `starting` until its queue
    watcher runs.
- Rust tests for the launcher's transaction state machine: staged, testing,
  committed, failed, and every interruption point.
- A `desktop.yaml` workflow on pull requests with `full-ci` and on every
  push to `main` that touches its paths, as `AGENTS.md` requires for heavy
  checks. Its path filter covers `desktop/**`, `internal/launcher/**`,
  `internal/upgrade/**`, `internal/service/frontend/**`,
  `internal/service/scheduler/**`, `internal/cmd/startall*`,
  `internal/cmd/login_shell_path*`, `internal/cmn/config/**`,
  `internal/cmn/loginshell/**`, `internal/cmn/cmdutil/**`,
  `internal/serviceregistry/**` and `ui/**`. It runs `cargo fmt`, `clippy`,
  tests, and unsigned bundles on every target.
- Service tests with real service managers:
  - Linux: a GitHub-hosted `ubuntu-24.04` runner with lingering enabled for
    the runner user, so `systemctl --user` works; and an Ubuntu container
    without systemd for the XDG fallback.
  - Windows: Windows VMs with an interactive logon, x64 and arm64, for
    Task Scheduler and breakaway.
  - macOS: the `macos-15` hosted runner, whose session is logged in, for
    `SMAppService`; where registration needs approval there, the alpha's
    manual check covers it.
  - Each test registers the service on a temporary profile, quits the app
    and checks that a scheduled DAG still runs, stops Dagu and checks that
    a run started before the stop finishes, kills the supervisor and checks
    that it comes back, and restarts the server and checks that the window
    reconnects with a new instance and no reused session.
- Interruption cases: a first start killed after setup, an update killed in
  each transaction phase, and a candidate that never proves ready, each
  ending on a committed, running version.
- Before each public release, a manual check on each OS: install, first
  sign-in, attach to an opted-in server and refuse one that has not opted
  in, `spctl` accepts the DMG, `apt` and `dnf` install, upgrade and remove,
  and the macOS privacy check above.

## Alternatives

- **The app runs Dagu as its own child process.** Simpler, but scheduling
  would stop whenever the user quits the app, which defeats a scheduler.
- **Signing in over TCP with a shared secret.** A listener that takes the
  port, or a relay, can capture what the app sends, and a token in the
  WebView's storage is readable by anything served from that origin. The
  local socket, account binding and the proxy avoid both.
- **Rewriting the service definition for each change.** The macOS plist is
  part of the signed bundle; a stable launcher with state files keeps
  registrations fixed everywhere.
- **Letting the GUI own updates.** The Windows installer and the Tauri
  updater exit or replace the GUI, which would leave a half-done switch
  with no owner. The launcher owns it instead.
- **Install the machine-wide Windows service from Dagu Desktop.** Runs
  without a logged-in user, but needs admin rights on every install and
  update. That case stays with the Inno installer.
- **No-login local mode** (`auth.mode: none` on `127.0.0.1`). Any local user
  or process could drive Dagu, and roles and the audit log lose their
  meaning.
- **Per-machine MSI**, or **merging Dagu Desktop into the Inno installer**.
  Both need admin rights and mix the workstation and server cases.
- **Wails v3 (Go).** Keeps one language, but it was not clearly stable at
  the time of writing, and packaging, signing and updates would be built by
  hand.
- **Electron.** Mature, but adds over 150 MB and a browser engine per app,
  against Dagu's small-host goal.

## Open questions

- Where the apt and yum repositories and the updater feed are hosted, and
  their domain.
- Whether Linux offers "Keep Dagu running after logout" through
  `loginctl enable-linger`, since systemd user units allow it without root
  on most distributions.
- Whether the managed OpenCode host moves out of the server's lifetime, so
  agent steps survive Stop and updates too.
