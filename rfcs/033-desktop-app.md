# RFC 033: Dagu Desktop

- **Status:** Proposed
- **Date:** 2026-12-01
- **Affected areas:** `desktop` (new Tauri project), `cmd` (`start-all`),
  `launcher` (run binaries), `upgrade` (install method), `serviceregistry`,
  `service/frontend` (update banner), `.github/workflows` (release, CI,
  package repositories), and `docs`

## Summary

Ship Dagu Desktop, one signed app for macOS, Windows and Linux. It installs
the released `dagu` binary as a per-user background service that starts at
login and keeps scheduling whether the app is open or not. The app is the
control surface: a menu bar or tray icon, a window that shows the web UI,
start and stop, and updates. A user installs it like any other app and is
working in the UI within seconds: no terminal, no service setup, no
`/setup` page.

Quitting Dagu Desktop closes the window and the tray icon only. Schedules
keep firing, and runs keep running, until the user stops Dagu on purpose.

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
  steps miss tools from Homebrew, nvm or `~/.local/bin`. PR #4421 fixes that
  for services, but a user still cannot tell why a step failed.
- Nothing on the desktop shows whether Dagu is running, on which port, or
  where its data lives.
- The first visit to the UI asks for an admin account, a step a single user
  on their own laptop does not need.
- `dagu computer` steps need macOS Accessibility and Screen Recording. Today
  the user grants them to Terminal or to a bare `dagu` binary whose identity
  changes with each unsigned build.

## Goals

- One download per OS that installs without admin rights and opens to a
  working UI.
- Dagu runs in the background from login to logout, whether the app is open
  or not, and the OS restarts it when it exits unexpectedly.
- The menu bar or tray shows Dagu's state and lets the user open, stop and
  start it.
- Steps see the same commands as the user's terminal.
- Runs in progress survive stopping Dagu, crashes, and app updates.
- The app, the `dagu` CLI, editors and MCP agents share one data folder.
- The app updates itself and the Dagu it runs. Linux packages update
  through apt and dnf.
- Signed on macOS (Developer ID, notarized) and Windows (Artifact Signing);
  signed package repositories on Linux.
- x86_64 and arm64 on macOS and Windows.

## Non-goals

- Mac App Store, Microsoft Store, Flatpak or Snap. Their sandboxes block
  running arbitrary commands, which is what Dagu does.
- Running Dagu while nobody is logged in on macOS and Windows. That stays
  with the existing service installers: `installer.sh` and Homebrew services
  as root, and the Windows service installer.
- Managing remote Dagu servers or several local profiles from the app.
- More than one Dagu Desktop per user.
- Replacing the Windows service installer, Docker images or the Helm chart.
- A UI built for the app. The window shows the existing web UI.

## User experience

### First launch

1. The user opens `Dagu-Desktop.dmg` and drags Dagu Desktop to
   Applications, runs `Dagu-Desktop-setup.exe`, or installs the AppImage or
   the `dagu-desktop` package from the apt or yum repository.
2. Dagu Desktop registers the background service and starts it. On macOS
   the system shows its usual notice that Dagu Desktop added a background
   item.
3. A window shows a splash page while Dagu starts. Within about three
   seconds it shows the workflows page, signed in.
4. A short welcome panel says that Dagu keeps running in the background
   after the window closes, names the data folder, and, when no `dagu` is on
   the login shell `PATH`, offers "Install the command line tool".

### Everyday use

- The menu bar or tray icon shows the state: running, starting, stopped, or
  run by another Dagu. Its menu has Open Dagu, the URL, Stop Dagu or Start
  Dagu, Open Data Folder, Show Logs, Check for Updates, Settings and Quit
  Dagu Desktop.
- Closing the window hides it. Quit Dagu Desktop removes the tray icon;
  Dagu keeps running and scheduling. The menu item says so: "Quit Dagu
  Desktop (Dagu keeps running)".
- Stop Dagu stops scheduling until the user starts it again. It asks for
  confirmation: "Scheduled workflows will not run while Dagu is stopped.
  Runs in progress keep running." Dagu stays stopped across logins until
  Start Dagu.
- Dagu Desktop itself also starts at login by default, hidden in the tray,
  so the state stays visible. Settings can turn that off without affecting
  the background service.
- Links that leave the local server open in the default browser.

### Existing Dagu install

