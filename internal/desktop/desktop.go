// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package desktop captures the screen and sends pointer and keyboard input
// to the desktop of the current user session.
//
// A Driver builds clicks, drags, key combinations and typing from the few
// primitives a Backend implements for each operating system. Positions are
// pixels of the screenshots the driver captures, on the primary display.
package desktop

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrUnsupported reports an operating system without a desktop backend.
var ErrUnsupported = errors.New("desktop automation is supported on macOS, Windows, and Linux only")

// Button is a pointer button.
type Button string

// Pointer buttons.
const (
	ButtonLeft   Button = "left"
	ButtonRight  Button = "right"
	ButtonMiddle Button = "middle"
)

// ParseButton accepts a button name, defaulting to the left button.
func ParseButton(name string) (Button, error) {
	switch Button(strings.ToLower(name)) {
	case "", ButtonLeft:
		return ButtonLeft, nil
	case ButtonRight:
		return ButtonRight, nil
	case ButtonMiddle:
		return ButtonMiddle, nil
	default:
		return "", fmt.Errorf("unknown mouse button %q", name)
	}
}

// ASCIITyper is a Backend whose keyboard can be on an input method, as a
// Japanese one on macOS, that would turn typed text into something else.
type ASCIITyper interface {
	// ASCIITyping puts the keyboard on an input source typed text goes
	// through as it is, when it is not on one, and returns what puts the
	// previous input source back, called once the typing ends. A context
	// done while the switch settles puts the previous input source back.
	ASCIITyping(ctx context.Context) (restore func() error, err error)
}

// ErrWindowInput reports that input cannot be sent to a window where it
// is, before any of it was sent, so it has to go to the desktop.
var ErrWindowInput = errors.New("input cannot be sent to the window in the background")

// WindowInput is a Backend that sends input to one window where it is,
// behind another application's or covered by one, and leaves the pointer,
// the keyboard focus and the application in front to the person. Each
// method returns ErrWindowInput, having sent nothing, when the window
// cannot take the input there.
type WindowInput interface {
	// SendsToWindows reports whether the system offers the route at all.
	SendsToWindows() bool
	// ClickIn clicks the left button at a position, in screenshot pixels.
	ClickIn(w WindowID, x, y, clicks int) error
	// TypeIn types text into the element of the window that has its
	// keyboard focus, and stops with the context's error when it ends.
	TypeIn(ctx context.Context, w WindowID, text string) error
	// KeyIn presses a key with modifiers held.
	KeyIn(w WindowID, key Key, modifiers ...Key) error
}

// Backend is the operating system's side of a Driver.
type Backend interface {
	// Capture returns the primary display in physical pixels.
	Capture() (*image.RGBA, error)
	// CaptureApps captures the windows of applications, named by App, as
	// Driver.CaptureApps describes.
	CaptureApps(apps []string) (Capture, error)
	// MoveTo moves the pointer to a physical pixel position.
	MoveTo(x, y int) error
	// Position reports the pointer's physical pixel position.
	Position() (x, y int, err error)
	// Button presses or releases a button at the pointer. clicks counts
	// the clicks of a multi-click so far, starting at 1.
	Button(button Button, down bool, clicks int) error
	// Wheel scrolls by wheel notches; positive values scroll right and down.
	Wheel(dx, dy int) error
	// Key presses or releases a key.
	Key(key Key, down bool) error
	// Type types text at the keyboard focus.
	Type(text string) error
	// FocusedWindow reports the window that has the keyboard focus, or a
	// zero WindowID where the system does not say.
	FocusedWindow() WindowID
	// WindowAt reports the top-level window under a physical pixel
	// position, or a zero WindowID where the system does not say.
	WindowAt(x, y int) WindowID
	// Windows lists the visible top-level windows, the front of the
	// Z-order first. It is empty where the system does not enumerate them.
	Windows() []WindowID
	// ReachableWindows lists every visible top-level window a pointer
	// action can land in, the front of the Z-order first: those Windows
	// lists, and the untitled ones and those of menus, status items, the
	// Dock or the taskbar it leaves out, but not a menu bar the front
	// application draws in. It is empty where the system does not
	// enumerate them.
	ReachableWindows() []WindowID
	// Raise brings a window to the foreground. It is a best effort: the
	// system may refuse a foreground change asked by a background process.
	Raise(w WindowID) error
	// Maximize makes a window fill the primary display's work area, moving
	// it there from another display. It reports false, doing nothing, for
	// a window that cannot be maximized, such as a dialog or a window of
	// fixed size, and for one already maximized.
	Maximize(w WindowID) (bool, error)
	// LastInput reports when the desktop last received pointer or keyboard
	// input from any source, the driver included, or the zero time when it
	// cannot tell.
	LastInput() time.Time
	// Close releases the backend.
	Close() error
}

