// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureQueueDispatchRetryTarget_MissingRunReturnsNotQueued(t *testing.T) {
	t.Parallel()

	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	err := ensureQueueDispatchRetryTarget(
		context.Background(),
		repository,
		ir.NewDAGRunRef("retry-test", "missing-run"),
		ir.DAGRunRef{},
	)
	require.Error(t, err)

	var notQueuedErr *queue.DAGRunNotQueuedError
	require.ErrorAs(t, err, &notQueuedErr)
	assert.False(t, notQueuedErr.HasStatus)
}

func TestRetryCommandDoesNotExposeProfileFlag(t *testing.T) {
	t.Parallel()

	cmd := Retry()
	assert.Nil(t, cmd.Flags().Lookup(profileFlag.name))
}

func TestEnsureQueueDispatchRetryTarget_MissingStatusReturnsNotQueued(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := &ir.DAG{
		Name: "retry-test",
		Steps: []ir.Step{
			{Name: "step", Command: "echo hi"},
		},
	}

	_, err := repository.CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	err = ensureQueueDispatchRetryTarget(
		ctx,
		repository,
		ir.NewDAGRunRef(dag.Name, "run-1"),
		ir.DAGRunRef{},
	)
	require.Error(t, err)

	var notQueuedErr *queue.DAGRunNotQueuedError
	require.ErrorAs(t, err, &notQueuedErr)
	assert.False(t, notQueuedErr.HasStatus)
}

func TestRestoreRetryExecutionContext_BackfillsStoredWorkingDirSnapshot(t *testing.T) {
	t.Parallel()

	dagDir := t.TempDir()
	workDir := t.TempDir()
	dag := &ir.DAG{
		Name:       "retry-test",
		Location:   filepath.Join(dagDir, "retry-test.yaml"),
		WorkingDir: workDir,
	}
	status := &ir.DAGRunStatus{}

	require.NoError(t, restoreRetryExecutionContext(
		context.Background(), nil, dag, status, dagrun.WorkDirRef{},
	))

	assert.Equal(t, workDir, status.WorkingDir)
	assert.Equal(t, workDir, dag.WorkingDir)
	assert.True(t, dag.WorkingDirExplicit)
}

func TestRestoreRetryExecutionContext_BackfillsWorkDirSnapshot(t *testing.T) {
	t.Parallel()

	dagDir := t.TempDir()
	attemptWorkDir := t.TempDir()
	dag := &ir.DAG{
		Name:       "retry-test",
		Location:   filepath.Join(dagDir, "retry-test.yaml"),
		WorkingDir: dagDir,
	}
	status := &ir.DAGRunStatus{}
	repository := persis.NewDAGRunRepository(
		testutil.DAGRunStoreStub{},
		&retryWorkDirStore{dir: attemptWorkDir},
		persis.DAGRunRepositoryOptions{},
	)

	require.NoError(t, restoreRetryExecutionContext(
		context.Background(), repository, dag, status,
		dagrun.WorkDirRef{DAGRun: ir.NewDAGRunRef(dag.Name, "run-1")},
	))

	assert.Equal(t, attemptWorkDir, status.WorkingDir)
	assert.Equal(t, attemptWorkDir, dag.WorkingDir)
	assert.True(t, dag.WorkingDirExplicit)
}

type retryWorkDirStore struct {
	dir string
}

func (s *retryWorkDirStore) Materialize(context.Context, dagrun.WorkDirRef) (string, error) {
	return s.dir, nil
}

func (*retryWorkDirStore) Snapshot(context.Context, dagrun.WorkDirRef, string) error {
	return nil
}

func (*retryWorkDirStore) Remove(context.Context, dagrun.WorkDirRef) error {
	return nil
}

// A new run that follows a run reads the file that run came from, also when
// its DAG sets another name. A run of a local DAG reads its own document, not
// another file of its name, and a run that records no file reads none.
func TestRunDefinition(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	const steps = "steps:\n  - run: echo ok\n"
	deploy := write("deploy.yaml", "name: release\ndisabled: true\n"+steps)
	parent := write("parent.yaml", steps+"---\nname: cleanup\n"+steps)
	write("cleanup.yaml", "disabled: true\n"+steps)
	ctx := &Context{Context: t.Context(), Config: &config.Config{}}
	ctx.Config.Paths.DAGsDir = dir

	for _, tc := range []struct {
		name     string
		snapshot *ir.DAG
		disabled bool
	}{
		{name: "FileNamedOtherwise", snapshot: &ir.DAG{Name: "release", SourceFile: deploy}, disabled: true},
		{name: "LocalDAGOfDisabledName", snapshot: &ir.DAG{Name: "cleanup", SourceFile: parent}},
		{name: "NoFile", snapshot: &ir.DAG{Name: "cleanup"}},
		{name: "GoneFile", snapshot: &ir.DAG{Name: "gone", SourceFile: filepath.Join(dir, "gone.yaml"), Disabled: true}, disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.disabled, runDefinition(ctx, tc.snapshot).Disabled)
		})
	}
}

