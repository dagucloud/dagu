// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/ir"
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin/harness"
	"github.com/dagucloud/dagu/v3/internal/runtimeenv"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type DAG struct {
	t *testing.T
	*ir.DAG
}

func resolveDAGRuntimeEnv(t *testing.T, dag *ir.DAG) runtimeenv.Result {
	t.Helper()
	result, err := runtimeenv.Resolve(context.Background(), dag)
	require.NoError(t, err)
	dag.Env = result.Env
	dag.RuntimeResolved = true
	return result
}

func (th *DAG) AssertEnv(t *testing.T, key, val string) {
	th.t.Helper()

	expected := key + "=" + val
	if slices.Contains(th.Env, expected) {
		return
	}
	t.Errorf("expected env %s=%s not found", key, val)
	for i, env := range th.Env {
		// print all envs that were found for debugging
		t.Logf("env[%d]: %s", i, env)
	}
}

func (th *DAG) AssertParam(t *testing.T, params ...string) {
	th.t.Helper()

	assert.Len(t, th.Params, len(params), "expected %d params, got %d", len(params), len(th.Params))
	for i, p := range params {
		assert.Equal(t, p, th.Params[i])
	}
}

func TestStepWithFieldAndConfigAlias(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
	}{
		{
			name: "CanonicalWith",
			yaml: `
steps:
  - name: request
    action: http.request
    with:
      method: GET
      url: https://example.com
      timeout: 30
`,
		},
		{
			name: "LegacyConfig",
			yaml: `
steps:
  - name: request
    type: http
    command: GET https://example.com
    config:
      timeout: 30
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)
			assert.Equal(t, "http", dag.Steps[0].ExecutorConfig.Type)
			assert.EqualValues(t, 30, dag.Steps[0].ExecutorConfig.Config["timeout"])
		})
	}
}

func TestStepWithFieldRejectsLegacyConfigTogether(t *testing.T) {
	t.Parallel()

	_, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: request
    action: http.request
    with:
      method: GET
      url: https://example.com
      timeout: 30
    config:
      timeout: 60
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `action cannot be used together with config`)
}

func TestEnvParams(t *testing.T) {
	t.Parallel()

	// Params tests - these test complex parameter substitution and env expansion
	// which requires the full pipeline (YAML parsing + build)
	paramTests := []struct {
		name       string
		yaml       string
		opts       []spec.LoadOption
		wantParams []string
	}{
		{
			name: "ParamsWithSubstitution",
			yaml: `
params: "TEST_PARAM $1"
`,
			wantParams: []string{"1=TEST_PARAM", "2=$1"},
		},
		{
			name: "ParamsWithQuotedValues",
			yaml: `
params: x="a b c" y="d e f"
`,
			wantParams: []string{"x=a b c", "y=d e f"},
		},
		{
			name: "ParamsAsMap",
			yaml: `
params:
  - FOO: foo
  - BAR: bar
  - BAZ: "` + "`echo baz`" + `"
`,
			wantParams: []string{"FOO=foo", "BAR=bar", "BAZ=`echo baz`"},
		},
		{
			name: "ParamsAsMapOverride",
			yaml: `
params:
  - FOO: foo
  - BAR: bar
  - BAZ: "` + "`echo baz`" + `"
`,
			opts:       []spec.LoadOption{spec.WithParams("FOO=X BAZ=Y")},
			wantParams: []string{"FOO=X", "BAR=bar", "BAZ=Y"},
		},
		{
			name: "ParamsWithComplexValues",
			yaml: `
params: first P1=foo P2=${A001} P3=` + "`/bin/echo BAR`" + ` X=bar Y=${P1} Z="A B C"
env:
  - A001: TEXT
`,
			wantParams: []string{"1=first", "P1=foo", "P2=${A001}", "P3=`/bin/echo BAR`", "X=bar", "Y=${P1}", "Z=A B C"},
		},
		{
			name: "ParamsWithSubstringAndDefaults",
			yaml: `
env:
  - SOURCE_ID: HBL01_22OCT2025_0536
params:
  - BASE: ${SOURCE_ID}
  - PREFIX: ${BASE:0:5}
  - REMAINDER: ${BASE:5}
  - FALLBACK: ${MISSING_VALUE:-fallback}
`,
			wantParams: []string{"BASE=${SOURCE_ID}", "PREFIX=${BASE:0:5}", "REMAINDER=${BASE:5}", "FALLBACK=${MISSING_VALUE:-fallback}"},
		},
		{
			name: "ParamsNoEvalPreservesRaw",
			yaml: `
env:
  - SOURCE_ID: HBL01_22OCT2025_0536
params:
  - BASE: ${SOURCE_ID}
  - PREFIX: ${BASE:0:5}
`,
			opts:       []spec.LoadOption{spec.WithoutEval()},
			wantParams: []string{"BASE=${SOURCE_ID}", "PREFIX=${BASE:0:5}"},
		},
	}

	for _, tt := range paramTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml), tt.opts...)
			require.NoError(t, err)
			th := DAG{t: t, DAG: dag}
			th.AssertParam(t, tt.wantParams...)
		})
	}
}

func TestBuildChainType(t *testing.T) {
	t.Parallel()

	t.Run("Basic", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - run: echo "First"
  - run: echo "Second"
  - run: echo "Third"
  - run: echo "Fourth"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Equal(t, ir.TypeChain, th.Type)

		assert.Len(t, th.Steps, 4)
		assert.Empty(t, th.Steps[0].Depends)
		assert.Equal(t, []string{"cmd_1"}, th.Steps[1].Depends)
		assert.Equal(t, []string{"cmd_2"}, th.Steps[2].Depends)
		assert.Equal(t, []string{"cmd_3"}, th.Steps[3].Depends)
	})

	t.Run("WithExplicitDependsShouldError", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - name: setup
    run: ./setup.sh
  - name: download-a
    run: wget fileA
  - name: download-b
    run: wget fileB
  - name: process-both
    run: process.py fileA fileB
    depends:
      - download-a
      - download-b
  - name: cleanup
    run: rm -f fileA fileB
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "depends field is not allowed for DAGs with type 'chain'")
	})

	t.Run("WithEmptyDependenciesShouldError", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - name: step1
    run: echo "First"
  - name: step2
    run: echo "Second"
  - name: step3
    run: echo "Third"
    depends: []
  - name: step4
    run: echo "Fourth"
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "depends field is not allowed for DAGs with type 'chain'")
	})
}

func TestBuildValidationError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		yaml        string
		expectedErr error
		errContains string
	}{
		{
			name: "InvalidEnv",
			yaml: `
env:
  - VAR`,
			errContains: "invalid format",
		},
		{
			name: "InvalidParams",
			yaml: `
params: 123`,
			expectedErr: spec.ErrInvalidParamValue,
		},
		{
			name: "InvalidSchedule",
			yaml: `
schedule: "1"`,
			errContains: "invalid cron expression",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.Error(t, err)
			if errs, ok := err.(*ir.ErrorList); ok && len(*errs) > 0 {
				if tt.expectedErr == nil {
					require.Contains(t, err.Error(), tt.errContains)
					return
				}
				found := false
				for _, e := range *errs {
					if errors.Is(e, tt.expectedErr) {
						found = true
						break
					}
				}
				require.True(t, found, "expected error %v, got %v", tt.expectedErr, err)
			} else if tt.expectedErr != nil {
				assert.ErrorIs(t, err, tt.expectedErr)
			} else {
				require.Contains(t, err.Error(), tt.errContains)
			}
		})
	}
}

func TestBuildEnv(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if runtime.GOOS == "windows" {
		ctx = config.WithConfig(ctx, &config.Config{
			Core: config.Core{DefaultShell: "cmd"},
		})
	}

	type testCase struct {
		name     string
		yaml     string
		expected map[string]string
	}

	testCases := []testCase{
		{
			name: "ValidEnv",
			yaml: `
env:
  - FOO: "123"

steps:
  - run: "true"
`,
			expected: map[string]string{
				"FOO": "123",
			},
		},
		{
			name: "ValidEnvPreservesBacktickSubstitution",
			yaml: `
env:
  - VAR: "` + "`echo 123`" + `"

steps:
  - run: "true"
`,
			expected: map[string]string{
				"VAR": "`echo 123`",
			},
		},
		{
			name: "ValidEnvWithSubstitutionAndEnv",
			yaml: `
env:
  - BEE: "BEE"
  - BAZ: "BAZ"
  - BOO: "BOO"
  - FOO: "${BEE}:${BAZ}:${BOO}:FOO"

steps:
  - run: "true"
`,
			expected: map[string]string{
				"FOO": "BEE:BAZ:BOO:FOO",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(ctx, []byte(tc.yaml))
			require.NoError(t, err)
			th := DAG{t: t, DAG: dag}
			for key, val := range tc.expected {
				th.AssertEnv(t, key, val)
			}
		})
	}
}

func TestBuildSchedule(t *testing.T) {
	t.Parallel()

	type testCase struct {
		name    string
		yaml    string
		start   []string
		stop    []string
		restart []string
	}

	testCases := []testCase{
		{
			name: "ValidSchedule",
			yaml: `
schedule:
  start: "0 1 * * *"
  stop: "0 2 * * *"
  restart: "0 12 * * *"

steps:
  - run: "true"
`,
			start:   []string{"0 1 * * *"},
			stop:    []string{"0 2 * * *"},
			restart: []string{"0 12 * * *"},
		},
		{
			name: "ListSchedule",
			yaml: `
schedule:
  - "0 1 * * *"
  - "0 18 * * *"

steps:
  - run: "true"
`,
			start: []string{
				"0 1 * * *",
				"0 18 * * *",
			},
		},
		{
			name: "MultipleValues",
			yaml: `
schedule:
  start:
    - "0 1 * * *"
    - "0 18 * * *"
  stop:
    - "0 2 * * *"
    - "0 20 * * *"
  restart:
    - "0 12 * * *"
    - "0 22 * * *"

steps:
  - run: "true"
`,
			start: []string{
				"0 1 * * *",
				"0 18 * * *",
			},
			stop: []string{
				"0 2 * * *",
				"0 20 * * *",
			},
			restart: []string{
				"0 12 * * *",
				"0 22 * * *",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte(tc.yaml))
			require.NoError(t, err)
			th := DAG{t: t, DAG: dag}
			assert.Len(t, th.Schedule, len(tc.start))
			for i, s := range tc.start {
				assert.Equal(t, s, th.Schedule[i].Expression)
			}

			assert.Len(t, th.StopSchedule, len(tc.stop))
			for i, s := range tc.stop {
				assert.Equal(t, s, th.StopSchedule[i].Expression)
			}

			assert.Len(t, th.RestartSchedule, len(tc.restart))
			for i, s := range tc.restart {
				assert.Equal(t, s, th.RestartSchedule[i].Expression)
			}
		})
	}
}

func TestBuildStepCommandsAndExecutors(t *testing.T) {
	t.Parallel()

	t.Run("ValidCommand", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run: echo 1
    name: step1
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		require.Len(t, th.Steps[0].Commands, 1)
		assert.Equal(t, "echo 1", th.Steps[0].Commands[0].CmdWithArgs)
		assert.Equal(t, "echo", th.Steps[0].Commands[0].Command)
		assert.Equal(t, []string{"1"}, th.Steps[0].Commands[0].Args)
		assert.Equal(t, "step1", th.Steps[0].Name)
	})
	t.Run("CommandAsScript", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run: |
      echo hello
      echo world
    name: script
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		require.Len(t, th.Steps, 1)
		step := th.Steps[0]
		assert.Equal(t, "script", step.Name)
		assert.Equal(t, "echo hello\necho world\n", step.Script)
		assert.Empty(t, step.Command)
		assert.Empty(t, step.CmdWithArgs)
		assert.Empty(t, step.CmdArgsSys)
		assert.Nil(t, step.Args)
	})
	t.Run("ValidCommandInArray", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run: [echo, 1]
    name: step1
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Equal(t, "step1", th.Steps[0].Name)
		assert.Len(t, th.Steps[0].Commands, 2)
		assert.Equal(t, "echo", th.Steps[0].Commands[0].Command)
		assert.Equal(t, "1", th.Steps[0].Commands[1].Command)
	})
	t.Run("ValidCommandInList", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run:
      - echo
      - 1
    name: step1
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Equal(t, "step1", th.Steps[0].Name)
		assert.Len(t, th.Steps[0].Commands, 2)
		assert.Equal(t, "echo", th.Steps[0].Commands[0].Command)
		assert.Equal(t, "1", th.Steps[0].Commands[1].Command)
	})
	t.Run("MultipleCommandsInArray", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: build
    run:
      - npm install
      - npm run build
      - npm test
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Equal(t, "build", th.Steps[0].Name)
		assert.Len(t, th.Steps[0].Commands, 3)
		assert.Equal(t, "npm", th.Steps[0].Commands[0].Command)
		assert.Equal(t, []string{"install"}, th.Steps[0].Commands[0].Args)
		assert.Equal(t, "npm", th.Steps[0].Commands[1].Command)
		assert.Equal(t, []string{"run", "build"}, th.Steps[0].Commands[1].Args)
		assert.Equal(t, "npm", th.Steps[0].Commands[2].Command)
		assert.Equal(t, []string{"test"}, th.Steps[0].Commands[2].Args)
	})
	t.Run("HTTPExecutor", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: step1
    action: http.request
    with:
      method: GET
      url: http://example.com
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Equal(t, "http", th.Steps[0].ExecutorConfig.Type)
	})
	t.Run("HTTPExecutorWithConfig", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: step1
    action: http.request
    with:
      method: GET
      url: http://example.com
      silent: true
      headers:
        X-Test: value
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Equal(t, "http", th.Steps[0].ExecutorConfig.Type)
		assert.Equal(t, map[string]any{
			"method": "GET",
			"url":    "http://example.com",
			"silent": true,
			"headers": map[string]any{
				"X-Test": "value",
			},
		}, th.Steps[0].ExecutorConfig.Config)
	})
	t.Run("DAGExecutor", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: execute a sub-dag
    action: dag.run
    with:
      dag: sub_dag
      params: "param1=value1 param2=value2"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Equal(t, "dag", th.Steps[0].ExecutorConfig.Type)
		require.NotNil(t, th.Steps[0].SubDAG)
		assert.Equal(t, "sub_dag", th.Steps[0].SubDAG.Name)
		assert.Equal(t, "param1=\"value1\" param2=\"value2\"", th.Steps[0].SubDAG.Params)
		assert.Empty(t, dag.BuildWarnings)
	})
}

func TestBuildStepContinueOn(t *testing.T) {
	t.Parallel()

	// ContinueOn success cases
	continueOnTests := []struct {
		name            string
		yaml            string
		wantSkipped     bool
		wantFailure     bool
		wantExitCode    []int
		wantMarkSuccess bool
	}{
		{
			name: "ContinueOnObject",
			yaml: `
steps:
  - run: "echo 1"
    continue_on:
      skipped: true
      failure: true
`,
			wantSkipped: true,
			wantFailure: true,
		},
		{
			name: "ContinueOnStringSkipped",
			yaml: `
steps:
  - run: "echo 1"
    continue_on: skipped
`,
			wantSkipped: true,
			wantFailure: false,
		},
		{
			name: "ContinueOnStringFailed",
			yaml: `
steps:
  - run: "echo 1"
    continue_on: failed
`,
			wantSkipped: false,
			wantFailure: true,
		},
		{
			name: "ContinueOnStringCaseInsensitive",
			yaml: `
steps:
  - run: "echo 1"
    continue_on: SKIPPED
`,
			wantSkipped: true,
		},
		{
			name: "ContinueOnObjectWithExitCode",
			yaml: `
steps:
  - run: "echo 1"
    continue_on:
      exit_code: [1, 2, 3]
      mark_success: true
`,
			wantExitCode:    []int{1, 2, 3},
			wantMarkSuccess: true,
		},
	}

	for _, tt := range continueOnTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)
			assert.Equal(t, tt.wantSkipped, dag.Steps[0].ContinueOn.Skipped)
			assert.Equal(t, tt.wantFailure, dag.Steps[0].ContinueOn.Failure)
			if tt.wantExitCode != nil {
				assert.Equal(t, tt.wantExitCode, dag.Steps[0].ContinueOn.ExitCode)
			}
			if tt.wantMarkSuccess {
				assert.True(t, dag.Steps[0].ContinueOn.MarkSuccess)
			}
		})
	}

	// ContinueOn error cases
	continueOnErrorTests := []struct {
		name        string
		yaml        string
		errContains []string
	}{
		{
			name: "ContinueOnInvalidString",
			yaml: `
steps:
  - run: "echo 1"
    continue_on: invalid
`,
			errContains: []string{"continue_on"},
		},
		{
			name: "ContinueOnInvalidFailureType",
			yaml: `
steps:
  - run: "echo 1"
    continue_on:
      failure: "true"
`,
			errContains: []string{"continue_on.failure", "bool"},
		},
		{
			name: "ContinueOnInvalidSkippedType",
			yaml: `
steps:
  - run: "echo 1"
    continue_on:
      skipped: 1
`,
			errContains: []string{"continue_on.skipped", "bool"},
		},
		{
			name: "ContinueOnInvalidMarkSuccessType",
			yaml: `
steps:
  - run: "echo 1"
    continue_on:
      mark_success: "yes"
`,
			errContains: []string{"continue_on.mark_success", "bool"},
		},
	}

	for _, tt := range continueOnErrorTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.Error(t, err)
			for _, s := range tt.errContains {
				assert.Contains(t, err.Error(), s)
			}
		})
	}
}

func TestBuildStepFailOn(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - run: "echo 1"
    fail_on:
      exit_code: 0
      output: ["re:^ERROR", "FATAL"]
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	assert.Equal(t, []int{0}, dag.Steps[0].FailOn.ExitCode)
	assert.Equal(t, []string{"re:^ERROR", "FATAL"}, dag.Steps[0].FailOn.Output)

	_, err = spec.LoadYAML(context.Background(), []byte(`
steps:
  - run: "echo 1"
    fail_on:
      output: "re:("
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fail_on.output")

	// fail_on judges a command that succeeded, so another exit code is
	// refused instead of never matching.
	_, err = spec.LoadYAML(context.Background(), []byte(`
steps:
  - run: "echo 1"
    fail_on:
      exit_code: [0, 3]
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exit code 3 already fails the step")

	// A step that fans out writes only a summary of its runs, so fail_on.output
	// is refused there, while fail_on.exit_code still judges the step.
	for _, tc := range []struct {
		name    string
		yaml    string
		message string
	}{
		{
			name: "Parallel",
			yaml: `
steps:
  - action: dag.run
    with:
      dag: child
    parallel:
      items: [a]
    fail_on:
      output: failed
`,
			message: "a step with parallel writes only a summary",
		},
		{
			name: "Foreach",
			yaml: `
type: graph
steps:
  - id: each
    foreach:
      items: [a]
      steps:
        - id: show
          run: echo ok
    fail_on:
      output: failed
`,
			message: "a step with foreach writes only a summary",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := spec.LoadYAML(context.Background(), []byte(tc.yaml))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.message)
		})
	}

	dag, err = spec.LoadYAML(context.Background(), []byte(`
steps:
  - action: dag.run
    with:
      dag: child
    parallel:
      items: [a]
    fail_on:
      exit_code: 0
`))
	require.NoError(t, err)
	assert.Equal(t, []int{0}, dag.Steps[0].FailOn.ExitCode)
}

func TestBuildStepRetryPolicy(t *testing.T) {
	t.Parallel()

	// RetryPolicy success tests
	retryPolicyTests := []struct {
		name            string
		yaml            string
		wantLimit       int
		wantInterval    time.Duration
		wantBackoff     float64
		wantMaxInterval time.Duration
		wantOnTimeout   bool
	}{
		{
			name: "RetryPolicyBasic",
			yaml: `
steps:
  - run: "echo 2"
    retry_policy:
      limit: 3
      interval_sec: 10
`,
			wantLimit:    3,
			wantInterval: 10 * time.Second,
		},
		{
			name: "RetryPolicyWithBackoff",
			yaml: `
steps:
  - name: "test_backoff"
    run: "echo test"
    retry_policy:
      limit: 5
      interval_sec: 2
      backoff: 2.0
      max_interval_sec: 30
`,
			wantLimit:       5,
			wantInterval:    2 * time.Second,
			wantBackoff:     2.0,
			wantMaxInterval: 30 * time.Second,
		},
		{
			name: "RetryPolicyWithBackoffBool",
			yaml: `
steps:
  - name: "test_backoff_bool"
    run: "echo test"
    retry_policy:
      limit: 3
      interval_sec: 1
      backoff: true
      max_interval_sec: 10
`,
			wantLimit:       3,
			wantInterval:    1 * time.Second,
			wantBackoff:     2.0, // true converts to 2.0
			wantMaxInterval: 10 * time.Second,
		},
		{
			name: "RetryPolicyZero",
			yaml: `
steps:
  - run: "echo 2"
    retry_policy:
      limit: 0
      interval_sec: 0
`,
		},
		{
			name: "RetryPolicyOnTimeout",
			yaml: `
steps:
  - run: "echo 2"
    timeout_sec: 300
    retry_policy:
      limit: 3
      interval_sec: 60
      on_timeout: true
`,
			wantLimit:     3,
			wantInterval:  60 * time.Second,
			wantOnTimeout: true,
		},
		{
			name: "RetryPolicyOnTimeoutFromDefaults",
			yaml: `
defaults:
  retry_policy:
    limit: 2
    interval_sec: 5
    on_timeout: true
steps:
  - run: "echo 2"
`,
			wantLimit:     2,
			wantInterval:  5 * time.Second,
			wantOnTimeout: true,
		},
	}

	for _, tt := range retryPolicyTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)
			require.NotNil(t, dag.Steps[0].RetryPolicy)
			assert.Equal(t, tt.wantLimit, dag.Steps[0].RetryPolicy.Limit)
			assert.Equal(t, tt.wantInterval, dag.Steps[0].RetryPolicy.Interval)
			if tt.wantBackoff > 0 {
				assert.Equal(t, tt.wantBackoff, dag.Steps[0].RetryPolicy.Backoff)
			}
			if tt.wantMaxInterval > 0 {
				assert.Equal(t, tt.wantMaxInterval, dag.Steps[0].RetryPolicy.MaxInterval)
			}
			assert.Equal(t, tt.wantOnTimeout, dag.Steps[0].RetryPolicy.OnTimeout)
		})
	}

	// RetryPolicy error tests
	retryPolicyErrorTests := []struct {
		name        string
		yaml        string
		errContains string
	}{
		{
			name: "RetryPolicyInvalidBackoff",
			yaml: `
steps:
  - name: "test"
    run: "echo test"
    retry_policy:
      limit: 3
      interval_sec: 1
      backoff: 0.8
`,
			errContains: "backoff must be greater than 1.0",
		},
		{
			name: "RetryPolicyMissingLimit",
			yaml: `
steps:
  - name: "test"
    run: "echo test"
    retry_policy:
      interval_sec: 5
`,
			errContains: "limit is required when retry_policy is specified",
		},
		{
			name: "RetryPolicyMissingIntervalSec",
			yaml: `
steps:
  - name: "test"
    run: "echo test"
    retry_policy:
      limit: 3
`,
			errContains: "interval_sec is required when retry_policy is specified",
		},
		{
			name: "RetryPolicyIntervalPastMaxDuration",
			yaml: `
steps:
  - name: "test"
    run: "echo test"
    retry_policy:
      limit: 3
      interval_sec: 10000000000
`,
			errContains: "field 'retry_policy.interval_sec': exceeds the maximum of 9223372036 seconds",
		},
		{
			// A YAML integer past int64 decodes as uint64.
			name: "RetryPolicyIntervalPastMaxInt64",
			yaml: `
steps:
  - name: "test"
    run: "echo test"
    retry_policy:
      limit: 3
      interval_sec: 18446744073709551615
`,
			errContains: "field 'retry_policy.interval_sec': exceeds the maximum of 9223372036 seconds",
		},
		{
			name: "RetryPolicyMaxIntervalPastMaxDuration",
			yaml: `
steps:
  - name: "test"
    run: "echo test"
    retry_policy:
      limit: 3
      interval_sec: 1
      max_interval_sec: 10000000000
`,
			errContains: "field 'retry_policy.max_interval_sec': exceeds the maximum of 9223372036 seconds",
		},
	}

	for _, tt := range retryPolicyErrorTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.Error(t, err)
			assert.Nil(t, dag)
			assert.Contains(t, err.Error(), tt.errContains)
		})
	}
}

func TestBuildStepRepeatPolicy(t *testing.T) {
	t.Parallel()

	// RepeatPolicy success tests
	repeatPolicyTests := []struct {
		name            string
		yaml            string
		wantMode        ir.RepeatMode
		wantInterval    time.Duration
		wantLimit       int
		wantExitCode    []int
		wantCondition   string
		wantExpected    string
		wantBackoff     float64
		wantMaxInterval time.Duration
		wantNoCondition bool
		wantOnLimit     ir.RepeatOnLimit
	}{
		{
			name: "RepeatPolicyBasic",
			yaml: `
steps:
  - run: "echo 2"
    repeat_policy:
      repeat: true
      interval_sec: 60
`,
			wantMode:     ir.RepeatModeWhile,
			wantInterval: 60 * time.Second,
			wantLimit:    0,
		},
		{
			name: "RepeatPolicyWhileCondition",
			yaml: `
steps:
  - name: "repeat-while-condition"
    run: "echo test"
    repeat_policy:
      repeat: "while"
      condition: "echo hello"
      interval_sec: 5
      limit: 3
`,
			wantMode:      ir.RepeatModeWhile,
			wantInterval:  5 * time.Second,
			wantLimit:     3,
			wantCondition: "echo hello",
			wantExpected:  "",
		},
		{
			name: "RepeatPolicyUntilCondition",
			yaml: `
steps:
  - name: "repeat-until-condition"
    run: "echo test"
    repeat_policy:
      repeat: "until"
      condition: "echo hello"
      expected: "hello"
      interval_sec: 10
      limit: 5
`,
			wantMode:      ir.RepeatModeUntil,
			wantInterval:  10 * time.Second,
			wantLimit:     5,
			wantCondition: "echo hello",
			wantExpected:  "hello",
		},
		{
			name: "RepeatPolicyWhileExitCode",
			yaml: `
steps:
  - name: "repeat-while-exitcode"
    run: "exit 1"
    repeat_policy:
      repeat: "while"
      exit_code: [1, 2]
      interval_sec: 15
`,
			wantMode:        ir.RepeatModeWhile,
			wantInterval:    15 * time.Second,
			wantExitCode:    []int{1, 2},
			wantNoCondition: true,
		},
		{
			name: "RepeatPolicyUntilExitCode",
			yaml: `
steps:
  - name: "repeat-until-exitcode"
    run: "exit 0"
    repeat_policy:
      repeat: "until"
      exit_code: [0]
      interval_sec: 20
`,
			wantMode:        ir.RepeatModeUntil,
			wantInterval:    20 * time.Second,
			wantExitCode:    []int{0},
			wantNoCondition: true,
		},
		{
			name: "RepeatPolicyBackwardCompatibilityUntil",
			yaml: `
steps:
  - name: "repeat-backward-compatibility-until"
    run: "echo test"
    repeat_policy:
      condition: "echo hello"
      expected: "hello"
      interval_sec: 25
`,
			wantMode:      ir.RepeatModeUntil,
			wantInterval:  25 * time.Second,
			wantCondition: "echo hello",
			wantExpected:  "hello",
		},
		{
			name: "RepeatPolicyBackwardCompatibilityWhile",
			yaml: `
steps:
  - name: "repeat-backward-compatibility-while"
    run: "echo test"
    repeat_policy:
      condition: "echo hello"
      interval_sec: 30
`,
			wantMode:      ir.RepeatModeWhile,
			wantInterval:  30 * time.Second,
			wantCondition: "echo hello",
			wantExpected:  "",
		},
		{
			name: "RepeatPolicyCondition",
			yaml: `
steps:
  - name: "repeat-condition"
    run: "echo hello"
    repeat_policy:
      condition: "echo hello"
      expected: "hello"
      interval_sec: 1
`,
			wantMode:      ir.RepeatModeUntil,
			wantInterval:  1 * time.Second,
			wantCondition: "echo hello",
			wantExpected:  "hello",
		},
		{
			name: "RepeatPolicyExitCode",
			yaml: `
steps:
  - name: "repeat-exitcode"
    run: "exit 42"
    repeat_policy:
      exit_code: [42]
      interval_sec: 2
`,
			wantMode:     ir.RepeatModeWhile,
			wantInterval: 2 * time.Second,
			wantExitCode: []int{42},
		},
		{
			name: "RepeatPolicyWithBackoff",
			yaml: `
steps:
  - name: "test_repeat_backoff"
    run: "echo test"
    repeat_policy:
      repeat: while
      interval_sec: 5
      backoff: 1.5
      max_interval_sec: 60
      limit: 10
      exit_code: [1]
`,
			wantMode:        ir.RepeatModeWhile,
			wantInterval:    5 * time.Second,
			wantBackoff:     1.5,
			wantMaxInterval: 60 * time.Second,
			wantLimit:       10,
			wantExitCode:    []int{1},
		},
		{
			name: "RepeatPolicyWithBackoffBool",
			yaml: `
steps:
  - name: "test_repeat_backoff_bool"
    run: "echo test"
    repeat_policy:
      repeat: until
      interval_sec: 2
      backoff: true
      max_interval_sec: 20
      limit: 5
      condition: "echo done"
      expected: "done"
`,
			wantMode:        ir.RepeatModeUntil,
			wantInterval:    2 * time.Second,
			wantBackoff:     2.0,
			wantMaxInterval: 20 * time.Second,
			wantLimit:       5,
			wantCondition:   "echo done",
			wantExpected:    "done",
		},
		{
			name: "RepeatPolicyWhileNoCondition",
			yaml: `
steps:
  - name: "while-no-condition"
    run: "echo test"
    repeat_policy:
      repeat: "while"
      interval_sec: 10
`,
			wantMode:        ir.RepeatModeWhile,
			wantInterval:    10 * time.Second,
			wantNoCondition: true,
		},
		{
			name: "RepeatPolicyUntilNoCondition",
			yaml: `
steps:
  - name: "until-no-condition"
    run: "echo test"
    repeat_policy:
      repeat: "until"
      interval_sec: 10
      limit: 3
`,
			wantMode:        ir.RepeatModeUntil,
			wantInterval:    10 * time.Second,
			wantLimit:       3,
			wantNoCondition: true,
		},
		{
			name: "RepeatPolicyUntilOnLimitFail",
			yaml: `
steps:
  - name: "until-on-limit-fail"
    run: "echo test"
    repeat_policy:
      repeat: until
      condition: "pending"
      expected: "done"
      limit: 2
      on_limit: fail
`,
			wantMode:      ir.RepeatModeUntil,
			wantLimit:     2,
			wantCondition: "pending",
			wantExpected:  "done",
			wantOnLimit:   ir.RepeatOnLimitFail,
		},
		{
			name: "RepeatPolicyUntilOnLimitSucceed",
			yaml: `
steps:
  - name: "until-on-limit-succeed"
    run: "echo test"
    repeat_policy:
      repeat: until
      condition: "pending"
      expected: "done"
      limit: 2
      on_limit: succeed
`,
			wantMode:      ir.RepeatModeUntil,
			wantLimit:     2,
			wantCondition: "pending",
			wantExpected:  "done",
			wantOnLimit:   "",
		},
		{
			name: "RepeatPolicyZero",
			yaml: `
steps:
  - run: "echo 2"
    repeat_policy:
      repeat: while
      exit_code: [1]
      limit: 0
      interval_sec: 0
      max_interval_sec: 0
`,
			wantMode:     ir.RepeatModeWhile,
			wantExitCode: []int{1},
		},
	}

	for _, tt := range repeatPolicyTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)
			rp := dag.Steps[0].RepeatPolicy
			require.NotNil(t, rp)
			assert.Equal(t, tt.wantMode, rp.RepeatMode)
			assert.Equal(t, tt.wantInterval, rp.Interval)
			assert.Equal(t, tt.wantLimit, rp.Limit)
			if tt.wantExitCode != nil {
				assert.Equal(t, tt.wantExitCode, rp.ExitCode)
			}
			if tt.wantNoCondition {
				assert.Nil(t, rp.Condition)
			} else if tt.wantCondition != "" {
				require.NotNil(t, rp.Condition)
				assert.Equal(t, tt.wantCondition, rp.Condition.Condition)
				assert.Equal(t, tt.wantExpected, rp.Condition.Expected)
			}
			if tt.wantBackoff > 0 {
				assert.Equal(t, tt.wantBackoff, rp.Backoff)
			}
			if tt.wantMaxInterval > 0 {
				assert.Equal(t, tt.wantMaxInterval, rp.MaxInterval)
			}
			assert.Equal(t, tt.wantOnLimit, rp.OnLimit)
		})
	}
	// RepeatPolicy error tests
	repeatPolicyErrorTests := []struct {
		name        string
		yaml        string
		errContains string
	}{
		{
			name: "RepeatPolicyInvalidRepeatValue",
			yaml: `
steps:
  - name: "invalid-repeat"
    run: "echo test"
    repeat_policy:
      repeat: "invalid"
      interval_sec: 10
`,
			errContains: "invalid value for repeat: 'invalid'",
		},
		{
			name: "RepeatPolicyInvalidOnLimit",
			yaml: `
steps:
  - name: "invalid-on-limit"
    run: "echo test"
    repeat_policy:
      repeat: until
      condition: "pending"
      expected: "done"
      limit: 2
      on_limit: abort
`,
			errContains: `repeat_policy.on_limit must be "fail" or "succeed"`,
		},
		{
			name: "RepeatPolicyOnLimitFailRequiresUntilCondition",
			yaml: `
steps:
  - name: "on-limit-fail-while"
    run: "echo test"
    repeat_policy:
      repeat: while
      condition: "pending"
      expected: "done"
      limit: 2
      on_limit: fail
`,
			errContains: "repeat_policy.on_limit: fail requires repeat: until with a condition",
		},
		{
			name: "RepeatPolicyOnLimitValidatedWithoutMode",
			yaml: `
steps:
  - name: "no-mode-invalid-on-limit"
    run: "echo test"
    repeat_policy:
      limit: 2
      on_limit: abort
`,
			errContains: `repeat_policy.on_limit must be "fail" or "succeed"`,
		},
		{
			name: "RepeatPolicyOnLimitFailRequiresLimit",
			yaml: `
steps:
  - name: "on-limit-fail-no-limit"
    run: "echo test"
    repeat_policy:
      repeat: until
      condition: "pending"
      expected: "done"
      on_limit: fail
`,
			errContains: "repeat_policy.on_limit: fail requires a limit",
		},
		{
			name: "RepeatPolicyInvalidType",
			yaml: `
steps:
  - name: "invalid-type"
    run: "echo test"
    repeat_policy:
      repeat: 123
      interval_sec: 10
`,
			errContains: "invalid value for repeat",
		},
		{
			name: "RepeatPolicyBackoffTooLow",
			yaml: `
steps:
  - name: "test"
    run: "echo test"
    repeat_policy:
      repeat: "while"
      interval_sec: 1
      backoff: 1.0
      exit_code: [1]
`,
			errContains: "backoff must be greater than 1.0",
		},
		{
			name: "RepeatPolicyBackoffBelowOne",
			yaml: `
steps:
  - name: "test"
    run: "echo test"
    repeat_policy:
      repeat: "while"
      interval_sec: 1
      backoff: 0.5
      exit_code: [1]
`,
			errContains: "backoff must be greater than 1.0",
		},
		{
			// A negative limit counts as 0, which is no limit.
			name: "RepeatPolicyNegativeLimitWithOnLimitFail",
			yaml: `
steps:
  - name: "test"
    run: "echo test"
    repeat_policy:
      repeat: "until"
      condition: "echo done"
      expected: "done"
      limit: -1
      on_limit: "fail"
`,
			errContains: "repeat_policy.on_limit: fail requires a limit",
		},
	}

	for _, tt := range repeatPolicyErrorTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.Error(t, err)
			assert.Nil(t, dag)
			assert.Contains(t, err.Error(), tt.errContains)
		})
	}
}

// A DAG with a negative number in a step's retry or repeat policy keeps
// loading. The number counts as 0, and a build warning names it.
func TestNegativeStepPolicyValues(t *testing.T) {
	t.Parallel()

	const (
		noRetries = " is negative and counts as 0, which means no retries"
		noLimit   = " is negative and counts as 0, which means no limit"
		noWait    = " is negative and counts as 0"
	)
	repeatWhile := ir.RepeatPolicy{RepeatMode: ir.RepeatModeWhile, ExitCode: []int{1}}

	tests := []struct {
		name       string
		step       string
		wantRetry  ir.RetryPolicy
		wantRepeat ir.RepeatPolicy
		warnings   []string
	}{
		{
			name: "Retry",
			step: `retry_policy: {limit: -1, interval_sec: -2, max_interval_sec: -3}`,
			warnings: []string{
				"retry_policy.limit: -1" + noRetries,
				"retry_policy.interval_sec: -2" + noWait,
				"retry_policy.max_interval_sec: -3" + noWait,
			},
		},
		{
			name: "RetryStrings",
			step: `retry_policy: {limit: "-1", interval_sec: "-2"}`,
			warnings: []string{
				"retry_policy.limit: -1" + noRetries,
				"retry_policy.interval_sec: -2" + noWait,
			},
		},
		{
			name: "RetryPastRange",
			step: `retry_policy: {limit: "-99999999999999999999", interval_sec: -10000000000}`,
			warnings: []string{
				"retry_policy.limit: -99999999999999999999" + noRetries,
				"retry_policy.interval_sec: -10000000000" + noWait,
			},
		},
		{
			name:       "Repeat",
			step:       `repeat_policy: {repeat: while, exit_code: [1], limit: -1, interval_sec: -2, max_interval_sec: -3}`,
			wantRepeat: repeatWhile,
			warnings: []string{
				"repeat_policy.limit: -1" + noLimit,
				"repeat_policy.interval_sec: -2" + noWait,
				"repeat_policy.max_interval_sec: -3" + noWait,
			},
		},
		{
			name:       "RepeatStrings",
			step:       `repeat_policy: {repeat: while, exit_code: [1], limit: "-1"}`,
			wantRepeat: repeatWhile,
			warnings:   []string{"repeat_policy.limit: -1" + noLimit},
		},
		{
			// The policy has no effect, so its values are not described.
			name: "RepeatWithoutMode",
			step: `repeat_policy: {limit: -1}`,
			warnings: []string{
				"repeat_policy has no repeat, condition, or exit_code, so the step does not repeat; set repeat to while or until",
			},
		},
		{
			name:      "References",
			step:      `retry_policy: {limit: "${N}", interval_sec: "-${N}"}`,
			wantRetry: ir.RetryPolicy{LimitStr: "${N}", IntervalSecStr: "-${N}"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte("name: negative\nsteps:\n  - name: test\n    run: \"true\"\n    "+tt.step+"\n"))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)
			assert.Equal(t, tt.wantRetry, dag.Steps[0].RetryPolicy)
			assert.Equal(t, tt.wantRepeat, dag.Steps[0].RepeatPolicy)

			var warnings []string
			for _, warning := range tt.warnings {
				warnings = append(warnings, `DAG "negative": step "steps.test": `+warning)
			}
			assert.Equal(t, warnings, dag.BuildWarnings)
		})
	}
}

func TestBuildStepSignalAndID(t *testing.T) {
	t.Parallel()

	t.Run("SignalOnStop", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run: echo 1
    name: step1
    signal_on_stop: SIGINT
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Equal(t, "SIGINT", th.Steps[0].SignalOnStop)
	})
	t.Run("StepWithID", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: step1
    id: unique_step_1
    run: echo "Step with ID"
  - name: step2
    run: echo "Step without ID"
  - name: step3
    id: custom_id_123
    run: echo "Another step with ID"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 3)

		// First step has ID
		assert.Equal(t, "step1", th.Steps[0].Name)
		assert.Equal(t, "unique_step_1", th.Steps[0].ID)

		// Second step has no ID
		assert.Equal(t, "step2", th.Steps[1].Name)
		assert.Equal(t, "", th.Steps[1].ID)

		// Third step has ID
		assert.Equal(t, "step3", th.Steps[2].Name)
		assert.Equal(t, "custom_id_123", th.Steps[2].ID)
	})
}

func TestBuildStepStdin(t *testing.T) {
	t.Parallel()

	t.Run("StdinField", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - id: fetch
    run: echo data
  - id: summarize
    stdin: ${fetch.stdout}
    run: cat
    depends: fetch
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 2)
		assert.Equal(t, "", th.Steps[0].Stdin)
		assert.Equal(t, "${fetch.stdout}", th.Steps[1].Stdin)
	})
	t.Run("StdinRejectedForUnsupportedExecutor", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: fetch
    type: ssh
    stdin: data.txt
    command: cat
    with:
      host: example.com
      user: test
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not support stdin field")
	})
	t.Run("StdinTrimmed", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: reader
    stdin: "  data.txt  "
    run: cat
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Equal(t, "data.txt", th.Steps[0].Stdin)
	})
}

func TestBuildStepPreconditions(t *testing.T) {
	t.Parallel()

	t.Run("Preconditions", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: "2"
    run: "echo 2"
    preconditions:
      - condition: "test -f file.txt"
        expected: "true"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Len(t, th.Steps[0].Preconditions, 1)
		assert.Equal(t, &ir.Condition{Condition: "test -f file.txt", Expected: "true"}, th.Steps[0].Preconditions[0])
	})
	t.Run("PreconditionEval", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: "eval_gate"
    run: "echo eval"
    preconditions:
      - eval: "$(printf ready)"
        expected: "ready"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Len(t, th.Steps[0].Preconditions, 1)
		assert.Equal(t, &ir.Condition{Eval: "$(printf ready)", Expected: "ready"}, th.Steps[0].Preconditions[0])
	})
	t.Run("StepPreconditionsWithNegate", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: "step_with_negate"
    run: "echo hello"
    preconditions:
      - condition: "${STATUS}"
        expected: "success"
        negate: true
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Len(t, th.Steps[0].Preconditions, 1)
		assert.Equal(t, &ir.Condition{Condition: "${STATUS}", Expected: "success", Negate: true}, th.Steps[0].Preconditions[0])
	})
	t.Run("PreconditionNumericComparison", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - name: "gate"
    run: "echo ok"
    preconditions:
      - condition: "${CONFIDENCE}"
        expected: "num:>=0.8"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}
		assert.Len(t, th.Steps, 1)
		assert.Equal(t, &ir.Condition{Condition: "${CONFIDENCE}", Expected: "num:>=0.8"}, th.Steps[0].Preconditions[0])
	})
	t.Run("PreconditionNumericThresholdReference", func(t *testing.T) {
		t.Parallel()

		// Both reference forms resolve through different paths, so both are pinned.
		for _, expected := range []string{
			"num:>=${threshold}",
			"num:>= ${params.threshold}",
			// The same unqualified forms condition already accepts.
			"num:>=$THRESHOLD",
			"num:>=${env.THRESHOLD}",
		} {
			data := []byte(`
steps:
  - name: "gate"
    run: "echo ok"
    preconditions:
      - condition: "0.9"
        expected: "` + expected + `"
`)
			dag, err := spec.LoadYAML(context.Background(), data)
			require.NoError(t, err, "expected %q should build", expected)
			th := DAG{t: t, DAG: dag}
			assert.Equal(t, expected, th.Steps[0].Preconditions[0].Expected)
		}
	})
	t.Run("PreconditionInvalidNumericComparison", func(t *testing.T) {
		t.Parallel()

		// A threshold must be exactly one reference: interpolation reads like a typo.
		for _, expected := range []string{
			"num:", "num:0.8", "num:==0.8", "num:>=abc", "num:>=NaN",
			"num:>=0.${threshold}", "num:>=${a}${b}", "num:=>${threshold}",
		} {
			data := []byte(`
steps:
  - name: "gate"
    run: "echo ok"
    preconditions:
      - condition: "${CONFIDENCE}"
        expected: "` + expected + `"
`)
			_, err := spec.LoadYAML(context.Background(), data)
			require.Error(t, err, "expected %q should be rejected", expected)
			assert.Contains(t, err.Error(), "expected numeric comparison is invalid")
		}
	})
}

func TestNestedArrayParallelSyntax(t *testing.T) {
	t.Parallel()

	t.Run("SimpleParallelSteps", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - run: echo "step 1"
  - 
    - run: echo "parallel 1"
    - run: echo "parallel 2"
  - run: echo "step 3"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Len(t, dag.Steps, 4)

		// First step (sequential)
		assert.Equal(t, "cmd_1", dag.Steps[0].Name)
		require.Len(t, dag.Steps[0].Commands, 1)
		assert.Equal(t, "echo \"step 1\"", dag.Steps[0].Commands[0].CmdWithArgs)
		assert.Empty(t, dag.Steps[0].Depends)

		// Parallel steps
		assert.Equal(t, "cmd_2", dag.Steps[1].Name)
		require.Len(t, dag.Steps[1].Commands, 1)
		assert.Equal(t, "echo \"parallel 1\"", dag.Steps[1].Commands[0].CmdWithArgs)
		assert.Equal(t, []string{"cmd_1"}, dag.Steps[1].Depends)

		assert.Equal(t, "cmd_3", dag.Steps[2].Name)
		require.Len(t, dag.Steps[2].Commands, 1)
		assert.Equal(t, "echo \"parallel 2\"", dag.Steps[2].Commands[0].CmdWithArgs)
		assert.Equal(t, []string{"cmd_1"}, dag.Steps[2].Depends)

		// Last step (sequential, depends on both parallel steps)
		assert.Equal(t, "cmd_4", dag.Steps[3].Name)
		require.Len(t, dag.Steps[3].Commands, 1)
		assert.Equal(t, "echo \"step 3\"", dag.Steps[3].Commands[0].CmdWithArgs)

		assert.Contains(t, dag.Steps[3].Depends, "cmd_2")
		assert.Contains(t, dag.Steps[3].Depends, "cmd_3")
	})

	t.Run("MixedParallelAndNormalSyntax", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - name: setup
    run: echo "setup"
  -
    - run: echo "parallel 1"
    - name: test
      run: npm test
  - name: cleanup
    run: echo "cleanup"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Len(t, dag.Steps, 4)

		// Setup step
		assert.Equal(t, "setup", dag.Steps[0].Name)
		assert.Empty(t, dag.Steps[0].Depends)

		// Parallel steps
		assert.Equal(t, "cmd_2", dag.Steps[1].Name)
		assert.Equal(t, []string{"setup"}, dag.Steps[1].Depends)

		assert.Equal(t, "test", dag.Steps[2].Name)
		assert.Equal(t, []string{"setup"}, dag.Steps[2].Depends)

		// Cleanup step
		assert.Equal(t, "cleanup", dag.Steps[3].Name)
		assert.Contains(t, dag.Steps[3].Depends, "cmd_2")
		assert.Contains(t, dag.Steps[3].Depends, "test")
	})

	t.Run("ParallelStepsWithExplicitDependenciesShouldError", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - name: step1
    run: echo "1"
  - name: step2
    run: echo "2"
  -
    - name: parallel1
      run: echo "p1"
      depends: [step1]  # Not allowed in chain type
    - name: parallel2
      run: echo "p2"
  - name: final
    run: echo "done"
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "depends field is not allowed for DAGs with type 'chain'")
	})

	t.Run("ParallelStepsWithExplicitDependenciesGraphType", func(t *testing.T) {
		t.Parallel()

		// Graph type allows explicit depends
		data := []byte(`
type: graph
steps:
  - name: step1
    run: echo "1"
  - name: step2
    run: echo "2"
  - name: parallel1
    run: echo "p1"
    depends: [step1]
  - name: parallel2
    run: echo "p2"
    depends: [step2]
  - name: final
    run: echo "done"
    depends: [parallel1, parallel2]
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Len(t, dag.Steps, 5)

		// Parallel1 has explicit dependency on step1
		parallel1 := dag.Steps[2]
		assert.Equal(t, "parallel1", parallel1.Name)
		assert.Equal(t, []string{"step1"}, parallel1.Depends)

		// Parallel2 has explicit dependency on step2
		parallel2 := dag.Steps[3]
		assert.Equal(t, "parallel2", parallel2.Name)
		assert.Equal(t, []string{"step2"}, parallel2.Depends)

		// Final depends on both parallel steps
		final := dag.Steps[4]
		assert.Equal(t, "final", final.Name)
		assert.Contains(t, final.Depends, "parallel1")
		assert.Contains(t, final.Depends, "parallel2")
	})

	t.Run("OnlyParallelSteps", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - 
    - run: echo "parallel 1"
    - run: echo "parallel 2"
    - run: echo "parallel 3"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Len(t, dag.Steps, 3)

		// All steps should have no dependencies (first group)
		assert.Equal(t, "cmd_1", dag.Steps[0].Name)
		// Note: Due to the way dependencies are handled, these may have dependencies on each other
		// The important thing is they work in parallel since they don't have external dependencies

		assert.Equal(t, "cmd_2", dag.Steps[1].Name)
		assert.Equal(t, "cmd_3", dag.Steps[2].Name)
	})
	t.Run("ConsequentParallelSteps", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - 
    - run: echo "parallel 1"
    - run: echo "parallel 2"
  - 
    - run: echo "parallel 3"
    - run: echo "parallel 4"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Len(t, dag.Steps, 4)

		assert.Equal(t, "cmd_1", dag.Steps[0].Name)
		assert.Equal(t, "cmd_2", dag.Steps[1].Name)

		assert.Equal(t, "cmd_3", dag.Steps[2].Name)
		assert.Contains(t, dag.Steps[2].Depends, "cmd_1")
		assert.Contains(t, dag.Steps[2].Depends, "cmd_2")

		assert.Equal(t, "cmd_4", dag.Steps[3].Name)
		assert.Contains(t, dag.Steps[3].Depends, "cmd_1")
		assert.Contains(t, dag.Steps[3].Depends, "cmd_2")
	})
}

