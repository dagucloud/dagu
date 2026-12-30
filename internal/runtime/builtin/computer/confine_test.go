// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package computer

import (
	"errors"
	"image"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/desktop"
	"github.com/dagucloud/dagu/v3/internal/llm/computeruse"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	// expenseApp is the expense window the fake elements show, and the
	// person's terminal is another app open beside it.
	expenseApp = desktop.WindowID{Handle: 2, Title: "経費精算 - 請求書 1042", App: "expense", Bounds: image.Rect(0, 0, 300, 200)}
	terminal   = desktop.WindowID{Handle: 9, Title: "zsh", App: "Terminal", Bounds: image.Rect(300, 0, 400, 200)}
)

// confinedRun is a run whose screen holds the expense window and, right of
// it, the person's terminal, both open before the step; a click at x 300 or
// more lands on under, the terminal unless a test says otherwise. Its
// windows cannot be captured, so the model sees the whole screen, the
// terminal included.
func confinedRun(t *testing.T, under desktop.WindowID) *testRun {
	t.Helper()
	run := newTestRun(t)
	run.elements = newFakeElements()
	run.backend.windows = []desktop.WindowID{expenseApp, terminal}
	run.backend.captureErr = errors.New("the windows cannot be drawn")
	run.backend.windowAt = func(x, _ int) desktop.WindowID {
		if x >= 300 {
			return under
		}
		return expenseApp
	}
	return run
}

// Once the step works in an app, a click on another app's window that was
// open before the step is refused, and the model is told which app to work
// in; the window's title, which may show the person's data, stays out.
func TestAStepNeverOperatesAnotherAppOpenBeforeIt(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := confinedRun(t, terminal)
		session := &scriptedSession{turns: []*computeruse.Turn{actions(clickAt(350, 50)), done("Stopped")}}
		run.sessions = []*scriptedSession{session}
		execution := run.execute(`{"idle": "0", "maximize": false, "do": [{"expect": {"text": "保存しました"}}, {"act": "金額を確かめる"}]}`, nil)
		require.NoError(t, execution.err)
		assert.Empty(t, run.backend.inputs(), "nothing reached the terminal")
		require.Len(t, session.observations, 2)
		refusal := session.observations[1].Results[0].Error
		assert.Contains(t, refusal, "that is a window of Terminal, which was open before this step and is not an app it works in; work in expense")
		assert.NotContains(t, refusal, "zsh")
	})
}

// A window that opens while the step runs, such as a save panel, is the
// step's to work in, whichever app shows it.
func TestAStepWorksInAWindowThatOpensWhileItRuns(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		panel := desktop.WindowID{Handle: 20, Title: "保存", App: "OpenAndSavePanelService", Bounds: image.Rect(300, 0, 400, 200)}
		run := confinedRun(t, panel)
		session := &scriptedSession{turns: []*computeruse.Turn{actions(clickAt(350, 50)), done("Saved")}}
		run.sessions = []*scriptedSession{session}
		execution := run.execute(`{"idle": "0", "maximize": false, "do": [{"expect": {"text": "保存しました"}}, {"act": "保存先を選ぶ"}]}`, nil)
		require.NoError(t, execution.err)
		assert.NotEmpty(t, run.backend.inputs(), "the click reached the panel")
	})
}

// Until the step works in an app, as when it neither launched one nor saw
// one in front, it keeps no app out.
func TestAStepThatWorksInNoAppYetKeepsNoneOut(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := confinedRun(t, terminal)
		session := &scriptedSession{turns: []*computeruse.Turn{actions(clickAt(350, 50)), done("Clicked")}}
		run.sessions = []*scriptedSession{session}
		execution := run.execute(`{"idle": "0", "maximize": false, "do": [{"act": "金額を確かめる"}]}`, nil)
		require.NoError(t, execution.err)
		assert.NotEmpty(t, run.backend.inputs())
	})
}

// When another app the person had open comes forward with nobody at the
// desktop, as an app that raises itself does, the step brings its own app
// back before the model looks, and offers none of the other app's elements.
func TestAStepBringsItsAppBackWhenAnotherComesForward(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := confinedRun(t, terminal)
		run.backend.focusOn(terminal)
		session := &scriptedSession{turns: []*computeruse.Turn{done("Checked")}}
		run.sessions = []*scriptedSession{session}
		execution := run.execute(`{"idle": "0", "maximize": false, "do": [{"expect": {"text": "保存しました"}}, {"act": "金額を確かめる"}]}`, nil)
		require.NoError(t, execution.err)
		require.NotEmpty(t, run.backend.raised)
		assert.Equal(t, expenseApp.Handle, run.backend.raised[0].Handle, "the expense window came back")
	})
}

// A window only a pointer reaches, such as another app's status item, that
// was open before the step is kept out as the app's other windows are.
func TestAStepNeverOperatesAStatusItemOpenBeforeIt(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		statusItem := desktop.WindowID{Handle: 30, App: "Dropbox", Bounds: image.Rect(300, 0, 330, 24)}
		run := confinedRun(t, statusItem)
		run.backend.reachable = []desktop.WindowID{statusItem}
		session := &scriptedSession{turns: []*computeruse.Turn{actions(clickAt(310, 10)), done("Stopped")}}
		run.sessions = []*scriptedSession{session}
		require.NoError(t, run.execute(`{"idle": "0", "maximize": false, "do": [{"expect": {"text": "保存しました"}}, {"act": "金額を確かめる"}]}`, nil).err)
		assert.Empty(t, run.backend.inputs(), "nothing reached the status item")
		assert.Contains(t, session.observations[1].Results[0].Error, "that is a window of Dropbox")
	})
}

