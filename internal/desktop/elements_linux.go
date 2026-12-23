// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package desktop

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/jezek/xgb/xproto"
)

const (
	// elementsTimeout bounds one read of a window's elements.
	elementsTimeout = 5 * time.Second
	// findLimit is how many elements a search reads from a window.
	findLimit = 5000
	// maxDepth bounds the walk down from a window.
	maxDepth = 64
	// readsAtOnce is how many elements are read side by side. Each read
	// is several round trips to the application.
	readsAtOnce = 16
	// maxValue is how many characters of a field's text are read.
	maxValue = 10000
	// focusWait bounds the wait for an element to report the focus it was
	// given, looked at every focusPoll.
	focusWait = 500 * time.Millisecond
	focusPoll = 10 * time.Millisecond
	// originSlack is how far apart, in pixels, a window's place may be as
	// the application and the X server report it.
	originSlack = 2
)

// AT-SPI is a D-Bus protocol: every element is an object of its
// application's, named by the application's bus name and a path.
const (
	atspi           = "org.a11y.atspi."
	atspiAccessible = atspi + "Accessible"
	atspiComponent  = atspi + "Component"
	atspiText       = atspi + "Text"
	atspiEditable   = atspi + "EditableText"
	atspiTable      = atspi + "Table"
	atspiRegistry   = atspi + "Registry"
	atspiRoot       = "/org/a11y/atspi/accessible/root"
	busProperties   = "org.freedesktop.DBus.Properties"

	coordScreen = uint32(0)
	coordWindow = uint32(1)

	relationLabelledBy = 2
)

// AT-SPI states, by their bit in the state set.
const (
	stateChecked   = 4
	stateEditable  = 7
	stateExpanded  = 10
	stateFocused   = 12
	stateSensitive = 24
	stateShowing   = 25
)

const (
	atspiPassword       = 40
	atspiColumnHeader   = 10
	atspiTableColHeader = 57
)

// atspiRoles maps AT-SPI roles onto the package's.
var atspiRoles = func() map[uint32]string {
	roles := map[uint32]string{}
	for role, numbers := range map[string][]uint32{
		RoleButton:    {43, 62, 129},
		RoleTextField: {atspiPassword, 52, 60, 61, 76, 77, 79},
		RoleText:      {29, 73, 81, 83, 116},
		RoleCheckbox:  {7, 130},
		RoleRadio:     {44},
		RoleComboBox:  {11},
		RoleListItem:  {32, 91},
		RoleMenuItem:  {8, 33, 35, 45, 59},
		RoleTab:       {37},
		RoleLink:      {88},
		RoleCell:      {47, 56, atspiColumnHeader, atspiTableColHeader, 58},
		RoleList:      {31, 55, 65, 66, 98},
		RoleGroup:     {20, 34, 38, 39, 41, 49, 53, 63, 68, 71, 72, 82, 85, 87, 90, 95, 99, 110},
		RoleWindow:    {16, 19, 23, 69},
	} {
		for _, n := range numbers {
			roles[n] = role
		}
	}
	return roles
}()

// a11yBus is the process's one connection to the accessibility bus. It is
// never closed: applications have crashed when the last client left while
// they handled a key.
var a11yBus struct {
	sync.Mutex
	conn *dbus.Conn
}

func openA11yBus() (*dbus.Conn, error) {
	a11yBus.Lock()
	defer a11yBus.Unlock()
	if a11yBus.conn != nil && a11yBus.conn.Connected() {
		return a11yBus.conn, nil
	}
	session, err := dbus.SessionBus()
	if err != nil {
		return nil, fmt.Errorf("open the D-Bus session bus: %w; start Dagu and the applications within one session, such as with dbus-run-session", err)
	}
	launcher := session.Object("org.a11y.Bus", "/org/a11y/bus")
	// Toolkits build their elements only once something says it reads them.
	_ = launcher.SetProperty("org.a11y.Status.IsEnabled", dbus.MakeVariant(true))
	var address string
	if err := launcher.Call("org.a11y.Bus.GetAddress", 0).Store(&address); err != nil {
		return nil, fmt.Errorf("find the accessibility bus: %w; install at-spi2-core", err)
	}
	conn, err := dbus.Connect(address)
	if err != nil {
		return nil, fmt.Errorf("open the accessibility bus: %w", err)
	}
	// An application that finds no listener leaves out states such as the
	// focus.
	registry := conn.Object(atspiRegistry, "/org/a11y/atspi/registry")
	if registry.Call(atspiRegistry+".RegisterEvent", 0, "object:state-changed:focused", []string{}, "").Err != nil {
		_ = registry.Call(atspiRegistry+".RegisterEvent", 0, "object:state-changed:focused").Err
	}
	a11yBus.conn = conn
	return conn, nil
}

