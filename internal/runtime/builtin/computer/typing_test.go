// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package computer

import (
	"errors"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/dagucloud/dagu/v2/internal/desktop"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/llm/computeruse"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The model is told what its typing did to the field: what the field now
// shows, or, when the field shows what it did before without the typed
// text, that the typing did not reach it, which stops the turn before the
// save after it. A field that shows the typed value as it formats it, such
// as 12,000 for 12000, has it.
func TestTheModelIsToldWhatTypingDid(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		typed string
		lands bool
		check func(t *testing.T, results []computeruse.Result, inputs []string)
	}{
		{"it lands", "1200", true, func(t *testing.T, results []computeruse.Result, inputs []string) {
			assert.Equal(t, `the field now shows "1200"`, results[0].Output)
			assert.Contains(t, inputs, "invoke saveButton", "the save after it runs")
		}},
		{"it does not land", "1200", false, func(t *testing.T, results []computeruse.Result, inputs []string) {
			assert.Equal(t, `the typing did not reach the field, which still shows "12,000"`, results[0].Error)
			assert.True(t, results[1].Skipped, "the save after it does not run")
			assert.NotContains(t, inputs, "invoke saveButton")
		}},
		{"the field shows it formatted", "12000", false, func(t *testing.T, results []computeruse.Result, inputs []string) {
			assert.False(t, results[0].Failed(), results[0].Error)
			assert.Contains(t, inputs, "invoke saveButton", "the save after it runs")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				run := elementRun(t)
				run.focusOn("amountBox")
				if tc.lands {
					run.backend.onType = func(text string) {
						run.elements.mu.Lock()
						run.elements.focused.Value = text
						run.elements.mu.Unlock()
					}
				}
				session := &scriptedSession{turns: []*computeruse.Turn{
					actions(typing(tc.typed), computeruse.Action{CallID: "s", Kind: computeruse.KindClick, ElementID: "e1"}),
					done("Entered"),
				}}
				run.sessions = []*scriptedSession{session}
				execution := run.execute(`{"idle": "0", "do": [{"act": "金額に 1200 を入れて保存する"}]}`, nil)
				require.NoError(t, execution.err)
				require.Len(t, session.observations, 2)
				tc.check(t, session.observations[1].Results, run.backend.inputs())
			})
		})
	}
}

// A field that shows nothing before and after the typing, as a password
// field always does, says nothing of it.
func TestTypingIntoAFieldThatShowsNothingSaysNothing(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := elementRun(t)
		run.elements.elements = append(run.elements.elements, desktop.Element{Role: desktop.RoleTextField, ID: "pinBox",
			Path: []desktop.PathStep{{Role: desktop.RoleTextField, Index: 1}}})
		run.focusOn("pinBox")
		session := &scriptedSession{turns: []*computeruse.Turn{actions(typing("4321")), done("Entered")}}
		run.sessions = []*scriptedSession{session}
		require.NoError(t, run.execute(`{"idle": "0", "do": [{"act": "暗証番号を入れる"}]}`, nil).err)
		require.Len(t, session.observations, 2)
		result := session.observations[1].Results[0]
		assert.False(t, result.Failed())
		assert.Empty(t, result.Output)
	})
}

