// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagtest_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dagtest"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin"
)

// replacing is a mock with one result, which replaces any action.
var replacing = dagtest.MockFields{Results: []dagtest.ResultFields{{}}}

func TestCheckFailClosed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		dag      string
		base     string
		handling dagtest.Handling
		want     []string
	}{
		{
			// A finding names a step by its id, or by its name when it has
			// none.
			name: "UnhandledActions",
			dag:  "actions.yaml",
			want: []string{
				"step build: Step \"build\" runs a command but has no mock.",
				"step deploy: Step \"deploy\" runs ssh.run but has no mock.",
				"step notify: Step \"notify\" runs http.request but has no mock.",
				"step announce: Step \"announce\" runs mail.send but has no mock.",
				"step summarize: Step \"summarize\" runs chat.completion but has no mock.",
				"handler_on.failure: Step \"handler_on.failure\" runs mail.send but has no mock.",
			},
		},
		{
			// {} replaces an action that has side effects, and a step may be
			// named by id.
			name: "EmptyMocksAndReal",
			dag:  "actions.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{
					"build":              {},
					"deploy":             {},
					"notify":             replacing,
					"handler_on.failure": {},
				},
				Real: []string{"announce", "summarize"},
			},
		},
		{
			// A mock with only step fields keeps a real action, so it does
			// not handle one with side effects unless the step is real.
			name: "StepFieldsReplaceUnlessReal",
			dag:  "actions.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{
					"build":              {Precondition: true},
					"deploy":             {Review: true},
					"notify":             {},
					"announce":           {},
					"summarize":          {},
					"route":              {Precondition: true},
					"handler_on.failure": {},
				},
				Real: []string{"build"},
			},
		},
		{
			name: "InlineRouterIsSideEffectFree",
			dag:  "inline_router.yaml",
		},
		{
			name: "UnhandledConditions",
			dag:  "conditions.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{"poll": {}, "watch": {}},
			},
			want: []string{
				"param build_date: Param \"build_date\" is computed by a command.",
				"precondition: The DAG has a precondition that runs a command.",
				"step gate: Step \"gate\" has a precondition that runs a command.",
				"step compare: Step \"compare\" has a precondition that runs a command.",
				"step poll: Step \"poll\" repeats on a condition that runs a command.",
			},
		},
		{
			name: "ScriptedConditions",
			dag:  "conditions.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{
					"gate":    {Precondition: true},
					"compare": {Precondition: true},
					"poll": {Results: []dagtest.ResultFields{
						{Condition: true}, {Condition: true},
					}},
					"watch": {},
				},
				Precondition: true,
				Params:       []string{"build_date"},
			},
		},
		{
			name: "ConditionMissingFromOneResult",
			dag:  "conditions.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{
					"poll": {Results: []dagtest.ResultFields{
						{Condition: true}, {},
					}},
					"watch": {},
				},
				Real:         []string{"gate", "compare"},
				Precondition: true,
				Params:       []string{"build_date"},
			},
			want: []string{
				"step poll: Step \"poll\" repeats on a condition that runs a command.",
			},
		},
		{
			name: "RealRunsConditions",
			dag:  "conditions.yaml",
			handling: dagtest.Handling{
				Real:         []string{"gate", "compare", "poll", "watch"},
				Precondition: true,
				Params:       []string{"build_date"},
			},
		},
		{
			// An eval without command substitution runs no command, so it
			// evaluates as in a real run and needs nothing from the case.
			name: "EvalsWithoutSubstitution",
			dag:  "evals.yaml",
			want: []string{
				"param stamp: Param \"stamp\" is computed by a command.",
				"step weekday: Step \"weekday\" has a precondition that runs a command.",
			},
		},
		{
			name: "HandledEvals",
			dag:  "evals.yaml",
			handling: dagtest.Handling{
				Mocks:  map[string]dagtest.MockFields{"weekday": {Precondition: true}},
				Params: []string{"stamp"},
			},
		},
		{
			name: "DAGLevelEvalWithSubstitution",
			dag:  "dag_eval.yaml",
			want: []string{
				"precondition: The DAG has a precondition that runs a command.",
			},
		},
		{
			name: "UnhandledOutputFiles",
			dag:  "outputs.yaml",
			want: []string{
				"step report: Step \"report\" reads its outputs from a file but has no mock.",
				"step build: Step \"build\" runs a command but has no mock.",
				"step build: Step \"build\" reads its outputs from a file but has no mock.",
			},
		},
		{
			// Only a mock that replaces the action keeps the step from
			// reading its output file.
			name: "OutputFilesNeedReplacedAction",
			dag:  "outputs.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{
					"report": {Precondition: true},
					"build":  {},
				},
			},
			want: []string{
				"step report: Step \"report\" reads its outputs from a file but has no mock.",
			},
		},
		{
			name: "HandledOutputFiles",
			dag:  "outputs.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{"report": replacing},
				Real:  []string{"build"},
			},
		},
		{
			// Body sources follow the step's own sources and precede its wait,
			// as the fail-closed table orders them. A foreach step whose body
			// has no source is side-effect free, so its unbounded repeat is a
			// source.
			name: "UnmockedForeachBody",
			dag:  "foreach.yaml",
			want: []string{
				"step upload_all, body step check: Body step \"check\" of step \"upload_all\" has a precondition that runs a command, so step \"upload_all\" needs a mock.",
				"step upload_all, body step upload: Body step \"upload\" of step \"upload_all\" runs s3.upload, so step \"upload_all\" needs a mock.",
				"step upload_all: Step \"upload_all\" waits for values the test does not give.",
				"step poll_all: Step \"poll_all\" repeats without a limit but has no mock.",
			},
		},
		{
			name: "RealForeachBody",
			dag:  "foreach.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{
					"upload_all": {Review: true},
					"poll_all":   replacing,
				},
				Real: []string{"upload_all"},
			},
			want: []string{
				"step upload_all, body step check: Body step \"check\" of step \"upload_all\" has a precondition that runs a command, so step \"upload_all\" needs a mock.",
				"step upload_all, body step upload: Body step \"upload\" of step \"upload_all\" runs s3.upload, so step \"upload_all\" needs a mock.",
			},
		},
		{
			name: "MockedForeach",
			dag:  "foreach.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{
					"upload_all": {Review: true},
					"poll_all":   replacing,
				},
			},
		},
		{
			// {} changes nothing on a side-effect-free foreach step, so its
			// body still runs and its repeat stays unbounded.
			name: "EmptyMockOnCleanForeach",
			dag:  "foreach.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{
					"upload_all": {Review: true},
					"poll_all":   {},
				},
			},
			want: []string{
				"step poll_all: Step \"poll_all\" repeats without a limit but has no mock.",
			},
		},
		{
			// A wait that completes with no values is approved automatically,
			// so acknowledge, confirm, and announce need no review.
			name: "UnhandledWaits",
			dag:  "waits.yaml",
			want: []string{
				"step sign_off: Step \"sign_off\" waits for values the test does not give.",
				"step release: Step \"release\" runs a command but has no mock.",
				"step release: Step \"release\" waits for values the test does not give.",
			},
		},
		{
			name: "RealWaitStillNeedsReview",
			dag:  "waits.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{"sign_off": {Review: true}},
				Real:  []string{"sign_off", "release"},
			},
			want: []string{
				"step release: Step \"release\" waits for values the test does not give.",
			},
		},
		{
			name: "ReviewedWaits",
			dag:  "waits.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{
					"sign_off": {Review: true},
					"release":  {Review: true},
				},
				Real: []string{"release"},
			},
		},
		{
			// A limit that resolves at run time is a limit, so rounds_log is
			// not a continuous step (Spec 101).
			name: "UnmockedContinuousStep",
			dag:  "continuous.yaml",
			want: []string{
				"step heartbeat: Step \"heartbeat\" repeats without a limit but has no mock.",
				"step probe: Step \"probe\" runs a command but has no mock.",
			},
		},
		{
			// {} keeps the real action of a side-effect-free step, so the
			// step still repeats without end.
			name: "EmptyMockOnContinuousStep",
			dag:  "continuous.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{"heartbeat": {}, "probe": {}},
			},
			want: []string{
				"step heartbeat: Step \"heartbeat\" repeats without a limit but has no mock.",
			},
		},
		{
			name: "MockedContinuousStep",
			dag:  "continuous.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{"heartbeat": replacing, "probe": replacing},
			},
		},
		{
			// A key that starts with handler_on. always names a handler, so
			// the handler's mock does not cover a step of that name.
			name: "StepNamedAsHandler",
			dag:  "handler_name.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{"handler_on.failure": {}},
			},
			want: []string{
				"step handler_on.failure: Step \"handler_on.failure\" runs a command but has no mock.",
			},
		},
		{
			// A real step may read any secret, so each needs a value. Refs
			// follow the secrets, in lexicographic order.
			name: "SecretsWithRealStep",
			dag:  "secrets.yaml",
			handling: dagtest.Handling{
				Real:    []string{"remote"},
				Secrets: []string{"DB_PASSWORD"},
			},
			want: []string{
				"secret API_TOKEN: Secret \"API_TOKEN\" needs a test value because a step runs for real.",
				"secret ssh/deploy-key: SSH credential \"ssh/deploy-key\" needs a test value because a step runs for real.",
				"secret ssh/password: SSH credential \"ssh/password\" needs a test value because a step runs for real.",
			},
		},
		{
			name: "SecretsWithoutRealStep",
			dag:  "secrets.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{"remote": {}},
			},
		},
		{
			name: "BaseConfigHandler",
			dag:  "base_handler/dag.yaml",
			base: "base_handler/base.yaml",
			want: []string{
				"handler_on.failure: Step \"handler_on.failure\" runs mail.send but has no mock.",
			},
		},
		{
			name: "MockedBaseConfigHandler",
			dag:  "base_handler/dag.yaml",
			base: "base_handler/base.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{"handler_on.failure": {}},
			},
		},
		{
			// default_mock: {} replaces every action that has side effects,
			// of steps and handlers alike.
			name:     "DefaultMockReplacesActions",
			dag:      "actions.yaml",
			handling: dagtest.Handling{DefaultMock: &dagtest.MockFields{}},
		},
		{
			name:     "DefaultMockOnBaseConfigHandler",
			dag:      "base_handler/dag.yaml",
			base:     "base_handler/base.yaml",
			handling: dagtest.Handling{DefaultMock: &dagtest.MockFields{}},
		},
		{
			// A source that no field of the default mock handles stays
			// unhandled.
			name: "DefaultMockWithoutFields",
			dag:  "conditions.yaml",
			handling: dagtest.Handling{
				DefaultMock:  &dagtest.MockFields{},
				Precondition: true,
				Params:       []string{"build_date"},
			},
			want: []string{
				"step gate: Step \"gate\" has a precondition that runs a command.",
				"step compare: Step \"compare\" has a precondition that runs a command.",
				"step poll: Step \"poll\" repeats on a condition that runs a command.",
			},
		},
		{
			// The default mock handles no DAG-level source, and a step's own
			// mock replaces it as a whole.
			name: "DefaultMockFields",
			dag:  "conditions.yaml",
			handling: dagtest.Handling{
				Mocks: map[string]dagtest.MockFields{"gate": {}},
				DefaultMock: &dagtest.MockFields{
					Results:      []dagtest.ResultFields{{Condition: true}},
					Precondition: true,
				},
			},
			want: []string{
				"param build_date: Param \"build_date\" is computed by a command.",
				"precondition: The DAG has a precondition that runs a command.",
				"step gate: Step \"gate\" has a precondition that runs a command.",
			},
		},
		{
			// Without a result field, the default mock keeps a
			// side-effect-free action, so the step still repeats without end.
			name:     "DefaultMockKeepsContinuousStep",
			dag:      "continuous.yaml",
			handling: dagtest.Handling{DefaultMock: &dagtest.MockFields{}},
			want: []string{
				"step heartbeat: Step \"heartbeat\" repeats without a limit but has no mock.",
			},
		},
		{
			name:     "DefaultMockResultBoundsContinuousStep",
			dag:      "continuous.yaml",
			handling: dagtest.Handling{DefaultMock: &replacing},
		},
		{
			name:     "DefaultMockKeepsOutputFile",
			dag:      "outputs.yaml",
			handling: dagtest.Handling{DefaultMock: &dagtest.MockFields{}},
			want: []string{
				"step report: Step \"report\" reads its outputs from a file but has no mock.",
			},
		},
		{
			name:     "DefaultMockResultReplacesOutputFile",
			dag:      "outputs.yaml",
			handling: dagtest.Handling{DefaultMock: &replacing},
		},
		{
			// The default mock replaces a foreach step with side effects,
			// body included.
			name:     "DefaultMockReplacesForeach",
			dag:      "foreach.yaml",
			handling: dagtest.Handling{DefaultMock: &dagtest.MockFields{Review: true}},
			want: []string{
				"step poll_all: Step \"poll_all\" repeats without a limit but has no mock.",
			},
		},
		{
			// A real step takes no default mock, so its wait needs review in
			// a mock of its own.
			name: "DefaultMockSkipsRealStep",
			dag:  "waits.yaml",
			handling: dagtest.Handling{
				DefaultMock: &dagtest.MockFields{Review: true},
				Real:        []string{"release"},
			},
			want: []string{
				"step release: Step \"release\" waits for values the test does not give.",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dag := loadDAG(t, tt.dag, tt.base)
			var got []string
			for _, finding := range dagtest.CheckFailClosed(dag, tt.handling) {
				got = append(got, finding.Source+": "+finding.Message)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// loadDAG loads a DAG from testdata as LoadFile loads it, without running
// the eval of any param.
func loadDAG(t *testing.T, name, base string) *ir.DAG {
	t.Helper()

	opts := []spec.LoadOption{spec.DeferAllParamEvals()}
	if base != "" {
		opts = append(opts, spec.WithBaseConfig(filepath.Join("testdata", base)))
	}
	dag, err := spec.Load(context.Background(), filepath.Join("testdata", name), opts...)
	require.NoError(t, err)
	return dag
}
