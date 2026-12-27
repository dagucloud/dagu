// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRefreshBaseSMTP(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	basePath := filepath.Join(root, "base.yaml")
	workspaceDir := filepath.Join(root, "workspaces")
	workspacePath := filepath.Join(workspaceDir, "ops", "base.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(workspacePath), 0750))
	require.NoError(t, os.WriteFile(basePath, []byte("smtp:\n  host: old.example\n  password: old-secret\nenv:\n  ORIGINAL: original\n"), 0600))
	definition := []byte("name: parent\nlabels: [workspace=ops]\nsteps:\n  - run: echo parent\n---\nname: child\nsteps:\n  - run: echo child\n")
	opts := []spec.LoadOption{spec.WithBaseConfig(basePath), spec.WithWorkspaceBaseConfigDir(workspaceDir)}
	dag, err := spec.LoadYAML(ctx, definition, opts...)
	require.NoError(t, err)
	snapshot, err := spec.PrepareDAGSnapshot(dag)
	require.NoError(t, err)
	t.Run("NoBasePath", func(t *testing.T) {
		current, err := spec.RefreshBaseSMTP(dag)
		require.NoError(t, err)
		current, err = spec.RebuildFromYAML(ctx, current)
		require.NoError(t, err)
		assert.Nil(t, current.SMTP)
		assert.Contains(t, current.Env, "ORIGINAL=original")
	})
	require.NoError(t, os.WriteFile(basePath, []byte("smtp:\n  host: global.example\n  password: global-secret\nenv:\n  ORIGINAL: changed\n"), 0600))
	require.NoError(t, os.WriteFile(workspacePath, []byte("smtp:\n  host: workspace.example\n"), 0600))

	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			input := snapshot.Clone()
			if legacy {
				input.BaseConfigData = dag.BaseConfigData
				input.BaseConfigWorkspace = nil
				input.LocalDAGs = map[string]*ir.DAG{"child": dag.LocalDAGs["child"].Clone()}
				input.LocalDAGs["child"].BaseConfigWorkspace = nil
			}
			refreshed, err := spec.RefreshBaseSMTP(input, opts...)
			require.NoError(t, err)
			for _, candidate := range []*ir.DAG{refreshed, refreshed.LocalDAGs["child"]} {
				rebuilt, err := spec.RebuildFromYAML(ctx, candidate)
				require.NoError(t, err)
				require.NotNil(t, rebuilt.SMTP)
				assert.Equal(t, "workspace.example", rebuilt.SMTP.Host)
				assert.Equal(t, "global-secret", rebuilt.SMTP.Password)
				assert.Contains(t, rebuilt.Env, "ORIGINAL=original")
			}
			assert.Equal(t, definition, refreshed.YamlData)
		})
	}
	// The child's workspace remains known when retried independently of its file.
	child, err := spec.RefreshBaseSMTP(snapshot.LocalDAGs["child"], opts...)
	require.NoError(t, err)
	child, err = spec.RebuildFromYAML(ctx, child)
	require.NoError(t, err)
	assert.Equal(t, "workspace.example", child.SMTP.Host)

	require.NoError(t, os.Remove(workspacePath))
	current, err := spec.RefreshBaseSMTP(snapshot, opts...)
	require.NoError(t, err)
	current, err = spec.RebuildFromYAML(ctx, current)
	require.NoError(t, err)
	assert.Equal(t, "global.example", current.SMTP.Host)
	require.NoError(t, os.Remove(basePath))
	current, err = spec.RefreshBaseSMTP(snapshot, opts...)
	require.NoError(t, err)
	current, err = spec.RebuildFromYAML(ctx, current)
	require.NoError(t, err)
	assert.Nil(t, current.SMTP)
	assert.Equal(t, "old.example", dag.SMTP.Host)
}