// Typing into a field the model names by id sets the field's value through
// the element when the field reads back the text, so no key is sent. The
// act records it so, and its replay sets the value the same way.
func TestTypingIntoAFieldByIdSetsItsValue(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const instruction = "金額に %amount% を入れて保存する"
		run, session := elementTurnRun(t,
			actions(computeruse.Action{CallID: "t", Kind: computeruse.KindType, ElementID: "e1", Text: "%amount%"},
				computeruse.Action{CallID: "s", Kind: computeruse.KindClick, ElementID: "e2"}),
			done("Saved"))
		run.elements.elements[2].Name = "金額"
		steps := `{"idle": "0", "variables": {"amount": "1200"}, "do": [{"act": "` + instruction + `"}]}`
		require.NoError(t, run.execute(steps, nil).err)
		assert.Equal(t, []string{"set amountBox=1200", "invoke saveButton"}, run.backend.inputs(), "no key reaches the window")
		require.Len(t, session.observations, 2)
		assert.Equal(t, `金額 now shows "%amount%"`, session.observations[1].Results[0].Output)

		pinned := pinOf(t, lookupRecording(t, run, instruction))
		assert.JSONEq(t, `[
		{"type": {"into": {"app": "expense", "role": "text_field", "name": "金額", "id": "amountBox"}, "text": "%amount%"}},
		{"click": {"app": "expense", "role": "button", "name": "保存", "id": "saveButton"}}
	]`, marshal(t, pinned.Recorded))

		run.backend.events = nil
		run.elements.setValue("amountBox", "12,000")
		require.NoError(t, run.execute(`{"ai": "never", "idle": "0", "variables": {"amount": "1200"}, "do": [{"act": "`+instruction+`"}]}`, nil).err)
		assert.Equal(t, []string{"set amountBox=1200", "invoke saveButton"}, run.backend.inputs(), "the replay sets the value as the act did")
	})
}

// Typing into a field by id types keys over the field's text, which the
// field takes the focus with and selects, when the field takes no value
// through the element, when it reads back something else, as one that
// reformats what it is given does, which is emptied for the keys, or when
// the text holds a line break. The act records the selection, so a replay
// replaces the field's text too.
func TestTypingIntoAFieldByIdFallsBackToKeys(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		text   string
		setup  func(*testRun)
		inputs []string
	}{
		{"the field takes no value", "1200", func(r *testRun) { r.elements.withoutPattern("amountBox") },
			[]string{"focus amountBox", "key ctrl", "key a", "type 1200"}},
		{"the field reformats the value", "1200", func(r *testRun) {
			r.elements.onApply = func(e desktop.Element, _ desktop.Pattern, value string) {
				r.backend.recordAccessibility(fmt.Sprintf("set %s=%s", focusedID(e), value))
				if value != "" {
					r.elements.setValue("amountBox", "1,200")
				}
			}
		}, []string{"set amountBox=1200", "set amountBox=", "focus amountBox", "key ctrl", "key a", "type 1200"}},
		{"the text holds a line break", "1200\n", nil, []string{"focus amountBox", "key ctrl", "key a", "type 1200", "key enter"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				run, session := elementTurnRun(t, actions(computeruse.Action{CallID: "t", Kind: computeruse.KindType, ElementID: "e1", Text: tc.text}), done("Entered"))
				run.backend.onType = func(text string) {
					run.elements.mu.Lock()
					run.elements.focused.Value = text
					run.elements.mu.Unlock()
				}
				if tc.setup != nil {
					tc.setup(run)
				}
				require.NoError(t, run.execute(`{"idle": "0", "do": [{"act": "金額を入れる"}]}`, nil).err)
				assert.Equal(t, tc.inputs, run.backend.inputs())
				require.Len(t, session.observations, 2)
				assert.False(t, session.observations[1].Results[0].Failed(), session.observations[1].Results[0].Error)
				pinned := pinOf(t, lookupRecording(t, run, "金額を入れる"))
				require.GreaterOrEqual(t, len(pinned.Recorded), 2)
				assert.JSONEq(t, `{"click": {"app": "expense", "role": "text_field", "id": "amountBox"}}`, marshal(t, pinned.Recorded[0]),
					"the replay puts the caret in the field")
				assert.JSONEq(t, `{"key": "ctrl+a", "focus": {"app": "expense", "role": "text_field", "id": "amountBox"}}`, marshal(t, pinned.Recorded[1]),
					"the replay selects the field's text before it types")
			})
		})
	}
}

