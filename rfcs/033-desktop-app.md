# RFC 033: Dagu Desktop

- **Status:** Proposed
- **Date:** 2026-12-01
- **Affected areas:** `desktop` (new Tauri project), `cmd` (`start-all`),
  `launcher` (run binaries), `upgrade` (install ownership),
  `service/scheduler` and `service/frontend` (admission, discovery record,
  local transport, desktop session, setup, terminal, update banner), `ui`
  (desktop session), `cmn/config` (profile resolution), `.github/workflows`
  (release, CI, package repositories), and `docs`

## Summary

Ship Dagu Desktop, one signed app for macOS, Windows and Linux. It runs the
released `dagu` binary under a per-user background service that starts at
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
  (`curl | bash`), Homebrew and npm. Each needs a terminal. `installer.sh`
  registers a background service itself; the Homebrew formula defines one
  (`.goreleaser.yaml`), but the user must start it with
  `brew services start dagu`; npm sets up none.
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
  or not, and comes back when it exits unexpectedly.
- The menu bar or tray shows whether the web UI is ready and what state the
  scheduler is in, and lets the user open, stop and start Dagu.
- Steps see the same commands as the user's terminal, within what each
  platform allows.
- Admitted runs survive Stop, updates, and crashes of the app, the service
  host and the server, with the exceptions in Admission and stop.
- The app, the `dagu` CLI it installs, editors and MCP agents share one
  Dagu profile.
- The app updates itself and the Dagu it runs. An update that the new app
  never completes leaves the previous Dagu running.
- Signed on macOS (Developer ID, notarized) and Windows (Artifact Signing);
  signed package repositories on Linux.
- x86_64 and arm64 on macOS and Windows.

## Non-goals

- Mac App Store, Microsoft Store, Flatpak or Snap. Their sandboxes block
  running arbitrary commands, which is what Dagu does.
- Running Dagu while nobody is logged in on macOS and Windows. That stays
  with the existing service installers.
- Keeping runs alive across logout or reboot. The OS ends the user's
  processes then, runs included, as it does for any per-user service. On
  Linux, where the user already enabled lingering (`loginctl
  enable-linger`), the user manager outlives the session, so the service
  and its runs may keep going after logout; Dagu Desktop neither relies on
  that nor prevents it.
- Automatic rollback to an earlier version. When a new version fails to
  start, the tray says so and offers the previous release's installer; see
  Updates.
- Managing remote Dagu servers or several local profiles from the app.
- More than one Dagu Desktop per user.
- Replacing the Windows service installer, Docker images or the Helm chart.
- A UI built for the app. The window shows the existing web UI.
- The web terminal on Windows. Dagu's terminal backend has no Windows
  pseudo-console today (`internal/service/frontend/terminal`), and this RFC
  does not add one; the desktop window hides the terminal there.

## User experience

### First launch

1. The user opens `Dagu-Desktop.dmg` and drags Dagu Desktop to
   Applications, or, without admin rights, to `~/Applications`; runs
   `Dagu-Desktop-setup-x64.exe` (or `-arm64`); opens the AppImage; or
   installs the `dagu-desktop` package from the apt or yum repository.
2. Dagu Desktop reads the Dagu profile of the login shell, registers the
   background service and starts it. On macOS the system shows its usual
   notice that Dagu Desktop added a background item.
3. A window shows a splash page while Dagu starts. Within about three
   seconds it shows the workflows page, signed in.
4. A short welcome panel says that Dagu keeps running in the background
   after the window closes, shows the data folder and the web UI address,
   and offers "Install the command line tool". When the shell exported Dagu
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
- Without a tray, such as GNOME without an indicator extension, the app
  detects that no status notifier host exists and stays a normal window
  whose Dagu Desktop menu holds the same controls. Closing it quits the app
  while Dagu keeps running, and opening the app from the launcher brings
  it back.
- When the runtime also gets browser-only mode, that window shows the
  bundled control page instead of the UI: Start and Stop Dagu, the state,
  Open in Browser, Set a browser sign-in password and Show Logs. The page
  is bundled, loads nothing from Dagu and carries no session, so it needs
  none of the transport's network guarantees.

### Existing Dagu install

When another Dagu already serves the selected profile, such as the
`installer.sh` LaunchAgent, a Homebrew service, a systemd unit, the Windows
service or a `dagu start-all` in a terminal, Dagu Desktop does not start
its own server, and it never starts, stops or updates that server.

- The tray reads "Run by launchd" (or Homebrew, systemd, the Windows
  service, another process) and shows the server's address.
- Dagu Desktop opens that server in its window only when the server has
  opted in to the local transport (see Local transport and the desktop
  user). Otherwise the window offers Open in Browser, which uses the
  default browser and its normal sign-in page. No desktop credential
  reaches that server.
- A later phase adds "Let Dagu Desktop run Dagu", which turns off the other
  service, starts Dagu Desktop's, and keeps the data folder.

### Command line tool

- macOS and Linux: "Install Command Line Tool" creates a per-user link,
  `~/.local/bin/dagu`, and offers to add `~/.local/bin` to the shell's
  `PATH` with consent. No system-wide link points into a bundle or image
  that the user can rewrite. The packages never write `/usr/bin/dagu`.
- Windows: the installer offers "Add dagu to PATH" for the current user.
- The desktop CLI follows the desktop profile (see Profile resolution), so
  a terminal and the app agree after a folder change.
- The app never replaces a `dagu` installed by Homebrew, `installer.sh`,
  the Windows installer or a distribution package. When one exists, the
  welcome panel shows both versions.

### Updates

- Updates depend on who owns the install. Installs from the DMG, the
  Windows installer and the AppImage update themselves: the app checks
  daily, downloads in the background, and the tray offers "Restart to
  Update". Installs from the apt or yum repository update with the system:
  the app checks daily too, but only says "Update with apt" or "Update with
  dnf" and offers no install action.
- The updater replaces the app. The new app then hands the background
  service over to the new Dagu when Dagu was running: scheduling pauses for
  a few seconds and admitted runs keep running. Until the handoff, the
  service runs the previous Dagu, across restarts of the service host and
  of `start-all` alike, since the service runs from a per-version copy
  that the updater does not touch. If the app is interrupted during the
  handoff, scheduling stays paused until the app runs again, and it then
  completes the handoff.
- When the new Dagu does not become ready within 60 seconds, the tray says
  so, keeps Show Logs, and offers the previous release's installer.
- A stopped Dagu stays stopped; it starts on the new version at the next
  Start.
- The web UI update banner inside the app is replaced by that prompt. In an
  outside browser it names the owner of the install, for example "Update
  from Dagu Desktop" or "Update with apt".
- `dagu upgrade` on any binary Dagu Desktop installed exits with the same
  message.

### Uninstall

- Windows: a final uninstall records the stopped state, stops Dagu through
  the service host, removes the logon task and the per-user copies, and
  keeps the data folder. When an installer runs the installed uninstaller
  to replace the app in place, as Tauri's NSIS maintenance flow does on a
  manual upgrade or downgrade, Dagu Desktop's installer template passes an
  explicit replacement argument at that call site. With it, the
  uninstaller leaves the task, the active version, the desired state and
  the per-user copies alone, and the new app takes over through the usual
  handoff. No state outlives the call, so an interrupted replacement
  never turns a later final uninstall into a replacement. Every build from
  the first public one behaves this way, so any pair of installer and
  installed uninstaller agrees.
- Linux packages: removal stops the user units of running user managers and
  keeps the data folder. The AppImage has "Remove Dagu Desktop" in
  Settings, which stops Dagu and removes the installed image, the unit or
  the autostart entries for both the app and the service, and the CLI link.
- macOS: Settings has "Remove Background Service", which stops Dagu,
  unregisters the service bundle and removes the per-version copies
  before the user deletes the app. An app deleted without it leaves the
  service running from its own bundle; System Settings lists it under
  Login Items as Dagu Desktop, where the user can turn it off, and a
  reinstalled app takes it back over.

### Failures

| Failure | What the user sees |
| --- | --- |
| Port taken | The service runs on the local socket; the tray names the holder and offers Retry and "Use another port". |
| Dagu exits repeatedly | The service host restarts it with backoff. After three failures in a minute the tray shows "Dagu keeps stopping" with Show Logs. |
| No readiness in 30 s | The splash page shows the last log lines, Retry and Show Logs. |
| Scheduler on standby | The UI works; the tray shows "Scheduler active on <host>" or "waiting for <pid>". |
| Background items not allowed (macOS) | The tray shows "Allow Dagu Desktop in Login Items" with a button that opens System Settings. |
| Another server for this profile | Dagu Desktop opens it when it has opted in, else offers Open in Browser. With several candidates the app asks which one. |
| Profile in use, no server answers | The tray names the process or host that holds the profile and offers Retry. |
| Local transport unavailable | No safe socket path, or the folder or socket is not private: the window offers Open in Browser and says why. |
| Desktop user disabled or deleted | The window says so and asks for another admin's sign-in. |
| Run isolation unavailable (Windows) | Dagu does not start; the tray explains why. |
| Update fails to start | The tray shows the reason, Show Logs, and the previous release's installer. |
| Update signature invalid | The update is discarded and the tray says so. |
| Keychain unavailable | Signing in to the window does not need it. Credentials the service needs stay in the shell; Settings explains. |
| Login shell unreadable | Steps run with the fallback directories of Spec 109; Show Logs has the warning. |

## Design

### Overview

```
OS service manager (per user, at login)
 |  launchd agent (macOS) | systemd user unit (Linux) |
 |  Task Scheduler task (Windows) | XDG autostart (Linux fallback)
 |
 +-- dagu-desktop --service             service host, one long-lived process
      |  reads settings.json; IPC on a private socket; restarts start-all
      |
      +-- dagu start-all                stdin = lifeline from the host
           |  holds the profile lock until it exits
           |  TCP listener for browsers (the profile's own auth)
           |  local socket for Dagu Desktop (peer-checked)
           |
           +-- dagu start ...           one per run, own process group,
                from <Desktop folder>/run-binaries/<sha256>/dagu

Dagu Desktop window and tray (Tauri, Rust)
 |  WebView -> custom protocol and IPC, in process -> local socket
```

The service host is the same `dagu-desktop` executable run with
`--service`, without a window. It reads `settings.json`, starts
`dagu start-all`, restarts it with backoff, and answers `start`, `stop` and
`status` from the app. The app never runs Dagu as its own child, so closing
or crashing the app leaves scheduling alone.

### Desktop settings

A per-user `settings.json` holds the desired state (running or stopped),
the desktop profile (see Profile resolution), the desktop user ID, the port
preference, the coordinator choice and the installed version. It holds no
credential. It lives in a folder only the OS user can open:

| OS | Folder |
| --- | --- |
| macOS | `~/Library/Application Support/Dagu Desktop` |
| Linux | `~/.local/share/dagu-desktop` |
| Windows | `%LOCALAPPDATA%\Dagu Desktop` |