// Diagnostics describes whether the current session can be automated.
type Diagnostics struct {
	OS     string
	Width  int
	Height int
	// Problems are the reasons automation cannot work, such as a missing
	// permission; empty when the desktop is usable.
	Problems []Problem
}

// Problem is one reason the desktop cannot be automated.
type Problem struct {
	// Code identifies the kind of problem, such as screen_locked, for
	// programs that act on it.
	Code string `json:"code"`
	// Message explains the problem and how to fix it.
	Message string `json:"message"`
}

// Problem codes.
const (
	problemUnsupported     = "unsupported"
	problemLoadFailed      = "load_failed"
	problemNoSession       = "no_session"
	problemOtherSession    = "other_session"
	problemNoDisplay       = "no_display"
	problemScreenLocked    = "screen_locked"
	problemScreenRecording = "screen_recording"
	problemAccessibility   = "accessibility"
	problemServiceSession  = "service_session"
	problemWindowManager   = "no_window_manager"
)

// Err summarizes the problems as one error, or returns nil.
func (d Diagnostics) Err() error {
	if len(d.Problems) == 0 {
		return nil
	}
	messages := make([]string, len(d.Problems))
	for i, problem := range d.Problems {
		messages[i] = problem.Message
	}
	return errors.New(strings.Join(messages, "; "))
}

// AwaitsPerson reports whether the desktop is unusable only until a person
// unlocks the screen, logs in, or switches back to this user, so a caller
// can wait for it rather than fail. It is false for a usable desktop and
// whenever a problem needs a permission or the setup changed.
func (d Diagnostics) AwaitsPerson() bool {
	if len(d.Problems) == 0 {
		return false
	}
	for _, problem := range d.Problems {
		switch problem.Code {
		case problemScreenLocked, problemNoSession, problemOtherSession:
		default:
			return false
		}
	}
	return true
}

// Timing of composite input. Applications miss events that arrive
// faster than a person could produce them.
const (
	inputDelay     = 30 * time.Millisecond
	dragStepPixels = 20
	maxDragSteps   = 50
	// inputEcho is how long after the driver's own input the desktop may
	// still report that input as the latest one.
	inputEcho = time.Second
)

// maxScrollNotches bounds one scroll along each axis, about ten screens,
// so a mistaken count cannot flood the desktop with wheel input.
const maxScrollNotches = 100

// WindowID names a top-level window the way the system reports it, so a
// step can tell whether the focus moved and whose window an action would
// operate.
type WindowID struct {
	Handle uint64
	Title  string
	PID    uint32
	// App is the window's process image name without its extension, the
	// stable identity a replay raises a window by, since a title often
	// shows the document's contents. Empty where the system does not say.
	App string
	// Bounds is the window's frame in display pixels, empty where the
	// system does not say.
	Bounds image.Rectangle
	// Minimized marks a window the system lists while it shows nothing on
	// the screen, which only bringing it forward shows again.
	Minimized bool
}

// Known reports a window the system named.
func (w WindowID) Known() bool { return w.Handle != 0 }