// Typing nothing into a field by id that takes no value through the element
// deletes the text the field selected, so a save after it does not keep the
// old value, and fails while the field still shows it.
func TestTypingNothingIntoAFieldByIdDeletesItsText(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		deletes bool
		hidden  bool
		output  string
		err     string
	}{
		{name: "the field empties", deletes: true, output: "the field is now empty"},
		{name: "the field keeps its text", err: `the text of the field was not deleted; it still shows "12,000"`},
		// A password field shows nothing whether or not it holds text.
		{name: "the field shows nothing", hidden: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				run, session := elementTurnRun(t, actions(computeruse.Action{CallID: "t", Kind: computeruse.KindType, ElementID: "e1"}), done("Cleared"))
				run.elements.withoutPattern("amountBox")
				if tc.hidden {
					run.elements.setValue("amountBox", "")
				}
				if tc.deletes {
					run.backend.onKey = func(key desktop.Key) {
						if key == desktop.KeyBackspace {
							run.elements.mu.Lock()
							run.elements.focused.Value = ""
							run.elements.mu.Unlock()
						}
					}
				}
				require.NoError(t, run.execute(`{"idle": "0", "do": [{"act": "金額を消す"}]}`, nil).err)
				assert.Equal(t, []string{"focus amountBox", "key ctrl", "key a", "key backspace"}, run.backend.inputs())
				require.Len(t, session.observations, 2)
				result := session.observations[1].Results[0]
				assert.Equal(t, tc.output, result.Output)
				assert.Equal(t, tc.err, result.Error)
			})
		})
	}
}

// Typing into a field by id as keys fails when the field, its text selected
// first, does not come to show just the typed text, as typed or with the
// separators and symbols it inserts: one that cuts the text short, keeps
// old text the selection missed, or drops or adds a character that changes
// the value. The save after a failed typing does not run.
func TestTypingIntoAFieldByIdChecksTheValue(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		typed string
		shows string
		err   string
	}{
		{"the field formats the text", "1200", "¥1,200", ""},
		{"the field formats a negative amount", "-1200", "−1,200", ""},
		{"the field formats a phone number", "5551234567", "(555) 123-4567", ""},
		{"the field cuts the text short", "1200", "120", `the field shows "120", not the text typed into it`},
		{"the field keeps old text", "1200", "12,0001200", `the field shows "12,0001200", not the text typed into it`},
		{"the field drops the sign", "-1200", "1200", `the field shows "1200", not the text typed into it`},
		{"the field adds a sign", "1200", "-1200", `the field shows "-1200", not the text typed into it`},
		{"the field drops the decimal point", "12.00", "1200", `the field shows "1200", not the text typed into it`},
		{"the field adds a decimal point", "1200", "12.00", `the field shows "12.00", not the text typed into it`},
		{"the field adds an exponent sign", "1e5", "1e-5", `the field shows "1e-5", not the text typed into it`},
		{"the field adds a sign after a symbol", "1+2", "1+-2", `the field shows "1+-2", not the text typed into it`},
		{"the field drops a plus", "alice+orders@example.com", "aliceorders@example.com", `the field shows "aliceorders@example.com", not the text typed into it`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				run, session := elementTurnRun(t, actions(
					computeruse.Action{CallID: "t", Kind: computeruse.KindType, ElementID: "e1", Text: tc.typed},
					computeruse.Action{CallID: "s", Kind: computeruse.KindClick, ElementID: "e2"},
				), done("Entered"))
				run.elements.withoutPattern("amountBox")
				run.backend.onType = func(string) {
					run.elements.mu.Lock()
					run.elements.focused.Value = tc.shows
					run.elements.mu.Unlock()
				}
				require.NoError(t, run.execute(`{"idle": "0", "do": [{"act": "金額を入れて保存する"}]}`, nil).err)
				require.Len(t, session.observations, 2)
				results := session.observations[1].Results
				assert.Equal(t, tc.err, results[0].Error)
				if tc.err == "" {
					assert.Contains(t, run.backend.inputs(), "invoke saveButton", "the save after it runs")
					return
				}
				assert.True(t, results[1].Skipped, "the save after it does not run")
				assert.NotContains(t, run.backend.inputs(), "invoke saveButton")
			})
		})
	}
}

