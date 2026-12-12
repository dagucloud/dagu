// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package computer

import (
	"errors"
	"fmt"
	"image"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/desktop"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/llm/computeruse"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agentstep"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// meetWait bounds how long a test waits for something a correct step does
// at once, so a step that never does it fails the test rather than hang it.
const meetWait = 10 * time.Second

// inBackground is a desktop where app's form is open behind a window of
// notes, which has the keyboard focus and shows none of the form's
// elements, so a step that read the window in front would not find them.
// It returns the form's elements.
func inBackground(t *testing.T, app string) (*testRun, *fakeElements) {
	t.Helper()
	run := elementRun(t)
	form := newFakeElements()
	form.asApp(app)
	notes := desktop.WindowID{Handle: 1, Title: "メモ", PID: 10, App: "notes", Bounds: image.Rect(0, 0, 800, 600)}
	own := desktop.WindowID{Handle: 2, Title: form.window.Name, PID: 20, App: app, Bounds: form.window.Bounds}
	run.backend.windows = []desktop.WindowID{notes, own}
	run.backend.focusOn(notes)
	run.elements.show(desktop.Element{Role: desktop.RoleWindow, Name: notes.Title, App: notes.App, Window: notes.Title, Bounds: notes.Bounds}, nil)
	run.openBehind(own.Handle, form)
	return run, form
}

// savesIn is a step that works in app's form by its elements alone: it
// saves the form through the 保存 button's own pattern, checks the window
// and the notice, reads the amount, and waits.
func savesIn(app string) string {
	return fmt.Sprintf(`{"ai": "never", "input": "direct", "idle": "100ms", "do": [
		{"act": {"instruction": "Save the invoice", "recorded": {"windows": [{"click": {"app": %[1]q, "role": "button", "id": "saveButton"}}]}}},
		{"expect": {"window": "経費精算*"}},
		{"expect": {"text": "保存しました"}},
		{"extract": {"instruction": "The amount", "schema": {"type": "object", "properties": {"amount": {"type": "string"}}},
			"fields": {"windows": {"amount": {"app": %[1]q, "role": "text_field", "id": "amountBox"}}}}},
		{"wait": "10ms"}]}`, app)
}

// pointerSave is a step that saves the expense form with a click of the
// pointer on its 保存 button.
const pointerSave = `{"ai": "never", "idle": "100ms", "do": [{"act": {"instruction": "Save the invoice",
	"recorded": {"windows": [{"click": {"app": "expense", "role": "button", "id": "saveButton"}}]}}}]}`

// holdDesktop holds the desktop as another step would, until the returned
// lease is released.
func holdDesktop(t *testing.T, lockDir string) *desktopLease {
	t.Helper()
	quiet := &agentstep.Timeline{Log: io.Discard, Masker: agentstep.NewMasker(nil, nil), Update: func(func(*ir.AgentSession)) {}}
	lease, err := acquireDesktop(t.Context(), lockDir, quiet)
	require.NoError(t, err)
	return lease
}

// waitsFor returns a progress hook that closes the channel once the step
// waits for reason, and that channel.
func waitsFor(reason string) (func(*ir.AgentSession), <-chan struct{}) {
	waiting := make(chan struct{})
	var once sync.Once
	return func(s *ir.AgentSession) {
		if slices.Contains(waitReasons(s), reason) {
			once.Do(func() { close(waiting) })
		}
	}, waiting
}

// await fails the test unless ch closes within meetWait.
func await(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(meetWait):
		t.Fatalf("%s did not happen", what)
	}
}

// A step whose operations send no pointer or key input, a pattern, exact
// checks, an extract from elements, and a wait, runs while a person keeps
// using the desktop, in its app's window behind theirs: it waits for
// nobody, brings no window forward, and never reads the window in front.
func TestElementStepRunsBesideAPerson(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run, form := inBackground(t, "expense")
		run.backend.personKeepsUsing(1000)
		execution := run.execute(savesIn("expense"), nil)
		require.NoError(t, execution.err)
		session := execution.exec.GetAgentSession()
		assert.Equal(t, []string{"act:cache-hit", "expect:completed", "expect:completed", "extract:cache-hit", "wait:completed"}, eventNames(session))
		assert.Empty(t, waitReasons(session), "the step waits for no person and no other step")
		assert.Equal(t, []string{"invoke saveButton"}, run.backend.inputs())
		assert.Equal(t, map[string]any{"amount": "12,000"}, execution.exec.GetOutputs())
		assert.Empty(t, run.backend.raised, "no window is brought forward")
		assert.Zero(t, run.elements.reads, "the window in front is never read")
		assert.Positive(t, form.reads)
	})
}