// OpenElements starts reading elements through AT-SPI.
func OpenElements() (Elements, error) {
	display, err := openDisplay()
	if err != nil {
		return nil, err
	}
	conn, err := openA11yBus()
	if err != nil {
		display.conn.Close()
		return nil, err
	}
	return &atspiElements{conn: conn, display: display}, nil
}

// atspiElements reads elements through AT-SPI, which finds and checks them,
// and acts on them with the pointer. An application handles a click as it
// does a person's, while an action asked over AT-SPI passes by its modal
// dialogs, and one that opens a dialog can leave a GTK application stuck.
type atspiElements struct {
	conn    *dbus.Conn
	display *x11Display
	// scope is the window the reader is limited to, or nil for the front.
	scope *WindowID
}

func (e *atspiElements) InWindow(w WindowID) Elements {
	return &atspiElements{conn: e.conn, display: e.display, scope: &w}
}

func (e *atspiElements) Close() error {
	if e.scope == nil {
		e.display.conn.Close()
	}
	return nil
}

// atspiRef names an element.
type atspiRef struct {
	Bus  string
	Path dbus.ObjectPath
}

func (e *atspiElements) call(ctx context.Context, ref atspiRef, method string, args ...any) *dbus.Call {
	return e.conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, method, 0, args...)
}

func (e *atspiElements) text(ctx context.Context, ref atspiRef, property string) string {
	i := strings.LastIndex(property, ".")
	var value dbus.Variant
	if err := e.call(ctx, ref, busProperties+".Get", property[:i], property[i+1:]).Store(&value); err != nil {
		return ""
	}
	text, _ := value.Value().(string)
	return text
}

func (e *atspiElements) number(ctx context.Context, ref atspiRef, property string) int {
	i := strings.LastIndex(property, ".")
	var value dbus.Variant
	if err := e.call(ctx, ref, busProperties+".Get", property[:i], property[i+1:]).Store(&value); err != nil {
		return 0
	}
	n, _ := value.Value().(int32)
	return int(n)
}

func (e *atspiElements) children(ctx context.Context, ref atspiRef) ([]atspiRef, error) {
	var refs []atspiRef
	err := e.call(ctx, ref, atspiAccessible+".GetChildren").Store(&refs)
	return refs, err
}

type atspiStates uint64

func (s atspiStates) has(state int) bool { return s&(1<<state) != 0 }

func (e *atspiElements) states(ctx context.Context, ref atspiRef) (atspiStates, error) {
	var words []uint32
	if err := e.call(ctx, ref, atspiAccessible+".GetState").Store(&words); err != nil {
		return 0, err
	}
	var states atspiStates
	for i, word := range words {
		states |= atspiStates(word) << (32 * i)
	}
	return states, nil
}

type atspiRect struct{ X, Y, Width, Height int32 }

func (e *atspiElements) extents(ctx context.Context, ref atspiRef, coord uint32) image.Rectangle {
	var r atspiRect
	if err := e.call(ctx, ref, atspiComponent+".GetExtents", coord).Store(&r); err != nil || r.Width <= 0 || r.Height <= 0 {
		return image.Rectangle{}
	}
	return image.Rect(int(r.X), int(r.Y), int(r.X)+int(r.Width), int(r.Y)+int(r.Height))
}