// Typing into a field by id as keys sends no key once the focus is known to
// have left the field, so none lands in the control it moved to.
func TestTypingIntoAFieldByIdStopsWhenTheFocusMoves(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run, session := elementTurnRun(t, actions(computeruse.Action{CallID: "t", Kind: computeruse.KindType, ElementID: "e1", Text: "1200"}), done("Entered"))
		run.elements.withoutPattern("amountBox")
		run.elements.onFocus = func(e desktop.Element) {
			run.backend.recordAccessibility("focus " + focusedID(e))
			run.elements.mu.Lock()
			for _, other := range run.elements.elements {
				if other.ID == "saveButton" {
					run.elements.focused = other
				}
			}
			run.elements.mu.Unlock()
		}
		require.NoError(t, run.execute(`{"idle": "0", "do": [{"act": "金額を入れる"}]}`, nil).err)
		assert.Equal(t, []string{"focus amountBox"}, run.backend.inputs())
		require.Len(t, session.observations, 2)
		assert.Equal(t, "the field lost the focus before its text was replaced", session.observations[1].Results[0].Error)
	})
}

// A replay by pixels, which reads no elements, clicks the field the act
// typed into by id before it selects the field's text, so the keys go into
// that field rather than whichever one has the focus.
func TestAPixelReplayClicksTheFieldTypedIntoById(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const instruction = "金額を入れる"
		run := elementRun(t)
		run.elements.withoutPattern("amountBox")
		run.elements.elements[2].Name = "金額"
		// The field takes the typing whether or not the host reads it.
		elements := run.elements
		run.backend.onType = func(text string) {
			elements.mu.Lock()
			elements.focused.Value = text
			elements.mu.Unlock()
		}
		run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{
			actions(computeruse.Action{CallID: "t", Kind: computeruse.KindType, ElementID: "e1", Text: "1200"}),
			done("Entered"),
		}}}
		require.NoError(t, run.execute(`{"idle": "0", "do": [{"act": "`+instruction+`"}]}`, nil).err)
		require.Equal(t, []string{"focus amountBox", "key ctrl", "key a", "type 1200"}, run.backend.inputs())

		run.backend.events = nil
		run.elements = nil
		require.NoError(t, run.execute(`{"ai": "never", "idle": "0", "do": [{"act": "`+instruction+`"}]}`, nil).err)
		assert.Equal(t, []string{"move 290,152", "left down #1", "key ctrl", "key a", "type 1200"}, run.backend.inputs())
	})
}

