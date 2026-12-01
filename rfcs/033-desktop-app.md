# RFC 033: Dagu Desktop

- **Status:** Proposed
- **Date:** 2026-12-01
- **Affected areas:** `desktop` (new Tauri project), `cmd` (`start-all`),
  `launcher` (run binaries), `upgrade` (install ownership),
  `serviceregistry`, `service/frontend` (local transport, setup, update
  banner), `cmn/config`, `.github/workflows` (release, CI, package
  repositories), and `docs`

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
running through stops and updates.

The app is built with Tauri v2. It reuses the web UI as it is, and it does
not change how the existing installers, Homebrew, npm or Docker install
Dagu.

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
  or not, and the service manager restarts it when it exits unexpectedly.
- The menu bar or tray shows whether the web UI is ready and whether this
  Dagu owns the scheduler, and lets the user open, stop and start Dagu.
- Steps see the same commands as the user's terminal, within what each
  platform allows (see Profile and environment).
- Admitted runs survive Stop, updates, and crashes of the app, the
  supervisor and the server.
- The app, the `dagu` CLI, editors and MCP agents share one Dagu profile.
- The app updates itself and the Dagu it runs, keeps the previous version
  until the new one is ready, and returns to it when the new one fails.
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
2. Dagu Desktop captures the Dagu settings of the login shell, registers
   the background service and starts it. On macOS the system shows its
   usual notice that Dagu Desktop added a background item.
3. A window shows a splash page while Dagu starts. Within about three
   seconds it shows the workflows page, signed in.
4. A short welcome panel says that Dagu keeps running in the background
   after the window closes, shows the data folder and the web UI address,
   and offers "Install the command line tool".

### Everyday use

- The menu bar or tray icon shows two states: the web UI (ready, starting,
  stopped, failed) and the scheduler (running here, or waiting for the lock
  held by another process or host). Its menu has Open Dagu, Open in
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
  opted in to the local transport (see Local transport). Otherwise the
  window explains the situation and offers Open in Browser, which uses the
  default browser and its normal sign-in page. No desktop credential ever
  reaches that server.
- A later phase adds "Let Dagu Desktop run Dagu", which turns off the other
  service, registers Dagu Desktop's, and keeps the data folder.

### Command line tool

- macOS: "Install Command Line Tool..." creates `/usr/local/bin/dagu` as a
  link to the bundled binary, after the system admin prompt.
- Windows: the installer offers "Add dagu to PATH" for the current user.
- Linux: the AppImage and the packages offer a link in `~/.local/bin`; the
  packages never write `/usr/bin/dagu`.
- The app never replaces a `dagu` installed by Homebrew, `installer.sh`,
  the Windows installer or a distribution package. When one exists, the
  welcome panel shows both versions.

### Updates

- The app checks for updates daily and downloads them in the background.
  The tray offers "Restart to Update".
- Installing an update switches the background service to the new version
  only if Dagu was running before it. Scheduling pauses for a few seconds;
  admitted runs keep running. If the new version does not become ready
  within 60 seconds, Dagu Desktop returns the service to the previous
  version and says so.
- A stopped Dagu stays stopped; only its version changes.
- The web UI update banner inside the app is replaced by that prompt. In an
  outside browser it names the owner of the install, for example "Update
  from Dagu Desktop" or "Update with apt".
- `dagu upgrade` on any binary Dagu Desktop installed exits with the same
  message.

### Uninstall

- Windows: the uninstaller stops Dagu through the supervisor, removes the
  logon task and the per-user versions, and keeps the data folder.
- Linux packages: removal stops the user unit of logged-in users and keeps
  the data folder. The AppImage has "Remove Dagu Desktop" in Settings.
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
| Scheduler lock held elsewhere | The UI works; the tray shows "Scheduler running on <host>" or "waiting for <pid>". |
| Background items not allowed (macOS) | The tray shows "Allow Dagu Desktop in Login Items" with a button that opens System Settings. |
| Another server for this profile | Dagu Desktop attaches to it, or offers Open in Browser when it has not opted in. With two candidates the app asks which one. |
| Local transport unsafe | The runtime folder is not private or is a link: the app refuses to connect and shows why. |
| Desktop user disabled or deleted | The window says so and offers to pick another admin or create one. |
| Update fails to start | Dagu returns to the previous version; the tray shows the reason and Show Logs. |
| Update signature invalid | The update is discarded and the tray says so. |
| Keychain unavailable | Signing in to the window does not need it; Settings offers a password for outside browsers. |
| Login shell unreadable | Steps run with the fallback directories of Spec 109; Show Logs has the warning. |

