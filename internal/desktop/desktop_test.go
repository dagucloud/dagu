// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop_test

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/desktop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingBackend records input events as readable strings.
type recordingBackend struct {
	events  []string
	failKey desktop.Key
	// failReleases is how many more button releases fail.
	failReleases int
	// personInputAt is the last input the desktop received from a person.
	personInputAt time.Time
	// focus is the window with the keyboard focus.
	focus desktop.WindowID
}

func (b *recordingBackend) Capture() (*image.RGBA, error) {
	return image.NewRGBA(image.Rect(0, 0, 4, 4)), nil
}

func (b *recordingBackend) CaptureApps([]string) (desktop.Capture, error) {
	return desktop.Capture{}, desktop.ErrNoWindows
}

func (b *recordingBackend) MoveTo(x, y int) error {
	b.events = append(b.events, fmt.Sprintf("move %d,%d", x, y))
	return nil
}

func (b *recordingBackend) Position() (int, int, error) { return 7, 8, nil }

func (b *recordingBackend) Button(button desktop.Button, down bool, clicks int) error {
	b.events = append(b.events, fmt.Sprintf("%s %s #%d", button, upDown(down), clicks))
	if !down && b.failReleases > 0 {
		b.failReleases--
		return errors.New("release failed")
	}
	return nil
}

func (b *recordingBackend) Wheel(dx, dy int) error {
	b.events = append(b.events, fmt.Sprintf("wheel %d,%d", dx, dy))
	return nil
}

func (b *recordingBackend) Key(key desktop.Key, down bool) error {
	if key == b.failKey && down {
		return errors.New("key failed")
	}
	b.events = append(b.events, fmt.Sprintf("key %s %s", key, upDown(down)))
	return nil
}

func (b *recordingBackend) Type(text string) error {
	b.events = append(b.events, "type "+text)
	return nil
}

func (b *recordingBackend) LastInput() time.Time { return b.personInputAt }

func (b *recordingBackend) FocusedWindow() desktop.WindowID      { return b.focus }
func (b *recordingBackend) WindowAt(int, int) desktop.WindowID   { return desktop.WindowID{} }
func (b *recordingBackend) Windows() []desktop.WindowID          { return nil }
func (b *recordingBackend) ReachableWindows() []desktop.WindowID { return nil }
func (b *recordingBackend) Raise(desktop.WindowID) error         { return nil }

func (b *recordingBackend) Maximize(w desktop.WindowID) (bool, error) {
	b.events = append(b.events, "maximize "+w.App)
	return true, nil
}

func (b *recordingBackend) Close() error { return nil }

func upDown(down bool) string {
	if down {
		return "down"
	}
	return "up"
}

func TestDriverClickHoldsModifiers(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{}
	driver := desktop.New(backend)
	at := image.Pt(10, 20)
	require.NoError(t, driver.Click(context.Background(), &at, desktop.ButtonLeft, 2, []desktop.Key{desktop.KeyShift}))

	assert.Equal(t, []string{
		"move 10,20",
		"key shift down",
		"left down #1", "left up #1",
		"left down #2", "left up #2",
		"key shift up",
	}, backend.events)
}

func TestDriverDragMovesInSteps(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{}
	driver := desktop.New(backend)
	require.NoError(t, driver.Drag(context.Background(), []image.Point{{X: 0, Y: 0}, {X: 40, Y: 0}}, nil))

	assert.Equal(t, []string{"move 0,0", "left down #1", "move 20,0", "move 40,0", "left up #1"}, backend.events)
}

func TestDriverPressKeysReleasesInReverse(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{}
	driver := desktop.New(backend)
	require.NoError(t, driver.PressKeys(context.Background(), []desktop.Key{desktop.KeyCtrl, desktop.KeyShift, "t"}, 2))

	press := []string{"key ctrl down", "key shift down", "key t down", "key t up", "key shift up", "key ctrl up"}
	assert.Equal(t, append(press, press...), backend.events)
}