// atspiWindow is a window with the element its application gives it.
type atspiWindow struct {
	id     WindowID
	ref    atspiRef
	window Element
	// coord is the kind of position the application reports, and origin
	// what turns it into a display position.
	coord  uint32
	origin image.Point
	// oneByOne is set for an application read one element at a time.
	oneByOne bool
	gtk      bool
	// browser is set for an application that shows web pages, whose
	// controls keep the names their pages give them.
	browser bool
}

// window is the window the reader reads, as the X server describes it.
func (e *atspiElements) window() (WindowID, error) {
	id := e.display.FocusedWindow()
	if e.scope != nil {
		id = e.display.windowID(xproto.Window(e.scope.Handle)) //nolint:gosec // an X window id has 32 bits
		if id.PID != e.scope.PID || id.Bounds.Empty() {
			return WindowID{}, ErrNoWindow
		}
	}
	if !id.Known() {
		return WindowID{}, ErrNoWindow
	}
	return id, nil
}

func (e *atspiElements) windowElement(id WindowID) Element {
	modal := e.display.hasAtom(xproto.Window(id.Handle), "_NET_WM_STATE", "_NET_WM_STATE_MODAL") //nolint:gosec // an X window id has 32 bits
	return Element{Role: pick(modal, RoleDialog, RoleWindow), Name: id.Title, App: id.App, Bounds: id.Bounds, Window: id.Title}
}

// top finds the window the reader reads and its element.
func (e *atspiElements) top(ctx context.Context) (*atspiWindow, error) {
	id, err := e.window()
	if err != nil {
		return nil, err
	}
	app, frames, err := e.frames(ctx, id)
	if err != nil {
		return nil, err
	}
	client, err := e.display.client(xproto.Window(id.Handle)) //nolint:gosec // an X window id has 32 bits
	if err != nil {
		return nil, ErrNoWindow
	}
	frame, err := e.pickFrame(ctx, id, client, frames)
	if err != nil {
		return nil, err
	}
	top := &atspiWindow{id: id, ref: frame, window: e.windowElement(id)}
	toolkit := e.text(ctx, app, atspi+"Application.ToolkitName")
	version := e.text(ctx, app, atspi+"Application.Version")
	top.gtk = strings.EqualFold(toolkit, "gtk")
	top.browser = strings.EqualFold(toolkit, "chromium") || strings.EqualFold(toolkit, "gecko")
	// Qt 5 applications have crashed when asked several things at once.
	top.oneByOne = strings.EqualFold(toolkit, "qt") && strings.HasPrefix(version, "5.")
	// GTK 4 cannot tell where on the screen it is and says 0, 0, so its
	// positions within the window are used. Others report screen positions,
	// which also hold for a menu drawn in a window of its own.
	at := e.extents(ctx, frame, coordScreen).Min
	if closeTo(at, client.Min) || closeTo(at, id.Bounds.Min) {
		top.coord = coordScreen
	} else {
		top.coord, top.origin = coordWindow, client.Min.Add(e.display.shadow(xproto.Window(id.Handle)).Min) //nolint:gosec // an X window id has 32 bits
	}
	return top, nil
}

func closeTo(a, b image.Point) bool {
	return abs(a.X-b.X) <= originSlack && abs(a.Y-b.Y) <= originSlack
}

// frames lists the windows of the application that owns a window.
func (e *atspiElements) frames(ctx context.Context, id WindowID) (atspiRef, []atspiRef, error) {
	none := fmt.Errorf("%w: %q does not show them over AT-SPI", ErrNoElements, id.Title)
	apps, err := e.children(ctx, atspiRef{Bus: atspiRegistry, Path: atspiRoot})
	if err != nil {
		return atspiRef{}, nil, fmt.Errorf("list accessible applications: %w", err)
	}
	for _, app := range apps {
		var pid uint32
		if err := e.conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, app.Bus).Store(&pid); err != nil || pid != id.PID {
			continue
		}
		frames, err := e.children(ctx, app)
		if err != nil {
			return atspiRef{}, nil, err
		}
		if len(frames) > 0 {
			return app, frames, nil
		}
	}
	return atspiRef{}, nil, none
}