## Design

### Overview

```
OS service manager (per user, at login)
 |  launchd agent (macOS) | systemd user unit (Linux) |
 |  Task Scheduler logon task (Windows) | XDG autostart (Linux fallback)
 |
 +-- dagu-desktop --background             supervisor, fixed entry point
      |  reads the desktop settings file; IPC on a private socket
      |
      +-- dagu start-all                   stdin = lifeline from supervisor
           |  TCP listener for browsers (builtin auth)
           |  local socket for Dagu Desktop (peer-checked)
           |
           +-- dagu start ...              one per run, own process group
                executes <data>/run-binaries/dagu-<sha256>

Dagu Desktop window and tray (Tauri, Rust)
 |  WebView -> app-owned proxy on 127.0.0.1 (per-launch cookie)
 |  proxy -> local socket of the server
```

Every OS runs the same entry point, `dagu-desktop --background`, so service
definitions never change after registration. The supervisor reads the
mutable settings, starts `dagu start-all` with them, restarts it with
backoff, and answers start, stop and status requests from the app.

### Desktop settings

A per-user settings file holds everything that may change after
registration: the desired state (running or stopped), the captured profile
environment, the active and previous versions, the desktop user ID and the
port preference. It lives in a folder only the OS user can open:

| OS | Folder |
| --- | --- |
| macOS | `~/Library/Application Support/Dagu Desktop` |
| Linux | `~/.config/dagu-desktop` |
| Windows | `%APPDATA%\Dagu Desktop` |

The app writes it atomically. The supervisor reads it at each start.

### Background service per OS

| OS | Registration | Restart | Start | Stop |
| --- | --- | --- | --- | --- |
| macOS 13+ | `SMAppService.agent` with a fixed plist in the bundle (`Contents/Library/LaunchAgents/sh.dagu.desktop.agent.plist`): `BundleProgram` `Contents/MacOS/dagu-desktop` with `--background`, `RunAtLoad`, `KeepAlive` with `SuccessfulExit` false | launchd, on a non-zero exit | `register()` | IPC stop, the supervisor exits 0, then `unregister()` |
| Linux with systemd | user unit `dagu-desktop.service`, `Restart=on-failure`, `KillMode=process` | systemd | `systemctl --user enable --now` | IPC stop, then `systemctl --user disable` |
| Windows | Task Scheduler logon task for the current user, below | Task Scheduler restart settings | enable and run the task | IPC stop, then disable the task |
| Linux without systemd | XDG autostart entry | none for the supervisor | autostart at desktop login | IPC stop, then remove the entry |

- macOS: `AssociatedBundleIdentifiers` names `sh.dagu.desktop`, so System
  Settings shows Dagu Desktop. On every launch the app reads the
  `SMAppService` status. `requiresApproval` shows the Login Items prompt;
  a registration that points at an older location of the app is
  unregistered and registered again from the current one.
- Windows task settings: logon trigger for the user, `InteractiveToken`,
  `LeastPrivilege`, no execution time limit (`PT0S`), start and keep
  running on battery, restart on failure every minute without a count
  limit, and `IgnoreNew` for a second instance. Runs are started with
  `CREATE_BREAKAWAY_FROM_JOB`, as `start-all` already does under the Windows
  service (`internal/cmn/cmdutil` `DetachAttr`), so ending the task's job
  does not end them. The alpha checks that the task's job allows
  breakaway; where it does not, the supervisor starts `start-all` through a
  broker outside the task.
- Without systemd, nothing restarts a crashed supervisor. The tray shows
  "Dagu is not running" and Start Dagu; that is the whole guarantee on such
  systems.

### Supervisor and stop semantics

