// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runctx_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDAGContext_UserEnvsMap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		setup    func(ctx context.Context) context.Context
		expected map[string]string
	}{
		{
			name: "ExcludesOSEnvironment",
			setup: func(ctx context.Context) context.Context {
				dag := &ir.DAG{
					Env: []string{"USER_VAR=user_value"},
				}
				return runctx.NewContext(ctx, dag, "test-run", "test.log")
			},
			expected: map[string]string{
				"USER_VAR": "user_value",
			},
		},
		{
			name: "SecretOverridesEnvs",
			setup: func(ctx context.Context) context.Context {
				dag := &ir.DAG{
					Env: []string{"KEY=from_dag"},
				}
				secrets := []string{"KEY=from_secret"}
				return runctx.NewContext(ctx, dag, "test-run", "test.log",
					runctx.WithSecrets(secrets),
				)
			},
			expected: map[string]string{
				"KEY": "from_secret",
			},
		},
		{
			name: "CombinesAllSources",
			setup: func(ctx context.Context) context.Context {
				dag := &ir.DAG{
					Env: []string{"DAG_VAR=dag_value"},
				}
				secrets := []string{"SECRET_VAR=secret_value"}
				return runctx.NewContext(ctx, dag, "test-run", "test.log",
					runctx.WithSecrets(secrets),
				)
			},
			expected: map[string]string{
				"DAG_VAR":    "dag_value",
				"SECRET_VAR": "secret_value",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			ctx = tt.setup(ctx)
			rCtx := runctx.GetContext(ctx)

			result := rCtx.UserEnvsMap()

			for key, expectedValue := range tt.expected {
				assert.Equal(t, expectedValue, result[key], "key %s should have value %s", key, expectedValue)
			}
			// Ensure OS env is not included (PATH should not be in result)
			_, hasPath := result["PATH"]
			assert.False(t, hasPath, "UserEnvsMap should not include OS environment variables like PATH")
		})
	}
}

func TestNewContext_DAGParamsJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		paramsJSON string
		expectSet  bool
	}{
		{
			name:       "JSONPresent",
			paramsJSON: `{"key":"value"}`,
			expectSet:  true,
		},
		{
			name:       "JSONEmpty",
			paramsJSON: "",
			expectSet:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			dag := &ir.DAG{Name: "test-dag", ParamsJSON: tt.paramsJSON}
			ctx = runctx.NewContext(ctx, dag, "run-1", "test.log")
			rCtx := runctx.GetContext(ctx)
			result := rCtx.UserEnvsMap()

			if tt.expectSet {
				assert.Equal(t, tt.paramsJSON, result[runenv.EnvKeyDAGParamsJSON])
				assert.Equal(t, tt.paramsJSON, result[runenv.EnvKeyDAGParamsJSONCompat])
			} else {
				_, ok := result[runenv.EnvKeyDAGParamsJSON]
				assert.False(t, ok, "DAG_PARAMS_JSON should not be set")
				_, ok = result[runenv.EnvKeyDAGParamsJSONCompat]
				assert.False(t, ok, "DAGU_PARAMS_JSON should not be set")
			}
		})
	}
}

func TestNewContext_DAGWikiDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		wikiDir   string
		labels    []string
		expected  string
		expectSet bool
	}{
		{
			name:      "ConfigHasWikiDir",
			wikiDir:   "/tmp/wiki",
			expected:  filepath.Join("/tmp/wiki", "test-dag"),
			expectSet: true,
		},
		{
			name:      "WorkspaceLabelUsesWorkspaceScopedWikiDir",
			wikiDir:   "/tmp/wiki",
			labels:    []string{"workspace=ops"},
			expected:  filepath.Join("/tmp/wiki", "ops", "test-dag"),
			expectSet: true,
		},
		{
			name:      "ConflictingWorkspaceLabelsUseUnscopedWikiDir",
			wikiDir:   "/tmp/wiki",
			labels:    []string{"workspace=ops", "workspace=prod"},
			expected:  filepath.Join("/tmp/wiki", "test-dag"),
			expectSet: true,
		},
		{
			name:      "WikiDirEmpty",
			wikiDir:   "",
			expectSet: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &config.Config{}
			cfg.Paths.WikiDir = tt.wikiDir
			ctx := config.WithConfig(context.Background(), cfg)
			dag := &ir.DAG{Name: "test-dag", Labels: ir.NewLabels(tt.labels)}
			ctx = runctx.NewContext(ctx, dag, "run-1", "test.log")
			rCtx := runctx.GetContext(ctx)
			result := rCtx.UserEnvsMap()

			if tt.expectSet {
				assert.Equal(t, tt.expected, result[runenv.EnvKeyDAGWikiDir])
				assert.Equal(t, tt.expected, result[runenv.EnvKeyDAGDocsDir])
			} else {
				_, wikiSet := result[runenv.EnvKeyDAGWikiDir]
				_, docsSet := result[runenv.EnvKeyDAGDocsDir]
				assert.False(t, wikiSet, "DAG_WIKI_DIR should not be set")
				assert.False(t, docsSet, "DAG_DOCS_DIR should not be set")
			}
		})
	}
}

