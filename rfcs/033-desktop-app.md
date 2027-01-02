# RFC 033: Dagu Desktop

- **Status:** Accepted
- **Date:** 2026-12-01
- **Affected areas:** `desktop` (new Tauri project), `cmd` (`start-all`),
  `launcher` (run binaries), `upgrade` (install ownership),
  `service/scheduler` and `service/frontend` (admission, discovery, local
  transport, desktop session, setup), `ui` (desktop session), `cmn/config`
  (profile resolution), `.github/workflows` (release, CI, package
  repositories), and `docs`

## Summary

Ship Dagu Desktop, one signed app for macOS, Windows and Linux. It runs the
released `dagu` binary under a per-user background service that starts at
login and keeps scheduling whether the window is open or not. The app is
the control surface: a menu bar or tray icon, a window that shows the web
UI, start and stop, and updates. A user installs it like any other app and
is working in the UI within seconds: no terminal, no service setup, no
`/setup` page.

While Dagu runs in the user's login session, its menu bar or tray icon
shows. Closing the window leaves Dagu running; quitting Dagu Desktop stops
Dagu until the app opens again. Admitted runs keep running through stops
and updates.

The app is built with Tauri v2. It reuses the web UI and does not change
how the existing installers, Homebrew, npm or Docker install Dagu.

## Problem statement

Dagu is easy to install on a server and hard to install on a workstation:

- macOS and Linux have no GUI install. `installer.sh`, Homebrew and npm all
  need a terminal. `installer.sh` registers a background service; the
  Homebrew formula defines one that the user must start with
  `brew services start dagu`; npm sets up none.
- The Windows installer (`scripts/installer.iss`) needs admin rights and
  installs a machine-wide service, with no tray icon or app window.
- A scheduler that stops when a window closes is useless, and only users
  who can set up a LaunchAgent, a systemd unit or a Windows service get a
  background Dagu today.
- Nothing on the desktop shows whether Dagu is running, on which port, or
  where its data lives.
- The first visit to the UI asks for an admin account, a step a single user
  on their own laptop does not need.
- `dagu computer` steps need macOS Accessibility and Screen Recording
  grants, today given to Terminal or to an unsigned `dagu` binary.

## Goals

- One download per OS that opens to a working UI. The DMG, the Windows
  installer and the AppImage need no admin rights; the Linux packages use
  the system package manager.
- Dagu runs in the background, whether the window is open or not, and
  comes back when it exits unexpectedly: on Linux from boot and across
  logout, on macOS and Windows from login to logout. On Linux this needs a
  systemd user manager.
- The tray shows whether the web UI is ready and what the scheduler is
  doing, and lets the user open, stop and start Dagu.
- Steps see the same commands as the user's terminal, within what each
  platform allows (Spec 109).
- Admitted runs survive Stop, updates, and crashes of the app, the service
  host and the server.
- The app, the `dagu` CLI it installs, editors and MCP agents share one
  Dagu profile.
- The app updates itself and the Dagu it runs. An update that the new app
  never completes leaves the previous Dagu running.
- Signed on macOS (Developer ID, notarized) and Windows (Artifact Signing);
  signed package repositories on Linux. x86_64 and arm64 on macOS and
  Windows.

## Non-goals

- App stores, Flatpak or Snap. Their sandboxes block running arbitrary
  commands, which is what Dagu does.
- Keeping runs alive across a reboot, and, on macOS and Windows, running
  Dagu while nobody is logged in or keeping runs alive across logout. That
  stays with the existing service installers. On macOS, FileVault keeps
  the disk locked after a restart until a user logs in, so nothing of the
  user's could start at boot; Windows is covered under Alternatives.
- Automatic rollback. A failed update is reported, with the previous
  release's installer.
- Managing remote servers or several local profiles from the app, and more
  than one Dagu Desktop per user.
- Replacing the Windows service installer, Docker images or the Helm chart.
- A UI built for the app. The window shows the existing web UI.
- The web terminal on Windows, which has no pseudo-console backend today
  (`internal/service/frontend/terminal`).
- Changing how Dagu admits or recovers runs. That is a separate RFC.

## User experience

### First launch

1. The user installs the DMG (to `/Applications`, or `~/Applications`
   without admin rights), the Windows installer, the AppImage, or the
   `dagu-desktop` package from the apt or yum repository.
2. Dagu Desktop reads the Dagu profile of the login shell, registers the
   background service and starts it. If that profile already holds
   workflows, it first asks whether to run them in the background or to
   start with a separate, empty profile. Settings → Profile switches
   between the two later.
3. A splash page shows while Dagu starts. Within about three seconds the
   window shows the workflows page, signed in.
4. A welcome panel offers to turn on notifications, says that Dagu keeps
   running after the window closes, shows the data folder and the web
   address, offers "Install the command line tool", and lists any shell
   credentials it can keep in the OS keychain for the service.

Cancel in a question at startup quits Dagu Desktop and records nothing, so
the next start asks again. A start that fails quits too, once the user
dismisses the error.

### Everyday use

- The tray menu opens with a status line whose dot is green while Dagu
  runs, yellow while it starts or stops or its schedules are paused, gray
  while it is stopped and red when it failed. While Dagu runs, a second
  line says "Schedules are running" or "Schedules are paused", with a play
  or pause icon, or names a scheduler that is not active, such as one on
  standby. While the schedules are paused, the menu bar icon carries a
  pause badge.
  In the order of Docker Desktop's menu, it then has Open Dagu; Settings
  and Troubleshoot (Show Logs, Open Data Folder); the runs below; the
  app's version, Check for Updates, Pause or Resume Schedules and Quit
  Dagu Desktop. Retry shows only while the service keeps failing. On
  macOS, the main actions have icons in the colors of the menu, and the
  app menu has About Dagu Desktop, which shows the version too, and Check
  for Updates.
- While Dagu runs, the tray menu lists the runs that need the user in
  every namespace the desktop user can see, each list with its count in
  the tooltip: Waiting for Approval, and Failed Runs with the latest run
  of each DAG whose latest run in the last 24 hours failed. A run is
  listed with the step that waits or failed, when known. While there is
  more than one namespace, each run names its namespace by its display
  name. Clicking a run opens it in the window, in its namespace, as its
  notification does. Show All in Dagu under a list opens the dashboard of
  the namespace that the window last showed.