func TestShorthandCommandSyntax(t *testing.T) {
	t.Parallel()

	t.Run("SimpleRunCommands", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run: echo "hello"
  - run: ls -la
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Len(t, dag.Steps, 2)

		// First step
		require.Len(t, dag.Steps[0].Commands, 1)
		assert.Equal(t, "echo \"hello\"", dag.Steps[0].Commands[0].CmdWithArgs)
		assert.Equal(t, "echo", dag.Steps[0].Commands[0].Command)
		assert.Equal(t, []string{"hello"}, dag.Steps[0].Commands[0].Args)
		assert.Equal(t, "cmd_1", dag.Steps[0].Name) // Auto-generated name

		// Second step
		require.Len(t, dag.Steps[1].Commands, 1)
		assert.Equal(t, "ls -la", dag.Steps[1].Commands[0].CmdWithArgs)
		assert.Equal(t, "ls", dag.Steps[1].Commands[0].Command)
		assert.Equal(t, []string{"-la"}, dag.Steps[1].Commands[0].Args)
		assert.Equal(t, "cmd_2", dag.Steps[1].Name) // Auto-generated name
	})

	t.Run("MixedRunAndStandardSyntax", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run: echo "starting"
  - name: build
    run: make build
    env:
      DEBUG: "true"
  - run: ls -la
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Len(t, dag.Steps, 3)

		// First step (shorthand)
		require.Len(t, dag.Steps[0].Commands, 1)
		assert.Equal(t, "echo \"starting\"", dag.Steps[0].Commands[0].CmdWithArgs)
		assert.Equal(t, "cmd_1", dag.Steps[0].Name)

		// Second step (standard)
		require.Len(t, dag.Steps[1].Commands, 1)
		assert.Equal(t, "make build", dag.Steps[1].Commands[0].CmdWithArgs)
		assert.Equal(t, "build", dag.Steps[1].Name)
		assert.Contains(t, dag.Steps[1].Env, "DEBUG=true")

		// Third step (shorthand)
		require.Len(t, dag.Steps[2].Commands, 1)
		assert.Equal(t, "ls -la", dag.Steps[2].Commands[0].CmdWithArgs)
		assert.Equal(t, "cmd_3", dag.Steps[2].Name)
	})
}