// The Wiki directory of a DAG named after a Windows device holds files on
// every system. Linux and macOS keep the directory that earlier versions used.
func TestNewContext_DAGWikiDirDeviceName(t *testing.T) {
	t.Parallel()

	wikiDir := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.WikiDir = wikiDir
	ctx := config.WithConfig(context.Background(), cfg)
	dag := &ir.DAG{Name: "nul", Labels: ir.NewLabels([]string{"workspace=nul"})}
	ctx = runctx.NewContext(ctx, dag, "run-1", "test.log")
	dir := runctx.GetContext(ctx).UserEnvsMap()[runenv.EnvKeyDAGWikiDir]

	require.NoError(t, os.MkdirAll(dir, 0o750))
	file := filepath.Join(dir, "notes.md")
	require.NoError(t, os.WriteFile(file, []byte("notes"), 0o600))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "notes", string(data))

	if runtime.GOOS != "windows" {
		assert.Equal(t, filepath.Join(wikiDir, "nul", "nul"), dir)
	}
}

// Windows drops a trailing dot from a directory name, so the Wiki directory
// of etl. is never the one of etl.
func TestNewContext_DAGWikiDirKeepsTrailingDotApart(t *testing.T) {
	t.Parallel()

	wikiDir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(wikiDir, "etl"), 0o750))
	cfg := &config.Config{}
	cfg.Paths.WikiDir = wikiDir
	ctx := config.WithConfig(context.Background(), cfg)
	ctx = runctx.NewContext(ctx, &ir.DAG{Name: "etl."}, "run-1", "test.log")

	dir := runctx.GetContext(ctx).UserEnvsMap()[runenv.EnvKeyDAGWikiDir]
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte("etl."), 0o600))
	assert.NoFileExists(t, filepath.Join(wikiDir, "etl", "notes.md"))
}

// Earlier versions used the raw DAG name for the Wiki directory, which
// Windows 11 accepts even for a device name such as con, so it is still used.
func TestNewContext_DAGWikiDirKeepsRawName(t *testing.T) {
	t.Parallel()

	wikiDir := t.TempDir()
	raw := filepath.Join(wikiDir, "con")
	require.NoError(t, os.Mkdir(raw, 0o750))
	cfg := &config.Config{}
	cfg.Paths.WikiDir = wikiDir
	ctx := config.WithConfig(context.Background(), cfg)
	ctx = runctx.NewContext(ctx, &ir.DAG{Name: "con"}, "run-1", "test.log")

	assert.Equal(t, raw, runctx.GetContext(ctx).UserEnvsMap()[runenv.EnvKeyDAGWikiDir])
}

func TestNewContext_DAGWikiDirRequiresConfig(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dag := &ir.DAG{Name: "test-dag"}
	ctx = runctx.NewContext(ctx, dag, "run-1", "test.log")
	rCtx := runctx.GetContext(ctx)
	result := rCtx.UserEnvsMap()

	_, wikiSet := result[runenv.EnvKeyDAGWikiDir]
	_, docsSet := result[runenv.EnvKeyDAGDocsDir]
	assert.False(t, wikiSet, "DAG_WIKI_DIR should not be set when no config is in context")
	assert.False(t, docsSet, "DAG_DOCS_DIR should not be set when no config is in context")
}

