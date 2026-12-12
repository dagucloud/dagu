// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package computer

import (
	"context"
	"errors"
	"image"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/desktop"
	"github.com/dagucloud/dagu/v2/internal/llm/computeruse"
)

// A step that does not hold the desktop works in the background: it reads
// the elements of its application's windows wherever they are, behind
// another application's or covered by one, has elements perform their
// patterns, and waits, but sends no pointer or key input and moves no
// window or the focus, so it runs beside a person and beside steps working
// in other applications, and waits for no person. Its reads go to its own
// window in place of the window in front: the one reach chose last. An
// operation that needs more takes the desktop; see takeDesktop. On a host
// that sends input to one window, an act's plain clicks, typing and keys
// go to its own window where it is; see ownInput.

// reach makes a window of app the one the step reads, preferring one
// titled title: without the desktop, the window where it is, once the step
// holds app. A window the step cannot read where it is, one minimized, not
// open, or of an application it does not know, takes the desktop, and the
// read goes to the window in front, which the step may then bring forward.
func (r *run) reach(ctx context.Context, app, title string) error {
	if r.lease != nil {
		return nil
	}
	if app == "" {
		return r.takeDesktop(ctx, app)
	}
	// The window is chosen once the step holds app, which another step may
	// have changed meanwhile.
	if err := r.takeApp(ctx, app); err != nil {
		return err
	}
	target := r.recordedWindow(app, title)
	if target == nil || target.Minimized {
		return r.takeDesktop(ctx, app)
	}
	own := r.dialogOver(*target, app, title)
	r.own = &own
	return nil
}

// dialogOver returns the window of target's application in front of its
// others when it is a dialog that holds target, which bringing target
// forward would leave in front of it, or else target itself.
func (r *run) dialogOver(target desktop.WindowID, app, title string) desktop.WindowID {
	for _, w := range r.driver.Windows() {
		if w.PID != target.PID || w.Minimized || r.driver.Owned(w) {
			continue
		}
		if w.Handle == target.Handle {
			return target
		}
		if front, err := r.elements.InWindow(w).FrontWindow(); err == nil && r.dialogHolds(front, &target, app, title) {
			return w
		}
		return target
	}
	return target
}

// ownRead names the window reads go to: the one in front while the step
// holds the desktop, scoped false, and its own window while it does not.
func (r *run) ownRead() (w desktop.WindowID, scoped bool, err error) {
	switch {
	case r.lease != nil:
		return desktop.WindowID{}, false, nil
	case r.own == nil:
		return desktop.WindowID{}, false, desktop.ErrNoWindow
	}
	return *r.own, true, nil
}

// working names the window the step works in now: the one in front while
// it holds the desktop, and its own while it does not.
func (r *run) working() desktop.WindowID {
	if r.lease == nil && r.own != nil {
		return *r.own
	}
	return r.driver.FocusedWindow()
}

// appAt names the application an action at a display position lands in:
// the one whose window is there while the step holds the desktop, and its
// own window's while it does not, whatever covers that window.
func (r *run) appAt(at image.Point) string {
	if r.lease == nil && r.own != nil {
		return r.own.App
	}
	return r.driver.WindowAt(at).App
}

// reachAct makes the window of the application the step works in the one
// an act looks at and reads, where it is, when the host reads elements,
// which an act needs to work a window it cannot point at. Otherwise the act
// holds the desktop from its first look, as it does once an action needs
// the pointer or the keyboard; see actLoop.takeScreen.
func (r *run) reachAct(ctx context.Context) error {
	if r.lease != nil {
		return nil
	}
	if _, err := r.elementsIfAvailable(); err != nil {
		return r.takeDesktop(ctx, r.homeApp())
	}
	return r.reach(ctx, r.homeApp(), "")
}

// ownInput names the window the step sends pointer and key input to where
// the window is, in place of the desktop: its own window, as the system
// lists it now, while the step does not hold the desktop and the host
// sends input to one window. Input sent there moves neither the pointer nor
// the application in front, so it waits for no person.
func (r *run) ownInput() (desktop.WindowID, bool) {
	if r.lease != nil || r.own == nil || r.ownInputOff || !r.driver.SendsToWindows() {
		return desktop.WindowID{}, false
	}
	for _, w := range r.driver.Windows() {
		if w.Handle == r.own.Handle {
			// A window that became one the step may not operate, as a page
			// whose title turned protected, takes no input.
			return w, !w.Minimized && !w.Bounds.Empty() && !r.offLimits(w)
		}
	}
	return desktop.WindowID{}, false
}

