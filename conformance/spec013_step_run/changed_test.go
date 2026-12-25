// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec013_step_run_test

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// changedDAG is fromRunsDAG with a step after consume, which a run of
// consume skips and carries nothing for.
const changedDAG = fromRunsDAG + `  - name: notify
    depends: [consume]
    run: echo notify
`

// refusal is the 400 answer of a start that refuses carried steps.
type refusal struct {
	Message string `json:"message"`
	Details struct {
		RefusedSteps []api.CarriedStepCheck `json:"refusedSteps"`
	} `json:"details"`
}

func editSpec(t *testing.T, server test.Server, name, spec string) {
	t.Helper()
	server.Client().Put("/api/v1/dags/"+name+"/spec", map[string]any{"spec": spec}).
		ExpectStatus(http.StatusOK).Send(t)
}

// A step carried from outputsFromRunId that changed since that run is refused
// with what changed, unless allowChangedSteps names it. A run that reuses it
// anyway records what changed, and a later run that takes the step from that
// run needs consent of its own. A changed step after the selection carries
// nothing and does not count.
func TestChangedCarriedStep(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixtures assume a POSIX sh is available")
	}
	server := newServer(t)
	const name = "changed_carried"
	createDAG(t, server, name, changedDAG)
	path := "/api/v1/dags/" + name + "/start"
	from := func(runID string, extra map[string]any) map[string]any {
		body := map[string]any{"steps": []string{"consume"}, "outputsFromRunId": runID}
		maps.Copy(body, extra)
		return body
	}

	source := startRun(t, server, path, map[string]any{})
	waitForStatus(t, server, name, source, api.StatusSuccess)
	sourceTag := builtTag(t, server, name, source)

	editSpec(t, server, name, strings.Replace(changedDAG, "echo notify", "echo notified", 1))
	after := startRun(t, server, path, from(source, nil))
	waitForStatus(t, server, name, after, api.StatusSuccess)

	edited := strings.Replace(changedDAG, `echo "built $T"`, `echo "built again $T"`, 1)
	editSpec(t, server, name, edited)
	var refused refusal
	server.Client().Post(path, from(source, nil)).ExpectStatus(http.StatusBadRequest).Send(t).Unmarshal(t, &refused)
	want := fmt.Sprintf("step build cannot be reused from run %s: the step changed since that run", source)
	assert.Equal(t, want, refused.Message)
	require.Len(t, refused.Details.RefusedSteps, 1)
	step := refused.Details.RefusedSteps[0]
	assert.Equal(t, "build", step.Step)
	assert.Equal(t, source, step.RunId)
	assert.Equal(t, api.CarriedStepCheckStatusChanged, step.Status)
	assert.Equal(t, []api.StepChangeKind{api.StepChangeKindStep}, step.Changes)
	require.NotNil(t, step.Message)
	assert.Equal(t, want, *step.Message)

	consented := startRun(t, server, path, from(source, map[string]any{"allowChangedSteps": []string{"img"}}))
	waitForStatus(t, server, name, consented, api.StatusSuccess)
	assert.Contains(t, stepLog(t, server, name, consented, "consume"), "tag="+sourceTag)
	inputs := runDetails(t, server, name, consented).ReusedInputs
	require.NotNil(t, inputs)
	require.Len(t, *inputs, 1)
	require.NotNil(t, (*inputs)[0].Changes)
	assert.Equal(t, []api.StepChangeKind{api.StepChangeKindStep}, *(*inputs)[0].Changes)

	// The definition of build is the same as in the consented run, but its
	// outputs there came from the build before the edit.
	server.Client().Post(path, from(consented, nil)).ExpectStatus(http.StatusBadRequest).Send(t).Unmarshal(t, &refused)
	assert.Equal(t, fmt.Sprintf("step build cannot be reused from run %s: in that run it or a step it depends on took outputs of a changed step", consented), refused.Message)

	body := server.Client().Post(path, from(source, map[string]any{"allowChangedSteps": []string{"nope"}})).
		ExpectStatus(http.StatusBadRequest).Send(t).Body
	assert.Contains(t, body, `allowChangedSteps: unknown step \"nope\"`)
	body = server.Client().Post(path, map[string]any{"reuseFrom": source, "allowChangedSteps": []string{"build"}}).
		ExpectStatus(http.StatusBadRequest).Send(t).Body
	assert.Contains(t, body, "or allowChangedSteps")
	// The request validator or the server answers, each naming the field.
	body = server.Client().Post(path, map[string]any{"allowChangedSteps": []string{"build"}}).
		ExpectStatus(http.StatusBadRequest).Send(t).Body
	assert.Contains(t, body, "allowChangedSteps")
}

