// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/dagucloud/dagu/v3/internal/a2apub"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunID(t *testing.T) {
	alice := Subject{Type: "user", ID: "alice"}
	day := time.Date(2026, 12, 29, 15, 4, 5, 0, time.UTC)
	id := RunID(alice, "m1", day)
	// Changing the derivation orphans the runs of every earlier message.
	assert.Equal(t, "035MnKbLWCyYGUwsVdmDt1", id)
	assert.Len(t, id, 22)
	require.NoError(t, ir.ValidateDAGRunID(id))
	assert.Equal(t, id, RunID(alice, "m1", day.Add(8*time.Hour)), "the same UTC day")
	assert.NotEqual(t, id, RunID(alice, "m1", day.AddDate(0, 0, 1)))
	assert.NotEqual(t, id, RunID(alice, "m2", day))
	assert.NotEqual(t, id, RunID(Subject{Type: "user", ID: "bob"}, "m1", day))
	assert.NotEqual(t, id, RunID(Subject{Type: "service_account", ID: "alice"}, "m1", day))
	// A field boundary must not be ambiguous.
	assert.NotEqual(t, RunID(Subject{Type: "a", ID: "bc"}, "d", day), RunID(Subject{Type: "ab", ID: "c"}, "d", day))
	assert.NotEqual(t, RunID(Subject{Type: "a", ID: "b"}, "cd", day), RunID(Subject{Type: "a", ID: "bc"}, "d", day))
}

func msg(parts ...*a2a.Part) *a2a.Message {
	return &a2a.Message{ID: "m1", Role: a2a.MessageRoleUser, Parts: parts}
}