- A notification tells of each run, in every namespace the desktop user
  can see, that fails, waits for an approval, is rejected, is aborted,
  partially succeeds or succeeds, and clicking it opens the run in its
  namespace at what needs the user, as the run is then: the step that
  waits with its actions, or the step that failed with its log. A
  notification names the namespace of its run while there is more than
  one. Settings → Notifications has a switch for each of
  these statuses, all on at first. More than three new runs of one
  status share one notification, which opens Dagu. The first
  notification, or Turn On in the welcome panel or Settings →
  Notifications, asks the OS for permission. Once the user answered, the
  same button opens the OS settings of the app's notifications.
- The notification of a run has the buttons Mute Workflow and Mute
  Namespace. A muted workflow or namespace tells of no run, nor counts
  in a shared notification; the tray lists its runs still. A mute says
  so in a notification, which names a namespace by its display name: its
  Unmute button undoes the mute at once, and a click on it opens
  Settings → Notifications. There, the muted workflows and namespaces
  each have an Unmute button. A workflow is muted in its namespace
  alone, as a DAG name is unique only there. Each profile has its own
  mutes, and a button mutes in the profile of its notification, also
  after a switch. The switches of the statuses hold for every profile. A
  workflow that an earlier version muted stays muted as one of the
  default namespace, and a workspace stays muted as the namespace that
  migration made of it, which has its name.
- Pause Schedules and Resume Schedules in Settings and the tray share
  one scheduler state. A pause keeps the service running and allows
  manual and webhook runs. The web UI shows "Paused from Dagu Desktop".
- Dagu runs whenever Dagu Desktop runs; the menu has no separate Stop.
  Quit Dagu Desktop stops Dagu, which stops admitting runs while runs in
  progress keep running, and quits. Dagu stays stopped, also across
  restarts of the service, until Dagu Desktop opens again, by the user or
  at login. Opening the app also starts a Dagu that the Stop of an
  earlier version left stopped. A logout, restart or shutdown quits the
  app without stopping Dagu. Closing the window leaves the app in the
  tray.
- The window opens where the user left it, at its size and its zoom, or
  beside another one that is open. Its title bar follows the theme of the
  web UI. On macOS the page reaches under the title bar: the buttons of
  the window sit in the sidebar, and the first row of the page moves the
  window. A web UI older than this stays below a bar in the color of the
  sidebar. Ctrl, or Cmd on macOS, with plus, minus and 0 changes the zoom
  of every window. On macOS the File menu opens and closes windows, and
  the View menu has the zoom and full screen.
- In the window, the web UI uses the font, the arrow and the scroll bars
  of the OS. Each page has one toolbar at the top of the window, with its
  title and its actions. The lists of workflows and runs fill the window
  below it. A right-click on a workflow or a run in a list opens it or
  copies its name or its ID.
- On macOS, the menu bar icon stays available. While any window is open,
  the app also appears in the Dock and the app switcher. Cmd+Q and a quit
  Apple Event close every window and leave the app running in the menu bar.
- Settings → Keyboard → Customize opens a bundled panel of the keyboard
  shortcuts even while Dagu is starting. On macOS the Help menu and Cmd+/ also open it. Rebinding the
  palette, navigation or reload updates open windows. On macOS Settings
  and Keyboard Shortcuts can also be rebound. The app stores overrides
  in `shortcuts.json` in the Desktop folder, separate from service settings.
- Settings → Startup has two switches, both on by default. Launch at
  login opens the app at sign-in. Start minimized keeps the window closed
  on that launch when the desktop has a tray. The choice is remembered
  when Launch at login is off. These preferences leave the background
  service in effect.
- Settings → Profile names the profile that Dagu runs, the profile of the
  login shell or the separate one, with its config file, workflow folder
  and data folder, each of which it copies or shows in the file manager.
  "Use Shell Profile…" and "Use Separate Profile…" switch to the other one,
  and while the separate profile runs, the menu offers "Use Shell
  Profile…" too. The app checks the profile as on the first launch, and
  its confirmation names the shell credentials it keeps in the keychain,
  says when an administrator of the profile signs in once, and names the
  MCP clients that may need setting up again. On confirmation it keeps
  those credentials and restarts Dagu with the profile while runs in
  progress keep running. When Dagu does not start with it, the app goes
  back to the profile before and says why. Each profile keeps its desktop
  user, browser password and kept credential names while the other one
  runs.
- The window acts as one Dagu user, the desktop user, and has no Sign out.
  Settings shows the web address for the normal browser sign-in page.
- Without a tray, as on GNOME without an indicator extension, the app stays
  a normal window whose menu holds the same controls. With no icon to keep,
  its Quit only ends the app.

### Language

- The app's own text, which is the tray and its tooltip, the dialogs,
  the panels, the startup page and the notifications, comes in the
  languages of the web UI: English, Japanese, Simplified Chinese, German
  and French.
- The user picks the language at install: on every OS the welcome panel,
  the first window of a new install, has a Display language row, as
  Settings does. Until a pick, the app starts in the language of the OS,
  else in English, and the Windows installer shows in the language of
  Windows.
- The web UI of the window starts in the app's language until the user
  picks one there. A pick in the panels or in the web UI of the window
  tells the other, and the app keeps it in its settings file and shows its
  menus, open panels and later notifications in it at once. A browser
  keeps its own choice.
- Messages that Dagu or the OS writes, such as the cause of an error,
  stay in their own language.

### Existing Dagu install

When another Dagu already serves the profile, such as the `installer.sh`
LaunchAgent, a Homebrew service, the Windows service or a `dagu start-all`
in a terminal, Dagu Desktop does not start its own server and never
starts, stops or updates the other one. When it cannot tell whether
another Dagu owns the profile, it asks before using it, and offers a
separate profile. The tray shows the address of a verified server.
A server opens in the window only
when it opted in to the local transport. A later phase adds "Let Dagu
Desktop run Dagu".

### Command line tool

"Install Command Line Tool" creates `~/.local/bin/dagu` on macOS and Linux
and offers to add it to the shell's `PATH`; the Windows installer offers
"Add dagu to PATH". The desktop CLI follows the desktop profile. The app
never replaces a `dagu` installed by another method.
The link names `bin/dagu` in the Desktop folder, a copy of the app's
`dagu` beside the `desktop-profile` marker and the `install-owner` marker
`managed-copy`, which the app replaces when its `dagu` changes; MCP clients
that the app sets up run the same copy. On Windows they run the `dagu.exe`
that the installer installed. An install moves that file aside while a client
runs it, since Windows does not overwrite a running program.

### Updates

- The DMG, Windows and AppImage installs update themselves: the app checks
  daily, downloads in the background, and offers "Restart to Update". Apt
  and yum installs update with the system; the app only says "Update with
  apt" or "Update with dnf".