func TestSnapshotOAuthSMTP(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dag, err := spec.LoadYAML(ctx, []byte("steps:\n  - run: echo hello\n"), spec.WithBaseConfigContent([]byte(`smtp:
  username: sender@example.com
  oauth:
    provider: microsoft
    tenant_id: tenant
    client_id: client
    client_secret: base-secret
`)))
	require.NoError(t, err)
	snapshot, err := spec.PrepareDAGSnapshot(dag)
	require.NoError(t, err)
	assert.Equal(t, "{}", strings.TrimSpace(string(snapshot.BaseConfigData)))
	rebuilt, err := spec.RebuildFromYAML(ctx, snapshot)
	require.NoError(t, err)
	assert.Nil(t, rebuilt.SMTP)
	assert.Equal(t, "base-secret", dag.SMTP.OAuth.ClientSecret)

	current, err := spec.RefreshBaseSMTP(snapshot, spec.WithBaseConfigContent([]byte("smtp:\n  host: password.example\n  password: new-secret\n")))
	require.NoError(t, err)
	current, err = spec.RebuildFromYAML(ctx, current)
	require.NoError(t, err)
	assert.Equal(t, "password.example", current.SMTP.Host)
	assert.Equal(t, "new-secret", current.SMTP.Password)
	assert.Nil(t, current.SMTP.OAuth)
}

func TestRebuildFromYAML_PreservesJSONSerializedFields(t *testing.T) {
	t.Parallel()

	// Fields that survive dag.json, typically inherited from base.yaml.
	dag := &ir.DAG{
		Name:           "test-dag",
		Queue:          "Default",
		WorkerSelector: map[string]string{"env": "prod"},
		MaxActiveRuns:  5,
		MaxActiveSteps: 3,
		LogDir:         "/custom/logs",
		Labels:         ir.NewLabels([]string{"important", "production"}),
		Location:       "/path/to/dag.yaml",
		YamlData:       []byte("steps:\n  - name: test\n    command: echo hello"),
	}

	result, err := spec.RebuildFromYAML(context.Background(), dag)
	require.NoError(t, err)

	assert.Equal(t, "Default", result.Queue)
	assert.Equal(t, map[string]string{"env": "prod"}, result.WorkerSelector)
	assert.Equal(t, 5, result.MaxActiveRuns)
	assert.Equal(t, 3, result.MaxActiveSteps)
	assert.Equal(t, "/custom/logs", result.LogDir)
	assert.Equal(t, []string{"important", "production"}, result.Labels.Strings())
	assert.Equal(t, "/path/to/dag.yaml", result.Location)

	assert.Same(t, dag, result)
}

func TestRebuildFromYAML_EmptyYAML(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name:     "test-dag",
		Queue:    "Default",
		YamlData: nil,
	}

	result, err := spec.RebuildFromYAML(context.Background(), dag)
	require.NoError(t, err)

	assert.Same(t, dag, result)
	assert.Equal(t, "Default", result.Queue)
}

// A run admitted with a queue override is rebuilt when it starts. The queue
// template it bypassed, which its params cannot resolve, must not fail it.
func TestRebuildFromYAML_KeepsAdmittedQueue(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	yaml := []byte("params:\n  DEVICE_ID: dev-1\nqueue: \"bench-${params.DEVICE_ID}\"\nsteps:\n  - run: echo ok\n")
	dag, err := spec.LoadYAML(ctx, yaml, spec.WithParams("DEVICE_ID=usb/1"), spec.WithQueue("manual"))
	require.NoError(t, err)

	restored, err := spec.RebuildFromYAML(ctx, dag, spec.QuoteRuntimeParams(dag.Params, dag.ParamDefs))
	require.NoError(t, err)
	assert.Equal(t, "manual", restored.Queue)
}

func TestRebuildFromYAML_ParamsOverrideReplacesSnapshotParams(t *testing.T) {
	t.Parallel()

	// Both production callers pass runtime params captured from the run's status,
	// which must win over the params the snapshot carries and over the YAML default.
	dag := &ir.DAG{
		Name:   "params-override",
		Params: []string{`topic="from-snapshot"`},
		YamlData: []byte(`
params:
  - topic: from-default
steps:
  - run: echo ${topic}
`),
	}

	restored, err := spec.RebuildFromYAML(context.Background(), dag, []string{`topic="from-override"`})
	require.NoError(t, err)

	assert.Equal(t, []string{"topic=from-override"}, restored.Params)
	assert.JSONEq(t, `{"topic":"from-override"}`, restored.ParamsJSON)
}

