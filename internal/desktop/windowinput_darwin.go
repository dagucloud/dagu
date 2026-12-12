// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// Input sent to one window where it is: behind another application's, with
// the pointer, the keyboard focus and the front application left to the
// person. The window server routes an event posted to a process by the
// window number it carries, and a record posted to that process alone makes
// its application take the event as an active one would.
//
//	person's app (front, key)        target app (behind)
//	        |                               ^
//	        |  nothing is sent here         |  focus record, then events
//	        v                               |  stamped with pid and window
//	  window server  -----------------------+
//
// The functions are private to the system and resolved by name, so a macOS
// release that lacks one leaves this route unavailable and the caller with
// the desktop-wide one.

const skyLightPath = "/System/Library/PrivateFrameworks/SkyLight.framework/SkyLight"

const (
	// eventSourceHIDSystemState builds events from the hardware's state.
	eventSourceHIDSystemState = 1
	// eventRecordSize is the length of a record SLPSPostEventRecordTo takes.
	eventRecordSize = 0xF8
	// appKitDefinedEvent is the event type of an activation record, whose
	// subtype says activated or deactivated.
	appKitDefinedEvent  = 0x0D
	subtypeActivated    = 0x01
	subtypeDeactivated  = 0x02
	mouseSubtypeTouch   = 3
	fieldMouseNumber    = 0
	fieldMouseButton    = 3
	fieldMouseSubtype   = 7
	fieldTargetProcess  = 40
	fieldWindowNumber   = 51
	fieldClickGroup     = 58
	fieldWindowUnder    = 91
	fieldWindowHandling = 92
)

// Pauses of a click sent to a window. The application takes the activation
// record, tracks the pointer and tells two gestures apart only when each
// has had its turn.
const (
	activationSettle = 50 * time.Millisecond
	moveSettle       = 15 * time.Millisecond
	pressGap         = time.Millisecond
	primerSettle     = 100 * time.Millisecond
	multiClickGap    = 80 * time.Millisecond
)

// processSerial is the window server's name for a process.
type processSerial [8]byte

// Window input functions, nil where the system lacks them.
var (
	cgEventSourceCreate         func(state int32) uintptr
	slEventPostToPid            func(pid int32, event uintptr)
	slEventSetIntegerValueField func(event uintptr, field uint32, value int64)
	cgEventSetWindowLocation    func(event uintptr, x, y float64)
	cgsMainConnectionID         func() uint32
	slsGetWindowOwner           func(connection, window uint32, owner *uint32) int32
	slsGetConnectionPSN         func(connection uint32, serial *processSerial) int32
	slpsPostEventRecordTo       func(serial *processSerial, record *byte) int32
	slpsGetFrontProcess         func(serial *processSerial) int32
	getProcessPID               func(serial *processSerial, pid *int32) int32
	// slEventSetAuthenticationMessage is missing on releases that ask for
	// no mark on an event.
	slEventSetAuthenticationMessage func(event, message uintptr)
)

var (
	windowInputOnce sync.Once
	windowInputOK   bool
)

// loadWindowInput resolves the functions window input needs and reports
// whether all of them are there.
func loadWindowInput() bool {
	windowInputOnce.Do(func() {
		if _, err := purego.Dlopen(skyLightPath, purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
			return
		}
		for name, bound := range map[string]any{
			"CGEventSourceCreate":         &cgEventSourceCreate,
			"SLEventPostToPid":            &slEventPostToPid,
			"SLEventSetIntegerValueField": &slEventSetIntegerValueField,
			"CGEventSetWindowLocation":    &cgEventSetWindowLocation,
			"CGSMainConnectionID":         &cgsMainConnectionID,
			"SLSGetWindowOwner":           &slsGetWindowOwner,
			"SLSGetConnectionPSN":         &slsGetConnectionPSN,
			"SLPSPostEventRecordTo":       &slpsPostEventRecordTo,
			"_SLPSGetFrontProcess":        &slpsGetFrontProcess,
			"GetProcessPID":               &getProcessPID,
		} {
			symbol, err := purego.Dlsym(purego.RTLD_DEFAULT, name)
			if err != nil || symbol == 0 {
				return
			}
			purego.RegisterFunc(bound, symbol)
		}
		if symbol, err := purego.Dlsym(purego.RTLD_DEFAULT, "SLEventSetAuthenticationMessage"); err == nil && symbol != 0 {
			purego.RegisterFunc(&slEventSetAuthenticationMessage, symbol)
		}
		windowInputOK = marksEvents()
	})
	return windowInputOK
}

