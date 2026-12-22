// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepeatPolicyWithoutMode(t *testing.T) {
	t.Parallel()

	const warning = "repeat_policy has no repeat, condition, or exit_code"

	for _, tc := range []struct {
		name string
		base string
		yaml string
		want []string // the paths of the steps with the warning
	}{
		{"IntervalAndLimit", "", `steps: [{id: a, run: echo hi, repeat_policy: {interval_sec: 1, limit: 3}}]`, []string{"steps.a"}},
		{"Default", "", `{defaults: {repeat_policy: {limit: 3}}, steps: [{id: a, run: echo hi}]}`, []string{"steps.a"}},
		{"Handler", "", `{handler_on: {exit: {run: echo hi, repeat_policy: {limit: 3}}}, steps: [{id: a, run: echo hi}]}`, []string{"handler_on.exit"}},
		{"ForeachBody", "", `steps: [{id: a, foreach: {items: [x], steps: [{id: b, run: echo hi, repeat_policy: {limit: 3}}]}}]`, []string{"steps.a.foreach.steps.b"}},
		{"RepeatFalse", "", `steps: [{id: a, run: echo hi, repeat_policy: {repeat: false, limit: 3}}]`, nil},
		{"EmptyClearsDefault", "", `{defaults: {repeat_policy: {limit: 3}}, steps: [{id: a, run: echo hi, repeat_policy: {}}]}`, nil},
		{"Repeat", "", `steps: [{id: a, run: echo hi, repeat_policy: {repeat: while, limit: 3}}]`, nil},
		{"Condition", "", `steps: [{id: a, run: echo hi, repeat_policy: {condition: "true", limit: 3}}]`, nil},
		{"ExitCode", "", `steps: [{id: a, run: echo hi, repeat_policy: {exit_code: [1], limit: 3}}]`, nil},
		{"BaseHandler", `handler_on: {exit: {run: echo hi, repeat_policy: {limit: 3}}}`, `steps: [{id: a, run: echo hi}]`, []string{"handler_on.exit"}},
		{"BaseHandlerOverridden", `handler_on: {exit: {run: echo hi, repeat_policy: {limit: 3}}}`,
			`{handler_on: {exit: {run: echo hi, repeat_policy: {repeat: while, limit: 3}}}, steps: [{id: a, run: echo hi}]}`, nil},
		{"BaseHandlerTurnedOff", `handler_on: {exit: {run: echo hi, repeat_policy: {limit: 3}}}`,
			`{handler_on: {exit: {run: echo hi, repeat_policy: {repeat: false}}}, steps: [{id: a, run: echo hi}]}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(t.Context(), []byte(tc.yaml), spec.WithBaseConfigContent([]byte(tc.base)))
			require.NoError(t, err)
			require.Len(t, dag.BuildWarnings, len(tc.want))
			for i, path := range tc.want {
				assert.Contains(t, dag.BuildWarnings[i], `step "`+path+`": `+warning)
			}
		})
	}
}

// A step with no setting but its command or query always loads. The warning
// says that it cannot run, unless something else gives it a target.
func TestMissingExecutorConfig(t *testing.T) {
	t.Parallel()

	const (
		dockerStep  = `{action: docker.run, with: {command: echo hi}}`
		dockerSteps = `steps: [{id: a, action: docker.run, with: {command: echo hi}}]`

		noDSN    = `with has no dsn`
		noTarget = `with has no image or container_name, and neither the step nor the DAG has a container`
	)

	for _, tc := range []struct {
		name string
		base string
		yaml string
		want string
	}{
		{"Postgres", "", `steps: [{id: a, action: postgres.query, with: {query: select 1}}]`, `step "steps.a": ` + noDSN},
		{"SQLite", "", `steps: [{id: a, action: sqlite.query, with: {query: select 1}}]`, `step "steps.a": ` + noDSN},
		{"PostgresReference", "", `steps: [{action: postgres.query, with: {query: select 1, dsn: "${DSN}"}}]`, ""},
		{"Docker", "", dockerSteps, `step "steps.a": ` + noTarget},
		{"Container", "", `steps: [{id: a, action: container.run, with: {command: echo hi}}]`, `step "steps.a": ` + noTarget},
		{"DockerHandler", "", `{handler_on: {exit: ` + dockerStep + `}, steps: [{run: echo hi}]}`, `step "handler_on.exit": ` + noTarget},
		{"DockerReference", "", `steps: [{action: docker.run, with: {image: "${IMAGE}"}}]`, ""},
		{"DockerContainerName", "", `steps: [{action: docker.run, with: {container_name: app, command: echo hi}}]`, ""},
		{"DAGContainer", "", `{container: {image: alpine}, ` + dockerSteps + `}`, ""},
		{"DAGContainerExec", "", `{container: {exec: app}, ` + dockerSteps + `}`, ""},
		{"BaseContainer", `container: {image: alpine}`, dockerSteps, ""},
		{"StepContainer", "", `steps: [{container: {image: alpine}, action: docker.run, with: {command: echo hi}}]`, ""},
		{"BaseHandlerInDAGContainer", `handler_on: {exit: ` + dockerStep + `}`, `{container: {image: alpine}, steps: [{run: echo hi}]}`, ""},
		{"BaseHandlerWithoutContainer", `handler_on: {exit: ` + dockerStep + `}`, `steps: [{run: echo hi}]`, `step "handler_on.exit": ` + noTarget},
		{"BaseHandlerConfig", `handler_on: {exit: {action: postgres.query, with: {query: select 1, dsn: "${DSN}"}}}`,
			`{handler_on: {exit: {action: postgres.query, with: {query: select 2}}}, steps: [{run: echo hi}]}`, ""},
		// A local sub-DAG runs without the handlers of the base config.
		{"BaseHandlerOfLocalDAG", `handler_on: {exit: ` + dockerStep + `}`,
			"container: {image: alpine}\nsteps: [{action: dag.run, with: {dag: child}}]\n---\nname: child\nsteps: [{run: echo hi}]\n", ""},
		{"OwnHandlerOfLocalDAG", "",
			"steps: [{action: dag.run, with: {dag: child}}]\n---\nname: child\nhandler_on: {exit: " + dockerStep + "}\nsteps: [{run: echo hi}]\n",
			`DAG "child": step "handler_on.exit": ` + noTarget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			baseFile := filepath.Join(t.TempDir(), "base.yaml")
			require.NoError(t, os.WriteFile(baseFile, []byte(tc.base), 0o600))
			dag, err := spec.LoadYAML(t.Context(), []byte(tc.yaml), spec.WithBaseConfig(baseFile))
			require.NoError(t, err)
			if tc.want == "" {
				require.Empty(t, dag.BuildWarnings)
				return
			}
			require.Len(t, dag.BuildWarnings, 1)
			assert.Contains(t, dag.BuildWarnings[0], tc.want+", so the step fails when it runs")

			// A load that is not given the base config cannot tell.
			dag, err = spec.LoadYAML(t.Context(), []byte(tc.yaml))
			require.NoError(t, err)
			assert.Empty(t, dag.BuildWarnings)
		})
	}
}
