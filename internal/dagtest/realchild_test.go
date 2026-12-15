// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagtest_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dagtest"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A real dag.run step and a real handler check the child they start; a
// child named by a reference, and one that does not resolve, make the case
// invalid. dag.enqueue starts no child.
func TestCheckRealChildren(t *testing.T) {
	t.Parallel()

	child, err := spec.LoadYAML(context.Background(), []byte(`
secrets:
  - name: TOKEN
    provider: env
    key: DAGU_DAGTEST_UNSET_TOKEN
steps:
  - id: write
    run: echo child
  - id: say
    action: log.write
    with:
      message: child
`), spec.DeferAllParamEvals())
	require.NoError(t, err)
	resolve := func(name string) (*ir.DAG, error) {
		if name == "child" {
			return child, nil
		}
		return nil, errors.New("not found")
	}
	file := loadTestFile(t, "children.test.yaml")
	c := file.Cases[0]
	require.Empty(t, c.Errors)

	assert.Equal(t, []string{
		`step call, child child, secret TOKEN: In child DAG "child", which step "call" runs for real, secret "TOKEN" needs a test value because a step runs for real; mock step "call" instead.`,
		`step call, child child, step write: In child DAG "child", which step "call" runs for real, step "write" runs a command; mock step "call" instead.`,
		`step dynamic: Step "dynamic" runs child DAG ${params.child}, which is known only during the run, so the step needs a mock.`,
		`step missing: Step "missing" runs child DAG "absent", which cannot be resolved, so the step needs a mock: not found.`,
		`handler_on.exit, child child, secret TOKEN: In child DAG "child", which step "handler_on.exit" runs for real, secret "TOKEN" needs a test value because a step runs for real; mock step "handler_on.exit" instead.`,
		`handler_on.exit, child child, step write: In child DAG "child", which step "handler_on.exit" runs for real, step "write" runs a command; mock step "handler_on.exit" instead.`,
	}, labeledFindings(dagtest.CheckRealChildren(file.DAG, c, resolve)))
}

// labeledFindings returns each finding as its source, then its message.
func labeledFindings(findings []dagtest.Finding) []string {
	out := make([]string, 0, len(findings))
	for _, f := range findings {
		out = append(out, f.Source+": "+f.Message)
	}
	return out
}

const childrenParent = `
steps:
  - id: call
    action: dag.run
    with: {dag: child}
  - id: other
    action: dag.run
    with: {dag: child}
  - id: fetch
    run: echo parent
`

const childrenChild = `
steps:
  - id: fetch
    run: curl example.test
  - id: build
    run: make
  - id: lint
    run: lint
  - id: say
    action: log.write
    with: {message: child}
`

// childCheck loads a parent DAG and the first case of its test file, and
// returns what CheckRealChildren reports with the given child DAGs.
func childCheck(t *testing.T, parent, cases string, kids map[string]string) []string {
	t.Helper()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "parent.yaml"), []byte(parent), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "parent.test.yaml"), []byte(cases), 0o600))
	file, err := dagtest.LoadFile(context.Background(), filepath.Join(dir, "parent.test.yaml"))
	require.NoError(t, err)
	c := file.Cases[0]
	require.Empty(t, c.Errors)
	resolve := func(name string) (*ir.DAG, error) {
		text, ok := kids[name]
		if !ok {
			return nil, errors.New("not found")
		}
		return spec.LoadYAML(context.Background(), []byte(text), spec.DeferAllParamEvals(), spec.WithName(name))
	}
	return labeledFindings(dagtest.CheckRealChildren(file.DAG, c, resolve))
}