func TestNewContext_DAGRunWorkDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		workDir   string
		expectSet bool
	}{
		{name: "WorkDirSet", workDir: "/data/dag-runs/my-dag/work", expectSet: true},
		{name: "WorkDirEmpty", workDir: "", expectSet: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dag := &ir.DAG{Name: "test-dag"}
			var opts []runctx.ContextOption
			if tt.workDir != "" {
				opts = append(opts, runctx.WithWorkDir(tt.workDir))
			}
			ctx = runctx.NewContext(ctx, dag, "run-1", "test.log", opts...)
			rCtx := runctx.GetContext(ctx)
			result := rCtx.UserEnvsMap()
			if tt.expectSet {
				assert.Equal(t, tt.workDir, result[runenv.EnvKeyDAGRunWorkDir])
			} else {
				_, ok := result[runenv.EnvKeyDAGRunWorkDir]
				assert.False(t, ok, "DAG_RUN_WORK_DIR should not be set")
			}
		})
	}
}

// DAG_DIR is the weakest value of the run, so the DAG keeps a value of its
// own, while ${context.paths.dag_dir} always holds the folder of the DAG.
func TestNewContext_DAGDir(t *testing.T) {
	t.Parallel()

	const dagDir = "/dags/etl"
	tests := []struct {
		name   string
		env    []string
		params []string
		want   string
	}{
		{name: "Folder", want: dagDir},
		{name: "OwnEnv", env: []string{"DAG_DIR=/opt/etl"}, want: "/opt/etl"},
		{name: "OwnParam", params: []string{"DAG_DIR=/opt/etl"}, want: "/opt/etl"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag := &ir.DAG{
				Name: "etl",
				Env:  append(slices.Clone(tt.env), "SCRIPTS=${DAG_DIR}/scripts", "REF=${context.paths.dag_dir}"),
			}
			ctx := runctx.NewContext(context.Background(), dag, "run-1", "test.log",
				runctx.WithDAGDir(dagDir),
				runctx.WithParams(tt.params),
			)

			envs := runctx.GetContext(ctx).UserEnvsMap()
			assert.Equal(t, tt.want, envs[runenv.EnvKeyDAGDir])
			assert.Equal(t, tt.want+"/scripts", envs["SCRIPTS"])
			assert.Equal(t, dagDir, envs["REF"])
		})
	}
}

// A run without a folder has no DAG_DIR, also when its parent run or the Dagu
// process has one: that names the folder of another DAG.
func TestNewContext_DAGDirOfOtherRun(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Core.BaseEnv = config.NewBaseEnv([]string{"DAG_DIR=/outer/dags"})
	ctx := runctx.NewContext(config.WithConfig(context.Background(), cfg), &ir.DAG{Name: "child"}, "run-1", "test.log",
		runctx.WithInheritedEnvs([]cmnvalue.EnvEntry{
			{Key: runenv.EnvKeyDAGDir, Value: "/parent/dags", Source: cmnvalue.EnvSourceDAGEnv},
		}),
	)

	_, found := runctx.GetContext(ctx).EnvScope.Get(runenv.EnvKeyDAGDir)
	assert.False(t, found)
}

// The payload file of a webhook run reaches the steps as WEBHOOK_PAYLOAD_FILE.
func TestNewContext_WebhookPayloadFile(t *testing.T) {
	t.Parallel()

	const payloadFile = "/tmp/dagu-webhook-1/payload"
	ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "test-dag"}, "run-1", "test.log",
		runctx.WithWebhookPayloadFile(payloadFile))
	assert.Equal(t, payloadFile, runctx.GetContext(ctx).UserEnvsMap()[runenv.EnvKeyWebhookPayloadFile])
}

func TestNewContext_DAGRunArtifactsDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		artifactDir string
		expectSet   bool
	}{
		{name: "ArtifactDirSet", artifactDir: "/data/artifacts/test-dag/dag-run_20260412_000000Z_run-1", expectSet: true},
		{name: "ArtifactDirEmpty", artifactDir: "", expectSet: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dag := &ir.DAG{Name: "test-dag"}
			var opts []runctx.ContextOption
			if tt.artifactDir != "" {
				opts = append(opts, runctx.WithArtifactDir(tt.artifactDir))
			}
			ctx = runctx.NewContext(ctx, dag, "run-1", "test.log", opts...)
			rCtx := runctx.GetContext(ctx)
			result := rCtx.UserEnvsMap()
			if tt.expectSet {
				assert.Equal(t, tt.artifactDir, result[runenv.EnvKeyDAGRunArtifactsDir])
			} else {
				_, ok := result[runenv.EnvKeyDAGRunArtifactsDir]
				assert.False(t, ok, "DAG_RUN_ARTIFACTS_DIR should not be set")
			}
		})
	}
}

