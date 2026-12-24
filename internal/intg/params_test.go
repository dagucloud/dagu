// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInlineParams_DefaultsAndJSONSerialization(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dagFile := th.CreateDAGFile(t, "inline-defaults.yaml", `
name: inline-defaults
params:
  - name: region
    default: us-east-1
    type: string
  - name: count
    default: 3
    type: integer
  - name: debug
    default: false
    type: boolean
steps:
  - name: shell-values
    run: echo "region=$region count=$count debug=$debug"
    output: SHELL_VALUES
  - name: params-json
    run: printenv DAG_PARAMS_JSON
    output: PARAMS_JSON
`)

	runID := uuid.Must(uuid.NewV7()).String()
	th.RunCommand(t, cmd.Start(), test.CmdTest{
		Args:        []string{"start", "--run-id", runID, dagFile},
		ExpectedOut: []string{"DAG run finished"},
	})

	status, outputs := readAttemptStatusAndOutputs(t, th, "inline-defaults", runID)
	require.Equal(t, ir.Succeeded, status.Status)
	assert.Equal(t, []string{"region=us-east-1", "count=3", "debug=false"}, status.ParamsList)

	require.Contains(t, outputs.Outputs, "shellValues")
	require.Contains(t, outputs.Outputs, "paramsJson")
	assert.Equal(t, "region=us-east-1 count=3 debug=false", outputs.Outputs["shellValues"])
	assert.JSONEq(t, `{"region":"us-east-1","count":"3","debug":"false"}`, outputs.Outputs["paramsJson"])
	assert.JSONEq(t, `["region=us-east-1","count=3","debug=false"]`, outputs.Metadata.Params)
}

func TestInlineParams_StartFailsWhenRequiredMissing(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dagFile := th.CreateDAGFile(t, "inline-required.yaml", `
name: inline-required
params:
  - name: region
    type: string
    required: true
steps:
  - name: should-not-run
    run: echo "region=$region"
`)

	runID := uuid.Must(uuid.NewV7()).String()
	err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
		Args: []string{"start", "--run-id", runID, dagFile},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "region")

	_, err = th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef("inline-required", runID))
	require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
}

func TestInlineParams_StartFailsOnInvalidTypedValue(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dagFile := th.CreateDAGFile(t, "inline-invalid.yaml", `
name: inline-invalid
params:
  - name: region
    type: string
    required: true
  - name: count
    type: integer
    required: true
steps:
  - name: should-not-run
    command: echo "region=$region count=$count"
`)

	runID := uuid.Must(uuid.NewV7()).String()
	err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
		Args: []string{
			"start",
			"--run-id", runID,
			"--params", "region=us-west-2 count=abc",
			dagFile,
		},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "count")
	require.Contains(t, err.Error(), "integer")

	_, err = th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef("inline-invalid", runID))
	require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
}

func TestInlineParams_LocalSubDAGRuntimeCoercion(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dagFile := th.CreateDAGFile(t, "inline-subdag.yaml", `
name: inline-subdag-parent
steps:
  - name: invoke-child
    action: dag.run
    with:
      dag: inline-subdag-child
      params: "region=us-west-2 count=5 debug=true"

---
name: inline-subdag-child
params:
  - name: region
    type: string
    enum: [us-east-1, us-west-2]
    required: true
  - name: count
    type: integer
    minimum: 1
    maximum: 10
    required: true
  - name: debug
    type: boolean
    required: true
steps:
  - name: shell-values
    command: echo "region=$region count=$count debug=$debug"
    output: SHELL_VALUES
  - name: params-json
    command: printenv DAG_PARAMS_JSON
    output: PARAMS_JSON
`)

	runID := uuid.Must(uuid.NewV7()).String()
	th.RunCommand(t, cmd.Start(), test.CmdTest{
		Args:        []string{"start", "--run-id", runID, dagFile},
		ExpectedOut: []string{"DAG run finished"},
	})

	rootRef := ir.NewDAGRunRef("inline-subdag-parent", runID)
	parentAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, rootRef)
	require.NoError(t, err)

	parentStatus, err := parentAttempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, parentStatus.Status)
	require.Len(t, parentStatus.Nodes, 1)
	require.Len(t, parentStatus.Nodes[0].SubRuns, 1)

	subRunID := parentStatus.Nodes[0].SubRuns[0].DAGRunID
	subStatus, subOutputs := readSubAttemptStatusAndOutputs(t, th, rootRef, subRunID)
	require.Equal(t, ir.Succeeded, subStatus.Status)
	assert.Equal(t, []string{"region=us-west-2", "count=5", "debug=true"}, subStatus.ParamsList)

	require.Contains(t, subOutputs.Outputs, "shellValues")
	require.Contains(t, subOutputs.Outputs, "paramsJson")
	assert.Equal(t, "region=us-west-2 count=5 debug=true", subOutputs.Outputs["shellValues"])
	assert.JSONEq(t, `{"region":"us-west-2","count":"5","debug":"true"}`, subOutputs.Outputs["paramsJson"])
	assert.JSONEq(t, `["region=us-west-2","count=5","debug=true"]`, subOutputs.Metadata.Params)
}

// A dag.run step that passes no params must still enforce the child's
// required params instead of running the child with the value unset.
func TestInlineParams_LocalSubDAGFailsWhenRequiredMissing(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dagFile := th.CreateDAGFile(t, "inline-subdag-required.yaml", `
name: inline-subdag-required-parent
steps:
  - name: invoke-child
    action: dag.run
    with:
      dag: inline-subdag-required-child

---
name: inline-subdag-required-child
params:
  - name: region
    type: string
    required: true