// A failing key must not leave earlier keys held down.
func TestDriverReleasesHeldKeysOnFailure(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{failKey: desktop.KeyShift}
	driver := desktop.New(backend)
	err := driver.PressKeys(context.Background(), []desktop.Key{desktop.KeyCtrl, desktop.KeyShift, "t"}, 1)

	require.Error(t, err)
	assert.Equal(t, []string{"key ctrl down", "key ctrl up"}, backend.events)
}

func TestDriverTypeSendsLineBreaksAsEnter(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{}
	driver := desktop.New(backend)
	require.NoError(t, driver.Type(context.Background(), "a\r\n\nb"))

	assert.Equal(t, []string{"type a", "key enter down", "key enter up", "key enter down", "key enter up", "type b"}, backend.events)
}

// asciiBackend switches the keyboard to an ASCII-capable input source for
// typing, as the macOS backend does while an input method is active.
type asciiBackend struct {
	recordingBackend
	failRestore bool
}

func (b *asciiBackend) ASCIITyping(context.Context) (func() error, error) {
	b.events = append(b.events, "ascii input source")
	return func() error {
		b.events = append(b.events, "previous input source")
		if b.failRestore {
			return errors.New("restore failed")
		}
		return nil
	}, nil
}

// Typed text goes through the ASCII-capable input source, line breaks
// included, and the previous input source comes back after it, also when
// a key fails.
func TestDriverTypeOnASCIIInputSource(t *testing.T) {
	t.Parallel()

	backend := &asciiBackend{}
	driver := desktop.New(backend)
	require.NoError(t, driver.Type(context.Background(), "a\nb"))
	assert.Equal(t, []string{"ascii input source", "type a", "key enter down", "key enter up", "type b", "previous input source"}, backend.events)

	backend = &asciiBackend{recordingBackend: recordingBackend{failKey: desktop.KeyEnter}}
	driver = desktop.New(backend)
	require.Error(t, driver.Type(context.Background(), "a\nb"))
	assert.Equal(t, []string{"ascii input source", "type a", "previous input source"}, backend.events)

	backend = &asciiBackend{failRestore: true}
	driver = desktop.New(backend)
	assert.ErrorContains(t, driver.Type(context.Background(), "a"), "restore failed")
	assert.Equal(t, []string{"ascii input source", "type a", "previous input source"}, backend.events)

	backend = &asciiBackend{recordingBackend: recordingBackend{failKey: desktop.KeyEnter}, failRestore: true}
	driver = desktop.New(backend)
	err := driver.Type(context.Background(), "a\nb")
	assert.ErrorContains(t, err, "key failed")
	assert.ErrorContains(t, err, "restore failed")
	assert.Equal(t, []string{"ascii input source", "type a", "previous input source"}, backend.events)
}

func TestDriverScrollAtPoint(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{}
	driver := desktop.New(backend)
	at := image.Pt(5, 6)
	require.NoError(t, driver.Scroll(context.Background(), &at, 0, -3, nil))

	assert.Equal(t, []string{"move 5,6", "wheel 0,-3"}, backend.events)

	require.ErrorContains(t, driver.Scroll(context.Background(), &at, 0, 101, nil), "at most 100 notches")
	require.ErrorContains(t, driver.Scroll(context.Background(), &at, math.MinInt, 0, nil), "at most 100 notches")
	assert.Len(t, backend.events, 2, "a scroll too long sends nothing")
}

func TestParseButton(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]desktop.Button{"": desktop.ButtonLeft, "Right": desktop.ButtonRight, "middle": desktop.ButtonMiddle} {
		got, err := desktop.ParseButton(name)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	_, err := desktop.ParseButton("back")
	require.Error(t, err)
}

func TestDriverMoveHoldingModifiers(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{}
	driver := desktop.New(backend)
	require.NoError(t, driver.MoveHolding(context.Background(), image.Pt(3, 4), []desktop.Key{desktop.KeyAlt}))

	assert.Equal(t, []string{"key alt down", "move 3,4", "key alt up"}, backend.events)
}