func TestNewContext_DAGEnvCanReferenceRuntimeManagedDirs(t *testing.T) {
	t.Parallel()

	artifactDir := filepath.Join(t.TempDir(), "artifacts", "run-1")

	dag := &ir.DAG{
		Name: "test-dag",
		Env: []string{
			"DAG_RUN_ARTIFACTS_DIR=/tmp/wrong-artifacts",
			"WORK_DIR=${DAG_RUN_ARTIFACTS_DIR}",
			"CURRENT_IDEA_PATH=${WORK_DIR}/current_idea.md",
		},
	}

	ctx := context.Background()
	ctx = runctx.NewContext(ctx, dag, "run-1", "test.log",
		runctx.WithArtifactDir(artifactDir),
	)

	result := runctx.GetContext(ctx).UserEnvsMap()
	assert.Equal(t, artifactDir, result["WORK_DIR"])
	assert.Equal(t, filepath.Join(artifactDir, "current_idea.md"), filepath.Clean(result["CURRENT_IDEA_PATH"]))
	assert.Equal(t, artifactDir, result[runenv.EnvKeyDAGRunArtifactsDir])
}

func TestNewContext_DAGEnvCanReferenceBuiltInRunContext(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "run.log")
	workDir := filepath.Join(tmpDir, "work")
	artifactDir := filepath.Join(tmpDir, "artifacts")
	startedAt := "2026-03-13T10:00:01Z"
	scheduledAt := "2026-03-13T10:00:00Z"
	profileResolvedAt := "2026-03-13T09:59:00Z"

	dag := &ir.DAG{
		Name: "daily",
		Env: []string{
			"DAG_REF=${context.dag.name}",
			"RUN_REF=${context.run.id}",
			"ATTEMPT_REF=${context.attempt.id}",
			"TRIGGER_REF=${context.trigger.type}",
			"TRIGGER_ACTOR_REF=${context.trigger.actor}",
			"STARTED_REF=${context.attempt.started_at}",
			"SCHEDULED_REF=${context.run.scheduled_at}",
			"INTERVAL_START_REF=${context.run.interval_start}",
			"INTERVAL_END_REF=${context.run.interval_end}",
			"NEXT_SCHEDULED_REF=${context.run.next_scheduled_at}",
			"TIMEZONE_REF=${context.run.timezone}",
			"ROOT_NAME_REF=${context.run.root_name}",
			"ROOT_ID_REF=${context.run.root_id}",
			"LOG_REF=${context.paths.log_file}",
			"WORK_REF=${context.paths.work_dir}",
			"ARTIFACT_REF=${context.paths.artifacts_dir}",
			"PROFILE_REF=${context.profile.name}",
			"PROFILE_AT_REF=${context.profile.resolved_at}",
		},
	}

	ctx := runctx.NewContext(context.Background(), dag, "run-1", logFile,
		runctx.WithAttemptID("attempt-1"),
		runctx.WithRootDAGRun(ir.NewDAGRunRef("root", "root-run-1")),
		runctx.WithTriggerType(ir.TriggerTypeScheduler),
		runctx.WithTriggerActor("alice"),
		runctx.WithRunStartedAt(startedAt),
		runctx.WithScheduleTime(scheduledAt),
		runctx.WithScheduleWindow(ir.ScheduleWindow{
			Start:    time.Date(2026, 3, 13, 9, 0, 0, 0, time.UTC),
			Next:     time.Date(2026, 3, 13, 11, 0, 0, 0, time.UTC),
			Timezone: "Asia/Tokyo",
		}),
		runctx.WithWorkDir(workDir),
		runctx.WithArtifactDir(artifactDir),
		runctx.WithRuntimeProfile("prod", profileResolvedAt, nil),
	)

	envs := runctx.GetContext(ctx).UserEnvsMap()
	assert.Equal(t, "daily", envs["DAG_REF"])
	assert.Equal(t, "run-1", envs["RUN_REF"])
	assert.Equal(t, "attempt-1", envs["ATTEMPT_REF"])
	assert.Equal(t, "scheduler", envs["TRIGGER_REF"])
	assert.Equal(t, "alice", envs["TRIGGER_ACTOR_REF"])
	assert.Equal(t, startedAt, envs["STARTED_REF"])
	assert.Equal(t, scheduledAt, envs["SCHEDULED_REF"])
	assert.Equal(t, "2026-03-13T09:00:00Z", envs["INTERVAL_START_REF"])
	assert.Equal(t, scheduledAt, envs["INTERVAL_END_REF"])
	assert.Equal(t, "2026-03-13T11:00:00Z", envs["NEXT_SCHEDULED_REF"])
	assert.Equal(t, "Asia/Tokyo", envs["TIMEZONE_REF"])
	assert.Equal(t, "root", envs["ROOT_NAME_REF"])
	assert.Equal(t, "root-run-1", envs["ROOT_ID_REF"])
	assert.Equal(t, logFile, envs["LOG_REF"])
	assert.Equal(t, workDir, envs["WORK_REF"])
	assert.Equal(t, artifactDir, envs["ARTIFACT_REF"])
	assert.Equal(t, "prod", envs["PROFILE_REF"])
	assert.Equal(t, profileResolvedAt, envs["PROFILE_AT_REF"])
}