// A button the model pressed is released after the act where the pointer
// rests, when a refusal ends its turn before the release.
func TestAButtonPressedBeforeARefusalIsReleased(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := confinedRun(t, terminal)
		run.backend.pointer = image.Pt(100, 50)
		session := &scriptedSession{turns: []*computeruse.Turn{
			actions(
				computeruse.Action{CallID: "d", Kind: computeruse.KindMouseDown, Button: "left"},
				computeruse.Action{CallID: "m", Kind: computeruse.KindMove, Point: &computeruse.Point{X: 350, Y: 50}},
				computeruse.Action{CallID: "u", Kind: computeruse.KindMouseUp, Button: "left"},
			),
			done("Stopped"),
		}}
		run.sessions = []*scriptedSession{session}
		require.NoError(t, run.execute(`{"idle": "0", "maximize": false, "do": [{"expect": {"text": "保存しました"}}, {"act": "行を並べ替える"}]}`, nil).err)
		require.Contains(t, session.observations[1].Results[1].Error, "that is a window of Terminal")
		assert.Equal(t, []desktop.Button{desktop.ButtonLeft}, run.backend.released)
	})
}

// A launch naming no app that brings forward another app's window, open
// before the step, does not make that app one the step works in.
func TestALaunchDoesNotTrustAnAppItDidNotOpen(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := confinedRun(t, terminal)
		run.backend.focusOn(expenseApp)
		run.onLaunch = func() { run.backend.focusOn(terminal) }
		session := &scriptedSession{turns: []*computeruse.Turn{actions(clickAt(350, 50)), done("Stopped")}}
		run.sessions = []*scriptedSession{session}
		require.NoError(t, run.execute(`{"idle": "0", "maximize": false, "do": [{"expect": {"text": "保存しました"}}, {"launch": "./export.sh"}, {"act": "金額を確かめる"}]}`, nil).err)
		assert.Contains(t, session.observations[1].Results[0].Error, "that is a window of Terminal")
	})
}

// A launch whose application never comes to the front still names the app
// the step works in, so the next act does not operate the window a person
// has in front instead.
func TestALaunchThatBringsNothingForwardLeavesOtherAppsAlone(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := confinedRun(t, terminal)
		run.backend.windows = []desktop.WindowID{terminal}
		run.backend.focus = terminal
		session := &scriptedSession{turns: []*computeruse.Turn{actions(clickAt(350, 50)), done("Stopped")}}
		run.sessions = []*scriptedSession{session}
		execution := run.execute(`{"idle": "0", "maximize": false, "do": [{"launch": {"command": "open", "args": ["-a", "Ledger"]}, "timeout": "200ms"}, {"act": "Open the ledger"}]}`, nil)
		require.NoError(t, execution.err)
		assert.Empty(t, run.backend.inputs(), "nothing reached the terminal")
		require.Len(t, session.observations, 2)
		assert.Contains(t, session.observations[1].Results[0].Error, "that is a window of Terminal, which was open before this step and is not an app it works in; work in Ledger")
	})
}

// The app a launch names is the one the step works in when another app's
// window comes forward first, and when the host cannot say which window was
// in front before the launch.
func TestANamedLaunchConfinesTheStepHoweverItsWaitEnds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// before is the window in front when the launch runs.
		before desktop.WindowID
		// after is the window in front once the launch returns.
		after desktop.WindowID
	}{
		{"another app comes forward", expenseApp, terminal},
		{"the front window is unknown", desktop.WindowID{}, terminal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				run := confinedRun(t, terminal)
				run.backend.focus = tc.before
				run.onLaunch = func() { run.backend.focusOn(tc.after) }
				session := &scriptedSession{turns: []*computeruse.Turn{actions(clickAt(350, 50)), done("Stopped")}}
				run.sessions = []*scriptedSession{session}
				execution := run.execute(`{"idle": "0", "maximize": false, "do": [{"launch": {"command": "open", "args": ["-a", "Ledger"]}}, {"act": "Open the ledger"}]}`, nil)
				require.NoError(t, execution.err)
				assert.Empty(t, run.backend.inputs(), "nothing reached the terminal")
				require.Len(t, session.observations, 2)
				assert.Contains(t, session.observations[1].Results[0].Error, "is not an app it works in; work in Ledger")
			})
		})
	}
}

// Others can watch the app a step works in from the moment it works in one,
// and no longer than the step runs.
func TestAStepSaysWhichAppsItWorksIn(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := confinedRun(t, terminal)
		store := computerhost.NewWorkingStore(filepath.Join(run.dataDir, computerhost.DataDirName))
		var during computerhost.Working
		var err error
		session := &scriptedSession{turns: []*computeruse.Turn{done("Checked")}, onNext: func() { during, err = store.Load("run-1", "post") }}
		run.sessions = []*scriptedSession{session}
		execution := run.execute(`{"idle": "0", "maximize": false, "do": [{"expect": {"text": "保存しました"}}, {"act": "金額を確かめる"}]}`, nil)
		require.NoError(t, execution.err)

		require.NoError(t, err)
		assert.Equal(t, "invoices", during.DAGName)
		assert.Equal(t, []string{"expense"}, during.Apps, "the person's terminal is not shown")
		_, err = store.Load("run-1", "post")
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
}
