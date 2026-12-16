// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	runtimeenvtransport "github.com/dagucloud/dagu/v2/internal/runtimeenv/transport"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnqueueCatchupRun_PersistsQueuedCatchupMetadata(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, `name: enqueue-catchup-dag
params: {mode: default, region: north}
steps:
  - name: step1
    run: echo enqueue
`)

	runID := "catchup-run-1"
	scheduleTime := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	window := ir.ScheduleWindow{
		Start:    time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC),
		Next:     time.Date(2026, 2, 7, 13, 0, 0, 0, time.UTC),
		Timezone: "Asia/Tokyo",
	}

	err := scheduler.EnqueueCatchupRun(
		th.Context,
		th.DAGRunRepository,
		th.QueueStore,
		th.Config.Paths.LogDir,
		th.Config.Paths.ArtifactDir,
		th.Config.Paths.BaseConfig,
		"",
		th.Config.Paths.DAGsDir,
		"test-dag",
		dag.DAG,
		runID,
		ir.TriggerTypeCatchUp,
		scheduleTime,
		window,
		"prod",
		`{"mode":"z"}`,
	)
	require.NoError(t, err)

	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
	require.NoError(t, err)

	status, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)

	require.Equal(t, ir.Queued, status.Status)
	require.Equal(t, ir.TriggerTypeCatchUp, status.TriggerType)
	require.Equal(t, stringutil.FormatTime(scheduleTime), status.ScheduleTime)
	require.Equal(t, window, status.ScheduleWindow())
	require.Equal(t, "prod", status.ProfileName)
	require.ElementsMatch(t, []string{"mode=z", "region=north"}, status.ParamsList)
	require.NotEmpty(t, status.Log)
	assert.Contains(t, status.Log, filepath.Join(th.Config.Paths.LogDir, dag.Name))

	items, err := th.QueueStore.List(th.Context, dag.ProcGroup())
	require.NoError(t, err)
	require.Len(t, items, 1)

	ref, err := items[0].Data()
	require.NoError(t, err)
	assert.Equal(t, ir.NewDAGRunRef(dag.Name, runID), *ref)
}

// A restart run whose creation was cut short before its status was written is
// created again: the next restart is derived from the run before it, so the
// same run ID comes back at every scan.
func TestEnqueueCatchupRun_ReplacesIncompleteRestartRun(t *testing.T) {
	t.Parallel()

	for name, cutShort := range map[string]func(t *testing.T, attempt dagrun.Attempt, dagRunsDir string){
		"NoStatusFile": func(*testing.T, dagrun.Attempt, string) {},
		// The status file is created when the attempt is opened, and stays
		// empty until the first status is written.
		"EmptyStatusFile": func(t *testing.T, attempt dagrun.Attempt, _ string) {
			require.NoError(t, attempt.Open(t.Context()))
			require.NoError(t, attempt.Close(t.Context()))
		},
		// A crash in the middle of the first write leaves part of a line.
		"PartialStatusLine": func(t *testing.T, attempt dagrun.Attempt, dagRunsDir string) {
			require.NoError(t, attempt.Open(t.Context()))
			require.NoError(t, attempt.Close(t.Context()))
			files, err := filepath.Glob(filepath.Join(dagRunsDir, "*", "dag-runs", "*", "*", "*", "*", "*", filedagrun.JSONLStatusFile))
			require.NoError(t, err)
			require.Len(t, files, 1)
			require.NoError(t, os.WriteFile(files[0], []byte(`{"name":"cut short`), 0600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			th := test.Setup(t)
			dag := th.DAG(t, `name: enqueue-incomplete-restart
restart_policy: always
restart_wait_sec: 1
steps:
  - run: echo ok
`)
			runID := scheduler.GenerateRestartRunID(dag.Name, "", time.Time{})
			incomplete, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			cutShort(t, incomplete, th.Config.Paths.DAGRunsDir)

			err = scheduler.EnqueueCatchupRun(
				th.Context,
				th.DAGRunRepository,
				th.QueueStore,
				th.Config.Paths.LogDir,
				th.Config.Paths.ArtifactDir,
				th.Config.Paths.BaseConfig,
				"",
				th.Config.Paths.DAGsDir,
				dag.Name,
				dag.DAG,
				runID,
				ir.TriggerTypeRestart,
				time.Now(),
				ir.ScheduleWindow{},
				"",
				"",
			)
			require.NoError(t, err)

			attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
			require.NoError(t, err)
			status, err := attempt.ReadStatus(th.Context)
			require.NoError(t, err)
			assert.Equal(t, ir.Queued, status.Status)

			items, err := th.QueueStore.List(th.Context, dag.ProcGroup())
			require.NoError(t, err)
			assert.Len(t, items, 1)
		})
	}
}

