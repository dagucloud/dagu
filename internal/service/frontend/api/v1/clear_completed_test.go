// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dagrun/execution"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type clearFixture struct {
	api     *API
	dag     *ir.DAG
	attempt dagrun.Attempt
	status  *ir.DAGRunStatus
	input   runtime.ClearInput
}

func completedClearSource(t *testing.T, status ir.Status) clearFixture {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	repo := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "demo", Steps: []ir.Step{{Name: "a"}, {Name: "side"}, {Name: "join", Depends: []string{"a", "side"}}}}
	dag.Steps[0].RetryPolicy.Limit = 1
	att, err := repo.CreateAttempt(ctx, dag, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	st := ir.InitialStatus(dag)
	st.DAGRunID = "run"
	st.AttemptID = att.ID()
	st.Status = status
	for i, n := range st.Nodes {
		if i == 2 && status == ir.Failed {
			n.Status = ir.NodeAborted
			n.Error = runtime.ErrUpstreamFailed.Error()
			n.UpstreamBlock = n.Error
			continue
		}
		n.Status = ir.NodeSucceeded
		if i == 0 {
			n.RetryCount = 1
			if status != ir.Succeeded {
				n.Status = ir.NodeFailed
				n.Error = "exit 1"
			}
		}
		path := filepath.Join(dir, n.Step.Name+".log")
		require.NoError(t, os.WriteFile(path, []byte("original"), 0600))
		n.Stdout = path
		n.Stderr = path
		n.ExecutionID = uuid.NewString()
		n.ExecutionAttemptID = att.ID()
		l := execution.Log{Path: path, End: 8}
		require.NoError(t, execution.For(att).Save(att.(attemptDirProvider).Dir(), execution.Record{ID: n.ExecutionID, Step: n.Step.Name, Stdout: l, Stderr: l}))
	}
	require.NoError(t, att.Open(ctx))
	require.NoError(t, att.Write(ctx, st))
	require.NoError(t, att.Close(ctx))
	cfg := &config.Config{}
	cfg.Paths.LogDir = dir
	cfg.Paths.Executable = filepath.Join(dir, "missing-dagu")
	a := &API{config: cfg, procRepository: &manualStepProcRepository{}, dagRunRepository: repo, subCmdBuilder: launcher.NewSubCmdBuilder(cfg)}
	return clearFixture{a, dag, att, &st, runtime.ClearInput{Run: st.DAGRun(), AttemptID: att.ID(), SourceStatus: status, StepName: "a", ExecutionID: st.Nodes[0].ExecutionID}}
}

func TestClearCompleted(t *testing.T) {
	for _, status := range []ir.Status{ir.Succeeded, ir.PartiallySucceeded, ir.Failed} {
		for _, downstream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/downstream=%t", status, downstream), func(t *testing.T) {
				ctx := t.Context()
				f := completedClearSource(t, status)
				a, dag, att, st, in := f.api, f.dag, f.attempt, f.status, f.input
				in.IncludeDownstream = downstream
				preview, err := a.clearCompleted(ctx, dag, att, st, in)
				require.NoError(t, err)
				require.NotEmpty(t, preview.Confirmation, preview.Error)
				if status == ir.Failed {
					require.Equal(t, []string{"join"}, preview.Recheck)
				} else if downstream {
					require.Equal(t, []string{"a", "join"}, preview.Clear)
				} else {
					require.Equal(t, []string{"join"}, preview.Keep)
				}
				in.Confirmation = preview.Confirmation
				_, err = a.clearCompleted(ctx, dag, att, st, in)
				require.ErrorContains(t, err, "missing-dagu")
				latest, err := a.dagRunRepository.FindAttempt(ctx, in.Run)
				require.NoError(t, err)
				require.NotEqual(t, att.ID(), latest.ID())
				fresh, err := latest.ReadStatusUncached(ctx)
				require.NoError(t, err)
				require.Equal(t, ir.Failed, fresh.Status)
				require.Equal(t, att.ID(), fresh.ClearSource)
				require.Equal(t, ir.NodeNotStarted, fresh.Nodes[0].Status)
				require.Equal(t, 1, fresh.Nodes[0].RetryCount)
				require.Equal(t, 1, fresh.Nodes[0].Step.RetryPolicy.Limit)
				require.Equal(t, st.Nodes[1].ExecutionID, fresh.Nodes[1].ExecutionID)
				require.Equal(t, att.ID(), fresh.Nodes[1].ExecutionAttemptID)
				if downstream || status == ir.Failed {
					require.Equal(t, ir.NodeNotStarted, fresh.Nodes[2].Status)
				} else {
					require.Equal(t, st.Nodes[2].ExecutionID, fresh.Nodes[2].ExecutionID)
				}
				old, err := att.ReadStatusUncached(ctx)
				require.NoError(t, err)
				require.Equal(t, status, old.Status)
				require.Equal(t, in.ExecutionID, old.Nodes[0].ExecutionID)
				_, err = a.clearCompleted(ctx, dag, att, st, in)
				require.Error(t, err)
				attempts, err := a.dagRunRepository.ListAttempts(ctx, in.Run)
				require.NoError(t, err)
				require.Len(t, attempts, 2)
			})
		}
	}
}