// pickFrame finds which of an application's windows is the X window id: the
// one with its title or, as a GTK message box is named otherwise, the one
// with its size. Two that fit alike are an error, since acting in the wrong
// one would go unseen.
func (e *atspiElements) pickFrame(ctx context.Context, id WindowID, client image.Rectangle, frames []atspiRef) (atspiRef, error) {
	named := slices.DeleteFunc(slices.Clone(frames), func(frame atspiRef) bool {
		return e.text(ctx, frame, atspiAccessible+".Name") != id.Title
	})
	if len(named) == 1 {
		return named[0], nil
	}
	if len(named) == 0 {
		named = frames
	}
	sized := slices.DeleteFunc(slices.Clone(named), func(frame atspiRef) bool {
		size := e.extents(ctx, frame, coordWindow).Size()
		return size != client.Size() && size != id.Bounds.Size()
	})
	if len(sized) != 1 {
		return atspiRef{}, fmt.Errorf("%w: %d of the application's accessible windows could be %q", ErrNoElements, len(sized), id.Title)
	}
	return sized[0], nil
}

// atspiNode is an element read with its children.
type atspiNode struct {
	ref      atspiRef
	value    Element
	states   atspiStates
	editable bool
	kids     []*atspiNode
	path     []PathStep
}

func (n *atspiNode) element() Element       { return n.value }
func (n *atspiNode) visible() bool          { return n.states.has(stateShowing) && !n.value.Bounds.Empty() }
func (n *atspiNode) placed(path []PathStep) { n.path = path }
func (n *atspiNode) children() []treeNode {
	out := make([]treeNode, len(n.kids))
	for i, kid := range n.kids {
		out[i] = kid
	}
	return out
}

// atspiTree is a window's elements, visible ones in tree order.
type atspiTree struct {
	top      *atspiWindow
	nodes    []*atspiNode
	elements []Element
}

// tree reads a window's elements. AT-SPI's own bulk reads are of no use:
// GTK 3 has none, and Qt's and GTK 4's answer without most elements.
func (e *atspiElements) tree(ctx context.Context, limit int) (*atspiTree, error) {
	top, err := e.top(ctx)
	if err != nil {
		return nil, err
	}
	r := &atspiReader{atspiElements: e, top: top, slots: make(chan struct{}, pick(top.oneByOne, 1, readsAtOnce))}
	root := r.read(ctx, top.ref, 0)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read the elements of %q: %w", top.id.Title, err)
	}
	if root == nil || len(root.kids) == 0 {
		return nil, fmt.Errorf("%w: %q shows none", ErrNoElements, top.id.Title)
	}
	tree := &atspiTree{top: top, elements: outlineTree(root, top.id.Title, limit)}
	var collect func(n *atspiNode)
	collect = func(n *atspiNode) {
		for _, kid := range n.kids {
			tree.nodes = append(tree.nodes, kid)
			collect(kid)
		}
	}
	collect(root)
	return tree, nil
}

// atspiReader reads one window's elements, several side by side.
type atspiReader struct {
	*atspiElements
	top   *atspiWindow
	slots chan struct{}
	count atomic.Int64
}

// read reads an element and, when it shows, those within it. An element
// that went away meanwhile is nil.
func (r *atspiReader) read(ctx context.Context, ref atspiRef, depth int) *atspiNode {
	if depth > maxDepth || r.count.Add(1) > findLimit {
		return nil
	}
	n, children := r.readOne(ctx, ref, depth)
	if n == nil || len(children) == 0 {
		return n
	}
	kids := make([]*atspiNode, len(children))
	var wg sync.WaitGroup
	for i, child := range children {
		wg.Go(func() { kids[i] = r.read(ctx, child, depth+1) })
	}
	wg.Wait()
	n.kids = slices.DeleteFunc(kids, func(k *atspiNode) bool { return k == nil })
	switch v := &n.value; v.Role {
	case RoleComboBox:
		// GTK 4 names it by its label, and shows the option within.
		if v.Value == v.Name {
			v.Value = n.shownText()
		}
	case RoleListItem, RoleMenuItem, RoleCell, RoleButton, RoleTab:
		// GTK 4 leaves these unnamed around the text a person reads.
		if v.Name == "" {
			v.Name = n.shownText()
		}
	}
	return n
}

