// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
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
				require.Equal(t, !downstream && status != ir.Failed, valueOf(toNode(fresh.Nodes[2]).StaleInputs))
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

func TestClearAfterStepRetry(t *testing.T) {
	f := completedClearSource(t, ir.Succeeded)
	f.dag.Steps[1].Depends = []string{"a"}
	f.dag.Steps[2].Depends = []string{"side"}
	nodes, err := transform.RetryNodes(f.dag, f.status.Nodes)
	require.NoError(t, err)
	p, err := runtime.CreateStepRetryPlan(f.dag, nodes, "a")
	require.NoError(t, err)
	previous := f.status.Nodes
	transform.WithNodes(p.NodeData())(f.status)
	require.Equal(t, ir.NodeNotStarted, f.status.Nodes[0].Status)
	for _, i := range []int{1, 2} {
		require.Equal(t, previous[i].ExecutionID, f.status.Nodes[i].ExecutionID)
		require.True(t, f.status.Nodes[i].StaleInputs)
	}
	dir := t.TempDir()
	f.status.AttemptID = "retry"
	a := f.status.Nodes[0]
	a.Status, a.ExecutionID, a.ExecutionAttemptID = ir.NodeSucceeded, uuid.NewString(), "retry"
	a.Stdout, a.Stderr = filepath.Join(dir, "a.log"), filepath.Join(dir, "a.log")
	require.NoError(t, os.WriteFile(a.Stdout, []byte("a2"), 0600))
	log := execution.Log{Path: a.Stdout, End: 2}
	history := execution.For(f.attempt)
	require.NoError(t, history.Save(dir, execution.Record{ID: a.ExecutionID, Step: "a", Stdout: log, Stderr: log}))
	dirs := map[string]string{f.attempt.ID(): f.attempt.(attemptDirProvider).Dir(), "retry": dir}
	in := runtime.ClearInput{Run: f.input.Run, AttemptID: "retry", SourceStatus: ir.Succeeded, StepName: "join", ExecutionID: previous[2].ExecutionID}
	for _, mode := range []string{"marked", "legacy-attempt", "legacy-time"} {
		if mode != "marked" {
			f.status.Nodes[1].StaleInputs = false
			f.status.Nodes[2].StaleInputs = false
		}
		if mode == "legacy-time" {
			f.status.AttemptID, in.AttemptID = "later", "later"
			a.StartedAt = stringutil.FormatTime(time.Now())
			f.status.Nodes[1].StartedAt = stringutil.FormatTime(time.Now().Add(-time.Minute))
		}
		p, err = transform.RestoreClearPlan(f.dag, f.status)
		require.NoError(t, err)
		require.Contains(t, p.PrepareClear(in, dirs, history).Error, "Include downstream", mode)
	}
	in.StepName, in.ExecutionID, in.IncludeDownstream = "side", previous[1].ExecutionID, true
	in.Confirmation = p.PrepareClear(in, dirs, history).Confirmation
	require.NotEmpty(t, in.Confirmation)
	require.Empty(t, p.PrepareClear(in, dirs, history).Error)
	require.Equal(t, ir.NodeSucceeded, p.GetNodeByName("a").Status())
	require.Equal(t, ir.NodeNotStarted, p.GetNodeByName("side").Status())
	require.Equal(t, ir.NodeNotStarted, p.GetNodeByName("join").Status())
}

func TestClearBackfill(t *testing.T) {
	f := completedClearSource(t, ir.Succeeded)
	ctx := t.Context()
	preview, err := f.api.clearCompleted(ctx, f.dag, f.attempt, f.status, f.input)
	require.NoError(t, err)
	require.NotEmpty(t, preview.Confirmation)
	st, ok, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, f.input.Run, f.attempt.ID(), ir.Succeeded, func(st *ir.DAGRunStatus) error {
		st.BackfillID = "backfill"
		return nil
	}, persis.DAGRunCompareAndSwapOptions{})
	require.NoError(t, err)
	require.True(t, ok)
	_, err = f.api.clearCompleted(ctx, f.dag, f.attempt, st, f.input)
	require.Error(t, err)
	f.input.Confirmation = preview.Confirmation
	_, err = f.api.clearCompleted(ctx, f.dag, f.attempt, f.status, f.input)
	require.Error(t, err)
	attempts, err := f.api.dagRunRepository.ListAttempts(ctx, f.input.Run)
	require.NoError(t, err)
	require.Len(t, attempts, 1)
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
	mu         sync.Mutex
	beforeLock func()
}