- The supervisor listens on a socket in the private runtime folder (see
  Local transport) for `start`, `stop` and `status` from the app.
- It holds a pipe to `dagu start-all`'s standard input. New in `start-all`:
  with `--lifeline=stdin`, the server stops gracefully when its standard
  input closes, as on SIGTERM. Windows has no signal a windowless process
  can send to `dagu`, and a supervisor that dies abruptly still closes the
  pipe.
- Stop closes the lifeline and waits for `start-all` to exit, up to 30
  seconds, before it kills it, then exits 0 so the service manager does not
  restart it.
- Desktop Stop and Update must never end admitted runs. During shutdown
  `start-all` calls `launcher.StopRuns`, which signals runs when
  `signal_handling.enable_propagation` is set and waits for
  `signal_handling.drain_timeout` (`internal/cmd/startall.go`,
  `internal/cmd/context.go`). The supervisor therefore starts `start-all`
  with propagation off and no drain, whatever the shared config says, and
  Settings notes the override when the config sets them.
- Runs are separate processes in their own process group. They survive
  Stop, Update, and crashes of the app, the supervisor and the server.
  They do not survive logout or reboot.

### Local transport

The window never talks to the TCP port, and Dagu Desktop never sends a
password or token to a server it has not identified through the OS.

- The server started by the supervisor serves its HTTP API, including
  server-sent events, on a Unix domain socket as well as on TCP. Windows 10
  1803 and later support Unix domain sockets.
- The socket lives in a runtime folder only the OS user can open:
  `$XDG_RUNTIME_DIR/dagu-desktop` on Linux (else
  `~/.local/state/dagu-desktop/run`), `~/Library/Application Support/Dagu
  Desktop/run` on macOS, and `%LOCALAPPDATA%\Dagu Desktop\run` with a
  protected DACL for the user on Windows. Names stay short for the socket
  path limit.
- Before connecting, the app checks that the folder belongs to the OS user,
  grants no one else access, and is not a symbolic link or reparse point.
  If any check fails, it refuses to connect.
- The server checks the peer of each socket connection: `SO_PEERCRED` on
  Linux, `LOCAL_PEERCRED` on macOS. It accepts only its own OS user. On
  Windows the folder DACL is the check.
- A request over the socket acts as the desktop user, identified by a
  stable user ID in the desktop settings. Builtin auth still applies to
  that user: when the user is disabled or deleted, requests fail and the
  window says so.
- The WebView talks to a reverse proxy that Dagu Desktop binds on
  `127.0.0.1` for its own lifetime. The proxy forwards each request,
  streaming responses included, to the socket. It accepts only requests
  that carry an `HttpOnly`, `SameSite=Strict` cookie, which it sets when
  the window opens a one-time URL, and only with its own `Host`. Another
  local user or a web page cannot use it, and the WebView never holds a
  Dagu token.
- When the server instance behind the socket changes, the proxy drops its
  state and reloads the window.
- An existing server outside Dagu Desktop opts in with
  `server.local_socket: true` in its config. Otherwise Dagu Desktop treats
  it as not verified and offers only Open in Browser.

### First start and the desktop user

- The supervisor runs the managed server with builtin auth, whatever the
  shared config selects; Settings notes the override when the config sets
  another mode. The TCP listener stays on `127.0.0.1` for outside browsers.
- In desktop mode the server serves the setup endpoint only over the local
  socket, so no other local user can race to create the first admin over
  TCP.
- When no user exists, Dagu Desktop calls setup over the socket with the OS
  user name and a random password. The call is idempotent: after a crash
  the next start finds the admin and continues. The new admin's ID becomes
  the desktop user. No bootstrap environment variable or password file is
  involved.
- The password goes to the OS keychain for outside browsers. Without a
  keychain it is discarded, and Settings offers "Set a browser sign-in
  password".
- When the profile already has users, the window asks once which admin the
  desktop acts as and checks that account's password over the socket. That
  user's ID becomes the desktop user.

### Profile and environment