func TestOptionalStepNames(t *testing.T) {
	t.Parallel()

	t.Run("AutoGenerateNames", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run: echo "hello"
  - run: npm test
  - run: go build
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 3)
		assert.Equal(t, "cmd_1", th.Steps[0].Name)
		assert.Equal(t, "cmd_2", th.Steps[1].Name)
		assert.Equal(t, "cmd_3", th.Steps[2].Name)
	})

	t.Run("MixedExplicitAndGenerated", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - run: setup.sh
  - name: build
    run: make all
  - run: test.sh
    depends: build
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 3)
		assert.Equal(t, "cmd_1", th.Steps[0].Name)
		assert.Equal(t, "build", th.Steps[1].Name)
		assert.Equal(t, "cmd_3", th.Steps[2].Name)
	})

	t.Run("HandleNameConflicts", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run: echo "first"
  - name: cmd_2
    run: echo "explicit"
  - run: echo "third"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 3)
		assert.Equal(t, "cmd_1", th.Steps[0].Name)
		assert.Equal(t, "cmd_2", th.Steps[1].Name)
		assert.Equal(t, "cmd_3", th.Steps[2].Name)
	})

	t.Run("DependenciesWithGeneratedNames", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - git pull
  - run: npm install
    depends: cmd_1
  - run: npm test
    depends: cmd_2
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 3)
		assert.Equal(t, "cmd_1", th.Steps[0].Name)
		assert.Equal(t, "cmd_2", th.Steps[1].Name)
		assert.Equal(t, "cmd_3", th.Steps[2].Name)

		// Check dependencies are correctly resolved
		assert.Equal(t, []string{"cmd_1"}, th.Steps[1].Depends)
		assert.Equal(t, []string{"cmd_2"}, th.Steps[2].Depends)
	})

	t.Run("OutputVariablesWithGeneratedNames", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - run: echo "v1.0.0"
    output: VERSION
  - run: echo "Building version ${VERSION}"
    depends: cmd_1
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 2)
		assert.Equal(t, "cmd_1", th.Steps[0].Name)
		assert.Equal(t, "cmd_2", th.Steps[1].Name)
		assert.Equal(t, "VERSION", th.Steps[0].Output)
		assert.Equal(t, []string{"cmd_1"}, th.Steps[1].Depends)
	})

	t.Run("TypeBasedNaming", func(t *testing.T) {
		t.Parallel()

		// Test different actions get appropriate generated names
		data := []byte(`
steps:
  - run: echo "command"
  - run: |
      echo "script content"
  - action: http.request
    with:
      method: GET
      url: https://example.com
  - action: dag.run
    with:
      dag: sub-dag
  - action: docker.run
    with:
      image: alpine
  - action: ssh.run
    with:
      command: uptime
      host: example.com
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 6)
		assert.Equal(t, "cmd_1", th.Steps[0].Name)
		assert.Equal(t, "script_2", th.Steps[1].Name)
		assert.Equal(t, "http_3", th.Steps[2].Name)
		assert.Equal(t, "dag_4", th.Steps[3].Name)
		assert.Equal(t, "docker_5", th.Steps[4].Name)
		assert.Equal(t, "ssh_6", th.Steps[5].Name)
	})

	t.Run("RunSyntaxChainDependencies", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - run: echo "setup"
  - run: echo "test"
  - run: echo "deploy"
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 3)
		assert.Equal(t, "cmd_1", th.Steps[0].Name)
		assert.Equal(t, "cmd_2", th.Steps[1].Name)
		assert.Equal(t, "cmd_3", th.Steps[2].Name)
		// In chain mode, sequential dependencies are implicit
		assert.Equal(t, []string{"cmd_1"}, th.Steps[1].Depends)
		assert.Equal(t, []string{"cmd_2"}, th.Steps[2].Depends)
	})

	t.Run("IDPromotedToName", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - id: fetch_data
    run: echo hi
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 1)
		assert.Equal(t, "fetch_data", th.Steps[0].Name)
		assert.Equal(t, "fetch_data", th.Steps[0].ID)
	})

	t.Run("ExplicitNameWinsOverID", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - id: build
    name: compile
    run: make build
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 1)
		assert.Equal(t, "compile", th.Steps[0].Name)
		assert.Equal(t, "build", th.Steps[0].ID)
	})

	t.Run("NoIDNoNameAutoGenerates", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - run: echo hi
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 1)
		assert.Equal(t, "cmd_1", th.Steps[0].Name)
	})

	t.Run("DependsOnPromotedID", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - id: extract
    run: echo extract
  - id: transform
    run: echo transform
    depends: [extract]
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 2)
		assert.Equal(t, "extract", th.Steps[0].Name)
		assert.Equal(t, "transform", th.Steps[1].Name)
		assert.Equal(t, []string{"extract"}, th.Steps[1].Depends)
	})

	t.Run("ChainTypeWithPromotedIDs", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: chain
steps:
  - id: step_a
    run: echo a
  - id: step_b
    run: echo b
  - id: step_c
    run: echo c
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 3)
		assert.Equal(t, "step_a", th.Steps[0].Name)
		assert.Equal(t, "step_b", th.Steps[1].Name)
		assert.Equal(t, "step_c", th.Steps[2].Name)
		assert.Equal(t, []string{"step_a"}, th.Steps[1].Depends)
		assert.Equal(t, []string{"step_b"}, th.Steps[2].Depends)
	})

	t.Run("PromotedIDDoesNotCollideWithAutoName", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
steps:
  - id: cmd_2
    run: echo first
  - run: echo second
  - run: echo third
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 3)
		assert.Equal(t, "cmd_2", th.Steps[0].Name)
		assert.Equal(t, "cmd_3", th.Steps[1].Name)
		assert.Equal(t, "cmd_4", th.Steps[2].Name)
	})

	t.Run("MixedIDExplicitAndAutoSteps", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - id: a
    run: echo a
  - name: B
    run: echo b
  - run: echo c
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		th := DAG{t: t, DAG: dag}

		require.Len(t, th.Steps, 3)
		assert.Equal(t, "a", th.Steps[0].Name)
		assert.Equal(t, "B", th.Steps[1].Name)
		assert.Equal(t, "cmd_3", th.Steps[2].Name)
	})

	t.Run("DuplicatePromotedIDsBuildError", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - id: same_id
    run: echo a
  - id: same_id
    run: echo b
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duplicate")
	})

	t.Run("PromotedIDConflictsWithExplicitName", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - name: deploy
    run: echo a
  - id: deploy
    run: echo b
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "step name must be unique")
	})
}

func TestStepIDValidation(t *testing.T) {
	t.Parallel()

	// Success test
	t.Run("ValidID", func(t *testing.T) {
		t.Parallel()
		data := []byte(`
steps:
  - name: step1
    id: valid_id
    run: echo test
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Equal(t, "valid_id", dag.Steps[0].ID)
	})

	// Error tests
	errorTests := []struct {
		name        string
		yaml        string
		errContains string
	}{
		{
			name: "InvalidIDFormat",
			yaml: `
steps:
  - name: step1
    id: 123invalid
    run: echo test
`,
			errContains: "invalid step ID format",
		},
		{
			name: "HyphenInID",
			yaml: `
steps:
  - name: step1
    id: my-step
    run: echo test
`,
			errContains: "invalid step ID format",
		},
		{
			name: "DuplicateIDs",
			yaml: `
steps:
  - name: step1
    id: myid
    run: echo test1
  - name: step2
    id: myid
    run: echo test2
`,
			errContains: "duplicate step ID",
		},
		{
			name: "IDConflictsWithStepName",
			yaml: `
steps:
  - name: step1
    id: step2
    run: echo test1
  - name: step2
    run: echo test2
`,
			errContains: "conflicts with another step's name",
		},
		{
			name: "NameConflictsWithStepID",
			yaml: `
steps:
  - name: step1
    id: myid
    run: echo test1
  - name: myid
    run: echo test2
`,
			errContains: "conflicts with another step's name",
		},
		{
			name: "ReservedWordID",
			yaml: `
steps:
  - name: step1
    id: env
    run: echo test
`,
			errContains: "reserved word",
		},
	}

	for _, tt := range errorTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.errContains)
		})
	}
}