// The contextId of an A2A run's task reaches the run as an env value and
// as ${context.a2a.context_id}. Other runs have neither, so the reference
// keeps its text.
func TestNewContext_A2AContextID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		opts    []runctx.ContextOption
		wantEnv string
		wantRef string
	}{
		{
			name:    "Sent",
			opts:    []runctx.ContextOption{runctx.WithTriggerType(ir.TriggerTypeA2A), runctx.WithA2AContextID("conv-abc")},
			wantEnv: "conv-abc",
			wantRef: "conv-abc",
		},
		{
			name:    "NotSent",
			opts:    []runctx.ContextOption{runctx.WithTriggerType(ir.TriggerTypeA2A)},
			wantEnv: "run-1",
			wantRef: "run-1",
		},
		{
			name:    "NotA2A",
			opts:    []runctx.ContextOption{runctx.WithTriggerType(ir.TriggerTypeManual)},
			wantRef: "${context.a2a.context_id}",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dag := &ir.DAG{Name: "agent", Env: []string{"CONTEXT_REF=${context.a2a.context_id}"}}
			ctx := runctx.NewContext(context.Background(), dag, "run-1", "dag.log", tt.opts...)
			rCtx := runctx.GetContext(ctx)

			got, found := rCtx.EnvScope.Get(runenv.EnvKeyA2AContextID)
			assert.Equal(t, tt.wantEnv != "", found)
			assert.Equal(t, tt.wantEnv, got)
			assert.Equal(t, tt.wantRef, rCtx.UserEnvsMap()["CONTEXT_REF"])
		})
	}
}

func TestNewContext_A2AContextKey(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		opts []runctx.ContextOption
		want string
	}{
		{"A2A", []runctx.ContextOption{runctx.WithTriggerType(ir.TriggerTypeA2A), runctx.WithA2AContextID("ctx"), runctx.WithA2AContextKey("context-key")}, "context-key"},
		{"Resume", []runctx.ContextOption{runctx.WithTriggerType(ir.TriggerTypeRetry), runctx.WithA2AContextID("ctx"), runctx.WithA2AContextKey("context-key")}, "context-key"},
		{"Missing", []runctx.ContextOption{runctx.WithTriggerType(ir.TriggerTypeManual)}, "${context.a2a.context_key}"},
		{"Legacy", []runctx.ContextOption{runctx.WithTriggerType(ir.TriggerTypeA2A), runctx.WithA2AContextID("ctx")}, "${context.a2a.context_key}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dag := &ir.DAG{Name: "agent", Env: []string{"CONTEXT_KEY=${context.a2a.context_key}"}}
			ctx := runctx.NewContext(context.Background(), dag, "run-1", "dag.log", tt.opts...)
			assert.Equal(t, tt.want, runctx.GetContext(ctx).UserEnvsMap()["CONTEXT_KEY"])
		})
	}
}

func TestNewContext_DAGEnvDoesNotExposeRootFieldsForRootRun(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name: "root",
		Env: []string{
			"ROOT_NAME_REF=${context.run.root_name}",
			"ROOT_ID_REF=${context.run.root_id}",
		},
	}

	ctx := runctx.NewContext(context.Background(), dag, "run-1", "dag.log",
		runctx.WithRootDAGRun(ir.NewDAGRunRef("root", "run-1")),
	)

	envs := runctx.GetContext(ctx).UserEnvsMap()
	assert.Equal(t, "${context.run.root_name}", envs["ROOT_NAME_REF"])
	assert.Equal(t, "${context.run.root_id}", envs["ROOT_ID_REF"])
}