// The previews plan a run of selected steps as the start would and report
// each carried step, for the saved file and for a draft of it.
func TestPreviewCarriedSteps(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixtures assume a POSIX sh is available")
	}
	server := newServer(t)
	const name = "changed_preview"
	createDAG(t, server, name, changedDAG)
	source := startRun(t, server, "/api/v1/dags/"+name+"/start", map[string]any{})
	waitForStatus(t, server, name, source, api.StatusSuccess)
	edited := strings.Replace(changedDAG, `echo "built $T"`, `echo "built again $T"`, 1)
	editSpec(t, server, name, edited)

	var saved api.StepReuseCheck
	server.Client().Post("/api/v1/dags/"+name+"/start-preview", map[string]any{
		"steps":            []string{"consume"},
		"outputsFromRunId": source,
	}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &saved)
	require.Len(t, saved.Carried, 1)
	assert.Equal(t, "build", saved.Carried[0].Step)
	assert.Equal(t, api.CarriedStepCheckStatusChanged, saved.Carried[0].Status)
	assert.Equal(t, []api.StepChangeKind{api.StepChangeKindStep}, saved.Carried[0].Changes)
	assert.Empty(t, saved.Missing)

	// A draft with the text of the source run: nothing changed for build.
	var draft api.StepReuseCheck
	server.Client().Post("/api/v1/dag-runs/preview", map[string]any{
		"spec":             changedDAG,
		"name":             name,
		"draftOf":          name,
		"steps":            []string{"consume"},
		"outputsFromRunId": source,
	}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &draft)
	require.Len(t, draft.Carried, 1)
	assert.Equal(t, api.CarriedStepCheckStatusUnchanged, draft.Carried[0].Status)
	assert.Empty(t, draft.Carried[0].Changes)
	assert.Nil(t, draft.Carried[0].Message)

	// An entry whose run is gone is reported, not refused.
	var gone api.StepReuseCheck
	server.Client().Post("/api/v1/dags/"+name+"/start-preview", map[string]any{
		"steps":           []string{"consume"},
		"outputsFromRuns": map[string]string{"build": "gone-run"},
	}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &gone)
	require.Len(t, gone.Carried, 1)
	assert.Equal(t, api.CarriedStepCheckStatusUnavailable, gone.Carried[0].Status)
}

