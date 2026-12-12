// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package computer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/desktop"
	"github.com/dagucloud/dagu/v2/internal/llm/computeruse"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agentstep"
)

const (
	// minPlaceholderValue is the shortest variable value recorded as its
	// placeholder; a shorter one, such as a digit, names too much.
	minPlaceholderValue = 2
	// maxLandmarks is how many elements a recording keeps to recognise the
	// screen an act ends on.
	maxLandmarks = 3
)

// recordedElement is the element an action landed on or typed into, kept
// beside the action's pixels so a later run finds it again on a screen
// that moved or changed.
type recordedElement struct {
	// Selector names the element by role and its name or id. A name equal
	// to a variable's value holds the placeholder instead.
	Selector desktop.Selector `json:"selector"`
	// Path is where the element sat in its window, to break a tie between
	// equal matches.
	Path []desktop.PathStep `json:"path"`
	// App is the application of the element's window when the action ran:
	// the process image name, which a replay matches the window in front
	// by, since a title often shows the document's contents and changes
	// every run. It is read when the action is recorded, not at the end of
	// the act, so an act that closes its window still records the window it
	// acted on, not whatever was behind it. Window is that window's title,
	// kept to tell apart several windows of one application and as a
	// fallback when the application cannot be read.
	App    string `json:"app,omitempty"`
	Window string `json:"window"`
	Label  string `json:"label,omitempty"`
	// FractionX and FractionY are where a pointer action landed inside the
	// element's bounds, from 0 to 1. They are zero for typing and keys.
	FractionX float64 `json:"fx"`
	FractionY float64 `json:"fy"`
	// SetsValue marks a typed field whose value, read back after the
	// typing, was the text typed, so a replay under input: direct may set
	// the value at once in place of typing. An append to existing text, a
	// text with a line break, or a field that reformats what was typed is
	// typed again.
	SetsValue bool `json:"sets_value,omitempty"`
}

// recordElement describes an element for a recording, or returns nil for
// one a later run could not find again: a window, an element without
// bounds, or one with neither a name nor an id.
func (r *run) recordElement(e desktop.Element, at *image.Point, app string) *recordedElement {
	if e.Role == desktop.RoleWindow || e.Bounds.Empty() || (e.Name == "" && e.ID == "") {
		return nil
	}
	// A name kept as a placeholder finds the element by the next run's
	// value, which the element's own id would override.
	name, id := r.elementName(e.Name), e.ID
	if name != e.Name {
		id = ""
	}
	rec := &recordedElement{
		Selector: desktop.Selector{Role: e.Role, Name: name, ID: id},
		Path:     e.Path,
		App:      app,
		Window:   r.placeholderIn(e.Window),
		Label:    e.Label,
	}
	if at != nil {
		rec.FractionX = fraction(at.X-e.Bounds.Min.X, e.Bounds.Dx())
		rec.FractionY = fraction(at.Y-e.Bounds.Min.Y, e.Bounds.Dy())
	}
	return rec
}

func fraction(offset, size int) float64 {
	if size <= 0 {
		return 0
	}
	return min(max(float64(offset)/float64(size), 0), 1)
}

// placeholder returns the %name% of the variable whose value is text, so
// a recording made on one record replays on the next, or text as it is.
// Values compare as names match, so a padded name still finds its
// variable.
func (r *run) placeholder(text string) string {
	if len(text) < minPlaceholderValue {
		return text
	}
	wanted := desktop.NormalizeText(text)
	for _, name := range slices.Sorted(maps.Keys(r.variables)) {
		if desktop.NormalizeText(r.variables[name]) == wanted {
			return "%" + name + "%"
		}
	}
	return text
}

// elementName is the name a recording keeps for an element. A name that is
// the value of a variable the model may see holds its placeholder however
// short it is, since the model chose the element by that value; any other
// name is kept as placeholder keeps it.
func (r *run) elementName(name string) string {
	if wanted := desktop.NormalizeText(name); wanted != "" {
		for _, visible := range slices.Sorted(slices.Values(r.cfg.Visible)) {
			if desktop.NormalizeText(r.variables[visible]) == wanted {
				return "%" + visible + "%"
			}
		}
	}
	return r.placeholder(name)
}

// placeholderIn replaces every variable value text contains with its
// placeholder, for a window title that carries a record's number.
func (r *run) placeholderIn(text string) string {
	for _, name := range slices.Sorted(maps.Keys(r.variables)) {
		if value := r.variables[name]; len(value) >= minPlaceholderValue {
			text = strings.ReplaceAll(text, value, "%"+name+"%")
		}
	}
	return text
}

// point is where a pointer action lands on the element as found now.
func (rec recordedElement) point(found desktop.Element) image.Point {
	return image.Pt(
		found.Bounds.Min.X+int(rec.FractionX*float64(found.Bounds.Dx())+0.5),
		found.Bounds.Min.Y+int(rec.FractionY*float64(found.Bounds.Dy())+0.5),
	)
}