// shownText is the first text that shows within the element.
func (n *atspiNode) shownText() string {
	for _, kid := range n.kids {
		if kid.value.Role == RoleText && kid.value.Name != "" {
			return kid.value.Name
		}
		if text := kid.shownText(); text != "" {
			return text
		}
	}
	return ""
}

func (r *atspiReader) readOne(ctx context.Context, ref atspiRef, depth int) (*atspiNode, []atspiRef) {
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		return nil, nil
	}
	var role uint32
	states, err := r.states(ctx, ref)
	if err != nil || r.call(ctx, ref, atspiAccessible+".GetRole").Store(&role) != nil {
		return nil, nil
	}
	n := &atspiNode{ref: ref, states: states, value: Element{Role: roleOfAtspi(role)}}
	// What does not show is only counted among its siblings, so a long
	// list costs little more than its visible part.
	if depth > 0 && !states.has(stateShowing) {
		return n, nil
	}
	children, err := r.children(ctx, ref)
	if err != nil {
		return nil, nil
	}
	v := &n.value
	v.Name = r.text(ctx, ref, atspiAccessible+".Name")
	// Qt makes an id of its class names for an element that was given none,
	// which its siblings share.
	if id := r.text(ctx, ref, atspiAccessible+".AccessibleId"); !strings.HasPrefix(id[strings.LastIndex(id, ".")+1:], "Q") {
		v.ID = id
	}
	// GTK 4 reports no enabled state, only this one.
	v.Disabled = !states.has(stateSensitive)
	if bounds := r.extents(ctx, ref, r.top.coord); !bounds.Empty() {
		v.Bounds = bounds.Add(r.top.origin)
	}
	switch v.Role {
	case RoleCheckbox, RoleRadio:
		v.Value = strconv.FormatBool(states.has(stateChecked))
	case RoleTextField, RoleComboBox:
		r.readField(ctx, n, role)
	}
	return n, children
}

// readField reads a field's label and what it holds. A combo box is named
// by the option it shows, which is its value, and many fields have no name
// of their own: the label names both, so they keep their name when what
// they hold changes.
func (r *atspiReader) readField(ctx context.Context, n *atspiNode, role uint32) {
	v := &n.value
	v.Label = r.label(ctx, n.ref)
	if v.Role == RoleComboBox {
		if r.top.browser {
			v.Value = r.selected(ctx, n.ref)
			return
		}
		v.Name, v.Value = v.Label, v.Name
		return
	}
	if v.Name == "" {
		v.Name = v.Label
	}
	n.editable = n.states.has(stateEditable)
	if role == atspiPassword {
		return
	}
	var text string
	length := min(r.number(ctx, n.ref, atspiText+".CharacterCount"), maxValue)
	if length > 0 && r.call(ctx, n.ref, atspiText+".GetText", int32(0), int32(length)).Store(&text) == nil { //nolint:gosec // the length is bounded
		v.Value = text
	}
}

// selected is the name of the option chosen in an element, or in the list
// it opens.
func (r *atspiReader) selected(ctx context.Context, ref atspiRef) string {
	lists, _ := r.children(ctx, ref)
	for _, list := range append([]atspiRef{ref}, lists...) {
		var option atspiRef
		if r.call(ctx, list, atspi+"Selection.GetSelectedChild", int32(0)).Store(&option) != nil {
			continue
		}
		if name := r.text(ctx, option, atspiAccessible+".Name"); name != "" {
			return name
		}
	}
	return ""
}

func (r *atspiReader) label(ctx context.Context, ref atspiRef) string {
	var relations []struct {
		Kind    uint32
		Targets []atspiRef
	}
	if r.call(ctx, ref, atspiAccessible+".GetRelationSet").Store(&relations) != nil {
		return ""
	}
	for _, relation := range relations {
		if relation.Kind == relationLabelledBy && len(relation.Targets) > 0 {
			return r.text(ctx, relation.Targets[0], atspiAccessible+".Name")
		}
	}
	return ""
}

