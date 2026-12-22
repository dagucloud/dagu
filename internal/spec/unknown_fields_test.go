// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadErrors returns the messages of the errors of loading a file with
// yaml, which must not load.
func loadErrors(t *testing.T, yaml string) []string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dag.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	_, err := Load(context.Background(), path, SkipSchemaValidation())
	require.Error(t, err)
	list, ok := errors.AsType[ir.ErrorList](err)
	require.True(t, ok, err.Error())
	return list.ToStringList()
}

// Each unknown key is one error that names where it is, suggests the key
// it may mean, and carries no value or decoder detail. A renamed or removed
// key names its replacement instead of a suggestion.
func TestUnknownFieldErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		yaml string
		want []string
	}{
		{
			name: "StepByID",
			yaml: "steps:\n  - id: backup\n    run: ./backup.sh\n    depnds: [x]\n",
			want: []string{`Step "backup": unknown field "depnds". Did you mean "depends"?`},
		},
		{
			name: "StepByPosition",
			yaml: "steps:\n  - run: echo a\n  - run: echo b\n    timeout_secs: 5\n",
			want: []string{`Step "2": unknown field "timeout_secs". Did you mean "timeout_sec"?`},
		},
		{
			name: "NestedField",
			yaml: "steps:\n  - id: backup\n    run: ./backup.sh\n    retry_policy:\n      limt: 3\n",
			want: []string{`Step "backup" retry_policy: unknown field "limt". Did you mean "limit"?`},
		},
		{
			name: "SeveralKeys",
			yaml: "steps:\n  - name: fetch\n    run: echo a\n    depnds: [x]\n    zzzz: 1\n",
			want: []string{
				`Step "fetch": unknown field "depnds". Did you mean "depends"?`,
				`Step "fetch": unknown field "zzzz".`,
			},
		},
		{
			name: "Handler",
			yaml: "steps:\n  - run: echo a\nhandler_on:\n  failure:\n    run: echo b\n    depnds: [x]\n",
			want: []string{`handler_on.failure: unknown field "depnds". Did you mean "depends"?`},
		},
		{
			name: "TopLevel",
			yaml: "schedul: \"0 1 * * *\"\nsteps:\n  - run: echo a\n",
			want: []string{`DAG: unknown field "schedul". Did you mean "schedule"?`},
		},
		{
			name: "LegacyKey",
			yaml: "steps:\n  - name: a\n    run: echo a\n    workingDir: /tmp\n",
			want: []string{`Step "a": unknown field "workingDir". Did you mean "working_dir"?`},
		},
		{
			name: "RemovedKey",
			yaml: "steps:\n  - name: a\n    run: echo a\n    dir: /tmp\n",
			want: []string{`Step "a": unknown field "dir". It is no longer supported; use "working_dir".`},
		},
		{
			// Spec 103 removed the key: the action decides whether a step is
			// an agent step.
			name: "UntrustedKey",
			yaml: "steps:\n  - name: a\n    run: echo a\n    untrusted: true\n",
			want: []string{`Step "a": unknown field "untrusted".`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, loadErrors(t, tc.yaml))
		})
	}
}

