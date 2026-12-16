// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagtest"
)

// runChildTestFile runs every case of a test file whose tested DAG is the
// parent document of dagYAML, and returns the results by case name.
func runChildTestFile(t *testing.T, dagYAML, casesYAML string) map[string]caseResult {
	t.Helper()

	ctx, _ := newCaseTestContext(t)
	return runChildTestFileIn(t, ctx, dagYAML, casesYAML)
}

func runChildTestFileIn(t *testing.T, ctx *Context, dagYAML, casesYAML string) map[string]caseResult {
	t.Helper()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "wf.yaml"), []byte(dagYAML), 0o600))
	path := filepath.Join(dir, "wf.test.yaml")
	require.NoError(t, os.WriteFile(path, []byte("dag: wf.yaml\ncases:\n"+casesYAML), 0o600))
	file, err := dagtest.LoadFile(ctx, path, testLoadOptions(ctx)...)
	require.NoError(t, err)

	results := make(map[string]caseResult)
	for _, c := range file.Cases {
		results[c.Name] = runTestCase(ctx, file, c, testOptions{timeout: time.Minute}, asWritten)
	}
	return results
}

func requirePassed(t *testing.T, r caseResult) {
	t.Helper()
	require.Empty(t, r.errors)
	require.Empty(t, r.failures)
}

// A mocked step of a real child replaces its command and publishes its
// output to the parent, and a failing mock fails the parent step.
func TestChildStepMocks(t *testing.T) {
	t.Parallel()

	sentinel := filepath.Join(t.TempDir(), "ran")
	results := runChildTestFile(t, `
steps:
  - name: call
    action: dag.run
    with:
      dag: child
---
name: child
steps:
  - id: build
    run: touch `+sentinel+`
    outputs:
      - name: summary
  - id: publish
    depends: build
    action: outputs.write
    with:
      values:
        summary: ${steps.build.outputs.summary}
`, `
  - name: mocked
    real: [call]
    children:
      call:
        mocks:
          build: {outputs: {summary: v1}}
    expect:
      status: succeeded
      steps:
        call:
          status: succeeded
          outputs: {summary: v1}
  - name: failing
    real: [call]
    children:
      call:
        mocks:
          build: {exit_code: 1}
    expect:
      status: failed
      steps:
        call: failed
`)
	requirePassed(t, results["mocked"])
	requirePassed(t, results["failing"])
	assert.NoFileExists(t, sentinel)
}

// A retry of the parent step continues the child's result sequence, and two
// parent steps calling one child DAG have independent mocks. A parent step
// that shares a name with a child step does not take its mock.
func TestChildMockScopes(t *testing.T) {
	t.Parallel()

	const dag = `
steps:
  - name: build
    action: dag.run
    with:
      dag: child
    retry_policy:
      limit: 1
      interval_sec: 0
  - name: other
    action: dag.run
    with:
      dag: child
---
name: child
steps:
  - name: build
    run: exit 1
`
	results := runChildTestFile(t, dag, `
  - name: retry continues
    real: [build]
    mocks:
      other: {}
    children:
      build:
        mocks:
          build:
            results:
              - exit_code: 1
              - exit_code: 0
    expect:
      status: succeeded
      steps:
        build: {status: succeeded, attempts: 2}
  - name: independent
    real: [build, other]
    children:
      build:
        mocks:
          build: {exit_code: 0}
      other:
        mocks:
          build: {exit_code: 1}
    expect:
      status: failed
      steps:
        build: succeeded
        other: failed
`)
	requirePassed(t, results["retry continues"])
	requirePassed(t, results["independent"])
}

// A real child without a children entry runs as before.
func TestChildWithoutEntryUnchanged(t *testing.T) {
	t.Parallel()

	results := runChildTestFile(t, `
steps:
  - name: call
    action: dag.run
    with:
      dag: child
---
name: child
steps:
  - name: ok
    action: noop
`, `
  - name: plain
    real: [call]
    expect:
      status: succeeded
`)
	requirePassed(t, results["plain"])
}

// A child that a real run would hand to a worker runs in the test process,
// with its mocks.
func TestChildRunsLocally(t *testing.T) {
	t.Parallel()

	ctx, _ := newCaseTestContext(t)
	ctx.Config.DefaultExecMode = config.ExecutionModeDistributed
	results := runChildTestFileIn(t, ctx, `
steps:
  - name: call
    action: dag.run
    with:
      dag: child
---
name: child
worker_selector: {pool: gpu}
steps:
  - name: build
    run: exit 1
`, `
  - name: c
    real: [call]
    children:
      call:
        mocks: {build: {}}
    expect: {status: succeeded}
`)
	requirePassed(t, results["c"])
}

// A regular caller step named like a lifecycle handler type still takes its
// children entry.
func TestChildCallerNamedLikeHandler(t *testing.T) {
	t.Parallel()

	results := runChildTestFile(t, `
steps:
  - name: onSuccess
    action: dag.run
    with:
      dag: child
---
name: child
steps:
  - name: build
    run: exit 1
`, `
  - name: c
    real: [onSuccess]
    children:
      onSuccess:
        mocks:
          build: {exit_code: 0}
    expect: {status: succeeded}
`)
	requirePassed(t, results["c"])
}

// A child's lifecycle handler is scripted by a handler_on key of the entry.
func TestChildHandlerMock(t *testing.T) {
	t.Parallel()

	sentinel := filepath.Join(t.TempDir(), "ran")
	results := runChildTestFile(t, `
steps:
  - name: call
    action: dag.run
    with:
      dag: child
---
name: child
handler_on:
  success:
    run: touch `+sentinel+`
steps:
  - name: ok
    action: noop
`, `
  - name: c
    real: [call]
    children:
      call:
        mocks:
          handler_on.success: {}
    expect: {status: succeeded}
`)
	requirePassed(t, results["c"])
	assert.NoFileExists(t, sentinel)
}