func TestStepIDInDependencies(t *testing.T) {
	t.Parallel()

	t.Run("DependOnStepByID", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - name: step1
    id: first
    run: echo test1
  - name: step2
    depends: first
    run: echo test2
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)
		assert.Equal(t, "first", dag.Steps[0].ID)
		assert.Equal(t, []string{"step1"}, dag.Steps[1].Depends) // ID "first" resolved to name "step1"
	})

	t.Run("DependOnStepByNameWhenIDExists", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - name: step1
    id: first
    run: echo test1
  - name: step2
    depends: step1
    run: echo test2
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)
		assert.Equal(t, []string{"step1"}, dag.Steps[1].Depends)
	})

	t.Run("MultipleDependenciesWithIDs", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - name: step1
    id: first
    run: echo test1
  - name: step2
    id: second
    run: echo test2
  - name: step3
    depends:
      - first
      - second
    run: echo test3
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 3)
		assert.Equal(t, []string{"step1", "step2"}, dag.Steps[2].Depends) // IDs resolved to names
	})

	t.Run("MixOfIDAndNameDependencies", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
type: graph
steps:
  - name: step1
    id: first
    run: echo test1
  - name: step2
    run: echo test2
  - name: step3
    depends:
      - first
      - step2
    run: echo test3
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 3)
		assert.Equal(t, []string{"step1", "step2"}, dag.Steps[2].Depends) // ID "first" resolved to name "step1"
	})
}

func TestChainTypeWithStepIDs(t *testing.T) {
	t.Parallel()

	data := []byte(`
type: chain
steps:
  - name: step1
    id: s1
    run: echo first
  - name: step2
    id: s2
    run: echo second
  - name: step3
    run: echo third
`)
	dag, err := spec.LoadYAML(context.Background(), data)
	require.NoError(t, err)
	require.Len(t, dag.Steps, 3)

	// Verify IDs are preserved
	assert.Equal(t, "s1", dag.Steps[0].ID)
	assert.Equal(t, "s2", dag.Steps[1].ID)
	assert.Equal(t, "", dag.Steps[2].ID)

	// Verify chain dependencies were added
	assert.Empty(t, dag.Steps[0].Depends)
	assert.Equal(t, []string{"step1"}, dag.Steps[1].Depends)
	assert.Equal(t, []string{"step2"}, dag.Steps[2].Depends)
}

func TestResolveStepDependencies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		yaml     string
		expected map[string][]string // step name -> expected depends
	}{
		{
			name: "SingleIDDependency",
			yaml: `
type: graph
steps:
  - name: step-one
    id: s1
    run: echo "1"
  - name: step-two
    depends: s1
    run: echo "2"
`,
			expected: map[string][]string{
				"step-two": {"step-one"},
			},
		},
		{
			name: "MultipleIDDependencies",
			yaml: `
type: graph
steps:
  - name: step-one
    id: s1
    run: echo "1"
  - name: step-two
    id: s2
    run: echo "2"
  - name: step-three
    depends:
      - s1
      - s2
    run: echo "3"
`,
			expected: map[string][]string{
				"step-three": {"step-one", "step-two"},
			},
		},
		{
			name: "MixedIDAndNameDependencies",
			yaml: `
type: graph
steps:
  - name: step-one
    id: s1
    run: echo "1"
  - name: step-two
    run: echo "2"
  - name: step-three
    depends:
      - s1
      - step-two
    run: echo "3"
`,
			expected: map[string][]string{
				"step-three": {"step-one", "step-two"},
			},
		},
		{
			name: "NoIDDependencies",
			yaml: `
type: graph
steps:
  - name: step-one
    run: echo "1"
  - name: step-two
    depends: step-one
    run: echo "2"
`,
			expected: map[string][]string{
				"step-two": {"step-one"},
			},
		},
		{
			name: "IDSameAsName",
			yaml: `
type: graph
steps:
  - name: step_one
    id: step_one
    run: echo "1"
  - name: step_two
    depends: step_one
    run: echo "2"
`,
			expected: map[string][]string{
				"step_two": {"step_one"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			dag, err := spec.LoadYAML(ctx, []byte(tt.yaml))
			require.NoError(t, err)

			// Check that dependencies were resolved correctly
			for _, step := range dag.Steps {
				if expectedDeps, exists := tt.expected[step.Name]; exists {
					assert.Equal(t, expectedDeps, step.Depends,
						"Step %s dependencies should be resolved correctly", step.Name)
				}
			}
		})
	}
}

func TestResolveStepDependencies_Errors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		yaml        string
		expectedErr string
	}{
		{
			name: "DependencyOnNonExistentID",
			yaml: `
type: graph
steps:
  - name: step-one
    run: echo "1"
  - name: step-two
    depends: nonexistent
    run: echo "2"
`,
			expectedErr: "", // This should be caught by dependency validation, not ID resolution
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			_, err := spec.LoadYAML(ctx, []byte(tt.yaml))
			if tt.expectedErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.expectedErr)
			} else {
				// Some tests expect no error from ID resolution
				// but might fail in other validation steps
				_ = err
			}
		})
	}
}

