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
  processes then, runs included, as it does for any per-user service.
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
  a few seconds and admitted runs keep running. Before the handoff starts,
  the running service process keeps the previous Dagu; on macOS and with
  the AppImage its executable is replaced in place, so a service restart in
  that window starts the new Dagu. If the app is interrupted during the
  handoff, scheduling stays paused until the app runs again, and it then
  completes the handoff. On macOS the next app launch is the recovery
  boundary, since an updated agent may need re-registration before launchd
  starts it.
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

- Windows: the uninstaller records the stopped state, stops Dagu through
  the service host, removes the logon task and the per-user copies, and
  keeps the data folder.
- Linux packages: removal stops the user units of running user managers and
  keeps the data folder. The AppImage has "Remove Dagu Desktop" in
  Settings, which stops Dagu and removes the installed image, the unit or
  the autostart entries for both the app and the service, and the CLI link.
- macOS: Settings has "Remove Background Service", which stops Dagu and
  unregisters it before the user deletes the app. An app deleted without it
  leaves an entry that fails to start, which System Settings lists under
  Login Items and can remove.

### Failures

| Failure | What the user sees |
| --- | --- |
| Port taken | The server binds another port and publishes it; the app follows. |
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
                from <data>/desktop-run-binaries/<sha256>/dagu

Dagu Desktop window and tray (Tauri, Rust)
 |  WebView -> app-owned proxy on 127.0.0.1 -> local socket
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
| macOS 13.3+ | `SMAppService.agent` with a fixed plist in the bundle (`Contents/Library/LaunchAgents/sh.dagu.desktop.agent.plist`): `BundleProgram` `Contents/MacOS/dagu-desktop`, `--service`, `RunAtLoad`, `KeepAlive` with `SuccessfulExit` false | launchd, on a non-zero exit | `register()` | stopped state, IPC stop, host exits 0, `unregister()` |
| Linux with systemd | user unit `dagu-desktop.service`, `KillMode=process`, `Restart=on-failure`, `TimeoutStopSec=45` | systemd | `systemctl --user enable --now` | stopped state, `systemctl --user disable --now` |
| Windows | Task Scheduler task for the current user, below | the task's repetition trigger | enable and run the task | stopped state, IPC stop, disable the task |
| Linux without systemd | XDG autostart entry | none | write the entry and start the host now | stopped state, IPC stop, remove the entry |

#### macOS

- `AssociatedBundleIdentifiers` names `sh.dagu.desktop`, so System Settings
  shows Dagu Desktop.
- `settings.json` records the bundle path and executable version of the
  registration and a phase (`registering`, `registered`, `unregistering`).
- On every launch, and after every update, the app compares the current
  bundle path and executable version with the recorded ones. When either
  differs, it hands the service over in this order, recording each phase:
  1. asks the running host over IPC to drain: close the lifeline, wait for
     `start-all` to exit, and exit 0, which `KeepAlive` does not restart;
  2. calls the asynchronous `unregister(completionHandler:)` and waits for
     completion;
  3. registers again from the current bundle, and launchd starts the new
     host when the desired state is running.

  An interrupted handoff resumes from its recorded phase at the next
  launch. Until the drain starts, the existing registration keeps running;
  after it, scheduling is down until the handoff completes.
- Reconciliation, at every app launch: the app reads both
  `SMAppService.status` and whether a host answers its IPC. When the
  desired state is running and no host answers, it does not call
  `register()` on a registered service, which fails with
  `kSMErrorAlreadyRegistered`; it unregisters, waits for completion, and
  registers again. Outside an update, the agent's `RunAtLoad` starts the
  host again at the next login. After an update whose re-registration is
  still pending, launchd may refuse to start the replaced agent, so the
  next app launch is the recovery boundary; it is at login when the app's
  own start at login is on.
- When the recorded bundle no longer exists, the app registers from the
  current bundle. `requiresApproval`, at any time, shows the Login Items
  prompt, and the agent runs once the user approves.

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
- This launch path is new work. The Windows service path today uses a
  chosen parent process instead (`internal/launcher/service_windows.go`).