// Driver performs desktop actions on a Backend.
type Driver struct {
	backend Backend
	// typer is the backend where it switches input sources for typing.
	typer ASCIITyper
	// window is the backend where it sends input to one window.
	window WindowInput
	// lastInput is when the driver last sent input.
	lastInput time.Time
	// owned are the processes whose windows the driver never operates: its
	// own, and the ones that started it, which is the automation's own
	// application. Listing processes takes a moment, so it waits for the
	// first action that needs it.
	owned     map[uint32]bool
	ownedOnce sync.Once
	// protectedApps are applications, by App, whose windows the driver
	// never operates either, such as the one a person runs the automation
	// from when the system did not start it as the automation's parent.
	protectedApps []string
	// protectedTitles are window titles the driver never operates, such as
	// the automation's own pages in a browser a person also uses.
	protectedTitles []string
	// held are the buttons PressButton pressed and nothing released since.
	held []Button
	// marks shows a person where each action lands, labelled with
	// markName, and focusMark is the element keys are marked on; see
	// ShowMarks.
	marks     Marks
	markName  string
	focusMark image.Rectangle
}

// New returns a driver for a backend.
func New(backend Backend) *Driver {
	d := &Driver{}
	d.backend = inputClock{Backend: backend, last: &d.lastInput}
	d.typer, _ = backend.(ASCIITyper)
	if window, ok := backend.(WindowInput); ok && window.SendsToWindows() {
		d.window = window
	}
	return d
}

// SendsToWindows reports a desktop where input can go to one window where
// it is; see WindowInput.
func (d *Driver) SendsToWindows() bool { return d.window != nil }

// ClickIn clicks the left button count times at a position in a window
// where the window is.
func (d *Driver) ClickIn(w WindowID, at image.Point, count int) error {
	if d.window == nil {
		return ErrWindowInput
	}
	defer d.sent()
	return d.window.ClickIn(w, at.X, at.Y, max(count, 1))
}

// TypeIn types text into a window where the window is.
func (d *Driver) TypeIn(ctx context.Context, w WindowID, text string) error {
	if d.window == nil {
		return ErrWindowInput
	}
	defer d.sent()
	return d.window.TypeIn(ctx, w, text)
}

// PressKeysIn presses a chord, its last key with the others held, repeat
// times in a window where the window is.
func (d *Driver) PressKeysIn(ctx context.Context, w WindowID, keys []Key, repeat int) error {
	if d.window == nil {
		return ErrWindowInput
	}
	if len(keys) == 0 {
		return errors.New("no keys to press")
	}
	defer d.sent()
	for sent := range max(repeat, 1) {
		if err := d.window.KeyIn(w, keys[len(keys)-1], keys[:len(keys)-1]...); err != nil {
			if sent > 0 {
				// Earlier presses went, so this is no refusal to send.
				return fmt.Errorf("after %d of %d presses: %v", sent, max(repeat, 1), err) //nolint:errorlint // ErrWindowInput must not match.
			}
			return err
		}
		if err := pause(ctx, inputDelay); err != nil {
			return err
		}
	}
	return nil
}

// sent notes input the driver sent apart from its backend's desktop-wide
// methods.
func (d *Driver) sent() { d.lastInput = time.Now() }

func (d *Driver) family() map[uint32]bool {
	d.ownedOnce.Do(func() {
		family := ownProcessFamily()
		for pid := range d.owned {
			family[pid] = true
		}
		d.owned = family
	})
	return d.owned
}

// FocusedWindow reports the window that has the keyboard focus.
func (d *Driver) FocusedWindow() WindowID { return d.backend.FocusedWindow() }

// WindowAt reports the top-level window under a display position.
func (d *Driver) WindowAt(at image.Point) WindowID { return d.backend.WindowAt(at.X, at.Y) }

// Windows lists the visible top-level windows, the front of the Z-order
// first, so a step can find one to bring forward.
func (d *Driver) Windows() []WindowID { return d.backend.Windows() }

// ReachableWindows lists every visible window a pointer action can land in,
// the front first.
func (d *Driver) ReachableWindows() []WindowID { return d.backend.ReachableWindows() }

// Raise brings a window to the foreground, a best effort.
func (d *Driver) Raise(w WindowID) error { return d.backend.Raise(w) }

// Maximize makes a window fill the primary display's work area. It reports
// false for a window that cannot be maximized or already is.
func (d *Driver) Maximize(w WindowID) (bool, error) { return d.backend.Maximize(w) }

// Protect adds processes whose windows the driver never operates.
func (d *Driver) Protect(pids ...uint32) {
	if d.owned == nil {
		d.owned = map[uint32]bool{}
	}
	for _, pid := range pids {
		d.owned[pid] = true
	}
}