// describe names the element for logs and reasons: button "保存", or
// text_field id=amountBox for one without a name.
func (rec recordedElement) describe() string {
	if rec.Selector.Name != "" {
		return fmt.Sprintf("%s %q", rec.Selector.Role, rec.Selector.Name)
	}
	return fmt.Sprintf("%s id=%s", rec.Selector.Role, rec.Selector.ID)
}

// elementTurn reports whether a turn replays by elements: at least one
// action has one, and every pointer action does.
func elementTurn(turn recordedTurn) bool {
	any := false
	for _, rec := range turn.Actions {
		if rec.Element != nil {
			any = true
			continue
		}
		if _, pointer := target(rec.Action); pointer {
			return false
		}
	}
	return any
}

// describeRecorded summarizes a recorded action replayed on its element.
func describeRecorded(rec recordedAction, at image.Point) string {
	switch rec.Action.Kind { //nolint:exhaustive // Every other recorded kind acts at a point on its element.
	case computeruse.KindType:
		return fmt.Sprintf("type %q into %s", rec.Action.Text, rec.Element.describe())
	case computeruse.KindKey, computeruse.KindHoldKey:
		return fmt.Sprintf("%s %s in %s", rec.Action.Kind, strings.Join(rec.Action.Keys, "+"), rec.Element.describe())
	default:
		kind := string(rec.Action.Kind)
		if rec.Checked != nil {
			kind = map[bool]string{true: "check", false: "uncheck"}[*rec.Checked]
		}
		return fmt.Sprintf("%s %s at %d,%d", kind, rec.Element.describe(), at.X, at.Y)
	}
}