### Admission and stop

- The service host holds a pipe to `dagu start-all`'s standard input. New in
  `start-all`: with `--lifeline=stdin`, the server stops gracefully when its
  standard input closes, as on SIGTERM. Windows has no signal a windowless
  process can send to `dagu`, and a host that dies abruptly still closes
  the pipe. The host waits up to 30 seconds for `start-all` to exit, then
  kills it.
- Closing the lifeline closes every admission path at once, before
  anything else shuts down:
  - The scheduler stops creating runs from schedules and stops dequeuing.
  - The API refuses new starts, enqueues and retries with `503`; the
    server keeps answering reads until it exits.
  - The queue dispatcher stops handing items to the local launcher and to
    the coordinator (`internal/service/scheduler/queue_dispatcher.go`).
  - When the bundled coordinator is on, it stops accepting dispatches.
- The attempt claim is the admission boundary. It is a durable record that
  the runner process itself writes for its attempt ID, with its process ID
  and start time, under the attempt lock, before it runs any step. Neither
  the `Queued` status that enqueue writes (`internal/intake/queue.go`) nor
  a heartbeat counts.
- One ordering holds between Stop and claims: closing the lifeline stops
  new dispatches, and a runner spawned before that still claims its attempt
  and runs. The dispatcher removes a queue item only after it reads the
  claim of the attempt it dispatched
  (`internal/service/scheduler/queue_dispatcher.go`), so such an item is
  removed by reconciliation at the next start.
- Before spawning, the dispatcher writes a launch record for the attempt:
  the attempt ID, the host ID and the server's instance ID. The runner's
  claim also carries the host ID. A process ID and start time say nothing
  about another host, so reconciliation acts only on records of its own
  host. Records of another host stay with that host. When that host never
  returns, for example after a standby scheduler on this host took over,
  its unfinished attempts and API reservations are held, not guessed: the
  UI lists them as "owned by <host>, which is not responding", with Mark
  as lost, which writes a final `failed` status and lets the retry policy
  decide, and, for attempts without a claim, Dispatch again. Both need an
  operator's decision, and both first ask the operator to confirm that the
  other host's launcher and runners are stopped, or that the host is cut
  off from the shared store, since either action would duplicate work if
  that host came back. The scheduler's zombie repair
  (`internal/service/scheduler/zombie_detector.go`) follows the same rule:
  it acts only on attempts whose owner is this host.
- Reconciliation, at every start, for each queue item and API reservation
  of this host:
  - a final status, or a claim with a live process: remove the item;
  - a launch record and no claim, while the launching instance is alive:
    wait, since the runner may still claim;
  - a launch record and no claim, with the launching instance gone, the
    spawn timeout passed, and no process holding the attempt lock:
    dispatch the same attempt again;
  - a claim whose process is gone and no final status: write a final
    `failed` status for that attempt with the reason "runner lost", remove
    the item, and let the DAG's retry policy decide;
  - neither record: leave the item queued for the next dispatch.

  A distributed attempt moves when the coordinator accepts it, and is
  dispatched again only when the coordinator has no durable acceptance
  record for it.
- Starts through the API (`internal/service/frontend/api/v1/dags.go`): a
  request without a run ID still gets one from the server, as today. A
  request with a run ID first reserves it, scoped to the project and the
  DAG as run IDs are today, with a create-if-absent record under the run ID
  lock that also stores the validated launch inputs; then it launches. A
  repeated request returns the reserved run only when it comes from a
  caller allowed to see that run and its inputs match; any other request
  with that ID gets `409`. The desktop window always sends a run ID, so it
  can look a start up after a reply lost to a stopping server. A
  reservation without a claim is launched at the next start, as a queued
  item is, so such a start is neither lost nor run twice.
