// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package desktop

import (
	"errors"
	"fmt"
	"image"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/jezek/xgb/composite"
	"github.com/jezek/xgb/screensaver"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

const (
	// remapSettle is how long applications get to learn of a changed
	// keyboard mapping before keys use it, and to handle the keys before
	// the mapping changes back.
	remapSettle = 80 * time.Millisecond
	bytesPixel  = 4
)

// Open returns a driver for the X display the DISPLAY variable names.
func Open() (*Driver, error) {
	if err := Check().Err(); err != nil {
		return nil, err
	}
	d, err := openDisplay()
	if err != nil {
		return nil, err
	}
	// Windows drawn to a buffer of their own can be captured while others
	// cover them. A server without the extension still captures the screen.
	if d.useComposite() {
		_ = composite.RedirectSubwindowsChecked(d.conn, d.root, composite.RedirectAutomatic).Check()
	}
	// Applications such as Chromium look only when they start whether to
	// show their elements, so that is on before a step launches one. A host
	// that shows none works from the screen, and a read says why.
	_, _ = openA11yBus()
	return New(&x11Backend{x11Display: d}), nil
}

// useComposite reports whether the server has the extension that reads a
// window from a buffer of its own, which each connection must ask for.
func (d *x11Display) useComposite() bool {
	if composite.Init(d.conn) != nil {
		return false
	}
	_, err := composite.QueryVersion(d.conn, 0, 4).Reply()
	return err == nil
}

// Check reports whether the X display can be automated.
func Check() Diagnostics {
	diag := Diagnostics{OS: runtime.GOOS}
	problem := func(code, message string) Diagnostics {
		diag.Problems = append(diag.Problems, Problem{Code: code, Message: message})
		return diag
	}
	if os.Getenv("DISPLAY") == "" {
		return problem(problemNoDisplay, "DISPLAY is not set; start Dagu within an X11 session, or on a virtual display such as Xvfb")
	}
	d, err := openDisplay()
	if err != nil {
		return problem(problemNoDisplay, err.Error())
	}
	defer d.conn.Close()
	diag.Width, diag.Height = int(d.screen.WidthInPixels), int(d.screen.HeightInPixels)
	if d.hasExtension("XWAYLAND") {
		return problem(problemUnsupported, "the display belongs to a Wayland session, which shows other applications only its own windows; use an X11 session, or a virtual display such as Xvfb")
	}
	if xtest.Init(d.conn) != nil {
		return problem(problemUnsupported, "the X server has no XTEST extension, which sends pointer and keyboard input")
	}
	if len(d.windowsProperty(d.root, "_NET_SUPPORTING_WM_CHECK")) == 0 {
		return problem(problemWindowManager, "no window manager runs on the display, so windows cannot take the keyboard focus; start one, such as openbox")
	}
	return diag
}

// RequestPermissions does nothing on Linux, where an X display needs no
// permission to capture the screen or send input.
func RequestPermissions() {}

// x11Backend drives an X display through XTEST input.
type x11Backend struct {
	*x11Display
}

func (b *x11Backend) Close() error {
	b.conn.Close()
	return nil
}

func (b *x11Backend) Capture() (*image.RGBA, error) {
	return b.picture(xproto.Drawable(b.root), int(b.screen.WidthInPixels), int(b.screen.HeightInPixels))
}

// CaptureApps reads each window from the buffer the server draws it to.
func (b *x11Backend) CaptureApps(apps []string) (Capture, error) {
	var shown []WindowID
	for _, w := range b.ReachableWindows() {
		if appIn(w.App, apps) {
			shown = append(shown, w)
		}
	}
	display := image.Rect(0, 0, int(b.screen.WidthInPixels), int(b.screen.HeightInPixels))
	return compose(display, shown, windowCaptureWait, b.windowPicture)
}

// windowPicture returns a window's picture of its Bounds.
func (b *x11Backend) windowPicture(w WindowID) (*image.RGBA, error) {
	top := b.topLevel(xproto.Window(w.Handle)) //nolint:gosec // an X window id has 32 bits
	frame, err := b.frame(top)
	if err != nil {
		return nil, err
	}
	pixmap, err := xproto.NewPixmapId(b.conn)
	if err != nil {
		return nil, err
	}
	if err := composite.NameWindowPixmapChecked(b.conn, top, pixmap).Check(); err != nil {
		return nil, fmt.Errorf("name the window's picture: %w", err)
	}
	defer xproto.FreePixmap(b.conn, pixmap)
	img, err := b.picture(xproto.Drawable(pixmap), frame.Dx(), frame.Dy())
	if err != nil {
		return nil, err
	}
	return Crop(img, w.Bounds.Sub(frame.Min)), nil
}

// picture reads a drawable's pixels.
func (d *x11Display) picture(drawable xproto.Drawable, width, height int) (*image.RGBA, error) {
	reply, err := xproto.GetImage(d.conn, xproto.ImageFormatZPixmap, drawable, 0, 0, uint16(width), uint16(height), ^uint32(0)).Reply() //nolint:gosec // X sizes have 16 bits
	if err != nil {
		return nil, fmt.Errorf("read the screen: %w", err)
	}
	if len(reply.Data) < width*height*bytesPixel || d.setup.ImageByteOrder != xproto.ImageOrderLSBFirst {
		return nil, fmt.Errorf("the display has a depth of %d; use one of 24, such as Xvfb -screen 0 1280x800x24", reply.Depth)
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(img.Pix); i += bytesPixel {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = reply.Data[i+2], reply.Data[i+1], reply.Data[i], 0xFF
	}
	return img, nil
}

func (d *x11Display) fake(event, detail byte, x, y int) error {
	if err := xtest.FakeInputChecked(d.conn, event, detail, 0, d.root, int16(x), int16(y), 0).Check(); err != nil { //nolint:gosec // X positions have 16 bits
		return fmt.Errorf("send input: %w", err)
	}
	return nil
}

func (d *x11Display) MoveTo(x, y int) error { return d.fake(xproto.MotionNotify, 0, x, y) }

func (d *x11Display) Position() (int, int, error) {
	reply, err := xproto.QueryPointer(d.conn, d.root).Reply()
	if err != nil {
		return 0, 0, fmt.Errorf("read the pointer: %w", err)
	}
	return int(reply.RootX), int(reply.RootY), nil
}

// Pointer buttons by their X numbers; a wheel notch is a press of one.
const (
	x11Left       = 1
	x11Middle     = 2
	x11Right      = 3
	x11WheelUp    = 4
	x11WheelDown  = 5
	x11WheelLeft  = 6
	x11WheelRight = 7
)

func (d *x11Display) Button(button Button, down bool, _ int) error {
	numbers := map[Button]byte{ButtonLeft: x11Left, ButtonMiddle: x11Middle, ButtonRight: x11Right}
	number, ok := numbers[button]
	if !ok {
		return fmt.Errorf("unknown mouse button %q", button)
	}
	return d.press(number, down)
}

func (d *x11Display) press(number byte, down bool) error {
	return d.fake(pick[byte](down, xproto.ButtonPress, xproto.ButtonRelease), number, 0, 0)
}

func (d *x11Display) Wheel(dx, dy int) error {
	for _, axis := range []struct {
		notches            int
		positive, negative byte
	}{{dy, x11WheelDown, x11WheelUp}, {dx, x11WheelRight, x11WheelLeft}} {
		number := pick(axis.notches > 0, axis.positive, axis.negative)
		for range abs(axis.notches) {
			if err := errors.Join(d.press(number, true), d.press(number, false)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Keysyms of the named keys, from X11/keysymdef.h.
var x11Keysyms = map[Key]xproto.Keysym{
	KeyShift: 0xffe1, KeyCtrl: 0xffe3, KeyAlt: 0xffe9, KeyMeta: 0xffeb,
	KeyEnter: 0xff0d, KeyTab: 0xff09, KeyEscape: 0xff1b, KeyBackspace: 0xff08, KeyDelete: 0xffff,
	KeySpace: 0x20, KeyInsert: 0xff63, KeyHome: 0xff50, KeyEnd: 0xff57,
	KeyPageUp: 0xff55, KeyPageDown: 0xff56, KeyUp: 0xff52, KeyDown: 0xff54, KeyLeft: 0xff51, KeyRight: 0xff53,
	KeyCapsLock: 0xffe5, KeyPrintScreen: 0xff61,
}

const (
	keysymF1 = 0xffbe
	// keysymUnicode marks a keysym that holds a character's code point,
	// which every character past Latin-1 has.
	keysymUnicode = 0x01000000
	lastLatin1    = 0xff
)

func keysymOf(r rune) xproto.Keysym {
	if r <= lastLatin1 {
		return xproto.Keysym(r) //nolint:gosec // a character is not negative
	}
	return xproto.Keysym(keysymUnicode | r) //nolint:gosec // a character is not negative
}

func (b *x11Backend) Key(key Key, down bool) error {
	sym, ok := x11Keysyms[key]
	if n, function := key.FunctionNumber(); function {
		sym, ok = xproto.Keysym(keysymF1+n-1), true //nolint:gosec // function keys are F1 to F24
	}
	if r, char := key.Char(); char && !ok {
		sym, ok = keysymOf(r), true
	}
	if !ok {
		return fmt.Errorf("unsupported key %q", key)
	}
	keys, err := b.keyboard()
	if err != nil {
		return err
	}
	stroke, ok := keys.strokes[sym]
	if !ok {
		return fmt.Errorf("key %q is not on the keyboard layout", key)
	}
	return b.stroke(keys, stroke, down)
}

// Type types text as key presses. A character the keyboard layout lacks,
// such as a Japanese one, is given an unused key for as long as it takes.
func (b *x11Backend) Type(text string) error {
	keys, err := b.keyboard()
	if err != nil {
		return err
	}
	var typable []xproto.Keysym
	for _, r := range text {
		switch {
		case r == '\t':
			typable = append(typable, x11Keysyms[KeyTab])
		case r < ' ':
			return fmt.Errorf("cannot type the control character %q", r)
		default:
			typable = append(typable, keysymOf(r))
		}
	}
	for len(typable) > 0 {
		// A burst holds as many characters off the layout as there are
		// unused keys, since a key given a second character while an
		// application still handles the first would type the wrong one.
		added := map[xproto.Keysym]byte{}
		n := 0
		for ; n < len(typable); n++ {
			sym := typable[n]
			if _, ok := keys.strokes[sym]; ok {
				continue
			}
			if _, ok := added[sym]; ok {
				continue
			}
			if len(added) == len(keys.unused) {
				break
			}
			added[sym] = keys.unused[len(added)]
		}
		if n == 0 {
			return errors.New("the keyboard layout has no unused key to type other characters with")
		}
		if err := b.typeBurst(keys, typable[:n], added); err != nil {
			return err
		}
		typable = typable[n:]
	}
	return nil
}

func (b *x11Backend) typeBurst(keys *x11Keyboard, burst []xproto.Keysym, added map[xproto.Keysym]byte) (err error) {
	if len(added) > 0 {
		defer func() {
			time.Sleep(remapSettle)
			for _, code := range added {
				err = errors.Join(err, b.mapKey(keys, code, 0))
			}
		}()
		for sym, code := range added {
			if err := b.mapKey(keys, code, sym); err != nil {
				return err
			}
		}
		time.Sleep(remapSettle)
	}
	for _, sym := range burst {
		stroke, ok := keys.strokes[sym]
		if !ok {
			stroke = x11Stroke{code: added[sym]}
		}
		if err := errors.Join(b.stroke(keys, stroke, true), b.stroke(keys, stroke, false)); err != nil {
			return err
		}
	}
	return nil
}

// x11Stroke is the key that produces a keysym, and whether with Shift.
type x11Stroke struct {
	code  byte
	shift bool
}

type x11Keyboard struct {
	strokes map[xproto.Keysym]x11Stroke
	// unused are the keys the layout gives no keysym.
	unused []byte
	// perKey is how many keysyms the server keeps for a key.
	perKey byte
}

// keyboard reads the first group of the keyboard layout.
func (b *x11Backend) keyboard() (*x11Keyboard, error) {
	first, last := int(b.setup.MinKeycode), int(b.setup.MaxKeycode)
	reply, err := xproto.GetKeyboardMapping(b.conn, b.setup.MinKeycode, byte(last-first+1)).Reply() //nolint:gosec // keycodes have 8 bits
	if err != nil {
		return nil, fmt.Errorf("read the keyboard layout: %w", err)
	}
	perKey := int(reply.KeysymsPerKeycode)
	keys := &x11Keyboard{strokes: map[xproto.Keysym]x11Stroke{}, perKey: reply.KeysymsPerKeycode}
	for code := first; code <= last; code++ {
		syms := reply.Keysyms[(code-first)*perKey : (code-first+1)*perKey]
		used := false
		for level, sym := range syms {
			if sym == 0 {
				continue
			}
			used = true
			if _, known := keys.strokes[sym]; !known && level < 2 {
				keys.strokes[sym] = x11Stroke{code: byte(code), shift: level == 1} //nolint:gosec // keycodes have 8 bits
			}
		}
		if !used {
			keys.unused = append(keys.unused, byte(code)) //nolint:gosec // keycodes have 8 bits
		}
	}
	// A letter key may name its lower case alone.
	for r := 'a'; r <= 'z'; r++ {
		upper := keysymOf(r - 'a' + 'A')
		if lower, ok := keys.strokes[keysymOf(r)]; ok && keys.strokes[upper].code == 0 {
			keys.strokes[upper] = x11Stroke{code: lower.code, shift: true}
		}
	}
	return keys, nil
}

func (b *x11Backend) mapKey(keys *x11Keyboard, code byte, sym xproto.Keysym) error {
	syms := make([]xproto.Keysym, keys.perKey)
	for i := range min(len(syms), 2) {
		syms[i] = sym
	}
	if err := xproto.ChangeKeyboardMappingChecked(b.conn, 1, xproto.Keycode(code), keys.perKey, syms).Check(); err != nil {
		return fmt.Errorf("change the keyboard layout: %w", err)
	}
	return nil
}

// stroke presses or releases a key, with Shift around it when it needs it.
func (b *x11Backend) stroke(keys *x11Keyboard, s x11Stroke, down bool) error {
	event := pick[byte](down, xproto.KeyPress, xproto.KeyRelease)
	if !s.shift {
		return b.fake(event, s.code, 0, 0)
	}
	shift := keys.strokes[x11Keysyms[KeyShift]].code
	if down {
		return errors.Join(b.fake(event, shift, 0, 0), b.fake(event, s.code, 0, 0))
	}
	return errors.Join(b.fake(event, s.code, 0, 0), b.fake(event, shift, 0, 0))
}

func (b *x11Backend) LastInput() time.Time {
	if screensaver.Init(b.conn) != nil {
		return time.Time{}
	}
	reply, err := screensaver.QueryInfo(b.conn, xproto.Drawable(b.root)).Reply()
	if err != nil {
		return time.Time{}
	}
	return time.Now().Add(-time.Duration(reply.MsSinceUserInput) * time.Millisecond)
}

// processName is the name of a process, or "" when it cannot be read.
func processName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	name, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(name))
}