func TestNewContext_DAGEnvUsesRuntimeParamsOption(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name:   "test-dag",
		Params: []string{"target=stored"},
		ParamDefs: []ir.ParamDef{{
			Name: "target",
			Type: ir.ParamDefTypeString,
		}},
		Env: []string{
			"TARGET=${params.target}",
		},
	}

	ctx := runctx.NewContext(context.Background(), dag, "run-1", "test.log",
		runctx.WithParams([]string{"target=runtime"}),
	)

	result := runctx.GetContext(ctx).UserEnvsMap()
	assert.Equal(t, "runtime", result["TARGET"])
}

// Loading already resolved the DAG's own root env entries, so run setup only
// completes references that need the run, and inserted text stays as loading
// left it. Base-config entries before the span and run-time entries after it
// keep the full runtime pass.
func TestNewContext_RootEnvCompletion(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name:      "test-dag",
		Params:    []string{"variable=$INSERTED/data"},
		ParamDefs: []ir.ParamDef{{Name: "variable", Type: ir.ParamDefTypeString}},
		Env: []string{
			"BASE=${context.run.id}/base",
			"INSERTED=expanded",
			"COPY=$INSERTED/data",
			`ESC=p\$INSERTED`,
			"REF=${env.INSERTED}",
			"PARAM=${params.variable}",
			"RUN=$INSERTED/data-${context.run.id}",
			"MANAGED=$DAG_RUN_ID",
			"PROFILE=$PROFILE_DEFAULT",
			"FROM_BASE=$BASE",
			"DOTENV=${INSERTED}-${params.variable}",
		},
		RootEnvSpan: ir.EnvSpan{Start: 1, End: 10},
	}

	ctx := runctx.NewContext(context.Background(), dag, "run-1", "test.log",
		runctx.WithParams(dag.Params),
		runctx.WithRuntimeProfileValues([]string{"PROFILE_DEFAULT=profile"}, nil, nil, nil),
	)

	result := runctx.GetContext(ctx).UserEnvsMap()
	for key, want := range map[string]string{
		"BASE":      "run-1/base",
		"COPY":      "$INSERTED/data",
		"ESC":       `p\$INSERTED`,
		"REF":       "${env.INSERTED}",
		"PARAM":     "${params.variable}",
		"RUN":       "$INSERTED/data-run-1",
		"MANAGED":   "run-1",
		"PROFILE":   "profile",
		"FROM_BASE": "run-1/base",
		"DOTENV":    "expanded-$INSERTED/data",
	} {
		assert.Equal(t, want, result[key], key)
	}
}

func TestNewContext_DAGEnvOverridesParamsCaseInsensitiveOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows environment variables are case-insensitive")
	}

	dag := &ir.DAG{
		Name:   "test-dag",
		Params: []string{"target=stored"},
		ParamDefs: []ir.ParamDef{{
			Name: "target",
			Type: ir.ParamDefTypeString,
		}},
		Env: []string{
			"TARGET=${params.target}",
		},
	}

	ctx := runctx.NewContext(context.Background(), dag, "run-1", "test.log",
		runctx.WithParams([]string{"target=runtime"}),
	)

	result := runctx.GetContext(ctx).UserEnvsMap()
	assert.Equal(t, "runtime", result["TARGET"])
	assert.NotContains(t, result, "target")
}

func TestNewContext_DefaultProfileEnvsHaveLowestUserPrecedence(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name: "test-dag",
		Env: []string{
			"FROM_DEFAULT=${DEFAULT_ONLY}",
			"SHARED=dag",
			"SECRET_SHARED=dag",
		},
	}

	ctx := runctx.NewContext(context.Background(), dag, "run-1", "test.log",
		runctx.WithDefaultEnvVars("DEFAULT_ONLY=global", "SHARED=global"),
		runctx.WithDefaultSecrets([]string{"SECRET_ONLY=default-secret", "SECRET_SHARED=default-secret"}),
		runctx.WithEnvVars("SHARED=selected-profile", "SECRET_SHARED=selected-profile"),
	)

	result := runctx.GetContext(ctx).UserEnvsMap()
	assert.Equal(t, "global", result["DEFAULT_ONLY"])
	assert.Equal(t, "global", result["FROM_DEFAULT"])
	assert.Equal(t, "selected-profile", result["SHARED"])
	assert.Equal(t, "default-secret", result["SECRET_ONLY"])
	assert.Equal(t, "selected-profile", result["SECRET_SHARED"])
}