steps:
  - name: should-not-run
    run: echo "region=$region"
`)

	runID := uuid.Must(uuid.NewV7()).String()
	err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
		Args: []string{"start", "--run-id", runID, dagFile},
	})
	require.Error(t, err)

	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef("inline-subdag-required-parent", runID))
	require.NoError(t, err)
	parentStatus, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, parentStatus.Status)
	require.Len(t, parentStatus.Nodes, 1)
	require.Equal(t, ir.NodeFailed, parentStatus.Nodes[0].Status)
	assert.Contains(t, parentStatus.Nodes[0].Error, "region")
}

func readAttemptStatusAndOutputs(t *testing.T, th test.Command, dagName, runID string) (*ir.DAGRunStatus, *ir.DAGRunOutputs) {
	t.Helper()

	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagName, runID))
	require.NoError(t, err)

	status, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)

	outputs, err := attempt.ReadOutputs(th.Context)
	require.NoError(t, err)

	return status, outputs
}

func readSubAttemptStatusAndOutputs(t *testing.T, th test.Command, rootRef ir.DAGRunRef, subRunID string) (*ir.DAGRunStatus, *ir.DAGRunOutputs) {
	t.Helper()

	attempt, err := th.DAGRunRepository.FindSubAttempt(th.Context, rootRef, subRunID)
	require.NoError(t, err)

	status, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)

	outputs, err := attempt.ReadOutputs(th.Context)
	require.NoError(t, err)

	return status, outputs
}

// A child gets each value that a reference puts into its params as it is and as
// one param.
func TestChildParamsKeepInsertedValues(t *testing.T) {
	values := []struct{ name, text string }{
		{"Quote", `p"a b`},
		{"JSON", `{"k":"v w"}`},
		{"WindowsPath", `C:\new\tab`},
		{"EscapeSequence", `a\nb`},
		{"LineBreak", "a\nb"},
		{"TrailingBackslash", `dir\`},
	}
	// The steps that pass the value of ${env.V0} or the JSON string %[2]s to the
	// child as PW, for value number 0.
	for name, tc := range map[string]struct{ steps, want string }{
		"Foreach":    {steps: `{id: s%[1]d, foreach: {items: [%[2]s], key: k, steps: [{id: b, action: dag.run, with: {dag: child, params: {PW: "${foreach.item}", OTHER: keep, ID: %[1]d}}}]}}`},
		"Parallel":   {steps: `{id: s%[1]d, action: dag.run, with: {dag: child, params: {PW: "${env.V%[1]d}", OTHER: keep, ID: %[1]d}}, parallel: {items: [a]}}`},
		"ItemInText": {steps: `{id: s%[1]d, action: dag.run, with: {dag: child, params: {PW: "<${ITEM.v}>", OTHER: keep, ID: %[1]d}}, parallel: {items: [{v: %[2]s}]}}`, want: "<%s>"},
		"EnvInText":  {steps: `{id: s%[1]d, action: dag.run, with: {dag: child, params: {PW: "<${V%[1]d}>", OTHER: keep, ID: %[1]d}}}`, want: "<%s>"},
		"StepOutput": {steps: `{id: o%[1]d, action: outputs.write, with: {values: {r: %[2]s}}}
  - {id: s%[1]d, depends: o%[1]d, action: dag.run, with: {dag: child, params: {PW: "${steps.o%[1]d.outputs.r}", OTHER: keep, ID: %[1]d}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			th := test.SetupCommand(t)
			var env, steps strings.Builder
			for i, value := range values {
				quoted, err := json.Marshal(value.text)
				require.NoError(t, err)
				fmt.Fprintf(&env, "  - V%d: %s\n", i, quoted)
				fmt.Fprintf(&steps, "  - "+tc.steps+"\n", i, quoted)
			}
			received := t.TempDir()
			th.CreateDAGFile(t, "pass_values.yaml", fmt.Sprintf(`type: graph
env:
%ssteps:
%s---
name: child
params: [{name: ID, default: none}, {name: PW, default: none}, {name: OTHER, default: none}]
steps:
  - action: file.write
    with: {path: '%s/${params.ID}', content: "${params.PW} ${params.OTHER}"}
`, env.String(), steps.String(), filepath.ToSlash(received)))

			runErr := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", "pass_values"}})
			for i, value := range values {
				t.Run(value.name, func(t *testing.T) {
					got, err := os.ReadFile(filepath.Join(received, strconv.Itoa(i)))
					require.NoError(t, err)
					assert.Equal(t, fmt.Sprintf(cmp.Or(tc.want, "%s")+" keep", value.text), string(got))
				})
			}
			assert.NoError(t, runErr)
		})
	}
}

// An item without a name in params given as a string is read as params when it
// holds no space, tab, line break, or double quote: the child reads each param
// in the value of the reference.
func TestChildParamsSplitUnquotedReference(t *testing.T) {
	th := test.SetupCommand(t)
	received := filepath.Join(t.TempDir(), "received")
	th.CreateDAGFile(t, "pass_args.yaml", fmt.Sprintf(`steps:
  - action: dag.run
    with: {dag: child, params: "${ITEM.args}"}
    parallel: {items: [{args: 'PW="a b" OTHER=c'}]}
---
name: child
params: [{name: PW, default: none}, {name: OTHER, default: none}]
steps:
  - action: file.write
    with: {path: '%s', content: "${params.PW}|${params.OTHER}"}
`, filepath.ToSlash(received)))

	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "pass_args"}})
	got, err := os.ReadFile(received)
	require.NoError(t, err)
	assert.Equal(t, "a b|c", string(got))
}
