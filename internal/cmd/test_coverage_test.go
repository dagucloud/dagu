// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// coverageDAG has two steps and a failure handler.
const coverageDAG = `
steps:
  - id: build
    action: log.write
    with:
      message: build
  - id: publish
    depends: build
    action: log.write
    with:
      message: publish
handler_on:
  failure:
    action: log.write
    with:
      message: failed
`

// coverageSetup writes coverageDAG as release.yaml with the given test file
// content and returns the home, the DAG path as the report writes it, and
// the test file path.
func coverageSetup(t *testing.T, testFile string) (home, dag, file string) {
	t.Helper()

	home = writeInitDAG(t, "release.yaml", coverageDAG)
	file = filepath.Join(home, "dags", "release.test.yaml")
	writeTestFile(t, file, testFile)
	return home, testReportPath(filepath.Join(home, "dags", "release.yaml")), file
}

// A step that a case reached without asserting it, and a handler that no
// case reached, are reported in text, in detail with -v, and in JSON.
func TestTestCoverageGaps(t *testing.T) {
	t.Parallel()

	home, dag, file := coverageSetup(t, `cases:
  - name: succeeds
    expect:
      status: succeeded
      steps:
        build: succeeded
`)

	// given a run that leaves publish unasserted and the handler unreached
	// when the report is text
	stdout, err := runTestCommand(t, home, file)
	require.NoError(t, err)
	// then one headline names both gaps, ahead of the summary
	assert.Contains(t, stdout, "COVER  "+dag+": 1 not reached, 1 reached but unasserted\n\nCases: 1 passed\n")
	assert.NotContains(t, stdout, "Not reached:")

	// when verbose
	stdout, err = runTestCommand(t, home, "-v", file)
	require.NoError(t, err)
	assert.Contains(t, stdout, "       Not reached: handler_on.failure.\n       Reached but unasserted: publish.\n")

	// when JSON
	stdout, err = runTestCommand(t, home, "--format", "json", file)
	require.NoError(t, err)
	var report struct {
		Coverage []jsonCoverage `json:"coverage"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &report))
	assert.Equal(t, []jsonCoverage{{DAG: dag, NotReached: []string{"handler_on.failure"}, Unasserted: []string{"publish"}}}, report.Coverage)
}

// An assertion in a case that did not reach a handler does not make it
// asserted in a case that did.
func TestTestCoveragePerCase(t *testing.T) {
	t.Parallel()

	home, dag, file := coverageSetup(t, `mocks:
  build: {}
  publish: {}
  handler_on.failure: {}
cases:
  - name: fails
    mocks:
      build:
        exit_code: 1
    expect:
      status: failed
      steps:
        build: failed
        publish: aborted
  - name: succeeds
    expect:
      status: succeeded
      steps:
        build: succeeded
        publish: succeeded
        handler_on.failure: not_started
`)

	// given the handler asserted only in the case that did not reach it
	stdout, err := runTestCommand(t, home, "-v", file)
	require.NoError(t, err)

	// then it is reached but unasserted, and it is not unreached
	assert.Contains(t, stdout, "COVER  "+dag+": 1 reached but unasserted\n       Reached but unasserted: handler_on.failure.\n")
	assert.NotContains(t, stdout, "Not reached:")
}

// A DAG whose steps and handlers every case reached and asserted has no
// coverage line and no coverage field.
func TestTestCoverageNoGaps(t *testing.T) {
	t.Parallel()

	home, _, file := coverageSetup(t, `mocks:
  build: {}
  publish: {}
  handler_on.failure: {}
cases:
  - name: fails
    mocks:
      build:
        exit_code: 1
    expect:
      status: failed
      steps:
        build: failed
        publish: aborted
        handler_on.failure: succeeded
  - name: succeeds
    expect:
      status: succeeded
      steps:
        build: succeeded
        publish: succeeded
        handler_on.failure: not_started
`)

	stdout, err := runTestCommand(t, home, "-v", file)
	require.NoError(t, err)
	assert.NotContains(t, stdout, "COVER")
	assert.Equal(t, 2, countLines(stdout, "PASS"))

	stdout, err = runTestCommand(t, home, "--format", "json", file)
	require.NoError(t, err)
	assert.NotContains(t, stdout, "coverage")
}

// --run selects a subset of cases, so it leaves the coverage report out.
func TestTestCoverageSkippedWithRun(t *testing.T) {
	t.Parallel()

	home, _, file := coverageSetup(t, `cases:
  - name: succeeds
    expect:
      status: succeeded
`)

	stdout, err := runTestCommand(t, home, "--run", "succeeds", file)
	require.NoError(t, err)
	assert.Contains(t, stdout, "PASS")
	assert.NotContains(t, stdout, "COVER")

	stdout, err = runTestCommand(t, home, "--format", "json", "--run", "succeeds", file)
	require.NoError(t, err)
	assert.NotContains(t, stdout, "coverage")
}

// --update rewrites expect to assert every step, so it leaves the coverage
// report out.
func TestTestCoverageSkippedWithUpdate(t *testing.T) {
	t.Parallel()

	home, _, file := coverageSetup(t, `cases:
  - name: succeeds
    expect:
      status: succeeded
`)

	stdout, err := runTestCommand(t, home, "--update", file)
	require.NoError(t, err)
	assert.Contains(t, stdout, "PASS")
	assert.NotContains(t, stdout, "COVER")
}

func countLines(out, prefix string) int {
	n := 0
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

// A symbolic link to a DAG file and the file itself are one DAG.
func TestCoverageGapsResolveSymlinks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "target.yaml")
	require.NoError(t, os.WriteFile(target, []byte("steps: []\n"), 0o600))
	link := filepath.Join(dir, "alias.yaml")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}

	var gaps coverageGaps
	gaps.add(target, []stepCoverage{{label: "a", reached: true, asserted: true}, {label: "b"}})
	gaps.add(link, []stepCoverage{{label: "a", reached: true}, {label: "b", reached: true, asserted: true}})

	assert.Empty(t, gaps.gaps()[0].NotReached)
	assert.Equal(t, []string{"a"}, gaps.gaps()[0].Unasserted)
	assert.Len(t, gaps.gaps(), 1)
}

// A relative report path and an absolute symbolic link to it are one DAG file.
func TestCoverageGapsResolveRelativeSymlinks(t *testing.T) {
	// given a target and an absolute symbolic link, reported by relative path
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.WriteFile("target.yaml", []byte("steps: []\n"), 0o600))
	if err := os.Symlink(filepath.Join(dir, "target.yaml"), filepath.Join(dir, "alias.yaml")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}

	// when both are added
	var gaps coverageGaps
	gaps.add("target.yaml", []stepCoverage{{label: "a", reached: true, asserted: true}, {label: "b"}})
	gaps.add("alias.yaml", []stepCoverage{{label: "a", reached: true, asserted: true}, {label: "b", reached: true, asserted: true}})

	// then they aggregate into one entry, so the gap of one case is closed by the other
	assert.Empty(t, gaps.gaps())
	assert.Len(t, gaps.dags, 1)
}

// A step labelled like a handler does not hide the handler's gap.
func TestCoverageGapsSeparateHandlerLabels(t *testing.T) {
	t.Parallel()

	// given a step labelled handler_on.failure that is reached and asserted
	// and the failure handler that is not reached
	var gaps coverageGaps
	gaps.add("dag.yaml", []stepCoverage{
		{label: "handler_on.failure", reached: true, asserted: true},
		{label: "handler_on.failure", handler: true},
	})

	// then the handler is still reported
	out := gaps.gaps()
	require.Len(t, out, 1)
	assert.Equal(t, []string{"handler_on.failure"}, out[0].NotReached)
	assert.Empty(t, out[0].Unasserted)
}