func (p *clearProcLock) WithLock(_ context.Context, _ string, fn func() error) error {
	if p.beforeLock != nil {
		p.beforeLock()
	}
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

func TestClearSupersededRecovery(t *testing.T) {
	for _, action := range []string{"details", "retry", "clear"} {
		t.Run(action, func(t *testing.T) {
			f := completedClearSource(t, ir.Succeeded)
			ctx, repo := t.Context(), f.api.dagRunRepository
			st, ok, err := repo.CompareAndSwapLatestAttemptStatus(ctx, f.input.Run, f.attempt.ID(), ir.Succeeded, func(st *ir.DAGRunStatus) error {
				st.ClearSource, st.Status, st.PID = "original", ir.NotStarted, 0
				st.StartedAt = stringutil.FormatTime(time.Now().Add(-time.Minute))
				return nil
			}, persis.DAGRunCompareAndSwapOptions{})
			require.NoError(t, err)
			require.True(t, ok)
			var nextID string
			f.api.dagRunMgr = runtime.NewManager(repo, nil, f.api.config)
			f.api.procRepository = &clearProcLock{beforeLock: func() {
				_, err := repo.RecoverClearStartup(ctx, st, &clearProcLock{})
				require.NoError(t, err)
				att, err := repo.CreateAttempt(ctx, f.dag, time.Now(), f.input.Run.ID, persis.DAGRunCreateAttemptOptions{Retry: true})
				require.NoError(t, err)
				nextID = att.ID()
				next := ir.InitialStatus(f.dag)
				next.DAGRunID, next.AttemptID, next.Status = f.input.Run.ID, nextID, ir.Succeeded
				require.NoError(t, att.Open(ctx))
				require.NoError(t, att.Write(ctx, next))
				require.NoError(t, att.Close(ctx))
			}}
			if action == "details" {
				att, status, err := f.api.loadRootDAGRunDetailsAttemptAndStatus(ctx, f.dag.Name, f.input.Run.ID)
				require.NoError(t, err)
				require.Equal(t, nextID, att.ID())
				require.Equal(t, nextID, status.AttemptID)
			} else {
				if action == "retry" {
					_, err = f.api.retryDAGRun(ctx, f.dag.Name, f.input.Run.ID, retryDAGRunOptions{})
				} else {
					f.api.config.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true}
					_, err = f.api.ClearStep(ctx, api.ClearStepRequestObject{
						Name: f.dag.Name, DagRunId: f.input.Run.ID, AttemptId: f.attempt.ID(),
						Body: &api.ClearStepJSONRequestBody{StepName: "a", ExecutionId: f.input.ExecutionID},
					})
				}
				var conflict *Error
				require.ErrorAs(t, err, &conflict)
				require.Equal(t, 409, conflict.HTTPStatus)
			}
			require.NotEmpty(t, nextID)
		})
	}
}

func TestClearRetryStatuslessTimeout(t *testing.T) {
	f := completedClearSource(t, ir.Failed)
	ctx, repo := t.Context(), f.api.dagRunRepository
	att, err := repo.CreateAttempt(ctx, f.dag, time.Now(), f.input.Run.ID, persis.DAGRunCreateAttemptOptions{Retry: true, Source: &persis.AttemptSource{ID: f.attempt.ID(), Status: ir.Failed}})
	require.NoError(t, err)
	f.api.dagRunMgr = runtime.NewManager(repo, nil, f.api.config)
	done := make(chan error)
	close(done)
	process := &launcher.StartResult{PID: 17, PIDStartedAt: 1234, Done: done}
	wait := func() error { return f.api.waitForRetryStarted(ctx, f.dag, f.input.Run.ID, f.attempt.ID(), process) }
	var conflict *Error
	require.ErrorAs(t, wait(), &conflict)
	require.Equal(t, 409, conflict.HTTPStatus)
	f.api.procRepository = &manualStepProcRepository{alive: true}
	require.ErrorContains(t, wait(), "not confirmed")
	st := ir.InitialStatus(f.dag)
	st.DAGRunID, st.AttemptID, st.ClearSource = f.input.Run.ID, att.ID(), f.attempt.ID()
	require.NoError(t, att.Open(ctx))
	require.NoError(t, att.Write(ctx, st))
	require.NoError(t, att.Close(ctx))
	require.ErrorContains(t, wait(), "Clear already started")
}

