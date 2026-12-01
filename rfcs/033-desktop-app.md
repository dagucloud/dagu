# RFC 033: Dagu Desktop App

- **Status:** Proposed
- **Date:** 2026-12-01
- **Affected areas:** `desktop` (new Tauri project), `cmd` (`start-all`),
  `launcher` (run binaries), `upgrade` (install method), `serviceregistry`,
  `service/frontend` (update banner), `.github/workflows` (release, CI),
  and `docs`

## Summary

Ship one signed desktop app for macOS, Windows and Linux. The app bundles
the released `dagu` binary, runs `dagu start-all` as its child process,
shows the web UI in its own window and puts Dagu in the menu bar or the
system tray. A user installs it like any other app and is working in the
UI within seconds: no terminal, no service setup, no `/setup` page. Runs in
progress keep running when the app quits or updates itself.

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
- Dagu runs in the background while the user is logged in, visible in the
  menu bar or tray, and starts at login by default.
- Steps see the same commands as the user's terminal.
- Runs in progress survive Quit, crashes of the app, and app updates.
- The app, the `dagu` CLI, editors and MCP agents share one data folder.
- The app updates itself, and the bundled `dagu` updates with it.
- Signed on macOS (Developer ID, notarized) and Windows (Artifact Signing).

## Non-goals

- Mac App Store, Microsoft Store, Flatpak or Snap. Their sandboxes block
  running arbitrary commands, which is what Dagu does.
- Running Dagu while nobody is logged in. That stays with the existing
  service installers: `installer.sh`, Homebrew services and the Windows
  service installer.
- Managing remote Dagu servers or several local profiles from the app.
- More than one app instance per user.
- Replacing the Windows service installer, Docker images or the Helm chart.
- A UI built for the app. The window shows the existing web UI.

## User experience

### First launch

1. The user opens `Dagu.dmg` and drags Dagu to Applications, runs
   `Dagu-setup.exe`, or opens `Dagu.AppImage` or installs `dagu-desktop.deb`.
2. Dagu opens a window with a splash page while the server starts. Within
   about three seconds the window shows the workflows page, signed in.
3. A short welcome panel names the data folder, offers "Start Dagu when I
   log in" (on) and, when no `dagu` is on the login shell `PATH`, "Install
   the command line tool".

### Everyday use

- The menu bar or tray icon shows the state: running, starting, stopped,
  or attached to another Dagu. Its menu has Open Dagu, the URL, Pause or
  Start, Open Data Folder, Show Logs, Check for Updates and Quit.
- Closing the window hides it; Dagu keeps running in the tray. The first
  time, a notice says so.
- Quit stops the server. When runs are active, a dialog says "Schedules
  pause until Dagu starts again. 2 runs keep running." and offers Quit or
  Cancel.
- Links that leave the local server open in the default browser.

### Existing Dagu install

When another Dagu already serves the same data folder, such as the
`installer.sh` LaunchAgent, a Homebrew service, a systemd unit, the Windows
service or a `dagu start-all` in a terminal, the app does not start a second
server. It opens the running server's UI, and the tray reads "Managed by
launchd" (or Homebrew, systemd, the Windows service, another process). The
app never starts, stops or updates that server.

A later phase adds "Let the app run Dagu", which turns off the service and
keeps the data folder.

### Command line tool

- macOS: "Install Command Line Tool..." creates `/usr/local/bin/dagu` as a
  link to the bundled binary, after the system admin prompt.
- Windows: the installer offers "Add dagu to PATH" for the current user.
- Linux: the `.deb` installs `dagu` on the `PATH`; the AppImage offers the
  same link as macOS, in `~/.local/bin`.
- The app never replaces a `dagu` installed by Homebrew, `installer.sh` or
  the Windows installer. When one exists, the welcome panel shows both
  versions.

### Updates

- The app checks for updates daily and downloads them in the background.
- The tray then offers "Restart to Update". The app restarts on its own
  only at the next Quit, never while runs are active.
- The web UI update banner inside the app is replaced by that prompt. In
  an outside browser it reads "Update from the Dagu app".
- `dagu upgrade` on the bundled binary exits with the same message.

### Failures