// frontProcess is the process the window server has in front, or 0.
func frontProcess() int32 {
	var serial processSerial
	var pid int32
	if slpsGetFrontProcess(&serial) != 0 || getProcessPID(&serial, &pid) != 0 {
		return 0
	}
	return pid
}

// windowProcess is the window server's name for the process that owns a
// window.
func windowProcess(w WindowID) (processSerial, bool) {
	var serial processSerial
	var owner uint32
	number := uint32(w.Handle) //nolint:gosec // window numbers fit 32 bits
	if slsGetWindowOwner(cgsMainConnectionID(), number, &owner) != 0 || slsGetConnectionPSN(owner, &serial) != 0 {
		return serial, false
	}
	return serial, true
}

// activationRecord tells an application it became active for a window,
// without the window server changing the front process.
func activationRecord(window uint32) [eventRecordSize]byte {
	var record [eventRecordSize]byte
	record[0x04] = eventRecordSize
	record[0x08] = appKitDefinedEvent
	binary.LittleEndian.PutUint32(record[0x3C:], window)
	record[0x8A] = subtypeActivated
	return record
}

// SendsToWindows reports whether this release of macOS has the functions
// window input needs.
func (b *darwinBackend) SendsToWindows() bool { return loadWindowInput() }

// ClickIn clicks the left button at a position in a window where the
// window is, moving neither the pointer nor the front application. The
// position is in screenshot pixels. It returns ErrWindowInput where the
// system offers no such route.
func (b *darwinBackend) ClickIn(w WindowID, x, y, clicks int) error {
	if !loadWindowInput() || !w.Known() || w.PID == 0 {
		return ErrWindowInput
	}
	serial, ok := windowProcess(w)
	if !ok {
		return ErrWindowInput
	}
	record := activationRecord(uint32(w.Handle)) //nolint:gosec // window numbers fit 32 bits
	if status := slpsPostEventRecordTo(&serial, &record[0]); status != 0 {
		return fmt.Errorf("%w: activation record status %d", ErrWindowInput, status)
	}
	time.Sleep(activationSettle)

	at := b.toPoints(x, y)
	origin := b.toPoints(w.Bounds.Min.X, w.Bounds.Min.Y)
	local := cgPoint{X: at.X - origin.X, Y: at.Y - origin.Y}
	away := cgPoint{X: -1, Y: -1}
	click := windowClick{pid: int32(w.PID), window: int64(w.Handle), group: int64(time.Now().Nanosecond())} //nolint:gosec // process ids and window numbers fit
	source := cgEventSourceCreate(eventSourceHIDSystemState)
	if source != 0 {
		defer cfRelease(source)
	}
	click.source = source

	// A press away from every control opens the gate applications keep on
	// input they did not see a person start.
	steps := []windowClickStep{
		{eventMouseMoved, at, local, 2, 0, moveSettle},
		{eventLeftMouseDown, away, away, 1, 1, pressGap},
		{eventLeftMouseUp, away, away, 2, 1, primerSettle},
	}
	for n := 1; n <= max(clicks, 1); n++ {
		steps = append(steps,
			windowClickStep{eventLeftMouseDown, at, local, 3, int64(n), pressGap},
			windowClickStep{eventLeftMouseUp, at, local, 3, int64(n), multiClickGap})
	}
	// Every event is made before the first is sent, so a press is never
	// left without its release.
	events := make([]uintptr, 0, len(steps))
	defer func() {
		for _, event := range events {
			cfRelease(event)
		}
	}()
	for _, step := range steps {
		event := click.event(step)
		if event == 0 {
			return fmt.Errorf("%w: no pointer event for the window", ErrWindowInput)
		}
		events = append(events, event)
	}
	for i, event := range events {
		slEventPostToPid(click.pid, event)
		if i < len(events)-1 {
			time.Sleep(steps[i].pause)
		}
	}
	return nil
}

