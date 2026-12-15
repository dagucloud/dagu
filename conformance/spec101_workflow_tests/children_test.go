// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec101_workflow_tests_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// childProject writes kids/wf.yaml and kids/wf.test.yaml into a new project.
// SENTINEL in either file is replaced by a shell-quoted absolute path that no
// case may create: a command that touches it ran for real. SENTINEL.real is
// the same path with a .real suffix.
func childProject(t *testing.T, dag, cases string) (*harness.Runner, string) {
	t.Helper()

	dagu := harness.NewRunner(t)
	sentinel := filepath.Join(t.TempDir(), "ran")
	quote := func(path string) string {
		return "'" + strings.ReplaceAll(filepath.ToSlash(path), "'", `'\''`) + "'"
	}
	fill := strings.NewReplacer("SENTINEL.real", quote(sentinel+".real"), "SENTINEL", quote(sentinel))
	dagu.WriteFile("kids/wf.yaml", fill.Replace(dag))
	dagu.WriteFile("kids/wf.test.yaml", fill.Replace("cases:\n"+cases))
	return dagu, sentinel
}

const callStep = `
steps:
  - id: call
    action: dag.run
    with:
      dag: child
`

const publishDAG = callStep + `---
name: child
steps:
  - id: build
    run: touch SENTINEL
    outputs:
      - name: summary
  - id: publish
    depends: build
    action: outputs.write
    with:
      values:
        summary: ${steps.build.outputs.summary}
`

// A real child runs with its own mocks: a mocked command step does not run,
// its output reaches the parent through outputs.write, a failing mock fails
// the parent step, and a case that expects the wrong outcome fails.
func TestChildStepMocks(t *testing.T) {
	t.Parallel()

	dagu, sentinel := childProject(t, publishDAG, `
  - name: published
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
  - name: failed build
    real: [call]
    children:
      call:
        mocks:
          build: {exit_code: 1}
    expect:
      status: failed
      steps:
        call: failed
  - name: success expected after failed build
    real: [call]
    children:
      call:
        mocks:
          build: {exit_code: 1}
    expect:
      status: succeeded
`)
	result := dagu.Run("test", "kids/wf.test.yaml")
	result.ExpectExitCode(1)
	expectLines(t, result.Stdout(),
		"PASS   kids/wf.test.yaml: published  ",
		"PASS   kids/wf.test.yaml: failed build  ",
		"FAIL   kids/wf.test.yaml: success expected after failed build  ",
		"expected status succeeded, got failed",
		"\nCases: 2 passed, 1 failed\n",
	)
	require.NoFileExists(t, sentinel)
}

const scopesDAG = `
steps:
  - id: build
    action: dag.run
    with:
      dag: child
    retry_policy:
      limit: 1
      interval_sec: 0
  - id: other
    action: dag.run
    with:
      dag: child
---
name: child
steps:
  - id: build
    run: touch SENTINEL
`