// Two steps that work in two apps by their elements alone run at once:
// each step's save waits until the other step has saved too, which only
// steps running at the same time can both do.
func TestElementStepsOfTwoAppsRunAtOnce(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		expense, expenseForm := inBackground(t, "expense")
		ledger, ledgerForm := inBackground(t, "ledger")
		ledger.desktopLock = expense.desktopLock
		var mu sync.Mutex
		met := 0
		meet := func(mine chan struct{}, theirs <-chan struct{}) func(desktop.Element, desktop.Pattern, string) {
			var once sync.Once
			return func(desktop.Element, desktop.Pattern, string) {
				once.Do(func() {
					close(mine)
					select {
					case <-theirs:
						mu.Lock()
						met++
						mu.Unlock()
					case <-time.After(meetWait):
					}
				})
			}
		}
		expenseSaved, ledgerSaved := make(chan struct{}), make(chan struct{})
		expenseForm.onApply = meet(expenseSaved, ledgerSaved)
		ledgerForm.onApply = meet(ledgerSaved, expenseSaved)

		results := make(chan error, 2)
		go func() { results <- expense.execute(savesIn("expense"), nil).err }()
		go func() { results <- ledger.execute(savesIn("ledger"), nil).err }()
		require.NoError(t, <-results)
		require.NoError(t, <-results)
		assert.Equal(t, 2, met, "each step saved while the other one ran")
	})
}

// A step that clicks with the pointer waits while another step holds the
// desktop, sending nothing meanwhile, then for a person to stop using it,
// and only then clicks.
func TestPointerStepWaitsForTheDesktopAndThePerson(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := elementRun(t)
		run.backend.windows = []desktop.WindowID{{Handle: 2, Title: expenseWindow().Name, PID: 20, App: "expense"}}
		holder := holdDesktop(t, run.desktopLock)
		progress, waiting := waitsFor(waitReasonDesktop)
		run.onProgress = progress
		run.backend.personKeepsUsing(2)
		done := make(chan *stepExecution, 1)
		go func() { done <- run.execute(pointerSave, nil) }()

		await(t, waiting, "the wait for the desktop")
		assert.Empty(t, run.backend.inputs(), "nothing is sent while another step holds the desktop")
		holder.release()
		execution := <-done
		require.NoError(t, execution.err)
		assert.Equal(t, []string{"move 235,194", "left down #1"}, run.backend.inputs())
		assert.Equal(t, []string{waitReasonDesktop, waitReasonPerson}, waitReasons(execution.exec.GetAgentSession()))
	})
}

// While a step holds the desktop, a step that clicks waits and sends
// nothing, and a step working in another app by its elements runs to its
// end; the clicking step's input follows all of the holder's.
func TestNoStepSendsInputWhileAnotherHoldsTheDesktop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var pressed []string
		press := func(name string) func() {
			return func() {
				mu.Lock()
				pressed = append(pressed, name)
				mu.Unlock()
			}
		}

		model := newTestRun(t)
		model.backend.onPress = press("model")
		clicker := elementRun(t)
		clicker.desktopLock = model.desktopLock
		clicker.backend.windows = []desktop.WindowID{{Handle: 2, Title: expenseWindow().Name, PID: 20, App: "expense"}}
		clicker.backend.onPress = press("clicker")
		elements, _ := inBackground(t, "ledger")
		elements.desktopLock = model.desktopLock

		var heldInput []string
		waiting := make(chan struct{})
		var once sync.Once
		clicker.onProgress = func(s *ir.AgentSession) {
			if slices.Contains(waitReasons(s), waitReasonDesktop) {
				once.Do(func() {
					heldInput = clicker.backend.inputs()
					close(waiting)
				})
			}
		}
		holding, elementsDone := make(chan struct{}), make(chan struct{})
		var first sync.Once
		model.sessions = []*scriptedSession{{
			turns: []*computeruse.Turn{actions(clickAt(1, 1)), done("Clicked")},
			// The model's first turn holds the desktop until the other two steps
			// have waited for it and run beside it.
			onNext: func() {
				first.Do(func() {
					close(holding)
					for _, ch := range []<-chan struct{}{waiting, elementsDone} {
						select {
						case <-ch:
						case <-time.After(meetWait):
						}
					}
				})
			},
		}}

		modelDone, clickerDone := make(chan error, 1), make(chan error, 1)
		go func() { modelDone <- model.execute(`{"idle": "0", "do": [{"act": "Click"}]}`, nil).err }()
		await(t, holding, "the model's first turn")
		go func() { clickerDone <- clicker.execute(pointerSave, nil).err }()
		elementsResult := elements.execute(savesIn("ledger"), nil)
		close(elementsDone)

		require.NoError(t, elementsResult.err, "a step working by elements runs while another holds the desktop")
		assert.Equal(t, []string{"invoke saveButton"}, elements.backend.inputs())
		require.NoError(t, <-modelDone)
		require.NoError(t, <-clickerDone)
		assert.Empty(t, heldInput, "the clicking step sent nothing while the model's step held the desktop")
		assert.Equal(t, []string{"model", "clicker"}, pressed)
	})
}