- Stop and Update must never end admitted runs. During shutdown `start-all`
  calls `launcher.StopRuns`, which signals runs when
  `signal_handling.enable_propagation` is set and waits for
  `signal_handling.drain_timeout` (`internal/cmd/startall.go`,
  `internal/cmd/context.go`). The service host starts `start-all` with
  propagation off and no drain, whatever the shared config says, and
  Settings notes the override.
- Exceptions to run survival:
  - Logout and reboot end runs.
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

- Both locks below live in the per-user runtime folder of Local transport
  and the desktop user, named by the profile ID. That folder is local by
  construction (`$XDG_RUNTIME_DIR`, `/tmp`, `/private/tmp`, or
  `%LOCALAPPDATA%`, which does not roam), never the shared data folder or
  a home folder that may be mounted from the network. A file system that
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
- Socket path: one socket per profile, named by the first 16 hex digits of
  the profile ID, `<p>.s`, in `$XDG_RUNTIME_DIR/dagu-desktop/` on Linux
  when that folder exists, else `/tmp/dagu-<uid>/` on Linux and
  `/private/tmp/dagu-<uid>/` on macOS, where `/tmp` is a symbolic link to
  `/private/tmp`; each is created with mode `0700`. On Windows it is
  `%LOCALAPPDATA%\Dagu Desktop\run\`, with a protected DACL for the
  user. Binding and unlinking a
  socket happen only under that profile's lock, so two profiles never touch
  each other's socket. Socket paths are limited to about 100 bytes on macOS
  and Linux and 108 on Windows. When no candidate fits, or a folder exists
  but belongs to someone else, the local transport is unavailable: the
  server runs without it and the window offers Open in Browser.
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
- Passwords never pass through the web UI or the proxy. Every prompt above,
  and "Set a browser sign-in password" below, is a native dialog of Dagu
  Desktop, which sends the password straight over the verified socket.
  The desktop window never shows the web sign-in page.
- Dagu Desktop never changes a profile's authentication, and decides what
  it can do from the sign-in methods the profile offers
  (`internal/cmn/config/config.go`):
  - Builtin auth, the default when no mode is configured, with an admin
    that can sign in with a password, or with an empty user store: the
    desktop window and the desktop user. OIDC providers inside builtin auth
    may exist alongside such admins.
  - Builtin auth whose admins sign in only through an external provider,
    for whom Dagu refuses password checks and resets
    (`internal/service/auth/service.go`); basic auth; or no auth: managed
    and browser-only, with its own sign-in. With `auth.mode: none`, the
    tray warns that any local user can use Dagu.
  - A profile whose only sign-in is trusted-proxy login: not managed.
    Desktop mode turns that login off (below), which would leave no way in,
    so Dagu Desktop says "This profile signs in through a trusted proxy;
    keep running it with its existing service" and starts nothing.
  - A profile with no working sign-in at all: the tray reports "No way to
    sign in to this profile" instead of declaring it ready.
- Desktop mode ignores `auth.builtin.initial_admin` from the environment
  and the config before secret files are loaded
  (`internal/cmn/config/loader.go`).
- Desktop mode turns off trusted-proxy login on the TCP listener. Builtin
  auth can take the user from proxy headers, and it trusts loopback peers
  when no proxy list is set (`internal/service/frontend/server.go`,
  `ipaccess.go`), so another local account could otherwise sign in as
  anyone. The desktop proxy uses the socket, not those headers.
- When the desktop user is disabled or deleted, or the desktop user
  changes, the server closes every open socket stream and terminal for the
  previous user at once.
- Setup also generates a password for the admin. It goes to the OS
  keychain for outside browsers; without a keychain it is discarded, and
  Settings offers "Set a browser sign-in password", which the desktop user
  is authorized to do.
- An existing `start-all` or `dagu server` outside Dagu Desktop opts in
  with `server.local_socket: true` and `server.local_socket_user: <user
  name>` in its own config. It then takes the profile lock, owns the
  profile's socket, and accepts socket peers of its own OS account as that
  user. A server running under another OS account cannot be reached through
  a socket the user owns and stays browser-only.

### Desktop session in the web UI

The UI today loads the user and opens server-sent events with a JWT from
`localStorage` (`ui/src/contexts/AuthContext.tsx`,
`ui/src/hooks/SSEManager.ts`), and the terminal WebSocket takes a token in
its query (`internal/service/frontend/terminal/handler.go`).

- Responses over the socket mark the page as a desktop session in the
  template config. In that mode the UI loads the current user from the
  server without a token, opens server-sent events without one, and hides
  Sign out.
- Account actions that submit a password or issue a browser token stay
  out of the window: changing one's own password uses the native "Set a
  browser sign-in password" dialog; resetting another user's password and
  any other such action open in the external browser. In a desktop
  session the UI hides those controls (`ChangePasswordModal`,
  `ResetPasswordModal`), and the proxy refuses the routes that take a
  password or return a token, login and setup among them
  (`internal/service/frontend/api/v1/auth.go`), so they cannot be reached
  through the window even by a crafted request.
- The server derives the principal of every socket request, REST, SSE and
  WebSocket upgrade alike, from the desktop user. Roles apply as for any
  request.
- The terminal is supported on macOS and Linux; its WebSocket upgrade over
  the socket needs no token. On Windows the window hides it (see
  Non-goals).
- Over TCP nothing changes: browsers use tokens as today.

### Desktop proxy

The WebView loads `http://127.0.0.1:<p>/` from a reverse proxy that Dagu
Desktop binds for its own lifetime. The proxy forwards each request,
streaming responses and WebSocket upgrades included, to the socket.