When another Dagu already serves the same data folder, such as the
`installer.sh` LaunchAgent, a Homebrew service, a systemd unit, the Windows
service or a `dagu start-all` in a terminal, Dagu Desktop does not register
its own service. It opens the running server's UI, and the tray reads "Run
by launchd" (or Homebrew, systemd, the Windows service, another process).
The app never starts, stops or updates that server. When that server can
prove itself through the desktop sign-in handoff, the window signs in on
its own; otherwise the window shows the server's sign-in page.

A later phase adds "Let Dagu Desktop run Dagu", which turns off the other
service, registers Dagu Desktop's, and keeps the data folder.

### Command line tool

- macOS: "Install Command Line Tool..." creates `/usr/local/bin/dagu` as a
  link to the bundled binary, after the system admin prompt.
- Windows: the installer offers "Add dagu to PATH" for the current user.
- Linux: the package installs `dagu` on the `PATH`; the AppImage offers the
  same link as macOS, in `~/.local/bin`.
- The app never replaces a `dagu` installed by Homebrew, `installer.sh` or
  the Windows installer. When one exists, the welcome panel shows both
  versions.

### Updates

- The app checks for updates daily and downloads them in the background.
- Installing an update replaces the app and, when Dagu was running,
  restarts the background service on the new version. Scheduling pauses
  for a few seconds; runs in progress keep running. A stopped Dagu stays
  stopped. The tray offers "Restart to Update", and the app
  installs a downloaded update at the next start of Dagu Desktop.
- The web UI update banner inside the app is replaced by that prompt. In an
  outside browser it reads "Update from Dagu Desktop".
- `dagu upgrade` on the bundled binary exits with the same message.
- Linux packages from the repository update with `apt upgrade` or
  `dnf upgrade`.

### Uninstall

- Windows: the uninstaller stops Dagu, removes the logon task and keeps the
  data folder.
- Linux: removing the package disables and stops the user unit and keeps
  the data folder.
- macOS: Settings has "Remove Background Service", which stops Dagu and
  unregisters it before the user deletes the app. A Dagu Desktop deleted
  without it leaves an entry that fails to start, which System Settings
  lists under Login Items and can remove.

### Failures