// windowClickStep is one event of a click and the pause after it.
type windowClickStep struct {
	eventType uint32
	at, local cgPoint
	// number is the event's place in the gesture and state its click count.
	number, state int64
	pause         time.Duration
}

// windowClick makes the events of one click for a window's process.
type windowClick struct {
	source uintptr
	pid    int32
	window int64
	// group ties the events of the click together.
	group int64
}

// event makes one event of the click, or returns zero.
func (c windowClick) event(step windowClickStep) uintptr {
	event := cgEventCreateMouseEvent(c.source, step.eventType, step.at, mouseButtonLeft)
	if event == 0 {
		return 0
	}
	for field, value := range map[uint32]int64{
		fieldMouseNumber: step.number, mouseEventClickState: step.state, fieldMouseButton: mouseButtonLeft, fieldMouseSubtype: mouseSubtypeTouch,
		fieldTargetProcess: int64(c.pid), fieldWindowNumber: c.window, fieldWindowUnder: c.window, fieldWindowHandling: c.window,
		fieldClickGroup: c.group,
	} {
		slEventSetIntegerValueField(event, field, value)
	}
	cgEventSetWindowLocation(event, step.local.X, step.local.Y)
	// An event built from the hardware's state carries the modifiers a
	// person holds.
	cgEventSetFlags(event, 0)
	return event
}

// Pauses of keys sent to a window. An application drops a key record that
// arrives while it still handles the one before, and a press whose release
// follows at once.
const (
	keyRecordSettle = 120 * time.Millisecond
	keyWindowWait   = 400 * time.Millisecond
	keyWindowPoll   = 40 * time.Millisecond
	keyGap          = 8 * time.Millisecond
	// windowTextChunk is how many UTF-16 units one key event sent to a
	// window carries.
	windowTextChunk = 16
	keyCodeReturn   = 0x24
	keyCodeTab      = 0x30
)

// keyWindowNumber is the number of the window an application sends keys
// to, zero when it has none, and whether one of its elements has the
// keyboard focus. known is false when the application did not say.
func keyWindowNumber(app uintptr) (number uint32, focused, known bool) {
	var window uintptr
	switch axUIElementCopyAttributeValue(app, cfName("AXFocusedWindow"), &window) {
	case axErrorSuccess:
		known = window == 0
		if window != 0 {
			// A window whose number cannot be read cannot be given the
			// keyboard back either.
			number = axWindowNumber(window)
			known = number != 0
			cfRelease(window)
		}
	case axErrorNoValue:
		known = true
	}
	if element := axCopy(app, "AXFocusedUIElement"); element != 0 {
		focused = true
		cfRelease(element)
	}
	return number, focused, known
}

// keyRecord tells an application one of its windows gains or loses the
// keyboard, as a press on it would.
func keyRecord(window uint32, kind byte) [eventRecordSize]byte {
	var record [eventRecordSize]byte
	record[0x04] = eventRecordSize
	record[0x08] = kind
	record[0x3A] = 0x10
	binary.LittleEndian.PutUint32(record[0x3C:], window)
	for i := 0x20; i < 0x30; i++ {
		record[i] = 0xFF
	}
	return record
}

// moveKeyWindow has an application move the keyboard from one of its
// windows to another, its process alone being told.
func moveKeyWindow(serial *processSerial, from, to uint32) bool {
	if from != 0 && from != to {
		lost := activationRecord(from)
		lost[0x8A] = subtypeDeactivated
		if slpsPostEventRecordTo(serial, &lost[0]) != 0 {
			return false
		}
		time.Sleep(keyRecordSettle)
	}
	gained := activationRecord(to)
	if slpsPostEventRecordTo(serial, &gained[0]) != 0 {
		return false
	}
	time.Sleep(keyRecordSettle)
	for _, kind := range []byte{0x01, 0x02} {
		record := keyRecord(to, kind)
		if slpsPostEventRecordTo(serial, &record[0]) != 0 {
			return false
		}
	}
	return true
}