// Input reaches the desktop from a person or from the driver; only a
// person's counts, including when the desktop reports the driver's own input
// as its latest.
func TestDriverPersonInput(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{}
	driver := desktop.New(backend)
	start := time.Now()
	assert.False(t, driver.PersonInputSince(start), "no input yet")

	// Times are set explicitly, since consecutive clock readings can be
	// equal on Windows.
	backend.personInputAt = start.Add(time.Millisecond)
	assert.True(t, driver.PersonInputSince(start))
	assert.False(t, driver.PersonInputSince(start.Add(time.Second)))

	require.NoError(t, driver.Move(context.Background(), image.Pt(1, 1)))
	sent := driver.InputSentAt()
	backend.personInputAt = sent.Add(time.Millisecond)
	assert.False(t, driver.PersonInputSince(start), "the desktop echoes the driver's move")
	assert.True(t, driver.PersonInputSince(sent.Add(time.Microsecond)), "input after a screenshot taken after the move is a person's")
}

func TestDriverWaitForIdle(t *testing.T) {
	t.Parallel()

	const idle, poll = 100 * time.Millisecond, 5 * time.Millisecond
	backend := &recordingBackend{personInputAt: time.Now()}
	driver := desktop.New(backend)
	waits := 0
	onWait := func(time.Duration) { waits++ }

	require.NoError(t, driver.WaitForIdle(context.Background(), idle, poll, onWait))
	assert.Equal(t, 1, waits)
	assert.GreaterOrEqual(t, time.Since(backend.personInputAt), idle)

	require.NoError(t, driver.WaitForIdle(context.Background(), idle, poll, onWait))
	assert.Equal(t, 1, waits, "an idle desktop needs no wait")

	backend.personInputAt = time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, driver.WaitForIdle(ctx, time.Hour, poll, onWait), context.DeadlineExceeded)
}

// Only problems a person clears at the computer are worth waiting for; one
// that needs a permission or another setup fails at once.
func TestDiagnosticsAwaitsPerson(t *testing.T) {
	t.Parallel()

	diagnostics := func(codes ...string) desktop.Diagnostics {
		var d desktop.Diagnostics
		for _, code := range codes {
			d.Problems = append(d.Problems, desktop.Problem{Code: code, Message: code})
		}
		return d
	}
	for _, codes := range [][]string{{"screen_locked"}, {"no_session"}, {"other_session"}} {
		assert.True(t, diagnostics(codes...).AwaitsPerson(), codes)
	}
	for _, codes := range [][]string{nil, {"screen_recording"}, {"screen_locked", "accessibility"}, {"service_session"}, {"unsupported"}} {
		assert.False(t, diagnostics(codes...).AwaitsPerson(), codes)
	}
}

func TestDriverOwnedProtectsTitles(t *testing.T) {
	t.Parallel()

	driver := desktop.New(&recordingBackend{})
	driver.ProtectTitles(" · Runbook ", "")
	driver.ProtectApps("Runbook")

	page := desktop.WindowID{Handle: 1, PID: 999999, App: "Google Chrome", Title: "バッチ · Runbook"}
	assert.True(t, driver.Owned(page), "a page with a protected title is owned in any application")
	assert.True(t, driver.OwnedPage(page), "it is owned as a page another application shows")
	assert.False(t, driver.Owned(desktop.WindowID{Handle: 2, PID: 999999, App: "Google Chrome", Title: "Inbox - Mail"}))
	assert.False(t, driver.Owned(desktop.WindowID{Handle: 3, PID: 999999, App: "Google Chrome"}), "a window without a title is nobody's")
	own := desktop.WindowID{Handle: 4, PID: 999999, App: "Runbook", Title: "Settings · Runbook"}
	assert.True(t, driver.Owned(own))
	assert.False(t, driver.OwnedPage(own), "a protected application's own window is not a page another shows")
}

func TestDriverOwnedProtectsApps(t *testing.T) {
	t.Parallel()

	driver := desktop.New(&recordingBackend{})
	driver.ProtectApps(" runbook ", "")

	assert.True(t, driver.Owned(desktop.WindowID{Handle: 1, PID: 999999, App: "Runbook"}), "a protected app is owned whatever its process")
	assert.False(t, driver.Owned(desktop.WindowID{Handle: 2, PID: 999999, App: "TextEdit"}))
	assert.False(t, driver.Owned(desktop.WindowID{Handle: 3}), "a window the system does not name is nobody's")
}