- Access: the proxy accepts a request only with its own `Host` and an
  `HttpOnly`, `SameSite=Strict` cookie it sets when the window opens a
  one-time URL. Ordinary requests also need a `Sec-Fetch-Site` of
  `same-origin` or `none`, and unsafe methods an `Origin` equal to the
  proxy origin. WebSocket upgrades need the exact `Origin`, `Host` and
  cookie; Chromium can omit `Sec-Fetch-Site` on them, so it is not
  required there.
- The proxy consumes its cookie: it strips the cookie before forwarding and
  adds the session metadata below only on the hop to the socket. The
  server refuses remote-node forwarding for socket requests, since
  remote-node forwarding copies request headers to another server
  (`internal/service/frontend/api/v1/remote.go`), and the desktop window
  hides remote-node selection; those features open in the external
  browser.
- Isolation from other loopback listeners: cookies are scoped to a host,
  not a port, so a cookie for `127.0.0.1` would reach any port the page
  requested. The proxy adds a Content Security Policy to every response
  with `default-src 'self'` and every fetch directive the UI uses,
  including `script-src`, `style-src`, `img-src`, `font-src`,
  `connect-src`, `worker-src`, `frame-src`, `form-action` and `base-uri`,
  limited to `'self'` (with `data:` or `blob:` where the UI needs them, and
  never another host or port). With navigation pinned to the proxy origin,
  no request from the window can reach another port, so the cookie cannot
  either.
- Identity change: the server keeps a session generation for the desktop
  user, a counter that grows on every change of the desktop user, so A to
  B and back to A is still a new generation. Each cookie belongs to one
  instance ID and generation. The proxy sends both with every forwarded
  request and upgrade, and the server authorizes a socket request only when
  both match its current values. Otherwise it answers `401` with a
  `Dagu-Desktop-Session: stale` header, a signal no other route uses;
  ordinary errors such as a `409` from a workflow edit
  (`internal/service/frontend/api/v1/dags.go`) pass through untouched.
- On that signal, another instance, or a proxy restart, the proxy rejects
  the old cookie, so no further request of the page succeeds. The window
  keeps the page and shows "Dagu restarted. Reload to continue.", so the
  user can copy unsaved work. On Reload, the app closes the WebView,
  discards its data store, opens a new one, and only then issues a new
  cookie.