func TestRebuildFromYAML_RebuildsEnvFromYAML(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name:     "test-dag",
		Queue:    "Default",
		Location: "/path/to/dag.yaml",
		YamlData: []byte("env:\n  - MY_VAR: my_value\nsteps:\n  - name: test\n    command: echo $MY_VAR"),
	}

	result, err := spec.RebuildFromYAML(context.Background(), dag)
	require.NoError(t, err)

	assert.Equal(t, "Default", result.Queue)
	assert.Contains(t, result.Env, "MY_VAR=my_value")
}

func TestRebuildFromYAML_ReappliesBaseConfigContent(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name: "test-dag",
		YamlData: []byte(`
steps:
  - name: test
    run: echo hello
`),
		BaseConfigData: []byte(`
env:
  - BASE_ONLY: "from-base-config"
`),
	}

	result, err := spec.RebuildFromYAML(context.Background(), dag)
	require.NoError(t, err)
	assert.Contains(t, result.Env, "BASE_ONLY=from-base-config")
}

func TestRebuildFromYAML_UsesTransportedBuildEnv(t *testing.T) {
	extraEnv, cleanup, err := buildenv.Prepare(buildenv.NewSnapshot([]string{
		"HOST_VALUE=from-transport-host",
		"BACKTICK_VALUE=from-transport-backtick",
	}, false))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })

	for _, entry := range extraEnv {
		key, value, ok := strings.Cut(entry, "=")
		require.True(t, ok)
		t.Setenv(key, value)
	}

	dag := &ir.DAG{
		Name: "test-dag",
		YamlData: []byte(`
env:
  - HOST_VALUE: "${MISSING_NON_WHITELISTED_ENV}"
  - BACKTICK_VALUE: "` + "`command_that_does_not_exist_12345`" + `"
steps:
  - name: test
    run: echo hello
`),
	}

	result, err := spec.RebuildFromYAML(context.Background(), dag)
	require.NoError(t, err)
	assert.Contains(t, result.Env, "HOST_VALUE=from-transport-host")
	assert.Contains(t, result.Env, "BACKTICK_VALUE=from-transport-backtick")
}

func TestRebuildFromYAML_EnvPrecedenceWhenSourcesConflict(t *testing.T) {
	extraEnv, cleanup, err := buildenv.Prepare(buildenv.NewSnapshot([]string{
		"DECLARED=from-transport",
		"CONFLICT=from-transport",
		"TRANSPORT_ONLY=from-transport",
	}, false))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })

	for _, entry := range extraEnv {
		key, value, ok := strings.Cut(entry, "=")
		require.True(t, ok)
		t.Setenv(key, value)
	}

	dag := &ir.DAG{
		Name: "env-precedence",
		YamlData: []byte(`
env:
  - DECLARED: from-yaml
steps:
  - run: echo hello
`),
		PresolvedBuildEnv: map[string]string{
			"CONFLICT":      "from-snapshot",
			"SNAPSHOT_ONLY": "from-snapshot",
		},
	}

	restored, err := spec.RebuildFromYAML(context.Background(), dag)
	require.NoError(t, err)

	// A key carried by the build env overrides its own env: declaration instead of
	// being re-evaluated, so a rebuild reuses the value resolved when the run was
	// first built rather than whatever the YAML would resolve to now.
	assert.Contains(t, restored.Env, "DECLARED=from-transport")
	assert.NotContains(t, restored.Env, "DECLARED=from-yaml")

	// Both build env sources resolve a shared key the same way in the map handed to
	// the loader and in the fallbacks appended afterwards: the transported value wins.
	assert.Contains(t, restored.Env, "CONFLICT=from-transport")
	assert.NotContains(t, restored.Env, "CONFLICT=from-snapshot")

	// A key only one source defines survives from that source.
	assert.Contains(t, restored.Env, "TRANSPORT_ONLY=from-transport")
	assert.Contains(t, restored.Env, "SNAPSHOT_ONLY=from-snapshot")

	// The root env span still marks only the declared entry after the rebuild.
	span := restored.RootEnvSpan
	assert.Equal(t, []string{"DECLARED=from-transport"}, restored.Env[span.Start:span.End])
}