func TestContainer(t *testing.T) {
	t.Parallel()

	// Basic container tests
	basicTests := []struct {
		name           string
		yaml           string
		wantImage      string
		wantName       string
		wantPullPolicy ir.PullPolicy
		wantNil        bool
		wantEnv        []string
	}{
		{
			name: "BasicContainer",
			yaml: `
container:
  image: python:3.11-slim
  pull_policy: always
steps:
  - name: step1
    run: python script.py
`,
			wantImage:      "python:3.11-slim",
			wantPullPolicy: ir.PullPolicyAlways,
		},
		{
			name: "ContainerWithName",
			yaml: `
container:
  name: my-dag-container
  image: alpine:latest
steps:
  - name: step1
    run: echo hello
`,
			wantImage: "alpine:latest",
			wantName:  "my-dag-container",
		},
		{
			name: "ContainerNameEmpty",
			yaml: `
container:
  image: alpine:latest
steps:
  - name: step1
    run: echo hello
`,
			wantImage: "alpine:latest",
			wantName:  "",
		},
		{
			name: "ContainerNameTrimmed",
			yaml: `
container:
  name: "  my-container  "
  image: alpine:latest
steps:
  - name: step1
    run: echo hello
`,
			wantImage: "alpine:latest",
			wantName:  "my-container",
		},
		{
			name: "ContainerEnvAsMap",
			yaml: `
container:
  image: alpine
  env:
    FOO: bar
    BAZ: qux
steps:
  - name: step1
    run: echo test
`,
			wantImage: "alpine",
			wantEnv:   []string{"FOO=bar", "BAZ=qux"},
		},
		{
			name: "ContainerEnvNullValues",
			yaml: `
container:
  image: alpine
  env:
    EMPTY:
    ANCHORED: &empty null
    ALIASED: *empty
    TEXT: "null"
steps:
  - run: echo test
`,
			wantImage: "alpine",
			wantEnv:   []string{"EMPTY=", "ANCHORED=", "ALIASED=", "TEXT=null"},
		},
		{
			name: "ContainerWithoutPullPolicy",
			yaml: `
container:
  image: alpine
steps:
  - name: step1
    run: echo test
`,
			wantImage:      "alpine",
			wantPullPolicy: ir.PullPolicyMissing,
		},
		{
			name: "NoContainer",
			yaml: `
steps:
  - name: step1
    run: echo test
`,
			wantNil: true,
		},
	}

	for _, tt := range basicTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, dag.Container)
				return
			}
			require.NotNil(t, dag.Container)
			if tt.wantImage != "" {
				assert.Equal(t, tt.wantImage, dag.Container.Image)
			}
			if tt.wantName != "" || tt.name == "ContainerNameEmpty" {
				assert.Equal(t, tt.wantName, dag.Container.Name)
			}
			if tt.wantPullPolicy != 0 {
				assert.Equal(t, tt.wantPullPolicy, dag.Container.PullPolicy)
			}
			for _, env := range tt.wantEnv {
				assert.Contains(t, dag.Container.Env, env)
			}
		})
	}

	// Pull policy variations
	pullPolicyTests := []struct {
		name       string
		pullPolicy string
		expected   ir.PullPolicy
	}{
		{"Always", "always", ir.PullPolicyAlways},
		{"Never", "never", ir.PullPolicyNever},
		{"Missing", "missing", ir.PullPolicyMissing},
		{"Fallback", "fallback", ir.PullPolicyFallback},
		{"TrueString", "true", ir.PullPolicyAlways},
		{"FalseString", "false", ir.PullPolicyNever},
	}

	for _, tt := range pullPolicyTests {
		t.Run("PullPolicy"+tt.name, func(t *testing.T) {
			t.Parallel()
			yaml := `
container:
  image: alpine
  pull_policy: ` + tt.pullPolicy + `
steps:
  - name: step1
    run: echo test
`
			dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
			require.NoError(t, err)
			require.NotNil(t, dag.Container)
			assert.Equal(t, tt.expected, dag.Container.PullPolicy)
		})
	}

	// Exec mode tests (container as string or object with exec field)
	t.Run("ContainerStringForm", func(t *testing.T) {
		t.Parallel()
		yaml := `
container: my-running-container
steps:
  - name: step1
    run: echo test
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.NotNil(t, dag.Container)
		assert.Equal(t, "my-running-container", dag.Container.Exec)
		assert.Empty(t, dag.Container.Image)
		assert.True(t, dag.Container.IsExecMode())
	})

	t.Run("ContainerStringFormTrimmed", func(t *testing.T) {
		t.Parallel()
		yaml := `
container: "  my-container  "
steps:
  - name: step1
    run: echo test
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.NotNil(t, dag.Container)
		assert.Equal(t, "my-container", dag.Container.Exec)
	})

	t.Run("ContainerObjectExecForm", func(t *testing.T) {
		t.Parallel()
		yaml := `
container:
  exec: my-container
  user: root
  working_dir: /app
  env:
    - MY_VAR: value
steps:
  - name: step1
    run: echo test
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.NotNil(t, dag.Container)
		assert.Equal(t, "my-container", dag.Container.Exec)
		assert.Empty(t, dag.Container.Image)
		assert.Equal(t, "root", dag.Container.User)
		assert.Equal(t, "/app", dag.Container.WorkingDir)
		assert.Contains(t, dag.Container.Env, "MY_VAR=value")
		assert.True(t, dag.Container.IsExecMode())
	})

	t.Run("StepContainerStringForm", func(t *testing.T) {
		t.Parallel()
		yaml := `
steps:
  - name: step1
    container: my-step-container
    run: echo test
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.NotNil(t, dag.Steps[0].Container)
		assert.Equal(t, "my-step-container", dag.Steps[0].Container.Exec)
		assert.True(t, dag.Steps[0].Container.IsExecMode())
	})

	t.Run("StepContainerObjectExecForm", func(t *testing.T) {
		t.Parallel()
		yaml := `
steps:
  - name: step1
    container:
      exec: my-step-container
      user: nobody
      working_dir: /tmp
    run: echo test
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.NotNil(t, dag.Steps[0].Container)
		assert.Equal(t, "my-step-container", dag.Steps[0].Container.Exec)
		assert.Equal(t, "nobody", dag.Steps[0].Container.User)
		assert.Equal(t, "/tmp", dag.Steps[0].Container.WorkingDir)
		assert.True(t, dag.Steps[0].Container.IsExecMode())
	})

	t.Run("ContainerEnvFile", func(t *testing.T) {
		t.Parallel()
		yaml := `
container:
  image: alpine
  env_file: .env.dag
steps:
  - name: step1
    run: echo test
    container:
      image: alpine
      env_file:
        - .env.base
        - .env.local
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		assert.Equal(t, []string{".env.dag"}, dag.Container.EnvFile)
		assert.Equal(t, []string{".env.base", ".env.local"}, dag.Steps[0].Container.EnvFile)
	})

	// Error tests
	errorTests := []struct {
		name        string
		yaml        string
		errContains string
	}{
		{
			name: "InvalidPullPolicy",
			yaml: `
container:
  image: alpine
  pull_policy: invalid_policy
steps:
  - name: step1
    run: echo test
`,
			errContains: "failed to parse pull policy",
		},
		{
			name: "ContainerWithoutImage",
			yaml: `
container:
  pull_policy: always
  env:
    - FOO: bar
steps:
  - name: step1
    run: echo test
`,
			errContains: "either 'exec' or 'image' must be specified",
		},
		{
			name: "ContainerExecAndImageMutualExclusive",
			yaml: `
container:
  exec: my-container
  image: alpine:latest
steps:
  - name: step1
    run: echo test
`,
			errContains: "'exec' and 'image' are mutually exclusive",
		},
		{
			name: "ContainerExecWithInvalidVolumes",
			yaml: `
container:
  exec: my-container
  volumes:
    - /data:/data
steps:
  - name: step1
    run: echo test
`,
			errContains: "cannot be used with 'exec'",
		},
		{
			name: "ContainerExecWithInvalidPorts",
			yaml: `
container:
  exec: my-container
  ports:
    - "8080:80"
steps:
  - name: step1
    run: echo test
`,
			errContains: "cannot be used with 'exec'",
		},
		{
			name: "ContainerExecWithInvalidNetwork",
			yaml: `
container:
  exec: my-container
  network: bridge
steps:
  - name: step1
    run: echo test
`,
			errContains: "cannot be used with 'exec'",
		},
		{
			name: "ContainerExecWithInvalidPullPolicy",
			yaml: `
container:
  exec: my-container
  pull_policy: always
steps:
  - name: step1
    run: echo test
`,
			errContains: "cannot be used with 'exec'",
		},
		{
			name: "ContainerStringFormEmpty",
			yaml: `
container: "   "
steps:
  - name: step1
    run: echo test
`,
			errContains: "container name cannot be empty",
		},
		{
			name: "StepContainerExecAndImageMutualExclusive",
			yaml: `
steps:
  - name: step1
    container:
      exec: my-container
      image: alpine:latest
    run: echo test
`,
			errContains: "'exec' and 'image' are mutually exclusive",
		},
	}

	for _, tt := range errorTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.errContains)
		})
	}

	// Complex container with all fields (separate due to many assertions)
	t.Run("ContainerWithAllFields", func(t *testing.T) {
		t.Parallel()
		yaml := `
container:
  image: node:18-alpine
  pull_policy: missing
  env:
    - NODE_ENV: production
    - API_KEY: secret123
  volumes:
    - /data:/data:ro
    - /output:/output:rw
  user: "1000:1000"
  working_dir: /app
  platform: linux/amd64
  ports:
    - "8080:8080"
    - "9090:9090"
  network: bridge
  keep_container: true
steps:
  - name: step1
    run: node app.js
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.NotNil(t, dag.Container)
		assert.Equal(t, "node:18-alpine", dag.Container.Image)
		assert.Equal(t, ir.PullPolicyMissing, dag.Container.PullPolicy)
		assert.Contains(t, dag.Container.Env, "NODE_ENV=production")
		assert.Contains(t, dag.Container.Env, "API_KEY=secret123")
		assert.Equal(t, []string{"/data:/data:ro", "/output:/output:rw"}, dag.Container.Volumes)
		assert.Equal(t, "1000:1000", dag.Container.User)
		assert.Equal(t, "/app", dag.Container.GetWorkingDir())
		assert.Equal(t, "linux/amd64", dag.Container.Platform)
		assert.Equal(t, []string{"8080:8080", "9090:9090"}, dag.Container.Ports)
		assert.Equal(t, "bridge", dag.Container.Network)
		assert.True(t, dag.Container.KeepContainer)
	})
}

func TestContainerExecutorIntegration(t *testing.T) {
	t.Run("StepInheritsContainerExecutor", func(t *testing.T) {
		yaml := `
container:
  image: python:3.11-slim
steps:
  - name: step1
    run: python script.py
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		// Step should have docker executor type when DAG has container
		assert.Equal(t, "container", dag.Steps[0].ExecutorConfig.Type)
	})

	t.Run("LegacyExplicitExecutorOverridesContainer", func(t *testing.T) {
		yaml := `
container:
  image: python:3.11-slim
steps:
  - name: step1
    command: echo test
    type: shell
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		// Explicit type should override DAG-level container
		assert.Equal(t, "shell", dag.Steps[0].ExecutorConfig.Type)
	})

	t.Run("NoContainerNoExecutor", func(t *testing.T) {
		yaml := `
steps:
  - name: step1
    run: echo test
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		// No container and no executor means default (empty) executor
		assert.Equal(t, "", dag.Steps[0].ExecutorConfig.Type)
	})

	t.Run("StepWithDockerExecutorConfig", func(t *testing.T) {
		yaml := `
container:
  image: node:18-alpine
steps:
  - name: step1
    action: docker.run
    with:
      image: python:3.11
      command: node app.js
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		// Step-level docker config should override DAG container
		assert.Equal(t, "docker", dag.Steps[0].ExecutorConfig.Type)
		assert.Equal(t, "python:3.11", dag.Steps[0].ExecutorConfig.Config["image"])
	})

	t.Run("MultipleStepsWithContainerAndLegacyShellOverride", func(t *testing.T) {
		yaml := `
container:
  image: alpine:latest
steps:
  - name: step1
    run: echo "step 1"
  - name: step2
    command: echo "step 2"
    type: shell
  - name: step3
    run: echo "step 3"
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 3)

		// Step 1 and 3 should inherit docker executor
		assert.Equal(t, "container", dag.Steps[0].ExecutorConfig.Type)
		assert.Equal(t, "shell", dag.Steps[1].ExecutorConfig.Type)
		assert.Equal(t, "container", dag.Steps[2].ExecutorConfig.Type)
	})
}

func TestSSHInheritance(t *testing.T) {
	t.Run("StepInheritsSSHFromDAG", func(t *testing.T) {
		yaml := `
ssh:
  user: testuser
  host: example.com
  key: ~/.ssh/id_rsa
steps:
  - name: step1
    run: echo hello
  - name: step2
    run: ls -la
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)

		// Both steps should inherit SSH executor
		for _, step := range dag.Steps {
			assert.Equal(t, "ssh", step.ExecutorConfig.Type)
		}
	})

	t.Run("StepOverridesSSHConfigWithLegacyCommandStep", func(t *testing.T) {
		yaml := `
ssh:
  user: defaultuser
  host: default.com
  key: ~/.ssh/default_key
steps:
  - name: step1
    action: ssh.run
    with:
      command: echo hello
      user: overrideuser
      ip: override.com
  - name: step2
    type: command
    command: echo world
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)

		// Step 1 should have overridden values
		step1 := dag.Steps[0]
		assert.Equal(t, "ssh", step1.ExecutorConfig.Type)

		// Step 2 should use command executor
		step2 := dag.Steps[1]
		assert.Equal(t, "command", step2.ExecutorConfig.Type)
	})
}

func TestSFTPStepsCarryOnlyTransferConfig(t *testing.T) {
	// sftp.* steps must not embed DAG-level ssh settings; the executor config
	// carries only transfer fields so the runtime falls back to the DAG-level
	// SSH client. Connection keys in `with` remain as an explicit override.
	yaml := `
ssh:
  user: testuser
  host: example.com
  key: ~/.ssh/id_rsa
steps:
  - name: upload
    action: sftp.upload
    with:
      source: /local/file
      destination: /remote/file
  - name: download
    action: sftp.download
    with:
      source: /remote/file
      destination: /local/file
      host: override.example.com
`
	ctx := context.Background()
	dag, err := spec.LoadYAML(ctx, []byte(yaml))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 2)

	upload := dag.Steps[0]
	assert.Equal(t, "sftp", upload.ExecutorConfig.Type)
	assert.Equal(t, map[string]any{
		"direction":   "upload",
		"source":      "/local/file",
		"destination": "/remote/file",
	}, upload.ExecutorConfig.Config)

	download := dag.Steps[1]
	assert.Equal(t, "sftp", download.ExecutorConfig.Type)
	assert.Equal(t, map[string]any{
		"direction":   "download",
		"source":      "/remote/file",
		"destination": "/local/file",
		"host":        "override.example.com",
	}, download.ExecutorConfig.Config)
}

func TestRedisInheritance(t *testing.T) {
	t.Run("StepInheritsRedisFromDAG", func(t *testing.T) {
		yaml := `
redis:
  url: redis://localhost:6379
  password: secret
steps:
  - name: step1
    action: redis.ping
  - name: step2
    action: redis.get
    with:
      key: mykey
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)

		// Both steps should inherit Redis config
		for _, step := range dag.Steps {
			assert.Equal(t, "redis", step.ExecutorConfig.Type)
			assert.Equal(t, "redis://localhost:6379", step.ExecutorConfig.Config["url"])
			assert.Equal(t, "secret", step.ExecutorConfig.Config["password"])
		}

		// Step 1 should have PING command
		assert.Equal(t, "PING", dag.Steps[0].ExecutorConfig.Config["command"])

		// Step 2 should have GET command with key
		assert.Equal(t, "GET", dag.Steps[1].ExecutorConfig.Config["command"])
		assert.Equal(t, "mykey", dag.Steps[1].ExecutorConfig.Config["key"])
	})

	t.Run("StepOverridesRedisConfig", func(t *testing.T) {
		yaml := `
redis:
  url: redis://default:6379
  db: 0
steps:
  - name: step1
    action: redis.ping
    with:
      db: 1
  - name: step2
    action: redis.get
    with:
      key: mykey
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)

		// Step 1 should override db but inherit url
		step1 := dag.Steps[0]
		assert.Equal(t, "redis", step1.ExecutorConfig.Type)
		assert.Equal(t, "redis://default:6379", step1.ExecutorConfig.Config["url"])
		// YAML may parse the db as different int types, so compare using interface conversion
		assert.EqualValues(t, 1, step1.ExecutorConfig.Config["db"]) // Overridden

		// Step 2 should inherit all from DAG
		step2 := dag.Steps[1]
		assert.Equal(t, "redis", step2.ExecutorConfig.Type)
		assert.Equal(t, "redis://default:6379", step2.ExecutorConfig.Config["url"])
		// db should NOT be set because it's 0 (zero value) at DAG level
	})

	t.Run("RedisTypeInferenceFromDAG", func(t *testing.T) {
		yaml := `
redis:
  host: localhost
  port: 6379
steps:
  - name: step1
    action: redis.ping
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		// Type should be inferred as redis from DAG-level config
		assert.Equal(t, "redis", dag.Steps[0].ExecutorConfig.Type)
		assert.Equal(t, "localhost", dag.Steps[0].ExecutorConfig.Config["host"])
		assert.Equal(t, 6379, dag.Steps[0].ExecutorConfig.Config["port"])
	})

	t.Run("LegacyConfigInfersRedis", func(t *testing.T) {
		dag, err := spec.LoadYAML(t.Context(), []byte(`
redis:
  host: localhost
steps:
  - name: step1
    config:
      command: PING
`))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Equal(t, "redis", dag.Steps[0].ExecutorConfig.Type)
		assert.Equal(t, "localhost", dag.Steps[0].ExecutorConfig.Config["host"])
	})

	// Root redis settings only give Redis steps their connection.
	t.Run("CommandStepsIgnoreDAGRedis", func(t *testing.T) {
		for _, command := range []string{
			"run: echo hello",
			"run: |\n      echo hello\n      echo again",
			"command: echo hello",
			"script: echo hello",
			"exec: {command: echo, args: [hello]}",
			"action: exec\n    with: {command: echo, args: [hello]}",
		} {
			yaml := "redis:\n  host: localhost\nsteps:\n  - name: step1\n    " + command + "\n"
			dag, err := spec.LoadYAML(t.Context(), []byte(yaml))
			require.NoError(t, err, command)
			require.Len(t, dag.Steps, 1)
			assert.NotEqual(t, "redis", dag.Steps[0].ExecutorConfig.Type, command)
			assert.NotContains(t, dag.Steps[0].ExecutorConfig.Config, "host", command)
		}
	})

	t.Run("StepWithoutCommandIsRefused", func(t *testing.T) {
		_, err := spec.LoadYAML(t.Context(), []byte("redis:\n  host: localhost\nsteps:\n  - name: step1\n"))
		require.ErrorContains(t, err, "step command is required")
	})

	t.Run("LegacyExplicitTypeOverridesDAGRedis", func(t *testing.T) {
		yaml := `
redis:
  host: localhost
  port: 6379
steps:
  - name: step1
    type: command
    command: echo hello
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		// Explicit type should override DAG-level redis inference
		assert.Equal(t, "command", dag.Steps[0].ExecutorConfig.Type)
	})
}