func TestInheritedEnvs(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "parent", Env: []string{"SHARED=dag", "DAG_ONLY=dag"}}
	ctx := runctx.NewContext(context.Background(), dag, "run-1", "test.log",
		runctx.WithRuntimeProfileValues(
			[]string{"DEFAULT_ONLY=default"},
			[]string{"DEFAULT_SECRET=default-secret"},
			[]string{"SHARED=profile", "PROFILE_ONLY=profile"},
			[]string{"PROFILE_SECRET=profile-secret"},
		),
		runctx.WithEnvVars("EXTRA=extra"),
		runctx.WithSecrets([]string{"DAG_SECRET=dag-secret"}),
	)

	inherited := make(map[string]string)
	for _, entry := range runctx.GetContext(ctx).InheritedEnvs() {
		inherited[entry.Key] = entry.Value
	}
	assert.Equal(t, "dag", inherited["SHARED"])
	assert.Equal(t, "dag", inherited["DAG_ONLY"])
	assert.Equal(t, "extra", inherited["EXTRA"])
	assert.Equal(t, "dag-secret", inherited["DAG_SECRET"])
	assert.NotContains(t, inherited, "DEFAULT_ONLY")
	assert.NotContains(t, inherited, "DEFAULT_SECRET")
	assert.NotContains(t, inherited, "PROFILE_ONLY")
	assert.NotContains(t, inherited, "PROFILE_SECRET")
}

func TestNewContext_InheritedEnvs(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name: "child",
		Env:  []string{"DAG_VAR=child-env"},
	}
	ctx := runctx.NewContext(context.Background(), dag, "run-1", "test.log",
		runctx.WithParams([]string{"PARAM_VAR=child-param"}),
		runctx.WithSecrets([]string{"CHILD_SECRET=child-secret"}),
		runctx.WithInheritedEnvs([]cmnvalue.EnvEntry{
			{Key: "PARAM_VAR", Value: "parent-param", Source: cmnvalue.EnvSourceParam},
			{Key: "DAG_VAR", Value: "parent-env", Source: cmnvalue.EnvSourceDAGEnv},
			{Key: "CHILD_SECRET", Value: "parent-secret", Source: cmnvalue.EnvSourceSecret},
			{Key: "INHERITED_SECRET", Value: "inherited-secret", Source: cmnvalue.EnvSourceSecret},
			{Key: "ONLY_PARENT", Value: "inherited", Source: cmnvalue.EnvSourceDAGEnv},
			{Key: runenv.EnvKeyDAGRunArtifactsDir, Value: "/parent/artifacts", Source: cmnvalue.EnvSourceDAGEnv},
		}),
	)

	rCtx := runctx.GetContext(ctx)
	envs := rCtx.UserEnvsMap()
	// Inherited parent values are ambient: every value the child declares or
	// resolves for itself wins on conflict, including params the calling step
	// passed.
	assert.Equal(t, "child-param", envs["PARAM_VAR"])
	assert.Equal(t, "child-env", envs["DAG_VAR"])
	assert.Equal(t, "child-secret", envs["CHILD_SECRET"])
	// A name the child does not define still inherits the parent value.
	assert.Equal(t, "inherited", envs["ONLY_PARENT"])
	// Run values describe the parent run, so a child without artifact storage
	// has no artifact directory.
	_, found := rCtx.EnvScope.Get(runenv.EnvKeyDAGRunArtifactsDir)
	assert.False(t, found)

	// Provenance survives the run boundary so secret-aware handling still
	// applies: pass_env and output masking must keep seeing the secret.
	entry, ok := rCtx.EnvScope.GetEntry("INHERITED_SECRET")
	require.True(t, ok)
	assert.Equal(t, cmnvalue.EnvSourceSecret, entry.Source)
	assert.NotContains(t, rCtx.PassableEnvs(), "INHERITED_SECRET=inherited-secret")
}