func (f clearFixture) publishRetry(t *testing.T, when time.Time, pid int, started int64) {
	t.Helper()
	ctx := t.Context()
	att, err := f.api.dagRunRepository.CreateAttempt(ctx, f.dag, when, f.input.Run.ID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	st := ir.NewStatusBuilder(f.dag).Create(f.input.Run.ID, ir.Succeeded, pid, when, ir.WithAttemptID(att.ID()), ir.WithPIDStartedAt(started))
	require.NoError(t, att.Open(ctx))
	require.NoError(t, att.Write(ctx, st))
	require.NoError(t, att.Close(ctx))
}

func TestRetryDAGRunIdentity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pid     int
		started int64
		want    string
	}{
		{"completed", 17, 1234, ""},
		{"replaced", 18, 1235, ""},
		{"different PID", 18, 0, "another process"},
		{"PID reused", 17, 1235, "another process"},
		{"missing PID", 0, 1234, "not confirmed"},
		{"missing start", 17, 0, "not confirmed"},
		{"missing launch time", 17, 1234, "not confirmed"},
		{"queued source", 17, 1234, "not confirmed"},
		{"no successor", 0, 0, "not confirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := completedClearSource(t, ir.Failed)
			ctx, repo := t.Context(), f.api.dagRunRepository
			f.api.dagRunMgr = runtime.NewManager(repo, nil, f.api.config)
			done := make(chan error)
			close(done)
			process := &launcher.StartResult{PID: 17, PIDStartedAt: 1234, Done: done}
			if tc.name == "missing launch time" {
				process.PIDStartedAt = 0
			}
			now := time.Now()
			switch tc.name {
			case "queued source":
				_, ok, err := repo.CompareAndSwapLatestAttemptStatus(ctx, f.input.Run, f.attempt.ID(), ir.Failed, func(st *ir.DAGRunStatus) error {
					st.Status, st.PID, st.PIDStartedAt = ir.Queued, ir.PID(tc.pid), tc.started
					return nil
				}, persis.DAGRunCompareAndSwapOptions{})
				require.NoError(t, err)
				require.True(t, ok)
			case "no successor":
			default:
				if tc.name == "replaced" {
					f.publishRetry(t, now, process.PID, process.PIDStartedAt)
				}
				f.publishRetry(t, now.Add(time.Second), tc.pid, tc.started)
			}
			err := f.api.waitForRetryStarted(ctx, f.dag, f.input.Run.ID, f.attempt.ID(), process)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			var conflict *Error
			require.ErrorAs(t, err, &conflict)
			require.Equal(t, 409, conflict.HTTPStatus)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestRetryDAGRunCompetingSteps(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("requires a POSIX executable script")
	}
	f := completedClearSource(t, ir.Failed)
	dir := t.TempDir()
	store := &restAuditStore{}
	f.api.auditService = audit.New(store)
	f.api.dagRunMgr = runtime.NewManager(f.api.dagRunRepository, nil, f.api.config)
	f.api.config.Paths.Executable = filepath.Join(dir, "retry")
	// Hold both launches on the same source until the winning step publishes.
	script := `#!/bin/sh
printf '%s' "$$" > "${0%/*}/${4#--step=}"
exec sleep 4
`
	require.NoError(t, os.WriteFile(f.api.config.Paths.Executable, []byte(script), 0700))
	f.api.subCmdBuilder = launcher.NewSubCmdBuilder(f.api.config)
	launch := func(step string) <-chan error {
		result := make(chan error, 1)
		go func() {
			_, err := f.api.retryDAGRun(t.Context(), f.dag.Name, f.input.Run.ID, retryDAGRunOptions{stepName: step})
			result <- err
		}()
		return result
	}
	winner, loser := launch("a"), launch("side")
	var pid int
	require.Eventually(t, func() bool {
		b, err := os.ReadFile(filepath.Join(dir, "a"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(string(b))
		_, other := os.Stat(filepath.Join(dir, "side"))
		return err == nil && other == nil
	}, 2*time.Second, 10*time.Millisecond)
	started, ok := procutil.StartTime(pid)
	require.True(t, ok)
	f.publishRetry(t, time.Now(), pid, started)
	require.NoError(t, <-winner)
	var conflict *Error
	require.ErrorAs(t, <-loser, &conflict)
	require.Equal(t, 409, conflict.HTTPStatus)
	require.Len(t, store.entries, 1)
	require.Equal(t, "dag_retry", store.entries[0].Action)
	require.Contains(t, store.entries[0].Details, `"step_name":"a"`)
}

func TestRetryDAGRunSlowStartupAudit(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("requires a POSIX executable script")
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("requires sleep")
	}
	f := completedClearSource(t, ir.Failed)
	ctx, repo := t.Context(), f.api.dagRunRepository
	_, err = repo.CreateAttempt(ctx, f.dag, time.Now(), f.input.Run.ID, persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	store := &restAuditStore{}
	f.api.auditService = audit.New(store)
	f.api.dagRunMgr = runtime.NewManager(repo, nil, f.api.config)
	f.api.config.Paths.Executable = filepath.Join(t.TempDir(), "slow-retry")
	require.NoError(t, os.WriteFile(f.api.config.Paths.Executable, []byte("#!/bin/sh\nexec "+sleep+" 4\n"), 0700))
	f.api.subCmdBuilder = launcher.NewSubCmdBuilder(f.api.config)
	f.api.procRepository = &manualStepProcRepository{alive: true}
	result, err := f.api.retryDAGRun(ctx, f.dag.Name, f.input.Run.ID, retryDAGRunOptions{})
	require.NoError(t, err)
	require.Equal(t, f.input.Run.ID, result.runID)
	require.Len(t, store.entries, 1)
	require.Equal(t, "dag_retry", store.entries[0].Action)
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