// A run that carries steps from another takes the values that it computed for
// the params, whichever way it names that run, and so do the previews. Another
// definition of the param counts as a change that the answer names.
func TestCarriedStepsKeepComputedParams(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixtures assume a POSIX sh is available")
	}
	const x = "  - name: x\n    eval: \"$(od -An -N8 -tx1 /dev/urandom | tr -d ' \\n')\"\n"
	spec := strings.Replace(changedDAG, "steps:\n", x+"steps:\n", 1)
	server := newServer(t)
	const name = "changed_computed"
	createDAG(t, server, name, spec)
	path := "/api/v1/dags/" + name + "/start"
	computed := func(runID string) string {
		params := runDetails(t, server, name, runID).Params
		require.NotNil(t, params)
		_, value, ok := strings.Cut(*params, "x=")
		require.True(t, ok, *params)
		return value
	}
	source := startRun(t, server, path, map[string]any{})
	waitForStatus(t, server, name, source, api.StatusSuccess)
	other := startRun(t, server, path, map[string]any{})
	waitForStatus(t, server, name, other, api.StatusSuccess)

	selected := map[string]any{"steps": []string{"consume"}, "outputsFromRunId": source}
	named := map[string]any{"steps": []string{"consume"}, "outputsFromRuns": map[string]string{"build": source}}
	for _, body := range []map[string]any{selected, named} {
		var saved, draft api.StepReuseCheck
		server.Client().Post("/api/v1/dags/"+name+"/start-preview", body).
			ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &saved)
		draftBody := map[string]any{"spec": spec, "name": name, "draftOf": name}
		maps.Copy(draftBody, body)
		server.Client().Post("/api/v1/dag-runs/preview", draftBody).
			ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &draft)
		for _, check := range []api.StepReuseCheck{saved, draft} {
			require.Len(t, check.Carried, 1)
			assert.Equal(t, api.CarriedStepCheckStatusUnchanged, check.Carried[0].Status)
		}
		run := startRun(t, server, path, body)
		waitForStatus(t, server, name, run, api.StatusSuccess)
		assert.Equal(t, computed(source), computed(run))
	}

	// No run can have the values of two that differ.
	var refused refusal
	server.Client().Post(path, map[string]any{
		"steps": []string{"consume"}, "outputsFromRunId": source, "outputsFromRuns": map[string]string{"build": other},
	}).ExpectStatus(http.StatusBadRequest).Send(t).Unmarshal(t, &refused)
	assert.Equal(t, fmt.Sprintf("step build cannot be reused from run %s: the parameters (x) changed since that run", other), refused.Message)

	editSpec(t, server, name, strings.Replace(spec, "echo notify", "echo notified", 1))
	reused := startRun(t, server, path, map[string]any{"reuseFrom": source})
	waitForStatus(t, server, name, reused, api.StatusSuccess)
	assert.Equal(t, computed(source), computed(reused))
	assert.NotNil(t, runDetails(t, server, name, reused).ReusedInputs)

	editSpec(t, server, name, strings.Replace(spec, "-N8", "-N4", 1))
	server.Client().Post(path, selected).ExpectStatus(http.StatusBadRequest).Send(t).Unmarshal(t, &refused)
	assert.Equal(t, fmt.Sprintf("step build cannot be reused from run %s: the parameters (x) changed since that run", source), refused.Message)
	rerun := startRun(t, server, path, map[string]any{"reuseFrom": source})
	waitForStatus(t, server, name, rerun, api.StatusSuccess)
	assert.Nil(t, runDetails(t, server, name, rerun).ReusedInputs)
	assert.NotEqual(t, computed(source), computed(rerun))
}

// The value that a run takes from another places it too, so the server
// computes none for it.
func TestCarriedStepsKeepThePlacement(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fixtures assume a POSIX sh is available")
	}
	evals := t.TempDir() + "/evals"
	spec := fmt.Sprintf("queue: \"q-${params.x}\"\nparams:\n  - name: x\n    eval: \"$(echo 1 >> '%s'; grep -c 1 '%s')\"\n", evals, evals) +
		"steps:\n  - name: build\n    run: echo build\n  - name: consume\n    depends: [build]\n    run: echo x=${params.x}\n"
	server := newServer(t)
	const name = "changed_placed"
	createDAG(t, server, name, spec)
	path := "/api/v1/dags/" + name + "/start"
	source := startRun(t, server, path, map[string]any{})
	waitForStatus(t, server, name, source, api.StatusSuccess)
	count, err := os.ReadFile(evals)
	require.NoError(t, err)

	run := startRun(t, server, path, map[string]any{"steps": []string{"consume"}, "outputsFromRunId": source})
	waitForStatus(t, server, name, run, api.StatusSuccess)
	assert.Equal(t, stepLog(t, server, name, source, "consume"), stepLog(t, server, name, run, "consume"))
	after, err := os.ReadFile(evals)
	require.NoError(t, err)
	assert.Equal(t, string(count), string(after))
}