| Failure | What the user sees |
| --- | --- |
| Port taken | Dagu Desktop picks the next free port and remembers it. |
| Dagu exits repeatedly | The service manager restarts it with backoff. The tray shows "Dagu keeps stopping" with Show Logs. |
| No health response in 30 s | The splash page shows the last log lines, Retry and Show Logs. |
| Background items not allowed (macOS) | The tray shows "Allow Dagu Desktop in Login Items" with a button that opens System Settings. |
| Data folder used by another Dagu | Dagu Desktop opens that server, or shows which process holds the scheduler lock when no server answers. |
| Keychain unavailable | The window still signs in through the desktop handoff. Signing in from an outside browser needs a password set in Settings. |
| Update signature invalid | The update is discarded and the tray says so; the current version keeps running. |
| Login shell PATH unreadable | Steps run with the fallback directories of Spec 109 (PR #4421); Show Logs has the warning. |

## Design

### Overview

```
OS service manager (per user, at login)
 |  launchd agent (macOS) | systemd user unit (Linux) |
 |  logon task -> dagu-desktop --background (Windows, Linux without systemd)
 |
 +-- dagu start-all --host 127.0.0.1 --port <p>
      |  web UI + scheduler (+ coordinator, off by default)
      |
      +-- dagu start ... (one per run, own process group)
           executes <data>/run-binaries/dagu-<build>

Dagu Desktop (Tauri, Rust; tray, window, updater)
 |  talks to Dagu over http://127.0.0.1:<p> only
 |  registers, starts and stops the service through the OS
```

The window loads a bundled splash page, then `http://127.0.0.1:<p>/` once
`GET /api/v1/health` answers. The health endpoint needs no sign-in. Dagu
Desktop never runs Dagu as its own child, so closing or crashing the app
leaves scheduling alone.

### Background service per OS

| OS | Mechanism | Runs | Restart on exit | Stop |
| --- | --- | --- | --- | --- |
| macOS 13+ | `SMAppService.agent` with a launchd plist inside the bundle (`Contents/Library/LaunchAgents/sh.dagu.desktop.agent.plist`) | `Contents/MacOS/dagu start-all` (`BundleProgram`) | `KeepAlive` | `launchctl` stop or unregister, which sends SIGTERM |
| Linux with systemd | user unit `~/.config/systemd/user/dagu-desktop.service`, `KillMode=process` | `/usr/bin/dagu` from the package, or a copy for the AppImage | `Restart=on-failure` | `systemctl --user stop`, which sends SIGTERM |
| Windows | Task Scheduler logon task for the current user (no admin) | `dagu-desktop.exe --background`, which runs a copy of `dagu.exe start-all` with no window | the background supervisor, with backoff | ending the task closes the lifeline |
| Linux without systemd | XDG autostart entry | `dagu-desktop --background` | the background supervisor | stopping the supervisor closes the lifeline |

Notes:

- On macOS the agent lists `sh.dagu.desktop` in `AssociatedBundleIdentifiers`,
  so System Settings shows it as Dagu Desktop and privacy grants for
  `dagu computer` steps attach to the signed app.
- The AppImage unmounts when it exits and the Windows install folder is
  replaced on update, so on those two the service runs a copy of `dagu` in a
  per-user folder (`~/.local/share/dagu-desktop/bin`,
  `%LOCALAPPDATA%\Dagu Desktop\bin`). Dagu Desktop refreshes the copy on
  each update.
- "Stop Dagu" also turns off the start at login (unregister on macOS,
  `disable` on Linux, disabling the task on Windows), so a stopped Dagu
  stays stopped until Start Dagu.

### Lifeline for the background supervisor

Windows offers no signal a process without a console can send to `dagu`, so
the background supervisor holds a pipe to `dagu`'s standard input. New in
`start-all`: with `--lifeline=stdin`, the server shuts down gracefully, as
on SIGTERM, when its standard input closes. Ending the supervisor, by Stop
Dagu or at logout, closes the pipe. The supervisor waits up to 30 seconds,
the `start-all` shutdown budget, before it kills `dagu`.

### Environment of the server

| Variable | Value | Reason |
| --- | --- | --- |
| `DAGU_HOST` | `127.0.0.1` | Local only. Exposing Dagu to the network is an explicit setting that requires builtin auth. |
| `DAGU_PORT` | chosen port | 8080 when free, else the first free port from 8090; saved and reused. |
| `DAGU_COORDINATOR_ENABLED` | `false` | No distributed workers on a workstation by default, and no fight over port 50055. A setting turns it on. |
| `DAGU_DESKTOP` | `1` | Marks the install method. |
| `DAGU_LOGIN_SHELL_PATH` | `always` | launchd and systemd already trigger `auto` (Spec 109, PR #4421); the Windows supervisor and XDG autostart do not, so the value is set everywhere. |
| `DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME`, `..._PASSWORD_FILE` | first start only | Silent sign-in, below. |

The service definition gets `DAGU_HOME` only when the login shell sets it
or the user picks a folder in Settings (see Data folder); otherwise the
server resolves its folders as the CLI does. The values live in the service
definition (plist, unit or task), so Dagu runs the same way whether the app
is open or not.

### Data folder

The server resolves its folders as the CLI does: `DAGU_HOME`, else a legacy
`~/.dagu`, else the XDG layout (`internal/cmn/config/path.go`). So the
service and a `dagu` typed in a terminal see the same DAGs and runs.

A GUI app does not see variables that shell startup files set. On the first
start, Dagu Desktop reads `DAGU_HOME` from the login shell, the same way
Spec 109 reads `PATH`, and writes it into the service definition when it
is set. The welcome panel shows the folder in use, and Settings can pick
another one, which rewrites the service definition.

The Windows service installer keeps `%ProgramData%\Dagu`. Dagu Desktop
finds that server by its service, not by its folder.

### Finding another Dagu

Before it registers its service, Dagu Desktop checks, in order:

1. A service it knows: LaunchAgent `local.dagu.server`, Homebrew
   `homebrew.mxcl.dagu`, systemd `dagu.service` (user and system), and the
   Windows service `Dagu` (WinSW).
2. The scheduler lock in `<data>/scheduler/locks`, held by a live process.
3. A web server entry in the service registry of the data folder.

New in the server: the web server registers itself in the file service
registry (`internal/serviceregistry`, next to `coordinator` and
`scheduler`) with its URL and a per-start secret (see Sign-in), in a file
readable only by the user. Dagu Desktop reads the URL from there instead of
guessing a port, including after a restart picked a new port. The entry
also helps `dagu status` and MCP clients find the UI.

### Sign-in

Builtin auth stays on, so other users of the machine cannot use an open
local API, and roles and the audit log keep working.

Dagu Desktop never sends a password to the server, because a process of
another local user could hold the port and answer health checks. Instead,
the server and the app prove to each other that they can read the user's
data folder:

- Each start of the server writes a random 256-bit secret into its service
  registry entry, a file readable only by the user. Another local user can
  bind a port but cannot read that file.
- New endpoint `POST /api/v1/auth/desktop`, served only to loopback
  clients by any server that wrote a secret `k` into its registry entry. A
  setting turns it off. One handshake runs as follows:
  1. The app sends a random client nonce `cn`.
  2. The server picks a random server nonce `sn`, keeps it for one use and
     at most 30 seconds, and returns `sn` with
     `HMAC(k, "dagu-desktop/server" || cn || sn)`.
  3. The app checks that proof, then sends `cn`, `sn` and
     `HMAC(k, "dagu-desktop/client" || cn || sn)`.
  4. The server checks the client proof against the stored `sn`, discards
     `sn`, and returns a session token for the desktop user.

  The two proofs carry different labels and both cover the whole
  handshake, so a proof taken from one role or one handshake cannot be
  replayed as another.
- Dagu Desktop loads the UI only after the server's proof checks out, and
  hands the token to the window before the UI loads. When the UI later
  navigates to `/login`, it signs in again the same way.
- A server that cannot prove itself, such as an older version without the
  endpoint, or a system service whose registry entry belongs to another
  account, gets no stored credential. The window shows that server's own
  sign-in page, as a browser would, and the tray marks the server as not
  verified.
- First start: Dagu Desktop starts the service once with
  `DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME` set to the OS user and
  `..._PASSWORD_FILE` pointing at a random password in a file readable only
  by the user. The server creates that admin only while no user exists, and
  it becomes the desktop user. Dagu Desktop keeps the password in the OS
  keychain (Keychain, Credential Manager, Secret Service) for signing in
  from an outside browser, then removes the bootstrap values from the
  service definition and deletes the file.
- When the keychain is unavailable, the password is discarded. The app
  still signs in through the handoff, and Settings offers "Set a browser
  sign-in password" when the user wants one.
- When the data folder already has users, the window shows the normal
  sign-in page once. The user who signs in becomes the desktop user, and
  the handoff signs in as that user from then on.

The handoff grants nothing beyond what the data folder already gives: a
process that can read it can run the `dagu` CLI against the same data.

### Run binaries

Runs relaunch Dagu from `Paths.Executable`. Inside an app bundle that path
changes when the app updates, an AppImage unmounts its files when it exits,
and on Windows a running binary blocks the update.

`start-all` already copies its binary to `<data>/run-binaries/` and runs
from the copy when the Windows service runs it
(`internal/cmd/startall_service.go`, `internal/launcher/run_binary.go`).
This RFC turns that copy on whenever `DAGU_DESKTOP=1`, on all three OSes.

One change is needed for Unix: `removeOtherRunBinaries` relies on Windows
refusing to delete a running file. On Unix the delete succeeds, and a run
that later starts a sub-DAG from the deleted copy fails, even after several
updates. On every OS the cleanup must keep each copy that a live run still
uses, for example by recording the copy in the run's process entry under
`<data>/proc`. A limit on the number of builds kept may only be added on
top of that rule.

### Install method and upgrades

- New `InstallMethodDesktop` (`"desktop"`) in `internal/upgrade/upgrade.go`.
  It is detected when `DAGU_DESKTOP=1` is set, or when the resolved binary
  sits next to a `dagu-desktop` executable, so a `dagu` typed through the
  CLI link is detected too.
- `CanSelfUpgrade` returns false with "Installed with Dagu Desktop. Update
  from the app." That blocks `dagu upgrade` and, since `canUpgradeFromWeb`
  checks `CanSelfUpgrade` before it looks for a service, the web upgrade
  too.
- `UpdateBanner.tsx` gets a `desktop` branch next to the `container` one.
  Inside the app window the banner is hidden; the app shows its own prompt.

### WebView policy

- The remote origin (the local server) gets no Tauri capabilities. Only the
  bundled splash page may call the app, and only `retry` and `open_logs`.
- Navigation is limited to the server origin. Other URLs, `target=_blank`
  links and downloads go to the default browser or the Downloads folder.
- DevTools are off in release builds.

### Packaging

- **macOS:** `Dagu Desktop.app` with bundle ID `sh.dagu.desktop`, in a
  universal DMG. The bundled `dagu` is a universal binary made with `lipo`
  from the two darwin archives. The app, `dagu` and the DMG are signed with
  the Developer ID certificate, with the hardened runtime, notarized and
  stapled. macOS 13 or later, for `SMAppService`. Entitlements and
  `Info.plist` usage strings cover Apple Events, Accessibility and Screen
  Recording. The Dock icon shows only while the window is open.
- **Windows:** NSIS installers for x64 and arm64, per user (`currentUser`),
  no admin rights, with the WebView2 bootstrapper. Tauri's MSI is per
  machine and needs admin, so it is not used. The Inno Setup installer
  stays as the "Windows service" install for machines that run Dagu without
  a logged-in user. The two install side by side; Dagu Desktop attaches to
  the service when it finds it. The app, `dagu.exe` and the installers are
  signed with Azure Artifact Signing through jsign, as the Inno installer is
  today.
- **Linux:** AppImage, `.deb` and `.rpm` for x86_64, built on Ubuntu 22.04;
  arm64 follows. The packages depend on `libwebkit2gtk-4.1-0` (or the
  distribution's name for it); the AppImage bundles it.

### Linux package repositories

- The release job publishes `dagu-desktop` to an apt repository and a yum
  repository, signed with a project GPG key, as static files on project
  hosting. The same repositories can later carry the `dagu` CLI.
- Install docs show the one-time setup: add the key and the source list
  (`/etc/apt/sources.list.d/dagu.list`) or the repo file
  (`/etc/yum.repos.d/dagu.repo`), then `apt install dagu-desktop` or
  `dnf install dagu-desktop`.
- Packages from the repositories update with the system; Dagu Desktop does
  not offer its own update for them and only notes a newer release.
- New secrets: the repository GPG private key and its passphrase.

### Update mechanism

- The app version is the Dagu tag. The bundled `dagu` changes only with the
  app.
- The Tauri updater verifies each update with a minisign key whose public
  half is pinned in the app. It covers the macOS app, the Windows NSIS
  installs and the AppImage.
- After installing an update, Dagu Desktop refreshes the service's copy of
  `dagu` where there is one. It restarts the service only if Dagu was
  running before the update; a stopped Dagu stays stopped.
- The release publishes `latest.json` last, after every bundle, at a stable
  URL (`releases/latest/download/latest.json`).

### Repository layout

```
desktop/
  src-tauri/        Rust app, tauri.conf.json, capabilities, icons,
                    launchd plist, systemd unit and autostart templates
  splash/           static splash page (HTML, CSS, no build step)
```

Icons come from `assets/images/brand-mark.png` (512x512). The macOS menu
bar template icon comes from the logo in `ui/src/components/DaguMark.tsx`.
The project needs Cargo only; it does not reuse `ui/` or add a Node build.
The `dagu-desktop` binary name avoids a clash with `dagu` on
case-insensitive file systems.

### Build and release

- A new `desktop` job in `.github/workflows/release.yaml` runs after
  `goreleaser`, as `windows-installer` does, on `macos-14`,
  `windows-latest`, `windows-11-arm` and `ubuntu-22.04`. Each downloads the
  released archives of its OS and architecture, so the app wraps the exact
  published binaries.
- The `MACOS_*` secrets of the `release` environment map to Tauri's
  `APPLE_*` variables. Windows reuses `.github/actions/artifact-signing`
  through a Tauri `signCommand`. New secrets: `TAURI_SIGNING_PRIVATE_KEY`,
  `TAURI_SIGNING_PRIVATE_KEY_PASSWORD`, and the repository GPG key.
- Bundles get stable names (`Dagu-Desktop.dmg`,
  `Dagu-Desktop-setup-x64.exe`, `Dagu-Desktop-setup-arm64.exe`,
  `Dagu-Desktop-x86_64.AppImage`) with the `.uploading` and `.previous`
  swap of the Windows installer job, plus versioned copies for the updater.
- A final job writes `latest.json` and publishes the apt and yum
  repositories once every bundle is uploaded.
- `manual-release.yaml` gets the same jobs, so a manual release ships Dagu
  Desktop too.

## Compatibility

- Release archives, `installer.sh`, Homebrew, npm, Docker and the Windows
  service installer do not change.
- The UI and API see a new install method value, `desktop`.
- `start-all` gains `--lifeline=stdin`; without the flag it behaves as
  today.
- Dagu Desktop and a separately installed CLI may share a data folder while
  their versions differ, as two CLI versions can today.
- Removing Dagu Desktop keeps the data folder.

## Performance

- The window appears in under one second; the UI is ready in under three
  seconds on a cold start.
- The background service is `dagu start-all` as it runs today; Dagu Desktop
  adds no work to it.
- While open, the app polls one health endpoint every 10 seconds. It reads
  no run or DAG directories. The tray process idles at near zero CPU;
  WebView memory is held only while the window is open.
- The Windows supervisor and the XDG autostart supervisor sleep on the
  child process and wake only when it exits.
- Sizes: the universal macOS binary is about twice a single-arch one; the
  AppImage adds WebKitGTK. Both are downloads, not runtime cost.
- The run-binary copy adds one file copy per server start and one copy per
  build kept in `<data>/run-binaries/`.

## Security

- The server listens on `127.0.0.1` only, with builtin auth on.
- Dagu Desktop sends no password to the server. It signs in through a
  mutual proof of a per-start secret that only the user can read, and
  trusts a server only after the server's proof checks out.
- The admin password, kept in the OS keychain, is only for an outside
  browser; the initial password file and the bootstrap values exist only
  for the first start.
- The web content has no access to Tauri APIs; navigation is pinned to the
  local origin.
- Updates are verified with a pinned minisign key, and Linux repositories
  with a GPG key. Losing either private key strands installed copies, so
  both are kept with an offline backup.
- macOS and Windows bundles are code signed; macOS bundles are notarized.
- The background service runs as the logged-in user, with that user's
  rights only.

## Rollout

1. Phase 0, core: `InstallMethodDesktop`, run-binary copies on all OSes
   with cleanup that keeps copies in use, `--lifeline=stdin`, the web
   server registry entry with its per-start secret, the desktop sign-in
   handoff, and PR #4421 (login shell PATH).
2. Phase 1: macOS internal alpha, then a public preview on macOS, Windows
   (x64 and arm64) and Linux (AppImage, `.deb`, `.rpm`, repositories), with
   the updater on from the first public build.
3. Phase 2: "Let Dagu Desktop run Dagu" migration, Linux arm64, native
   notifications for failed runs, and the `dagu` CLI in the Linux
   repositories.
4. General availability: the docs recommend Dagu Desktop for workstations
   and the existing installers for servers.

## Verification and acceptance criteria

- Go tests for install method detection (environment variable and CLI
  link), the desktop run-binary copy, cleanup that keeps a copy in use,
  the lifeline, the registry entry and its file permissions, and the
  handoff: a wrong proof, a server proof replayed as a client proof, and a
  reused or expired server nonce are rejected, and non-loopback clients are
  refused.
- A `desktop.yaml` workflow, filtered to `desktop/**` and gated by
  `full-ci`: `cargo fmt`, `clippy`, tests, unsigned bundles on every
  target, and a `--smoke` launch (under xvfb on Linux) that registers the
  service on a temporary data folder, waits for health, quits Dagu
  Desktop, checks that a scheduled DAG still runs, then stops Dagu and
  checks that a run started before the stop finishes.
- Before each public release, a manual check on each OS: install, first
  sign-in, scheduling after Quit and after logout and login, attach to an
  existing service, runs survive Stop and update, `spctl` accepts the DMG,
  `apt` and `dnf` install and upgrade, and `dagu computer` grants survive
  an update.

## Alternatives

- **The app runs Dagu as its own child process.** Simpler to build, but
  scheduling would stop whenever the user quits the app, which defeats a
  scheduler.
- **Install the machine-wide Windows service from Dagu Desktop.** Runs
  without a logged-in user, but needs admin rights on every install and
  update. That case stays with the Inno installer.
- **No-login local mode** (`auth.mode: none` on `127.0.0.1`). Simpler, but
  any local user or process could drive Dagu, and roles and the audit log
  lose their meaning.
- **Per-machine MSI**, or **merging Dagu Desktop into the Inno installer**.
  Both need admin rights and mix the workstation and server cases.
- **Wails v3 (Go).** Keeps one language, but it was not clearly stable at
  the time of writing, and packaging, signing and updates would be built by
  hand.
- **Electron.** Mature, but adds over 150 MB and a browser engine per app,
  against Dagu's small-host goal.
- **Serving the UI as Tauri assets** through a custom protocol. It would
  need a proxy for the API and server-sent events, and would split the UI
  build.

## Open questions

- Where the apt and yum repositories are hosted (GitHub Pages or object
  storage) and their domain.
- Whether Linux offers "Keep Dagu running after logout" through
  `loginctl enable-linger`, since systemd user units allow it without root
  on most distributions.