// Anything that moves the foreground takes the desktop: focusing a field,
// which on Windows brings its window forward, a pattern the system
// performs by bringing the window forward, restoring a minimized window,
// and a launch, whose window comes forward. Each waits while another step
// holds the desktop and does nothing meanwhile.
func TestMovingTheForegroundTakesTheDesktop(t *testing.T) {
	t.Parallel()

	form := desktop.WindowID{Handle: 2, Title: expenseWindow().Name, PID: 20, App: "expense"}
	for _, tc := range []struct {
		name   string
		steps  string
		window desktop.WindowID
		// effect is what the step did, read once it ran.
		effect func(run *testRun) any
		want   any
		// prepare readies the desktop before the step runs.
		prepare func(run *testRun)
	}{
		{
			name:   "focus a field",
			steps:  `{"ai": "never", "input": "direct", "idle": "0", "do": [{"act": {"instruction": "Focus the amount", "recorded": {"windows": [{"click": {"app": "expense", "role": "text_field", "id": "amountBox"}}]}}}]}`,
			window: form,
			effect: func(run *testRun) any { return run.backend.inputs() },
			want:   []string{"focus amountBox"},
		},
		{
			name:    "a pattern that brings its window forward",
			steps:   savesIn("expense"),
			window:  form,
			prepare: func(run *testRun) { run.elements.bringsForward("saveButton") },
			effect:  func(run *testRun) any { return run.backend.inputs() },
			want:    []string{"invoke saveButton"},
		},
		{
			name:   "restore a minimized window",
			steps:  savesIn("expense"),
			window: desktop.WindowID{Handle: form.Handle, Title: form.Title, PID: form.PID, App: form.App, Minimized: true},
			effect: func(run *testRun) any { return len(run.backend.raisedWindows()) },
			want:   1,
		},
		{
			name:   "launch",
			steps:  `{"ai": "never", "idle": "0", "do": [{"launch": "C:\\Apps\\expense.exe"}]}`,
			window: form,
			// The launch is logged as the desktop's input, so the wait shows
			// that nothing launched while another step held the desktop.
			prepare: func(run *testRun) { run.onLaunch = func() { run.backend.record("launch") } },
			effect:  func(run *testRun) any { return run.backend.inputs() },
			want:    []string{"launch"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				run := elementRun(t)
				run.backend.windows = []desktop.WindowID{tc.window}
				if tc.prepare != nil {
					tc.prepare(run)
				}
				holder := holdDesktop(t, run.desktopLock)
				progress, waiting := waitsFor(waitReasonDesktop)
				run.onProgress = progress
				done := make(chan *stepExecution, 1)
				go func() { done <- run.execute(tc.steps, nil) }()

				await(t, waiting, "the wait for the desktop")
				assert.Empty(t, run.backend.inputs())
				assert.Empty(t, run.backend.raisedWindows())
				holder.release()
				execution := <-done
				require.NoError(t, execution.err)
				assert.Equal(t, tc.want, tc.effect(run))
			})
		})
	}
}