// ProtectApps adds applications, by App compared ignoring case, whose
// windows the driver never operates.
func (d *Driver) ProtectApps(apps ...string) {
	for _, app := range apps {
		if app = strings.TrimSpace(app); app != "" {
			d.protectedApps = append(d.protectedApps, app)
		}
	}
}

// ProtectTitles adds window titles, matched as WindowMatches matches them,
// whose windows the driver never operates.
func (d *Driver) ProtectTitles(titles ...string) {
	for _, title := range titles {
		if title = strings.TrimSpace(title); title != "" {
			d.protectedTitles = append(d.protectedTitles, title)
		}
	}
}

// Owned reports a window of the automation's own application, which a step
// never operates: a keystroke to it could close the application that runs
// the step, and a click in its pages could start the automation again.
func (d *Driver) Owned(w WindowID) bool {
	return d.ownedApplication(w) || d.protectsTitle(w)
}

// OwnedPage reports a window Owned only for its title: a page of the
// automation's own application that another application, such as a
// browser, shows.
func (d *Driver) OwnedPage(w WindowID) bool {
	return d.protectsTitle(w) && !d.ownedApplication(w)
}

func (d *Driver) ownedApplication(w WindowID) bool {
	if w.PID != 0 && d.family()[w.PID] {
		return true
	}
	return w.App != "" && slices.ContainsFunc(d.protectedApps, func(app string) bool { return strings.EqualFold(app, w.App) })
}

func (d *Driver) protectsTitle(w WindowID) bool {
	return w.Title != "" && slices.ContainsFunc(d.protectedTitles, func(title string) bool { return WindowMatches(w.Title, title) })
}

// InputSentAt reports when the driver last sent input.
func (d *Driver) InputSentAt() time.Time {
	return d.lastInput
}

// sinceLastUse reports how long ago the desktop last saw any input, the
// driver's own included. It is zero when the clock cannot be read.
func (d *Driver) sinceLastUse() time.Duration {
	last := d.backend.LastInput()
	if last.IsZero() {
		return 0
	}
	if since := time.Since(last); since > 0 {
		return since
	}
	return 0
}

// AssumeInputSent records that input was sent at, such as by an earlier
// driver on the same desktop, so the desktop reporting it is not taken for a
// person's.
func (d *Driver) AssumeInputSent(at time.Time) {
	if at.After(d.lastInput) {
		d.lastInput = at
	}
}

// PersonInputSince reports whether input the driver did not send, such as a
// person's, reached the desktop after since.
func (d *Driver) PersonInputSince(since time.Time) bool {
	last := d.backend.LastInput()
	if !last.After(since) {
		return false
	}
	// The desktop may report the driver's own input a moment late, but
	// input the driver sent before since cannot arrive after it.
	return d.lastInput.Before(since) || last.After(d.lastInput.Add(inputEcho))
}

// WaitForIdle returns once nobody but the driver has used the desktop for
// idle, checking every poll. onWait runs once if the driver has to wait,
// told how long ago the desktop was last used so a view can say why.
func (d *Driver) WaitForIdle(ctx context.Context, idle, poll time.Duration, onWait func(lastUsed time.Duration)) error {
	for waited := false; d.PersonInputSince(time.Now().Add(-idle)); waited = true {
		if !waited {
			onWait(d.sinceLastUse())
		}
		if err := pause(ctx, poll); err != nil {
			return err
		}
	}
	return nil
}

// Close releases the driver, every button still pressed, and its marks.
func (d *Driver) Close() error {
	return errors.Join(d.ReleaseHeld(), d.closeMarks(), d.backend.Close())
}

// Screenshot captures the primary display.
func (d *Driver) Screenshot() (*image.RGBA, error) {
	return d.backend.Capture()
}

// CaptureApps captures the windows of applications, named by App and
// compared ignoring case, with the menus, sheets, and dialogs they open, and
// on macOS the menu bar while one of them is in front: each as it draws
// itself, the parts other windows cover included, at its place and in its
// order on the primary display, with nothing else of the screen. The
// picture covers the part of the display those windows cover and is black
// where none is. Minimized windows are not shown. It fails with
// ErrNoWindows when none of the windows shows on the display.
func (d *Driver) CaptureApps(apps []string) (Capture, error) {
	return d.backend.CaptureApps(apps)
}