// A button pressed and not released is released by ReleaseHeld, and one
// whose release fails stays pressed for the next ReleaseHeld.
func TestReleaseHeldReleasesWhatStaysPressed(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{failReleases: 2}
	driver := desktop.New(backend)
	require.NoError(t, driver.PressButton(desktop.ButtonLeft))
	require.Error(t, driver.ReleaseButton(desktop.ButtonLeft))
	require.Error(t, driver.ReleaseHeld())
	require.NoError(t, driver.ReleaseHeld())
	require.NoError(t, driver.ReleaseHeld())
	assert.Equal(t, []string{"left down #1", "left up #1", "left up #1", "left up #1"}, backend.events)
}

// Closing the driver releases a button still pressed.
func TestCloseReleasesWhatStaysPressed(t *testing.T) {
	t.Parallel()

	backend := &recordingBackend{}
	driver := desktop.New(backend)
	require.NoError(t, driver.PressButton(desktop.ButtonLeft))
	require.NoError(t, driver.Close())
	assert.Equal(t, []string{"left down #1", "left up #1"}, backend.events)
}

// recordedMarks records the marks a driver shows among its backend's
// input.
type recordedMarks struct {
	backend *recordingBackend
	colors  map[color.RGBA]bool
	closed  bool
}

func (m *recordedMarks) Show(mark desktop.Mark) error {
	m.backend.events = append(m.backend.events, fmt.Sprintf("mark %s %v", mark.Label, mark.Target))
	m.colors[mark.Color] = true
	return nil
}

func (m *recordedMarks) Close() error {
	m.closed = true
	return nil
}

// A driver showing marks marks each action just before it acts, labelled
// with the name it was given: the point of a pointer action, or the pointer
// for one at the pointer, and the focused window for keys and typing, whose
// text no mark shows. Its marks share one color, and close with it.
func TestDriverMarksEachAction(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	backend := &recordingBackend{focus: desktop.WindowID{Handle: 1, Bounds: image.Rect(0, 0, 640, 480)}}
	driver := desktop.New(backend)
	marks := &recordedMarks{backend: backend, colors: map[color.RGBA]bool{}}
	driver.ShowMarks(marks, "post")

	at := image.Pt(100, 50)
	require.NoError(t, driver.Click(ctx, &at, desktop.ButtonLeft, 1, nil))
	require.NoError(t, driver.Click(ctx, nil, desktop.ButtonRight, 2, nil))
	require.NoError(t, driver.Type(ctx, "hunter2\nok"))
	require.NoError(t, driver.PressKeys(ctx, []desktop.Key{desktop.KeyCtrl, "s"}, 1))
	driver.Mark(image.Rect(10, 10, 90, 30), "press")
	driver.Mark(image.Rectangle{}, "press")

	assert.Equal(t, []string{
		"mark post · click (76,26)-(124,74)",
		"move 100,50",
		"left down #1",
		"left up #1",
		"mark post · right click x2 (-17,-16)-(31,32)",
		"right down #1",
		"right up #1",
		"right down #2",
		"right up #2",
		"mark post · type (0,0)-(640,480)",
		"type hunter2",
		"key enter down",
		"key enter up",
		"type ok",
		"mark post · press ctrl+s (0,0)-(640,480)",
		"key ctrl down",
		"key s down",
		"key s up",
		"key ctrl up",
		"mark post · press (10,10)-(90,30)",
	}, backend.events, "an empty target shows no mark")
	assert.Len(t, marks.colors, 1)

	require.NoError(t, driver.Close())
	assert.True(t, marks.closed)
}