func TestRebuildFromYAML_RestoresHarnessConfig(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name: "snapshot-harness",
		YamlData: []byte(`
harnesses:
  gemini:
    binary: gemini
    prefix_args: ["run"]
    prompt_mode: flag
    prompt_flag: --prompt
harness:
  provider: gemini
  model: gemini-2.5-pro
  fallback:
    - provider: claude
      model: sonnet
steps:
  - run: "Review the repository"
`),
	}

	restored, err := spec.RebuildFromYAML(context.Background(), dag)
	require.NoError(t, err)
	require.Same(t, dag, restored)

	require.NotNil(t, restored.Harness)
	assert.Equal(t, "gemini", restored.Harness.Config["provider"])
	assert.Equal(t, "gemini-2.5-pro", restored.Harness.Config["model"])
	require.Len(t, restored.Harness.Fallback, 1)
	assert.Equal(t, "claude", restored.Harness.Fallback[0]["provider"])

	require.NotNil(t, restored.Harnesses)
	require.Contains(t, restored.Harnesses, "gemini")
	require.NotNil(t, restored.Harnesses["gemini"])
	assert.Equal(t, "gemini", restored.Harnesses["gemini"].Binary)
	assert.Equal(t, ir.HarnessPromptModeFlag, restored.Harnesses["gemini"].PromptMode)
	assert.Equal(t, "--prompt", restored.Harnesses["gemini"].PromptFlag)
}

func TestRebuildFromYAML_RestoresExecutorDefaults(t *testing.T) {
	t.Parallel()

	// WorkingDir is persisted in dag.json while WorkingDirExplicit is not, so a
	// snapshot arrives with the path set and the flag cleared. The YAML declares a
	// different path so the assertions below distinguish the snapshot's persisted
	// value from the one a rebuild would produce.
	snapshotWorkingDir := t.TempDir()
	yamlWorkingDir := t.TempDir()
	dag := &ir.DAG{
		Name:       "snapshot-executor-defaults",
		WorkingDir: snapshotWorkingDir,
		YamlData: fmt.Appendf(nil, `
working_dir: %q
s3:
  region: us-west-2
  bucket: snapshot-bucket
redis:
  host: redis.internal
  port: 6380
kubernetes:
  namespace: dag-ns
steps:
  - run: echo hello
`, yamlWorkingDir),
	}

	restored, err := spec.RebuildFromYAML(context.Background(), dag)
	require.NoError(t, err)
	require.Same(t, dag, restored)

	require.NotNil(t, restored.S3)
	assert.Equal(t, "us-west-2", restored.S3.Region)
	assert.Equal(t, "snapshot-bucket", restored.S3.Bucket)

	require.NotNil(t, restored.Redis)
	assert.Equal(t, "redis.internal", restored.Redis.Host)
	assert.Equal(t, 6380, restored.Redis.Port)

	require.NotNil(t, restored.Kubernetes)
	assert.Equal(t, "dag-ns", restored.Kubernetes["namespace"])

	// WorkingDirExplicit is json:"-", so only the rebuild can restore it.
	assert.True(t, restored.WorkingDirExplicit)
	// WorkingDir already survived in dag.json, so the rebuild must neither blank
	// it nor replace it with the value it just parsed out of the YAML.
	assert.Equal(t, snapshotWorkingDir, restored.WorkingDir)
}