- Script and style policy: the template has two inline scripts today, the
  runtime configuration and the early theme switch
  (`internal/service/frontend/templates/base.gohtml`). Phase 0 serves both
  to desktop sessions as script files from the same origin, so `script-src
  'self'` holds without `'unsafe-inline'`. `style-src` is `'self'
  'unsafe-inline'`, since the Monaco editor that edits workflows injects
  styles. Inline styles load nothing by themselves; any `url()` in them is
  governed by `img-src` and `font-src`, which stay on `'self'`, so every
  network request still stays on the proxy origin.
- Older WebViews: `Sec-Fetch-Site` needs WebKit 16.4, so Dagu Desktop
  requires macOS 13.3 or later and WebKitGTK 2.40 or later; WebView2 on
  Windows updates itself. The release check runs a first launch, and edits
  a workflow in the editor, on the oldest supported WebView of each OS.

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
- Runs do not resolve the profile again. The launcher passes the resolved
  profile, the data folder, the config file and every explicit folder
  override, to each run and its descendants as `DAGU_*` environment, which
  outranks the desktop profile. Today it passes only the config file and
  `DAGU_HOME` (`internal/launcher/launcher.go`). A Settings change therefore
  never moves an in-flight run to another folder.
- The desktop profile stores absolute values only: `DAGU_HOME`, the config
  file, and any explicit folder overrides. On the first start Dagu Desktop
  reads them from the login shell, the same way Spec 109 reads `PATH`. A
  relative `DAGU_HOME` resolves against the shell's working folder, the
  home folder for a login shell, and the welcome panel says so.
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
- Loopback is enforced on the final listener configuration, not on the
  variable: the loader applies legacy variables such as `DAGU__ADMIN_HOST`
  after the normal ones (`internal/cmn/config/loader.go`), so desktop mode
  checks the resolved host after loading and refuses to start on any
  address other than loopback unless Settings explicitly allows exposure.

### Port, discovery and readiness

- Each server has a profile ID, the SHA-256 of its resolved data folder and
  config file paths, and a random instance ID per start.
- The server binds the saved port, else 8080, else a port the OS picks, and
  only then writes its discovery record, so the published address is
  always the one in use. A profile whose sign-in needs a fixed address,
  such as an OIDC callback set by `auth.oidc.client_url`
  (`internal/service/frontend/auth/oidc.go`), binds only that address's
  port. When it is taken, there is no fallback: the tray reports sign-in
  as blocked and names the port.
- New in the server: every new-version web server writes a discovery
  record, `<data>/web-servers/<instance-id>.json`, once after binding, with
  its URL, host ID, process ID, process start time, instance ID and
  profile ID, and removes it on a clean exit. The host ID is the machine's
  stable identifier (`/etc/machine-id`, the platform UUID on macOS, the
  `MachineGuid` on Windows), not its name. The record holds no
  credential and has no heartbeat, unlike the service registry's ten-second
  one (`internal/persis/file/serviceregistry`). Readers check a record
  through the health endpoint, which returns the instance ID, the profile
  ID and the scheduler state, and ignore a record whose server does not
  answer with that instance. They delete records only by the rule at the
  end of this section.