func roleOfAtspi(role uint32) string {
	if name, ok := atspiRoles[role]; ok {
		return name
	}
	return RoleOther
}

func readContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), elementsTimeout)
}

// FrontWindow needs no answer from the application, which may still be
// starting, or show no elements at all.
func (e *atspiElements) FrontWindow() (Element, error) {
	id, err := e.window()
	if err != nil {
		return Element{}, err
	}
	return e.windowElement(id), nil
}

func (e *atspiElements) Find(sel Selector) ([]Element, error) {
	ctx, cancel := readContext()
	defer cancel()
	tree, err := e.tree(ctx, findLimit)
	if err != nil {
		return nil, err
	}
	return Match(tree.top.window, tree.elements, sel)
}

func (e *atspiElements) Outline(window Element, limit int) ([]Element, error) {
	ctx, cancel := readContext()
	defer cancel()
	tree, err := e.tree(ctx, limit)
	if err != nil {
		return nil, err
	}
	if e.scope == nil && window.Name != "" && window.Name != tree.top.window.Name {
		return nil, fmt.Errorf("window %q is not in front", window.Name)
	}
	return tree.elements, nil
}

// At returns the innermost visible element at a point of the window there.
func (e *atspiElements) At(x, y int) (Element, error) {
	w := e.display.WindowAt(x, y)
	if e.scope != nil {
		w = *e.scope
	}
	if !w.Known() {
		return Element{}, ErrNoWindow
	}
	ctx, cancel := readContext()
	defer cancel()
	tree, err := e.InWindow(w).(*atspiElements).tree(ctx, findLimit)
	if err != nil {
		return Element{}, err
	}
	found := tree.top.window
	for _, el := range tree.elements {
		// A later element at the point is within the found one, or drawn
		// over it.
		if image.Pt(x, y).In(el.Bounds) {
			found = el
		}
	}
	return found, nil
}

func (e *atspiElements) Focused() (Element, error) {
	ctx, cancel := readContext()
	defer cancel()
	tree, err := e.tree(ctx, findLimit)
	if err != nil {
		return Element{}, err
	}
	var found *atspiNode
	for _, n := range tree.nodes {
		if n.states.has(stateFocused) {
			found = n
		}
	}
	if found == nil {
		return Element{}, fmt.Errorf("%w: no element of %q has the focus", ErrNotFound, tree.top.id.Title)
	}
	return found.at(tree), nil
}

// at is the node's element with its place in the tree.
func (n *atspiNode) at(tree *atspiTree) Element {
	el := n.value
	el.Path, el.Window = n.path, tree.top.id.Title
	return el
}

// locate finds an element again by its path.
func (e *atspiElements) locate(ctx context.Context, target Element) (*atspiTree, *atspiNode, error) {
	tree, err := e.tree(ctx, findLimit)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range tree.nodes {
		if slices.Equal(n.path, target.Path) && n.visible() {
			if n.value.Disabled {
				return nil, nil, ErrDisabled
			}
			return tree, n, nil
		}
	}
	return nil, nil, fmt.Errorf("%w: no element has the path %v in %q", ErrNotFound, target.Path, tree.top.id.Title)
}

// Focus clicks a field, as a person does, unless it has the focus.
func (e *atspiElements) Focus(target Element) error {
	ctx, cancel := readContext()
	defer cancel()
	tree, n, err := e.locate(ctx, target)
	if err != nil {
		return err
	}
	if n.states.has(stateFocused) && e.display.FocusedWindow().Handle == tree.top.id.Handle {
		return nil
	}
	var taken bool
	// An application may lack the call, or answer it and do nothing.
	if e.call(ctx, n.ref, atspiComponent+".GrabFocus").Store(&taken) == nil && taken && e.awaitFocus(ctx, n.ref) {
		return nil
	}
	if e.scope != nil {
		return ErrForeground
	}
	if err := e.click(tree.top, n); err != nil {
		return err
	}
	if !e.awaitFocus(ctx, n.ref) {
		return refusal("the element did not take the keyboard focus")
	}
	return nil
}