- Dagu Desktop runs Dagu with the same profile as the CLI in the user's
  terminal. On the first start it reads every `DAGU_*` variable from the
  login shell, the same way Spec 109 reads `PATH`, and stores them in the
  desktop settings. The server resolves its folders from them exactly as
  the CLI does (`internal/cmn/config/path.go`, `loader.go`), including
  separate data, DAG and registry overrides.
- The welcome panel and Settings show the effective folders as the server
  reports them. Changing them in Settings updates the desktop settings and
  shows the `export` lines a terminal needs to match; Dagu Desktop offers
  to append them to the shell profile, and only with consent.
- `PATH`: on macOS and Linux the supervisor sets `DAGU_LOGIN_SHELL_PATH`
  to `always`, since the server's parent is the supervisor, not launchd or
  systemd (Spec 109). On Windows a logon task gets the user's environment
  from the registry, user `PATH` included, so terminal parity there covers
  what Windows itself provides; Spec 109 does not apply.
- Other variables: `DAGU_HOST=127.0.0.1`, `DAGU_DESKTOP=1`, and
  `DAGU_COORDINATOR_ENABLED=false` unless Settings turns the coordinator
  on.

### Port and discovery

- The server binds the saved port, else 8080, else a port the OS picks, and
  only then writes its registry entry, so the published address is always
  the one in use.
- New in the server: the web server registers itself in the service
  registry (`internal/serviceregistry`, next to `coordinator` and
  `scheduler`) with its URL, host name, process ID, effective data folder,
  and, in desktop mode, its socket path. The entry is discovery data only
  and holds no credential.
- Before registering its service, Dagu Desktop looks for a server of the
  selected profile:
  1. Registry entries whose data folder resolves to the profile's and whose
     host is this machine. Entries from other hosts on a shared folder are
     reported, never attached.
  2. Known services without an entry: the `installer.sh` LaunchAgent and
     unit (their `DAGU_HOME` and port come from the plist or
     `EnvironmentFile`), Homebrew's default profile, and the Windows
     service (its `DAGU_HOME` and port come from `dagu-service.xml`).
  3. The scheduler lock in `<data>/scheduler/locks`, reported with its
     holder.
- With several candidates for one profile, the app lists them and asks.
- The tray reports web readiness from the health endpoint and scheduler
  ownership from the scheduler's registry entry, separately, since
  `start-all` serves HTTP while its scheduler waits for the lock.

### Run binaries

Runs relaunch Dagu from `Paths.Executable`. Inside an app bundle that path
changes when the app updates, an AppImage unmounts its files when it exits,
and on Windows a running binary blocks the update.

Today `start-all` copies its binary to `<data>/run-binaries/` only when the
Windows service runs it (`internal/cmd/startall_service.go`,
`internal/launcher/service_windows.go`); elsewhere the copy is a no-op
(`internal/launcher/service_other.go`). Desktop mode turns it on for all
three OSes, with these changes to `internal/launcher/run_binary.go`:

- Copies are named by the SHA-256 of their content, not by size and
  modification time.
- Every `dagu` process that executes a copy holds a shared lock on
  `<copy>.lock` for its lifetime: `start-all`, each run, and each sub-run.
  A parent keeps its lock while it spawns children, so a copy in use is
  never unlocked.
- Cleanup removes a copy only when it can take the exclusive lock without
  waiting and the copy is not the current build. Copies made before this
  change carry no lock, and cleanup removes them only after 30 days. On
  Windows the refusal to delete a running file stays a second guard.
- When `DAGU_EXECUTABLE` is set explicitly, runs use that path and no copy
  is made, as today.

### Install ownership and upgrades

- Every folder that holds executables Dagu Desktop installs carries an
  `install-owner` marker: `desktop` for the app bundle, the per-user
  versions on Windows and Linux and the targets of the CLI links; `apt` or
  `dnf` for the package paths; `managed-copy` for `run-binaries`.
- `DetectInstallMethod` (`internal/upgrade/upgrade.go`) resolves links,
  reads the marker of the executable's folder first, and only then applies
  today's rules. `CanSelfUpgrade` refuses all of these owners with the
  matching instruction: "Update from Dagu Desktop", "Update with apt" or
  "Update with dnf", or "This is a copy for runs". `canUpgradeFromWeb`
  checks `CanSelfUpgrade` first, so the web upgrade follows.