- Under the start-serialization lock, Dagu Desktop decides:

  | Found | Decision |
  | --- | --- |
  | A live server of this profile that runs a scheduler, with the local transport | Open it in the window. |
  | A live server of this profile that runs a scheduler, without it | Offer Open in Browser; do not start. |
  | A `dagu server` of this profile that owns the profile's socket | Open it in the window; do not start a second socket owner. The tray shows the scheduler state it reports. |
  | Only web-only servers of this profile without the socket | Start Dagu Desktop's service alongside them and list them in the tray. |
  | A known legacy service (installer, Homebrew, Windows service) whose health reports no profile ID | Its folders cannot be confirmed: ask whether it serves this profile. If yes, offer Open in Browser; if no, start Dagu Desktop's service. |
  | The profile lock held on this host, with no server answering | Do not start; name the holder and offer Retry. |
  | The scheduler lock held by a live scheduler on another host, verified through its registry entry | Start Dagu Desktop's service; its scheduler runs as standby. |
  | The scheduler lock held, with no live holder verified | Do not start; name the holder and offer Retry. |
  | Nothing | Start Dagu Desktop's service. |

  Discovery records live in the shared data folder, and the health
  endpoint is unauthenticated, so neither proves where a browser should
  go. Open in Browser uses only a destination that is both from a trusted
  source and verified live:
  - for the managed server, the URL that `start-all` reports to the service
    host over the lifeline pipe, which the app reads over the host's private
    IPC, even when no socket path fit;
  - for an opted-in server, the URL it reports over its verified socket;
  - for a registered service, the address in the definition the OS
    registered for this user or this machine (the `installer.sh` plist or
    unit, Homebrew's service, the Windows service's `dagu-service.xml`),
    used only after the OS confirms that the listening socket on that
    address belongs to the service's running process. Where the OS does
    not let the user inspect another account's sockets, the app shows the
    address as text with a warning and offers no Open in Browser.

  Other records are shown as information only. Records from other hosts are
  reported, never opened, and a reader removes a record as stale only when
  its host ID is this machine's and no process with its process ID and
  start time exists.
- Readiness: the web is ready when the health endpoint of the expected
  instance answers and, for a desktop server, its socket accepts the
  desktop user. The scheduler reports `starting` until its queue watcher
  and entry reader run, then `active` or `standby`
  (`internal/service/scheduler/scheduler.go` marks itself active earlier
  today; Phase 0 adds `starting`). `standby` is valid when the scheduler
  lock's holder is a live scheduler of the same profile, on this host or
  another. An update counts as started when the web is ready and the
  scheduler is `active` or a valid `standby`. A managed server without the
  local transport, because no socket path fit, is ready when its health
  endpoint answers as the expected instance and the profile has a working
  browser sign-in; the window then offers Open in Browser, and that is not
  an update failure. With no user, setup needs the socket, so the tray
  reports "Setup blocked: local transport unavailable" with the reason, and
  Settings lets the user pick a shorter runtime folder.

### Run binaries

Runs relaunch Dagu from `Paths.Executable`. Inside an app bundle that path
changes when the app updates, an AppImage unmounts its files when it exits,
and on Windows a running binary blocks the update.

Today `start-all` copies its binary to `<data>/run-binaries/` only when the
Windows service runs it (`internal/cmd/startall_service.go`); elsewhere the
copy is a no-op (`internal/launcher/service_other.go`), and cleanup removes
other `dagu-` entries by name (`internal/launcher/run_binary.go`). Desktop
mode uses a separate, content-addressed store:

- `<data>/desktop-run-binaries/<sha256>/dagu`, written once and verified by
  hash.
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

- macOS: the Tauri updater replaces the bundle. Running processes keep the
  old files. The new app hands the service over to the new bundle (see
  macOS), which starts the new `dagu`.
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
- AppImage: one installed image,
  `~/.local/share/dagu-desktop/Dagu-Desktop.AppImage`, runs the app, the
  updater and the service, through its AppImage runtime, so bundled
  libraries keep working. Started from a download when no image is
  installed, the app copies itself to that path and relaunches from there,
  so the updater targets the installed image, and deleting the download
  breaks nothing. When an image is already installed, a download replaces
  it only after the user confirms, with both versions shown; otherwise the
  download hands over to the installed app and exits. Dagu Desktop installs
  updates itself instead of using the stock AppImage step, which moves the
  old image aside and writes the new one in place: it writes the verified
  image to a temporary file in the same folder, syncs it, and renames it
  over the installed image, so an interrupted update leaves a bootable
  image. `dagu` is a static binary, copied next to it the same way for the
  CLI link, and the app then restarts the service.
- On macOS and the AppImage the replacement is in place, so the promise
  covers the running service process only: a host that restarts before the
  new app runs starts the new version.
