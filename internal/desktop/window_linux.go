// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package desktop

import (
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"log"
	"slices"
	"strings"
	"sync"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

const (
	// maxProperty is the most of a window property read, in 4-byte units.
	maxProperty = 1 << 14
	// sourcePager tells the window manager a request comes from a tool a
	// person works with, which it follows without holding back the focus.
	sourcePager = 2
	stateAdd    = 1
	// maxWindowDepth bounds the walk from a window up to the root.
	maxWindowDepth = 16
)

// x11Display is a connection to an X server and what it says of its windows
// by the Extended Window Manager Hints.
type x11Display struct {
	conn   *xgb.Conn
	setup  *xproto.SetupInfo
	screen *xproto.ScreenInfo
	root   xproto.Window

	mu    sync.Mutex
	atoms map[string]xproto.Atom
}

func openDisplay() (*x11Display, error) {
	// The library prints what it also returns.
	xgb.Logger = log.New(io.Discard, "", 0)
	conn, err := xgb.NewConn()
	if err != nil {
		return nil, fmt.Errorf("open the X display: %w", err)
	}
	go discardEvents(conn)
	setup := xproto.Setup(conn)
	screen := setup.DefaultScreen(conn)
	d := &x11Display{conn: conn, setup: setup, screen: screen, root: screen.Root, atoms: map[string]xproto.Atom{}}
	// The caller learns from Check that the extension is missing.
	_ = xtest.Init(conn)
	return d, nil
}

// discardEvents reads the events of conn until it closes. The server sends
// some that no client asked for, as when the keyboard layout changes, and the
// library reads no more replies while its queue of events is full.
func discardEvents(conn *xgb.Conn) {
	for {
		if event, err := conn.WaitForEvent(); event == nil && err == nil {
			return
		}
	}
}

func (d *x11Display) hasExtension(name string) bool {
	reply, err := xproto.QueryExtension(d.conn, uint16(len(name)), name).Reply() //nolint:gosec // extension names are short
	return err == nil && reply.Present
}

func (d *x11Display) atom(name string) xproto.Atom {
	d.mu.Lock()
	defer d.mu.Unlock()
	if atom, ok := d.atoms[name]; ok {
		return atom
	}
	reply, err := xproto.InternAtom(d.conn, false, uint16(len(name)), name).Reply() //nolint:gosec // atom names are short
	if err != nil {
		return xproto.AtomNone
	}
	d.atoms[name] = reply.Atom
	return reply.Atom
}

func (d *x11Display) property(w xproto.Window, name string) []byte {
	reply, err := xproto.GetProperty(d.conn, false, w, d.atom(name), xproto.GetPropertyTypeAny, 0, maxProperty).Reply()
	if err != nil {
		return nil
	}
	return reply.Value
}

// numbers reads a property of 32-bit values.
func (d *x11Display) numbers(w xproto.Window, name string) []uint32 {
	data := d.property(w, name)
	out := make([]uint32, len(data)/4)
	for i := range out {
		out[i] = binary.LittleEndian.Uint32(data[i*4:])
	}
	return out
}

func (d *x11Display) windowsProperty(w xproto.Window, name string) []xproto.Window {
	numbers := d.numbers(w, name)
	out := make([]xproto.Window, len(numbers))
	for i, n := range numbers {
		out[i] = xproto.Window(n)
	}
	return out
}

func (d *x11Display) hasAtom(w xproto.Window, property, value string) bool {
	return slices.Contains(d.numbers(w, property), uint32(d.atom(value)))
}

// Windows lists the windows the window manager manages.
func (d *x11Display) Windows() []WindowID {
	var out []WindowID
	for _, w := range slices.Backward(d.windowsProperty(d.root, "_NET_CLIENT_LIST_STACKING")) {
		if d.hasAtom(w, "_NET_WM_WINDOW_TYPE", "_NET_WM_WINDOW_TYPE_DESKTOP") || d.hasAtom(w, "_NET_WM_WINDOW_TYPE", "_NET_WM_WINDOW_TYPE_DOCK") {
			continue
		}
		if id := d.windowID(w); id.Title != "" {
			out = append(out, id)
		}
	}
	return out
}

// ReachableWindows lists the windows on the screen, those menus and
// tooltips open past the window manager included.
func (d *x11Display) ReachableWindows() []WindowID {
	tree, err := xproto.QueryTree(d.conn, d.root).Reply()
	if err != nil {
		return nil
	}
	managed := map[xproto.Window]xproto.Window{}
	for _, w := range d.windowsProperty(d.root, "_NET_CLIENT_LIST") {
		managed[d.topLevel(w)] = w
	}
	screen := image.Rect(0, 0, int(d.screen.WidthInPixels), int(d.screen.HeightInPixels))
	var out []WindowID
	for _, top := range slices.Backward(tree.Children) {
		attributes, err := xproto.GetWindowAttributes(d.conn, top).Reply()
		if err != nil || attributes.MapState != xproto.MapStateViewable || attributes.Class != xproto.WindowClassInputOutput {
			continue
		}
		w, ok := managed[top]
		if !ok {
			w = top
		}
		if id := d.windowID(w); id.Bounds.Overlaps(screen) {
			out = append(out, id)
		}
	}
	return out
}

func (d *x11Display) FocusedWindow() WindowID {
	active := d.windowsProperty(d.root, "_NET_ACTIVE_WINDOW")
	if len(active) == 0 || active[0] == xproto.WindowNone {
		return WindowID{}
	}
	return d.windowID(active[0])
}

func (d *x11Display) WindowAt(x, y int) WindowID {
	for _, w := range d.ReachableWindows() {
		if image.Pt(x, y).In(w.Bounds) {
			return w
		}
	}
	return WindowID{}
}

func (d *x11Display) Raise(w WindowID) error {
	if !w.Known() {
		return nil
	}
	return d.ask(w, "_NET_ACTIVE_WINDOW", sourcePager, xproto.TimeCurrentTime, 0)
}

func (d *x11Display) Maximize(w WindowID) (bool, error) {
	const vertical, horizontal = "_NET_WM_STATE_MAXIMIZED_VERT", "_NET_WM_STATE_MAXIMIZED_HORZ"
	window := xproto.Window(w.Handle) //nolint:gosec // an X window id has 32 bits
	if !w.Known() || len(d.property(window, "WM_TRANSIENT_FOR")) > 0 ||
		!d.hasAtom(window, "_NET_WM_ALLOWED_ACTIONS", "_NET_WM_ACTION_MAXIMIZE_VERT") ||
		(d.hasAtom(window, "_NET_WM_STATE", vertical) && d.hasAtom(window, "_NET_WM_STATE", horizontal)) {
		return false, nil
	}
	if err := d.ask(w, "_NET_WM_STATE", stateAdd, uint32(d.atom(vertical)), uint32(d.atom(horizontal))); err != nil {
		return false, err
	}
	return true, nil
}

// ask sends the window manager a request about a window.
func (d *x11Display) ask(w WindowID, message string, data ...uint32) error {
	event := xproto.ClientMessageEvent{
		Format: 32,
		Window: xproto.Window(w.Handle), //nolint:gosec // an X window id has 32 bits
		Type:   d.atom(message),
		Data:   xproto.ClientMessageDataUnionData32New(append(data, make([]uint32, 5-len(data))...)),
	}
	const mask = xproto.EventMaskSubstructureNotify | xproto.EventMaskSubstructureRedirect
	if err := xproto.SendEventChecked(d.conn, false, d.root, mask, string(event.Bytes())).Check(); err != nil {
		return fmt.Errorf("ask the window manager for %s: %w", message, err)
	}
	return nil
}

// windowID names a window. App is the class the application gives its
// windows, or its process's name when it gives none.
func (d *x11Display) windowID(w xproto.Window) WindowID {
	id := WindowID{Handle: uint64(w)}
	id.Title = string(d.property(w, "_NET_WM_NAME"))
	if id.Title == "" {
		id.Title = string(d.property(w, "WM_NAME"))
	}
	if pid := d.numbers(w, "_NET_WM_PID"); len(pid) > 0 {
		id.PID = pid[0]
	}
	// WM_CLASS holds an instance name and a class, each ended by a zero.
	if parts := strings.Split(string(d.property(w, "WM_CLASS")), "\x00"); len(parts) > 1 {
		id.App = parts[1]
	}
	if id.App == "" {
		id.App = processName(id.PID)
	}
	id.Minimized = d.hasAtom(w, "_NET_WM_STATE", "_NET_WM_STATE_HIDDEN")
	client, err := d.client(w)
	if err != nil {
		return id
	}
	id.Bounds = client
	// The window manager's borders belong to the frame, and the shadow an
	// application draws around itself does not. Both are given as left,
	// right, top, and bottom.
	if e := d.numbers(w, "_NET_FRAME_EXTENTS"); len(e) == 4 {
		id.Bounds = image.Rect(client.Min.X-int(e[0]), client.Min.Y-int(e[2]), client.Max.X+int(e[1]), client.Max.Y+int(e[3]))
	}
	if e := d.shadow(w); e != (image.Rectangle{}) {
		id.Bounds = image.Rectangle{Min: client.Min.Add(e.Min), Max: client.Max.Sub(e.Max)}
	}
	return id
}

// shadow is how much of a window, at its top left and its bottom right, is
// the shadow its application draws.
func (d *x11Display) shadow(w xproto.Window) image.Rectangle {
	e := d.numbers(w, "_GTK_FRAME_EXTENTS")
	if len(e) != 4 {
		return image.Rectangle{}
	}
	return image.Rectangle{Min: image.Pt(int(e[0]), int(e[2])), Max: image.Pt(int(e[1]), int(e[3]))}
}

// client is where a window's own content is on the screen.
func (d *x11Display) client(w xproto.Window) (image.Rectangle, error) {
	geometry, err := xproto.GetGeometry(d.conn, xproto.Drawable(w)).Reply()
	if err != nil {
		return image.Rectangle{}, err
	}
	at, err := xproto.TranslateCoordinates(d.conn, w, d.root, 0, 0).Reply()
	if err != nil {
		return image.Rectangle{}, err
	}
	origin := image.Pt(int(at.DstX), int(at.DstY))
	return image.Rectangle{Min: origin, Max: origin.Add(image.Pt(int(geometry.Width), int(geometry.Height)))}, nil
}

// frame is where a top-level window is, its X border included.
func (d *x11Display) frame(top xproto.Window) (image.Rectangle, error) {
	g, err := xproto.GetGeometry(d.conn, xproto.Drawable(top)).Reply()
	if err != nil {
		return image.Rectangle{}, err
	}
	border := 2 * int(g.BorderWidth)
	return image.Rect(int(g.X), int(g.Y), int(g.X)+int(g.Width)+border, int(g.Y)+int(g.Height)+border), nil
}

// topLevel is the window directly under the root that holds w: the frame
// the window manager put around it, or w itself.
func (d *x11Display) topLevel(w xproto.Window) xproto.Window {
	for range maxWindowDepth {
		tree, err := xproto.QueryTree(d.conn, w).Reply()
		if err != nil || tree.Parent == d.root || tree.Parent == xproto.WindowNone {
			return w
		}
		w = tree.Parent
	}
	return w
}