// A children entry decides how the child's steps are handled: a mocked step
// and a real step pass, an automatic side-effect-free step passes, and the
// parent's own step of the same name is not the child's.
func TestCheckRealChildrenWithEntry(t *testing.T) {
	t.Parallel()

	kids := map[string]string{"child": childrenChild}
	cases := `
cases:
  - name: c
    real: [call, other]
    default_mock: {}
    mocks: {fetch: {}}
    children:
      call:
        mocks: {fetch: {stdout: x}, build: {}}
        real: [lint]
      other:
        mocks: {build: {}, lint: {}}
        real: [fetch]
    expect: {status: succeeded}
`
	assert.Empty(t, childCheck(t, childrenParent, cases, kids))

	// The parent's mock of fetch and default mock do not handle the child.
	cases = `
cases:
  - name: c
    real: [call]
    default_mock: {}
    mocks: {fetch: {}}
    children:
      call:
        mocks: {build: {}}
    expect: {status: succeeded}
`
	assert.Equal(t, []string{
		`step call, child child, step fetch: In child DAG "child", which step "call" runs for real, step "fetch" runs a command; mock it under children.call.mocks, run it for real under children.call.real, or mock step "call" instead.`,
		`step call, child child, step lint: In child DAG "child", which step "call" runs for real, step "lint" runs a command; mock it under children.call.mocks, run it for real under children.call.real, or mock step "call" instead.`,
	}, childCheck(t, childrenParent, cases, kids))
}

// Without a children entry a real child is checked as before: no mocks.
func TestCheckRealChildrenWithoutEntry(t *testing.T) {
	t.Parallel()

	cases := `
cases:
  - name: c
    real: [call]
    default_mock: {}
    expect: {status: succeeded}
`
	got := childCheck(t, childrenParent, cases, map[string]string{"child": childrenChild})
	assert.Equal(t, []string{
		`step call, child child, step fetch: In child DAG "child", which step "call" runs for real, step "fetch" runs a command; mock step "call" instead.`,
		`step call, child child, step build: In child DAG "child", which step "call" runs for real, step "build" runs a command; mock step "call" instead.`,
		`step call, child child, step lint: In child DAG "child", which step "call" runs for real, step "lint" runs a command; mock step "call" instead.`,
	}, got)
}

// Each rejection of a children entry names its key, and the case is invalid
// before anything runs.
func TestCheckRealChildrenRejects(t *testing.T) {
	t.Parallel()

	parent := `
steps:
  - id: call
    action: dag.run
    with: {dag: child}
  - id: mocked
    action: dag.run
    with: {dag: child}
  - id: queue
    action: dag.enqueue
    with: {dag: child}
  - id: fan
    action: dag.run
    parallel: [a, b]
    with: {dag: child}
  - id: dynamic
    action: dag.run
    with: {dag: "${params.child}"}
  - id: plain
    run: echo
handler_on:
  exit:
    action: dag.run
    with: {dag: child}
`
	ok := `
steps:
  - id: only
    action: log.write
    with: {message: x}
`
	tests := []struct {
		name     string
		children string
		real     string
		kids     map[string]string
		want     []string
	}{
		{
			name: "unknown key", children: "ghost: {}", real: "call",
			want: []string{`children.ghost: Field children.ghost names no step of the DAG.`},
		},
		{
			name: "handler", children: "handler_on.exit: {}", real: "call, handler_on.exit",
			want: []string{`children.handler_on.exit: Field children.handler_on.exit names a handler; only a step can call a child DAG.`},
		},
		{
			name: "mocked parent", children: "mocked: {}", real: "call",
			want: []string{`children.mocked: Field children.mocked names step "mocked", which does not run for real, so no child DAG runs; add it to real.`},
		},
		{
			name: "not dag.run", children: "queue: {}", real: "queue",
			want: []string{`children.queue: Field children.queue names step "queue", which does not run a child DAG with dag.run.`},
		},
		{
			name: "parallel", children: "fan: {}", real: "fan",
			want: []string{`children.fan: Field children.fan names step "fan", which runs a child DAG for each item or node and takes no child mocks.`},
		},
		{
			name: "dynamic name", children: "dynamic: {}", real: "dynamic",
			want: []string{"step dynamic: Field children.dynamic names step \"dynamic\", whose child DAG ${params.child} is known only during the run."},
		},
		{
			name: "unknown child step", children: "call: {mocks: {nope: {}}, real: [gone]}", real: "call", kids: map[string]string{"child": ok},
			want: []string{
				`children.call.mocks.nope: Field children.call.mocks.nope names no step or handler of the DAG.`,
				`children.call.real[0]: Field children.call.real[0] names "gone", which is no step or handler of the DAG.`,
			},
		},
		{
			name: "worker dispatch", children: "call: {}", real: "call",
			kids: map[string]string{"child": "worker_selector: {pool: gpu}\n" + ok},
			want: []string{`children.call: Field children.call names step "call", whose child DAG "child" would run on a worker, not in this process; set worker_selector: local in it.`},
		},
		{
			name: "grandchild", children: "call: {mocks: {sub: {}}}", real: "call",
			kids: map[string]string{"child": "steps:\n  - id: sub\n    action: dag.run\n    with: {dag: grand}\n"},
			want: []string{`children.call: Field children.call names step "call", whose child DAG "child" has step "sub", which runs a child DAG; a grandchild is not supported.`},
		},
		{
			name: "precondition, secret, wait", children: "call: {}", real: "call",
			kids: map[string]string{"child": `
secrets:
  - {name: TOKEN, provider: env, key: DAGU_DAGTEST_UNSET_TOKEN}
steps:
  - id: gated
    action: log.write
    with: {message: x}
    preconditions:
      - condition: test -f ready
  - id: ask
    action: log.write
    with: {message: x}
    approval:
      input: [who]
      required: [who]
`},
			want: []string{
				`step call, child child, secret TOKEN: In child DAG "child", which step "call" runs for real, secret "TOKEN" needs a test value because a step runs for real; mock step "call" instead.`,
				`step call, child child, step gated: In child DAG "child", which step "call" runs for real, step "gated" has a precondition that runs a command; mock it under children.call.mocks, run it for real under children.call.real, or mock step "call" instead.`,
				`step call, child child, step ask: In child DAG "child", which step "call" runs for real, step "ask" waits for values the test does not give; mock it under children.call.mocks, run it for real under children.call.real, or mock step "call" instead.`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kids := tt.kids
			if kids == nil {
				kids = map[string]string{"child": ok}
			}
			cases := "cases:\n  - name: c\n    real: [" + tt.real + "]\n    default_mock: {}\n    children: {" + tt.children + "}\n    expect: {status: succeeded}\n"
			assert.Equal(t, tt.want, childCheck(t, parent, cases, kids))
		})
	}
}

