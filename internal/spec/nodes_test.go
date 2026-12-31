// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

func TestNodesField(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
		want ir.NodeTargets
	}{
		{
			name: "Names",
			yaml: "steps:\n  - run: whoami\n    nodes: {names: [web01, WEB02], max_concurrent: 2, keep_going: true}\n",
			want: ir.NodeTargets{Names: []string{"web01", "WEB02"}, MaxConcurrent: 2, KeepGoing: true},
		},
		{
			name: "String",
			yaml: "steps:\n  - run: \"true\"\n    nodes: web,env=prod\n",
			want: ir.NodeTargets{Selector: "web,env=prod", MaxConcurrent: 1},
		},
		{
			name: "List",
			yaml: "steps:\n  - run: \"true\"\n    nodes: [web, \"!canary\"]\n",
			want: ir.NodeTargets{Selector: "web,!canary", MaxConcurrent: 1},
		},
		{
			name: "Object",
			yaml: "steps:\n  - run: \"true\"\n    nodes:\n      labels: web\n      max_concurrent: 5\n      keep_going: true\n",
			want: ir.NodeTargets{Selector: "web", MaxConcurrent: 5, KeepGoing: true},
		},
		{
			// A reference resolves when the step starts, so validation
			// leaves it alone.
			name: "Reference",
			yaml: "params:\n  - name: env\n    default: prod\nsteps:\n  - run: \"true\"\n    nodes: web,env=${params.env}\n",
			want: ir.NodeTargets{Selector: "web,env=${params.env}", MaxConcurrent: 1},
		},
		{
			name: "DagRun",
			yaml: "steps:\n  - action: dag.run\n    with: {dag: deploy-one}\n    nodes: web\n---\nname: deploy-one\nnode: required\nsteps:\n  - run: \"true\"\n",
			want: ir.NodeTargets{Selector: "web", MaxConcurrent: 1},
		},
		{
			name: "SSHRun",
			yaml: "steps:\n  - action: ssh.run\n    with: {command: \"true\"}\n    nodes: web\n",
			want: ir.NodeTargets{Selector: "web", MaxConcurrent: 1},
		},
		{
			name: "SFTPDownloadPerNode",
			yaml: "steps:\n  - action: sftp.download\n    with: {source: /var/log/app.log, destination: \"logs/${node.name}.log\"}\n    nodes: web\n",
			want: ir.NodeTargets{Selector: "web", MaxConcurrent: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			require.NotNil(t, dag.Steps[0].Nodes)
			assert.Equal(t, tt.want, *dag.Steps[0].Nodes)
		})
	}
}

func TestNodesFieldRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{"Mixed", "nodes: {names: [a], labels: web}", "either names or labels"},
		{"EmptyNames", "nodes: {names: []}", "non-empty list"},
		{"BadName", "nodes: {names: ['web*']}", "must match"},
		{"Number", "nodes: {names: [123]}", "must be a string"},
		{"Duplicate", "nodes: {names: [web01, WEB01]}", "duplicate node name"},
		{"UnknownObjectField", "nodes:\n      labels: web\n      rank_by: name\n", `unknown field "rank_by"`},
		{"MissingLabels", "nodes:\n      max_concurrent: 2\n", "nodes.labels': is required"},
		{"MaxConcurrentZero", "nodes:\n      labels: web\n      max_concurrent: 0\n", "must be an integer from 1 through 1000"},
		{"MaxConcurrentTooHigh", "nodes:\n      labels: web\n      max_concurrent: 1001\n", "must be an integer from 1 through 1000"},
		{"MaxConcurrentNotInteger", "nodes:\n      labels: web\n      max_concurrent: \"2\"\n", "must be an integer, got string"},
		{"KeepGoingNotBool", "nodes:\n      labels: web\n      keep_going: \"yes\"\n", "must be true or false"},
		{"InvalidTerm", "nodes: env==prod\n", `invalid label filter "env==prod"`},
		{"EmptySelector", "nodes: \",\"\n", "selector is empty"},
		{"NotAString", "nodes: 5\n", "must be a selector string"},
		{"EmptyListTermBesideReference", "nodes: [\"\", \"${TARGETS}\"]\n", "each selector term must be non-empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(context.Background(), []byte("steps:\n  - run: \"true\"\n    "+tt.yaml))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A step with nodes runs on each node, so a DAG-level container or ssh does
// not become its executor, and the step stays a command step.
func TestNodesStepIgnoresDAGTransport(t *testing.T) {
	t.Parallel()

	for name, transport := range map[string]string{
		"Container": "container: {image: alpine}\n",
		"SSH":       "ssh: {host: example.com, user: deploy}\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte(transport+"steps:\n  - run: whoami\n    nodes: web\n  - run: whoami\n"))
			require.NoError(t, err)
			assert.True(t, dag.Steps[0].ExecutorConfig.IsCommand())
			assert.False(t, dag.Steps[1].ExecutorConfig.IsCommand(), "a step without nodes keeps the DAG's transport")
		})
	}
}

