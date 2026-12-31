# RFC 044: Linux Desktops

- **Status:** Implemented
- **Date:** 2026-12-23
- **Builds on:** Spec 074 (computer steps)
- **Affected areas:** `desktop` (an X11 driver and an AT-SPI reader),
  `runtime/builtin/computer` (the pin key `linux`, a lock for each display),
  `cmn/config` (session variables steps inherit), `cmn/schema`, `cmd`
  (`dagu computer`), `skills`, and `specs`

## Summary

`computer.run` and `computer.extract` operate desktop applications on macOS
and Windows. This RFC adds Linux.

A Linux desktop can be virtual: an X server that draws to memory. One host can
hold many, each with its own pointer, keyboard, focus, and windows. A Dagu
worker runs on each, and a batch spreads over them as over any workers.

## Problem statement

A computer step holds its desktop alone, since there is one pointer and one
focus. macOS and Windows give a user one desktop, so a host enters one record
at a time. Entering a thousand records is then bounded by the number of hosts.

## Goals

1. Every computer operation works on Linux as it does elsewhere, and a step
   that was recorded or pinned replays without a model.
2. Many desktops run side by side on one host, and none can disturb another.
3. No library has to be installed or linked for the engine itself.

## Non-goals

- Wayland sessions. A Wayland compositor lets no client read other windows or
  place input without a portal that asks a person. XWayland is refused rather
  than half working.
- Starting displays, containers, or VMs. Every platform has a tool for it.
- A security boundary between desktops of one user. A container or a VM for
  each gives one.

## Design

```text
 coordinator ──┬─▶ worker 1 ── DISPLAY=:1 ── Xvfb + window manager ── the app
               ├─▶ worker 2 ── DISPLAY=:2 ── Xvfb + window manager ── the app
               └─▶ worker 3 ── DISPLAY=:3 ── Xvfb + window manager ── the app
```

### Find with AT-SPI, act with the pointer

Elements are found, read, and checked over AT-SPI. They are acted on through
XTEST, which an application cannot tell from a mouse and a keyboard.

AT-SPI also offers actions. They are not used, because an application does not
handle them as it handles a person:

- An action reaches a window that a modal dialog blocks.
- A GTK 3 application whose action opens a dialog can stop answering.
- Qt sets a field's text without the validation it gives typed text, and
  browsers may report a text as set that is not.

One exception is the text of a GTK field, which is the same call its own code
makes. The caller reads the value back, as on every system.

### Windows

The window manager publishes the windows, their order, and the active one (the
Extended Window Manager Hints). Without a window manager no window takes the
keyboard focus, so a step fails at once with `no_window_manager`. Menus open
past the window manager and are read from the server's own window tree.

An X window is matched to its accessible window by process, then title, then
size. Two that fit alike are refused: working in the wrong one would go unseen.

Screenshots of one application come from the buffers the server draws windows
to (Composite), so a window that covers it is not in them.

### Text

A character the keyboard layout lacks gets an unused key while it is typed.
Each distinct character of a burst has a key of its own, since an application
reads the layout when it handles a key and not when the key was sent.

### What toolkits report

| | GTK 3 | GTK 4 | Qt 6 |
| --- | --- | --- | --- |
| Position on the screen | Yes | No, always 0, 0. The place in the window plus the window's own is used | Yes |
| Name of a field | None. Its label's | Its label's | Its label's |
| Name of a combo box | The option it shows | Its label's | The option it shows |
| Name of a list item | Its text | None. The text within | Its text |
| Bulk read (`Cache.GetItems`) | Not offered | Leaves elements out | Returns nothing |

A field is therefore named by its label, and a combo box shows its option as
its value, so a recording still fits when the content changes. Elements are read
one by one, up to 16 side by side. Qt 5 has crashed under that and is read
serially. What does not show is not descended into.

Chromium decides when it starts whether to show elements, so accessibility is
turned on before a step launches an application.

### Displays

The lock that gives one step the desktop is per display on Linux. Steps inherit
`DISPLAY`, `XAUTHORITY`, `XDG_RUNTIME_DIR`, and `DBUS_SESSION_BUS_ADDRESS`, so
the applications they start open on the display of their worker.

### Watching

A worker with `worker.share_screen` on shows its display on the Screens page.
It is off by default, since a worker on a person's computer would show that
person's desktop, and on in the desktop image.

```
 worker ──SendScreen──▶ coordinator ──WatchScreens──▶ server ──▶ page
    ▲                       │
    └──── Heartbeat ◀── width wanted
```

- A worker captures nothing until someone watches: the answer to its heartbeat
  asks for the screen, and the coordinator ends the stream with the last
  watcher.
- The page streams the screens in view, over one connection, at the width they
  show at. Its cost follows from the size of the page, not from the number of
  workers.
- A picture is sent when the screen changed, at most five times a second. The
  pointer is sent as a position, up to twenty times a second, and the page
  draws it.
- The coordinator keeps the latest picture of each watched screen in memory,
  and stores none. A slow watcher skips pictures and holds up nobody.

## Alternatives

- **One Dagu process that owns a pool of displays.** Workers already have
  labels, capacity, leases, and recovery from a lost host. A pool would build
  each again and stop at one host.
- **Screenshots and coordinates alone.** They work without accessibility and
  still serve as the fallback. A model has to look at each new screen, and a
  moved button is a miss.
- **cgo with libatspi and libxdo.** The release binaries are static, and both
  protocols have clients in Go.