- The window shows an update in a card, in the corner of its
  notifications: the check, the download with its progress, "Restart to
  update" or Later, the install, and why one failed, with Try again. Check
  for Updates brings the window to the front, or opens it, to show the
  card. When no window can show it, a dialog tells what the check found.
- A check that the user did not ask for shows nothing in the window until
  an update is ready. Later hides the card until the app restarts, a newer
  update is ready, or the user checks. The restart asks first when the
  page has unsaved edits.
- The menu says how far the update is: "Checking for Updates…",
  "Downloading 2.33.0…", "Restart to Update to 2.33.0", "Installing
  2.33.0…".
- An update downloaded in the background posts a notification, unless a
  focused window shows it. Its Restart to Update button restarts with the
  update at once; a click on it shows the card. Settings → Notifications
  has an Updates switch for it, on at first, where the app updates itself.
- After the restart, the window is open if it was open before, and its card
  tells the new version and links to what is new. Without a window, a
  notification tells it. An app that could not note the install before it
  restarted starts as usual instead.
- The new app hands the service over to the new Dagu: scheduling pauses for
  a few seconds and admitted runs keep running. Until the handoff, the
  service keeps running the previous Dagu, also across restarts, since it
  runs from a per-version copy the updater does not touch. The window shows
  the splash page during the handoff.
- When the new Dagu is not ready within 60 seconds, the tray says so and
  offers the previous release's installer if that release can still read
  the data.
- The web UI's update banner and `dagu upgrade` point to the install's
  owner ("Update from Dagu Desktop", "Update with apt"). In the Dagu
  Desktop window, the banner has "Update now", which does what the menu's
  Check for Updates does, and gives way to the card of the update.
- Only an action that says so restarts the app. Check for Updates, Try
  again and Update now show an update that got ready in the meantime.

### Uninstall

All methods keep the data folder.

- Windows: the uninstaller stops Dagu and removes the logon task and the
  per-user copies. An installer that replaces the app in place runs the old
  uninstaller with `DAGU_DESKTOP_REPLACING=1` in its environment, since
  the NSIS template builds that command line, and the old uninstaller then
  keeps the service for the new app's handoff.
- Linux: package removal stops the service (see Linux packages); the
  AppImage has "Remove Dagu Desktop" in Settings, which also turns off
  lingering that Dagu Desktop turned on. Package removal runs as root and
  leaves lingering on; `loginctl disable-linger` turns it off.
- On macOS, choose Remove Dagu Desktop in Settings → Maintenance to
  remove the login item and background service, then move the app to the
  Trash. Reopening the app restores the service. Deleting
  the app alone leaves its service running from its own bundle.

### Failures

| Failure | What the user sees |
| --- | --- |
| Dagu exits repeatedly | Restarts with backoff; after three failures in a minute, "Dagu keeps stopping" with Show Logs. |
| Saved port taken | Window and scheduling keep working over the local socket; the tray names the port's holder and offers Retry and "Use another port". |
| Scheduler on standby | The UI works; the tray names the active scheduler when known. |
| Another server serves the profile | Opens it when it opted in, else shows its address. |
| Profile not eligible | Says why (for example "This profile is served at a fixed address") and keeps it on its existing service. |
| Local transport unavailable | The tray explains the problem. The window shows Dagu once it answers again. |
| Window cannot sign in | Dagu shows as running and the tray says why. With a tray, the window closes. Open Dagu asks an administrator to sign in once, or opens the browser when the profile uses basic authentication. |
| Background items not allowed (macOS) | "Allow Dagu Desktop in Login Items", which opens System Settings. |
| Run isolation unavailable (Windows) | Dagu does not start; the tray explains why. |
| Update fails or has a bad signature | The tray says so, and the window when the user asked for the update; a bad update is discarded. |

## Design

### Overview

```
OS service manager (per user, at login; at boot on Linux)
 |  launchd agent | systemd user unit | Task Scheduler task
 |
 +-- service host (dagu-desktop --service)   one long-lived process
      |  reads settings.json; private IPC; restarts start-all
      |
      +-- dagu start-all                      stdin = lifeline from the host
           |  profile lock; TCP for browsers; local socket for the app
           |
           +-- dagu start ...                 one per run, own process group,
                from the per-user run-binary store

Dagu Desktop window and tray (Tauri)
 |  WebView -> custom scheme and IPC, in process -> local socket
```

The app never runs Dagu as its own child, so closing the window or a crash
of the app leaves scheduling alone. The host answers `start`, `stop` and
`status` from the app over private IPC.

A per-user `settings.json` holds startup choices, the desired state and
whether Quit set it, the desktop profile and user binding, the binding and
kept credential names of each profile that ran before, the port,
coordinator choice and active version. It holds no credential and lives in the
per-user Desktop folder: `~/Library/Application Support/Dagu Desktop`,
`~/.local/share/dagu-desktop` or `%LOCALAPPDATA%\Dagu Desktop`.

### Background service per OS

| OS | Registration | Restart of the host |
| --- | --- | --- |
| macOS 13+ | `SMAppService.agent` of a separate signed service bundle (below), `RunAtLoad`, `KeepAlive` on failure, `ProcessType` `Interactive` | launchd |
| Linux with systemd | user unit (`dagu-desktop.service` for packages, `dagu-desktop-appimage.service` for the AppImage), `WantedBy=default.target`, `KillMode=process`, `Restart=on-failure`, with lingering on | systemd |
| Windows | Task Scheduler task for the current user: logon trigger plus a one-minute repetition, `IgnoreNew`, no time limit | the task's process, which waits on the host; the repetition trigger if that process dies |
| Linux without systemd (AppImage only) | none: Dagu runs only while the app is open, and the tray says so | not applicable |

- **macOS:** the service is `Dagu Desktop Service.app`, a signed bundle
  shipped inside the app with the host and `dagu`. The app copies it, as
  signed, to `versions/<version>/` in the Desktop folder, and that copy
  registers its agent. The updater replaces only the app, so launchd keeps
  starting the previous service until the new app hands over, even if the
  new app cannot open. The handoff is recorded in phases in
  `settings.json`; a host that starts mid-handoff waits and starts
  `start-all` only once the new registration is recorded. The host starts
  `start-all` in its own process group, as runs are, so only the lifeline
  stops it. The macOS service check below records what was verified.