- `UpdateBanner.tsx` shows the instruction. Inside the desktop window the
  banner is hidden and the app shows its own prompt.

### Update transaction

- The desktop settings record the desired state before any change.
- Windows and AppImage: services run from per-user versioned folders
  (`%LOCALAPPDATA%\Dagu Desktop\versions\<version>`,
  `~/.local/share/dagu-desktop/versions/<version>`), never from the install
  location, so the installer replaces files nothing holds open.
- macOS: the service runs from the bundle, which the Tauri updater replaces
  as a whole. Running processes keep the old files. For the fallback below,
  the app keeps the previous bundle's supervisor and `dagu`, signed as
  shipped, in `~/Library/Application Support/Dagu Desktop/versions`.
- Linux packages: the package replaces `/usr/lib/dagu-desktop`; see Linux
  packages and repositories.
- After the new app starts, it reconciles. When the desired state is
  running, it stops the old supervisor through IPC, points the service at
  the new version, starts it, and waits up to 60 seconds for web readiness
  and the scheduler state. On success it removes the oldest kept version.
  On failure it stops the new version and starts the previous one, which
  stays installed until a newer version has passed this check.
- An update interrupted at any step leaves a desired state and a version
  pointer. The app and the supervisor both reconcile at start and return to
  the last version that passed readiness.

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
- **Linux:** AppImage, `.deb` and `.rpm` for x86_64, built on Ubuntu 22.04;
  arm64 follows. The AppImage bundles WebKitGTK.

### Linux packages and repositories

- Supported: Ubuntu 22.04 and later, Debian 12 and later, Fedora 40 and
  later, RHEL 9 and later; all provide WebKitGTK 4.1.
- Paths: `/usr/lib/dagu-desktop/` for `dagu-desktop` and `dagu`,
  `/usr/bin/dagu-desktop`, and the user unit
  `/usr/lib/systemd/user/dagu-desktop.service`. No `/usr/bin/dagu`, so the
  package cannot collide with another `dagu` package.
- Dagu Desktop enables the unit for each user who runs it. On upgrade the
  package asks running user managers to restart the unit where it is
  active: `deb-systemd-invoke --user try-restart` on Debian and Ubuntu,
  `%systemd_user_postun_with_restart` on Fedora and RHEL. A unit the user
  disabled with Stop stays disabled. Users who are logged out pick up the
  new version at their next login.
- Removal stops the unit for logged-in users and keeps all data.
- The release publishes `dagu-desktop` to an apt and a yum repository,
  signed with a project GPG key, as static files on project hosting.
  Install docs show the one-time setup of the key and
  `/etc/apt/sources.list.d/dagu.list` or `/etc/yum.repos.d/dagu.repo`.
  Packages update with the system; Dagu Desktop only notes a newer
  release.
- AppImage: on first run Dagu Desktop copies the AppImage into its
  versioned folder and points the unit there, so moving or deleting the
  download does not break the service.

### macOS privacy grants

`dagu computer` steps run in `dagu` processes started from `run-binaries`,
whose path changes with each build. macOS should charge their
Accessibility and Screen Recording use to the responsible process, the
Dagu Desktop agent, but this RFC does not assume it. The signed alpha must
show which executable macOS names in the prompt, and that a grant survives
an update for a scheduled run. If it does not, computer steps run through a
stable, signed helper inside the bundle.

### Repository layout

```
desktop/
  src-tauri/        Rust app and supervisor, tauri.conf.json, capabilities,
                    icons, the launchd plist, systemd unit, autostart and
                    task templates
  splash/           static splash page (HTML, CSS, no build step)
```

Icons come from `assets/images/brand-mark.png` (512x512). The macOS menu
bar template icon comes from the logo in `ui/src/components/DaguMark.tsx`.
The project needs Cargo only. The `dagu-desktop` binary name avoids a clash
with `dagu` on case-insensitive file systems.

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
  final job writes `desktop/stable/latest.json`, or
  `desktop/preview/latest.json` for a prerelease, to project hosting only
  after every payload of the release is uploaded, then publishes the apt
  and yum repositories.