// Two steps working in one app take turns, since they share its windows:
// the second waits for the app until the first step ends, though neither
// holds the desktop.
func TestStepsOfOneAppTakeTurns(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var applied []string
		first, firstForm := inBackground(t, "expense")
		second, secondForm := inBackground(t, "expense")
		second.desktopLock = first.desktopLock
		progress, secondWaits := waitsFor(waitReasonApp)
		second.onProgress = progress
		// The first step's first save holds it until the second step waits
		// for the app.
		firstSaving := make(chan struct{})
		var once sync.Once
		firstForm.onApply = func(e desktop.Element, _ desktop.Pattern, _ string) {
			once.Do(func() {
				close(firstSaving)
				select {
				case <-secondWaits:
				case <-time.After(meetWait):
				}
			})
			mu.Lock()
			applied = append(applied, "first "+e.ID)
			mu.Unlock()
		}
		secondForm.onApply = func(e desktop.Element, _ desktop.Pattern, _ string) {
			mu.Lock()
			applied = append(applied, "second "+e.ID)
			mu.Unlock()
		}
		const saveBoth = `{"ai": "never", "input": "direct", "do": [{"act": {"instruction": "Save the invoice and the payment", "recorded": {"windows": [
		{"click": {"app": "expense", "role": "button", "id": "saveButton"}},
		{"click": {"app": "expense", "role": "button", "id": "paymentSaveButton"}}]}}}]}`

		firstDone := make(chan error, 1)
		go func() { firstDone <- first.execute(saveBoth, nil).err }()
		await(t, firstSaving, "the first step's save")
		execution := second.execute(saveBoth, nil)
		require.NoError(t, <-firstDone)
		require.NoError(t, execution.err)
		assert.Equal(t, []string{"first saveButton", "first paymentSaveButton", "second saveButton", "second paymentSaveButton"}, applied)
		assert.Equal(t, []string{waitReasonApp}, waitReasons(execution.exec.GetAgentSession()))
	})
}

// A pattern a step performs without the desktop hides nothing of a person's
// input: the step's next click still waits until they stop.
func TestPersonInputBeforeAPatternHoldsTheNextClick(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := elementRun(t)
		run.backend.windows = []desktop.WindowID{{Handle: 2, Title: expenseWindow().Name, PID: 20, App: "expense"}}
		run.backend.personKeepsUsing(3)
		execution := run.execute(`{"ai": "never", "idle": "100ms", "do": [
		{"act": {"instruction": "Save the invoice", "input": "direct", "recorded": {"windows": [{"click": {"app": "expense", "role": "button", "id": "saveButton"}}]}}},
		{"act": {"instruction": "Save the payment", "recorded": {"windows": [{"click": {"app": "expense", "role": "button", "id": "paymentSaveButton"}}]}}}]}`, nil)
		require.NoError(t, execution.err)
		assert.Equal(t, []string{waitReasonPerson}, waitReasons(execution.exec.GetAgentSession()))
		assert.Equal(t, []string{"invoke saveButton", "move 255,384", "left down #1"}, run.backend.inputs())
	})
}

// A handler's check that names no app reads the window the step works in
// while it looks for an element in the background, so the step neither
// takes the desktop nor brings a window forward for it.
func TestHandlerCheckReadsTheStepsWindowInTheBackground(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run, form := inBackground(t, "expense")
		run.backend.personKeepsUsing(1000)
		execution := run.execute(`{"ai": "never", "input": "direct", "idle": "100ms",
		"handle": [{"when": {"text": "すでに入力中"}, "recorded": {"windows": [{"click": {"role": "button", "name": "はい"}}]}}],
		"do": [{"act": {"instruction": "Save the invoice", "recorded": {"windows": [{"click": {"app": "expense", "role": "button", "id": "saveButton"}}]}}}]}`, nil)
		require.NoError(t, execution.err)
		assert.Empty(t, waitReasons(execution.exec.GetAgentSession()))
		assert.Equal(t, []string{"invoke saveButton"}, run.backend.inputs())
		assert.Empty(t, run.backend.raisedWindows())
		assert.Zero(t, run.elements.reads, "the window in front is never read")
		assert.Positive(t, form.reads)
	})
}