// awaitKeyWindow waits until an application sends keys to a window.
func awaitKeyWindow(app uintptr, window uint32) bool {
	for deadline := time.Now().Add(keyWindowWait); ; time.Sleep(keyWindowPoll) {
		if now, _, _ := keyWindowNumber(app); now == window {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
	}
}

// takeKeys makes a window the one its application sends keys to, where the
// window is, and returns what gives the keys back to the window that had
// them. Keys posted to a process go to its key window, so one that cannot
// be made key gets none.
func (b *darwinBackend) takeKeys(w WindowID) (giveBack func() error, err error) {
	if !loadWindowInput() || !w.Known() || w.PID == 0 || w.Minimized {
		return nil, ErrWindowInput
	}
	serial, ok := windowProcess(w)
	if !ok {
		return nil, ErrWindowInput
	}
	app := axUIElementCreateApplication(int32(w.PID)) //nolint:gosec // process ids fit 32 bits
	if app == 0 {
		return nil, ErrWindowInput
	}
	target := uint32(w.Handle) //nolint:gosec // window numbers fit 32 bits
	before, focused, known := keyWindowNumber(app)
	if !known {
		// The keyboard could not be given back to a window nobody named.
		cfRelease(app)
		return nil, fmt.Errorf("%w: the application does not say which window has its keyboard", ErrWindowInput)
	}
	if before == target && focused {
		cfRelease(app)
		return func() error { return nil }, nil
	}
	// giveKeysBack returns the keyboard to the window that had it. The
	// application moves it a moment after it is told to, and keys sent
	// before then would follow it.
	giveKeysBack := func() error {
		if before == 0 || before == target {
			return nil
		}
		if !moveKeyWindow(&serial, target, before) || !awaitKeyWindow(app, before) {
			return errors.New("the application's keyboard did not go back to the window that had it")
		}
		return nil
	}
	for range 2 {
		if !moveKeyWindow(&serial, before, target) {
			break
		}
		if awaitKeyWindow(app, target) {
			return func() error {
				defer cfRelease(app)
				return giveKeysBack()
			}, nil
		}
	}
	// The application may have been told to move the keyboard, so it is
	// told to move it back.
	defer cfRelease(app)
	return nil, errors.Join(fmt.Errorf("%w: the window did not take the keyboard", ErrWindowInput), giveKeysBack())
}

// TypeIn types text into a window where the window is; see ClickIn. An
// error other than ErrWindowInput comes once some of the text may have
// been sent.
func (b *darwinBackend) TypeIn(ctx context.Context, w WindowID, text string) (err error) {
	giveBack, err := b.takeKeys(w)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, giveBack()) }()
	keys := windowKeys{pid: int32(w.PID), source: cgEventSourceCreate(eventSourceHIDSystemState)} //nolint:gosec // process ids fit 32 bits
	if keys.source != 0 {
		defer cfRelease(keys.source)
	}
	// A character is never split between two events.
	var units []uint16
	flush := func() error {
		if len(units) == 0 {
			return nil
		}
		err := keys.press(0, 0, units)
		units = units[:0]
		return err
	}
	for _, r := range strings.ReplaceAll(text, "\r\n", "\n") {
		// A step that ends stops typing; what was sent stays sent.
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		switch r {
		case '\n', '\r':
			if err = flush(); err == nil {
				err = keys.press(keyCodeReturn, 0, nil)
			}
		case '\t':
			if err = flush(); err == nil {
				err = keys.press(keyCodeTab, 0, nil)
			}
		default:
			if len(units)+max(utf16.RuneLen(r), 1) > windowTextChunk {
				err = flush()
			}
			units = utf16.AppendRune(units, r)
		}
		if err != nil {
			return err
		}
	}
	err = flush()
	time.Sleep(keyRecordSettle)
	return err
}