- Linux packages: the package manager replaces `/usr/lib/dagu-desktop`, and
  the package scripts restart the units explicitly; see Linux packages and
  repositories.
- When the new Dagu does not become ready within 60 seconds, the tray says
  so and offers the previous release's installer. Data written by the new
  version stays readable by the previous one unless the new release's notes
  say otherwise, as for any Dagu downgrade.

### WebView policy

- Pages from the proxy get no Tauri capabilities. Only the bundled splash
  page may call the app, and only `retry` and `open_logs`.
- Navigation is limited to the proxy origin. Other URLs, `target=_blank`
  links and downloads go to the default browser or the Downloads folder.
- DevTools are off in release builds.

### Packaging

- **macOS:** `Dagu Desktop.app`, bundle ID `sh.dagu.desktop`, in a
  universal DMG; macOS 13.3 or later, for `SMAppService` and Fetch
  Metadata in WebKit. Tauri builds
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
  `webkit2gtk4.1`, `gtk3` and `libayatana-appindicator-gtk3`), each with
  WebKitGTK 2.40 or later. RHEL 9
  ships only the WebKitGTK 4.0 ABI and glibc 2.34, so neither the packages
  nor the AppImage support it.
- Layout: `/usr/lib/dagu-desktop/` holds `dagu-desktop` and `dagu` with an
  `install-owner` marker; `/usr/bin/dagu-desktop` starts the app; the user
  unit is `/usr/lib/systemd/user/dagu-desktop.service`. No `/usr/bin/dagu`.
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
- Removal stops the unit in every running user manager the same way, then
  checks that each one reports it inactive before any file is removed.
  When a unit is still active, because `policy-rc.d` denied the stop while
  the helper still exited successfully or the drain did not finish, the
  removal fails and names the users who must stop Dagu first. Users who
  were logged out keep an enablement link to a unit that no longer exists;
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
  target macOS 13.3), `windows-latest`, `windows-11-arm` and `ubuntu-22.04`.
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
- `start-all` gains `--lifeline=stdin`, the profile lock, and, in desktop
  mode or with `server.local_socket`, a socket listener. Without them it
  behaves as today.
- The health endpoint gains the instance ID, the profile ID and the
  scheduler state; existing fields stay.
- User records do not change.
- The desktop run-binary store is new; the old `run-binaries` folder keeps
  its behavior.
- The dispatcher removes a queue item after it reads the attempt's claim
  instead of after the process starts; runs see no difference. Older
  runners write no claim, so a queue item for one is removed as today.
- Claim-based recovery needs every scheduler of the profile to know it. An
  older scheduler that took over the queue would ignore launch records.
  Schedulers record their version in their registry entry; while any
  older scheduler of the profile is registered, every scheduler keeps the
  old admission contract, and the tray shows "Mixed versions: recovery
  limited".
- New-version web servers write discovery records under
  `<data>/web-servers/`; older versions ignore the folder.
- The API accepts a repeated start with the same client-chosen run ID and
  returns the existing run.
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
- The service host sleeps on its child and its IPC socket. On Windows the
  repetition trigger runs every five minutes and ends at once while the
  host runs. The app polls one health endpoint every 10 seconds while open
  and reads no run or DAG directories. WebView memory is held only while
  the window is open.
- The proxy adds one local hop per request.
- Run-binary copies cost one hash and copy per new build, and one small
  claim file per launch. Each run attempt writes one claim record.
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
- No password or token crosses TCP for the window, and the WebView stores
  none. The proxy accepts only its own cookie, `Host`, `Origin` and
  same-origin fetches, and its Content Security Policy keeps every request
  of the window on the proxy origin.
- Setup runs only over the socket in desktop mode.
- A server outside Dagu Desktop gets no desktop credential unless it opts
  in to the local transport in its own config.
- Credentials from the shell are kept only in the OS keychain, passed only
  when Dagu's credential filter keeps them from steps, and never written
  to settings files or exports.