func TestEnqueueCatchupRun_RehydratesFullDAGBeforePersisting(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, `name: enqueue-catchup-dag-full
dotenv: .env.secret
secrets:
  - name: EXPORTED_SECRET
    provider: env
    key: SECRET_SOURCE
steps:
  - name: step1
    run: echo enqueue
`)

	metadataOnly, err := spec.Load(
		th.Context,
		dag.Location,
		spec.OnlyMetadata(),
		spec.WithoutEval(),
		spec.SkipSchemaValidation(),
	)
	require.NoError(t, err)
	require.Empty(t, metadataOnly.Secrets)
	require.Empty(t, metadataOnly.Dotenv)

	runID := "catchup-run-full-dag"
	scheduleTime := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)

	err = scheduler.EnqueueCatchupRun(
		th.Context,
		th.DAGRunRepository,
		th.QueueStore,
		th.Config.Paths.LogDir,
		th.Config.Paths.ArtifactDir,
		th.Config.Paths.BaseConfig,
		"",
		th.Config.Paths.DAGsDir,
		metadataOnly.FileName(),
		metadataOnly,
		runID,
		ir.TriggerTypeCatchUp,
		scheduleTime,
		ir.ScheduleWindow{},
		"",
		"",
	)
	require.NoError(t, err)

	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
	require.NoError(t, err)

	persisted, err := attempt.ReadDAG(th.Context)
	require.NoError(t, err)
	require.Len(t, persisted.Secrets, 1)
	assert.Equal(t, secretref.Ref{
		Name:     "EXPORTED_SECRET",
		Provider: "env",
		Key:      "SECRET_SOURCE",
	}, persisted.Secrets[0])
	require.Equal(t, []string{".env", ".env.secret"}, persisted.Dotenv)
}