// A replay of a value the act set through a field selects the field's text
// before typing the value, when the field no longer takes it through the
// element or does not read it back, so the keys replace the text as the
// value did. It misses when
// the field does not come to show the value, or loses the focus before its
// text is selected, so neither keys nor a save after them land elsewhere.
// A replay by pixels, which cannot find the field, misses rather than
// typing the value blind.
func TestAReplayOfAValueSetThroughAFieldReplacesItsText(t *testing.T) {
	t.Parallel()

	const instruction = "金額を入れる"
	recorded := func(t *testing.T) *testRun {
		t.Helper()
		run := elementRun(t)
		run.elements.elements[2].Name = "金額"
		run.sessions = []*scriptedSession{{turns: []*computeruse.Turn{
			actions(computeruse.Action{CallID: "t", Kind: computeruse.KindType, ElementID: "e1", Text: "1200"}),
			done("Entered"),
		}}}
		require.NoError(t, run.execute(`{"idle": "0", "do": [{"act": "`+instruction+`"}]}`, nil).err)
		require.Equal(t, []string{"set amountBox=1200"}, run.backend.inputs())
		run.backend.events = nil
		return run
	}
	const replay = `{"ai": "never", "idle": "0", "do": [{"act": "` + instruction + `"}]}`

	for _, tc := range []struct {
		name   string
		setup  func(*testRun)
		inputs []string
		err    string
	}{
		{name: "the field takes the keys", setup: func(run *testRun) { run.elements.withoutPattern("amountBox") },
			inputs: []string{"focus amountBox", "key ctrl", "key a", "type 1200"}},
		{name: "the field reformats the value set", setup: func(run *testRun) {
			run.elements.onApply = func(e desktop.Element, _ desktop.Pattern, value string) {
				run.backend.recordAccessibility(fmt.Sprintf("set %s=%s", focusedID(e), value))
				if value != "" {
					run.elements.setValue("amountBox", "1,200")
				}
			}
			run.backend.onType = func(text string) {
				run.elements.mu.Lock()
				run.elements.focused.Value = text
				run.elements.mu.Unlock()
			}
		}, inputs: []string{"set amountBox=1200", "set amountBox=", "focus amountBox", "key ctrl", "key a", "type 1200"}},
		{name: "the field cuts the keys short", setup: func(run *testRun) {
			run.elements.withoutPattern("amountBox")
			run.backend.onType = func(text string) {
				run.elements.mu.Lock()
				run.elements.focused.Value = text[:len(text)-1]
				run.elements.mu.Unlock()
			}
		}, inputs: []string{"focus amountBox", "key ctrl", "key a", "type 1200"}, err: `shows "120" at turn 1 of 1, not the value replayed into it`},
		{name: "the focus moves away", setup: func(run *testRun) {
			run.elements.withoutPattern("amountBox")
			run.elements.onFocus = func(e desktop.Element) {
				run.backend.recordAccessibility("focus " + focusedID(e))
				run.elements.mu.Lock()
				for _, other := range run.elements.elements {
					if other.ID == "saveButton" {
						run.elements.focused = other
					}
				}
				run.elements.mu.Unlock()
			}
		}, inputs: []string{"focus amountBox"}, err: "lost the focus at turn 1 of 1 before its text was replaced"},
	} {
		t.Run("by element: "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				run := recorded(t)
				tc.setup(run)
				err := run.execute(replay, nil).err
				if tc.err == "" {
					require.NoError(t, err)
				} else {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tc.err)
				}
				assert.Equal(t, tc.inputs, run.backend.inputs())
			})
		})
	}
	t.Run("by pixels", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			run := recorded(t)
			run.elements = nil
			err := run.execute(replay, nil).err
			require.Error(t, err)
			assert.Contains(t, err.Error(), "set a field's value through its element, which a replay by pixels cannot do")
			assert.Empty(t, run.backend.inputs())
		})
	})
}

// A field that does not answer in time may have taken the text, so the
// model is told to read it first and no other model starts the task again.
func TestAFieldThatMayHaveTakenTheTextCountsAsTouched(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run, first := elementTurnRun(t, actions(computeruse.Action{CallID: "t", Kind: computeruse.KindType, ElementID: "e1", Text: "1200"}))
		run.llm = &ir.LLMConfig{Models: []ir.ModelEntry{
			{Provider: "anthropic", Name: "first"},
			{Provider: "openai", Name: "second"},
		}}
		run.sessions = append(run.sessions, &scriptedSession{turns: []*computeruse.Turn{done("should not run")}})
		run.elements.failPattern("amountBox", errors.New("set value: no answer within 5s; the application may still be handling it"))
		failed := run.execute(`{"idle": "0", "cache": false, "do": [{"act": "金額を入力する"}]}`, nil)
		require.ErrorContains(t, failed.err, "no scripted turn left")
		require.Len(t, first.observations, 2)
		assert.Contains(t, first.observations[1].Results[0].Error, "The field may have taken the text; read it before typing it again.")
		assert.Empty(t, run.backend.inputs(), "the text is not typed as keys on top")
	})
}