func TestRebuildFromYAML_PreservesPresolvedBuildEnv(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name: "snapshot-presolved-env",
		YamlData: []byte(`
env:
  - DECLARED: from-yaml
steps:
  - run: echo hello
`),
		// Resolved at original build time from a source the retrying process may
		// no longer have. The DAG's own env block does not declare it, so
		// rebuilding from YAML cannot recover it.
		PresolvedBuildEnv: map[string]string{"SNAPSHOT_ONLY": "kept"},
	}

	restored, err := spec.RebuildFromYAML(context.Background(), dag)
	require.NoError(t, err)
	require.Same(t, dag, restored)

	assert.Contains(t, restored.Env, "DECLARED=from-yaml")
	assert.Contains(t, restored.Env, "SNAPSHOT_ONLY=kept")
}

// The captured env is stored with a run, so it holds no value of a variable that
// an env secret reads, whichever entry takes it. The other entries stay.
func TestCapturedEnvHoldsNoEnvSecret(t *testing.T) {
	const value = "s3cret-value"
	t.Setenv("DB_PW", value)
	t.Setenv("DB_HOST", "db1")

	const secret = "secrets: [{name: PW, provider: env, key: DB_PW}]\n"
	const steps = "steps: [{run: 'true'}]\n"
	for name, tc := range map[string]struct {
		base     string
		dag      string
		buildEnv map[string]string
		want     map[string]string
	}{
		"Copy":       {dag: secret + "env: [{COPY: '${DB_PW}'}, {HOST: '${DB_HOST}'}]\n", want: map[string]string{"HOST": "db1"}},
		"Part":       {dag: secret + "env: [{URL: 'u:${env.DB_PW}@${DB_HOST}'}, {CHAIN: 'x-${URL}'}]\n"},
		"BaseEntry":  {base: secret + "env: [{COPY: '${DB_PW}'}, {HOST: '${DB_HOST}'}]\n", want: map[string]string{"HOST": "db1"}},
		"BaseSecret": {base: secret, dag: "env: [{COPY: '${DB_PW}'}]\n"},
		"DAGSecret":  {base: "env: [{COPY: '${DB_PW}'}]\n", dag: secret},
		// The secret can read an entry of the DAG.
		"KeyEntry": {
			dag:  "secrets: [{name: PW, provider: env, key: KEY}]\nenv: [{KEY: '${DB_PW}'}, {HOST: '${DB_HOST}'}]\n",
			want: map[string]string{"HOST": "db1"},
		},
		// A process hands its env to the one that it starts.
		"HandedOn": {dag: secret, buildEnv: map[string]string{"COPY": value, "HOST": "db1"}, want: map[string]string{"HOST": "db1"}},
		"NoSecret": {dag: "env: [{HOST: '${DB_HOST}'}]\n", want: map[string]string{"HOST": "db1"}},
	} {
		t.Run(name, func(t *testing.T) {
			opts := []spec.LoadOption{spec.WithBaseConfigContent([]byte(tc.base))}
			if tc.buildEnv != nil {
				opts = append(opts, spec.WithBuildEnvSnapshot(buildenv.Snapshot{Env: tc.buildEnv}))
			}
			dag, err := spec.LoadYAML(t.Context(), []byte(tc.dag+steps), opts...)
			require.NoError(t, err)

			assert.Equal(t, len(tc.want), len(dag.PresolvedBuildEnv))
			for key, want := range tc.want {
				assert.Equal(t, want, dag.PresolvedBuildEnv[key])
			}
			stored, err := json.Marshal(dag)
			require.NoError(t, err)
			assert.NotContains(t, string(stored), value)
		})
	}
}

// A rebuild resolves an entry with a secret again, and drops the value that an
// older version stored.
func TestRebuildFromYAMLDropsCapturedEnvSecret(t *testing.T) {
	t.Setenv("DB_PW", "s3cret-value")

	dag := &ir.DAG{
		Name: "stored-secret",
		YamlData: []byte(`
secrets: [{name: PW, provider: env, key: DB_PW}]
env: [{COPY: "${DB_PW}"}, {HOST: "${DB_HOST}"}]
steps: [{run: "true"}]
`),
		PresolvedBuildEnv: map[string]string{"COPY": "s3cret-value", "HOST": "db1"},
	}
	restored, err := spec.RebuildFromYAML(t.Context(), dag)
	require.NoError(t, err)
	assert.Subset(t, restored.Env, []string{"COPY=s3cret-value", "HOST=db1"})
	assert.Equal(t, map[string]string{"HOST": "db1"}, restored.PresolvedBuildEnv)
}

