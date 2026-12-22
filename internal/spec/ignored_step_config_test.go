// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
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

// A step with no setting but its command or query loads only when it can run
// without one.
func TestMissingExecutorConfig(t *testing.T) {
	t.Parallel()

	const (
		dockerStep  = `{action: docker.run, with: {command: echo hi}}`
		dockerSteps = `steps: [` + dockerStep + `]`
	)

	for _, tc := range []struct {
		name    string
		base    string
		yaml    string
		wantErr string
	}{
		{"Postgres", "", `steps: [{action: postgres.query, with: {query: select 1}}]`, `["dsn"]`},
		{"SQLite", "", `steps: [{action: sqlite.query, with: {query: select 1}}]`, `["dsn"]`},
		{"PostgresReference", "", `steps: [{action: postgres.query, with: {query: select 1, dsn: "${DSN}"}}]`, ""},
		{"Docker", "", dockerSteps, `["image"]`},
		{"Container", "", `steps: [{action: container.run, with: {command: echo hi}}]`, `["image"]`},
		{"DockerHandler", "", `{handler_on: {exit: ` + dockerStep + `}, steps: [{run: echo hi}]}`, `["image"]`},
		{"DockerReference", "", `steps: [{action: docker.run, with: {image: "${IMAGE}"}}]`, ""},
		{"DockerContainerName", "", `steps: [{action: docker.run, with: {container_name: app, command: echo hi}}]`, ""},
		{"DAGContainer", "", `{container: {image: alpine}, ` + dockerSteps + `}`, ""},
		{"DAGContainerExec", "", `{container: {exec: app}, ` + dockerSteps + `}`, ""},
		{"BaseContainer", `container: {image: alpine}`, dockerSteps, ""},
		{"StepContainer", "", `steps: [{container: {image: alpine}, action: docker.run, with: {command: echo hi}}]`, ""},
		{"BaseHandlerInDAGContainer", `handler_on: {exit: ` + dockerStep + `}`, `{container: {image: alpine}, steps: [{run: echo hi}]}`, ""},
		{"BaseHandlerWithoutContainer", `handler_on: {exit: ` + dockerStep + `}`, `steps: [{run: echo hi}]`, `["image"]`},
		{"BaseHandlerConfig", `handler_on: {exit: {action: postgres.query, with: {query: select 1, dsn: "${DSN}"}}}`,
			`{handler_on: {exit: {action: postgres.query, with: {query: select 2}}}, steps: [{run: echo hi}]}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(t.Context(), []byte(tc.yaml), spec.WithBaseConfigContent([]byte(tc.base)))
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// A sub-DAG run drops the handlers of the base config, so their mistakes do
// not stop it.
func TestMissingExecutorConfigInSkippedBaseHandler(t *testing.T) {
	t.Parallel()

	_, err := spec.LoadYAML(t.Context(), []byte(`steps: [{run: echo hi}]`), spec.WithSkipBaseHandlers(),
		spec.WithBaseConfigContent([]byte(`handler_on: {exit: {action: postgres.query, with: {query: select 1}}}`)))
	require.NoError(t, err)
}