func TestHarnessInheritance(t *testing.T) {
	t.Run("StepInheritsHarnessFromDAG", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
  model: sonnet
  bare: true
  fallback:
    - provider: codex
      full-auto: true
steps:
  - name: step1
    action: harness.run
    with:
      prompt: "Write tests"
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.NotNil(t, dag.Harness)
		require.Len(t, dag.Steps, 1)

		step := dag.Steps[0]
		assert.Equal(t, "harness", step.ExecutorConfig.Type)
		assert.Equal(t, "claude", step.ExecutorConfig.Config["provider"])
		assert.Equal(t, "sonnet", step.ExecutorConfig.Config["model"])
		assert.Equal(t, true, step.ExecutorConfig.Config["bare"])
		fallback := mustHarnessFallback(t, step.ExecutorConfig.Config["fallback"])
		require.Len(t, fallback, 1)
		assert.Equal(t, "codex", fallback[0]["provider"])
		assert.Equal(t, true, fallback[0]["full-auto"])
	})

	t.Run("StepOverridesPrimaryConfigAndInheritsFallback", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
  model: sonnet
  bare: true
  fallback:
    - provider: codex
      full-auto: true
steps:
  - name: step1
    action: harness.run
    with:
      prompt: "Fix bugs"
      model: opus
      effort: high
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		step := dag.Steps[0]

		assert.Equal(t, "claude", step.ExecutorConfig.Config["provider"])
		assert.Equal(t, "opus", step.ExecutorConfig.Config["model"])
		assert.Equal(t, "high", step.ExecutorConfig.Config["effort"])
		assert.Equal(t, true, step.ExecutorConfig.Config["bare"])

		fallback := mustHarnessFallback(t, step.ExecutorConfig.Config["fallback"])
		require.Len(t, fallback, 1)
		assert.Equal(t, "codex", fallback[0]["provider"])
	})

	t.Run("StepOverridesBuiltinFlagAliasesWithoutDuplicates", func(t *testing.T) {
		yaml := `
harness:
  provider: codex
  skip_git_repo_check: true
steps:
  - name: step1
    action: harness.run
    with:
      prompt: "Fix bugs"
      skip-git-repo-check: false
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		step := dag.Steps[0]

		assert.Equal(t, "codex", step.ExecutorConfig.Config["provider"])
		assert.Equal(t, false, step.ExecutorConfig.Config["skip-git-repo-check"])
		_, exists := step.ExecutorConfig.Config["skip_git_repo_check"]
		assert.False(t, exists)
	})

	t.Run("StepFallbackReplacesDAGFallback", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
  model: sonnet
  fallback:
    - provider: codex
      full-auto: true
steps:
  - name: step1
    action: harness.run
    with:
      prompt: "Generate docs"
      provider: copilot
      fallback:
        - provider: claude
          model: haiku
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		step := dag.Steps[0]

		assert.Equal(t, "copilot", step.ExecutorConfig.Config["provider"])
		fallback := mustHarnessFallback(t, step.ExecutorConfig.Config["fallback"])
		require.Len(t, fallback, 1)
		assert.Equal(t, "claude", fallback[0]["provider"])
		assert.Equal(t, "haiku", fallback[0]["model"])
	})

	t.Run("EmptyStepFallbackDisablesInheritedFallback", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
  fallback:
    - provider: codex
      full-auto: true
steps:
  - name: step1
    action: harness.run
    with:
      prompt: "No retries"
      fallback: []
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		step := dag.Steps[0]

		fallback := mustHarnessFallback(t, step.ExecutorConfig.Config["fallback"])
		assert.Empty(t, fallback)
	})

	t.Run("HarnessTypeInferenceFromDAG", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
  model: sonnet
steps:
  - name: step1
    action: harness.run
    with:
      prompt: "Write tests"
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		assert.Equal(t, "harness", dag.Steps[0].ExecutorConfig.Type)
		assert.Equal(t, "claude", dag.Steps[0].ExecutorConfig.Config["provider"])
		assert.Equal(t, "sonnet", dag.Steps[0].ExecutorConfig.Config["model"])
	})

	t.Run("RunStepKeepsLocalExecutor", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
  model: sonnet
steps:
  - name: prepare
    run: echo hello
  - name: step1
    action: harness.run
    with:
      prompt: "Write tests"
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)

		assert.Empty(t, dag.Steps[0].ExecutorConfig.Type)
		require.NotEmpty(t, dag.Steps[0].Commands)
		assert.Equal(t, "echo", dag.Steps[0].Commands[0].Command)
		assert.Equal(t, "harness", dag.Steps[1].ExecutorConfig.Type)
	})

	t.Run("PromptShapedCommandStepIsRejected", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
  model: sonnet
steps:
  - name: run_agent
    command: "Explain the main function in this project"
`
		_, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "action: harness.run")
		assert.Contains(t, err.Error(), "run:")
	})

	t.Run("PromptShapedCommandWithScriptIsRejected", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
steps:
  - command: "Review the repository"
    script: |
      summarize the current branch
`
		_, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "with.stdin")
	})

	t.Run("HarnessRunStdinMatchesTheLegacyScriptForm", func(t *testing.T) {
		legacy := `
harness:
  provider: claude
steps:
  - type: harness
    command: "Review the repository"
    script: |
      summarize the current branch
`
		migrated := `
harness:
  provider: claude
steps:
  - action: harness.run
    with:
      prompt: "Review the repository"
      stdin: |
        summarize the current branch
`
		legacyDAG, err := spec.LoadYAML(context.Background(), []byte(legacy))
		require.NoError(t, err)
		migratedDAG, err := spec.LoadYAML(context.Background(), []byte(migrated))
		require.NoError(t, err)

		require.Len(t, legacyDAG.Steps, 1)
		require.Len(t, migratedDAG.Steps, 1)
		assert.Equal(t, "harness", migratedDAG.Steps[0].ExecutorConfig.Type)
		assert.Equal(t, legacyDAG.Steps[0].Script, migratedDAG.Steps[0].Script)
		assert.Equal(t, legacyDAG.Steps[0].Commands, migratedDAG.Steps[0].Commands)
	})

	t.Run("ScriptOnlyStepKeepsLocalExecutor", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
steps:
  - script: |
      echo hello
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Empty(t, dag.Steps[0].ExecutorConfig.Type)
	})

	t.Run("PromptShapedCommandIsRejectedInMapFormAndHandlers", func(t *testing.T) {
		for name, yaml := range map[string]string{
			"map form": `
harness:
  provider: claude
steps:
  review:
    command: "Explain this codebase"
`,
			"handler": `
harness:
  provider: claude
handler_on:
  success:
    command: "Explain this codebase"
steps:
  - action: harness.run
    with:
      prompt: "Write tests"
`,
		} {
			t.Run(name, func(t *testing.T) {
				_, err := spec.LoadYAML(context.Background(), []byte(yaml))
				require.Error(t, err)
				assert.Contains(t, err.Error(), "action: harness.run")
			})
		}
	})

	t.Run("RunStepIsAcceptedInMapFormAndHandlers", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
handler_on:
  success:
    run: echo done
steps:
  review:
    run: echo hello
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Empty(t, dag.Steps[0].ExecutorConfig.Type)
		require.NotNil(t, dag.HandlerOn.Success)
		assert.Empty(t, dag.HandlerOn.Success.ExecutorConfig.Type)
	})

	t.Run("CommandStepKeepsDAGLevelTransport", func(t *testing.T) {
		yaml := `
container:
  image: alpine
harness:
  provider: claude
steps:
  - name: prepare
    command: echo hi
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Equal(t, "container", dag.Steps[0].ExecutorConfig.Type)
	})

	t.Run("ExecStepKeepsLocalExecutor", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
  model: sonnet
steps:
  - name: direct
    action: exec
    with:
      command: echo
      args: [hi]
  - name: legacy
    exec:
      command: echo
      args: [hi]
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)

		assert.Empty(t, dag.Steps[0].ExecutorConfig.Type)
		assert.Empty(t, dag.Steps[1].ExecutorConfig.Type)
	})

	t.Run("LegacyExplicitTypeOverridesDAGHarness", func(t *testing.T) {
		yaml := `
harness:
  provider: claude
  model: sonnet
steps:
  - name: step1
    type: command
    command: echo hello
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		assert.Equal(t, "command", dag.Steps[0].ExecutorConfig.Type)
		assert.Empty(t, dag.Steps[0].ExecutorConfig.Config)
	})

	t.Run("ParameterizedProviderBuilds", func(t *testing.T) {
		yaml := `
params:
  - PROVIDER: claude
harness:
  provider: "${PROVIDER}"
  model: sonnet
  fallback:
    - provider: "${PROVIDER}"
      model: haiku
steps:
  - name: step1
    action: harness.run
    with:
      prompt: "Analyze this codebase"
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		assert.Equal(t, "harness", dag.Steps[0].ExecutorConfig.Type)
		assert.Equal(t, "${PROVIDER}", dag.Steps[0].ExecutorConfig.Config["provider"])
		fallback := mustHarnessFallback(t, dag.Steps[0].ExecutorConfig.Config["fallback"])
		require.Len(t, fallback, 1)
		assert.Equal(t, "${PROVIDER}", fallback[0]["provider"])
	})

	t.Run("StepUsesCustomHarnessFromRegistry", func(t *testing.T) {
		yaml := `
harnesses:
  gemini:
    binary: custom-gemini
    prefix_args: ["run"]
    prompt_mode: flag
    prompt_flag: --prompt
harness:
  provider: gemini
steps:
  - name: step1
    action: harness.run
    with:
      prompt: "Review this repository"
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		require.NotNil(t, dag.Harnesses)
		require.Contains(t, dag.Harnesses, "gemini")

		assert.Equal(t, "harness", dag.Steps[0].ExecutorConfig.Type)
		assert.Equal(t, "gemini", dag.Steps[0].ExecutorConfig.Config["provider"])
		assert.Equal(t, "custom-gemini", dag.Harnesses["gemini"].Binary)
		assert.Equal(t, []string{"run"}, dag.Harnesses["gemini"].PrefixArgs)
	})

	t.Run("HarnessRunAcceptsStepContainer", func(t *testing.T) {
		yaml := `
steps:
  - name: review
    action: harness.run
    container:
      image: localhost/reviewer-claude:latest
      volumes:
        - ./src:/src:ro
    with:
      prompt: "Review this repository"
      provider: claude
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		step := dag.Steps[0]
		assert.Equal(t, "harness", step.ExecutorConfig.Type)
		require.NotNil(t, step.Container)
		assert.Equal(t, "localhost/reviewer-claude:latest", step.Container.Image)
		assert.Equal(t, []string{"./src:/src:ro"}, step.Container.Volumes)
	})

	t.Run("UnknownCustomHarnessProviderFailsBuild", func(t *testing.T) {
		yaml := `
steps:
  - name: step1
    action: harness.run
    with:
      prompt: "Review this repository"
      provider: missing
`
		_, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.Error(t, err)
		assert.Contains(t, err.Error(), `unknown provider "missing"`)
	})

	t.Run("CustomHarnessShadowsBuiltinWithoutFlagNormalization", func(t *testing.T) {
		yaml := `
harnesses:
  codex:
    binary: custom-codex
harness:
  provider: codex
  custom_flag: inherited
steps:
  - action: harness.run
    with:
      prompt: "Review this repository"
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Equal(t, "custom-codex", dag.Harnesses["codex"].Binary)
		assert.Equal(t, "inherited", dag.Steps[0].ExecutorConfig.Config["custom_flag"])
		_, normalized := dag.Steps[0].ExecutorConfig.Config["custom-flag"]
		assert.False(t, normalized)
	})

	t.Run("PromptFlagOutsideFlagModeFailsBuild", func(t *testing.T) {
		yaml := `
harnesses:
  gemini:
    binary: gemini
    prompt_mode: stdin
    prompt_flag: --prompt
steps:
  - run: "Review this repository"
    with:
      provider: gemini
`
		_, err := spec.LoadYAML(context.Background(), []byte(yaml))
		require.Error(t, err)
		assert.Contains(t, err.Error(), `prompt_flag is only valid when prompt_mode is flag`)
	})
}

// A harness.run step of claude takes mcp_servers: the entries become the
// step's MCP servers and never a CLI flag. A provider given by a reference is
// checked when the step starts.
func TestHarnessMCPServers(t *testing.T) {
	t.Parallel()

	for name, provider := range map[string]string{"Claude": "claude", "ProviderReference": "${PROVIDER}"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte(`
params:
  - PROVIDER: claude
steps:
  - action: harness.run
    with:
      provider: "`+provider+`"
      prompt: Review this repository
      mcp_servers:
        - docs
        - connection: tracker
          tools: [search]
          unattended: [search]
`))
			require.NoError(t, err)
			step := dag.Steps[0]
			want := []ir.MCPServer{
				{Connection: "docs"},
				{Connection: "tracker", Tools: []string{"search"}, Unattended: []string{"search"}},
			}
			assert.Equal(t, want, step.HarnessMCPServers)
			assert.Equal(t, want, step.MCPServers())
			assert.NotContains(t, step.ExecutorConfig.Config, "mcp_servers")
		})
	}
}

// A harness.run step takes mcp_servers for a local ACP agent, and the options
// of the agent stay its own.
func TestHarnessMCPServersLocalACP(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
harnesses:
  local:
    protocol: acp
    binary: adapter
steps:
  - action: harness.run
    with:
      provider: local
      prompt: Review this repository
      acp_permission: deny
      mcp_servers: [docs]
`))
	require.NoError(t, err)
	assert.Equal(t, []ir.MCPServer{{Connection: "docs"}}, dag.Steps[0].HarnessMCPServers)
}

// A child handler that overrides a base handler with mcp_servers keeps the
// base list when it has no key, and replaces it with its own list, an empty
// one included.
func TestHarnessMCPServersInheritedHandler(t *testing.T) {
	t.Parallel()

	const base = `
handler_on:
  exit:
    action: harness.run
    with:
      provider: claude
      prompt: Summarize the run
      mcp_servers: [github]
`
	for name, tc := range map[string]struct {
		servers string
		want    []ir.MCPServer
	}{
		"Inherited": {want: []ir.MCPServer{{Connection: "github"}}},
		"Own":       {servers: "      mcp_servers: [docs]\n", want: []ir.MCPServer{{Connection: "docs"}}},
		"Cleared":   {servers: "      mcp_servers: []\n", want: []ir.MCPServer{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			child := "handler_on:\n  exit:\n    action: harness.run\n    with:\n      provider: claude\n      prompt: Report\n" +
				tc.servers + "steps:\n  - run: echo done\n"
			dag, err := spec.Load(context.Background(), createTempYAMLFile(t, child), spec.WithBaseConfig(createTempYAMLFile(t, base)))
			require.NoError(t, err)
			require.NotNil(t, dag.HandlerOn.Exit)
			assert.Equal(t, tc.want, dag.HandlerOn.Exit.HarnessMCPServers)
		})
	}
}