// BuildChildScripts resolves the keys of a children entry against the child
// alone: the parent's step of the same name is not the child's.
func TestBuildChildScripts(t *testing.T) {
	t.Parallel()

	file := loadTestFile(t, "child_mocks.test.yaml")
	cc := file.Cases[0].Children["call"]
	child, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - id: build
    run: make
  - id: deploy
    run: ship
  - id: lint
    run: lint
  - id: say
    action: log.write
    with: {message: x}
`), spec.DeferAllParamEvals())
	require.NoError(t, err)

	scripts, errs := dagtest.BuildChildScripts(child, cc)
	require.Empty(t, errs)
	assert.True(t, scripts.Steps["build"].ReplacesAction)
	assert.True(t, scripts.Steps["deploy"].ReplacesAction)
	assert.False(t, scripts.Steps["build"].Real)
	assert.Equal(t, dagtest.Script{Real: true}, scripts.Steps["lint"])
	assert.NotContains(t, scripts.Steps, "say")

	_, errs = dagtest.BuildChildScripts(&ir.DAG{}, cc)
	require.Len(t, errs, 3)
	assert.Equal(t, "Field mocks.build names no step or handler of the DAG.", errs[0].Message)
}

// A review in a child's mocks is rejected: a child's waits cannot be settled,
// and the review does not satisfy the fail-closed wait check.
func TestCheckRealChildrenRejectsReview(t *testing.T) {
	t.Parallel()

	kids := map[string]string{"child": "steps:\n  - id: gate\n    run: make\n    approval:\n      input: [who]\n      required: [who]\n"}
	cases := `
cases:
  - name: c
    real: [call]
    children:
      call:
        mocks:
          gate: {review: {decision: approve, values: {who: me}}}
    expect: {status: succeeded}
`
	got := childCheck(t, "steps:\n  - id: call\n    action: dag.run\n    with: {dag: child}\n", cases, kids)
	require.NotEmpty(t, got)
	assert.Contains(t, got[0], "children.call.mocks.gate.review: Field children.call.mocks.gate.review is not supported in a child DAG")
	assert.Contains(t, strings.Join(got, "\n"), `step "gate" waits for values the test does not give`)
}