// RFC 013 §Validation: a step with nodes must be a step that can run on each
// node.
func TestNodesStepRules(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		step    string
		wantErr string
	}{
		{"WithParallel", "action: dag.run\n    with: {dag: child}\n    parallel: [a, b]\n    nodes: web", "cannot be combined with parallel"},
		{"WithWorkerSelector", "run: \"true\"\n    worker_selector: {gpu: \"true\"}\n    nodes: web", "cannot be combined with worker_selector"},
		{"WithContainer", "run: \"true\"\n    container: {image: alpine}\n    nodes: web", "cannot be combined with container"},
		{"WithRepeatPolicy", "run: \"true\"\n    repeat_policy: {repeat: until, condition: \"true\", expected: \"true\"}\n    nodes: web", "cannot be combined with repeat_policy"},
		{"OnHTTPRequest", "action: http.request\n    with: {method: GET, url: \"https://example.com\"}\n    nodes: web", `is allowed only on dag.run and on command steps`},
		{"OnDagEnqueue", "action: dag.enqueue\n    with: {dag: child}\n    nodes: web", `is allowed only on dag.run and on command steps`},
		{"SSHRunWithHost", "action: ssh.run\n    with: {host: example.com, command: \"true\"}\n    nodes: web", "with.host': cannot be set on a step with nodes"},
		{"SFTPDownloadOneDestination", "action: sftp.download\n    with: {source: /var/log/app.log, destination: app.log}\n    nodes: web", "with.destination': must use ${node.name}"},
		{"DAGRunWithFailOnOutput", "action: dag.run\n    with: {dag: child}\n    fail_on: {output: failed}\n    nodes: web", "set fail_on.output in the child DAG"},
		{"DAGRunWithWaitFor", "action: dag.run\n    with: {dag: child}\n    wait_for: https://api.example.com\n    nodes: web", "put wait_for on the steps of the called DAG"},
		{"ShellPackages", "run: \"true\"\n    with: {shell: nix-shell, shell_packages: [jq]}\n    nodes: web", "with.shell_packages': cannot be used on a step with nodes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(context.Background(), []byte("steps:\n  - "+tt.step+"\n---\nname: child\nsteps:\n  - run: \"true\"\n"))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestNodeRequired(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte("node: required\nsteps:\n  - run: \"true\"\n"))
	require.NoError(t, err)
	assert.True(t, dag.NodeRequired)

	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{"UnknownValue", "node: optional\nsteps:\n  - run: \"true\"\n", `must be "required"`},
		{"WithSSH", "node: required\nssh: {host: example.com, user: deploy}\nsteps:\n  - run: \"true\"\n", "cannot be combined with ssh"},
		{"WithContainer", "node: required\ncontainer: {image: alpine}\nsteps:\n  - run: \"true\"\n", "cannot be combined with container"},
		{"WithWorkerSelector", "node: required\nworker_selector: {gpu: \"true\"}\nsteps:\n  - run: \"true\"\n", "cannot be combined with worker_selector"},
		{"WithWorkerSelectorLocal", "node: required\nworker_selector: local\nsteps:\n  - run: \"true\"\n", "cannot be combined with worker_selector"},
		{"WithNodesStep", "node: required\nsteps:\n  - id: fan\n    run: \"true\"\n    nodes: web\n", "steps.fan.nodes': a node: required DAG runs on one node"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A DAG with a workspace label may target nodes; it reads its namespace's
// inventory.
func TestNodesWithWorkspaceLabel(t *testing.T) {
	t.Parallel()

	for _, yaml := range []string{
		"labels: [workspace=ops]\nsteps:\n  - id: clean\n    run: \"true\"\n    nodes: web\n",
		"labels: [workspace=ops]\nnode: required\nsteps:\n  - run: \"true\"\n",
	} {
		_, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
	}
}

// Each node's child run of a command step finds the step by name among the
// DAG's steps and handlers, so such a step is one of them, by a name no other
// such step has.
func TestNodesCommandStepPlace(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{"Handler", "handler_on:\n  success:\n    run: \"true\"\n    nodes: web\nsteps:\n  - id: onSuccess\n    run: \"true\"\n", ""},
		{"DagRunInForeach", "steps:\n  - id: each\n    foreach:\n      items: [a]\n      steps:\n        - id: deploy\n          action: dag.run\n          with: {dag: child}\n          nodes: web\n---\nname: child\nnode: required\nsteps:\n  - run: \"true\"\n", ""},
		{"CommandInForeach", "steps:\n  - id: each\n    foreach:\n      items: [a]\n      steps:\n        - id: deploy\n          run: \"true\"\n          nodes: web\n", "steps.each.foreach.steps.deploy.nodes': a command step in foreach.steps cannot target nodes"},
		{"CommandInHandlerForeach", "handler_on:\n  exit:\n    foreach:\n      items: [a]\n      steps:\n        - id: deploy\n          run: \"true\"\n          nodes: web\nsteps:\n  - run: \"true\"\n", "handler_on.exit.foreach.steps.deploy.nodes': a command step in foreach.steps cannot target nodes"},
		{"HandlerNamedAsStep", "handler_on:\n  success:\n    run: \"true\"\n    nodes: web\nsteps:\n  - name: onSuccess\n    run: \"true\"\n    nodes: db\n", `handler_on.success.nodes': step "onSuccess" also runs on nodes`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(context.Background(), []byte(tc.yaml))
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