// The params whose eval waits for the run get their values from its dates
// and context, and so do the env entries and later params that read them.
func TestEvaluateDeferredParams(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
dates:
  target_day: -1d
params:
  - name: day
    eval: "${dates.target_day}"
  - name: target
    eval: "/data/$day"
env:
  - DAY: ${params.day}
steps:
  - run: echo ${params.target}
`)
	dag, err := spec.LoadYAML(context.Background(), yaml)
	require.NoError(t, err)
	require.Equal(t, []string{"day", "target"}, dag.DeferredParams)

	dates := []ir.DateValue{{Name: "target_day", Value: "2026-11-09"}}
	evaluated, err := spec.EvaluateDeferredParams(context.Background(), dag, dates, cmnvalue.BuiltinContext{})
	require.NoError(t, err)

	assert.Equal(t, []string{"day=2026-11-09", "target=/data/2026-11-09"}, evaluated.Params)
	assert.JSONEq(t, `{"day":"2026-11-09","target":"/data/2026-11-09"}`, evaluated.ParamsJSON)
	assert.Contains(t, evaluated.Env, "DAY=2026-11-09")
	assert.Empty(t, evaluated.DeferredParams)
}

// The env entries of the DAG and of its base config that read a param get its
// value as the run evaluates it, and a retry of the run rebuilds the same env.
func TestEvaluateDeferredParams_Env(t *testing.T) {
	t.Parallel()

	base := []byte(`
params:
  - name: region
    eval: us-east
env:
  - REGION: ${params.region}
`)
	yaml := []byte(`
params:
  - name: service
    eval: api
env:
  - SERVICE: ${params.service}
steps:
  - run: echo $SERVICE
`)
	dag, err := spec.LoadYAML(context.Background(), yaml, spec.WithBaseConfigContent(base), spec.WithParams(""))
	require.NoError(t, err)

	evaluated, err := spec.EvaluateDeferredParams(context.Background(), dag, nil, cmnvalue.BuiltinContext{})
	require.NoError(t, err)
	assert.Equal(t, []string{"REGION=us-east", "SERVICE=api"}, evaluated.Env)

	data, err := json.Marshal(evaluated)
	require.NoError(t, err)
	var snapshot ir.DAG
	require.NoError(t, json.Unmarshal(data, &snapshot))
	retried, err := spec.RebuildFromYAML(context.Background(), &snapshot, evaluated.Params)
	require.NoError(t, err)
	assert.Contains(t, retried.Env, "SERVICE=api")
}

// An eval reads the process env, and no env entry of the DAG and no dotenv
// value, also when the process that queued the run resolved them.
func TestEvaluateDeferredParams_ReadsNoRunEnv(t *testing.T) {
	t.Setenv("DECLARED", "process")
	t.Setenv("FROM_DOTENV", "process")

	yaml := []byte(`
params:
  - name: service
    eval: api-$DECLARED-$FROM_DOTENV
env:
  - DECLARED: value
steps:
  - run: echo ${params.service}
`)
	dag, err := spec.LoadYAML(context.Background(), yaml, spec.WithParams(""))
	require.NoError(t, err)
	dag.Env = append(dag.Env, "FROM_DOTENV=value")

	evaluated, err := spec.EvaluateDeferredParams(context.Background(), dag, nil, cmnvalue.BuiltinContext{})
	require.NoError(t, err)
	assert.Equal(t, []string{"service=api-process-process"}, evaluated.Params)
	assert.Contains(t, evaluated.Env, "FROM_DOTENV=value")
}

// The run binds and types the params as its caller gave them: a value without a
// name goes to the param at its position, and a JSON payload stays as written.
// A queued run binds the values that it recorded to the same params.
func TestEvaluateDeferredParams_KeepsGivenParams(t *testing.T) {
	t.Parallel()

	const positional = "params:\n  - name: x\n    eval: computed\n  - bee\n  - cee\nsteps:\n  - run: echo\n"
	const typed = "params:\n  - name: id\n    eval: computed\n  - name: count\n    type: integer\n    default: 1\nsteps:\n  - run: echo\n"
	for _, tt := range []struct {
		name, yaml string
		params     []string
		want       []string
		wantJSON   string
	}{
		{name: "PositionalDefault", yaml: positional, want: []string{"x=computed", "2=bee", "3=cee"}, wantJSON: `{"2":"bee","3":"cee","x":"computed"}`},
		{name: "PositionalValues", yaml: positional, params: []string{"foo bar"}, want: []string{"x=foo", "2=bar", "3=cee"}, wantJSON: `{"2":"bar","3":"cee","x":"foo"}`},
		{name: "JSONObject", yaml: typed, params: []string{`{"count": 3}`}, want: []string{"id=computed", "count=3"}, wantJSON: `{"count": 3}`},
		{name: "JSONArray", yaml: typed, params: []string{`[{"count": 3}]`}, want: []string{"id=computed", "count=3"}, wantJSON: `[{"count": 3}]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			loaded, err := spec.LoadYAML(context.Background(), []byte(tt.yaml), spec.WithParams(tt.params))
			require.NoError(t, err)
			data, err := json.Marshal(loaded)
			require.NoError(t, err)
			recorded := loaded.Params

			started, err := spec.EvaluateDeferredParams(context.Background(), loaded, nil, cmnvalue.BuiltinContext{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, started.Params)
			assert.Equal(t, tt.wantJSON, started.ParamsJSON)

			var snapshot ir.DAG
			require.NoError(t, json.Unmarshal(data, &snapshot))
			queued, err := spec.RebuildFromYAML(context.Background(), &snapshot, spec.QuoteRuntimeParams(recorded, snapshot.ParamDefs))
			require.NoError(t, err)
			queued, err = spec.EvaluateDeferredParams(context.Background(), queued, nil, cmnvalue.BuiltinContext{})
			require.NoError(t, err)
			assert.Equal(t, tt.want, queued.Params)
		})
	}
}