func TestParseMessage(t *testing.T) {
	data := func(v any) *a2a.Part { return a2a.NewDataPart(v) }
	tests := []struct {
		name      string
		msg       *a2a.Message
		textParam string
		want      string
		wantErr   error
	}{
		{"data object is compact and sorted", msg(data(map[string]any{"b": 1, "a": "x"})), "", `{"a":"x","b":1}`, nil},
		{"text maps to text_param", msg(a2a.NewTextPart("hi")), "PROMPT", `{"PROMPT":"hi"}`, nil},
		{"text without text_param", msg(a2a.NewTextPart("hi")), "", "", a2a.ErrInvalidParams},
		{"data array", msg(data([]any{1})), "", "", a2a.ErrInvalidParams},
		{"data string", msg(data("x")), "", "", a2a.ErrInvalidParams},
		{"no parts", msg(), "", "", a2a.ErrInvalidParams},
		{"two parts", msg(data(map[string]any{}), data(map[string]any{})), "", "", a2a.ErrInvalidParams},
		{"raw part", msg(a2a.NewRawPart([]byte("x"))), "", "", a2a.ErrInvalidParams},
		{"url part", msg(a2a.NewFileURLPart("http://x", "text/plain")), "", "", a2a.ErrInvalidParams},
		{"no message", nil, "", "", a2a.ErrInvalidParams},
		{"task continuation", func() *a2a.Message { m := msg(data(map[string]any{})); m.TaskID = "t"; return m }(), "", "", a2a.ErrUnsupportedOperation},
		{"missing messageId", func() *a2a.Message { m := msg(data(map[string]any{})); m.ID = ""; return m }(), "", "", a2a.ErrInvalidParams},
		{"agent role", func() *a2a.Message { m := msg(data(map[string]any{})); m.Role = a2a.MessageRoleAgent; return m }(), "", "", a2a.ErrInvalidParams},
		{"long contextId", func() *a2a.Message {
			m := msg(data(map[string]any{}))
			m.ContextID = strings.Repeat("c", 300)
			return m
		}(), "", "", a2a.ErrInvalidParams},
		{"multibyte ids count characters", func() *a2a.Message {
			m := msg(data(map[string]any{"a": 1}))
			m.ID = strings.Repeat("é", 256)
			m.ContextID = strings.Repeat("é", 256)
			return m
		}(), "", `{"a":1}`, nil},
		{"too many characters", func() *a2a.Message { m := msg(data(map[string]any{})); m.ID = strings.Repeat("é", 257); return m }(), "", "", a2a.ErrInvalidParams},
		{"referenceTaskIds ignored", func() *a2a.Message {
			m := msg(data(map[string]any{"a": 1}))
			m.ReferenceTasks = []a2a.TaskID{"other"}
			return m
		}(), "", `{"a":1}`, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseMessage(tc.msg, tc.textParam)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestTaskStateMapping(t *testing.T) {
	tests := map[ir.Status]a2a.TaskState{
		ir.NotStarted:         a2a.TaskStateSubmitted,
		ir.Queued:             a2a.TaskStateSubmitted,
		ir.Running:            a2a.TaskStateWorking,
		ir.Waiting:            a2a.TaskStateWorking,
		ir.Succeeded:          a2a.TaskStateCompleted,
		ir.PartiallySucceeded: a2a.TaskStateCompleted,
		ir.Failed:             a2a.TaskStateFailed,
		ir.Aborted:            a2a.TaskStateCanceled,
		ir.Rejected:           a2a.TaskStateRejected,
	}
	for status, want := range tests {
		got, _ := taskState(status)
		assert.Equal(t, want, got, status.String())
	}
	_, text := taskState(ir.Waiting)
	assert.Contains(t, text, "person")
}

func outputRun(status ir.Status, value string, maxSize int) *Run {
	stored := `{"summary":` + value + `}`
	dag := &ir.DAG{
		MaxOutputSize: maxSize,
		Outputs:       map[string]ir.DAGOutput{"summary": {Step: "s", Output: "summary"}, "missing": {Step: "s", Output: "nope"}},
		Steps:         []ir.Step{{ID: "s", Name: "s", Outputs: []ir.StepOutputDeclaration{{Name: "summary", Type: "string"}}}},
	}
	return &Run{
		DAG: dag,
		Status: &ir.DAGRunStatus{
			DAGRunID: "run1", Status: status,
			Nodes: []*ir.Node{{Step: dag.Steps[0], Status: ir.NodeSucceeded, StepOutputsValue: &stored}},
		},
	}
}

func TestBuildTaskOutputs(t *testing.T) {
	task := BuildTask(outputRun(ir.Succeeded, `"hello"`, 0), "")
	assert.Equal(t, a2a.TaskID("run1"), task.ID)
	assert.Equal(t, "run1", task.ContextID)
	require.Len(t, task.Artifacts, 1)
	body, err := json.Marshal(task.Artifacts[0])
	require.NoError(t, err)
	assert.JSONEq(t, `{"artifactId":"outputs","name":"outputs","parts":[{"data":{"summary":"hello"},"mediaType":"application/json"}]}`, string(body))
	assert.Nil(t, task.History)
}

func TestBuildTaskOutputsOmitted(t *testing.T) {
	oversized := BuildTask(outputRun(ir.Succeeded, `"`+strings.Repeat("x", 100)+`"`, 50), "")
	assert.Empty(t, oversized.Artifacts)
	require.NotNil(t, oversized.Status.Message)
	assert.Contains(t, oversized.Status.Message.Parts[0].Text(), "max_output_size")

	for _, status := range []ir.Status{ir.Failed, ir.Aborted, ir.Rejected, ir.Running, ir.Queued} {
		task := BuildTask(outputRun(status, `"secret"`, 0), "")
		assert.Empty(t, task.Artifacts, status.String())
		if task.Status.Message != nil {
			assert.NotContains(t, task.Status.Message.Parts[0].Text(), "secret")
		}
	}
}

func TestBuildTaskContextID(t *testing.T) {
	run := outputRun(ir.Queued, `"x"`, 0)
	run.Status.A2AContextID = "ctx-1"
	assert.Equal(t, "ctx-1", BuildTask(run, "").ContextID)
}

// A result that secret masking changed is never shown in the artifact.
func TestBuildTaskOmitsMaskedOutputs(t *testing.T) {
	for _, masked := range []*ir.MaskedOutputs{{Published: []string{"summary"}}, {AllPublished: true}} {
		run := outputRun(ir.Succeeded, `"hunter2"`, 0)
		run.Status.Nodes[0].MaskedOutputs = masked
		task := BuildTask(run, "")
		assert.Equal(t, a2a.TaskStateCompleted, task.Status.State)
		raw, err := json.Marshal(task)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "hunter2")
		assert.Empty(t, task.Artifacts)
	}
}

// singleOutput drops the fixture's second output, so summary is the DAG's only
// output.
func singleOutput(run *Run) *Run {
	delete(run.DAG.Outputs, "missing")
	return run
}

// With text_output, the outputs artifact holds one text part; masked,
// oversized and failed runs still omit it, and no text_output keeps JSON.
func TestBuildTaskTextOutput(t *testing.T) {
	// given a run whose "summary" output is the published text output
	task := BuildTask(singleOutput(outputRun(ir.Succeeded, `"**Done**"`, 0)), "summary")
	require.Len(t, task.Artifacts, 1)
	body, err := json.Marshal(task.Artifacts[0])
	require.NoError(t, err)
	assert.JSONEq(t, `{"artifactId":"outputs","name":"outputs","parts":[{"text":"**Done**","mediaType":"text/plain"}]}`, string(body))

	// and a captured string output, such as a chat step's reply, is text too
	reply := singleOutput(outputRun(ir.Succeeded, `"**Done**"`, 0))
	reply.DAG.Steps[0].Outputs[0].Source = ir.StepDeclaredOutputSourceCapture
	assert.Equal(t, "**Done**", BuildTask(reply, "summary").Artifacts[0].Parts[0].Text())

	// when the output is oversized, masked, or the run failed, then nothing is shown
	big := BuildTask(singleOutput(outputRun(ir.Succeeded, `"`+strings.Repeat("x", 100)+`"`, 50)), "summary")
	assert.Empty(t, big.Artifacts)
	assert.Contains(t, big.Status.Message.Parts[0].Text(), "max_output_size")
	masked := outputRun(ir.Succeeded, `"hunter2"`, 0)
	masked.Status.Nodes[0].MaskedOutputs = &ir.MaskedOutputs{AllPublished: true}
	assert.Empty(t, BuildTask(singleOutput(masked), "summary").Artifacts)
	assert.Empty(t, BuildTask(singleOutput(outputRun(ir.Failed, `"x"`, 0)), "summary").Artifacts)

	// when text_output is omitted, then the JSON artifact is unchanged
	plain := BuildTask(singleOutput(outputRun(ir.Succeeded, `"**Done**"`, 0)), "")
	assert.NotNil(t, plain.Artifacts[0].Parts[0].Data())
}

func TestCardAdvertisesTextOutputOnlyWhenConfigured(t *testing.T) {
	// given publications with and without text_output
	plain := BuildCard(a2apub.Entry{ID: "a", Name: "a"}, "https://x/a", time.Second)
	text := BuildCard(a2apub.Entry{ID: "a", Name: "a", TextOutput: "answer"}, "https://x/a", time.Second)

	// then only the configured one advertises text/plain, and the version differs
	assert.Equal(t, []string{"application/json"}, plain.DefaultOutputModes)
	assert.Equal(t, []string{"application/json", "text/plain"}, text.DefaultOutputModes)
	assert.NotEqual(t, plain.Version, text.Version)

	// and a publication without text_output keeps the version it had before the field
	assert.Equal(t, "c31f4446", plain.Version)
}

// The DAG stored with a run decides, since the publication checks only the
// current DAG: a run whose DAG has several outputs, a json output, or a string
// output that holds no string keeps the JSON artifact.
func TestBuildTaskTextOutputFallsBackToJSON(t *testing.T) {
	// given a run whose DAG declares two outputs, then both stay in one data part
	multi := outputRun(ir.Succeeded, `"hello"`, 0)
	stored := `{"summary":"hello","other":"x"}`
	multi.Status.Nodes[0].StepOutputsValue = &stored
	multi.DAG.Steps[0].Outputs = append(multi.DAG.Steps[0].Outputs, ir.StepOutputDeclaration{Name: "other", Type: "string"})
	multi.DAG.Outputs = map[string]ir.DAGOutput{"summary": {Step: "s", Output: "summary"}, "other": {Step: "s", Output: "other"}}
	assert.JSONEq(t, `{"summary":"hello","other":"x"}`, dataPart(t, BuildTask(multi, "summary")))

	// and a json output stays JSON, even when its value is a string
	doc := singleOutput(outputRun(ir.Succeeded, `"\"hi\""`, 0))
	doc.DAG.Steps[0].Outputs[0].Type = ir.StepDeclaredOutputTypeJSON
	assert.JSONEq(t, `{"summary":"hi"}`, dataPart(t, BuildTask(doc, "summary")))

	// and a captured string output that holds null is not an empty text part
	null := singleOutput(outputRun(ir.Succeeded, `null`, 0))
	null.DAG.Steps[0].Outputs[0].Source = ir.StepDeclaredOutputSourceCapture
	assert.JSONEq(t, `{"summary":null}`, dataPart(t, BuildTask(null, "summary")))
}

// dataPart is the JSON of the data part of the task's single artifact.
func dataPart(t *testing.T, task *a2a.Task) string {
	t.Helper()
	require.Len(t, task.Artifacts, 1)
	require.Len(t, task.Artifacts[0].Parts, 1)
	data := task.Artifacts[0].Parts[0].Data()
	require.NotNil(t, data, "the part is not a data part")
	b, err := json.Marshal(data)
	require.NoError(t, err)
	return string(b)
}