- `manual-release.yaml` gets the same jobs.

## Compatibility

- Release archives, `installer.sh`, Homebrew, npm, Docker and the Windows
  service installer do not change.
- `start-all` gains `--lifeline=stdin` and, in desktop mode or with
  `server.local_socket`, a socket listener. Without them it behaves as
  today.
- Run binaries change their naming and gain locks. Copies made by older
  versions keep working and are removed after 30 days.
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
- The supervisor sleeps on its child and its IPC socket. The app polls one
  health endpoint every 10 seconds while open and reads no run or DAG
  directories. WebView memory is held only while the window is open.
- The proxy adds one local hop per request.
- Run-binary copies cost one hash and copy per new build, and one file lock
  per run process.
- Sizes: the universal macOS binary is about twice a single-arch one; the
  AppImage adds WebKitGTK. Both are downloads, not runtime cost.

## Security

- The TCP listener stays on `127.0.0.1`, with builtin auth forced for the
  managed server.
- The window reaches the server only through the local socket. The OS
  limits the socket to the user, the app checks the folder before use, and
  the server checks the peer where the OS allows. No password or token
  crosses TCP for the window, and the WebView stores none.
- The proxy accepts only its own cookie and `Host`, so other local users
  and web pages cannot use it.
- Setup runs only over the socket in desktop mode.
- A server outside Dagu Desktop gets no desktop credential unless it opts
  in to the local transport.
- Updates are verified with a pinned minisign key, and Linux repositories
  with a GPG key. Losing either private key strands installed copies, so
  both are kept with an offline backup.
- macOS and Windows bundles are code signed; macOS bundles are notarized.
- The background service runs as the logged-in user, with that user's
  rights only.

## Rollout

1. Phase 0, core: the local socket transport with peer checks and
   `server.local_socket`, setup over the socket only in desktop mode, the
   web server registry entry, `--lifeline=stdin`, desktop-mode overrides
   for auth and signal handling, content-addressed run binaries with locks,
   and install ownership markers.
2. Phase 1: macOS internal alpha, then a public preview on macOS, Windows
   (x64 and arm64) and Linux (AppImage, `.deb`, `.rpm`, repositories), with
   the updater on from the first public build.
3. Phase 2: "Let Dagu Desktop run Dagu" migration, Linux arm64, native
   notifications for failed runs, and the `dagu` CLI in the Linux
   repositories.
4. General availability: the docs recommend Dagu Desktop for workstations
   and the existing installers for servers.

## Verification and acceptance criteria

- Go tests: the socket transport rejects another user's peer and an unsafe
  folder; setup over TCP is refused in desktop mode and is idempotent over
  the socket; desktop mode forces builtin auth and turns off signal
  propagation and drain; the lifeline stops `start-all` without signaling
  runs, also with propagation enabled in the config; run-binary locks keep
  a copy in use across a sub-DAG launched after a newer build arrived;
  install ownership for every marker and for linked and copied binaries;
  the registry entry carries the bound port.
- A `desktop.yaml` workflow, gated by `full-ci`, whose path filter also
  covers `internal/launcher/**`, `internal/upgrade/**`,
  `internal/service/frontend/**`, `internal/cmd/startall*`,
  `internal/serviceregistry/**`, `ui/**` and the packaging templates:
  `cargo fmt`, `clippy`, tests, and unsigned bundles on every target.
- Service tests on machines with a real service manager: a Linux VM or
  runner with a systemd user manager, a Windows runner with Task Scheduler,
  and the macOS alpha with a logged-in session for `SMAppService`. Each
  registers the service on a temporary profile, quits the app and checks
  that a scheduled DAG still runs, stops Dagu and checks that a run started
  before the stop finishes, and restarts the server and checks that the
  window reconnects without reusing state.
- Interruption cases: a first start killed after setup, and an update
  killed after stopping the old version, both recover on the next start;
  an update whose new version fails readiness returns to the previous one.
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
  local socket and the proxy avoid both.
- **Rewriting the service definition for each change.** The macOS plist is
  part of the signed bundle; a fixed entry point with a settings file keeps
  registrations stable everywhere.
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