| Failure | What the user sees |
| --- | --- |
| Port taken | The app picks the next free port and remembers it. |
| Server exits | The app restarts it with backoff. After three failures in a minute the tray shows "Dagu stopped" with Show Logs and Retry. |
| No health response in 30 s | The splash page shows the last log lines, Retry and Show Logs. |
| Data folder used by another Dagu | The app attaches to it, or shows which process holds the scheduler lock when no server answers. |
| Keychain unavailable | The app falls back to the sign-in page of the UI. |
| Update signature invalid | The update is discarded and the tray says so; the current version keeps running. |
| Login shell PATH unreadable | Steps run with the fallback directories of Spec 109 (PR #4421); Show Logs has the warning. |

## Design

### Overview

```
dagu-desktop (Tauri, Rust)               one per user, single instance
 |  tray / menu bar, window, updater, autostart
 |
 +-- dagu start-all --host 127.0.0.1 --port <p>     sidecar, child process
      |  web UI + scheduler (+ coordinator, off by default)
      |  stdin = lifeline pipe from the app
      |
      +-- dagu start ... (one per run, own process group)
           executes <data>/run-binaries/dagu-<build>
```

The window loads a bundled splash page, then `http://127.0.0.1:<p>/` once
`GET /api/v1/health` answers. The health endpoint needs no sign-in.

### Supervision and lifeline

- The app starts `dagu start-all` with the environment below, polls health
  every 10 seconds, and restarts the server with exponential backoff when it
  exits.
- New in `start-all`: with `--lifeline=stdin`, the server shuts down
  gracefully when its standard input closes. The app holds the write end.
  This stops the server when the app crashes, and it replaces signals,
  which a GUI process on Windows cannot send to a console child.
- Quit closes the lifeline and waits up to 30 seconds, the `start-all`
  shutdown budget, before it kills the server.
- Runs are separate processes in their own process group and are not
  signaled by default, so they outlive the server and the app.

### Environment of the server

| Variable | Value | Reason |
| --- | --- | --- |
| `DAGU_HOST` | `127.0.0.1` | Local only. Exposing Dagu to the network is an explicit setting that requires builtin auth. |
| `DAGU_PORT` | chosen port | 8080 when free, else the first free port from 8090; saved and reused. |
| `DAGU_COORDINATOR_ENABLED` | `false` | No distributed workers on a workstation by default, and no fight over port 50055. A setting turns it on. |
| `DAGU_LOGIN_SHELL_PATH` | `always` | `auto` checks for launchd or systemd as the parent (Spec 109, PR #4421), and the parent here is the app. |
| `DAGU_DESKTOP` | `1` | Marks the install method. |
| `DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME`, `..._PASSWORD_FILE` | first run only | Silent sign-in, below. |

The app sets no `DAGU_HOME`.

### Data folder

The server resolves its folders as the CLI does: `DAGU_HOME`, else a legacy
`~/.dagu`, else the XDG layout (`internal/cmn/config/path.go`). So the app
and a `dagu` typed in a terminal see the same DAGs and runs. A GUI app does
not read `DAGU_HOME` from shell startup files, so the welcome panel shows
the resolved folder, and Settings can pick another one.

The Windows service keeps `%ProgramData%\Dagu`. The app finds that server
by its service, not by its folder.

### Finding another Dagu

Before it starts the server, the app checks, in order:

1. A service it knows: LaunchAgent `local.dagu.server`, Homebrew
   `homebrew.mxcl.dagu`, systemd `dagu.service` (user and system), and the
   Windows service `Dagu` (WinSW).
2. The scheduler lock in `<data>/scheduler/locks`, held by a live process.
3. A web server entry in the service registry of the data folder.

New in the server: the web server registers itself in the file service
registry (`internal/serviceregistry`, next to `coordinator` and
`scheduler`) with its URL. The app reads the URL from there instead of
guessing a port. The entry also helps `dagu status` and MCP clients find
the UI.

### Sign-in

Builtin auth stays on, so other users of the machine cannot use an open
local API, and roles and the audit log keep working.

- First run: the app generates a random password, stores it in the OS
  keychain (Keychain, Credential Manager, Secret Service), and starts the
  server with `DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME` set to the OS user
  and `..._PASSWORD_FILE` pointing at a file readable only by the user,
  deleted after start. The server creates the admin only while no user
  exists.
- Every launch: the app calls the login API with the stored password and
  hands the token to the window before the UI loads. When the UI later
  navigates to `/login`, the app signs in again silently.
- When the data folder already has users, the app shows the normal sign-in
  page once and offers to remember the password in the keychain.

### Run binaries

Runs relaunch Dagu from `Paths.Executable`. Inside an app bundle that path
disappears or changes when the app updates, and an AppImage unmounts its
files when it exits. On Windows a running binary also blocks the update.

`start-all` already copies its binary to `<data>/run-binaries/` and runs
from the copy when the Windows service runs it
(`internal/cmd/startall_service.go`, `internal/launcher/run_binary.go`).
This RFC turns that copy on for every desktop launch on all three OSes.

One change is needed for Unix: `removeOtherRunBinaries` relies on Windows
refusing to delete a running file. On Unix the delete succeeds, and a run
that later starts a sub-DAG from the deleted copy fails. On Unix the
cleanup must keep a copy while any process from it is alive, or keep the
last few builds.

### Install method and upgrades

- New `InstallMethodDesktop` (`"desktop"`) in `internal/upgrade/upgrade.go`.
  It is detected when `DAGU_DESKTOP=1` is set, or when the resolved binary
  sits next to a `dagu-desktop` executable, so a `dagu` typed through the
  CLI link is detected too.
- `CanSelfUpgrade` returns false with "Installed with the Dagu desktop app.
  Update from the app." That blocks `dagu upgrade` and, since
  `canUpgradeFromWeb` checks `CanSelfUpgrade` before it looks for a service,
  the web upgrade too.
- `UpdateBanner.tsx` gets a `desktop` branch next to the `container` one.
  Inside the app window the banner is hidden; the app shows its own prompt.

### WebView policy

- The remote origin (the local server) gets no Tauri capabilities. Only the
  bundled splash page may call the app, and only `retry` and `open_logs`.
- Navigation is limited to the server origin. Other URLs, `target=_blank`
  links and downloads go to the default browser or the Downloads folder.
- DevTools are off in release builds.

### macOS specifics

- The bundled `dagu` is a universal binary made with `lipo` from the two
  darwin archives.
- The app, the sidecar and the DMG are signed with the Developer ID
  certificate, with the hardened runtime, notarized and stapled.
  `LSMinimumSystemVersion` matches the minimum macOS of the Go toolchain in
  `go.mod`.
- Entitlements and `Info.plist` usage strings cover Apple Events,
  Accessibility and Screen Recording, so `dagu computer` prompts name Dagu
  and the grants survive updates.
- The Dock icon shows only while the window is open.

### Windows specifics

- NSIS installer, per user (`currentUser`), no admin rights, with the
  WebView2 bootstrapper. Tauri's MSI is per machine and needs admin, so it
  is not used.
- The Inno Setup installer stays as the "Windows service" install for
  machines that run Dagu without a logged-in user. The two install side by
  side; the app attaches to the service when it finds it.
- The app, the sidecar and the installer are signed with Azure Artifact
  Signing through jsign, as the Inno installer is today.

### Linux specifics

- AppImage and `.deb` for x86_64, built on Ubuntu 22.04. `.rpm` and arm64
  follow later.
- Start at login uses an XDG autostart entry, not a systemd unit, so the app
  starts with the desktop session.
- The `.deb` depends on `libwebkit2gtk-4.1-0`; the AppImage bundles it.

### Updates

- The app version is the Dagu tag. The bundled `dagu` changes only with the
  app.
- The Tauri updater verifies each update with a minisign key whose public
  half is pinned in the app. It covers the macOS app, the Windows NSIS
  install and the AppImage.
- The release publishes `latest.json` last, after every bundle, at a stable
  URL (`releases/latest/download/latest.json`).
- `.deb` users get a notice with a download link; apt and yum repositories
  are an open question.

### Repository layout

```
desktop/
  src-tauri/        Rust app, tauri.conf.json, capabilities, icons
  splash/           static splash page (HTML, CSS, no build step)
```

Icons come from `assets/images/brand-mark.png` (512x512). The macOS menu
bar template icon comes from the logo in `ui/src/components/DaguMark.tsx`.
The project needs Cargo only; it does not reuse `ui/` or add a Node build.
The `dagu-desktop` binary name avoids a clash with the `dagu` sidecar on
case-insensitive file systems.

### Build and release

- A new `desktop` job in `.github/workflows/release.yaml` runs after
  `goreleaser`, as `windows-installer` does, on `macos-14`,
  `windows-latest` and `ubuntu-22.04`. Each downloads the released archives
  of its OS, so the app wraps the exact published binaries.
- The `MACOS_*` secrets of the `release` environment map to Tauri's
  `APPLE_*` variables. Windows reuses `.github/actions/artifact-signing`
  through a Tauri `signCommand`. New secrets: `TAURI_SIGNING_PRIVATE_KEY`
  and `TAURI_SIGNING_PRIVATE_KEY_PASSWORD`.
- Bundles get stable names (`Dagu.dmg`, `Dagu-setup.exe`,
  `Dagu.AppImage`, `dagu-desktop.deb`) with the `.uploading` and
  `.previous` swap of the Windows installer job, plus versioned copies for
  the updater.
- A final job writes `latest.json` once every bundle is uploaded.
- `manual-release.yaml` gets the same jobs, so a manual release ships the
  app too.

## Compatibility

- Release archives, `installer.sh`, Homebrew, npm, Docker and the Windows
  service installer do not change.
- The UI and API see a new install method value, `desktop`.
- The app and a separately installed CLI may share a data folder while
  their versions differ, as two CLI versions can today.
- A user who removes the app keeps the data folder.

## Performance

- The window appears in under one second; the UI is ready in under three
  seconds on a cold start.
- The app polls one health endpoint every 10 seconds while the server runs.
  It reads no run or DAG directories.
- The tray process idles at near zero CPU; WebView memory is held only while
  the window is open.
- Sizes: the universal macOS binary is about twice a single-arch one; the
  AppImage adds WebKitGTK. Both are downloads, not runtime cost.
- The run-binary copy adds one file copy per server start and one copy per
  build kept in `<data>/run-binaries/`.

## Security

- The server listens on `127.0.0.1` only, with builtin auth on.
- The admin password lives in the OS keychain; the initial password file
  exists only until the server starts.
- The web content has no access to Tauri APIs; navigation is pinned to the
  local origin.
- Updates are verified with a pinned minisign key. Losing its private half
  strands every installed app, so it is kept with an offline backup.
- macOS and Windows bundles are code signed; macOS bundles are notarized.

## Rollout

1. Phase 0, core: `InstallMethodDesktop`, run-binary copies on all OSes
   with safe Unix cleanup, `--lifeline=stdin`, the web server registry
   entry, and PR #4421 (login shell PATH).
2. Phase 1: macOS internal alpha, then a public preview on all three OSes
   with the updater on from the first public build.
3. Phase 2: "Let the app run Dagu" migration, `.rpm`, Linux arm64, native
   notifications for failed runs.
4. General availability: the docs recommend the app for workstations and
   the existing installers for servers.

## Verification and acceptance criteria

- Go tests for install method detection (environment variable and CLI link),
  the desktop run-binary copy, Unix cleanup that keeps a copy in use, the
  lifeline, and the registry entry.
- A `desktop.yaml` workflow, filtered to `desktop/**` and gated by
  `full-ci`: `cargo fmt`, `clippy`, tests, unsigned bundles on all three
  OSes, and a `--smoke` launch (under xvfb on Linux) that starts the server
  on a temporary data folder, waits for health, quits, and checks that a
  run started before Quit finishes.
- Before each public release, a manual check on each OS: install, first-run
  sign-in, attach to an existing service, runs survive Quit and update,
  `spctl` accepts the DMG, and `dagu computer` grants survive an update.

## Alternatives

- **The app controls an OS service** (LaunchAgent, systemd user unit,
  Windows service) instead of owning a child process. Dagu would keep
  running after Quit, but each OS needs its own service code, Windows needs
  admin rights, and updates must coordinate two owners. Kept as an open
  question for an opt-in mode.
- **No-login local mode** (`auth.mode: none` on `127.0.0.1`). Simpler, but
  any local user or process could drive Dagu, and roles and the audit log
  lose their meaning.
- **Per-machine MSI**, or **merging the app into the Inno installer**. Both
  need admin rights and mix the workstation and server cases.
- **Wails v3 (Go).** Keeps one language, but it was not clearly stable at
  the time of writing, and packaging, signing and updates would be built by
  hand.
- **Electron.** Mature, but adds over 150 MB and a browser engine per app,
  against Dagu's small-host goal.
- **Serving the UI as Tauri assets** through a custom protocol. It would
  need a proxy for the API and server-sent events, and would split the UI
  build.

## Open questions

- An opt-in "keep running after Quit" mode through `SMAppService`, a systemd
  user unit, or the Windows service.
- Apt and yum repositories for `.deb` and `.rpm` updates.
- Windows on arm64.
- The product name and bundle ID: "Dagu" or "Dagu Desktop".
- A server-side sign-in handoff for the app, instead of handing the token
  to the window.