// A handler's check of another app takes that app for a moment; the step
// holds its own app again before an element of it performs a pattern.
func TestStepHoldsItsAppAfterAHandlerChecksAnother(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run, form := inBackground(t, "expense")
		appLock := filepath.Join(run.desktopLock, appLocksDir, appLockName("expense"))
		var heldByAnother error
		form.onApply = func(desktop.Element, desktop.Pattern, string) {
			lock := dirlock.New(appLock, nil)
			if heldByAnother = lock.TryLock(); heldByAnother == nil {
				_ = lock.Unlock()
			}
		}
		execution := run.execute(`{"ai": "never", "input": "direct",
		"handle": [{"when": {"element": {"app": "notes", "role": "button", "name": "閉じる"}}, "recorded": {"windows": [{"click": {"app": "notes", "role": "button", "name": "閉じる"}}]}}],
		"do": [{"act": {"instruction": "Save the invoice", "recorded": {"windows": [{"click": {"app": "expense", "role": "button", "id": "saveButton"}}]}}}]}`, nil)
		require.NoError(t, execution.err)
		assert.ErrorIs(t, heldByAnother, dirlock.ErrLockConflict, "the step held expense while its button performed the pattern")
	})
}

// A step holding the desktop that needs an app another step holds lets the
// desktop go while it waits for the app, so the two steps never wait for
// each other, and holds both once the app is free.
func TestStepLetsTheDesktopGoWhileItWaitsForAnApp(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		lockDir := filepath.Join(t.TempDir(), desktopLockName)
		quiet := &agentstep.Timeline{Log: io.Discard, Masker: agentstep.NewMasker(nil, nil), Update: func(func(*ir.AgentSession)) {}}
		other, err := acquireApp(t.Context(), lockDir, "ledger", quiet)
		require.NoError(t, err)
		waiting := make(chan struct{})
		var once sync.Once
		timeline := &agentstep.Timeline{Log: io.Discard, Masker: agentstep.NewMasker(nil, nil), Update: func(update func(*ir.AgentSession)) {
			session := &ir.AgentSession{}
			update(session)
			if slices.Contains(waitReasons(session), waitReasonApp) {
				once.Do(func() { close(waiting) })
			}
		}}
		r := &run{driver: desktop.New(newFakeBackend(800, 600)), lockDir: lockDir, timeline: timeline}
		require.NoError(t, r.takeDesktop(t.Context(), "expense"))
		done := make(chan error, 1)
		go func() { done <- r.takeDesktop(t.Context(), "ledger") }()

		await(t, waiting, "the wait for ledger")
		free, ok := tryLock(t.Context(), lockDir)
		require.True(t, ok, "the step let the desktop go while it waited")
		free.release()
		other.release()
		require.NoError(t, <-done)
		assert.True(t, r.holdsApp("ledger"))
		assert.NotNil(t, r.lease)
		r.releaseDesktop()
		r.app.release()
	})
}

// actsIn is a desktop where app's form is open behind a person's notes,
// as inBackground has it, and app is the one the run's step before this
// one worked in, so an act works in it from its first look.
func actsIn(t *testing.T, app string) (*testRun, *fakeElements) {
	t.Helper()
	run, form := inBackground(t, app)
	writeWorkApp(run.desktopLock, "run-1", app)
	return run, form
}

// An act whose model presses an element by its id runs while a person
// keeps using the desktop: it looks at its app's window alone, has the
// element perform its pattern there, waits for nobody, brings no window
// forward, and records the element under its own app, not the one in
// front of it.
func TestModelActRunsBesideAPerson(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run, form := actsIn(t, "expense")
		run.backend.personKeepsUsing(1000)
		session := &scriptedSession{turns: []*computeruse.Turn{
			actions(computeruse.Action{CallID: "s", Kind: computeruse.KindClick, ElementID: "e1"}),
			done("Saved"),
		}}
		run.sessions = []*scriptedSession{session}
		execution := run.execute(`{"idle": "100ms", "do": [{"act": "Save the invoice"}]}`, nil)
		require.NoError(t, execution.err)
		progress := execution.exec.GetAgentSession()
		assert.Equal(t, []string{"act:completed"}, eventNames(progress))
		assert.Empty(t, waitReasons(progress), "the act waits for no person and no other step")
		assert.Equal(t, []string{"invoke saveButton"}, run.backend.inputs())
		assert.Empty(t, run.backend.raisedWindows(), "no window is brought forward")
		assert.Zero(t, run.elements.reads, "the window in front is never read")
		assert.Positive(t, form.reads)
		assert.Contains(t, lifecycleMessages(progress), "Capturing only the windows of expense")
		recorded := lookupRecording(t, run, "Save the invoice")
		require.Len(t, recorded.Turns, 1)
		require.NotNil(t, recorded.Turns[0].Actions[0].Element)
		assert.Equal(t, "expense", recorded.Turns[0].Actions[0].Element.App)
	})
}

