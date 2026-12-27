// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// Root outputs namespace from the status a real run stores (Spec 106).
func TestDAGOutputsNamespaceFromRealRun(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	testDAG := th.DAG(t, `
outputs:
  summary: ${diagnose.outputs.summary}
  findings: ${diagnose.outputs.findings}
  skipped: ${later.outputs.value}
  report: ${publish.outputs.report}
  count: ${publish.outputs.count}
steps:
  - id: diagnose
    run: |
      printf 'summary=all good\n' >> "$DAGU_OUTPUT_FILE"
      printf 'findings<<JSON\n{"a":[1,2]}\nJSON\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: summary
      - name: findings
        type: json
  - id: later
    depends: diagnose
    preconditions:
      - condition: "1"
        expected: "2"
    run: printf 'value=x\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: value
  - id: publish
    action: outputs.write
    with:
      values:
        report:
          total: 3
        count: 3
`)
	testDAG.Agent().RunSuccess(t)
	testDAG.AssertLatestStatus(t, ir.Succeeded)

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
	require.NoError(t, err)
	got := ir.ProjectDAGOutputs(testDAG.DAG, &status)
	require.Len(t, got, 4)
	require.JSONEq(t, `"all good"`, string(got["summary"]))
	require.JSONEq(t, `{"a":[1,2]}`, string(got["findings"]))
	require.JSONEq(t, `{"total":3}`, string(got["report"]))
	require.JSONEq(t, `3`, string(got["count"]))
}

// A parent run and the outputs of the run itself hold the results that a DAG
// declares, in place of any other value that its steps publish under those names.
func TestDAGOutputsReachParentAndRun(t *testing.T) {
	t.Parallel()

	const child = `
outputs:
  total: ${count.outputs.orders}
  report: ${count.outputs.report}
steps:
  - id: early
    action: outputs.write
    with:
      values:
        extra: kept
  - id: count
    depends: early
    run: |
      printf 'orders=12\n' >> "$DAGU_OUTPUT_FILE"
      printf 'report={"rows":[1,2]}\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: orders
      - name: report
        type: json
  - id: late
    depends: count
    action: outputs.write
    with:
      values:
        total: 99
`

	th := test.Setup(t)
	run := th.DAG(t, child)
	run.Agent().RunSuccess(t)
	require.Equal(t, map[string]string{"total": "12", "report": `{"rows":[1,2]}`, "extra": "kept"}, run.ReadOutputs(t))

	parent := th.DAG(t, `
steps:
  - id: single
    action: dag.run
    with:
      dag: counted
    output: SINGLE
  - id: fan
    depends: single
    action: dag.run
    with:
      dag: counted
    parallel:
      items: [a]
  - id: use
    depends: fan
    run: echo '${single.outputs.total}|${single.outputs.report}|${single.outputs.extra}|${SINGLE.outputValues.total}|${fan.outputs[0].total}'
    output: SEEN
---
name: counted
`+child)
	parent.Agent().RunSuccess(t)
	parent.AssertOutputs(t, map[string]any{"SEEN": `12|{"rows":[1,2]}|kept|12|12`})
}