// A param given an empty value keeps it, and its eval does not run, when the
// params that wait for the run get their values.
func TestEvaluateDeferredParams_EmptyValue(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "eval.ran")
	yaml := []byte(fmt.Sprintf(`
params:
  - name: env
    default: prod
  - name: service
    eval: ${params.env}-api
  - name: stamp
    eval: $(touch %s)
steps:
  - run: echo ${params.service}
`, marker))
	dag, err := spec.LoadYAML(context.Background(), yaml, spec.WithParams(spec.QuoteRuntimeParams([]string{"stamp="}, nil)), spec.DeferAllParamEvals())
	require.NoError(t, err)
	require.Equal(t, []string{"service"}, dag.DeferredParams)

	evaluated, err := spec.EvaluateDeferredParams(context.Background(), dag, nil, cmnvalue.BuiltinContext{})
	require.NoError(t, err)

	assert.Equal(t, []string{"env=prod", "service=prod-api", "stamp="}, evaluated.Params)
	assert.NoFileExists(t, marker)
}

// A param evaluated to place the run keeps its value when the params that wait
// for the run get theirs, and the given params keep their JSON types.
func TestEvaluateDeferredParams_KeepsPlacementValues(t *testing.T) {
	t.Setenv("PLACEMENT_ZONE", "at-load")
	yaml := []byte(`
worker_selector:
  zone: "${params.zone}"
params:
  - name: zone
    eval: "$PLACEMENT_ZONE"
  - name: count
    type: integer
    default: 1
  - name: run
    eval: "${context.run.id}"
steps:
  - run: echo
`)
	dag, err := spec.LoadYAML(context.Background(), yaml, spec.WithParams(`{"count": 3}`))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"zone": "at-load"}, dag.WorkerSelector)
	require.Equal(t, []string{"run"}, dag.DeferredParams)

	// A second eval would read this value.
	t.Setenv("PLACEMENT_ZONE", "at-run")
	runContext := cmnvalue.NewBuiltinContext(map[string]string{"context.run.id": "run-1"})
	evaluated, err := spec.EvaluateDeferredParams(context.Background(), dag, nil, runContext)
	require.NoError(t, err)

	assert.Equal(t, []string{"zone=at-load", "count=3", "run=run-1"}, evaluated.Params)
	assert.JSONEq(t, `{"count":3,"zone":"at-load"}`, evaluated.ParamsJSON)
}