// An act takes the desktop for the first action its window cannot take
// where it is: a click at a position on the screen, or an element whose
// pattern brings its window forward. It waits for a person to pause, and
// brings the window the model saw to the front before the action.
func TestModelActTakesTheDesktopForInput(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		action  computeruse.Action
		prepare func(form *fakeElements)
		want    string
	}{
		{
			name:   "a click at a position",
			action: clickAt(30, 40),
			want:   "left down #1",
		},
		{
			name:    "a pattern that brings its window forward",
			action:  computeruse.Action{CallID: "s", Kind: computeruse.KindClick, ElementID: "e1"},
			prepare: func(form *fakeElements) { form.bringsForward("saveButton") },
			want:    "invoke saveButton",
		},
		{
			// The field still takes its value through the element, not keys.
			name:   "a field whose value brings its window forward",
			action: computeruse.Action{CallID: "s", Kind: computeruse.KindType, ElementID: "e1", Text: "1200"},
			prepare: func(form *fakeElements) {
				form.elements[2].Name = "金額"
				form.bringsForward("amountBox")
			},
			want: "set amountBox=1200",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				run, form := actsIn(t, "expense")
				if tc.prepare != nil {
					tc.prepare(form)
				}
				// The window in front is read once the act holds the desktop,
				// and shows the form then.
				run.backend.onRaise = func(desktop.WindowID) { run.elements.show(form.window, form.elements) }
				run.backend.personUses()
				run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{actions(tc.action), done("Saved")}}}
				execution := run.execute(`{"cache": false, "idle": "100ms", "do": [{"act": "Save the invoice"}]}`, nil)
				require.NoError(t, execution.err)
				progress := execution.exec.GetAgentSession()
				assert.Contains(t, waitReasons(progress), waitReasonPerson, "the act makes way for the person before its input")
				raised := run.backend.raisedWindows()
				require.NotEmpty(t, raised)
				assert.Equal(t, "expense", raised[0].App)
				assert.Contains(t, strings.Join(run.backend.inputs(), "\n"), tc.want)
			})
		})
	}
}

// On a desktop that sends input to one window where it is, an act's click
// at a position, typing and keys go to its own window behind the person's:
// the act waits for nobody, takes no desktop and brings no window forward.
// A chord with the command key, which an application runs only while it is
// active, still takes the desktop.
func TestModelActSendsInputToItsOwnWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		actions []computeruse.Action
		want    []string
		// desktop reports an act that takes the desktop.
		desktop bool
	}{
		{
			name: "a click, typing and a key",
			actions: []computeruse.Action{
				clickAt(30, 40),
				{CallID: "t", Kind: computeruse.KindType, Text: "1200"},
				{CallID: "k", Kind: computeruse.KindKey, Keys: []string{"shift", "tab"}},
			},
			want: []string{"click in expense #1", "type in expense 1200", "key in expense shift+tab"},
		},
		{
			name:    "a chord with the command key",
			actions: []computeruse.Action{{CallID: "k", Kind: computeruse.KindKey, Keys: []string{"cmd", "s"}}},
			want:    []string{"key meta", "key s"},
			desktop: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				run, form := actsIn(t, "expense")
				run.backend.sendsToWindows = true
				run.backend.onRaise = func(desktop.WindowID) { run.elements.show(form.window, form.elements) }
				run.backend.personUses()
				run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{actions(tc.actions...), done("Saved")}}}
				execution := run.execute(`{"cache": false, "idle": "100ms", "do": [{"act": "Save the invoice"}]}`, nil)
				require.NoError(t, execution.err)
				progress := execution.exec.GetAgentSession()
				assert.Equal(t, tc.want, run.backend.inputs())
				if tc.desktop {
					assert.NotEmpty(t, run.backend.raisedWindows(), "the act holds the desktop for the chord")
					return
				}
				assert.Empty(t, waitReasons(progress), "the act waits for no person and no other step")
				assert.Empty(t, run.backend.raisedWindows(), "no window is brought forward")
			})
		})
	}
}