// KeyIn presses a key with modifiers held in a window where the window
// is; see ClickIn.
func (b *darwinBackend) KeyIn(w WindowID, key Key, modifiers ...Key) (err error) {
	code, shift, err := keyCode(key)
	if err != nil {
		return err
	}
	var flags uint64
	if shift {
		flags |= flagShift
	}
	for _, m := range modifiers {
		flag, ok := modifierFlags[m]
		if !ok {
			// A held key that is no modifier rides on no flag.
			return fmt.Errorf("%w: %s cannot be held", ErrWindowInput, m)
		}
		flags |= flag
	}
	giveBack, err := b.takeKeys(w)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, giveBack()) }()
	keys := windowKeys{pid: int32(w.PID), source: cgEventSourceCreate(eventSourceHIDSystemState)} //nolint:gosec // process ids fit 32 bits
	if keys.source != 0 {
		defer cfRelease(keys.source)
	}
	err = keys.press(code, flags, nil)
	time.Sleep(keyRecordSettle)
	return err
}

// windowKeys posts key events to a window's process.
type windowKeys struct {
	source uintptr
	pid    int32
}

// press sends a key down and up. The modifiers ride on the key's own
// events as flags, and the release carries no Command: an application that
// sees Command on it repeats the key.
func (k windowKeys) press(code uint16, flags uint64, text []uint16) error {
	// Both events are made before the press is sent, so it is never left
	// without its release.
	var events [2]uintptr
	for i, down := range []bool{true, false} {
		event := cgEventCreateKeyboardEvent(k.source, code, down)
		if event == 0 {
			if i > 0 {
				cfRelease(events[0])
			}
			return errors.New("create a key event for the window")
		}
		if len(text) > 0 {
			cgEventKeyboardSetUnicodeString(event, uintptr(len(text)), &text[0])
		}
		if down {
			cgEventSetFlags(event, flags)
		} else {
			cgEventSetFlags(event, flags&^flagCommand)
		}
		authenticate(event, k.pid)
		events[i] = event
	}
	for _, event := range events {
		slEventPostToPid(k.pid, event)
		cfRelease(event)
		time.Sleep(keyGap)
	}
	return nil
}

// authenticate marks an event as one the window server may deliver to a
// process as live input, on the releases that ask for the mark.
func authenticate(event uintptr, pid int32) {
	if slEventSetAuthenticationMessage == nil {
		return
	}
	class := objc.GetClass("SLSEventAuthenticationMessage")
	selector := objc.RegisterName("messageWithEventRecord:pid:version:")
	if class == 0 || !objc.Send[bool](objc.ID(class), objc.RegisterName("respondsToSelector:"), selector) {
		return
	}
	record := eventRecord(event)
	if record == 0 {
		return
	}
	if message := objc.ID(class).Send(selector, record, pid, uint32(0)); message != 0 {
		slEventSetAuthenticationMessage(event, uintptr(message))
	}
}

// eventRecordOffset is where an event holds the window server's record:
// after the object's header and a 32-bit field, aligned to a pointer.
const eventRecordOffset = 24

// eventRecord is the window server's record inside an event.
func eventRecord(event uintptr) uintptr {
	return *(*uintptr)(unsafe.Add(unsafe.Pointer(nil), event+eventRecordOffset)) //nolint:gosec,govet // reads a field of a system object
}

// marksEvents reports whether events can be marked as the releases that
// ask for the mark need: a release that asks for none passes, and one that
// asks for it passes only when a mark can be made for an event, so keys
// are never sent unmarked to be dropped.
func marksEvents() bool {
	if slEventSetAuthenticationMessage == nil {
		return true
	}
	class := objc.GetClass("SLSEventAuthenticationMessage")
	selector := objc.RegisterName("messageWithEventRecord:pid:version:")
	if class == 0 || !objc.Send[bool](objc.ID(class), objc.RegisterName("respondsToSelector:"), selector) {
		return true
	}
	event := cgEventCreateKeyboardEvent(0, 0, true)
	if event == 0 {
		return false
	}
	defer cfRelease(event)
	record := eventRecord(event)
	return record != 0 && objc.ID(class).Send(selector, record, int32(os.Getpid()), uint32(0)) != 0 //nolint:gosec // process ids fit 32 bits
}