// A retry of the parent step continues the child's result sequence, two
// parent steps that call one child DAG keep independent mocks, and a parent
// step named like a child step takes none of the child's mocks.
func TestChildMockScopes(t *testing.T) {
	t.Parallel()

	dagu, sentinel := childProject(t, scopesDAG, `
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
  - name: independent state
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
	result := dagu.Run("test", "kids/wf.test.yaml")
	result.ExpectExitCode(0)
	expectLines(t, result.Stdout(), "\nCases: 2 passed\n")
	require.NoFileExists(t, sentinel)
}

const mixedDAG = callStep + `---
name: child
steps:
  - id: quiet
    action: noop
  - id: build
    depends: quiet
    run: touch SENTINEL
  - id: marker
    depends: quiet
    run: touch SENTINEL.real
`

// A step in the child's real runs for real, a side-effect-free child step
// needs no mock, and a case without a children entry keeps the old rules.
func TestChildRealAndUnchanged(t *testing.T) {
	t.Parallel()

	dagu, sentinel := childProject(t, mixedDAG, `
  - name: explicit real step
    real: [call]
    children:
      call:
        mocks:
          build: {}
        real: [marker]
    expect:
      status: succeeded
      steps:
        call: succeeded
  - name: whole child mocked
    mocks:
      call: {}
    expect:
      status: succeeded
  - name: real child without children is invalid
    real: [call]
    expect:
      status: succeeded
`)
	result := dagu.Run("test", "kids/wf.test.yaml")
	result.ExpectExitCode(2)
	expectLines(t, result.Stdout(),
		"PASS   kids/wf.test.yaml: explicit real step  ",
		"PASS   kids/wf.test.yaml: whole child mocked  ",
		"ERROR  kids/wf.test.yaml: real child without children is invalid\n",
		"\nCases: 2 passed, 1 error\n",
	)
	require.NoFileExists(t, sentinel)
	require.FileExists(t, sentinel+".real")
}

// A real child without a children entry runs as before.
func TestChildWithoutEntry(t *testing.T) {
	t.Parallel()

	dagu, _ := childProject(t, callStep+"---\nname: child\nsteps:\n  - id: ok\n    action: noop\n", `
  - name: plain
    real: [call]
    expect:
      status: succeeded
`)
	dagu.Run("test", "kids/wf.test.yaml").ExpectExitCode(0)
}

// The retry interval of a mocked child step is not waited for.
func TestChildRetryIntervalSkipped(t *testing.T) {
	t.Parallel()

	dagu, sentinel := childProject(t, callStep+`---
name: child
steps:
  - id: flaky
    run: touch SENTINEL
    retry_policy:
      limit: 2
      interval_sec: 30
`, `
  - name: flaky then passes
    real: [call]
    children:
      call:
        mocks:
          flaky:
            results:
              - exit_code: 1
              - exit_code: 1
              - exit_code: 0
    expect:
      status: succeeded
`)
	start := time.Now()
	result := dagu.Run("test", "--timeout", "20s", "kids/wf.test.yaml")
	result.ExpectExitCode(0)
	require.Less(t, time.Since(start), 20*time.Second)
	require.NoFileExists(t, sentinel)
}

// Each children entry that cannot run the child safely makes the case
// invalid before anything runs, names the key or step, and runs no command.
func TestChildRejections(t *testing.T) {
	t.Parallel()

	const caseHead = "  - name: rejected\n    real: [call]\n"
	const emptyEntry = caseHead + "    children:\n      call: {}\n    expect: {status: succeeded}\n"
	childWith := func(header, steps string) string {
		return callStep + "---\nname: child\n" + header + "steps:\n" + steps
	}
	const build = "  - id: build\n    run: touch SENTINEL\n"
	buildMocked := caseHead + "    children:\n      call:\n        mocks:\n          build: {}\n    expect: {status: succeeded}\n"

	for _, tc := range []struct {
		name, dag, cases string
		message          string
	}{
		{"missing mock", childWith("", build), emptyEntry,
			`step "build" runs a command; mock it under children.call.mocks`},
		{"default mock is not inherited", childWith("", build),
			"  - name: rejected\n    real: [call]\n    default_mock: {}\n    children:\n      call: {}\n    expect: {status: succeeded}\n",
			`step "build" runs a command; mock it under children.call.mocks`},
		{"unknown parent key", childWith("", build),
			caseHead + "    children:\n      nope:\n        mocks:\n          build: {}\n    expect: {status: succeeded}\n",
			"children.nope names no step"},
		{"unknown child step", childWith("", build),
			caseHead + "    children:\n      call:\n        mocks:\n          ghost: {}\n          build: {}\n    expect: {status: succeeded}\n",
			"ghost"},
		{"mocked parent step", childWith("", build),
			"  - name: rejected\n    mocks:\n      call: {}\n    children:\n      call:\n        mocks:\n          build: {}\n    expect: {status: succeeded}\n",
			"children.call names step \"call\", which does not run for real"},
		{"not a dag.run step", "steps:\n  - id: call\n    run: touch SENTINEL\n",
			caseHead + "    children:\n      call: {}\n    expect: {status: succeeded}\n",
			"children.call names step \"call\", which does not run a child DAG with dag.run"},
		{"parallel parent", `
steps:
  - id: call
    action: dag.run
    parallel: [a, b]
    with:
      dag: child
---
name: child
steps:
` + build, buildMocked,
			"children.call names step \"call\", which runs a child DAG for each item or node"},
		{"dynamic child name", "steps:\n  - id: call\n    action: dag.run\n    with:\n      dag: ${CHILD}\n", emptyEntry,
			"children.call names step \"call\", whose child DAG ${CHILD} is known only during the run"},
		{"grandchild", childWith("", "  - id: deeper\n    action: dag.run\n    with:\n      dag: child\n"), emptyEntry,
			`has step "deeper", which runs a child DAG; a grandchild is not supported`},
		{"dispatched child", childWith("worker_selector:\n  gpu: \"true\"\n", build), buildMocked,
			"would run on a worker, not in this process"},
		{"command precondition", childWith("", "  - id: build\n    action: noop\n    preconditions:\n      - condition: touch SENTINEL\n"), emptyEntry,
			`step "build" has a precondition that runs a command`},
		{"secret", childWith("secrets:\n  - name: API_TOKEN\n    provider: env\n    key: DAGU_SPEC101_UNSET_CHILD_TOKEN\n", build), buildMocked,
			`secret "API_TOKEN" needs a test value`},
		{"wait", childWith("", "  - id: build\n    run: touch SENTINEL\n    approval:\n      input: [who]\n      required: [who]\n"), buildMocked,
			`step "build" waits for values the test does not give`},
		{"review in child mock", childWith("", "  - id: build\n    run: touch SENTINEL\n    approval:\n      input: [who]\n      required: [who]\n"),
			caseHead + "    children:\n      call:\n        mocks:\n          build: {review: {decision: approve, values: {who: me}}}\n    expect: {status: succeeded}\n",
			"children.call.mocks.build.review is not supported in a child DAG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dagu, sentinel := childProject(t, tc.dag, tc.cases)
			result := dagu.Run("test", "kids/wf.test.yaml")
			result.ExpectExitCode(2)
			require.Contains(t, result.Stdout(), "ERROR  kids/wf.test.yaml: rejected\n")
			require.Contains(t, result.Stdout(), tc.message)
			require.NoFileExists(t, sentinel)
		})
	}
}

// The test file decoder knows the children fields: a misspelled one is
// rejected, and the file runs no case.
func TestChildFieldsDecoded(t *testing.T) {
	t.Parallel()

	dagu, sentinel := childProject(t, publishDAG, `
  - name: typo
    real: [call]
    children:
      call:
        mock:
          build: {}
    expect: {status: succeeded}
`)
	result := dagu.Run("test", "kids/wf.test.yaml")
	result.ExpectExitCode(2)
	require.Contains(t, result.Stdout()+result.Stderr(), "mock")
	_, err := os.Stat(sentinel)
	require.True(t, os.IsNotExist(err))
}