// A window that cannot take input where it is gets it once the act holds
// the desktop, the action having sent nothing before.
func TestModelActFallsBackToTheDesktop(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run, form := actsIn(t, "expense")
		run.backend.sendsToWindows, run.backend.windowRefuses = true, true
		run.backend.onRaise = func(desktop.WindowID) { run.elements.show(form.window, form.elements) }
		run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{actions(clickAt(30, 40)), done("Saved")}}}
		execution := run.execute(`{"cache": false, "idle": "100ms", "do": [{"act": "Save the invoice"}]}`, nil)
		require.NoError(t, execution.err)
		raised := run.backend.raisedWindows()
		require.NotEmpty(t, raised)
		assert.Equal(t, "expense", raised[0].App)
		assert.Contains(t, strings.Join(run.backend.inputs(), "\n"), "left down #1")
	})
}

// A click where another window of the act's application covers its own is
// for the window the model saw there, so it goes to the desktop and never
// to the covered window.
func TestModelActClicksNoCoveredWindow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run, form := actsIn(t, "expense")
		run.backend.sendsToWindows = true
		run.backend.windowAt = func(int, int) desktop.WindowID {
			return desktop.WindowID{Handle: 3, Title: "明細", PID: 20, App: "expense", Bounds: image.Rect(0, 0, 800, 600)}
		}
		run.backend.onRaise = func(desktop.WindowID) { run.elements.show(form.window, form.elements) }
		run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{actions(clickAt(30, 40)), done("Saved")}}}
		_ = run.execute(`{"cache": false, "idle": "100ms", "do": [{"act": "Save the invoice"}]}`, nil)
		assert.NotContains(t, strings.Join(run.backend.inputs(), "\n"), "click in expense")
	})
}

// and looks at the window as it is now.
func TestModelActionWaitingForTheDesktopMeetsAChangedWindow(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run, form := actsIn(t, "expense")
		form.bringsForward("saveButton")
		run.backend.onRaise = func(w desktop.WindowID) {
			run.elements.show(form.window, form.elements)
			run.backend.mu.Lock()
			defer run.backend.mu.Unlock()
			run.backend.windowShots = map[uint64]*image.RGBA{w.Handle: stripes(800, 600, 7)}
		}
		session := &scriptedSession{turns: []*computeruse.Turn{
			actions(computeruse.Action{CallID: "s", Kind: computeruse.KindClick, ElementID: "e1"}),
			done("Stopped"),
		}}
		run.sessions = []*scriptedSession{session}
		execution := run.execute(`{"cache": false, "idle": "0", "do": [{"act": "Save the invoice"}]}`, nil)
		require.NoError(t, execution.err)
		assert.Empty(t, run.backend.inputs(), "the button was not pressed")
		require.Len(t, session.observations, 2)
		assert.Contains(t, session.observations[1].Results[0].Error, "the window changed while the step waited for the desktop")
	})
}

// Under screen: ask a step takes the desktop only once a person lets it.
// An operation that needs it from its start pauses the step before it does
// anything, and runs from its start when the person agrees; a person who
// refuses fails the step, and nothing reached the desktop either way.
func TestStepAsksBeforeItTakesTheScreen(t *testing.T) {
	t.Parallel()

	const steps = `{"screen": "ask", "idle": "0", "do": [{"launch": "C:\\Apps\\expense.exe"}]}`
	for _, tc := range []struct {
		name     string
		status   ir.AgentInteractionStatus
		launches int
		wantErr  string
	}{
		{name: "allowed", status: ir.AgentInteractionAnswered, launches: 1},
		{name: "refused", status: ir.AgentInteractionRejected, wantErr: "the step was not let use the screen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				run := elementRun(t)
				paused := run.execute(steps, nil)
				require.NoError(t, paused.err)
				session := paused.exec.GetAgentSession()
				assert.Equal(t, ir.AgentSessionWaiting, session.State)
				require.Len(t, session.Interactions, 1)
				assert.Equal(t, ir.AgentInteractionPermission, session.Interactions[0].Kind)
				assert.Equal(t, ir.AgentPermissionComputerScreen, session.Interactions[0].Permission)
				assert.Equal(t, "screen-0-1", session.Interactions[0].ID, "not the ID of the operation's own question")
				assert.Empty(t, run.launches, "nothing ran before the person answered")

				session.Interactions[0].Status = tc.status
				resumed := run.execute(steps, session)
				if tc.wantErr != "" {
					require.ErrorContains(t, resumed.err, tc.wantErr)
				} else {
					require.NoError(t, resumed.err)
				}
				assert.Len(t, run.launches, tc.launches)
			})
		})
	}
}