func TestEnqueueCatchupRun_RehydratesWorkspaceBaseConfig(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	workspaceBaseConfigDir := workspace.BaseConfigDir(th.Config.Paths.DAGsDir)
	require.NoError(t, os.MkdirAll(filepath.Join(workspaceBaseConfigDir, "ops"), 0o750))
	require.NoError(t, os.WriteFile(th.Config.Paths.BaseConfig, []byte(`
env:
  - GREETING: from-global
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workspaceBaseConfigDir, "ops", "base.yaml"), []byte(`
queue: pool
catchup_window: 6h
overlap_policy: all
env:
  - GREETING: from-workspace
  - OPS_ONLY: only-in-workspace
actions:
  ops.hello:
    input_schema:
      type: object
      additionalProperties: false
    template:
      run: echo hello
`), 0o600))

	dag := th.DAG(t, `name: enqueue-catchup-workspace
labels:
  - workspace=ops
steps:
  - id: hello
    action: ops.hello
`)
	metadataOnly, err := spec.Load(
		th.Context,
		dag.Location,
		spec.WithBaseConfig(th.Config.Paths.BaseConfig),
		spec.WithWorkspaceBaseConfigDir(workspaceBaseConfigDir),
		spec.OnlyMetadata(),
		spec.WithoutEval(),
		spec.SkipSchemaValidation(),
	)
	require.NoError(t, err)

	require.Equal(t, 6*time.Hour, metadataOnly.CatchupWindow)
	require.Equal(t, ir.OverlapPolicyAll, metadataOnly.OverlapPolicy)
	require.Equal(t, "pool", metadataOnly.ProcGroup())

	runID := "catchup-run-workspace"
	// Replaying the same slot after restart must keep a single queue entry.
	for range 2 {
		err = scheduler.EnqueueCatchupRun(
			th.Context,
			th.DAGRunRepository,
			th.QueueStore,
			th.Config.Paths.LogDir,
			th.Config.Paths.ArtifactDir,
			th.Config.Paths.BaseConfig,
			workspaceBaseConfigDir,
			th.Config.Paths.DAGsDir,
			metadataOnly.FileName(),
			metadataOnly,
			runID,
			ir.TriggerTypeCatchUp,
			time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC),
			ir.ScheduleWindow{},
			"",
			"",
		)
		require.NoError(t, err)

	}

	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
	require.NoError(t, err)
	persisted, err := attempt.ReadDAG(th.Context)
	require.NoError(t, err)

	require.Equal(t, metadataOnly.ProcGroup(), persisted.ProcGroup())
	require.Equal(t, metadataOnly.OverlapPolicy, persisted.OverlapPolicy)
	items, err := th.QueueStore.List(th.Context, metadataOnly.ProcGroup())
	require.NoError(t, err)
	require.Len(t, items, 1)

	resolvedEnv, err := runtimeenvtransport.Resolve(th.Context, persisted, nil, runtimeenvtransport.Options{})
	require.NoError(t, err)
	env := buildenv.ToMap(resolvedEnv.Env)
	require.Equal(t, "from-workspace", env["GREETING"])
	require.Equal(t, "only-in-workspace", env["OPS_ONLY"])
}

// A queued catch-up run evaluates its params when it starts, in its own
// process: the scheduler runs no eval and records the params it was given.
func TestEnqueueCatchupRun_LeavesParamEvalToTheRun(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, `name: enqueue-catchup-eval
params:
  - name: mode
    default: full
  - name: stamp
    eval: "${params.mode}-x"
steps:
  - name: step1
    run: echo ${params.stamp}
`)
	metadataOnly, err := spec.Load(th.Context, dag.Location, spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation())
	require.NoError(t, err)

	const runID = "catchup-run-eval"
	err = scheduler.EnqueueCatchupRun(
		th.Context,
		th.DAGRunRepository,
		th.QueueStore,
		th.Config.Paths.LogDir,
		th.Config.Paths.ArtifactDir,
		th.Config.Paths.BaseConfig,
		"",
		th.Config.Paths.DAGsDir,
		metadataOnly.FileName(),
		metadataOnly,
		runID,
		ir.TriggerTypeCatchUp,
		time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC),
		ir.ScheduleWindow{},
		"",
		"",
	)
	require.NoError(t, err)

	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
	require.NoError(t, err)
	persisted, err := attempt.ReadDAG(th.Context)
	require.NoError(t, err)
	assert.Equal(t, []string{"stamp"}, persisted.DeferredParams)
	status, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	assert.Equal(t, []string{"mode=full"}, status.ParamsList)
}

// The DAG of a queued catchup run holds the skills that the DAGs directory
// gives, so the run does not read them again.
func TestEnqueueCatchupRun_RehydratesSkills(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	folder := filepath.Join(th.Config.Paths.DAGsDir, spec.SkillsDirName, "tone")
	require.NoError(t, os.MkdirAll(folder, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "SKILL.md"),
		[]byte("---\nname: tone\ndescription: Rules of the voice\n---\nBe kind.\n"), 0o600))
	file := th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "catchup-skills", []byte(`
steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
      skills: [tone]
`))
	metadataOnly, err := spec.Load(th.Context, file, spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation())
	require.NoError(t, err)

	runID := "catchup-run-skills"
	err = scheduler.EnqueueCatchupRun(
		th.Context,
		th.DAGRunRepository,
		th.QueueStore,
		th.Config.Paths.LogDir,
		th.Config.Paths.ArtifactDir,
		th.Config.Paths.BaseConfig,
		"",
		th.Config.Paths.DAGsDir,
		metadataOnly.FileName(),
		metadataOnly,
		runID,
		ir.TriggerTypeCatchUp,
		time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC),
		ir.ScheduleWindow{},
		"",
		"",
	)
	require.NoError(t, err)

	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(metadataOnly.Name, runID))
	require.NoError(t, err)
	persisted, err := attempt.ReadDAG(th.Context)
	require.NoError(t, err)
	require.Len(t, persisted.Steps, 1)
	require.Len(t, persisted.Steps[0].LLM.Skills, 1)
	assert.Equal(t, "Rules of the voice", persisted.Steps[0].LLM.Skills[0].Description)
}