func TestWaitForRetrySourceRelease_WaitsForTerminalRunProcToStop(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "retry-test"}
	repository := &retryReleaseProcRepository{heartbeats: []*proc.ProcHeartbeat{
		retryReleaseHeartbeat(dag.Name, "run-1", "attempt-1", true),
		retryReleaseHeartbeat(dag.Name, "run-1", "attempt-1", true),
		nil,
	}}
	status := &ir.DAGRunStatus{
		Name:      dag.Name,
		DAGRunID:  "run-1",
		AttemptID: "attempt-1",
		Status:    ir.Succeeded,
	}

	err := waitForRetrySourceReleaseFor(
		context.Background(),
		repository,
		dag,
		status,
		time.Second,
		time.Millisecond,
	)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, repository.calls, 3)
	assert.Equal(t, dag.ProcGroup(), repository.groupName)
	assert.Equal(t, ir.NewDAGRunRef(dag.Name, "run-1"), repository.dagRun)
}

func TestWaitForRetrySourceRelease_SkipsActiveStatus(t *testing.T) {
	t.Parallel()

	repository := &retryReleaseProcRepository{
		heartbeats: []*proc.ProcHeartbeat{
			retryReleaseHeartbeat("retry-test", "run-1", "attempt-1", true),
		},
	}
	dag := &ir.DAG{Name: "retry-test"}
	status := &ir.DAGRunStatus{
		Name:     dag.Name,
		DAGRunID: "run-1",
		Status:   ir.Running,
	}

	err := waitForRetrySourceReleaseFor(
		context.Background(),
		repository,
		dag,
		status,
		time.Second,
		time.Millisecond,
	)
	require.NoError(t, err)
	assert.Zero(t, repository.calls)
}

func TestWaitForRetrySourceRelease_TimesOutWhileProcAlive(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "retry-test"}
	repository := &retryReleaseProcRepository{
		alwaysHeartbeat: retryReleaseHeartbeat(dag.Name, "run-1", "attempt-1", true),
	}
	status := &ir.DAGRunStatus{
		Name:      dag.Name,
		DAGRunID:  "run-1",
		AttemptID: "attempt-1",
		Status:    ir.Failed,
	}

	err := waitForRetrySourceReleaseFor(
		context.Background(),
		repository,
		dag,
		status,
		5*time.Millisecond,
		time.Millisecond,
	)
	require.Error(t, err)
	assert.ErrorContains(t, err, "still finalizing")
	assert.NotZero(t, repository.calls)
}

func TestWaitForRetrySourceReleaseRejectsDifferentActiveAttempt(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "retry-test"}
	repository := &retryReleaseProcRepository{heartbeats: []*proc.ProcHeartbeat{
		retryReleaseHeartbeat(dag.Name, "run-1", "attempt-2", true),
	}}
	status := &ir.DAGRunStatus{
		Name:      dag.Name,
		DAGRunID:  "run-1",
		AttemptID: "attempt-1",
		Status:    ir.Failed,
	}

	err := waitForRetrySourceReleaseFor(
		context.Background(),
		repository,
		dag,
		status,
		time.Second,
		time.Millisecond,
	)
	require.Error(t, err)
	assert.ErrorContains(t, err, "another active attempt")
}

type retryReleaseProcRepository struct {
	heartbeats      []*proc.ProcHeartbeat
	alwaysHeartbeat *proc.ProcHeartbeat
	calls           int
	groupName       string
	dagRun          ir.DAGRunRef
}

func (s *retryReleaseProcRepository) LatestHeartbeat(_ context.Context, groupName string, dagRun ir.DAGRunRef) (*proc.ProcHeartbeat, error) {
	s.calls++
	s.groupName = groupName
	s.dagRun = dagRun
	if s.alwaysHeartbeat != nil {
		heartbeat := *s.alwaysHeartbeat
		return &heartbeat, nil
	}
	if len(s.heartbeats) == 0 {
		return nil, nil
	}
	heartbeat := s.heartbeats[0]
	s.heartbeats = s.heartbeats[1:]
	if heartbeat == nil {
		return nil, nil
	}
	copy := *heartbeat
	return &copy, nil
}

func retryReleaseHeartbeat(dagName, runID, attemptID string, fresh bool) *proc.ProcHeartbeat {
	return &proc.ProcHeartbeat{
		DAGRun:    ir.NewDAGRunRef(dagName, runID),
		AttemptID: attemptID,
		Fresh:     fresh,
	}
}