func (e *atspiElements) awaitFocus(ctx context.Context, ref atspiRef) bool {
	for deadline := time.Now().Add(focusWait); time.Now().Before(deadline); {
		if states, err := e.states(ctx, ref); err == nil && states.has(stateFocused) {
			return true
		}
		if pause(ctx, focusPoll) != nil {
			return false
		}
	}
	return false
}

// click clicks an element's centre, provided no other application covers
// it. A menu's window may not say whose it is.
func (e *atspiElements) click(top *atspiWindow, n *atspiNode) error {
	centre := n.value.Bounds.Min.Add(n.value.Bounds.Size().Div(2))
	if over := e.display.WindowAt(centre.X, centre.Y); over.PID != 0 && over.PID != top.id.PID {
		return refusal(fmt.Sprintf("the window %q covers the element", over.Title))
	}
	return errors.Join(
		e.display.MoveTo(centre.X, centre.Y),
		e.display.Button(ButtonLeft, true, 1),
		e.display.Button(ButtonLeft, false, 1),
	)
}

// Apply performs a pattern with the pointer, which needs the window in
// front. The text of a GTK field is set directly; Qt would set it without
// the checks its application makes of typed text, and Chromium and Firefox
// may answer and set nothing, so theirs is left to the keyboard.
func (e *atspiElements) Apply(target Element, pattern Pattern, value string) error {
	ctx, cancel := readContext()
	defer cancel()
	tree, n, err := e.locate(ctx, target)
	if err != nil {
		return err
	}
	if pattern == PatternSetValue {
		return e.setValue(ctx, tree, n, value)
	}
	if pattern == PatternExpand && n.states.has(stateExpanded) {
		return nil
	}
	if e.scope != nil {
		return ErrForeground
	}
	return e.click(tree.top, n)
}

func (e *atspiElements) setValue(ctx context.Context, tree *atspiTree, n *atspiNode, value string) error {
	if !tree.top.gtk || n.value.Role != RoleTextField {
		return ErrNoPattern
	}
	if !n.editable {
		return refusal("the field is read-only")
	}
	var set bool
	if err := e.call(ctx, n.ref, atspiEditable+".SetTextContents", value).Store(&set); err != nil {
		return fmt.Errorf("set the field: %w", err)
	}
	if !set {
		return ErrNoPattern
	}
	return nil
}

// Rows reads a table's cells by row and column.
func (e *atspiElements) Rows(ctx context.Context, container Selector, columns []string, maxRows int) ([][]string, error) {
	tree, err := e.tree(ctx, findLimit)
	if err != nil {
		return nil, err
	}
	matches, err := Match(tree.top.window, tree.elements, container)
	if err != nil {
		return nil, err
	}
	found, err := One(matches, container)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(tree.nodes, func(n *atspiNode) bool { return slices.Equal(n.path, found.Path) })
	table := tree.nodes[i].ref
	width := e.number(ctx, table, atspiTable+".NColumns")
	if width == 0 {
		return nil, fmt.Errorf("%w: %s has no columns", ErrNoElements, container)
	}
	headers := make([]string, width)
	for column := range headers {
		var header atspiRef
		if e.call(ctx, table, atspiTable+".GetColumnHeader", int32(column)).Store(&header) == nil { //nolint:gosec // a table's columns fit 32 bits
			headers[column] = e.text(ctx, header, atspiAccessible+".Name")
		}
	}
	indexes, err := columnIndexes(columns, headers)
	if err != nil {
		return nil, err
	}
	rows := make([][]string, min(e.number(ctx, table, atspiTable+".NRows"), maxRows))
	for row := range rows {
		rows[row] = make([]string, len(indexes))
		for i, column := range indexes {
			var cell atspiRef
			if err := e.call(ctx, table, atspiTable+".GetAccessibleAt", int32(row), int32(column)).Store(&cell); err != nil { //nolint:gosec // a table's rows and columns fit 32 bits
				return nil, fmt.Errorf("read row %d of %s: %w", row+1, container, err)
			}
			rows[row][i] = e.text(ctx, cell, atspiAccessible+".Name")
		}
	}
	return rows, nil
}