// CursorPosition reports the pointer position.
func (d *Driver) CursorPosition() (image.Point, error) {
	x, y, err := d.backend.Position()
	return image.Pt(x, y), err
}

// Move moves the pointer.
func (d *Driver) Move(ctx context.Context, at image.Point) error {
	if err := d.backend.MoveTo(at.X, at.Y); err != nil {
		return err
	}
	return pause(ctx, inputDelay)
}

// MoveHolding moves the pointer while holding modifiers, as when hovering
// with a key pressed.
func (d *Driver) MoveHolding(ctx context.Context, at image.Point, modifiers []Key) error {
	d.markAt("move", at)
	return d.withKeys(ctx, modifiers, func() error {
		return d.Move(ctx, at)
	})
}

// Click clicks a button count times at a position, or at the pointer when
// at is nil, while holding modifiers.
func (d *Driver) Click(ctx context.Context, at *image.Point, button Button, count int, modifiers []Key) error {
	d.markAt(clickAction(button, count), pointsAt(at)...)
	if at != nil {
		if err := d.Move(ctx, *at); err != nil {
			return err
		}
	}
	return d.withKeys(ctx, modifiers, func() error {
		for i := 1; i <= max(count, 1); i++ {
			if err := d.backend.Button(button, true, i); err != nil {
				return err
			}
			if err := d.backend.Button(button, false, i); err != nil {
				return err
			}
		}
		return nil
	})
}

// PressButton presses a button at the pointer, which stays pressed until
// ReleaseButton or ReleaseHeld releases it.
func (d *Driver) PressButton(button Button) error {
	d.markAt("press " + string(button))
	if err := d.backend.Button(button, true, 1); err != nil {
		return err
	}
	if !slices.Contains(d.held, button) {
		d.held = append(d.held, button)
	}
	return nil
}

// ReleaseButton releases a button at the pointer.
func (d *Driver) ReleaseButton(button Button) error {
	d.markAt("release " + string(button))
	if err := d.backend.Button(button, false, 1); err != nil {
		return err
	}
	d.held = slices.DeleteFunc(d.held, func(b Button) bool { return b == button })
	return nil
}

// Holding reports whether a button PressButton pressed is still down.
func (d *Driver) Holding() bool { return len(d.held) > 0 }

// ReleaseHeld releases, at the pointer, every button PressButton pressed
// and nothing has released since. A button whose release fails stays
// pressed for the next ReleaseHeld.
func (d *Driver) ReleaseHeld() error {
	var errs []error
	d.held = slices.DeleteFunc(d.held, func(button Button) bool {
		err := d.backend.Button(button, false, 1)
		errs = append(errs, err)
		return err == nil
	})
	return errors.Join(errs...)
}

// Drag holds the left button from the first point of a path to the last,
// moving in small steps so applications see the drag.
func (d *Driver) Drag(ctx context.Context, path []image.Point, modifiers []Key) error {
	if len(path) < 2 {
		return errors.New("a drag needs at least two points")
	}
	d.markAt("drag", path...)
	if err := d.Move(ctx, path[0]); err != nil {
		return err
	}
	return d.withKeys(ctx, modifiers, func() error {
		if err := d.backend.Button(ButtonLeft, true, 1); err != nil {
			return err
		}
		// The button is released even when moving fails.
		err := d.glide(ctx, path)
		return errors.Join(err, d.backend.Button(ButtonLeft, false, 1))
	})
}