// checkedState reads whether a checkbox is checked, from the state its
// value holds; it is unknown for an element whose value says neither.
func checkedState(e desktop.Element) (checked, known bool) {
	switch e.Value {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// checkedWord names a checkbox state.
func checkedWord(checked bool) string {
	if checked {
		return "checked"
	}
	return "unchecked"
}

// awaitChecked waits until a checkbox a step clicked is in the state the
// step leaves it in, looking again until findWithin passes, and says why
// it is not.
func (r *run) awaitChecked(ctx context.Context, els desktop.Elements, rec recordedElement, want bool, findWithin time.Duration) (string, error) {
	deadline := time.Now().Add(findWithin)
	for {
		found, reason, err := r.lookRecorded(els, rec)
		if err != nil {
			return "", err
		}
		if reason == "" {
			state, known := checkedState(found)
			if known && state == want {
				return "", nil
			}
			reason = fmt.Sprintf("it is not %s after the click", checkedWord(want))
		}
		if !time.Now().Before(deadline) {
			return reason, nil
		}
		if err := sleep(ctx, min(r.exec.pacing.exactPoll, time.Until(deadline))); err != nil {
			return "", err
		}
	}
}

// elementsIfAvailable opens the elements reader for recording and replay.
// A host that cannot read elements is remembered, so a run pays for that
// once and records pixels alone.
func (r *run) elementsIfAvailable() (desktop.Elements, error) {
	if r.elementsErr != nil {
		return nil, r.elementsErr
	}
	els, err := r.elementsReader()
	if err != nil {
		r.elementsErr = err
	}
	return els, err
}

// elementAt reads the element under a display point.
func (r *run) elementAt(at image.Point) (desktop.Element, error) {
	els, err := r.elementsIfAvailable()
	if err != nil {
		return desktop.Element{}, err
	}
	return els.At(at.X, at.Y)
}

// focusedElement reads the element with the keyboard focus.
func (r *run) focusedElement() (desktop.Element, error) {
	els, err := r.elementsIfAvailable()
	if err != nil {
		return desktop.Element{}, err
	}
	return els.Focused()
}

// landmarks completes a recording with the screen the act ended on: the
// front window's title and up to three of the elements the act touched
// last that are still there.
func (r *run) landmarks(rec *recording, touched []recordedElement) {
	els, err := r.elementsIfAvailable()
	if err != nil {
		return
	}
	front, err := els.FrontWindow()
	if err != nil {
		return
	}
	rec.App = front.App
	rec.Window = r.placeholderIn(front.Name)
	seen := map[string]bool{}
	for i := len(touched) - 1; i >= 0 && len(rec.Landmarks) < maxLandmarks; i-- {
		key := touched[i].Selector.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, reason, err := r.lookRecorded(els, touched[i]); err == nil && reason == "" {
			rec.Landmarks = append(rec.Landmarks, recordedElement{Selector: touched[i].Selector, Path: touched[i].Path, App: touched[i].App, Window: touched[i].Window})
		}
	}
}

// frontMatches reports whether the window in front is the recorded one. It
// matches by application when both apps are known, since a title often
// shows the document's contents and changes every run; it falls back to the
// title when either app is unknown. It returns why it did not match.
func (r *run) frontMatches(front desktop.Element, app, window string) (bool, string) {
	if app != "" && front.App != "" {
		if strings.EqualFold(front.App, app) {
			return true, ""
		}
		return false, fmt.Sprintf("the app in front is %q, not %q", front.App, app)
	}
	title := r.substitute(window)
	if desktop.WindowMatches(front.Name, title) {
		return true, ""
	}
	return false, fmt.Sprintf("the window in front is %q, not %q", front.Name, title)
}

// windowMatchesRecorded reports whether a top-level window is the recorded
// one, by application when known, else by title. title is already
// substituted. It is used to find a window to raise and to tell whether the
// right one is already in front.
func windowMatchesRecorded(w desktop.WindowID, app, title string) bool {
	if app != "" && w.App != "" {
		return strings.EqualFold(w.App, app)
	}
	return title != "" && desktop.WindowMatches(w.Title, title)
}

// lookRecorded finds a recorded element on the screen now, or says why it
// is not there. The window in front must be the application the element was
// recorded in.
func (r *run) lookRecorded(els desktop.Elements, rec recordedElement) (desktop.Element, string, error) {
	front, err := els.FrontWindow()
	if errors.Is(err, desktop.ErrNoWindow) {
		return desktop.Element{}, err.Error(), nil
	}
	if err != nil {
		return desktop.Element{}, "", err
	}
	title := r.substitute(rec.Window)
	held := front.Role == desktop.RoleDialog && r.dialogHolds(front, r.recordedWindow(rec.App, title), rec.App, title)
	// A dialog that holds the recorded window is not searched when the
	// recording names another window: a window matches by its application
	// alone, and a match in the dialog would answer a question the
	// recording never saw.
	if held && title != "" {
		return desktop.Element{}, describeDialog(els, front), nil
	}
	found, reason, err := r.lookIn(els, front, rec)
	// Such a dialog is why the element is not there, whatever else the
	// look found.
	if err == nil && reason != "" && held {
		reason = describeDialog(els, front)
	}
	return found, reason, err
}

// lookIn finds a recorded element in the window in front, or says why it
// is not there.
func (r *run) lookIn(els desktop.Elements, front desktop.Element, rec recordedElement) (desktop.Element, string, error) {
	sel := substituteSelector(rec.Selector, r.variables)
	if ok, reason := r.frontMatches(front, rec.App, rec.Window); !ok {
		return desktop.Element{}, reason, nil
	}
	matches, err := els.Find(sel)
	switch {
	case errors.Is(err, desktop.ErrNoElements):
		return desktop.Element{}, fmt.Sprintf("%q exposes no elements", front.Name), nil
	case errors.Is(err, desktop.ErrNoWindow):
		return desktop.Element{}, err.Error(), nil
	case errors.Is(err, desktop.ErrNotFound) || errors.Is(err, desktop.ErrAmbiguous):
		return desktop.Element{}, err.Error(), nil
	case err != nil:
		return desktop.Element{}, "", err
	}
	found, err := desktop.One(desktop.MatchPath(matches, rec.Path), sel)
	if err == nil {
		if front.App != "" {
			r.workApp = front.App
			r.trustWorkApp(front.App)
		}
		return found, "", nil
	}
	if ambiguous, ok := errors.AsType[*desktop.AmbiguousError](err); ok {
		return desktop.Element{}, fmt.Sprintf("%d elements match", ambiguous.Count), nil
	}
	return desktop.Element{}, "it is not there", nil
}

// resolveElement finds a recorded element, looking again until it is
// there or findWithin passes.
func (r *run) resolveElement(ctx context.Context, index int, els desktop.Elements, rec recordedElement, findWithin time.Duration) (desktop.Element, string, error) {
	deadline := time.Now().Add(findWithin)
	title := r.substitute(rec.Window)
	for {
		// Without the desktop, the element is looked for in its window
		// wherever that is, which a handler's check reads too.
		if err := r.reach(ctx, cmp.Or(rec.App, r.homeApp()), title); err != nil {
			return desktop.Element{}, "", err
		}
		unheld := r.lease == nil
		// A person who used the desktop meanwhile may have left another
		// window in front; the element is looked for again from when they
		// stop.
		if resumed, err := r.resumeAfterPerson(ctx, index); err != nil {
			return desktop.Element{}, "", err
		} else if resumed {
			deadline = time.Now().Add(findWithin)
		}
		// A screen a handler clears, such as a confirmation, may hide the
		// element or stand over it; it is cleared before every look, while
		// it is still in front, and the wait starts over.
		handled, err := r.handleScreens(ctx, index)
		if err != nil {
			return desktop.Element{}, "", err
		}
		if handled {
			deadline = time.Now().Add(findWithin)
		}
		// A handler may have read another window, or taken the desktop, which
		// makes way for a person before the step moves a window.
		if err := r.reach(ctx, cmp.Or(rec.App, r.homeApp()), title); err != nil {
			return desktop.Element{}, "", err
		}
		if unheld && r.lease != nil {
			continue
		}
		// Holding the desktop, a window that slipped behind another is
		// brought forward rather than counted a miss, so a replay survives a
		// focus change.
		r.bringForward(ctx, index, rec.App, title)
		found, reason, err := r.lookRecorded(els, rec)
		if err != nil || reason == "" {
			return found, reason, err
		}
		if handled {
			continue
		}
		if !time.Now().Before(deadline) {
			return desktop.Element{}, reason, nil
		}
		if err := r.pollSleep(ctx, min(r.exec.pacing.exactPoll, time.Until(deadline))); err != nil {
			return desktop.Element{}, "", err
		}
	}
}

// foregroundSettle gives a raised window a moment to reach the front before
// the step looks at it again.
const foregroundSettle = 200 * time.Millisecond

// bringForward raises the recorded window when it is not already in front,
// so a replay acts on it even after it lost the focus. The window is matched
// by its application; among several windows of that application the one whose
// title still matches is preferred. It never raises the step's own
// application, nor a window a dialog of its application holds, since acting
// in it would go past a question nobody answered. It is a best effort: the
// look that follows still checks the front window. title is already
// substituted. A step that does not hold the desktop moves no window.
func (r *run) bringForward(ctx context.Context, index int, app, title string) {
	if r.lease == nil {
		return
	}
	target := r.recordedWindow(app, title)
	if target == nil {
		return
	}
	// Already acting on the best window? Leave it; only raise when a better
	// window than the one in front is open.
	if front := r.driver.FocusedWindow(); front.Known() && front.Handle == target.Handle {
		return
	}
	if els, err := r.elementsIfAvailable(); err == nil && r.heldByDialog(els, target, app, title) {
		return
	}
	if err := r.driver.Raise(*target); err != nil {
		return
	}
	logAction(r.timeline, index, fmt.Sprintf("bringing %q to the front", target.Title))
	_ = sleep(ctx, r.exec.pacing.foreground)
}

// recordedWindow chooses the window bringForward raises, or returns nil
// when none is open. title is already substituted.
func (r *run) recordedWindow(app, title string) *desktop.WindowID {
	if app == "" && title == "" {
		return nil
	}
	// Choose the best window before looking at the focused one: a window of
	// the recorded app whose title still matches is preferred, so a second
	// document of the same application does not win just by holding the
	// focus; any window of the app is the fallback.
	windows := r.driver.Windows()
	var any *desktop.WindowID
	for i := range windows {
		w := windows[i]
		if r.driver.Owned(w) || !windowMatchesRecorded(w, app, title) {
			continue
		}
		if any == nil {
			any = &windows[i]
		}
		if title != "" && desktop.WindowMatches(w.Title, title) {
			return &windows[i]
		}
	}
	return any
}

// heldByDialog reports whether a dialog in front holds the recorded
// window; see dialogHolds. A front window it cannot read may be such a
// dialog, so it holds the window too; only no window in front holds none.
func (r *run) heldByDialog(els desktop.Elements, target *desktop.WindowID, app, title string) bool {
	front, err := els.FrontWindow()
	if errors.Is(err, desktop.ErrNoWindow) {
		return false
	}
	return err != nil || r.dialogHolds(front, target, app, title)
}

// dialogHolds reports whether the window in front is a dialog that holds
// the recorded window of app, titled title: a dialog of that application,
// else of target's, the window a step would bring forward, else of the
// step's own. Only its title makes the dialog the recorded window itself,
// since target may be any window of the application when no title
// matches. title is already substituted.
func (r *run) dialogHolds(front desktop.Element, target *desktop.WindowID, app, title string) bool {
	if front.Role != desktop.RoleDialog {
		return false
	}
	if title != "" && desktop.WindowMatches(front.Name, title) {
		return false
	}
	if app == "" && target != nil {
		app = target.App
	}
	app = cmp.Or(app, r.workApp)
	return app == "" || front.App == "" || strings.EqualFold(front.App, app)
}

// describeDialog says which dialog is in front and the text it shows, so
// a step that stops on a dialog it was not told about names it.
func describeDialog(els desktop.Elements, dialog desktop.Element) string {
	var texts []string
	if outline, err := els.Outline(dialog, 0); err == nil {
		for _, e := range outline {
			if e.Role != desktop.RoleText {
				continue
			}
			if text := cmp.Or(strings.TrimSpace(e.Name), strings.TrimSpace(e.Value)); text != "" {
				texts = append(texts, text)
			}
		}
	}
	what := "a dialog"
	if dialog.Name != "" {
		what = fmt.Sprintf("the dialog %q", dialog.Name)
	}
	if len(texts) == 0 {
		return what + " is in front"
	}
	return fmt.Sprintf("%s is in front, showing %s", what, agentstep.QuoteShort(strings.Join(texts, " ")))
}

// proveValue marks a typed field whose value, read back after the typing,
// is the text typed; see recordedElement.SetsValue. The field must still
// be the one the typing began in.
func (r *run) proveValue(element *recordedElement, text string) {
	if element.Selector.Role != desktop.RoleTextField || strings.TrimSpace(text) == "" || strings.ContainsAny(text, "\r\n") {
		return
	}
	e, err := r.focusedElement()
	if err != nil {
		return
	}
	same := r.recordElement(e, nil, "")
	element.SetsValue = same != nil && same.Selector == element.Selector &&
		desktop.NormalizeText(e.Value) == desktop.NormalizeText(r.substitute(text))
}

// plainClick reports a single left click without modifiers: the one
// click an element can perform itself.
func plainClick(action computeruse.Action) bool {
	return action.Kind == computeruse.KindClick && (action.Button == "" || action.Button == "left") && action.Count <= 1 && len(action.Modifiers) == 0
}

// directInput names the pattern a recorded action replays through under
// input: direct, when it has one: a plain click presses, toggles, selects,
// or opens by the element's role, and a typing proven to set the field's
// value sets it. Anything else keeps the pointer and keys.
func directInput(rec recordedAction) (desktop.Pattern, bool) {
	if rec.Element == nil {
		return "", false
	}
	role := rec.Element.Selector.Role
	switch {
	case rec.Action.Kind == computeruse.KindType:
		return desktop.PatternSetValue, rec.Element.SetsValue && role == desktop.RoleTextField
	case !plainClick(rec.Action):
		return "", false
	}
	switch role {
	case desktop.RoleButton, desktop.RoleMenuItem, desktop.RoleLink, desktop.RoleOther:
		return desktop.PatternInvoke, true
	case desktop.RoleCheckbox:
		return desktop.PatternToggle, true
	case desktop.RoleRadio, desktop.RoleListItem, desktop.RoleTab, desktop.RoleCell:
		return desktop.PatternSelect, true
	case desktop.RoleComboBox:
		return desktop.PatternExpand, true
	}
	return "", false
}

// patternOnly reports a recorded action that replays with no pointer or
// key input and moves no window or the focus: a wait, or a click or a
// typing its element performs itself through a pattern, under direct or as
// the model's click on it did. A click that focuses a text field moves the
// focus, and choosing an option, or a list box's option, may press keys.
func patternOnly(rec recordedAction, direct bool) bool {
	if rec.Element == nil {
		return rec.Action.Kind == computeruse.KindWait
	}
	if choosesOption(desktop.Element{Role: rec.Element.Selector.Role, Path: rec.Element.Path}) {
		return false
	}
	_, ok := directInput(rec)
	return ok && (direct || rec.Invoked)
}

// recordedApp is the application a recorded action works in: its
// element's, or the one the step works in.
func (r *run) recordedApp(rec recordedAction) string {
	if rec.Element != nil && rec.Element.App != "" {
		return rec.Element.App
	}
	return r.homeApp()
}

// applyPattern has an element perform a pattern. A pattern can send keys of
// its own, as choosing an option of Chromium's list box does; they are the
// step's input, so the desktop is not taken to be in a person's use. A
// pattern refused before it acted sent nothing, so a person's input just
// before it still counts, as does any a step without the desktop meets: its
// patterns send no keys, and the input is a person's that the step's next
// input must make way for. A pattern that failed once the element may have
// acted leaves the operation unsettled, unless it only opens a control,
// which changes nothing a second time would change again. An operation
// that ended first sent the element nothing: the reader waits for a still
// window under the operation's context before it has the element act.
func (r *run) applyPattern(els desktop.Elements, e desktop.Element, pattern desktop.Pattern, value string) error {
	err := els.Apply(e, pattern, value)
	if r.lease != nil && (err == nil || !desktop.Refused(err)) {
		r.driver.AssumeInputSent(time.Now())
	}
	if err == nil || !desktop.Refused(err) {
		r.acted = true
	}
	ended := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	if err != nil && !desktop.Refused(err) && !ended && pattern != desktop.PatternExpand {
		r.unsettled = describeElement(e)
	}
	return err
}

// choosesOption reports an option of a list box's menu, which is chosen
// through its own pattern under either input: on macOS the menu showing it
// is drawn apart from the window, so the option has no place there that a
// click could aim at.
func choosesOption(e desktop.Element) bool {
	return e.Role == desktop.RoleMenuItem && slices.ContainsFunc(e.Path, func(step desktop.PathStep) bool {
		return step.Role == desktop.RoleComboBox
	})
}

// patternVerbs say what a pattern did, or could not do, to an element.
var patternVerbs = map[desktop.Pattern]string{
	desktop.PatternInvoke: "invoked", desktop.PatternToggle: "toggled", desktop.PatternSelect: "selected",
	desktop.PatternExpand: "opened", desktop.PatternSetValue: "set",
}

// describeDirect summarizes a recorded action an element performed itself.
func describeDirect(pattern desktop.Pattern, rec recordedAction) string {
	if pattern == desktop.PatternSetValue {
		return fmt.Sprintf("set %s to %q", rec.Element.describe(), rec.Action.Text)
	}
	return fmt.Sprintf("%s %s", pattern, rec.Element.describe())
}

// directReason says why an element could not perform a pattern.
func directReason(err error) string {
	switch {
	case errors.Is(err, desktop.ErrDisabled):
		return "it is disabled"
	case errors.Is(err, desktop.ErrNotFound):
		return "it is not there"
	}
	return err.Error()
}

// direct has an element perform a recorded action itself, under input:
// direct, when the action and the element allow it: a plain click on a
// button presses it, on a checkbox toggles it, on a list item selects it,
// on a combo box opens it, and on a field focuses it; a typing proven to
// set the field's value sets it. It reports done when the action ran and
// a reason when it could not; neither means the element offers no pattern
// for the action, which then runs on the screen. An element that is
// disabled or gone is looked at again within findWithin, as a missing one
// is, since the application may still be getting ready. A step that does
// not hold the desktop gets desktop.ErrForeground for an element whose
// pattern brings its window forward. An action the element may have
// performed without saying so, as when the application does not answer in
// time, is noted in outcome as unsure.
func (r *run) direct(ctx context.Context, index, position, total int, els desktop.Elements, rec recordedAction, found desktop.Element, findWithin time.Duration, outcome *replayOutcome) (bool, string, error) {
	pattern, ok := directInput(rec)
	if !ok {
		if plainClick(rec.Action) && rec.Element.Selector.Role == desktop.RoleTextField {
			if err := els.Focus(found); err != nil {
				return false, fmt.Sprintf("%s could not take the focus at turn %d of %d: %v", rec.Element.describe(), position+1, total, err), nil
			}
			logAction(r.timeline, index, "replay by element: focus "+rec.Element.describe())
			return true, "", nil
		}
		return false, "", nil
	}
	value := ""
	if pattern == desktop.PatternSetValue {
		value = r.substitute(rec.Action.Text)
	}
	deadline := time.Now().Add(findWithin)
	for {
		// The element is found again on each try, so where it is now is
		// checked each time, as the first try's was.
		if own, owned := r.elementOffLimits(found); owned {
			return false, fmt.Sprintf("%s at turn %d of %d: %s", rec.Element.describe(), position+1, total, r.offLimitsMessage(own)), nil
		}
		if why, refused := r.refusedElement(found); refused {
			return false, fmt.Sprintf("%s at turn %d of %d: %s", rec.Element.describe(), position+1, total, why), nil
		}
		// A checkbox found again may have reached its state meanwhile, and
		// a toggle would then undo it.
		if rec.Checked != nil {
			state, known := checkedState(found)
			if !known {
				return false, fmt.Sprintf("%s does not say whether it is checked, at turn %d of %d", rec.Element.describe(), position+1, total), nil
			}
			if state == *rec.Checked {
				logAction(r.timeline, index, fmt.Sprintf("replay by element: %s is already %s", rec.Element.describe(), checkedWord(state)))
				return true, "", nil
			}
		}
		err := r.applyPattern(els, found, pattern, value)
		switch {
		case err == nil:
			// A value is set only once the field reads it back, as the act
			// proved it; otherwise the field is emptied and gets it as keys,
			// which are checked in turn.
			if pattern == desktop.PatternSetValue {
				read, err := r.readBack(ctx, els, *rec.Element, value)
				if err != nil {
					return false, "", err
				}
				if read == nil {
					logAction(r.timeline, index, rec.Element.describe()+" does not read back the value set; typing it instead")
					if err := r.applyPattern(els, found, desktop.PatternSetValue, ""); err != nil {
						return false, fmt.Sprintf("%s does not read back the value set at turn %d of %d and could not be emptied: %v", rec.Element.describe(), position+1, total, err), nil
					}
					return false, "", nil
				}
			}
			logAction(r.timeline, index, "replay by element: "+describeDirect(pattern, rec))
			return true, "", nil
		case errors.Is(err, desktop.ErrNoPattern):
			logAction(r.timeline, index, fmt.Sprintf("%s offers no %s pattern; using the screen", rec.Element.describe(), pattern))
			return false, "", nil
		case errors.Is(err, desktop.ErrForeground):
			// Only a step without the desktop is refused; its caller takes it.
			return false, "", err
		case errors.Is(err, desktop.ErrDisabled) || errors.Is(err, desktop.ErrNotFound):
			// The element is looked for again until it is there, never
			// tried again as it was, which may now name another element.
			for {
				if !time.Now().Before(deadline) {
					return false, fmt.Sprintf("%s could not be %s within %s at turn %d of %d: %s", rec.Element.describe(), patternVerbs[pattern], findWithin, position+1, total, directReason(err)), nil
				}
				if err := sleep(ctx, min(r.exec.pacing.exactPoll, time.Until(deadline))); err != nil {
					return false, "", err
				}
				again, reason, err := r.resolveElement(ctx, index, els, *rec.Element, 0)
				if err != nil {
					return false, "", err
				}
				if reason == "" {
					found = again
					break
				}
			}
		default:
			if !desktop.Refused(err) {
				outcome.unsure = &rec
			}
			return false, fmt.Sprintf("%s could not be %s at turn %d of %d: %v", rec.Element.describe(), patternVerbs[pattern], position+1, total, err), nil
		}
	}
}

// replayByElement replays one turn on the elements it recorded, through
// their own patterns under direct when the action and element allow it.
// An action an element performs itself runs in the background; any other
// holds the desktop from the look that finds its element. It returns the
// reason the turn missed, or "" when every action ran.
func (r *run) replayByElement(ctx context.Context, index, position, total int, turn recordedTurn, els desktop.Elements, findWithin time.Duration, direct bool, outcome *replayOutcome) (string, error) {
	// onScreen is the action an element could not perform itself, which is
	// looked for again holding the desktop and sent on the screen.
	onScreen := -1
	for i := 0; i < len(turn.Actions); i++ {
		rec := turn.Actions[i]
		if !patternOnly(rec, direct) {
			if err := r.takeDesktop(ctx, r.recordedApp(rec)); err != nil {
				return "", err
			}
		}
		// Every action waits for a person using the desktop to stop, so a
		// click or text never lands in their window.
		if _, err := r.resumeAfterPerson(ctx, index); err != nil {
			return "", err
		}
		// A screen a handler clears is cleared before the action, so the
		// action never lands on it, or through it on the element behind; an
		// action on an element clears it as it looks for the element.
		if rec.Element == nil {
			if _, err := r.clearScreens(ctx, index); err != nil {
				return "", err
			}
		}
		action := rec.Action
		// replacing is the field whose selected text a replayed value types
		// over, read back once the keys are sent.
		var replacing *desktop.Element
		if rec.Element == nil {
			logAction(r.timeline, index, "replay "+describeAction(action))
		} else {
			found, reason, err := r.resolveElement(ctx, index, els, *rec.Element, findWithin)
			if err != nil {
				return "", err
			}
			if reason != "" {
				return fmt.Sprintf("%s was not found within %s at turn %d of %d: %s", rec.Element.describe(), findWithin, position+1, total, reason), nil
			}
			if own, owned := r.elementOffLimits(found); owned {
				return fmt.Sprintf("%s at turn %d of %d: %s", rec.Element.describe(), position+1, total, r.offLimitsMessage(own)), nil
			}
			if why, refused := r.refusedElement(found); refused {
				return fmt.Sprintf("%s at turn %d of %d: %s", rec.Element.describe(), position+1, total, why), nil
			}
			if action.Kind == computeruse.KindChoose {
				reason, unsure, err := r.choose(ctx, index, els, found, r.substitute(action.Text))
				if err != nil {
					return "", err
				}
				if unsure {
					outcome.unsure = &rec
				}
				if reason != "" {
					return fmt.Sprintf("%s at turn %d of %d: %s", rec.Element.describe(), position+1, total, reason), nil
				}
				outcome.actions++
				outcome.carried = append(outcome.carried, rec)
				continue
			}
			if rec.Checked != nil {
				state, known := checkedState(found)
				if !known {
					return fmt.Sprintf("%s does not say whether it is checked, at turn %d of %d", rec.Element.describe(), position+1, total), nil
				}
				if state == *rec.Checked {
					logAction(r.timeline, index, fmt.Sprintf("replay by element: %s is already %s", rec.Element.describe(), checkedWord(state)))
					continue
				}
			}
			if (direct || rec.Invoked || choosesOption(found)) && i != onScreen {
				done, reason, err := r.direct(ctx, index, position, total, els, rec, found, findWithin, outcome)
				// An element whose pattern brings its window forward performs it
				// once the step holds the desktop, from a fresh look.
				if errors.Is(err, desktop.ErrForeground) {
					if err := r.takeDesktop(ctx, r.recordedApp(rec)); err != nil {
						return "", err
					}
					i--
					continue
				}
				if err != nil || reason != "" {
					return reason, err
				}
				if done {
					outcome.actions++
					outcome.carried = append(outcome.carried, rec)
					if reason, err := r.confirmChecked(ctx, els, rec, position, total, findWithin); err != nil || reason != "" {
						return reason, err
					}
					continue
				}
				// The element offers no pattern for the action, which is sent
				// on the screen; without the desktop the step takes it and
				// looks for the element again where the input will land.
				if r.lease == nil {
					if err := r.takeDesktop(ctx, r.recordedApp(rec)); err != nil {
						return "", err
					}
					onScreen = i
					i--
					continue
				}
			}
			var at image.Point
			switch action.Kind { //nolint:exhaustive // Every other recorded kind acts at a point on its element.
			case computeruse.KindType, computeruse.KindKey, computeruse.KindHoldKey:
				if err := els.Focus(found); err != nil {
					return fmt.Sprintf("%s could not take the focus at turn %d of %d: %v", rec.Element.describe(), position+1, total, err), nil
				}
				if rec.Invoked && action.Kind == computeruse.KindType {
					if reason := r.selectForReplacement(ctx, rec, found, action, position, total); reason != "" {
						return reason, ctx.Err()
					}
					replacing = &found
				}
			default:
				at = rec.Element.point(found)
				if action.Point != nil {
					action.Point = &computeruse.Point{X: at.X, Y: at.Y}
				}
				if len(action.Path) > 0 {
					shift := at.Sub(image.Pt(action.Path[0].X, action.Path[0].Y))
					action.Path = slices.Clone(action.Path)
					for i := range action.Path {
						action.Path[i] = computeruse.Point{X: action.Path[i].X + shift.X, Y: action.Path[i].Y + shift.Y}
					}
				}
			}
			logAction(r.timeline, index, "replay by element: "+describeRecorded(rec, at))
		}
		outcome.actions++
		if result := r.runAction(ctx, action, identity, nil, computeruse.ImageLimit{}); result.Failed() {
			return fmt.Sprintf("%s failed at turn %d of %d: %s", describeAction(action), position+1, total, result.Error), ctx.Err()
		}
		if replacing != nil {
			if field, wrong := r.notReplaced(ctx, *replacing, r.substitute(action.Text)); wrong {
				return fmt.Sprintf("%s shows %q at turn %d of %d, not the value replayed into it", rec.Element.describe(), r.modelValue(field, ""), position+1, total), ctx.Err()
			}
		}
		outcome.carried = append(outcome.carried, rec)
		if reason, err := r.confirmChecked(ctx, els, rec, position, total, findWithin); err != nil || reason != "" {
			return reason, err
		}
	}
	return "", nil
}

// selectForReplacement selects the text of the field a recorded value goes
// into, when the act set the value through the field and the field now
// takes it only as keys, so the keys replace the text as the value did,
// and deletes the selection for an empty value, which no key types. The
// keys go as any replayed key does, never to a window the step does not
// operate, and none goes, nor the value after them, once the focus is known
// to have left the field. It says why it could not.
func (r *run) selectForReplacement(ctx context.Context, rec recordedAction, field desktop.Element, action computeruse.Action, position, total int) string {
	lost := fmt.Sprintf("%s lost the focus at turn %d of %d before its text was replaced", rec.Element.describe(), position+1, total)
	chords := []string{r.selectAllChord()}
	if r.substitute(action.Text) == "" {
		chords = append(chords, string(desktop.KeyBackspace))
	}
	for _, chord := range chords {
		if r.focusLeft(field) {
			return lost
		}
		keys := computeruse.Action{Kind: computeruse.KindKey, Keys: computeruse.SplitKeys(chord)}
		if result := r.runAction(ctx, keys, identity, nil, computeruse.ImageLimit{}); result.Failed() {
			return fmt.Sprintf("%s could not have its text replaced at turn %d of %d: %s", rec.Element.describe(), position+1, total, result.Error)
		}
	}
	// The value is typed next, into the field only.
	if r.focusLeft(field) {
		return lost
	}
	return ""
}

// confirmChecked waits, for a click that leaves its checkbox in a state,
// until the checkbox is in it, and says why it is not.
func (r *run) confirmChecked(ctx context.Context, els desktop.Elements, rec recordedAction, position, total int, findWithin time.Duration) (string, error) {
	if rec.Checked == nil || rec.Element == nil {
		return "", nil
	}
	reason, err := r.awaitChecked(ctx, els, *rec.Element, *rec.Checked, findWithin)
	if err != nil || reason == "" {
		return "", err
	}
	return fmt.Sprintf("%s at turn %d of %d: %s", rec.Element.describe(), position+1, total, reason), nil
}

// awaitLandmarks checks the screen an element replay ends on: the window
// in front and the landmarks, looking again until they are there or
// findWithin passes. It returns the reason they are not.
func (r *run) awaitLandmarks(ctx context.Context, index int, els desktop.Elements, entry recording, findWithin time.Duration) (string, error) {
	deadline := time.Now().Add(findWithin)
	app, title := cmp.Or(entry.App, r.homeApp()), r.substitute(entry.Window)
	for {
		if err := r.reach(ctx, app, title); err != nil {
			return "", err
		}
		if resumed, err := r.resumeAfterPerson(ctx, index); err != nil {
			return "", err
		} else if resumed {
			deadline = time.Now().Add(findWithin)
		}
		handled, err := r.handleScreens(ctx, index)
		if err != nil {
			return "", err
		}
		if handled {
			deadline = time.Now().Add(findWithin)
		}
		// A handler may have read another window.
		if err := r.reach(ctx, app, title); err != nil {
			return "", err
		}
		reason, err := r.lookLandmarks(els, entry)
		if err != nil || reason == "" {
			return reason, err
		}
		if handled {
			continue
		}
		if !time.Now().Before(deadline) {
			return reason, nil
		}
		if err := r.pollSleep(ctx, min(r.exec.pacing.exactPoll, time.Until(deadline))); err != nil {
			return "", err
		}
	}
}

func (r *run) lookLandmarks(els desktop.Elements, entry recording) (string, error) {
	front, err := els.FrontWindow()
	if errors.Is(err, desktop.ErrNoWindow) {
		return err.Error(), nil
	}
	if err != nil {
		return "", err
	}
	if ok, _ := r.frontMatches(front, entry.App, entry.Window); !ok {
		if entry.App != "" && front.App != "" {
			return fmt.Sprintf("the app after the last turn is %q, not %q", front.App, entry.App), nil
		}
		return fmt.Sprintf("the window after the last turn is %q, not %q", front.Name, r.substitute(entry.Window)), nil
	}
	for _, landmark := range entry.Landmarks {
		if _, reason, err := r.lookRecorded(els, landmark); err != nil {
			return "", err
		} else if reason != "" {
			return fmt.Sprintf("%s is not there after the last turn: %s", landmark.describe(), reason), nil
		}
	}
	return "", nil
}