- Updates are verified with a pinned minisign key, and Linux repositories
  with a GPG key. Losing either private key strands installed copies, so
  both are kept with an offline backup.
- macOS and Windows bundles are code signed; macOS bundles are notarized.
- The background service runs as the logged-in user, with that user's
  rights only.

## Rollout

1. Phase 0, core: the profile resolver; the profile lock; the local socket
   transport with peer checks, the desktop user and `server.local_socket`;
   the desktop session in the UI and the terminal; setup over the socket
   only in desktop mode; the web server discovery record and the health
   fields; the scheduler `starting` state; `--lifeline=stdin` and closing
   admission on it; attempt claims as the admission boundary, with
   reconciliation and API run reservations; the runtime configuration as a
   script file for desktop sessions; the session generation; loopback
   enforcement and the bootstrap and signal-handling overrides of desktop
   mode; the Windows windowless, job-free launch path; the
   content-addressed run binary store with its leases; install ownership
   markers; the user store ID file and store-scoped binding; the URL report
   on the lifeline; and host IDs and process start times in discovery and
   launch records.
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
  - a queue item survives a runner that dies before writing its attempt
    claim, is reconciled after a restart, and is not started twice; a
    repeated API start with the same run ID returns the existing run;
  - setup interrupted after recording the pending ID, and after creating
    the user, finishes on the next start and binds only that user;
  - desktop mode turns off trusted-proxy login on TCP;
  - two profiles under one account never unlink each other's socket, and
    the app refuses a socket whose profile or instance ID does not match;
  - a proxy cookie from an earlier instance or desktop user is rejected;
  - a run-binary copy survives cleanup while a retry or a sub-run started
    after a newer build arrived still needs it, including when the launcher
    dies right after spawning and when the child is suspended;
  - reconciliation turns a claimed attempt whose runner is gone into a
    `failed` attempt and applies the retry policy; concurrent API starts
    with one run ID start one run;
  - a pending setup whose store another server initialized binds nothing;
  - the server refuses a socket request with an old session generation,
    including after the desktop user changes from A to B and back to A;
  - reconciliation waits on a launch record of a live instance, dispatches
    again only after the instance is gone and no process holds the attempt
    lock, and never acts on another host's records;
  - an API start with a run ID returns the reserved run for a matching,
    authorized replay and `409` for different inputs; a start without a run
    ID still gets a generated one;
  - a conflicting legacy host setting such as `DAGU__ADMIN_HOST` cannot
    move the managed listener off loopback;
  - attempts and reservations of a host that stopped responding are held
    until an operator marks them lost or dispatches them again;
  - a binding is refused after the user store moves or a different store
    takes its place, until an admin of that store proves it, and survives a
    restore of the same store at the same path;
  - the proxy strips its cookie before forwarding, the server refuses
    remote-node forwarding for socket requests, and an ordinary `409`
    passes through while the stale-session signal keeps the page for a
    reload;
  - an OIDC profile with a fixed callback never falls back to another port;
  - with an older scheduler registered for the profile, every scheduler
    keeps the old admission contract;
  - the socket client refuses a path with a writable or linked ancestor and
    a server running as another account;
  - a trusted-proxy-only profile is not managed and says why;
  - discovery records carry the host ID and process start time, and only
    this host's dead records are removed;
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
  - Handoff interruptions: on macOS between drain and re-registration, and
    on Windows between disabling the task and enabling it again, each
    recovers when the app runs again. With the AppImage, an update killed
    mid-write leaves a bootable image.
  - A first launch, and a workflow edit in the editor, on the oldest
    supported WebView of each OS.
  - The proxy refuses login, setup and password routes even to a crafted
    request from the window.
  - Open in Browser for a registered service goes only to a listener the
    OS attributes to that service's process.
  - A package install on a system without a systemd user manager refuses
    to start Dagu and points to the AppImage.
  - On Linux, the window-only controls on a GNOME session without an
    indicator extension.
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
  local socket and the proxy avoid both.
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