// The run keeps the working directory that its load gave it: the directory of
// its file, which relative build paths read, or the caller's default.
func TestEvaluateDeferredParams_KeepsWorkingDir(t *testing.T) {
	t.Parallel()

	const params = "params:\n  - name: a\n    eval: \"`echo 1`\"\n"
	t.Run("FileDirectory", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		file := filepath.Join(dir, "build.yaml")
		require.NoError(t, os.WriteFile(file, []byte("type: build\n"+params+`steps:
  - id: s
    outputs:
      - name: o
        path: o.txt
    run: echo hi > "${outputs.o}"
`), 0o600))
		dag, err := spec.Load(context.Background(), file)
		require.NoError(t, err)

		evaluated, err := spec.EvaluateDeferredParams(context.Background(), dag, nil, cmnvalue.BuiltinContext{})
		require.NoError(t, err)
		assert.Equal(t, dir, evaluated.WorkingDir)
		assert.False(t, evaluated.WorkingDirExplicit)
	})
	t.Run("DefaultWorkingDir", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		dag, err := spec.LoadYAML(context.Background(), []byte(params+"steps:\n  - run: pwd\n"), spec.WithDefaultWorkingDir(dir))
		require.NoError(t, err)

		evaluated, err := spec.EvaluateDeferredParams(context.Background(), dag, nil, cmnvalue.BuiltinContext{})
		require.NoError(t, err)
		assert.Equal(t, dir, evaluated.WorkingDir)
		assert.True(t, evaluated.WorkingDirExplicit)
	})
}

// A queued run's snapshot has no value for a param with an eval. A rebuild of
// it evaluates nothing, and the run then gives the param its value, and the
// env that reads it.
func TestRebuildFromYAML_LeavesParamEvalToTheRun(t *testing.T) {
	t.Parallel()

	yaml := []byte(`
params:
  - name: mode
    default: full
  - name: stamp
    eval: "${params.mode}-x"
env:
  - DERIVED: ${params.stamp}
steps:
  - run: echo ${params.stamp}
`)
	queued, err := spec.LoadYAML(context.Background(), yaml, spec.WithParams(""))
	require.NoError(t, err)
	assert.Equal(t, []string{"mode=full"}, queued.Params)
	require.Equal(t, []string{"stamp"}, queued.DeferredParams)

	data, err := json.Marshal(queued)
	require.NoError(t, err)
	var snapshot ir.DAG
	require.NoError(t, json.Unmarshal(data, &snapshot))
	require.Equal(t, []string{"stamp"}, snapshot.DeferredParams)

	rebuilt, err := spec.RebuildFromYAML(context.Background(), &snapshot, queued.Params)
	require.NoError(t, err)
	assert.Equal(t, []string{"mode=full"}, rebuilt.Params)
	assert.Equal(t, []string{"stamp"}, rebuilt.DeferredParams)

	evaluated, err := spec.EvaluateDeferredParams(context.Background(), rebuilt, nil, cmnvalue.BuiltinContext{})
	require.NoError(t, err)
	assert.Equal(t, []string{"mode=full", "stamp=full-x"}, evaluated.Params)
	assert.Contains(t, evaluated.Env, "DERIVED=full-x")
	assert.Empty(t, evaluated.DeferredParams)
}