// TestHarnessMCPServersRefused covers each attempt of a harness.run step with
// mcp_servers that cannot reach the MCP gateway, or could change the CLI's
// MCP servers or tool permissions, and mcp_servers outside the step itself.
// The inherited values hold a dummy credential that the error must not
// print.
func TestHarnessMCPServersRefused(t *testing.T) {
	t.Parallel()

	const secret = "dummy-secret"
	tests := []struct {
		name  string
		yaml  string
		field string
		want  string
	}{
		{
			name:  "NoAdapter",
			field: "with.provider",
			want:  `harness provider "amp" cannot use mcp_servers: Dagu has no MCP adapter for amp`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: amp
      prompt: Review this repository
      mcp_servers: [github]
`,
		},
		{
			name:  "CustomHarnessOptionFlag",
			field: "with.provider",
			want:  `harness provider "gemini" cannot use mcp_servers: Dagu has no MCP adapter for gemini`,
			yaml: `
harnesses:
  gemini:
    binary: gemini
    option_flags:
      mcp_servers: --allowed-mcp-server-names
steps:
  - action: harness.run
    with:
      provider: gemini
      prompt: Review this repository
      mcp_servers: [github]
`,
		},
		{
			name:  "RemoteACP",
			field: "with.provider",
			want:  `a remote ACP agent cannot reach the MCP gateway`,
			yaml: `
harnesses:
  remote:
    protocol: acp
    transport: websocket
    url: wss://agent.example.com/acp
    cwd: /work
steps:
  - action: harness.run
    with:
      provider: remote
      prompt: Review this repository
      mcp_servers: [github]
`,
		},
		{
			name:  "FallbackWithoutAdapter",
			field: "with.fallback[0].provider",
			want:  `harness provider "codex" cannot use mcp_servers in this version of Dagu yet`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      mcp_servers: [github]
      fallback:
        - provider: codex
`,
		},
		{
			name:  "Container",
			field: "container",
			want:  ir.ErrHarnessMCPContainer.Error(),
			yaml: `
steps:
  - action: harness.run
    container: {image: alpine}
    with:
      provider: claude
      prompt: Review this repository
      mcp_servers: [github]
`,
		},
		{
			name:  "AllowedToolsSnakeCase",
			field: "with.allowed_tools",
			want:  `option_conflict: option "allowed_tools"`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      allowed_tools: Bash
      mcp_servers: [github]
`,
		},
		{
			name:  "AllowedToolsCamelCase",
			field: "with.allowedTools",
			want:  `option_conflict: option "allowedTools"`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      allowedTools: Bash
      mcp_servers: [github]
`,
		},
		{
			name:  "MCPConfigWithValue",
			field: "with.--mcp-config=x",
			want:  `option_conflict: option "--mcp-config=x"`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      "--mcp-config=x": true
      mcp_servers: [github]
`,
		},
		{
			name:  "EndOfOptions",
			field: "with.--",
			want:  `option_conflict: option "--"`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      "--": true
      mcp_servers: [github]
`,
		},
		{
			name:  "SwitchValue",
			field: "with.fallback[0].add-dir",
			want:  `option_conflict: a value of option "add-dir" starts with "-"`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      mcp_servers: [github]
      fallback:
        - provider: claude
          add-dir: [src, --dangerously-skip-permissions]
`,
		},
		{
			name:  "InheritedOption",
			field: "with.strict-mcp-config",
			want:  `option_conflict: option "strict-mcp-config"`,
			yaml: `
harness:
  provider: claude
  strict-mcp-config: false
steps:
  - action: harness.run
    with:
      prompt: Review this repository
      mcp_servers: [github]
`,
		},
		{
			name:  "FallbackOption",
			field: "with.fallback[0].permission_prompt_tool",
			want:  `option_conflict: option "permission_prompt_tool"`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      mcp_servers: [github]
      fallback:
        - provider: claude
          permission_prompt_tool: mcp__other__approve
`,
		},
		{
			name:  "ArgsOption",
			field: "with.args",
			want:  `option_conflict: option "--mcp-config"`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      args: ["--mcp-config=dummy-secret"]
      mcp_servers: [github]
`,
		},
		{
			name:  "ArgsShortOption",
			field: "with.args",
			want:  `short option "-x"`,
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      args: ["-xdummy-secret"]
      mcp_servers: [github]
`,
		},
		{
			name:  "InStepFallback",
			field: "with.fallback[0].mcp_servers",
			want:  "declare mcp_servers on the harness.run step itself",
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      fallback:
        - provider: claude
          mcp_servers: [github]
`,
		},
		{
			name:  "InheritedFromDAGHarness",
			field: "with.mcp_servers",
			want:  "declare mcp_servers on the harness.run step itself",
			yaml: `
harness:
  provider: claude
  api-key: dummy-secret
  mcp_servers:
    - url: https://mcp.example.com
      headers: {Authorization: Bearer dummy-secret}
steps:
  - action: harness.run
    with:
      prompt: Review this repository
`,
		},
		{
			name:  "InheritedFallback",
			field: "with.fallback[0].mcp_servers",
			want:  "declare mcp_servers on the harness.run step itself",
			yaml: `
harness:
  provider: claude
  fallback:
    - provider: claude
      api-key: dummy-secret
      mcp_servers:
        - url: https://mcp.example.com
          headers: {Authorization: Bearer dummy-secret}
steps:
  - action: harness.run
    with:
      prompt: Review this repository
`,
		},
		{
			name:  "Null",
			field: "with.mcp_servers",
			want:  "mcp_servers must be a list of entries, got null",
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review this repository
      mcp_servers:
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.Contains(t, err.Error(), tt.field)
			assert.NotContains(t, err.Error(), secret)
		})
	}

	// Only the steps and handlers that the concrete DAG keeps are refused: a
	// base harness action that the child replaces, or a base handler that a
	// sub-DAG run skips, does not stop it.
	const base = `
harness:
  provider: claude
  mcp_servers: [github]
handler_on:
  exit:
    action: harness.run
    with:
      prompt: Summarize the run
steps:
  - action: harness.run
    with:
      prompt: Review this repository
`
	commandOnly := `
steps:
  - run: echo hello
`
	baseTests := []struct {
		name  string
		child string
		opts  []spec.LoadOption
		field string
	}{
		{
			name:  "BaseActionsDiscarded",
			child: commandOnly,
			opts:  []spec.LoadOption{spec.WithSkipBaseHandlers()},
		},
		{
			name:  "BaseStepRetained",
			child: "description: inherits the base steps\n",
			opts:  []spec.LoadOption{spec.WithSkipBaseHandlers()},
			field: ".with.mcp_servers",
		},
		{
			name:  "BaseHandlerRetained",
			child: commandOnly,
			field: "handler_on.exit.with.mcp_servers",
		},
	}
	for _, tt := range baseTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := append([]spec.LoadOption{spec.WithBaseConfig(createTempYAMLFile(t, base))}, tt.opts...)
			_, err := spec.Load(context.Background(), createTempYAMLFile(t, tt.child), opts...)
			if tt.field == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), "declare mcp_servers on the harness.run step itself")
			assert.Contains(t, err.Error(), tt.field)
		})
	}

	// Only the reserved spelling is the key: mcp-servers stays the author's
	// own CLI flag, as does a key that option_flags maps.
	t.Run("RawFlagSpellingsLoad", func(t *testing.T) {
		t.Parallel()

		dag, err := spec.LoadYAML(context.Background(), []byte(`
harnesses:
  team-agent:
    binary: team-agent
    option_flags:
      mcp-servers: --tag
harness:
  provider: claude
  mcp-servers: inherited
steps:
  - action: harness.run
    with:
      prompt: Review this repository
  - action: harness.run
    with:
      provider: team-agent
      prompt: Review this repository
      mcp-servers: release
`))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)
		assert.Equal(t, "inherited", dag.Steps[0].ExecutorConfig.Config["mcp-servers"])
		assert.Equal(t, "release", dag.Steps[1].ExecutorConfig.Config["mcp-servers"])
	})
}

func mustHarnessFallback(t *testing.T, value any) []map[string]any {
	t.Helper()

	switch v := value.(type) {
	case []map[string]any:
		return v
	case []any:
		ret := make([]map[string]any, len(v))
		for i := range v {
			item, ok := v[i].(map[string]any)
			require.True(t, ok, "fallback[%d] should be a map[string]any", i)
			ret[i] = item
		}
		return ret
	default:
		t.Fatalf("unexpected fallback type %T", value)
		return nil
	}
}

func TestStepLevelEnv(t *testing.T) {
	t.Run("BasicStepEnv", func(t *testing.T) {
		yaml := `
steps:
  - name: step1
    run: echo $STEP_VAR
    env:
      - STEP_VAR: step_value
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Equal(t, []string{"STEP_VAR=step_value"}, dag.Steps[0].Env)
	})

	t.Run("StepEnvOverridesDAGEnv", func(t *testing.T) {
		yaml := `
env:
  - SHARED_VAR: dag_value
  - DAG_ONLY: dag_only_value
steps:
  - name: step1
    run: echo $SHARED_VAR
    env:
      - SHARED_VAR: step_value
      - STEP_ONLY: step_only_value
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		// Check DAG-level env
		assert.Contains(t, dag.Env, "SHARED_VAR=dag_value")
		assert.Contains(t, dag.Env, "DAG_ONLY=dag_only_value")
		// Check step-level env
		assert.Contains(t, dag.Steps[0].Env, "SHARED_VAR=step_value")
		assert.Contains(t, dag.Steps[0].Env, "STEP_ONLY=step_only_value")
	})

	t.Run("StepEnvAsMap", func(t *testing.T) {
		yaml := `
steps:
  - name: step1
    run: echo test
    env:
      FOO: foo_value
      BAR: bar_value
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Contains(t, dag.Steps[0].Env, "FOO=foo_value")
		assert.Contains(t, dag.Steps[0].Env, "BAR=bar_value")
	})

	t.Run("StepEnvWithSubstitution", func(t *testing.T) {
		yaml := `
env:
  - BASE_PATH: /tmp
steps:
  - name: step1
    run: echo $FULL_PATH
    env:
      - FULL_PATH: ${BASE_PATH}/data
      - COMPUTED: "` + "`echo computed_value`" + `"
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Contains(t, dag.Steps[0].Env, "FULL_PATH=${BASE_PATH}/data")
		assert.Contains(t, dag.Steps[0].Env, "COMPUTED=`echo computed_value`")
	})

	t.Run("MultipleStepsWithDifferentEnvs", func(t *testing.T) {
		yaml := `
steps:
  - name: step1
    run: echo $ENV_VAR
    env:
      - ENV_VAR: value1
  - name: step2
    run: echo $ENV_VAR
    env:
      - ENV_VAR: value2
  - name: step3
    run: echo $ENV_VAR
    # No env, should inherit DAG env only
`
		ctx := context.Background()
		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 3)
		assert.Equal(t, []string{"ENV_VAR=value1"}, dag.Steps[0].Env)
		assert.Equal(t, []string{"ENV_VAR=value2"}, dag.Steps[1].Env)
		assert.Empty(t, dag.Steps[2].Env)
	})

	t.Run("StepEnvComplexValues", func(t *testing.T) {
		yaml := `
steps:
  - name: step1
    run: echo test
    env:
      - PATH: "/custom/bin:${PATH}"
      - JSON_CONFIG: '{"key": "value", "nested": {"foo": "bar"}}'
      - MULTI_LINE: |
          line1
          line2
`
		ctx := context.Background()
		// Set PATH env var for substitution test
		t.Setenv("PATH", "/usr/bin")

		dag, err := spec.LoadYAML(ctx, []byte(yaml))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		assert.Contains(t, dag.Steps[0].Env, "PATH=/custom/bin:${PATH}")
		assert.Contains(t, dag.Steps[0].Env, `JSON_CONFIG={"key": "value", "nested": {"foo": "bar"}}`)
		assert.Contains(t, dag.Steps[0].Env, "MULTI_LINE=line1\nline2\n")
	})
}

// TestDAGLoadEnv verifies dotenv loading preserves DAG envs and search precedence.
func TestDAGLoadEnv(t *testing.T) {
	t.Run("LoadEnvWithDotenvAndEnvVars", func(t *testing.T) {
		// Create a temp directory with a .env file
		tempDir := t.TempDir()
		envFile := filepath.Join(tempDir, ".env")
		envContent := "LOAD_ENV_DOTENV_VAR=from_file\n"
		err := os.WriteFile(envFile, []byte(envContent), 0644)
		require.NoError(t, err)

		yaml := fmt.Sprintf(`
working_dir: %s
dotenv: .env
env:
  - LOAD_ENV_ENV_VAR: from_dag
  - LOAD_ENV_ANOTHER_VAR: another_value
steps:
  - run: echo hello
`, tempDir)

		dag, err := spec.LoadYAML(context.Background(), []byte(yaml), spec.WithoutEval())
		require.NoError(t, err)
		require.NotNil(t, dag)

		// Load environment variables from dotenv file
		resolveDAGRuntimeEnv(t, dag)

		// Verify environment variables are in dag.Env (not process env)
		// Child processes will receive them via cmd.Env = AllEnvs()
		envMap := make(map[string]string)
		for _, env := range dag.Env {
			key, value, found := strings.Cut(env, "=")
			if found {
				envMap[key] = value
			}
		}
		assert.Equal(t, "from_file", envMap["LOAD_ENV_DOTENV_VAR"])
		assert.Equal(t, "from_dag", envMap["LOAD_ENV_ENV_VAR"])
		assert.Equal(t, "another_value", envMap["LOAD_ENV_ANOTHER_VAR"])
	})

	t.Run("LoadEnvAdjacentDotEnvFile", func(t *testing.T) {
		// A .env file next to the DAG file is loaded even when the DAG does not
		// declare dotenv.
		tempDir := t.TempDir()
		dagFile := filepath.Join(tempDir, "adjacent.yaml")
		require.NoError(t, os.WriteFile(dagFile, []byte(`
steps:
  - run: echo hello
`), 0600))
		require.NoError(t, os.WriteFile(filepath.Join(tempDir, ".env"), []byte("LOAD_ENV_ADJACENT_VAR=adjacent\n"), 0600))

		dag, err := spec.Load(context.Background(), dagFile, spec.WithoutEval())
		require.NoError(t, err)
		require.NotNil(t, dag)

		resolveDAGRuntimeEnv(t, dag)

		envMap := envSliceMap(dag.Env)
		assert.Equal(t, "adjacent", envMap["LOAD_ENV_ADJACENT_VAR"])
	})

	t.Run("LoadEnvWithMissingDotenvFile", func(t *testing.T) {
		yaml := `
dotenv: nonexistent.env
env:
  - TEST_VAR_LOAD_ENV: test_value
steps:
  - run: echo hello
`
		dag, err := spec.LoadYAML(context.Background(), []byte(yaml), spec.WithoutEval())
		require.NoError(t, err)
		require.NotNil(t, dag)

		// LoadDotEnv should not fail even if dotenv file doesn't exist
		resolveDAGRuntimeEnv(t, dag)

		// Environment variables from env should still be in dag.Env
		envMap := make(map[string]string)
		for _, env := range dag.Env {
			key, value, found := strings.Cut(env, "=")
			if found {
				envMap[key] = value
			}
		}
		assert.Equal(t, "test_value", envMap["TEST_VAR_LOAD_ENV"])
	})

	t.Run("LoadEnvWithMalformedDotenvFileRecordsWarning", func(t *testing.T) {
		tempDir := t.TempDir()
		envFile := filepath.Join(tempDir, ".env")
		require.NoError(t, os.WriteFile(envFile, []byte("INVALID LINE\n"), 0600))

		yaml := fmt.Sprintf(`
working_dir: %s
dotenv: .env
steps:
  - run: echo hello
`, tempDir)

		dag, err := spec.LoadYAML(context.Background(), []byte(yaml), spec.WithoutEval())
		require.NoError(t, err)
		require.NotNil(t, dag)

		result := resolveDAGRuntimeEnv(t, dag)

		require.Len(t, result.Warnings, 1)
		assert.Contains(t, result.Warnings[0], "failed to load .env file")
	})

	t.Run("LoadEnvFromBaseEnvResolvedWorkingDir", func(t *testing.T) {
		root := t.TempDir()
		workDir := filepath.Join(root, "work", "quant-signal")
		dagDir := filepath.Join(root, "dags")
		require.NoError(t, os.MkdirAll(workDir, 0750))
		require.NoError(t, os.MkdirAll(dagDir, 0750))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env"), []byte("PYTHON_BIN=/usr/local/bin/python\n"), 0600))

		baseConfig := filepath.Join(root, "base.yaml")
		require.NoError(t, os.WriteFile(baseConfig, fmt.Appendf(nil, `
env:
  - QUANT_SIGNAL_DIR: %q
`, workDir), 0600))

		dagFile := filepath.Join(dagDir, "health-check.yaml")
		require.NoError(t, os.WriteFile(dagFile, []byte(`
working_dir: ${QUANT_SIGNAL_DIR}
steps:
  - command: printenv QUANT_SIGNAL_DIR PYTHON_BIN
`), 0600))

		dag, err := spec.Load(context.Background(), dagFile, spec.WithBaseConfig(baseConfig))
		require.NoError(t, err)

		resolveDAGRuntimeEnv(t, dag)

		envMap := envSliceMap(dag.Env)
		assert.Equal(t, workDir, envMap["QUANT_SIGNAL_DIR"])
		assert.Equal(t, "/usr/local/bin/python", envMap["PYTHON_BIN"])
	})

	t.Run("LoadEnvPrefersResolvedWorkingDirOverDAGFileDir", func(t *testing.T) {
		root := t.TempDir()
		workDir := filepath.Join(root, "work", "quant-signal")
		dagDir := filepath.Join(root, "dags")
		require.NoError(t, os.MkdirAll(workDir, 0750))
		require.NoError(t, os.MkdirAll(dagDir, 0750))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env"), []byte("PYTHON_BIN=/usr/local/bin/python\n"), 0600))
		require.NoError(t, os.WriteFile(filepath.Join(dagDir, ".env"), []byte("PYTHON_BIN=/wrong/from-dag-dir\n"), 0600))

		baseConfig := filepath.Join(root, "base.yaml")
		require.NoError(t, os.WriteFile(baseConfig, fmt.Appendf(nil, `
env:
  - QUANT_SIGNAL_DIR: %q
`, workDir), 0600))

		dagFile := filepath.Join(dagDir, "health-check.yaml")
		require.NoError(t, os.WriteFile(dagFile, []byte(`
working_dir: ${QUANT_SIGNAL_DIR}
steps:
  - command: printenv QUANT_SIGNAL_DIR PYTHON_BIN
`), 0600))

		dag, err := spec.Load(context.Background(), dagFile, spec.WithBaseConfig(baseConfig))
		require.NoError(t, err)

		resolveDAGRuntimeEnv(t, dag)

		envMap := envSliceMap(dag.Env)
		assert.Equal(t, "/usr/local/bin/python", envMap["PYTHON_BIN"])
	})
}

// envSliceMap converts KEY=value env entries into a map for test assertions.
func envSliceMap(envs []string) map[string]string {
	envMap := make(map[string]string)
	for _, env := range envs {
		key, value, found := strings.Cut(env, "=")
		if found {
			envMap[key] = value
		}
	}
	return envMap
}

func TestBuildShell(t *testing.T) {
	// Shell is no longer expanded at build time - expansion happens at runtime
	// See runtime/env.go Shell() method
	// Standard parsing cases are covered by types/shell_test.go
	t.Run("WithEnvVarPreserved", func(t *testing.T) {
		t.Setenv("MY_SHELL", "/bin/zsh")
		data := []byte(`
shell: $MY_SHELL
steps:
  - run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		// Expects unexpanded value (expansion deferred to runtime)
		assert.Equal(t, "$MY_SHELL", dag.Shell)
		assert.Empty(t, dag.ShellArgs)
	})

	t.Run("ArrayWithEnvVarPreserved", func(t *testing.T) {
		t.Setenv("SHELL_ARG", "-x")
		data := []byte(`
shell:
  - bash
  - $SHELL_ARG
steps:
  - run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Equal(t, "bash", dag.Shell)
		// Expects unexpanded value (expansion deferred to runtime)
		assert.Equal(t, []string{"$SHELL_ARG"}, dag.ShellArgs)
	})

	// NoEval tests (cannot use t.Parallel due to t.Setenv)
	t.Run("NoEvalPreservesRaw", func(t *testing.T) {
		t.Setenv("MY_SHELL", "/bin/zsh")
		data := []byte(`
shell: $MY_SHELL -e
steps:
  - run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data, spec.WithoutEval())
		require.NoError(t, err)
		assert.Equal(t, "$MY_SHELL", dag.Shell)
		assert.Equal(t, []string{"-e"}, dag.ShellArgs)
	})

	t.Run("ArrayNoEvalPreservesRaw", func(t *testing.T) {
		t.Setenv("SHELL_ARG", "-x")
		data := []byte(`
shell:
  - bash
  - $SHELL_ARG
steps:
  - run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data, spec.WithoutEval())
		require.NoError(t, err)
		assert.Equal(t, "bash", dag.Shell)
		assert.Equal(t, []string{"$SHELL_ARG"}, dag.ShellArgs)
	})
}

func TestBuildStepShell(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		yaml              string
		wantDAGShell      string
		wantDAGShellArgs  []string
		wantStepShell     string
		wantStepShellArgs []string
		wantStepEmpty     bool
	}{
		{
			name: "SimpleString",
			yaml: `
steps:
  - name: test
    run: echo hello
    with:
      shell: zsh
`,
			wantStepShell:     "zsh",
			wantStepShellArgs: nil,
		},
		{
			name: "StringWithArgs",
			yaml: `
steps:
  - name: test
    run: echo hello
    with:
      shell: bash -e -u
`,
			wantStepShell:     "bash",
			wantStepShellArgs: []string{"-e", "-u"},
		},
		{
			name: "Array",
			yaml: `
steps:
  - name: test
    run: echo hello
    with:
      shell:
        - bash
        - -e
        - -o
        - pipefail
`,
			wantStepShell:     "bash",
			wantStepShellArgs: []string{"-e", "-o", "pipefail"},
		},
		{
			name: "OverridesDAGShell",
			yaml: `
shell: bash -e
steps:
  - name: test
    run: echo hello
    with:
      shell: zsh
`,
			wantDAGShell:      "bash",
			wantDAGShellArgs:  []string{"-e"},
			wantStepShell:     "zsh",
			wantStepShellArgs: nil,
		},
		{
			name: "NotSpecified",
			yaml: `
steps:
  - name: test
    run: echo hello
`,
			wantStepEmpty: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)

			if tt.wantDAGShell != "" {
				assert.Equal(t, tt.wantDAGShell, dag.Shell)
				assert.Equal(t, tt.wantDAGShellArgs, dag.ShellArgs)
			}

			if tt.wantStepEmpty {
				assert.Empty(t, dag.Steps[0].Shell)
			} else {
				assert.Equal(t, tt.wantStepShell, dag.Steps[0].Shell)
			}

			if tt.wantStepShellArgs == nil {
				assert.Empty(t, dag.Steps[0].ShellArgs)
			} else {
				assert.Equal(t, tt.wantStepShellArgs, dag.Steps[0].ShellArgs)
			}
		})
	}
}

func TestLoadWithOptions(t *testing.T) {
	t.Run("WithoutEval_DisablesEnvExpansion", func(t *testing.T) {
		// Cannot use t.Parallel() with t.Setenv()
		t.Setenv("MY_VAR", "expanded-value")

		data := []byte(`
env:
  - TEST: "${MY_VAR}"
steps:
  - name: test
    run: echo test
`)
		dag, err := spec.LoadYAML(context.Background(), data, spec.WithoutEval())
		require.NoError(t, err)

		// When NoEval is set, the variable should not be expanded
		// dag.Env is []string in format "KEY=VALUE"
		assert.Contains(t, dag.Env, "TEST=${MY_VAR}")
	})

	t.Run("WithAllowBuildErrors_CapturesErrors", func(t *testing.T) {
		t.Parallel()
		data := []byte(`
steps:
  - name: test
    run: echo test
    depends:
      - nonexistent
`)
		dag, err := spec.LoadYAML(context.Background(), data, spec.WithAllowBuildErrors())
		require.NoError(t, err)
		require.NotNil(t, dag)
		assert.NotEmpty(t, dag.BuildErrors)
	})

	t.Run("SkipSchemaValidation_SkipsParamsSchema", func(t *testing.T) {
		t.Parallel()
		// SkipSchemaValidation skips JSON schema validation for params,
		// not YAML structure validation
		data := []byte(`
params:
  schema: "nonexistent-schema.json"
  values:
    key: value
steps:
  - name: test
    run: echo test
`)
		// Without the flag, it would error due to missing schema file
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)

		// With schema validation skipped, it succeeds
		dag, err := spec.LoadYAML(context.Background(), data, spec.SkipSchemaValidation())
		require.NoError(t, err)
		require.NotNil(t, dag)
	})
}

func TestBuildLogOutput(t *testing.T) {
	t.Parallel()

	t.Run("DAGLevelSeparate", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
log_output: separate
steps:
  - name: step1
    run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Equal(t, ir.LogOutputSeparate, dag.LogOutput)
	})

	t.Run("DAGLevelMerged", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
log_output: merged
steps:
  - name: step1
    run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Equal(t, ir.LogOutputMerged, dag.LogOutput)
	})

	t.Run("DAGLevelDefault", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
steps:
  - name: step1
    run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		// Empty at build time - default applied in InitializeDefaults
		assert.Equal(t, ir.LogOutputMode(""), dag.LogOutput)

		// After InitializeDefaults, should be separate
		ir.InitializeDefaults(dag)
		assert.Equal(t, ir.LogOutputSeparate, dag.LogOutput)
	})

	t.Run("StepLevelOverride", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
log_output: separate
steps:
  - name: step1
    run: echo hello
    log_output: merged
  - name: step2
    run: echo world
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)

		// DAG level is separate
		assert.Equal(t, ir.LogOutputSeparate, dag.LogOutput)

		// Step 1 overrides to merged
		assert.Equal(t, ir.LogOutputMerged, dag.Steps[0].LogOutput)

		// Step 2 inherits from DAG (empty means inherit)
		assert.Equal(t, ir.LogOutputMode(""), dag.Steps[1].LogOutput)
	})

	t.Run("StepLevelExplicitSeparate", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
log_output: merged
steps:
  - name: step1
    run: echo hello
    log_output: separate
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)

		// DAG level is merged
		assert.Equal(t, ir.LogOutputMerged, dag.LogOutput)

		// Step 1 explicitly sets separate
		assert.Equal(t, ir.LogOutputSeparate, dag.Steps[0].LogOutput)
	})

	t.Run("CaseInsensitive", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
log_output: MERGED
steps:
  - name: step1
    run: echo hello
    log_output: SEPARATE
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)

		assert.Equal(t, ir.LogOutputMerged, dag.LogOutput)
		assert.Equal(t, ir.LogOutputSeparate, dag.Steps[0].LogOutput)
	})

	t.Run("InvalidValue", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
log_output: invalid
steps:
  - name: step1
    run: echo hello
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid log_output value")
	})

	t.Run("InvalidStepValue", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
steps:
  - name: step1
    run: echo hello
    log_output: both
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid log_output value")
	})
}

func TestMaxActiveRunsDeprecationWarning(t *testing.T) {
	t.Parallel()

	t.Run("NoWarningForDefault", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
steps:
  - name: step1
    run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Empty(t, dag.BuildWarnings)
	})

	t.Run("NoWarningForMaxActiveRuns1", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
max_active_runs: 1
steps:
  - name: step1
    run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		assert.Empty(t, dag.BuildWarnings)
	})

	t.Run("WarningForMaxActiveRunsGreaterThan1", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
max_active_runs: 3
steps:
  - name: step1
    run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		require.Len(t, dag.BuildWarnings, 1)
		assert.Contains(t, dag.BuildWarnings[0], "max_active_runs=3 is deprecated")
		assert.Contains(t, dag.BuildWarnings[0], "global queue")
	})

	t.Run("WarningForNegativeMaxActiveRuns", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
max_active_runs: -1
steps:
  - name: step1
    run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		require.Len(t, dag.BuildWarnings, 1)
		assert.Contains(t, dag.BuildWarnings[0], "max_active_runs=-1 is deprecated")
	})

	t.Run("NoWarningWithGlobalQueue", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
name: test-dag
queue: my-global-queue
max_active_runs: 5
steps:
  - name: step1
    run: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		// No warning when using a global queue (queue field is set)
		assert.Empty(t, dag.BuildWarnings)
	})
}

func TestBuildDAGLevelLLMInheritance(t *testing.T) {
	t.Parallel()

	t.Run("ChatStepInheritsToolsAndWebSearch", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
llm:
  provider: openai
  model: gpt-4o
  tools:
    - helper-dag
  web_search:
    enabled: true
    max_uses: 3
steps:
  - name: ask
    type: chat
    messages:
      - role: user
        content: hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)

		require.NotNil(t, dag.LLM)
		assert.Equal(t, []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "helper-dag", DAG: "helper-dag", NameFromDAG: true}}, dag.LLM.ToolEntries)
		require.NotNil(t, dag.LLM.WebSearch)
		assert.True(t, dag.LLM.WebSearch.Enabled)
		require.NotNil(t, dag.LLM.WebSearch.MaxUses)
		assert.Equal(t, 3, *dag.LLM.WebSearch.MaxUses)

		require.Len(t, dag.Steps, 1)
		require.NotNil(t, dag.Steps[0].LLM)
		assert.Equal(t, dag.LLM.ToolEntries, dag.Steps[0].LLM.ToolEntries)
		require.NotNil(t, dag.Steps[0].LLM.WebSearch)
		assert.True(t, dag.Steps[0].LLM.WebSearch.Enabled)
		require.NotNil(t, dag.Steps[0].LLM.WebSearch.MaxUses)
		assert.Equal(t, 3, *dag.Steps[0].LLM.WebSearch.MaxUses)
	})
}

func TestBuildArtifactActionDetection(t *testing.T) {
	t.Parallel()

	t.Run("ParamValueIsNotAnArtifactAction", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
artifacts:
  enabled: false
params:
  - action: artifact.write
steps:
  - name: step1
    command: echo hello
`)
		dag, err := spec.LoadYAML(context.Background(), data)
		require.NoError(t, err)
		require.NotNil(t, dag.Artifacts)
		assert.False(t, dag.Artifacts.Enabled)
	})

	t.Run("ParamsPayloadPassedToChildDAGIsNotAnArtifactAction", func(t *testing.T) {
		t.Parallel()

		// with.params is data handed to the child DAG, not step syntax.
		for name, data := range map[string]string{
			"step": `
artifacts:
  enabled: false
steps:
  - name: s1
    action: dag.run
    with:
      dag: child
      params:
        action: artifact.write
`,
			"handler": `
artifacts:
  enabled: false
handler_on:
  success:
    action: dag.run
    with:
      dag: child
      params:
        action: artifact.write
steps:
  - name: s1
    command: echo hello
`,
			"custom action template": `
artifacts:
  enabled: false
actions:
  myact:
    input_schema: {type: object}
    template:
      action: dag.run
      with:
        dag: child
        params:
          action: artifact.write
steps:
  - name: s1
    command: echo hello
`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				dag, err := spec.LoadYAML(context.Background(), []byte(data))
				require.NoError(t, err)
				require.NotNil(t, dag.Artifacts)
				assert.False(t, dag.Artifacts.Enabled)
			})
		}
	})

	t.Run("NestedAndHandlerArtifactActionsAreDetected", func(t *testing.T) {
		t.Parallel()

		for name, data := range map[string]string{
			"handler": `
artifacts:
  enabled: false
handler_on:
  success:
    action: artifact.write
    with: {path: out.txt, content: hello}
steps:
  - name: s1
    command: echo hello
`,
			"foreach": `
artifacts:
  enabled: false
steps:
  - name: s1
    foreach:
      items: [1]
      steps:
        - name: inner
          action: artifact.write
          with: {path: out.txt, content: hello}
`,
			"custom action template": `
artifacts:
  enabled: false
actions:
  myact:
    input_schema: {type: object}
    template:
      action: artifact.write
      with: {path: out.txt, content: hello}
steps:
  - name: s1
    command: echo hello
`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				_, err := spec.LoadYAML(context.Background(), []byte(data))
				require.Error(t, err)
				assert.Contains(t, err.Error(), "artifact actions require artifacts.enabled to be true")
			})
		}
	})

	t.Run("MapFormStepNamedParamsIsStillDetected", func(t *testing.T) {
		t.Parallel()

		// The step name is the map key, so a step named "params" must be
		// detected like any other step.
		data := []byte(`
artifacts:
  enabled: false
steps:
  params:
    action: artifact.write
    with:
      path: out.txt
      content: hello
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "artifact actions require artifacts.enabled to be true")
	})

	t.Run("StepArtifactActionRequiresArtifactsEnabled", func(t *testing.T) {
		t.Parallel()

		data := []byte(`
artifacts:
  enabled: false
steps:
  - name: step1
    action: artifact.write
    with:
      path: out.txt
      content: hello
`)
		_, err := spec.LoadYAML(context.Background(), data)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "artifact actions require artifacts.enabled to be true")
	})
}