Writers replace the file atomically under a lock file. Every start of the
service host takes the profile's start serialization (see Profile lock) and
only then reads the desired state, so a Stop recorded during a start is
always seen.

### Background service per OS

| OS | Registration | Restart of the host | Start | Stop |
| --- | --- | --- | --- | --- |
| macOS 13+ | `SMAppService.agent` registered by `Dagu Desktop Service.app`, a signed service bundle copied per version (see macOS), with a fixed plist (`Contents/Library/LaunchAgents/sh.dagu.desktop.agent.plist`): `BundleProgram` `Contents/MacOS/dagu-desktop-service`, `RunAtLoad`, `KeepAlive` with `SuccessfulExit` false | launchd, on a non-zero exit | `register()` | stopped state, IPC stop, host exits 0, `unregister()` |
| Linux with systemd | user unit `dagu-desktop.service` for the packages, `dagu-desktop-appimage.service` for the AppImage; `KillMode=process`, `Restart=on-failure`, `TimeoutStopSec=45` | systemd | `systemctl --user enable --now` | stopped state, `systemctl --user disable --now` |
| Windows | Task Scheduler task for the current user, below | the task's repetition trigger | enable and run the task | stopped state, IPC stop, disable the task |
| Linux without systemd | XDG autostart entry | none | write the entry and start the host now | stopped state, IPC stop, remove the entry |

#### macOS

- The service is a separate signed bundle, `Dagu Desktop Service.app`
  (`sh.dagu.desktop.service`), shipped inside the app with the host and
  `dagu`. The app copies it, signed as shipped, to
  `versions/<version>/` under the per-user Desktop folder, and that copy
  registers its own agent. The updater replaces only the app, never a
  registered service bundle, so launchd keeps starting the previous
  service at login and after a crash until the new app hands over, even
  if the new app cannot open. Phase 0 verifies that an agent registered
  from that folder keeps running across an update of the app and a new
  login.
- `AssociatedBundleIdentifiers` names `sh.dagu.desktop`, so System Settings
  shows Dagu Desktop.
- `settings.json` records the path and version of the registered service
  bundle and a phase (`handing-over`, `registering`, `registered`,
  `unregistering`).
- On every launch, and after every update, the app compares its own
  version with the registered service bundle's. When they differ, it
  copies the new service bundle and hands the service over in this order,
  recording each phase:
  1. records `handing-over`, with the target bundle and version. A host
     that starts while any phase other than `registered` is recorded,
     whether `RunAtLoad` starts it at login or launchd after step 4,
     starts no `start-all`: it watches `settings.json` and reports itself
     as waiting over IPC, so reconciliation never takes it for a running
     service;
  2. asks the running host over IPC to drain: close the lifeline, wait for
     `start-all` to exit, and exit 0, which `KeepAlive` does not restart;
  3. has the previous service bundle call the asynchronous
     `unregister(completionHandler:)` and waits for completion;
  4. has the new service bundle register, and launchd starts the new host
     when the desired state is running;
  5. once the registration is in place, sets the target version active and
     records `registered` in one atomic write of `settings.json`, which
     permits the start. The waiting host sees that change itself and
     starts `start-all`, so a message the app never sends, because it
     exited, does not leave it waiting.

  An interrupted handoff resumes from its recorded phase at the next
  launch. Until the drain starts, the existing registration keeps running;
  after it, scheduling is down until the handoff completes.
- Reconciliation, at every app launch: the app reads both
  `SMAppService.status` and whether a host answers its IPC. When the
  desired state is running and no host answers, it does not call
  `register()` on a registered service, which fails with
  `kSMErrorAlreadyRegistered`; it unregisters, waits for completion, and
  registers again. The agent's `RunAtLoad` starts the host again at the
  next login.
- When the recorded service bundle no longer exists, the app copies and
  registers the current one. `requiresApproval`, at any time, shows the
  Login Items prompt, and the agent runs once the user approves.

#### Linux with systemd

- The unit runs the service host. `KillMode=process` limits a stop to the
  host itself, the unit's main process: on SIGTERM the host closes the
  lifeline, waits for `start-all` to exit, then exits. systemd waits for
  that within `TimeoutStopSec`. Runs stay running because a stop never
  signals the rest of the unit.
- Without systemd, an XDG autostart entry starts the host at desktop login,
  and Start Dagu starts it at once. Nothing restarts a crashed host there;
  the tray shows "Dagu is not running" and Start Dagu. That is the whole
  guarantee on such systems. Only the AppImage uses this fallback: the
  packages require a working systemd user manager, so package scripts can
  always reach the service, and a packaged app without one shows "This
  package needs a systemd user session; use the AppImage" instead of
  starting Dagu.

#### Windows

- The task runs the service host for the current user with
  `InteractiveToken` and `LeastPrivilege`. Its triggers are the user's
  logon and a time trigger starting at registration that repeats every five
  minutes without end. `IgnoreNew` keeps one instance, so the repetition
  starts the host only after it has died. There is no execution time limit
  (`PT0S`), and the task starts and keeps running on battery. Registering
  the task also runs it at once, so a new install works without a new
  logon.
- The host is a GUI-subsystem executable and has no console. It starts
  `start-all` with `CREATE_NO_WINDOW` and `CREATE_BREAKAWAY_FROM_JOB`, and
  `start-all` starts runs the same way, so neither lives in the task's job.
  Jobs can nest, and breaking away from the immediate job can leave a
  process in an ancestor. Before admitting work, `start-all` therefore
  calls `IsProcessInJob` with no job handle, which asks about every job,
  and requires the answer to be no; otherwise it exits and reports "Run
  isolation unavailable". Dagu never admits runs that ending the task would
  kill.