func TestNewContext_AllEnvsUsesFilteredBaseEnv(t *testing.T) {
	t.Setenv("EXEC_CONTEXT_HOST_ONLY", "host-value")

	cfg := &config.Config{}
	cfg.Core.BaseEnv = config.NewBaseEnv([]string{
		"PATH=/usr/bin:/bin",
		"EXEC_CONTEXT_ALLOWED=allowed",
		"KUBERNETES_SERVICE_HOST=10.0.0.1",
		"KUBERNETES_SERVICE_PORT=443",
		"DAGU_HOME=/srv/dagu",
		"DAGU_AUTH_BASIC_PASSWORD=server-password",
		// A step that starts dagu passes on the values of its own run.
		"DAG_RUN_ARTIFACTS_DIR=/outer/artifacts",
	})

	ctx := config.WithConfig(context.Background(), cfg)
	dag := &ir.DAG{
		Name: "test-dag",
		Env:  []string{"DAG_VAR=dag", "FROM_CREDENTIAL=${env.DAGU_AUTH_BASIC_PASSWORD}"},
	}

	ctx = runctx.NewContext(ctx, dag, "run-1", "test.log")
	rCtx := runctx.GetContext(ctx)
	envs := rCtx.AllEnvs()

	assert.Contains(t, envs, "PATH=/usr/bin:/bin")
	assert.Contains(t, envs, "EXEC_CONTEXT_ALLOWED=allowed")
	assert.Contains(t, envs, "KUBERNETES_SERVICE_HOST=10.0.0.1")
	assert.Contains(t, envs, "KUBERNETES_SERVICE_PORT=443")
	assert.Contains(t, envs, "DAG_VAR=dag")
	assert.Contains(t, envs, "DAGU_HOME=/srv/dagu")
	assert.NotContains(t, envs, "EXEC_CONTEXT_HOST_ONLY=host-value")
	assert.NotContains(t, envs, "DAG_RUN_ARTIFACTS_DIR=/outer/artifacts")
	// Dagu's own credentials reach neither the step nor a DAG env entry that
	// names one.
	for _, env := range envs {
		assert.NotContains(t, env, "server-password")
	}
}

func TestPendingStepRetryJSON(t *testing.T) {
	t.Parallel()

	t.Run("MarshalUsesDurationString", func(t *testing.T) {
		t.Parallel()

		data, err := json.Marshal(ir.PendingStepRetry{
			StepName: "step1",
			Interval: 2 * time.Second,
		})
		require.NoError(t, err)
		assert.JSONEq(t, `{"stepName":"step1","interval":"2s"}`, string(data))
	})

	t.Run("MarshalKeepsHTMLCharacters", func(t *testing.T) {
		t.Parallel()

		data, err := jsonutil.MarshalUnescaped(ir.PendingStepRetry{
			StepName: "a&b <x>",
			Interval: 2 * time.Second,
		})
		require.NoError(t, err)
		assert.Equal(t, `{"stepName":"a&b <x>","interval":"2s"}`, string(data))
	})

	t.Run("UnmarshalSupportsLegacyNumericInterval", func(t *testing.T) {
		t.Parallel()

		var retry ir.PendingStepRetry
		err := json.Unmarshal([]byte(`{"stepName":"step1","interval":2000000000}`), &retry)
		require.NoError(t, err)
		assert.Equal(t, "step1", retry.StepName)
		assert.Equal(t, 2*time.Second, retry.Interval)
	})
}

func TestInferredSkillToolsStayOutOfSharedDAGEnvironment(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		Env: []string{"PATH=/image/bin", "USER_VAR=user"},
		Tools: &ir.ToolConfig{Packages: []ir.ToolPackage{{
			Package: "nodejs/node", InferredForHarnessSkills: true,
		}}},
	}
	ctx := runctx.NewContext(t.Context(), dag, "run", "run.log",
		runctx.WithToolEnvs("PATH=/worker/bin", "DAGU_TOOLS_MANIFEST=/worker/manifest.json"),
		runctx.WithEnvVars("EXTRA=value"))
	rCtx := runctx.GetContext(ctx)
	require.Equal(t, "/image/bin", rCtx.UserEnvsMap()["PATH"])
	require.NotContains(t, rCtx.UserEnvsMap(), "DAGU_TOOLS_MANIFEST")
	require.Equal(t, "value", rCtx.UserEnvsMap()["EXTRA"])
	require.Equal(t, "/worker/bin", rCtx.HarnessSkillToolEnvs["PATH"])
	require.Equal(t, "/worker/manifest.json", rCtx.HarnessSkillToolEnvs["DAGU_TOOLS_MANIFEST"])
	require.NotContains(t, rCtx.PassableEnvs(), "PATH=/worker/bin")
}