// An act that pressed an element in its window where it is, and then
// needs the pointer, pauses the step to ask for the screen. Once the person
// agrees, the model goes on from what the act carried out: it is told of
// the press, the press is not sent again, and the recording keeps it.
func TestActAsksForTheScreenAndGoesOn(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const steps = `{"screen": "ask", "idle": "0", "do": [{"act": "Save the invoice"}]}`
		run, form := actsIn(t, "expense")
		run.backend.onRaise = func(desktop.WindowID) { run.elements.show(form.window, form.elements) }
		run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{
			actions(computeruse.Action{CallID: "s", Kind: computeruse.KindClick, ElementID: "e1"}),
			actions(clickAt(30, 40)),
		}}}
		paused := run.execute(steps, nil)
		require.NoError(t, paused.err)
		session := paused.exec.GetAgentSession()
		assert.Equal(t, ir.AgentSessionWaiting, session.State)
		assert.Equal(t, []string{"invoke saveButton"}, run.backend.inputs(), "only the press its window took where it is")
		assert.Empty(t, run.backend.raisedWindows())

		session.Interactions[0].Status = ir.AgentInteractionAnswered
		writeWorkApp(run.desktopLock, "run-1", "expense")
		run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{actions(clickAt(30, 40)), done("Saved")}}}
		resumed := run.execute(steps, session)
		require.NoError(t, resumed.err)
		require.Len(t, run.sessionOptions, 2)
		assert.Contains(t, run.sessionOptions[1].System, `already carried out: click on button "保存"`)
		assert.Equal(t, 1, strings.Count(strings.Join(run.backend.inputs(), "\n"), "invoke saveButton"), "the press is not sent again")
		assert.Contains(t, strings.Join(run.backend.inputs(), "\n"), "left down #1")
		assert.Len(t, lookupRecording(t, run, "Save the invoice").Turns, 2)
	})
}

// Leave to use the screen lasts for the attempt: a step a person let use
// it, which then pauses for an answer, does not ask for the screen again.
func TestScreenGrantLastsAcrossAnAsk(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const steps = `{"screen": "ask", "idle": "0", "do": [{"launch": "C:\\Apps\\expense.exe"},
			{"ask": {"prompt": "Enter the one-time code", "as": "otp"}}, {"launch": "C:\\Apps\\ledger.exe"}]}`
		run := elementRun(t)
		session := run.execute(steps, nil).exec.GetAgentSession()
		require.Len(t, session.Interactions, 1)
		session.Interactions[0].Status = ir.AgentInteractionAnswered

		asked := run.execute(steps, session)
		require.NoError(t, asked.err)
		session = asked.exec.GetAgentSession()
		require.Len(t, session.Interactions, 2)
		assert.Equal(t, ir.AgentInteractionQuestion, session.Interactions[1].Kind)
		session.Interactions[1].Status = ir.AgentInteractionAnswered
		session.Interactions[1].Answers = [][]string{{"731902"}}

		finished := run.execute(steps, session)
		require.NoError(t, finished.err)
		assert.Len(t, finished.exec.GetAgentSession().Interactions, 2, "the screen was asked for once")
		assert.Len(t, run.launches, 2)
	})
}

// An act that pauses for the screen after an element's action the
// application did not confirm tells the model that goes on about it, so
// the action is repeated only if the screen shows it did not happen.
func TestActThatAsksForTheScreenKeepsAnUnconfirmedAction(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const steps = `{"screen": "ask", "cache": false, "idle": "0", "do": [{"act": "Save the invoice"}]}`
		run, form := actsIn(t, "expense")
		form.failPattern("saveButton", errors.New("invoke: no answer within 5s; the application may still be handling it"))
		run.backend.onRaise = func(desktop.WindowID) { run.elements.show(form.window, form.elements) }
		run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{
			actions(computeruse.Action{CallID: "s", Kind: computeruse.KindClick, ElementID: "e1"}),
			actions(clickAt(30, 40)),
		}}}
		session := run.execute(steps, nil).exec.GetAgentSession()
		require.Equal(t, ir.AgentSessionWaiting, session.State)

		session.Interactions[0].Status = ir.AgentInteractionAnswered
		writeWorkApp(run.desktopLock, "run-1", "expense")
		run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{done("Saved")}}}
		require.NoError(t, run.execute(steps, session).err)
		require.Len(t, run.sessionOptions, 2)
		assert.Contains(t, run.sessionOptions[1].System, `An action on button "保存" was sent and the application did not confirm it`)
	})
}