- Breakaway needs the enclosing job's permission, which a current-user
  task has refused on some Windows 10 releases. Phase 0 runs the exact
  non-admin task on every supported version, Windows 10 22H2 and Windows
  11, x64 and arm64, before this launcher is committed. Where the task's
  job refuses breakaway, the host relaunches itself through the shell
  (Explorer's `IShellDispatch2::ShellExecute`), whose processes belong to
  no job, and exits; the task's `IgnoreNew` and the repetition trigger
  then see no running instance, so the relaunched host takes the IPC
  socket and the task's next run, finding it, ends at once. Without
  Explorer as the shell, `start-all` reports "Run isolation unavailable"
  as above.
- This launch path is new work. The Windows service path today uses a
  chosen parent process instead (`internal/launcher/service_windows.go`).

### Admission and stop

- The service host holds a pipe to `dagu start-all`'s standard input. New in
  `start-all`: with `--lifeline=stdin`, the server stops gracefully when its
  standard input closes, as on SIGTERM. Windows has no signal a windowless
  process can send to `dagu`, and a host that dies abruptly still closes
  the pipe. The host waits up to 30 seconds for `start-all` to exit, then
  kills it.
- `start-all` reports its bound URL to the host on a second pipe, separate
  from the lifeline, so the lifeline's end of file never depends on it.
- Before spawning `start-all`, the host records a new launch ID in the
  runtime folder and passes it to the child. Before it takes the profile
  lock, the child writes a launch record next to it with that launch ID,
  its process ID and its start time; it later also publishes the launch ID
  in its discovery record and health response. A replacement host
  therefore recognizes its predecessor's child, from the moment the child
  could hold the profile lock, even when the predecessor died before
  recording the child's process ID.
- A child whose lifeline is already closed when it would start serving
  exits without serving, so a child that stalled while its host died never
  starts admitting work later.
- Closing the lifeline closes every admission path at once, before
  anything else shuts down:
  - The scheduler stops creating runs from schedules and stops dequeuing.
  - The API refuses new starts, enqueues and retries with `503`; the
    server keeps answering reads until it exits.
  - The queue dispatcher stops handing items to the local launcher and to
    the coordinator (`internal/service/scheduler/queue_dispatcher.go`).
  - When the bundled coordinator is on, it stops accepting dispatches.
- Dagu Desktop does not change how Dagu admits or recovers runs. A queue
  item handed to a runner at the moment of Stop, an API start whose reply
  is lost to a stopping server, and Dagu's existing repair of runs whose
  process is gone (`internal/service/scheduler/zombie_detector.go`,
  `internal/runtime/manager.go`) behave exactly as they do today whenever a
  `start-all` service stops or restarts, with the same limits, such as step
  processes that outlive their runner. Making that hand-off and recovery
  exact across stops, hosts and versions is a separate RFC.
- Stop and Update must never end admitted runs. During shutdown `start-all`
  calls `launcher.StopRuns`, which signals runs when
  `signal_handling.enable_propagation` is set and waits for
  `signal_handling.drain_timeout` (`internal/cmd/startall.go`,
  `internal/cmd/context.go`). The service host starts `start-all` with
  propagation off and no drain, whatever the shared config says, and
  Settings notes the override.
- Exceptions to run survival:
  - Reboot ends runs. Logout ends them too, except where Linux lingering
    keeps the user manager alive (see Non-goals).
  - Agent steps that use the managed OpenCode host lose their session,
    because `start-all` owns that host and stops it on shutdown
    (`internal/cmd/startall.go`, `internal/opencodehost`). Those steps fail
    and follow their retry policy.
  - Runs started from an executable set with `DAGU_EXECUTABLE` keep running,
    but a sub-run they start after an update uses whatever is at that path.
  - Runs that the bundled coordinator dispatched to workers, when the user
    turned it on: Stop takes the coordinator down, and a worker cancels
    such runs when their owner stays unreachable
    (`internal/service/worker/worker.go`). Stop warns when any are active.

### Profile lock

- Both locks below live in the per-user runtime folder defined in Local
  transport and the desktop user, named by the profile ID. Every entry
  point, the service host, `start-all`, `dagu server` and the CLI,
  resolves that folder by the same fixed rule, which reads no environment
  variable and has no setting, so all of them take the same locks and the
  same socket for a profile. The folder is on a local disk, never the
  shared data folder or a network-mounted home. A file system that
  enforced the locks across hosts would otherwise stop a second host's
  server, which the scheduler's standby mode allows. Scheduler leadership
  stays on the shared store, as today.
- New in `start-all`: in desktop mode, or with `server.local_socket`, it
  takes an exclusive profile lock, `<p>.lock`, before it binds anything,
  and holds it until the process exits, including any drain. A replacement
  server waits for the lock, so two servers never own one profile's socket
  on this host, even while an old one is shutting down.
- Every start of the service host, including restarts by the service
  manager, and the app's discovery take a short start-serialization lock,
  `<p>.start`, and run the startup decision of Port, discovery and
  readiness, so starts, stops and discovery for one profile happen one at a
  time.
- The profile lock covers every process that owns the profile's local
  socket: the managed `start-all`, and a `start-all` or `dagu server`
  (`internal/cmd/server.go`) that opted in with `server.local_socket`. Only
  these two entry points can opt in. A second socket owner waits for the
  lock, so two processes never contend for one socket.
- A standalone `dagu server` without the socket takes no lock and may
  coexist with the managed server on another port: both serve the same
  data, and the scheduler lock keeps one scheduler active. Every
  new-version web server publishes a discovery record, so Dagu Desktop
  lists the others in the tray. An older `dagu server` started by hand
  publishes nothing and is not listed. The docs say so.

### Local transport and the desktop user

The window never talks to the TCP port, and Dagu Desktop never sends a
password or token to a server it has not identified through the OS.

- The server serves its HTTP API, including server-sent events and the
  terminal WebSocket, on a Unix domain socket as well as on TCP. Windows 10
  1803 and later support Unix domain sockets.
- Runtime folder: `run/` under the per-user Desktop folder of Desktop
  settings, by a fixed rule that reads no environment variable and has no
  setting. It is the same folder before and after login, unlike
  `/run/user/<uid>`, and no periodic cleaner ages it, unlike `/tmp` and
  `/private/tmp`, which would delete a long-held lock file and let a second
  process lock a new one. The Unix folder is created with mode `0700`; on
  Windows it has a protected DACL for the user.
- Dagu Desktop requires that per-user folder on a local disk. When it sits
  on a network file system, as with a network-mounted home, Dagu Desktop
  does not manage profiles there and offers Open in Browser, since locks
  and sockets there could be shared across hosts.
- Socket path: one socket per profile in that folder, named by the first 16
  hex digits of the profile ID, `<p>.s`. Binding and unlinking a socket
  happen only under that profile's lock, so two profiles never touch each
  other's socket. Socket paths are limited to about 100 bytes on macOS and
  Linux and 108 on Windows. When
  the path does not fit, or the folder exists but belongs to someone else,
  the local transport is unavailable: the server runs without it and the
  window offers Open in Browser.
- The app never takes a socket path from a discovery record. It derives
  the candidates itself from its local runtime folders and the profile ID,
  by the rule above.
- Before connecting, the app checks the whole path: the socket and its
  folder belong to the OS user and grant no one else access (mode bits, or
  the effective DACL on Windows, where the socket is itself a reparse
  point), every ancestor belongs to the user or to the system and is not
  writable by others, except the sticky `/tmp` on Linux and
  `/private/tmp` on macOS, and nothing on the path is a
  symbolic link or an unexpected reparse point. After connecting, it checks
  the server's peer credentials where the OS provides them, as the server
  checks the app's, and requires the server's process to run as the same
  OS account.
- The server checks the peer of each connection: `SO_PEERCRED` on Linux,
  `LOCAL_PEERCRED` on macOS. It accepts only the OS account its own process
  runs as. On Windows the folder and socket DACLs are the check.
- The IP allowlist, the host-name check and the cross-origin check, which
  apply to the whole router today (`internal/service/frontend/server.go`,
  `cors.go`), apply to TCP connections only. A socket connection has no
  client IP, and requests from the window carry the custom protocol
  origin, which the default policy rejects; a socket connection is
  accepted on its verified OS peer instead. Origin validation for the
  window happens in the core (see Desktop transport). TCP behavior,
  including a configured allowlist and CORS policy, is unchanged.
- Before sending any credential or forwarding any request, the app asks the
  health endpoint over the checked socket for the profile ID and instance
  ID, and requires the profile ID it expects.
- Stale sockets: a server unlinks an existing socket only when it holds the
  profile lock, the socket belongs to its OS account, and a connection
  attempt is refused. The profile lock proves no other server of the
  profile is alive.
- The desktop user: socket requests act as one Dagu user. The server takes
  the binding from its local desktop settings, not from the shared user
  store, and the binding names both the user store and the user ID. The
  store's identity is its resolved folder, which `DAGU_USERS_DIR` can move
  (`internal/cmn/config/loader.go`), together with a random store ID file
  that Phase 0 creates in the store. When either differs from the binding,
  for example after the store moved or a different store took its place,
  socket requests are refused until an admin of the new store proves it
  again
  through the native dialog. A backup of the same store restored at the same
  path keeps its store ID and is the same store by design, with the same
  users. No field is added to user records, so older
  versions that rewrite a user cannot remove the binding.
- Setting the desktop user always needs admin authority:
  - When no user exists, setup, served only over the socket in desktop
    mode, creates the admin in three recorded steps: it picks the new
    user's ID and records a pending setup with that ID in the local desktop
    settings; it creates the user with that ID
    (`internal/service/frontend/api/v1/auth.go`); it records the ID as the
    desktop user and clears the pending setup. The pending setup also
    records the identity of the user store it targets. After a crash, it
    resumes on the next start under the existing setup lock: it binds the
    user with the recorded ID if that user exists in that store; it creates
    the user only if that store is still empty; and if another user won
    setup in the meantime, it binds nothing and asks for an admin's
    sign-in. It never binds any other user.
  - When users exist, Dagu Desktop asks once for an admin's user name and
    password, checks them over the socket, and records that user's ID.
  - Changing the desktop user needs the target admin's password. Settings
    refuses to switch away from the only admin that can still sign in.
- Passwords never pass through the web UI or the WebView. Every prompt above,
  and "Set a browser sign-in password" below, is a native dialog of Dagu
  Desktop, which sends the password straight over the verified socket.
  The desktop window never shows the web sign-in page.
- Dagu Desktop never changes a profile's authentication, and decides what
  it can do from the sign-in methods the profile offers
  (`internal/cmn/config/config.go`):
  - Builtin auth without OIDC, the default when no mode is configured, with
    an admin that can sign in with a password, or with an empty user store:
    the desktop window and the desktop user.
  - Basic auth, or no auth: managed and browser-only, with its own sign-in.
    With `auth.mode: none`, the tray warns that any local user can use
    Dagu.
  - Any profile with OIDC configured, alone or alongside password admins:
    not managed in this preview. OIDC needs the fixed callback address
    `auth.oidc.client_url` (`internal/cmn/config/config.go`), which the
    fixed-address rule of Port, discovery and readiness leaves to the
    profile's existing service.
  - A profile whose only sign-in is trusted-proxy login: not managed.
    Desktop mode turns that login off (below), which would leave no way in,
    so Dagu Desktop says "This profile signs in through a trusted proxy;
    keep running it with its existing service" and starts nothing.
  - A profile with no working sign-in at all: the tray reports "No way to
    sign in to this profile" instead of declaring it ready.
  - A profile that sets `ip_access.trusted_proxies`: not managed. A
    managed listener has no proxy in front, so it enforces the IP
    allowlist against the actual TCP peer and ignores forwarded addresses
    (`internal/service/frontend/ipaccess.go`), which would otherwise let a
    local client claim an allowed address; a profile that needs forwarded
    addresses keeps its existing service, and Dagu Desktop says so before
    startup.
  - A profile with `headless: true` (`DAGU_HEADLESS`), which serves the
    API but no UI (`internal/service/frontend/server.go`): not managed.
    Before starting anything, Dagu Desktop says "This profile runs without
    a web UI; keep running it with its existing service".
- Desktop mode ignores `auth.builtin.initial_admin` from the environment
  and the config before secret files are loaded
  (`internal/cmn/config/loader.go`).
- Desktop mode turns off trusted-proxy login on the TCP listener. Builtin
  auth can take the user from proxy headers, and it trusts loopback peers
  when no proxy list is set (`internal/service/frontend/server.go`,
  `ipaccess.go`), so another local account could otherwise sign in as
  anyone. Dagu Desktop uses the socket, not those headers.
- Every socket request reads the desktop user and its role from the store
  again, so a change made by another process, such as a server sharing the
  store, applies to the next request. Open streams and terminals check
  again every 30 seconds with a fresh principal. A terminal, which checks
  admin authority only when it opens today
  (`internal/service/frontend/terminal/handler.go`), closes when the user
  is disabled, deleted, no longer the desktop user, or no longer an admin.
  A server-sent event stream keeps the opening request's principal today
  (`internal/service/frontend/sse/multiplex.go`), and topics such as the
  Wiki tree authorize workspaces from it
  (`internal/service/frontend/api/v1/wiki.go`), so a narrower scope can
  still look readable. Each stream therefore records the user's effective
  permissions, roles and workspace grants, when it opens; when the check
  finds them different, the server closes the stream, discarding any queued
  events, and the UI's adapter reconnects with the current principal. A
  change made through this server takes effect at once. When the store
  cannot be read, requests are refused and streams close.
- Setup also generates a password for the admin. It goes to the OS
  keychain for outside browsers; without a keychain it is discarded, and
  Settings offers "Set a browser sign-in password", which the desktop user
  is authorized to do.
- When the runtime gets browser-only mode (see WebView policy and Desktop
  transport), Dagu Desktop first checks that the loopback address it would
  open passes the profile's TCP IP allowlist. If not, it shows the setting
  that blocks it, such as "`ip_access` does not allow 127.0.0.1",
  and offers no Open in Browser and no password prompt. Otherwise, when
  the user has not set a browser password, it asks for one in a native
  dialog and sets it over the verified socket, with or without a
  keychain; only then does it offer Open in Browser.
- An existing `start-all` or `dagu server` outside Dagu Desktop opts in
  with `server.local_socket: true` and `server.local_socket_user: <user
  name>` in its own config. On its first start with that setting it
  enrolls: it resolves the name to the user store's identity and the
  user's ID and records both in its host-local state, as the desktop
  binding does. From then on it accepts socket peers of its own OS account
  as that exact user. When the store's identity or that name's user ID
  later differs, because the store was replaced or the user recreated, it
  refuses socket requests until the setting changes or an admin runs
  `dagu server --enroll-local-socket` again. A server running under
  another OS account cannot be reached through a socket the user owns and
  stays browser-only.

### Desktop session in the web UI

The UI today loads the user and opens server-sent events with a JWT from
`localStorage` (`ui/src/contexts/AuthContext.tsx`,
`ui/src/hooks/SSEManager.ts`), and the terminal WebSocket takes a token in
its query (`internal/service/frontend/terminal/handler.go`).

- Responses over the socket mark the page as a desktop session in the
  template config. In that mode the UI loads the current user from the
  server without a token, opens server-sent events through the IPC adapter
  without one, and hides Sign out.
- Account actions that submit a password or issue a browser token stay
  out of the window: changing one's own password uses the native "Set a
  browser sign-in password" dialog; resetting another user's password and
  any other such action open in the external browser. In a desktop
  session the UI hides those controls (`ChangePasswordModal`,
  `ResetPasswordModal`), and the core refuses their routes (see Desktop
  transport).
- The server derives the principal of every socket request, REST, SSE and
  WebSocket upgrade alike, from the desktop user. Roles apply as for any
  request.
- The terminal is supported on macOS and Linux; its WebSocket upgrade over
  the socket needs no token. On Windows the window hides it (see
  Non-goals).
- Over TCP nothing changes: browsers use tokens as today.

### Desktop transport

The window has no network listener. Dagu Desktop serves the UI to its
WebView in process, so no other process can take the window's origin or
receive its requests: not while the app runs, not after a failure, and not
after a crash.

- Documents, assets and REST calls: the WebView loads the UI from a
  custom protocol, `dagu://localhost/`, on every OS. On Windows the scheme
  is registered as a WebView2 custom scheme
  (`ICoreWebView2CustomSchemeRegistration`), a non-network scheme like
  WebKit's, instead of Wry's default `http://dagu.localhost/`, which is an
  HTTP URL that WebView2 must intercept before any network; Dagu Desktop
  adds that registration to Wry where Wry lacks it. Dagu Desktop's core
  handles each
  request in process and forwards it over the verified socket, adding the
  session metadata below on that hop only. The core accepts a request only
  from its own WebView with the custom protocol origin, or with no origin
  for same-origin navigations and reads, and removes `Origin` before
  forwarding.
- Tauri's own IPC origin on Windows, `http://ipc.localhost`, is still an
  HTTP URL. Dagu Desktop opens the window only when the installed WebView2
  runtime can intercept requests from every source, frames and workers
  included (`ICoreWebView2_22`), so that origin never reaches the network.
  With an older runtime the app fails closed: it opens no window, says
  why, and offers Open in Browser.
- Streams: a custom protocol response cannot stream, so in a desktop
  session the UI's event source (`ui/src/hooks/SSEManager.ts`) and the
  terminal use an adapter over Tauri IPC. The core opens the server-sent
  event stream or the terminal WebSocket over the socket and relays it
  through a Tauri channel. Tauri delivers larger channel messages through
  its own in-process IPC origin (`ipc://localhost`, or
  `http://ipc.localhost` on Windows), which Tauri's handler serves without
  a network request; the Content Security Policy's `connect-src` and the
  Windows request filter permit exactly that origin and nothing else.
- Pages from the custom protocol may call only the adapter's commands:
  subscribe and close a stream; open, write to, resize and close a
  terminal; and open the authorization page of an OAuth Connection
  session. For the last, the page passes only the session's ID; the core
  asks the verified server for that session's authorization URL, which
  the server hands out once and only for an unexpired session that the
  current desktop principal started, and shows a native confirmation that
  names the destination host, since a generic OAuth app supplies its own
  authorization endpoint (`internal/connection/connect/generic/generic.go`).
  Only on the user's confirmation does it open the URL in the default
  browser, replacing the UI's current `about:blank`
  window (`ui/src/pages/connections/useConnectSession.ts`) in desktop
  sessions. The WebView holds no cookie or token; every request that
  carries the desktop session is made inside the app.
- The core refuses the routes that take a password or return a token,
  login and setup among them (`internal/service/frontend/api/v1/auth.go`),
  so they cannot be reached through the window even by a crafted request.
- The server refuses remote-node forwarding for socket requests, since
  remote-node forwarding copies request headers to another server
  (`internal/service/frontend/api/v1/remote.go`), and the desktop window
  hides remote-node selection; those features open in the external
  browser.
- Content Security Policy: every response gets `default-src` and every
  fetch directive the UI uses set to the exact custom protocol origin,
  `dagu://localhost` (with `data:` or `blob:` where the UI
  needs them), so the window sends nothing to any other origin or
  scheme. The template's two inline scripts, the
  runtime configuration and the early theme switch
  (`internal/service/frontend/templates/base.gohtml`), are served to
  desktop sessions as script files from the same origin, so `script-src`
  holds without `'unsafe-inline'`. `style-src` adds
  `'unsafe-inline'`, since the Monaco editor that edits workflows injects
  styles; inline styles load nothing by themselves, and any `url()` in them
  is governed by `img-src` and `font-src`.
- Identity change: the server keeps a session generation for the desktop
  user, a counter that grows on every change of the desktop user, so A to
  B and back to A is still a new generation. The core sends the instance ID
  and generation with every forwarded request and stream, and the server
  authorizes a socket request only when both match its current values.
  Otherwise it answers `401` with a `Dagu-Desktop-Session: stale` header, a
  signal no other route uses; ordinary errors such as a `409` from a
  workflow edit (`internal/service/frontend/api/v1/dags.go`) pass through
  untouched.
- On that signal, or when the socket answers as another instance, the core
  stops serving that page, so no further request succeeds. The window keeps
  the page and shows "Dagu restarted. Reload to continue.", so the user can
  copy unsaved work. On Reload, the app opens a new WebView with a fresh
  data store.
- The release check runs a first launch, and edits a workflow in the
  editor, on the oldest supported WebView of each OS.

### Profile resolution

- Phase 0 adds one Go resolver in `internal/cmn/config` that both the
  server and the CLI use. Its precedence, highest first:
  1. command-line flags (`--dagu-home`, `--config`);
  2. `DAGU_*` environment variables;
  3. the desktop profile's explicit folder overrides, which also win over
     path settings in the selected config file (`loader.go`);
  4. path settings in the selected config file, as today;
  5. today's defaults: legacy `~/.dagu`, else the XDG data folder and
     `~/.config/dagu`, which ignores `XDG_CONFIG_HOME` as the loader does
     today.
- A binary uses the desktop profile when its folder holds a
  `desktop-profile` file. The file names no path: the binary reads the
  settings folder of the user who runs it, from that OS's location in
  Desktop settings. So one marker in the shared, root-owned
  `/usr/lib/dagu-desktop` serves every user. Dagu Desktop places it next to
  the bundled `dagu`, the per-user copies and the desktop CLI too. It is
  separate from the `install-owner` marker, so a package-managed CLI
  follows the desktop profile while `apt` or `dnf` owns its updates.
- Runs do not resolve the profile again. The launcher passes every
  effective path, defaults included, the data folder, the config file and
  every folder setting, to each run and its descendants as `DAGU_*`
  environment, which outranks the desktop profile. Today it passes only the
  config file and `DAGU_HOME` (`internal/launcher/launcher.go`). The
  run-binary store carries no `desktop-profile` file, so the copies runs
  execute never read the desktop settings. A Settings change therefore
  never moves an in-flight run or its sub-runs to another folder.
- The desktop profile stores absolute values only: the effective data
  folder, config file and folder overrides. On the first start, before
  provisioning or starting the service, Dagu Desktop runs the bundled
  `dagu` once through the login shell, the same way Spec 109 reads `PATH`,
  and has it print the paths it resolves. That covers every input the
  loader reads, `DAGU_*` variables and `XDG_DATA_HOME` included
  (`internal/cmn/config/loader.go`). A relative `DAGU_HOME` resolves
  against the shell's working folder, the home folder for a login shell,
  and the welcome panel says so.
- On Windows there is no login shell to ask. The import source is the
  environment a new terminal gets: the user and system variables from
  the registry. Variables set only in a PowerShell profile or another
  terminal's startup script are not seen; the welcome panel says so and
  lets the user pick the config file and data folder, or set the variables
  as user environment variables and run the import again.
- The same run prints the effective settings that decide eligibility and
  sign-in: the auth mode and its providers, `headless`,
  `public_url`, the listener host and the OAuth callbacks below.
  Eligibility is checked against those source values, not only against the
  config the service will load. Path variables, such as `DAGU_HOME` and
  `DAGU_DATA_DIR`, are imported once as the resolved paths above and not
  replayed, so a later folder change in Settings wins. Other `DAGU_*`
  variables are stored in the desktop profile and passed to `start-all`
  only when they name a supported non-secret setting from the loader's
  key table (`internal/cmn/config/loader.go`), such as `DAGU_AUTH_MODE`
  or `DAGU_HEADLESS`, so those survive. A variable's name does not show
  whether its value is secret, so unknown `DAGU_*` values, which may hold
  workflow credentials (`internal/cmn/config/env.go`), are never written
  to settings; the welcome panel lists them as not carried over. A
  supported setting can still carry a credential in its value, such as a
  repository URL with a user name and password for Git sync
  (`DAGU_GITSYNC_REPOSITORY`, which go-git accepts with credentials), so
  values are checked too: a URL with user information, and a value that
  Dagu's credential filter would treat as a secret, are not stored and
  are listed with the reason.
- The service host builds `start-all`'s Dagu settings from an explicit
  allowlist. It removes every `DAGU_*` variable the host inherited, from
  the systemd user environment, launchd or the Windows registry's user
  environment alike, and then adds only the desktop profile's stored
  variables and the credentials kept in the keychain. Profile paths reach
  `start-all` through the resolver as the desktop profile's absolute
  values, so no inherited path variable can outrank a folder saved in
  Settings. Other variables pass through, so steps see the user's
  environment as they do today. Before
  startup, Dagu Desktop loads the profile as the service will receive it
  and compares those settings with the source values; when they differ,
  for example because a credential was not kept, it does not manage the
  profile and names the variable.
- The store encryption key is compared too. `crypto.ResolveKey` takes
  `DAGU_ENCRYPTION_KEY`, else the key file in the data folder, else
  generates a new key (`internal/cmn/crypto/key.go`), so a key that the
  user did not keep, or a locked keychain, would silently yield another
  key. The import records a fingerprint of the effective key, a SHA-256
  under a fixed label, bound to the effective data folder whose stores it
  encrypts. A fresh data folder with no key has one provisioned once, at
  its first managed start: the key file is generated as today, and its
  fingerprint is recorded for that folder. A folder change in Settings
  enrolls the new folder the same way before the service restarts: an
  existing key there is resolved and recorded, after the user confirms
  when it differs from the old folder's; a fresh folder gets one. From
  then on, every process of the desktop profile, `start-all` and the
  desktop CLI alike, such as `dagu secret resolve`
  (`internal/cmd/secret.go`, `internal/cmd/context_store.go`), resolves
  the key without generating one and compares it with the fingerprint of
  the data folder it actually opens before opening an encrypted store; a
  CLI flag that selects an unenrolled folder gets no key. A key kept in
  the keychain is stored with access for both the app's service and its
  `dagu`, so the desktop CLI reads it directly, also while Dagu is
  stopped, unless its own environment sets `DAGU_ENCRYPTION_KEY`.
- Run copies and sub-runs open encrypted stores too
  (`internal/cmd/runtime_stores.go`,
  `internal/persis/file/server_stores.go`). The launcher passes them the
  validated key through the credential channel that keeps it from steps,
  with the fingerprint and a no-generation policy, so a run whose key file
  disappeared after the server started fails instead of generating a
  replacement.
  When the key is missing or differs, the process does not open the
  store and says which source is missing, such as "The encryption key
  from `DAGU_ENCRYPTION_KEY` is not available; unlock the keychain or keep
  the key again".
- A folder change in Settings rewrites the desktop profile. The app
  restarts the service so the server uses it at once; the desktop CLI uses
  it at its next invocation, unless the caller sets `DAGU_*` or flags.
- Credentials are never captured into the profile or into exports. When the
  shell exported variables that Dagu's credential filter recognizes
  (`internal/cmn/config/credential_env.go`), the welcome panel offers to
  keep each in the OS keychain, and the service host passes kept ones to
  `start-all` at start. Steps never see them, because the base environment
  of steps drops recognized credentials. Other secret-looking variables are
  not passed, since `DAGU_*` variables otherwise reach steps
  (`internal/cmn/config/env.go`); Settings lists them as not supported.
- `PATH`: on macOS and Linux the service host sets `DAGU_LOGIN_SHELL_PATH`
  to `always`, since the server's parent is the host, not launchd or
  systemd (Spec 109). On Windows the task gets the user's environment from
  the registry, user `PATH` included, so terminal parity there covers what
  Windows itself provides; Spec 109 does not apply.
- Other variables: `DAGU_HOST=127.0.0.1`, `DAGU_DESKTOP=1`, and
  `DAGU_COORDINATOR_ENABLED=false` unless Settings turns the coordinator
  on.
- The coordinator is off by default. A profile that needs workers on the
  same machine turns it on in Settings, and desktop mode then runs it on
  loopback only, with built-in TLS only (`coordinator.require_tls`) and
  the peer token required. `start-all` already publishes its CA before
  the scheduler and the server build their clients, and the coordinator
  already supports TLS-only mode (`internal/cmd/startall.go`,
  `internal/cmd/coord.go`), so peers verify the coordinator before they
  send the token. RFC 029's invite flow rejects loopback coordinators
  (`internal/cmd/worker_invite.go`), so same-machine workers are
  configured explicitly: the coordinator's loopback address, the CA
  certificate that `start-all` publishes, and the peer token, which
  Settings shows. The scheduler and the server in the same `start-all`
  dial their coordinator at its verified loopback address too, not through
  the shared service registry, and the coordinator does not register
  there, since it would advertise the machine's hostname
  (`internal/cmd/context.go`, `internal/cmd/coord.go`); other hosts never
  see it. A coordinator reachable from the network stays with the
  profile's existing service in this preview.
- The desktop CLI, such as `dagu start` and `dagu retry`, reads the
  coordinator choice and the loopback endpoint from the same desktop
  profile instead of the shared registry (`internal/cmd/placement.go`),
  so it dispatches exactly as the service does.
- Today placement runs a DAG locally whenever no coordinator is available,
  even one with `worker_selector` or under `default_execution_mode:
  distributed` (`internal/dispatch/dispatch.go`). Since desktop mode turns
  the coordinator off by default, it does not fall back for those: such a
  run stays queued with "Needs a worker: turn on the coordinator in
  Settings and connect a worker", until a suitable worker is available.
- Loopback is enforced on the final listener configuration, not on the
  variable: the loader applies legacy variables such as `DAGU__ADMIN_HOST`
  after the normal ones (`internal/cmn/config/loader.go`), so desktop mode
  checks the resolved host after loading and refuses to start on any
  address other than loopback. A managed server never listens on the
  network; a profile that needs that keeps its existing service.

### Port, discovery and readiness

- Each server has a profile ID, the SHA-256 of all its effective profile
  folders, the data, DAG, users and other folder settings and the config
  file, and a random instance ID per start. Two servers that share a data
  folder but use different users or DAG folders therefore differ, and
  Dagu Desktop never attaches to the wrong one. Scheduler leadership stays
  keyed to the data folder.
- The first managed start binds 8080, else a port the OS picks, and saves
  it. Later starts bind only the saved port, so the browser address and
  the MCP endpoint that clients save, `http://127.0.0.1:<port>/mcp` plus
  any base path (`specs/020-mcp-server.md`), stay the same. The server
  writes its discovery record only after binding, so the published
  address is always the one in use.
- When the saved port is taken, the server still starts on the local
  socket: the window and scheduling keep working, and the tray reports
  that the browser address and MCP are unavailable, names the port's
  holder, and offers Retry and "Use another port", which saves a new one.
- MCP clients send a reusable API key, which a plain HTTP URL would hand
  to whatever process holds the port. In a desktop session the MCP setup
  page (`ui/src/pages/api-keys/mcpSetupPrompt.ts`) therefore generates a
  configuration that runs a local stdio bridge, new in the desktop CLI,
  which relays MCP over the verified socket and passes the client's API
  key there, so API-key authorization still applies. Clients that speak
  only HTTP get the loopback endpoint with a warning, never the window's
  own origin, which external clients cannot reach.
- OAuth Connections of web clients on a server without `public_url`
  register a localhost callback with the provider, such as
  `http://localhost:<port>/oauth/callback`
  (`internal/service/frontend/api/v1/connection_authorization.go`).
  Installed clients use a loopback port per session or paste mode
  (`internal/connection/connect/redirect.go`) and need none of the
  following. The provider redirects only to the exact registered URI, so a
  managed server must serve it unchanged:
  - New in the server: an OAuth app records the full callback URI it was
    registered with. The importer validates it today and then drops it.
  - For web-client apps created before that, Dagu Desktop asks the user
    once to confirm each registered callback URI, prefilled with the one
    the profile's current server would use, and records it.
  - The main listener keeps its normal port selection and serves the
    recorded URI itself when it already owns that address, as with
    `http://127.0.0.1:8080/oauth/callback` on the default port
    (`internal/service/frontend/server.go`). For an address it does not
    cover, the server binds a callback-only listener while a consent
    session of that app is open, serving only the callback at the
    recorded path. A `localhost` URI needs every enabled loopback family,
    `127.0.0.1` and `::1`, since the browser may resolve `localhost` to
    either, so the server binds whichever family the main listener does
    not own. When a needed address is taken, Connect for that app is
    unavailable and names the holder; the service and scheduling are not
    affected.
  - Only `http` callbacks are served in this preview. A certificate that
    chains to the OS trust store can still be rejected by the default
    browser, such as Firefox with its own store, so apps with `https`
    callbacks show "Not available in Dagu Desktop yet"; installed clients
    keep working. A URI with a host other than `localhost`, `127.0.0.1` or
    `::1` marks that app "Reconnect needed": Settings shows a callback URI
    the managed server can serve to register with the provider, and the
    user reconnects.
  - Before offering consent, the server checks the callback address
    against the final TCP IP allowlist; when it would refuse the
    provider's redirect, Connect is unavailable and names the setting.
  - A socket request has no localhost origin, so the server uses the
    recorded URI's origin for it; the provider's page opens in the default
    browser, and its redirect reaches the public callback route.
- A profile that sets `public_url` or `auth.oidc.client_url` expects to be
  reached at a fixed public address, often through a reverse proxy in
  front of a listener Dagu Desktop cannot see
  (`internal/service/frontend/auth/oidc.go`). Dagu Desktop does not manage
  such a profile: it says "This profile is served at a fixed address; keep
  running it with its existing service" and starts nothing.
- New in the server: every new-version web server writes a discovery
  record, `<data>/web-servers/<instance-id>.json`, once after binding, with
  its URL, owner identity, process ID, process start time, instance ID and
  profile ID, and removes it on a clean exit. The owner identity names the
  process namespace in which the process ID means something: the machine's
  stable identifier (`/etc/machine-id`, the platform UUID on macOS, the
  `MachineGuid` on Windows), the boot ID, and on Linux the PID namespace.
  When it cannot be read, the record carries none and is never removed
  automatically. The record holds no credential and has no heartbeat,
  unlike the service registry's ten-second
  one (`internal/persis/file/serviceregistry`). Anyone who can write the
  data folder can write a record, so shared records are information only:
  the app sends no request to their URLs, and they never stop a start;
  another host's scheduler counts only through the scheduler lock.
- New in the server: each new-version web server also writes a private
  record, with the same fields, into the runtime folder of its own OS
  account on this host (see Local transport), which `dagu` finds by the
  same fixed rule and which no other account can write. Request
  destinations come only from the profile's verified socket, from the
  service host's private IPC, or from a private record whose process the
  OS confirms: a process with the record's process ID and start time is
  running and owns the listening socket at the record's address. Only
  then does the app read that server's health endpoint, which returns the
  instance ID, the profile ID and the scheduler state. Readers delete
  shared records only by the rule at the end of this section.
- Under the start-serialization lock, Dagu Desktop decides:

  | Found | Decision |
  | --- | --- |
  | The `start-all` this host's service started before, identified by its launch record, still alive after the previous host died | Not another server: wait for it to exit and release the profile lock, then start, without asking, when the desired state is running. The wait is bounded by the drain limit plus two minutes; after that the host ends that process, identified by process ID and start time, and starts. Admitted runs live in their own process groups and survive. |
  | A live server of this profile that runs a scheduler, with the local transport | Open it in the window. |
  | A verified server of this profile on this host that runs a scheduler, without the local transport, such as a `dagu start-all` started by hand | Do not start, and say why: "A Dagu started outside Dagu Desktop serves this profile; stop it to let Dagu Desktop run Dagu." Offer Open in Browser for its verified address. |
  | A `dagu server` of this profile that owns the profile's socket | Open it in the window; do not start a second socket owner. The tray shows the scheduler state it reports. |
  | Only web-only servers of this profile without the socket, or only unverified records | Start Dagu Desktop's service, and list them in the tray as information. |
  | A known legacy service (installer, Homebrew, Windows service) whose health reports no profile ID | Its folders cannot be confirmed: ask whether it serves this profile. If yes, offer Open in Browser; if no, start Dagu Desktop's service. |
  | The profile lock held on this host, with no server answering | Do not start; name the holder and offer Retry. |
  | The scheduler lock held by any other scheduler, on this host or another, with no server of this profile answering | Start Dagu Desktop's service. Its scheduler waits on the lock as standby, as a second scheduler does today. The tray names the holder when a registry entry identifies it, else "another scheduler". |
  | Nothing | Start Dagu Desktop's service. |

  Discovery records live in the shared data folder, and the health
  endpoint is unauthenticated, so neither proves where a browser should
  go. Open in Browser uses only a destination that is both from a trusted
  source and verified live:
  - for the managed server, the URL that `start-all` reports to the service
    host on its return pipe, which the app reads over the host's private
    IPC, even when no socket path fit;
  - for an opted-in server, the URL it reports over its verified socket;
  - for a server process of the user's own OS account on this host, the
    URL in its private record, used only after the OS confirms that the
    process with the record's process ID and start time is running and owns
    the listening socket on that address;
  - for a registered service, the address in the definition the OS
    registered for this user or this machine (the `installer.sh` plist or
    unit, Homebrew's service, the Windows service's `dagu-service.xml`),
    used only after the OS confirms that the listening socket on that
    address belongs to the service's running process. Where the OS does
    not let the user inspect another account's sockets, the app shows the
    address as text with a warning and offers no Open in Browser.

  These checks happen when the app opens the browser. Plain HTTP gives the
  browser itself no proof of the server's identity, and it connects again
  on its own, so Open in Browser is an address shortcut, not a verified
  sign-in handoff: Dagu Desktop hands no credential to the browser, and the
  user signs in there as in any browser today.

  Other records are shown as information only. Records of other owners
  are reported, never opened, and a reader removes a record as stale only
  when its owner identity equals the reader's and no process with its
  process ID and start time exists.
- Readiness: the web is ready when the health endpoint of the expected
  instance answers and, for a desktop server, its socket accepts the
  desktop user. The scheduler reports `standby` while it waits for the
  lock, `starting` after it acquires the lock and while its queue watcher
  and entry reader initialize, which happens only after acquisition, and
  `active` once they run (`internal/service/scheduler/scheduler.go` marks
  itself active earlier today; Phase 0 adds `standby` and `starting`).
  `standby` is valid whenever the scheduler waits on the lock, which is per
  data folder, whoever holds it; a registry entry that names the holder is
  optional, since scheduler registration can fail without stopping
  scheduling. An update counts as
  started when the web is ready and the scheduler is `active` or a valid
  `standby`. A managed server without the
  local transport, because no socket path fit, is ready when its health
  endpoint answers as the expected instance and the profile has a working
  browser sign-in; the window then offers Open in Browser, and that is not
  an update failure. With no user, setup needs the socket, so the tray
  reports "Setup blocked: local transport unavailable" with the reason.

### Run binaries

Runs relaunch Dagu from `Paths.Executable`. Inside an app bundle that path
changes when the app updates, an AppImage unmounts its files when it exits,
and on Windows a running binary blocks the update.

Today `start-all` copies its binary to `<data>/run-binaries/` only when the
Windows service runs it (`internal/cmd/startall_service.go`); elsewhere the
copy is a no-op (`internal/launcher/service_other.go`), and cleanup removes
other `dagu-` entries by name (`internal/launcher/run_binary.go`). Desktop
mode uses a separate, content-addressed store in private, host-local
storage, so no other writer of the shared data folder can replace an
executable:

- `run-binaries/<sha256>/dagu` under the per-user Desktop folder, written
  once and verified by hash. The shared data folder keeps only workflow and
  run state.
- Every launch, retries and sub-runs included (`internal/cmd/retry.go`
  reuses the run ID for a new attempt), protects its copy from before the
  spawn until the process and its descendants are gone, with evidence the
  OS keeps even if the launcher dies:
  - On macOS and Linux the launcher opens `<sha256>/lock` with a shared
    lock before it spawns and passes the locked descriptor to the child,
    which keeps it and passes it on to its own children. A lock on an
    inherited descriptor stays held while any process holds it, so neither
    a launcher that dies after spawning nor a suspended child drops it.
  - On Windows a running image can still be renamed, so the image alone is
    no lease. Every process entitled to launch a build, the launcher and
    each run and sub-run, holds `<sha256>/lease` open without delete
    sharing. The launcher opens it before `CreateProcess` and passes an
    inheritable handle to the child, which keeps it for its lifetime and
    passes it on, so the lease survives a launcher that dies after
    spawning.
- The lease covers Dagu's own launches: the launcher, each run's `dagu`
  process for the run's whole lifetime, and every sub-run Dagu starts.
  Because a run's `dagu` process holds the lease until the run ends, any
  workflow subprocess that starts `$DAGU_EXECUTABLE` during the run finds
  its copy. A subprocess that outlives its run, or drops the handle and
  starts Dagu after the run ended, is not covered and may find the copy
  removed.
- Cleanup, under the store lock, removes a copy only when it is not the
  current build and the lease is gone: it can take the exclusive lock
  without waiting on macOS and Linux, or delete the `lease` file on
  Windows. Only then does it rename the copy aside, so a launch that takes
  the store lock next finds either the full copy or none, and makes a
  fresh one.
- The old `run-binaries` folder is left to the code that owns it today.

### Install ownership and upgrades

- Every folder that holds executables Dagu Desktop installs carries an
  `install-owner` marker: `desktop` for the app bundle, the per-user copies
  and the desktop CLI; `apt` or `dnf` for the package paths; `managed-copy`
  for the run-binary store.
- `DetectInstallMethod` (`internal/upgrade/upgrade.go`) resolves links,
  reads the marker of the executable's folder first, and only then applies
  today's rules. `CanSelfUpgrade` refuses each owner with its instruction:
  "Update from Dagu Desktop", "Update with apt" or "Update with dnf", or
  "This is a copy for runs". `canUpgradeFromWeb` checks `CanSelfUpgrade`
  first, so the web upgrade follows.
- `UpdateBanner.tsx` shows the instruction. Inside the desktop window the
  banner is hidden and the app shows its own prompt.

### Updates

The updater replaces the app; the service moves to the new Dagu only when
the new app runs. The promise covers the service, not the app: if the new
app cannot start, the previous Dagu keeps running and the user reinstalls
the app.

- On every platform except the Linux packages, `settings.json` records the
  active version, and the service host always starts the `dagu` copy of
  that version from `versions/<version>/` under the per-user Desktop
  folder. Only the handoff changes the active version, so a restart of
  `start-all` or of the host before the handoff still starts the previous
  Dagu.
- The host itself also runs from the active version's copy: the service
  bundle on macOS, the versions folder on Windows, the active image with
  the AppImage. A host must still read settings that a newer release
  wrote, since the new app records its target before the handoff.

- macOS: the app copies the service bundle, with the host and `dagu`
  inside, signed as shipped, into `versions/<version>/` when that version
  is installed. The new app hands the service over to it (see macOS),
  which sets the new active version.
- macOS bundle swap: Dagu Desktop installs bundle updates itself with an
  atomic exchange of the old and new bundle (`renamex_np` with
  `RENAME_SWAP`), instead of the Tauri updater's two-rename fallback, which
  an interruption can leave with no app bundle at its path. Where
  the volume does not support the exchange, updates are not installed
  unattended: the tray offers the new DMG instead. The same holds when the
  user cannot write the folder that holds the installed bundle, as a
  standard account cannot write `/Applications`.
- Windows: the service host and `dagu.exe` run from per-user copies in
  `%LOCALAPPDATA%\Dagu Desktop\versions\<version>`, never from the install
  folder, so the installer replaces files nothing holds open. After the
  installer, the new app copies its files into a new versions folder and
  hands over in recorded phases: it records the exact release it selected
  as the target in `settings.json`; disables the task, so no trigger can
  start the old host; drains the host through IPC; points the task's action
  at the target's copy; enables the task and runs it. On an interrupted
  handoff, the app, and the host at its own start, first make the task's
  action match the recorded target and the desired state, and only then
  enable the task. The target is never inferred from which copies exist,
  so reinstalling an earlier release keeps it selected. The previous copy
  is removed once the new Dagu is ready.
- AppImage: each version's image lives in its own folder,
  `~/.local/share/dagu-desktop/versions/<version>/Dagu-Desktop.AppImage`,
  next to the static `dagu` copied out of it, and runs the app, the
  updater and the service through its AppImage runtime, so bundled
  libraries keep working. A stable link,
  `~/.local/share/dagu-desktop/Dagu-Desktop.AppImage`, names the active
  version's image; the unit, the autostart entries and the launcher entry
  run that link. Started from a download when no version is installed,
  the app copies itself into its version folder, creates the link and
  relaunches from there, so deleting the download breaks nothing. When a
  version is already installed, a download replaces it only after the user
  confirms, with both versions shown; otherwise the download hands over to
  the installed app and exits.
- Dagu Desktop installs AppImage updates itself instead of using the stock
  AppImage step, which overwrites the image in place: it writes the
  verified image into the new version's folder through a temporary file,
  syncs it and renames it, and relaunches the app from that image. The
  handoff switches the link, by renaming a new link over it, together
  with the active version, so the host and `dagu` move as one. Until
  then, and if the new image cannot run, the link still names the previous
  image, and a login or a host restart starts the previous host and
  `dagu`. The previous version's folder is removed once the new Dagu is
  ready.
- Linux packages: the package manager replaces `/usr/lib/dagu-desktop`, and
  the package scripts restart the units explicitly; see Linux packages and
  repositories.
- When the new Dagu does not become ready within 60 seconds, the tray says
  so and offers the previous release's installer. Data written by the new
  version stays readable by the previous one unless the new release's notes
  say otherwise, as for any Dagu downgrade.

### WebView policy

- Pages from the custom protocol may call only the transport adapter's
  commands (see Desktop transport). The bundled splash page may call only
  `retry` and `open_logs`; the bundled control page also `start`, `stop`,
  `open_in_browser` and `set_browser_password`, which opens the native
  dialog.
- Navigation is limited to the custom protocol origin. A link to another
  URL is considered only when it is a top-level `http` or `https` open
  that the runtime reports as user-initiated (`IsUserInitiated` in
  WebView2, the navigation's user gesture in WebKit). That flag is also
  set for script running in a click handler, so it does not prove the
  user chose the destination: the app then shows a native confirmation
  naming the destination, and opens it in the default browser only on
  the user's confirmation. Other navigations and new windows, other
  schemes and `about:blank` windows are refused. Downloads go to the
  Downloads folder.
- DevTools are off in release builds.
- Features that reach the network outside the request path, WebRTC,
  WebTransport and speculative networking, are turned off where the
  runtime offers a supported setting, such as WebKitGTK's `enable-webrtc`,
  which is off by default; responses carry `X-DNS-Prefetch-Control: off`,
  and the Content Security Policy adds `webrtc 'block'` where supported.
  Browser flags are not used, since WebView2 updates on its own and
  Microsoft does not support flags in production. This is defense in
  depth, not a gate: the window holds no credential, and a page that
  misused these features could reach no more than the same UI open in a
  browser tab.

### Packaging

- **macOS:** `Dagu Desktop.app`, bundle ID `sh.dagu.desktop`, in a
  universal DMG; macOS 13 or later, for `SMAppService`. Tauri builds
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
  needs glibc 2.35 or later; `.deb` and `.rpm` built with nfpm, not Tauri's
  bundler, which would put the `dagu` sidecar in `/usr/bin`. arm64 follows.

### Linux packages and repositories

- Supported packages: Ubuntu 22.04 and later and Debian 12 and later
  (depends on `libwebkit2gtk-4.1-0`, `libgtk-3-0` and
  `libayatana-appindicator3-1`), and Fedora 40 and later (depends on
  `webkit2gtk4.1`, `gtk3` and `libayatana-appindicator-gtk3`). RHEL 9
  ships only the WebKitGTK 4.0 ABI and glibc 2.34, so neither the packages
  nor the AppImage support it.
- Layout: `/usr/lib/dagu-desktop/` holds `dagu-desktop` and `dagu` with an
  `install-owner` marker; `/usr/bin/dagu-desktop` starts the app; the user
  unit is `/usr/lib/systemd/user/dagu-desktop.service`. No `/usr/bin/dagu`.
- One installation owns the service per user. `settings.json` records
  which one, package or AppImage, and each uses its own unit name, so
  neither can shadow the other's unit. A second installation does not
  register its service: it offers "Switch to this installation", which
  stops and disables the other's unit and takes over. Package scripts act
  only on `dagu-desktop.service` and only when systemd loaded it from
  `/usr/lib/systemd/user/`.
- Dagu Desktop enables the unit for each user who runs it. On upgrade the
  package scripts reload and restart the unit in each running user
  manager, lingering ones included. They use the distribution's helper
  where it handles user units: `deb-systemd-invoke --user`, which also
  honors `policy-rc.d`, on Debian and Ubuntu releases whose
  init-system-helpers support it, and systemd's user-unit RPM macros on
  Fedora. On releases whose helper lacks that, they fall back to running,
  for every active `user@<uid>.service`, `systemctl --user -M <user>@
  daemon-reload` and then `try-restart dagu-desktop.service`, after
  checking `policy-rc.d` themselves on Debian and Ubuntu. A unit the user
  disabled with Stop stays disabled. Logged-out users get the new version
  at their next login.
- Startup and removal share a removal marker,
  `/var/lib/dagu-desktop/removing`, which only root can write.
  `/var/lib/dagu-desktop/` is created by `postinst` and owned by no
  package, so upgrades keep it. Every service host reads the marker before
  it spawns `start-all` and refuses to start while it exists.
- Removal identifies live service processes by what the kernel reports,
  not by files users can create. A process counts when all hold:
  - it is in a user manager's `dagu-desktop.service` cgroup, as
    `/proc/<pid>/cgroup` shows. systemd places the host there, the host's
    `start-all` inherits it, and `start-all` stays there after its host
    exits, since `KillMode=process` leaves remaining processes in the
    unit's cgroup;
  - its executable, as `/proc/<pid>/exe` names it, lies under
    `/usr/lib/dagu-desktop/`, deleted files included after an upgrade.
    This leaves out admitted runs, which share the cgroup but execute from
    the per-user run-binary store;
  - it holds the service token, an open descriptor on
    `/usr/lib/dagu-desktop/dagu-desktop` that the host opens before it
    reads the marker and passes only to its `start-all`, which marks it
    close-on-exec. Runs and workflow steps never inherit it, so a workflow
    that invokes the packaged `dagu` CLI, which shares the cgroup and the
    executable folder, does not count.

  The check must see every real service process, and it does: the token
  passes continuously from host to `start-all`. It may also count a
  process that the service's own user deliberately made look like one,
  by opening the same file inside the unit's cgroup. No other account can
  place a process in that cgroup, and ordinary steps and CLI use never
  hold the token, so such a process only delays the removal, which names
  its user as it would for a running service, until the administrator
  ends it.

  The kernel sets both at `fork` and `exec`, and the removal script runs as
  root, which `hidepid` does not hide processes from. The app window and a
  CLI process, even a long-running foreground `dagu start`, run outside
  the unit and do not count; they keep running from deleted files, like
  the processes of any removed package, and can start no service once the
  unit is gone.
- `prerm remove` on Debian and Ubuntu, and `%preun` with `$1 == 0` on
  Fedora, the final removal only, write the marker, stop the unit in every
  running user manager the same way, and then wait up to 60 seconds until
  two consecutive scans of `/proc` find no service process. Two scans
  suffice: a host that read no marker stays alive until its `start-all`
  exists, and `start-all` passes the token to nothing else, so the one
  hand-off from host to child is all that a single scan can miss.
  Upgrades, Debian's `prerm upgrade` and RPM's `%preun` with `$1 >= 1`,
  which RPM runs after the new `%post`, never touch the marker.
- `dpkg` and `rpm` remove the files after that script exits, so the scans
  do not span the removal; the marker does. It is cleared only when the
  package manager has finished one way or the other:
  - Debian and Ubuntu: `postrm remove` clears it after the files are gone;
    `postinst abort-remove`, which `dpkg` runs when the removal fails,
    and `postinst configure` clear it when the package stays or is
    installed again.
  - Fedora: `%postun` with `$1 == 0` clears it after the files are gone;
    `%post` clears it when the package is installed again. RPM has no
    `abort-remove` hook.
  - An interruption after the removal script succeeded leaves the marker,
    so startup stays blocked until the package manager completes the
    removal or the package is installed again.

  When service processes remain after the wait, because `policy-rc.d`
  denied a stop while the helper still exited successfully or a drain did
  not finish, the removal script fails, clears the marker and names the
  users who must stop Dagu first. Users who were
  logged out keep an enablement link to a unit that no longer exists;
  systemd skips it, and reinstalling the package restores it. All data
  stays.
- The release publishes `dagu-desktop` to apt and yum repositories with
  `stable` and `preview` components, signed with a project GPG key, as
  static files on project hosting. Install docs show the one-time setup of
  the key and `/etc/apt/sources.list.d/dagu.list` or
  `/etc/yum.repos.d/dagu.repo`.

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
  src-tauri/        Rust app and service host, tauri.conf.json,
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
- The updater's own signature covers only a payload's bytes, not the
  version the feed advertises. From the first public build, each release
  therefore also publishes a manifest signed with the same pinned key,
  naming the version, the channels it is published to (`preview` alone,
  or `stable` and `preview`), and for each target, the OS, architecture
  and package format, the SHA-256 of its payload. Before any file is
  replaced, by the Tauri updater on Windows or by Dagu Desktop's own
  installers on macOS and the AppImage, the app requires a valid manifest
  signature, the feed's version equal to the manifest's, the app's
  configured channel among the manifest's channels, a version greater than
  the installed one, and the payload hash of the app's own target, and
  discards the update otherwise.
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
- `start-all` gains `--lifeline=stdin`, the profile lock, and, in desktop
  mode or with `server.local_socket`, a socket listener. Without them it
  behaves as today.
- The health endpoint gains the instance ID, the profile ID and the
  scheduler state; existing fields stay.
- User records do not change.
- The desktop run-binary store is new; the old `run-binaries` folder keeps
  its behavior.
- Run admission, the queue and run recovery do not change.
- New-version web servers write discovery records under
  `<data>/web-servers/`; older versions ignore the folder.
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
  socket listener. Each socket request reads the desktop user from the user
  store, one small file read. Each open stream or terminal of the window
  checks its principal every 30 seconds, also one store read plus one
  authorization per subscribed topic; these exist only while the window is
  open.
- The service host sleeps on its child and its IPC socket. On Windows the
  repetition trigger runs every five minutes and ends at once while the
  host runs. The app polls one health endpoint every 10 seconds while open
  and reads no run or DAG directories. WebView memory is held only while
  the window is open.
- The in-process transport adds one local hop per request, and streams
  add one IPC relay.
- Run-binary copies cost one hash and copy per new build, and one open
  lease, a lock or a handle, per run process.
- Each web server writes one discovery record at start and removes it at
  exit; there is no heartbeat. Readers check a record with one health
  request.
- Sizes: the universal macOS binary is about twice a single-arch one; the
  AppImage adds WebKitGTK. Both are downloads, not runtime cost.

## Security

- The managed server listens only on loopback, checked on its final
  configuration, and keeps the profile's own authentication; Dagu Desktop
  signs in only to builtin-auth profiles, and trusted-proxy login is off.
- The window reaches the server only through the local socket. The OS
  limits the socket to the user, the app checks the folder and the socket
  before use, and the server checks the peer where the OS allows. A socket
  request acts only as the desktop user, which only admin authority sets.
- The window has no network listener: the WebView reaches Dagu only
  through in-process handlers and IPC, holds no cookie or token, and its
  Content Security Policy keeps its requests on its own origin.
- Setup runs only over the socket in desktop mode.
- A server outside Dagu Desktop gets no desktop credential unless it opts
  in to the local transport in its own config.
- Credentials from the shell are kept only in the OS keychain, passed only
  when Dagu's credential filter keeps them from steps, and never written
  to settings files or exports.
- Updates are verified with a pinned minisign key over both the payload
  and a manifest that binds it to its version, and Linux repositories with
  a GPG key. Losing either private key strands installed copies, so
  both are kept with an offline backup.
- macOS and Windows bundles are code signed; macOS bundles are notarized.
- The background service runs as the logged-in user, with that user's
  rights only.

## Rollout

1. Phase 0, core: the profile resolver; the profile lock; the local socket
   transport with peer checks, the desktop user and `server.local_socket`;
   the desktop session in the UI and the terminal; setup over the socket
   only in desktop mode; the web server discovery record and the health
   fields; the scheduler `starting` state; `--lifeline=stdin`, closing
   admission on it, and the URL return pipe; the runtime configuration as a
   script file for desktop sessions; the session generation; loopback
   enforcement and the bootstrap and signal-handling overrides of desktop
   mode; the Windows windowless, job-free launch path, verified with the
   exact non-admin task on every supported Windows version; the
   content-addressed run binary store with its leases; install ownership
   markers; the user store ID file and store-scoped binding; and owner
   identities and process start times in discovery records.
2. Phase 1: macOS internal alpha, then a public preview on macOS, Windows
   (x64 and arm64) and Linux (AppImage, `.deb`, `.rpm`, repositories), with
   the updater on from the first public build.
3. Phase 2: "Let Dagu Desktop run Dagu" migration, Linux arm64, native
   notifications for failed runs, the `dagu` CLI in the Linux repositories,
   and moving the managed OpenCode host out of the server's lifetime.
4. General availability: the docs recommend Dagu Desktop for workstations
   and the existing installers for servers.

## Verification and acceptance criteria

- Go tests:
  - the profile resolver's precedence, including the desktop profile and
    relative values;
  - the profile lock across a draining server and its replacement;
  - the socket transport rejects another account's peer, an unsafe folder
    or socket, an overlong path, and a profile without builtin auth or a
    password admin, which stays browser-only with its own sign-in; a stale
    socket is replaced only under the profile lock, a live one never;
  - setup over TCP is refused in desktop mode; setup over the socket
    records the desktop user and is idempotent after a crash; switching
    the desktop user needs the target admin's password, and switching
    closes the previous user's streams and terminals;
  - the desktop session loads the user, SSE and the terminal without a
    token, with roles enforced;
  - closing the lifeline refuses API starts, stops dequeuing, dispatch and
    coordinator acceptance, and does not signal runs, also with propagation
    enabled in the config;
  - setup interrupted after recording the pending ID, and after creating
    the user, finishes on the next start and binds only that user;
  - desktop mode turns off trusted-proxy login on TCP;
  - two profiles under one account never unlink each other's socket, and
    the app refuses a socket whose profile or instance ID does not match;
  - a page from an earlier instance or desktop user gets no response;
  - a run-binary copy survives cleanup while a retry or a sub-run started
    after a newer build arrived still needs it, including when the launcher
    dies right after spawning and when the child is suspended;
  - a pending setup whose store another server initialized binds nothing;
  - the server refuses a socket request with an old session generation,
    including after the desktop user changes from A to B and back to A;
  - a conflicting legacy host setting such as `DAGU__ADMIN_HOST` cannot
    move the managed listener off loopback;
  - the service host, `start-all`, `dagu server` and the CLI resolve the
    same runtime folder before and after login and whatever the
    environment, and a network-mounted Desktop folder is refused;
  - the bound URL reaches the host on the return pipe while the lifeline
    still ends `start-all` on end of file;
  - an opted-in server refuses socket requests after its store is replaced
    or its configured user is recreated, until it is enrolled again;
  - a binding is refused after the user store moves or a different store
    takes its place, until an admin of that store proves it, and survives a
    restore of the same store at the same path;
  - the server refuses remote-node forwarding for socket requests, and an
    ordinary `409` passes through while the stale-session signal keeps the
    page for a reload;
  - a profile with `public_url` set, or with OIDC configured, OIDC-only or
    alongside password admins, is not managed;
  - the socket client refuses a path with a writable or linked ancestor and
    a server running as another account;
  - a trusted-proxy-only profile is not managed and says why;
  - discovery records carry the owner identity and process start time, and
    only records of the reader's own owner identity whose process is gone
    are removed;
  - a managed server refuses to start on any address other than loopback;
  - a profile with `headless: true` is not managed, and the reason
    shows before startup;
  - a shell-only `DAGU_AUTH_MODE` or `DAGU_HEADLESS` either reaches the
    service or keeps the profile unmanaged, never yielding other sign-in
    settings than the shell's; an unknown `DAGU_*` value, and a
    `DAGU_GITSYNC_REPOSITORY` URL with credentials, are never written to
    settings;
  - in browser-only mode, a fresh install asks for a browser password
    before Open in Browser, with a working keychain too; with an IP
    allowlist that excludes loopback, it names the setting and offers
    neither;
  - a web-client app with a localhost callback, `localhost` or
    `127.0.0.1`, with or without a base path, completes a connection
    started in the window through the callback-only listener; when its
    port is taken, Connect for that app is unavailable while scheduling
    keeps running; an app with a non-loopback callback shows "Reconnect
    needed";
  - a folder change in Settings applies to the service even when the
    shell exported `DAGU_DATA_DIR` at import, and when the host inherits
    `DAGU_DATA_DIR` from the systemd user environment or, on Windows, the
    registry;
  - installed-client apps need no URI confirmation; a `localhost` callback
    is served on both loopback families, and Connect is unavailable while
    another process holds the port on `::1`, or when the IP allowlist
    refuses the callback;
  - script in the window, also in a click handler, cannot make the app
    open a URL without the native confirmation; a confirmed external link
    opens in the default browser, and the OAuth
    authorization of a Connection opens only after the native
    confirmation, once per session, for a session of the current desktop
    principal;
  - a profile with `ip_access.trusted_proxies` is not managed, and a local
    TCP client with a forged forwarded address is refused by the managed
    listener's allowlist;
  - apps with `https` callbacks show "Not available in Dagu Desktop yet",
    and installed clients still connect;
  - a managed start, `dagu secret resolve` from the desktop CLI, and a run
    whose key file was deleted after the server started, with a missing
    or different encryption key, fail with the reason and never generate
    a new key; a fresh data folder gets one key at its first start, and a
    folder change in Settings enrolls the new folder;
  - a forged shared discovery record, or another host's, neither stops a
    start nor receives a request from the app, nor does a private record
    whose listener the OS does not attribute to its process;
  - on macOS, a host that missed the app's start message starts
    `start-all` once `settings.json` records `registered`;
  - on macOS, logging out and in after the drain of a handoff and before
    the new service bundle registers, with the app's start at login off,
    keeps scheduling paused until the app runs; an app update whose new
    app cannot open leaves the previous service running across logins;
  - server-sent event and terminal messages larger than Tauri's channel
    fetch threshold arrive intact in the window;
  - a managed `start-all` runs no coordinator unless Settings turns it on;
    then it listens on loopback only, refuses h2c calls and calls without
    the peer token, and a same-machine worker configured with the
    address, the published CA and the token connects; the coordinator has
    no entry in the shared service registry, and the bundled scheduler
    dispatches to it;
  - with the saved port taken, the window and scheduling work, and the
    tray reports the browser address and HTTP MCP as unavailable; the MCP
    setup page generates the stdio bridge configuration, which works
    through the socket with the client's API key;
  - with the coordinator off, a DAG with `worker_selector` stays queued
    with the reason instead of running locally; the desktop CLI dispatches
    to the coordinator the service uses;
  - with a nonempty IP allowlist, socket requests work and TCP requests
    from addresses outside the list are refused;
  - an update whose manifest names another version than the feed, or a
    version not greater than the installed one, is discarded before any
    file is replaced;
  - on Windows, installing a release over an installed one, newer or
    older, keeps the task, the active version and the desired state; a
    final uninstall after an interrupted replacement removes the task;
  - a stable install rejects a validly signed preview release, and a
    payload whose hash belongs to another target;
  - a workflow save from the window succeeds with the default CORS policy,
    and a TCP request with a foreign origin is still refused;
  - on macOS, install to `~/Applications` and update work from a standard
    account, and an install the user cannot write offers the DMG;
  - a user disabled, deleted or demoted by another process loses socket
    access at the next request, and open streams and terminals close within
    30 seconds; an unreadable store refuses requests;
  - with another scheduler holding the lock, known or not, the managed
    service starts and its scheduler reports `standby`, then `starting`
    after acquiring the lock, then `active`;
  - a server-sent event stream drops a Wiki topic within 30 seconds after
    another process removes the workspace grant;
  - a replacement host waits for its predecessor's draining `start-all`
    and starts on its own when the desired state is running, also when the
    predecessor died before recording the child's process ID, and when the
    child is suspended after taking the profile lock and before serving;
  - a stream subscribed to all workspaces closes and reconnects within 30
    seconds after another process removes one workspace grant;
  - a sub-run started after a Settings folder change uses the folders its
    run started with;
  - two servers sharing a data folder with different users or DAG folders
    get different profile IDs;
  - before the handoff, restarting `start-all` or the host still runs the
    active version's `dagu`, also when the host is newer;
  - install ownership for every marker and for linked and copied binaries;
  - the discovery record and health endpoint carry the bound port, instance
    ID, profile ID and scheduler state.
- A `desktop.yaml` workflow on pull requests with `full-ci` and on every
  push to `main` that touches its paths, as `AGENTS.md` requires for heavy
  checks. Its path filter covers `desktop/**`, `internal/launcher/**`,
  `internal/upgrade/**`, `internal/intake/**`, `internal/auth/**`,
  `internal/persis/store/**`, `internal/service/frontend/**`,
  `internal/service/scheduler/**`, `internal/cmd/startall*`,
  `internal/cmd/login_shell_path*`, `internal/cmn/config/**`,
  `internal/cmn/loginshell/**`, `internal/cmn/cmdutil/**`,
  `internal/persis/file/**` and `ui/**`. It runs `cargo fmt`, `clippy`,
  tests, unsigned bundles on every target, and the Linux service tests
  below. These gate merges.
- Service tests that gate releases, in the release workflow before any
  channel head moves:
  - Linux with systemd: the `ubuntu-24.04` hosted runner with lingering
    enabled for the runner user, so `systemctl --user` works.
  - Linux without systemd: an Ubuntu container; the test kills the host and
    asserts that the tray reports it and Start Dagu recovers, since nothing
    restarts it automatically there.
  - Windows x64 and arm64: self-hosted Windows VMs that log the test user
    on interactively, for Task Scheduler, job breakaway and the isolation
    check.
  - macOS: the `macos-15` hosted runner, whose session is logged in, for
    `SMAppService`; where registration needs approval there, the release
    manual check covers it.
  - On each, the test starts the service on a temporary profile, quits the
    app and checks that a scheduled DAG still runs, stops Dagu and checks
    that a run started before the stop finishes, kills the host and checks
    that it comes back (except on the fallback), and restarts the server
    and checks that the window reconnects with a new instance and no
    reused session.
  - On Windows, the test also runs the host inside a nested job and checks
    that `start-all` refuses to admit work.
  - Handoff interruptions: on macOS between drain and the new service
    bundle's registration, and
    on Windows between disabling the task and enabling it again, each
    recovers when the app runs again. With the AppImage, an update killed
    mid-write, or a new image that cannot run, leaves the link on the
    previous image, which a host restart still starts; on macOS, an update
    killed during the bundle swap leaves a launchable app bundle at its
    path.
  - A first launch, and a workflow edit in the editor, on the oldest
    supported WebView of each OS.
  - The core refuses login, setup and password routes even to a crafted
    request from the window, and server-sent events and the terminal work
    through the IPC adapter.
  - Open in Browser for a registered service goes only to a listener the
    OS attributes to that service's process.
  - A package install on a system without a systemd user manager refuses
    to start Dagu and points to the AppImage.
  - Package removal fails while a host or `start-all` is alive and
    succeeds once both exited, with admitted runs, open app windows and a
    long-running foreground `dagu start` from the CLI link, and a managed
    workflow that invokes the packaged CLI, still running;
    a host starting during removal either sees the marker or blocks the
    removal, also when it spawns `start-all` and exits during a scan;
    removal waits for a `start-all` that keeps draining after its host
    was killed, and fails, naming the user, while one stays
    suspended past the timeout; an interrupted removal keeps startup
    blocked until the package manager finishes, on both `dpkg` and `rpm`;
    an upgrade with a running service leaves no marker, on both.
  - A second installation of the other kind does not register its service
    until the user switches, and package scripts never touch the AppImage
    unit.
  - Nothing listens on the network for the window, also after the app is
    killed abruptly. On Windows the window loads from the registered
    `dagu` scheme, a listener on loopback port 80 receives no request
    from the window, and with a WebView2 runtime lacking full
    interception the window does not open.
  - On Linux, the window-only controls on a GNOME session without an
    indicator extension, also with browser-only mode, where the control
    page starts Dagu, sets a browser password and opens the browser.
  - On Windows, a sub-run started from a copy whose launcher died right
    after spawning, while cleanup runs.
- Interruption cases: a first start killed after setup, and an update
  killed before and after the new app moved the service, each ending with
  Dagu running on one version.
- Before each public release, a manual check on each OS: install, first
  sign-in, open an opted-in server and refuse one that has not opted in,
  `spctl` accepts the DMG, `apt` and `dnf` install, upgrade and remove, and
  the macOS privacy check above.

## Alternatives

- **The app runs Dagu as its own child process.** Simpler, but scheduling
  would stop whenever the user quits the app, which defeats a scheduler.
- **Signing in over TCP with a shared secret.** A listener that takes the
  port, or a relay, can capture what the app sends, and a token in the
  WebView's storage is readable by anything served from that origin. The
  local socket and the in-process transport avoid both.
- **A loopback reverse proxy for the window.** It keeps the UI on plain
  HTTP, but a port can change hands between a failure or crash and the
  WebView's teardown, and a host-scoped cookie reaches every port. Serving
  the window in process leaves no port to take.
- **Binding the desktop user in the shared user store.** Older versions
  that rewrite a user record would drop the field, and an OS account ID
  means nothing on another host that shares the folder. The binding lives
  in the server's local desktop settings instead.
- **Automatic rollback.** It needs a transaction owner outside the app, a
  store of bootable versions, and a signed data-compatibility contract per
  release pair. A failed start is rare enough that reporting it and
  offering the previous installer is the better trade.
- **Rewriting the service definition for each change.** The macOS plist is
  part of the signed bundle; a fixed entry point with a settings file keeps
  registrations stable.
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