func (d *Driver) glide(ctx context.Context, path []image.Point) error {
	for i := 1; i < len(path); i++ {
		from, to := path[i-1], path[i]
		steps := min(max(abs(to.X-from.X), abs(to.Y-from.Y))/dragStepPixels, maxDragSteps)
		steps = max(steps, 1)
		for step := 1; step <= steps; step++ {
			x := from.X + (to.X-from.X)*step/steps
			y := from.Y + (to.Y-from.Y)*step/steps
			if err := d.Move(ctx, image.Pt(x, y)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Scroll scrolls wheel notches at a position, or at the pointer when at is
// nil, while holding modifiers. A scroll moves at most 100 notches along
// each axis.
func (d *Driver) Scroll(ctx context.Context, at *image.Point, dx, dy int, modifiers []Key) error {
	if dx < -maxScrollNotches || dx > maxScrollNotches || dy < -maxScrollNotches || dy > maxScrollNotches {
		return fmt.Errorf("a scroll moves at most %d notches at a time", maxScrollNotches)
	}
	d.markAt("scroll", pointsAt(at)...)
	if at != nil {
		if err := d.Move(ctx, *at); err != nil {
			return err
		}
	}
	return d.withKeys(ctx, modifiers, func() error {
		return d.backend.Wheel(dx, dy)
	})
}

// PressKeys presses keys together, then releases them, repeat times.
func (d *Driver) PressKeys(ctx context.Context, keys []Key, repeat int) error {
	if len(keys) == 0 {
		return errors.New("no keys to press")
	}
	d.markKeys(keysAction("press", keys), false)
	return d.pressKeys(ctx, keys, repeat)
}

func (d *Driver) pressKeys(ctx context.Context, keys []Key, repeat int) error {
	for range max(repeat, 1) {
		if err := d.withKeys(ctx, keys[:len(keys)-1], func() error {
			last := keys[len(keys)-1]
			if err := d.backend.Key(last, true); err != nil {
				return err
			}
			return d.backend.Key(last, false)
		}); err != nil {
			return err
		}
		if err := pause(ctx, inputDelay); err != nil {
			return err
		}
	}
	return nil
}

// HoldKeys holds keys down for a duration.
func (d *Driver) HoldKeys(ctx context.Context, keys []Key, duration time.Duration) error {
	d.markKeys(keysAction("hold", keys), false)
	return d.withKeys(ctx, keys, func() error {
		return pause(ctx, duration)
	})
}

// Type types text. Line breaks are sent as the Enter key, which
// applications treat more consistently than a typed newline. On a backend
// that switches input sources, the text and its line breaks go through an
// ASCII-capable one, and the previous one comes back after them.
func (d *Driver) Type(ctx context.Context, text string) (err error) {
	d.markKeys("type", !strings.ContainsAny(text, "\r\n"))
	if d.typer != nil {
		restore, switchErr := d.typer.ASCIITyping(ctx)
		if switchErr != nil {
			return switchErr
		}
		defer func() { err = errors.Join(err, restore()) }()
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if i > 0 {
			if err := d.pressKeys(ctx, []Key{KeyEnter}, 1); err != nil {
				return err
			}
		}
		if line == "" {
			continue
		}
		if err := d.backend.Type(line); err != nil {
			return err
		}
	}
	return pause(ctx, inputDelay)
}

// withKeys holds keys down around fn and releases them in reverse order,
// also when fn fails.
func (d *Driver) withKeys(ctx context.Context, keys []Key, fn func() error) (err error) {
	var held []Key
	defer func() {
		for _, key := range slices.Backward(held) {
			err = errors.Join(err, d.backend.Key(key, false))
		}
	}()
	for _, key := range keys {
		if err := d.backend.Key(key, true); err != nil {
			return err
		}
		held = append(held, key)
	}
	if len(held) > 0 {
		if err := pause(ctx, inputDelay); err != nil {
			return err
		}
	}
	return fn()
}

// inputClock notes when input was last sent through a backend.
type inputClock struct {
	Backend
	last *time.Time
}

func (c inputClock) MoveTo(x, y int) error {
	defer c.sent()
	return c.Backend.MoveTo(x, y)
}

func (c inputClock) Button(button Button, down bool, clicks int) error {
	defer c.sent()
	return c.Backend.Button(button, down, clicks)
}

func (c inputClock) Wheel(dx, dy int) error {
	defer c.sent()
	return c.Backend.Wheel(dx, dy)
}

func (c inputClock) Key(key Key, down bool) error {
	defer c.sent()
	return c.Backend.Key(key, down)
}

func (c inputClock) Type(text string) error {
	defer c.sent()
	return c.Backend.Type(text)
}

func (c inputClock) sent() {
	*c.last = time.Now()
}

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