// An error about a step says which step has it, one about a mistyped name
// suggests the close name, and no error of a with prints its values.
func TestMistypedNameErrors(t *testing.T) {
	t.Parallel()

	const greet = "actions:\n  greet:\n    input_schema: {type: object, additionalProperties: false, properties: {name: {type: string}}}\n" +
		"    template: {run: echo hi}\n"
	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "Action",
			yaml: "steps:\n  - run: echo a\n  - action: harnes.run\n",
			want: `Step "2": unknown action "harnes.run". Did you mean "harness.run"?`,
		},
		{
			name: "ActionNotClose",
			yaml: "steps:\n  - id: a\n    action: node-script\n",
			want: `Step "a": unknown action "node-script"`,
		},
		{
			name: "RedisAction",
			yaml: "steps:\n  - id: a\n    action: reids.get\n",
			want: `Step "a": unknown action "reids.get". Did you mean "redis.get"?`,
		},
		{
			name: "ActionAsType",
			yaml: "steps:\n  - id: a\n    type: http.request\n",
			want: `Step "a": unknown type "http.request". Use action: http.request`,
		},
		{
			name: "RedisActionAsType",
			yaml: "steps:\n  - id: a\n    type: redis.get\n",
			want: `Step "a": unknown type "redis.get". Use action: redis.get`,
		},
		{
			name: "CustomAction",
			yaml: greet + "steps:\n  - id: a\n    action: great\n",
			want: `Step "a": unknown action "great". Did you mean "greet"?`,
		},
		{
			name: "HandlerAction",
			yaml: "steps:\n  - run: echo a\nhandler_on:\n  failure:\n    action: http.reqest\n",
			want: `handler_on.failure: unknown action "http.reqest". Did you mean "http.request"?`,
		},
		{
			name: "ForeachAction",
			yaml: "steps:\n  - id: each\n    foreach:\n      items: [1]\n      steps:\n        - action: http.reqest\n",
			want: `Step "each" foreach: Step "1": unknown action "http.reqest". Did you mean "http.request"?`,
		},
		{
			name: "HarnessProvider",
			yaml: "steps:\n  - id: a\n    action: harness.run\n    with: {prompt: hi, provider: cluade}\n",
			want: `Step "a" with: unknown provider "cluade". Did you mean "claude"?`,
		},
		{
			name: "HarnessFallbackProvider",
			yaml: "harnesses:\n  my_agent: {binary: my-agent}\nsteps:\n  - id: a\n    action: harness.run\n" +
				"    with: {prompt: hi, provider: claude, fallback: [{provider: my_agnet}]}\n",
			want: `Step "a" with.fallback[0]: unknown provider "my_agnet". Did you mean "my_agent"?`,
		},
		{
			name: "HarnessDefaultProvider",
			yaml: "harness: {provider: cluade}\nsteps:\n  - run: echo a\n",
			want: `field 'harness': unknown provider "cluade". Did you mean "claude"?`,
		},
		{
			name: "RequiredWithKey",
			yaml: "steps:\n  - id: a\n    action: harness.run\n    with: {promt: s3cr3t, provider: claude}\n",
			want: `Step "a" with: unknown field "promt". Did you mean "prompt"?`,
		},
		{
			name: "MissingWithKey",
			yaml: "steps:\n  - id: a\n    action: http.request\n    with: {url: s3cr3t}\n",
			want: `Step "a": field 'with': with.method is required`,
		},
		{
			name: "HandlerMissingWithKey",
			yaml: "steps:\n  - run: echo a\nhandler_on:\n  failure:\n    action: http.request\n    with: {url: s3cr3t}\n",
			want: `handler_on.failure: field 'with': with.method is required`,
		},
		{
			name: "ForeachMissingWithKey",
			yaml: "steps:\n  - id: each\n    foreach:\n      items: [1]\n      steps:\n        - run: echo a\n        - action: http.request\n          with: {url: s3cr3t}\n",
			want: `Step "each" foreach: Step "2": field 'with': with.method is required`,
		},
		{
			name: "ParallelWithoutDAG",
			yaml: "steps:\n  - id: a\n    run: echo a\n    parallel: {items: [{TOKEN: s3cr3t}]}\n",
			want: `Step "a": field 'parallel': parallel currently requires action: dag.run or dag.enqueue`,
		},
		{
			name: "UnsupportedWithKey",
			yaml: "steps:\n  - id: a\n    action: dag.run\n    with: {dag: child, parms: {token: s3cr3t}}\n",
			want: `Step "a": dag.run does not support with.parms. Did you mean "params"?`,
		},
		{
			name: "SchemaWithKey",
			yaml: "steps:\n  - id: a\n    action: js.run\n    with: {script: return 1, inputs: s3cr3t}\n",
			want: `Step "a" with: invalid js config: validating root: unexpected additional properties ["inputs"]; did you mean "input" instead of "inputs"?`,
		},
		{
			name: "CustomActionInput",
			yaml: greet + "steps:\n  - id: a\n    action: greet\n    with: {nme: s3cr3t}\n",
			want: `Step "a" with: invalid "greet" input: validating root: unexpected additional properties ["nme"]. Did you mean "name"?`,
		},
		{
			// An open schema accepts the key close to "name", so the error is
			// only about count.
			name: "CustomActionOpenInput",
			yaml: "actions:\n  greet:\n    input_schema: {type: object, additionalProperties: true, properties: {name: {type: string}, count: {type: integer}}}\n" +
				"    template: {run: echo hi}\nsteps:\n  - id: a\n    action: greet\n    with: {names: x, count: abc}\n",
			want: `Step "a" with: invalid "greet" input: validating root: validating /properties/count: type: abc has type "string", want "integer"`,
		},
		{
			name: "Foreach",
			yaml: "steps:\n  - id: a\n    foreach: {itmes: [s3cr3t], steps: [{run: echo a}]}\n",
			want: `Step "a" foreach: unknown field "itmes". Did you mean "items"?`,
		},
		{
			name: "Parallel",
			yaml: "steps:\n  - id: a\n    action: dag.run\n    with: {dag: child}\n    parallel: {itms: [s3cr3t]}\n",
			want: `Step "a" parallel: unknown field "itms". Did you mean "items"?`,
		},
		{
			name: "Depends",
			yaml: "steps:\n  - id: build\n    run: echo a\n  - id: b\n    run: echo b\n    depends: [biuld]\n",
			want: `field 'depends': step b depends on non-existent step biuld. Did you mean "build"?`,
		},
		{
			name: "DependsByID",
			yaml: "steps:\n  - id: build\n    name: Build the app\n    run: echo a\n  - id: b\n    run: echo b\n    depends: [biuld]\n",
			want: `field 'depends': step b depends on non-existent step biuld. Did you mean "build"?`,
		},
		{
			// The step itself is close, but it cannot depend on itself.
			name: "DependsNotItself",
			yaml: "steps:\n  - id: a\n    run: echo a\n  - id: build\n    run: echo b\n    depends: [biuld]\n",
			want: `field 'depends': step build depends on non-existent step biuld (value: biuld)`,
		},
		{
			// A step that depends on this one is close, but it would close a
			// cycle.
			name: "DependsNotDownstream",
			yaml: "steps:\n  - id: a\n    run: echo a\n    depends: [biuld]\n  - id: b\n    run: echo b\n    depends: [a]\n" +
				"  - id: build\n    run: echo c\n    depends: [b]\n",
			want: `field 'depends': step a depends on non-existent step biuld (value: biuld)`,
		},
		{
			name: "ForeachDepends",
			yaml: "steps:\n  - id: each\n    foreach:\n      items: [1]\n      steps:\n        - id: build\n          run: echo a\n" +
				"        - id: b\n          run: echo b\n          depends: [biuld]\n",
			want: `field 'foreach.steps.depends': foreach step each body step b depends on non-existent body step biuld. Did you mean "build"?`,
		},
		{
			name: "ApprovalRewindTo",
			yaml: "steps:\n  - id: build\n    run: echo a\n  - id: b\n    run: echo b\n    depends: [build]\n    approval: {rewind_to: biuld}\n",
			want: `field 'approval.rewind_to': step b approval.rewind_to references non-existent step biuld. Did you mean "build"?`,
		},
		{
			// A step that is not upstream is close, but it is no valid target.
			name: "ApprovalRewindToNotUpstream",
			yaml: "steps:\n  - id: build\n    run: echo a\n  - id: b\n    run: echo b\n    approval: {rewind_to: biuld}\n",
			want: `field 'approval.rewind_to': step b approval.rewind_to references non-existent step biuld (value: biuld)`,
		},
		{
			name: "PushBackRewindTo",
			yaml: "steps:\n  - id: build\n    run: echo a\n  - id: b\n    depends: [build]\n    action: human.task\n" +
				"    with: {prompt: Review, push_back: {rewind_to: biuld}}\n",
			want: `field 'with.push_back.rewind_to': step b with.push_back.rewind_to references non-existent step biuld. Did you mean "build"?`,
		},
		{
			name: "RouterTarget",
			yaml: "steps:\n  - id: route\n    action: router.route\n    with: {value: x, routes: {a: [biuld]}}\n  - id: build\n    run: echo a\n",
			want: `field 'steps': field 'routes': router "route" references non-existent step "biuld". Did you mean "build"?`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, []string{tc.want}, loadErrors(t, "type: graph\n"+tc.yaml))
		})
	}
}

// A suggestion is the closest known key within two edits and a third of
// the length of the key, the first in lexicographic order on a tie.
func TestClosestKey(t *testing.T) {
	t.Parallel()

	known := []string{"depends", "deps", "description", "dir_name"}
	assert.Equal(t, "depends", closestKey("depnds", known))
	assert.Equal(t, "depends", closestKey("dpeends", known), "an adjacent transposition is one edit")
	assert.Equal(t, "deps", closestKey("dep", known), "one edit is a third of three letters")
	assert.Empty(t, closestKey("de", known), "two edits are more than a third of two letters")
	assert.Empty(t, closestKey("zzzzzz", known))
	long := strings.Repeat("a", maxSuggestLen)
	assert.Equal(t, long+"b", closestKey(long, []string{long + "b"}))
	assert.Empty(t, closestKey(long+"b", []string{long}), "a longer name gets no suggestion")
	assert.Equal(t, "ab", closestKey("abc", []string{"ac", "ab"}), "a tie goes to the first key in order")
}