// sendsToOwn reports an action the step sends to its own window where the
// window is: a plain left click or double click inside it where no other
// window of its application covers it, typing, and keys. A chord with the command key stays with the desktop, since an
// application runs a menu's shortcut only while it is active, and so does
// every other action. at is where a pointer action lands, in display
// pixels.
func (r *run) sendsToOwn(action computeruse.Action, at *image.Point) bool {
	own, ok := r.ownInput()
	if !ok || action.ElementID != "" {
		return false
	}
	switch action.Kind { //nolint:exhaustive // Every other kind needs the desktop.
	case computeruse.KindClick:
		button, err := desktop.ParseButton(action.Button)
		if err != nil || button != desktop.ButtonLeft || len(action.Modifiers) != 0 || action.Count > 2 || at == nil || !at.In(own.Bounds) {
			return false
		}
		// Another window of the same application over the position is the
		// one the model saw there, which the click would not reach; another
		// application's is not shown to the model.
		top := r.driver.WindowAt(*at)
		return top.Handle == own.Handle || top.PID != own.PID
	case computeruse.KindType:
		return true
	case computeruse.KindKey:
		keys, err := desktop.ParseKeys(action.Keys)
		return err == nil && len(keys) > 0 && !slices.Contains(keys, desktop.KeyMeta)
	}
	return false
}

// errOwnInput answers an action for the desktop that reached the step
// while it holds none, as when its window closed after the act chose to
// send the action there.
var errOwnInput = errors.New("the window the action was for is gone or changed, so the action was not run; look at the window as it is now")

// settledWindows lists the windows whose opening and closing the step lets
// settle before it reads elements: every window while it holds the desktop,
// and only its own application's while it reads its own window, so steps
// working in other applications do not hold its reads back.
func (r *run) settledWindows() []desktop.WindowID {
	windows := r.driver.Windows()
	if r.lease != nil || r.own == nil {
		return windows
	}
	return slices.DeleteFunc(windows, func(w desktop.WindowID) bool { return w.PID != r.own.PID })
}

// routedElements reads the window in front while the step holds the
// desktop, and the step's own window while it does not; see ownRead.
type routedElements struct {
	desktop.Elements
	own func() (desktop.WindowID, bool, error)
}

func (e *routedElements) reader() (desktop.Elements, error) {
	w, scoped, err := e.own()
	if err != nil || !scoped {
		return e.Elements, err
	}
	return e.Elements.InWindow(w), nil //nolint:staticcheck // The wrapped reader, so an InWindow added to this type cannot recurse here.
}

func (e *routedElements) FrontWindow() (desktop.Element, error) {
	els, err := e.reader()
	if err != nil {
		return desktop.Element{}, err
	}
	return els.FrontWindow()
}

func (e *routedElements) Find(sel desktop.Selector) ([]desktop.Element, error) {
	els, err := e.reader()
	if err != nil {
		return nil, err
	}
	return els.Find(sel)
}

func (e *routedElements) Outline(window desktop.Element, limit int) ([]desktop.Element, error) {
	els, err := e.reader()
	if err != nil {
		return nil, err
	}
	return els.Outline(window, limit)
}

func (e *routedElements) Rows(ctx context.Context, container desktop.Selector, columns []string, maxRows int) ([][]string, error) {
	els, err := e.reader()
	if err != nil {
		return nil, err
	}
	return els.Rows(ctx, container, columns, maxRows)
}

func (e *routedElements) At(x, y int) (desktop.Element, error) {
	els, err := e.reader()
	if err != nil {
		return desktop.Element{}, err
	}
	return els.At(x, y)
}

func (e *routedElements) Focused() (desktop.Element, error) {
	els, err := e.reader()
	if err != nil {
		return desktop.Element{}, err
	}
	return els.Focused()
}

func (e *routedElements) Focus(target desktop.Element) error {
	els, err := e.reader()
	if err != nil {
		return err
	}
	return els.Focus(target)
}

func (e *routedElements) Apply(target desktop.Element, pattern desktop.Pattern, value string) error {
	els, err := e.reader()
	if err != nil {
		return err
	}
	return els.Apply(target, pattern, value)
}

// pauseClock stops the operation's working time while the step waits for
// something that is not its own work, until the returned function.
func (r *run) pauseClock() func() {
	if r.clock == nil {
		return func() {}
	}
	r.clock.pause()
	return r.clock.resume
}