// Typing into an element the step focused is marked on the element, until
// input that may move the focus; a drag is marked from end to end.
func TestDriverMarksTheFocusedElement(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	backend := &recordingBackend{focus: desktop.WindowID{Handle: 1, Bounds: image.Rect(0, 0, 640, 480)}}
	driver := desktop.New(backend)
	driver.ShowMarks(&recordedMarks{backend: backend, colors: map[color.RGBA]bool{}}, "post")

	driver.MarkFocus(image.Rect(200, 100, 400, 124))
	require.NoError(t, driver.Type(ctx, "12,000"))
	require.NoError(t, driver.Type(ctx, "円"))
	require.NoError(t, driver.PressKeys(ctx, []desktop.Key{desktop.KeyTab}, 1))
	require.NoError(t, driver.Type(ctx, "next"))
	driver.MarkFocus(image.Rect(200, 140, 400, 164))
	require.NoError(t, driver.Type(ctx, "a\nb"))
	require.NoError(t, driver.Type(ctx, "c"))
	require.NoError(t, driver.Drag(ctx, []image.Point{{X: 30, Y: 30}, {X: 200, Y: 100}}, nil))

	var marked []string
	for _, event := range backend.events {
		if strings.HasPrefix(event, "mark ") {
			marked = append(marked, event)
		}
	}
	assert.Equal(t, []string{
		"mark post · focus (200,100)-(400,124)",
		"mark post · type (200,100)-(400,124)",
		"mark post · type (200,100)-(400,124)",
		"mark post · press tab (200,100)-(400,124)",
		"mark post · type (0,0)-(640,480)",
		"mark post · focus (200,140)-(400,164)",
		"mark post · type (200,140)-(400,164)",
		"mark post · type (0,0)-(640,480)",
		"mark post · drag (6,6)-(224,124)",
	}, marked)
}

// windowBackend is a recording backend that also sends input to one window.
type windowBackend struct {
	recordingBackend
	// off makes the backend one whose system lacks the route.
	off bool
}

func (b *windowBackend) SendsToWindows() bool { return !b.off }

func (b *windowBackend) ClickIn(w desktop.WindowID, x, y, clicks int) error {
	b.events = append(b.events, fmt.Sprintf("click in %d at %d,%d #%d", w.Handle, x, y, clicks))
	return nil
}

func (b *windowBackend) TypeIn(_ context.Context, w desktop.WindowID, text string) error {
	b.events = append(b.events, fmt.Sprintf("type in %d %q", w.Handle, text))
	return nil
}

func (b *windowBackend) KeyIn(w desktop.WindowID, key desktop.Key, modifiers ...desktop.Key) error {
	b.events = append(b.events, fmt.Sprintf("key in %d %v+%s", w.Handle, modifiers, key))
	return nil
}

// Input sent to one window goes through the backend's window route and
// counts as the driver's own, so it is not taken for a person's. A backend
// without the route, or whose system lacks it, sends nothing.
func TestInputToOneWindow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		backend := &windowBackend{}
		driver := desktop.New(backend)
		require.True(t, driver.SendsToWindows())
		w := desktop.WindowID{Handle: 7}
		before := time.Now()
		time.Sleep(time.Second)
		require.NoError(t, driver.ClickIn(w, image.Pt(10, 20), 2))
		require.NoError(t, driver.TypeIn(t.Context(), w, "hello"))
		require.NoError(t, driver.PressKeysIn(t.Context(), w, []desktop.Key{desktop.KeyShift, desktop.KeyTab}, 2))
		assert.Equal(t, []string{
			"click in 7 at 10,20 #2", `type in 7 "hello"`, "key in 7 [shift]+tab", "key in 7 [shift]+tab",
		}, backend.events)
		assert.True(t, driver.InputSentAt().After(before))

		for _, without := range []desktop.Backend{&recordingBackend{}, &windowBackend{off: true}} {
			driver := desktop.New(without)
			assert.False(t, driver.SendsToWindows())
			assert.ErrorIs(t, driver.ClickIn(w, image.Pt(1, 1), 1), desktop.ErrWindowInput)
			assert.ErrorIs(t, driver.TypeIn(t.Context(), w, "x"), desktop.ErrWindowInput)
			assert.ErrorIs(t, driver.PressKeysIn(t.Context(), w, []desktop.Key{desktop.KeyEnter}, 1), desktop.ErrWindowInput)
		}
	})
}