func TestClearInheritedInputs(t *testing.T) {
	f := completedClearSource(t, ir.Succeeded)
	f.dag.Steps[1].Depends = []string{"a"}
	f.dag.Steps[2].Depends = []string{"side"}
	p, err := transform.RestoreClearPlan(f.dag, f.status)
	require.NoError(t, err)
	dirs := map[string]string{f.attempt.ID(): f.attempt.(attemptDirProvider).Dir()}
	history := execution.For(f.attempt)
	in := f.input
	in.Confirmation = p.PrepareClear(in, dirs, history).Confirmation
	require.NotEmpty(t, in.Confirmation)
	require.Empty(t, p.PrepareClear(in, dirs, history).Error)
	transform.WithNodes(p.NodeData())(f.status)
	f.status.AttemptID = "successor"
	f.status.Nodes[0].Status = ir.NodeSucceeded
	f.status.Nodes[0].ExecutionID = uuid.NewString()
	f.status.Nodes[0].ExecutionAttemptID = f.status.AttemptID
	p, err = transform.RestoreClearPlan(f.dag, f.status)
	require.NoError(t, err)
	in = runtime.ClearInput{Run: f.input.Run, AttemptID: f.status.AttemptID, SourceStatus: ir.Succeeded, StepName: "join", ExecutionID: f.status.Nodes[2].ExecutionID}
	for _, confirmation := range []string{"", "obsolete"} {
		in.Confirmation = confirmation
		require.Contains(t, p.PrepareClear(in, dirs, history).Error, `Inputs to "side" changed`)
	}
}

type clearProcLock struct {
	manualStepProcRepository
	mu sync.Mutex
}

func (p *clearProcLock) WithLock(_ context.Context, _ string, fn func() error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fn()
}

func TestClearStartupRecovery(t *testing.T) {
	f := completedClearSource(t, ir.Succeeded)
	ctx, repo := t.Context(), f.api.dagRunRepository
	st, ok, err := repo.CompareAndSwapLatestAttemptStatus(ctx, f.input.Run, f.attempt.ID(), ir.Succeeded, func(st *ir.DAGRunStatus) error {
		st.ClearSource, st.Status, st.PID = "original", ir.NotStarted, 0
		st.StartedAt = stringutil.FormatTime(time.Now().Add(-time.Minute))
		st.AutoRetryLimit = 2
		return nil
	}, persis.DAGRunCompareAndSwapOptions{})
	require.NoError(t, err)
	require.True(t, ok)
	procs := &clearProcLock{}
	procs.alive = true
	owned, err := repo.RecoverClearStartup(ctx, st, procs)
	require.NoError(t, err)
	require.Equal(t, ir.NotStarted, owned.Status)
	procs.alive = false
	type result struct {
		status *ir.DAGRunStatus
		err    error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			got, err := repo.RecoverClearStartup(ctx, st, procs)
			results <- result{got, err}
		}()
	}
	for range 2 {
		got := <-results
		require.NoError(t, got.err)
		require.Equal(t, ir.Failed, got.status.Status)
		require.Equal(t, st.Nodes[1].ExecutionID, got.status.Nodes[1].ExecutionID)
		require.False(t, got.status.AwaitsAutoRetry())
		require.Contains(t, got.status.Error, "timed out")
	}
}

func TestClearRetryStatuslessTimeout(t *testing.T) {
	f := completedClearSource(t, ir.Failed)
	ctx, repo := t.Context(), f.api.dagRunRepository
	_, err := repo.CreateAttempt(ctx, f.dag, time.Now(), f.input.Run.ID, persis.DAGRunCreateAttemptOptions{Retry: true, Source: &persis.AttemptSource{ID: f.attempt.ID(), Status: ir.Failed}})
	require.NoError(t, err)
	f.api.dagRunMgr = runtime.NewManager(repo, nil, f.api.config)
	err = f.api.waitForRetryStarted(ctx, f.dag, f.input.Run.ID, f.attempt.ID())
	var conflict *Error
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, 409, conflict.HTTPStatus)
}

func TestClearSourceRaces(t *testing.T) {
	for _, race := range []string{"retry", "auto-retry"} {
		t.Run(race, func(t *testing.T) {
			f := completedClearSource(t, ir.Failed)
			a, dag, att, st, in := f.api, f.dag, f.attempt, f.status, f.input
			ctx := t.Context()
			st.AutoRetryLimit = 1
			require.False(t, clearSourceEligible(st, in))
			st.AutoRetryLimit = 0
			a.procRepository = &manualStepProcRepository{alive: true}
			_, err := a.clearCompleted(ctx, dag, att, st, in)
			require.Error(t, err)
			a.procRepository = &manualStepProcRepository{}
			preview, err := a.clearCompleted(ctx, dag, att, st, in)
			require.NoError(t, err)
			in.Confirmation = preview.Confirmation
			if race == "auto-retry" {
				_, ok, err := a.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, in.Run, att.ID(), st.Status, func(status *ir.DAGRunStatus) error { status.Status = ir.Queued; return nil }, persis.DAGRunCompareAndSwapOptions{})
				require.NoError(t, err)
				require.True(t, ok)
			} else {
				_, err = a.dagRunRepository.CreateAttempt(ctx, dag, time.Now(), in.Run.ID, persis.DAGRunCreateAttemptOptions{Retry: true, Source: &persis.AttemptSource{ID: att.ID(), Status: st.Status}})
				require.NoError(t, err)
			}
			_, err = a.clearCompleted(ctx, dag, att, st, in)
			require.Error(t, err)
			_, err = a.dagRunRepository.CreateAttempt(ctx, dag, time.Now(), in.Run.ID, persis.DAGRunCreateAttemptOptions{Retry: true, Source: &persis.AttemptSource{ID: att.ID(), Status: st.Status}})
			require.ErrorIs(t, err, dagrun.ErrDAGRunActive)
		})
	}
}