- **Linux:** `KillMode=process` limits a stop to the host, which closes the
  lifeline and waits for `start-all`; runs in the unit's cgroup are never
  signaled. The packages require a systemd user manager. Registering the
  unit turns on lingering through logind (`SetUserLinger`, not
  interactive), which polkit allows for the user's own account without a
  password, so logind starts the user manager at boot and keeps it after
  logout, and `default.target` starts the unit with it. Lingering already
  on stays as it is; `settings.json` records only lingering that
  registration turned on (`enabledLinger`), and lingering that the user
  turns off after that stays off. Without lingering, as when logind
  refuses, the unit runs from login to logout and the tray says so.
- **Linux keychain:** at boot the Secret Service is locked or not running.
  The host reads it without asking for an unlock, starts `start-all`
  without the credentials it cannot read, and names them in the log. A
  login (logind's `SessionNew`), a Secret Service that starts, or a
  collection that unlocks makes it read them again, at once and a few
  times in the minute after, since PAM unlocks the keychain after logind
  announces the session. Once one is readable, the host restarts
  `start-all` with it, or starts it again if it failed without it. The
  restart is a Stop and Start, so runs fare as §Admission and stop says.
- **Windows:** the host is a windowless GUI-subsystem executable. When the
  task's job refuses breakaway, the task's process relaunches the host
  with Explorer as its parent process, outside any job, and stays to wait
  on it; a task's process that finds a host running waits on that host.
  When the host exits, the task's process starts it again at once, or
  after a delay that doubles, from 1 second up to 1 minute, while the host
  keeps exiting within a minute of the wait. It reads `activeVersion` before each
  start and leaves once that no longer names its copy, so an uninstall or
  a handoff, which change `activeVersion` before they end the hosts, does
  not bring the host back. Ending the host from Task Manager starts it
  again; the app's stop stops the service. The relaunch waits a bounded
  time for Explorer's shell window first; if none appears the task's
  process exits, as it does when it dies, and the task starts it again at
  the next repetition, every minute while the user is signed in.
  Registering the task again first ends the task's process, since a
  replaced task keeps its running instance and `IgnoreNew` would skip the
  start that follows. The host starts
  `start-all` with `CREATE_BREAKAWAY_FROM_JOB`, and runs start the same
  way, so ending the task cannot kill them. `start-all` admits work only
  outside every job, or inside one that lets its processes start others
  outside it (`JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK`), as the job that
  some Windows 11 sessions place every process of the user in does; else
  it reports "Run isolation unavailable".

#### macOS service check

A prototype service bundle, signed ad hoc and with the Developer ID
certificate, was checked on GitHub-hosted macOS 15.8 (arm64), 15.7
(x86_64) and 26.7 (arm64). Hosted macOS 13 and 14 runners are retired,
and a runner can neither log in again nor approve a privacy prompt, so
grants were written to the privacy database as an approval stores them.
Before the service registration lands, a check by hand on macOS 13, 14
and 15 confirms that the copy starts after a new login and restarts after
a failure; real approvals are checked on the signed alpha.

- **Registration:** the agent of the copy in `versions/<version>/` is
  enabled without approval and starts at once. launchd restarts it about
  10 seconds after a non-zero exit or a kill, and leaves it stopped after
  exit 0 until the next login or `launchctl kickstart`.
- **App update:** Background Task Management keeps one item per service
  bundle ID, pointing at the registered copy, so replacing or deleting the
  app bundle does not affect the service.
- **Handoff:** unregistering sends the running host SIGTERM, and launchd
  gives the job 5 seconds to exit; registering the new copy starts it at
  once. Registering a second copy while one is registered reports success
  and changes nothing, and the registration status does not name the copy,
  so the handoff unregisters first and `settings.json` stays the record of
  the active version.
- **Process groups:** when the host exits, launchd kills the rest of its
  process group; processes in their own group keep running.
- **New login:** not observed, since a hosted runner does not return from
  a reboot. launchd accepts the job only from the Service Management
  daemon, which loads it at login from the item above; that item stays
  enabled and on the copy after the app changes, and registering again
  restarts a job that was removed.
- **Privacy grants:** macOS attributes every process the host starts,
  `dagu` copies in `run-binaries/` included, to the service bundle: a
  prompt is recorded under its bundle ID, and a grant to the app or to a
  binary in `run-binaries/` has no effect. A grant is kept by bundle ID
  and designated requirement: with the Developer ID signature it applied
  to the next version's copy in a new folder, and with ad hoc signing it
  did not. A service that keeps its bundle ID and team should therefore
  need no separate signed helper, which the signed alpha confirms.

#### Windows service check

The task (logon trigger with a repetition, `IgnoreNew`, no time limit)
was run on demand on GitHub-hosted Windows Server 2022,
Server 2025 and Windows 11 25H2 arm64. A runner cannot log in again, so
the task ran as the runner's administrator; before D30, a check by hand
covers a real logon of a standard user and Windows 10.

- **Job:** the task's process shared a job without limits with the
  session's other task processes. `CREATE_BREAKAWAY_FROM_JOB` failed with
  `ERROR_ACCESS_DENIED`, and ending the task ended only the task's own
  process.
- **Relaunch:** a process started with Explorer as its parent was in no
  job and survived ending the task. The desktop's `ShellExecute` failed
  on Windows 11 arm64, and on Server 2025 it started the process in a job.
- **Registration:** a standard user can register the task for itself.
- **Re-registration:** on Windows 11, `schtasks /Create /F` kept the
  task's running instance, and `schtasks /End` succeeded whether or not
  an instance ran.

### Admission and stop

- New in `start-all`: with `--lifeline=stdin` it shuts down gracefully when
  its standard input closes, which works where no signal can be sent and
  when the host dies abruptly. It reports its bound URL to the host on a
  second pipe.
- Closing the lifeline closes every admission path of the service first:
  schedules and dequeuing stop, the API answers new starts with `503`, and
  the queue dispatcher and the coordinator stop handing out work. A
  `dagu start` typed in a terminal still runs, as it does today.
- Stop and updates never end admitted runs. The host starts `start-all`
  with signal propagation off and no drain, whatever the shared config
  says (`launcher.StopRuns`, `internal/cmd/startall.go`).
- The host records a launch ID before spawning `start-all`, and the child
  writes it with its process ID before taking the profile lock, so a
  replacement host recognizes a predecessor's child that is still
  draining, waits for it within a bound, and then starts.
- Exceptions: a reboot ends runs, and so does logout on macOS and Windows
  or on Linux without lingering; agent steps that use the managed
  OpenCode host lose their session; runs that the bundled coordinator
  dispatched are cancelled by their worker when the owner stays away.
- Admission and recovery of runs at the moment of Stop behave exactly as
  they do today when a `start-all` service restarts.

### Profile and locks

- **Runtime folder:** `run/` in the Desktop folder, by a fixed rule that
  reads no environment variable, so the host, `start-all`, `dagu server`
  and the CLI agree. It is private to the user (`0700` or a protected DACL)
  and must be on a local disk; a network-mounted home is not managed.
- **Profile lock:** in desktop mode, or with `server.local_socket`,
  `start-all` takes an exclusive lock per profile before binding anything
  and holds it until it exits, so two servers never own one profile's
  socket. A short start-serialization lock orders starts, stops and
  discovery.
- **Profile ID:** the SHA-256 of all effective profile folders (data, DAGs,
  users and the config file), so servers that share a data folder but
  differ elsewhere are different profiles. Scheduler leadership stays on
  the shared data folder; a second scheduler waits as standby, as today.

### Local transport and the desktop user

The window never talks to the TCP port, and the app sends no password or
token to a server it has not identified through the OS.

- The server also serves its HTTP API, server-sent events and the terminal
  on a Unix domain socket in the runtime folder (Windows 10 1803+). The
  folder and socket must be private to the user. On macOS and Linux both
  ends also check that the peer runs as the same OS account
  (`SO_PEERCRED`, `LOCAL_PEERCRED`); on Windows the private DACL is the
  check, since only that account can create or connect to the socket.
  Phase 0 (D3): Go and Rust connect on the hosted runners, and with the
  folder's protected owner-only DACL, which the socket inherits, another
  standard account and an elevated administrator get `WSAEACCES`. The
  app derives the socket path itself and checks the server's profile ID
  before forwarding anything.
- The IP allowlist, host-name and CORS checks apply to TCP only; a socket
  connection is accepted on its verified peer. TCP behavior is unchanged.
- **Desktop user:** socket requests from the window act as one Dagu user.
  A socket request that carries an API key, as the MCP bridge's do, is
  authenticated and authorized as that key, with its role, grants and
  audit identity, never as the desktop user. The binding
  names the user store's identity and the user ID and lives in host-local
  settings, not in user records. Setting it needs admin authority: first
  setup runs only over the socket and creates the admin; with existing
  users the app asks once for an admin's password in a native dialog.
  Passwords never pass through the WebView.
- Every socket request re-reads the user and its roles, so disabling,
  deleting or demoting the user applies at once; open streams and
  terminals re-check every 30 seconds and close on any change.
- Setup also generates a browser password kept in the OS keychain; Settings
  offers "Set a browser sign-in password" for that user only. An admin
  bound with existing users keeps their own password, which the app never
  changes; Settings names that user instead.
- **Eligible profiles:** builtin auth with a password admin or an empty
  user store gets the window. Basic auth is managed but browser-only.
  These are left with their existing service, with the reason shown
  before startup: no auth, distributed execution
  (`default_execution_mode: distributed`), OIDC or a fixed public address
  (`public_url`, `auth.oidc.client_url`), trusted-proxy login only,
  `ip_access.trusted_proxies`, and `headless: true`.
- Desktop mode turns off trusted-proxy login on TCP, ignores
  `auth.builtin.initial_admin`, and refuses any listener address other
  than loopback on the final configuration. The host passes
  `--host=127.0.0.1`, so the web server listens on loopback whatever the
  profile's `host` says.
- An existing `start-all` or `dagu server` can opt in with
  `server.local_socket: true` and `server.local_socket_user`, which binds
  socket peers of its own OS account to that user.

### Desktop window

- **Transport:** the WebView loads the UI from Tauri's in-process custom
  protocol: `dagu://localhost` on macOS and Linux, and
  `https://dagu.localhost` on Windows, which WebView2 serves from the app.
  The window opens on Windows only with a WebView2 runtime that has
  `ICoreWebView2_22`, which intercepts requests from pages, frames,
  dedicated and shared workers, and service workers. Phase 0 (D3) found
  requests that WebView2 still sends to `dagu.localhost:443`: WebSockets,
  preconnects, a request the app has not answered when it exits, and on
  runtimes 157 and 158 nested worker scripts and service worker update
  checks. The app therefore starts WebView2 with a host resolver rule
  that maps `dagu.localhost` to no address; with it, each of these failed
  before any connection, even with a trusted certificate for that name,
  and intercepted requests still worked. The window needs no network, so
  WebView2 also runs without a proxy, which could otherwise take the name
  unresolved. The app clears `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS` in
  its own process and offers only the browser when a WebView2 policy sets
  browser arguments for it, since either could replace these settings.
  The UI uses no nested worker or service worker, and its streams use the
  adapter. The app's core forwards each request over the verified socket;
  nothing listens on the network for the window, so no other process can
  take its origin.
- **Streams:** server-sent events, the terminal, and the streamed
  responses to requests with a body, node test results and the screens of
  workers, go through an adapter over Tauri IPC that relays the socket
  stream. The core sends such a request only to the routes that stream,
  and reads the next chunk from the socket only when the page asks for
  one, so it reads at most a chunk ahead of a slow page. Downloads also leave the custom protocol:
  for a download route, such as the step-log archive, the core sends the
  `GET` and streams the response to the file the user picks in a native
  dialog; a file that the page builds, such as a graph export, reaches the
  core as bytes. The WebView itself saves no download reliably: on macOS
  it cancels a `blob:` download, on Linux it ignores one, and on Windows
  it saves without asking where. The custom protocol cannot stream: it
  answers with the whole response, and on macOS and Linux it hands a
  redirect to the page unfollowed. The core closes a stream when
  the page closes or aborts it, when the page starts loading, and when its
  window closes; Tauri reports no error for messages to a closed page, so
  a page that goes away does not end its streams by itself.
- **Request bodies:** the custom protocol carries string, `ArrayBuffer`
  and form-encoded bodies on every platform, but not `Blob`, `File` or
  `FormData` bodies: on macOS they arrive empty, and on Linux a `Blob`
  body crashes WebKitGTK. In the window the UI sends such a body as bytes,
  so wiki attachments still upload. Streamed request bodies are not
  supported.
- **Phase 0 check:** a Tauri 2.13 prototype on GitHub-hosted macOS 26,
  Ubuntu 22.04 (WebKitGTK 2.50) and Windows Server 2025 (WebView2 157)
  loaded the UI over the socket and relayed SSE events and WebSocket
  echoes through IPC in under 2 ms at the median and 35 ms at the 95th
  percentile.
- **Desktop session:** over the socket the UI loads the user and opens
  streams without a token; the WebView holds no cookie or token. The core
  refuses routes that take a password or issue a token, and the window
  hides password changes and remote-node selection, which open in the
  browser.
- **Session change:** the server keeps a generation counter for the
  desktop user and rejects requests from an older generation with a
  distinct `401`; the window then reloads the page, or, while the page
  holds unsaved edits, shows "Dagu restarted. Reload to continue." and
  keeps it.
- **Policy:** pages may call only the commands of the adapter, of
  downloads, of the language, of the look and zoom of the page, of the
  update and of MCP setup; the Content
  Security Policy limits every fetch to the window's own origin on that
  platform; external links
  open in the default browser after a native confirmation that names the
  destination, which the user can turn off with Always Open or in
  Settings; DevTools are off in release builds. WebRTC and speculative
  networking are turned off where the runtime has a supported setting, as
  defense in depth.
- **Browser-only mode:** where the window cannot be used, such as an old
  WebView2 runtime, the app asks for a browser password in a native
  dialog, then offers Open in Browser.

### Profile resolution

- Phase 0 adds one resolver in `internal/cmn/config` for the server and the
  CLI. A binary uses the desktop profile when its folder holds a
  `desktop-profile` marker, and `start-all --lifeline=stdin` uses it on any
  binary; it then selects folders by flags
  (`--dagu-home`, `--config`), else the desktop profile, else today's
  defaults. Ambient `DAGU_*` path variables do not move the desktop CLI to
  another store; it warns when they disagree with the desktop profile, so
  the CLI and the app always use the same store unless a flag says
  otherwise. Other binaries resolve as today.
- **Import:** on the first start, and when Settings switches to the
  shell's profile, the app runs the bundled `dagu` through the login
  shell, as Spec 109 reads `PATH`, and records the resolved absolute paths
  and the settings that decide eligibility. On Windows the source is the
  user and system environment from the registry. Only supported non-secret
  `DAGU_*` settings are kept, never values that carry credentials; the
  welcome panel lists what was not carried over.
- **Environment:** the host removes inherited `DAGU_*` variables and passes
  only the desktop profile's settings and the credentials kept in the
  keychain. Other variables pass through to steps. On macOS and Linux it
  sets `DAGU_LOGIN_SHELL_PATH=always` (Spec 109).
- **Runs:** the launcher passes every effective path to each run and its
  sub-runs, so a Settings change never moves an in-flight run.
- **Encryption key:** the app records a fingerprint of the effective store
  key per data folder. `start-all`, the desktop CLI and runs resolve the
  key without generating one and refuse to open encrypted stores when it
  is missing or differs, instead of silently creating a new key
  (`internal/cmn/crypto/key.go`).

### Port, discovery and readiness

- The first start binds 8080, else a port the OS picks, and saves it; later
  starts use only the saved port, so the browser address and the MCP
  endpoint stay stable. When it is taken, the server runs on the socket
  alone.
- **MCP:** in a desktop session, MCP setup is a native app action: the app
  creates the client's API key and writes the configuration for a stdio
  bridge, new in the desktop CLI, that relays MCP over the socket with
  that key, so the key never enters the WebView or goes to whatever holds
  the port. Settings and the window's Connect an AI agent dialog start it;
  the window learns only which clients the app knows, which of them ran
  in the user's account, the name of each one's key, and the outcome.
- **OAuth callbacks:** web-client OAuth apps on a server without
  `public_url` register a localhost callback. The server records the full
  callback URI and serves it on the main listener when it owns that
  address, else on a callback-only listener during consent. If the address
  is taken, only that app's Connect is unavailable. HTTPS callbacks are not
  supported in the preview.
- **Discovery:** every new-version server writes a record of its URL,
  process and profile in the shared data folder, for information only, and
  a private copy in its own runtime folder. The app connects only through
  the verified socket, the host's IPC, or a private record whose listener
  the OS attributes to that process.
- **Startup decision** under the start-serialization lock: open a server
  of this profile that has the local transport; leave a verified server
  without it alone and show its address. When the profile shows
  another Dagu that cannot be verified, such as an older server without a
  discovery record, a held scheduler lock, a fresh entry in the service
  registry, or a known service definition (`installer.sh`, Homebrew, the
  Windows service), Dagu Desktop does not start: it asks the user to stop
  the other Dagu first or to give Dagu Desktop a separate profile. Only a
  profile with no sign of another Dagu starts the managed service without
  asking.
- **Readiness:** Dagu is ready when the expected instance answers. The
  window loads the UI only once the socket also accepts the desktop user,
  and shows the splash page until then. A loaded page goes back to the
  splash page while the service restarts, unless it holds unsaved edits.
  The scheduler reports `standby` while waiting for its lock, `starting`
  while initializing, and `active`.

### Coordinator

- Off by default. A profile that needs workers on the same machine turns it
  on in Settings; desktop mode then runs it on loopback only, with
  built-in TLS only and the peer token required
  (`coordinator.require_tls`, `internal/cmd/coord.go`).
- The bundled scheduler, the server and the desktop CLI reach it at its
  loopback address, not through the shared service registry, and it does
  not register there. Same-machine workers are configured with the
  address, the published CA and the token, which Settings shows.
- A coordinator reachable from the network stays with the existing service.

### Run binaries

Runs relaunch Dagu from its executable path, which changes when a bundle
updates, disappears when an AppImage exits, and is locked on Windows.
Desktop mode stores a copy per build in
`run-binaries/<sha256>/dagu` in the Desktop folder. Each launch holds a
lease on its copy, a shared lock on macOS and Linux or an open handle on
Windows, passed to the child and its sub-runs, and cleanup removes a copy
only when no lease remains. The old `run-binaries` folder keeps its
behavior.

### Install ownership

Folders holding executables that Dagu Desktop installs carry an
`install-owner` marker (`desktop`, `apt`, `dnf`, `managed-copy`).
`DetectInstallMethod` reads it first (`internal/upgrade/upgrade.go`), and
`CanSelfUpgrade`, the web upgrade and `UpdateBanner.tsx` show the owner's
instruction.

### Updates

- `settings.json` records the active version, and the host runs the
  active version's copy, host and `dagu` together. Only the handoff changes
  it, so a restart before the handoff starts the previous Dagu.
- **macOS:** the app unregisters the old agent and waits for its host to
  release the lock before registering the new copy. The old copy stays
  available while approval is pending. If registration fails or the new
  host does not answer, the app registers the old copy again. The app
  bundle itself is replaced by an atomic exchange. Where that is
  unavailable or the folder is not writable, the tray offers the DMG.
- **Windows:** host and `dagu.exe` run from
  `%LOCALAPPDATA%\Dagu Desktop\versions\<version>`, so the installer
  replaces files nothing holds open. The new app, when it starts, copies
  itself to its version's folder, makes that version active, ends the
  hosts of the other copies, whose task's process then starts none again,
  and registers the task for its copy, which starts the new host. Runs
  started from an old copy keep running, and the app removes a copy once
  nothing runs from it. `activeVersion` records the handoff: a start that
  stops part way is finished by the next one.
- **AppImage:** each version's image lives in its own folder, and a stable
  link names the active one; the unit and launcher entries run the link.
  The handoff switches the link and restarts the unit, which ends only the
  host, then removes the old copy; when the restart fails, the link goes
  back to the previous image.
- **Packages:** the package manager replaces the files, and the package
  scripts restart the unit in each running user manager.
- **State compatibility:** the live handoff, with old runs still writing,
  is allowed only between releases that share on-disk state. A new
  service that finds older state keeps admission closed and migrates only
  when no run is active ("Update waiting for 3 runs"), since migration
  today may cancel active runs
  (`internal/persis/file/migration/migration.go`). The desktop CLI never
  migrates.
- **Verification:** each release publishes a manifest signed with the
  pinned updater key that names the version, the channels and each
  target's payload hash. The app installs only a payload whose manifest
  matches the feed, its channel and its target, with a newer version.
- **Feed:** each channel's head is the release tagged `desktop-<channel>`
  on GitHub Releases, holding `latest.json` and `latest.json.sig`. The
  manifest is the Tauri updater's static `latest.json` with `channels` and
  a `sha256` in each entry of `platforms`, keyed by the updater's target
  (`windows-x86_64`, `darwin-aarch64`, `linux-x86_64`). The signature is
  made with the updater key and encoded as the updater encodes a payload's
  signature, so `tauri signer sign` makes both. A payload's signature
  must bind its version (`--app-version`); the app refuses a payload
  signed without one. Release builds pin the
  public key and the channel at build time (`DAGU_DESKTOP_UPDATER_KEY`,
  `DAGU_DESKTOP_CHANNEL`, `stable` by default); a build without the key
  does not update itself and its Check for Updates opens the releases
  page.
- **Download:** the app checks at start, daily and on Check for Updates.
  It downloads the payload in the background, checks the payload's
  signature, which binds the version, and its SHA-256 against the
  manifest, and keeps it in the Desktop folder for Restart to Update,
  which checks its hash again before installing it. Checks go on while an
  update waits, and a newer one replaces it. The payload outlives a quit:
  the next check finds it in the Desktop folder and downloads it only when
  its hash is not the manifest's. The folder keeps one payload, which goes
  once the app runs its version. A failed check shows in the tray until a
  check succeeds.
- **Retry:** after a failure, the app checks again in 1, 4, 16 and then
  every 60 minutes. A download that keeps failing backs off to a day,
  since a payload is up to 175 MB. The waits go by the wall clock, so a
  computer that slept through one checks once it wakes.
- **Status:** the app holds one status of the update, which the menu and
  the pages show. A page follows it over a Tauri channel, through
  `daguDesktop.followUpdate`, and learns of a download by the percent.
- **Readiness:** when Dagu is not ready a minute after the app handed the
  service over, the tray says so. Unless the service reported a migration
  since the handoff, which the previous release cannot read, the menu
  offers that release (`Get Dagu <version>…`, its release page). A
  migration that waits for runs is not a failure.

### Linux packages and repositories

- Ubuntu 22.04+, Debian 12+ and Fedora 40+, with WebKitGTK 4.1. RHEL 9 is
  not supported. Layout: `/usr/lib/dagu-desktop/` with the app and `dagu`,
  `/usr/bin/dagu-desktop`, and the user unit; no `/usr/bin/dagu`.
- One installation, package or AppImage, owns the service per user; the
  other offers "Switch to this installation".
- **Removal:** `prerm remove` and `%preun` with `$1 == 0` write a root-owned
  removal marker that stops hosts from starting, stop the unit in every
  running user manager, and wait until no service process remains. A
  service process is identified by what the kernel reports: in the unit's
  cgroup, executing from `/usr/lib/dagu-desktop/`, and holding a descriptor
  that the host passes only to its `start-all`, so workflow and CLI
  processes do not count. If one remains, removal fails and names the
  user. The marker is cleared when the package manager finishes either
  way. Upgrades never touch it.
- The release publishes the packages to the apt and yum repositories at
  https://pkg.dagu.sh, beside the `dagu` server package and signed with
  the same key, once the desktop job attached them. A stable release goes
  to the `stable` component and a prerelease to `preview`.

### Packaging, build and release

- **macOS:** universal DMG, macOS 13+, signed with the Developer ID
  certificate, hardened runtime, notarized and stapled; `dagu` is a
  universal binary made with `lipo`.
- **Windows:** per-user NSIS installers for x64 and arm64 with the WebView2
  bootstrapper, signed with Artifact Signing. The Inno Setup installer
  stays for the machine-wide service.
- **Linux:** x86_64 and arm64 AppImages built on Ubuntu 22.04, and a
  `.deb` and `.rpm` of each built with nfpm.
- **macOS privacy grants:** `dagu computer` grants belong to the service
  bundle (macOS service check). The signed alpha confirms with grants given
  in System Settings that the prompts name the service and that the grants
  survive an update; if not, computer steps run through a stable signed
  helper.
- A `desktop` job in `release.yaml` runs after `goreleaser`, wraps the
  published binaries, signs with the existing secrets plus the Tauri
  updater key, and moves each channel head only after every payload is
  uploaded, never backwards. A stable release heads `stable` and
  `preview`; a prerelease heads `preview` and is built for that channel.
- Release assets: `dagu-desktop_<version>_darwin_universal.dmg` and
  `.app.tar.gz` (the macOS updater payload),
  `dagu-desktop_<version>_windows_<amd64|arm64>-setup.exe`, and
  `dagu-desktop_<version>_linux_<amd64|arm64>` `.AppImage`, `.deb` and
  `.rpm`.
- Source lives in `desktop/` (`src-tauri/`, `packaging/`, `splash/`). The
  binary is named `dagu-desktop` to avoid a clash with `dagu` on
  case-insensitive file systems.

## Compatibility

- Release archives, `installer.sh`, Homebrew, npm, Docker and the Windows
  service installer do not change.
- `start-all` gains `--lifeline=stdin`, the profile lock and an optional
  socket listener; without them it behaves as today.
- On the local socket, the health endpoint gains the instance ID, the
  profile ID and the scheduler state; over TCP it does not change. User
  records do not change.
- New-version servers write discovery records under `<data>/web-servers/`;
  older versions ignore them.
- The UI and API see new install methods: `desktop`, `apt`, `dnf`,
  `managed-copy`.
- Removing Dagu Desktop keeps the data folder.

## Performance

- The window appears in under one second; the UI is ready in under three
  seconds on a cold start.
- The service is `start-all` as today plus a socket listener. Each socket
  request reads the user store once; open streams re-check every 30
  seconds while the window is open.
- The host sleeps on its child and its IPC. The app polls one health
  endpoint every 10 seconds while open, and while Dagu runs also reads the
  scheduler pause state, one more local GET. It reads no run or DAG
  folders.
- For the notifications, the app follows one event stream topic of the
  latest changes of the runs of every namespace it can see, which the
  server keeps in memory from the run events of each namespace. While
  the topic has a subscriber, the server reads the run events of every
  namespace each second, as it does for a namespace whose page is open.
  A read of the topic reads no runs: it merges the latest changes that
  each namespace keeps in memory, at most 100, and only a change of a
  run's state sends it, at most once a second. The tray reads the list
  of namespaces once the stream opens, and the run activity of each
  namespace then and again only after a change of a run that it lists,
  that newly waits or failed, or that is of a namespace it lacks, at
  most every 5 seconds. While no run changes, neither costs more than
  the reads of the run events. A stream that ends is opened again after
  10 seconds. A change names the namespace of its run; the app reads its
  mutes from the settings file only for changes it tells of.
- On Linux, lingering keeps the user's systemd manager running with no
  session, a few megabytes of memory and no CPU while idle. The host and
  `start-all` keep running after logout as they do while the user is
  logged in.
- A host that started without a credential waits on D-Bus signals with no
  timer. A login, a Secret Service start or an unlock leads to six rounds
  of reads of the missing credentials over about a minute.
- Run-binary copies cost one hash and copy per new build and one lease per
  run. Discovery records are written once per server start, with no
  heartbeat.
- The universal macOS binary is about twice a single-arch one, and the
  AppImage bundles WebKitGTK; both are download size, not runtime cost.

## Security

- The managed server listens only on loopback and keeps the profile's own
  authentication; trusted-proxy login is off.
- The window reaches Dagu only through in-process handlers and a socket
  that the OS limits to the user and both ends verify. It holds no cookie
  or token. A window request acts only as the desktop user, which only
  admin authority sets, and a request with an API key acts as that key.
- Setup runs only over the socket. A server outside Dagu Desktop gets no
  desktop access unless it opts in.
- Shell credentials are kept only in the OS keychain and never written to
  settings.
- Updates are verified with a pinned minisign key over the payload and a
  version manifest, Linux repositories with a GPG key; both keys have an
  offline backup.
- The service runs as the user, with that user's rights only. On Linux it
  runs from boot and after logout with no session, as any lingering user's
  services do. It never asks for an unlock with no one to answer, and keeps
  credentials only in the keychain, so until a login unlocks it Dagu runs
  without them. An administrator who denies `set-self-linger` in polkit
  keeps Dagu to login sessions.

## Rollout

1. Phase 0, core: the profile resolver and locks; the local socket, peer
   checks and desktop user; the desktop session in the UI; `--lifeline`;
   discovery records and health fields; scheduler states; the run-binary
   store; install ownership; the Windows job-free launch path, verified on
   every supported version; and the macOS service-bundle registration
   check.
2. Phase 1: macOS internal alpha, then a public preview on macOS, Windows
   and Linux, with the updater on from the first public build.
3. Phase 2: "Let Dagu Desktop run Dagu", native notifications for failed
   and waiting runs, and the `dagu` CLI in the Linux repositories.
4. General availability: the docs recommend Dagu Desktop for workstations
   and the existing installers for servers.

## Verification and acceptance criteria

- **Go tests** for the resolver's precedence; the profile lock across a
  draining server; peer checks on the socket; setup and the desktop user
  binding, including crashes mid-setup and a replaced user store;
  revocation of a demoted user; the lifeline closing admission without
  signaling runs; eligibility of each auth mode; the encryption-key check;
  install ownership; and the discovery record and health fields.
- **`desktop.yaml`** on pull requests with `full-ci` and on pushes to
  `main` that touch its paths: `cargo fmt`, `clippy`, tests, unsigned
  bundles on every target, and the Linux service tests.
- **Release service tests** on Linux with systemd, Windows x64 and arm64
  (interactive logon), and macOS: kill the app and check that a scheduled
  DAG still runs; quit the app and check that Dagu stops, also across a
  restart of the host, until the app opens again; stop Dagu and check that
  a running run finishes; kill the host and check that it returns;
  interrupt each OS's update handoff and check that it recovers on one
  version; check that nothing listens on the network for the window; and,
  for the packages, check that removal waits for the service and an
  upgrade leaves no marker; an update that needs a state migration waits
  for active runs.
- **Manual check** before each public release: install, first sign-in,
  `spctl` on the DMG, `apt` and `dnf` install, upgrade and remove, and the
  macOS privacy grant check.

## Alternatives

- **The app runs Dagu as its own child.** Simpler, but scheduling would
  stop whenever the app crashes or updates.
- **Signing in over TCP with a shared secret, or a loopback reverse proxy
  for the window.** A process that takes the port could capture
  credentials or the window's origin. The socket and the in-process
  transport leave no port to take.
- **Binding the desktop user in the shared user store.** Older versions
  that rewrite a user would drop the field. The binding lives in host-local
  settings.
- **Automatic rollback.** It needs a transaction owner outside the app and
  a data-compatibility contract per release pair; reporting the failure is
  the better trade.
- **Installing the machine-wide Windows service from the app.** Needs admin
  rights on every install and update; that case stays with Inno Setup.
- **A LocalSystem launcher that starts the Windows host as the user through
  an S4U logon,** to run from boot and while signed out. It needs admin
  rights, and an S4U logon has no access to the network or to encrypted
  files, so runs would lose shares, Credential Manager and DPAPI.
- **The same launcher with the user's password stored.** Runs keep the
  network and the profile but not the desktop or mapped drive letters,
  which belong to the logon session, and once the password changes the
  launcher cannot log on again until it is entered again. A later "keep running while signed
  out" option would take this form, with runs using UNC paths.
- **No-login local mode** (`auth.mode: none` on loopback). Any local user or
  process could drive Dagu, and roles and the audit log lose their meaning.
- **Wails v3 or Electron.** Wails was not clearly stable and would need
  hand-built packaging and updates; Electron adds over 150 MB per app.
