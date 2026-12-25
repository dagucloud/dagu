// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package pathresume_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// Two actions on different sub DAG-runs of a root can find it waiting. The
// one that loses the root leaves its sub DAG-run untouched: the other's retry
// may be reading it, and would take a queued one for a failure.
func TestResumeLosesRoot(t *testing.T) {
	t.Parallel()
	root, child := ir.NewDAGRunRef("root", "root-run"), ir.NewDAGRunRef("child", "child-run")
	runs := &recordingStore{DAGRunStore: filedagrun.NewStore(t.TempDir())}
	repository := persis.NewDAGRunRepository(runs, nil, persis.DAGRunRepositoryOptions{})
	rootAttempt := writeWaitingRun(t, repository, root, ir.DAGRunRef{}, &ir.Node{
		Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: child.Name}}, Status: ir.NodeWaiting,
		SubRuns: []ir.SubDAGRun{{DAGRunID: child.ID, DAGName: child.Name}},
	})
	writeWaitingRun(t, repository, child, root, &ir.Node{Step: ir.Step{Name: "fix"}, Status: ir.NodeNotStarted})
	resumer := pathresume.Resumer{
		Repository: repository,
		// The other action takes the root after this one read it.
		Settle: func(_ context.Context, _ dagrun.Attempt, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
			taken := *status
			taken.Status = ir.Queued
			writeStatus(t, rootAttempt, taken)
			return status, nil
		},
	}

	_, err := resumer.Resume(t.Context(), root, child.ID, "fix", dagrun.RetryLeafResume, func(context.Context, *pathresume.Plan) error {
		t.Error("launched a retry of a root that another action holds")
		return nil
	})

	require.ErrorIs(t, err, pathresume.ErrRootNotWaiting)
	assert.Equal(t, []string{root.ID}, runs.swapped)
}

// A step that runs again lists no sub DAG-run until it starts them. The root is
// busy then, not free of the sub DAG-run, which must not resume alone.
func TestResumeWhileRootRunsCallStepAgain(t *testing.T) {
	t.Parallel()
	root, child := ir.NewDAGRunRef("root", "root-run"), ir.NewDAGRunRef("child", "child-run")
	repository := persis.NewDAGRunRepository(filedagrun.NewStore(t.TempDir()), nil, persis.DAGRunRepositoryOptions{})
	rootAttempt := writeWaitingRun(t, repository, root, ir.DAGRunRef{}, &ir.Node{
		Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: child.Name}}, Status: ir.NodeRunning,
	})
	status, err := rootAttempt.ReadStatus(t.Context())
	require.NoError(t, err)
	running := *status
	running.Status = ir.Running
	writeStatus(t, rootAttempt, running)
	writeWaitingRun(t, repository, child, root, &ir.Node{Step: ir.Step{Name: "fix"}, Status: ir.NodeNotStarted})
	resumer := pathresume.Resumer{
		Repository: repository,
		Settle: func(_ context.Context, _ dagrun.Attempt, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
			return status, nil
		},
	}

	_, err = resumer.Resume(t.Context(), root, child.ID, "fix", dagrun.RetryLeafResume, nil)

	require.ErrorIs(t, err, pathresume.ErrRootNotWaiting)
}

// A resume needs a worker for the root, unless the root runs on this host, and
// one for each sub DAG-run that runs on a worker of its own. While one is not
// up, no DAG-run changes and each tells the worker that it waits for.
func TestResumeNeedsWorkers(t *testing.T) {
	t.Parallel()
	gpu, cpu := map[string]string{"gpu": "true"}, map[string]string{"cpu": "true"}
	for _, tc := range []struct {
		name       string
		rootClaim  string
		childClaim string
		up         []map[string]string
		waitsFor   map[string]string
	}{
		{name: "OnThisHost"},
		{name: "RootAndChildInOneProcess", rootClaim: "root", childClaim: "root", waitsFor: gpu},
		{name: "DispatchedByThisHost", childClaim: "child", waitsFor: cpu},
		{name: "DispatchedByWorker", rootClaim: "root", childClaim: "child", up: []map[string]string{gpu}, waitsFor: cpu},
		{name: "BothUp", rootClaim: "root", childClaim: "child", up: []map[string]string{gpu, cpu}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, child := ir.NewDAGRunRef("root", "root-run"), ir.NewDAGRunRef("child", "child-run")
			runs := &recordingStore{DAGRunStore: filedagrun.NewStore(t.TempDir())}
			repository := persis.NewDAGRunRepository(runs, nil, persis.DAGRunRepositoryOptions{})
			writeRoutedRun(t, repository, root, ir.DAGRunRef{}, gpu, tc.rootClaim, &ir.Node{
				Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: child.Name}}, Status: ir.NodeWaiting,
				SubRuns: []ir.SubDAGRun{{DAGRunID: child.ID, DAGName: child.Name}},
			})
			writeRoutedRun(t, repository, child, root, cpu, tc.childClaim, &ir.Node{Step: ir.Step{Name: "fix"}, Status: ir.NodeNotStarted})
			heartbeats := store.NewWorkerHeartbeatStore(file.NewCollection(t.TempDir()))
			for i, labels := range tc.up {
				require.NoError(t, heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
					WorkerID: fmt.Sprint("worker-", i), Labels: labels, LastHeartbeatAt: time.Now().UnixMilli(),
				}))
			}
			resumer := pathresume.Resumer{
				Repository: repository,
				Settle: func(_ context.Context, _ dagrun.Attempt, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
					return status, nil
				},
				Workers: &queue.Workers{Heartbeats: heartbeats},
				AnyWorker: func(context.Context, *ir.DAG, *ir.DAGRunStatus) (bool, error) {
					return tc.rootClaim != "", nil
				},
			}

			launched := false
			_, err := resumer.Resume(t.Context(), root, child.ID, "fix", dagrun.RetryLeafResume, func(context.Context, *pathresume.Plan) error {
				launched = true
				return nil
			})

			if tc.waitsFor == nil {
				require.NoError(t, err)
				assert.True(t, launched)
				return
			}
			wait, ok := errors.AsType[*pathresume.WorkerWait](err)
			require.True(t, ok, "%v", err)
			assert.False(t, launched)
			assert.Empty(t, runs.swapped)
			require.NoError(t, wait.Record(t.Context(), repository))
			for ref, storage := range map[ir.DAGRunRef]ir.DAGRunRef{root: {}, child: root} {
				status := readStatus(t, repository, ref, storage)
				assert.Equal(t, ir.Waiting, status.Status)
				require.NotNil(t, status.WorkerWait())
				assert.Equal(t, tc.waitsFor, status.WorkerWait().WorkerSelector)
			}
		})
	}
}

// recordingStore records the DAG-runs whose status a caller tried to swap.
type recordingStore struct {
	persis.DAGRunStore
	swapped []string
}

func (s *recordingStore) CompareAndSwapLatestAttemptStatus(ctx context.Context, req persis.DAGRunCompareAndSwapStatusRequest) (*ir.DAGRunStatus, bool, error) {
	s.swapped = append(s.swapped, req.DAGRun.ID)
	return s.DAGRunStore.CompareAndSwapLatestAttemptStatus(ctx, req)
}

func writeWaitingRun(t *testing.T, repository *persis.DAGRunRepository, ref, root ir.DAGRunRef, node *ir.Node) dagrun.Attempt {
	t.Helper()
	return writeRoutedRun(t, repository, ref, root, nil, "", node)
}

// writeRoutedRun records a waiting DAG-run that a worker of selector claimed
// with claim, or that ran on this host when claim is empty.
func writeRoutedRun(t *testing.T, repository *persis.DAGRunRepository, ref, root ir.DAGRunRef, selector map[string]string, claim string, node *ir.Node) dagrun.Attempt {
	t.Helper()
	dag := &ir.DAG{Name: ref.Name, WorkerSelector: selector, Steps: []ir.Step{node.Step}}
	attempt, err := repository.CreateAttempt(t.Context(), dag, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	status := ir.DAGRunStatus{
		Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Root: ref, Status: ir.Waiting,
		FinishedAt: time.Now().Format(time.RFC3339), Nodes: []*ir.Node{node}, ClaimKey: claim,
	}
	if !root.Zero() {
		status.Root, status.Parent = root, root
	}
	writeStatus(t, attempt, status)
	return attempt
}

func readStatus(t *testing.T, repository *persis.DAGRunRepository, ref, root ir.DAGRunRef) *ir.DAGRunStatus {
	t.Helper()
	attempt, err := repository.FindAttempt(t.Context(), ref)
	if !root.Zero() {
		attempt, err = repository.FindSubAttempt(t.Context(), root, ref.ID)
	}
	require.NoError(t, err)
	status, err := attempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	return status
}

func writeStatus(t *testing.T, attempt dagrun.Attempt, status ir.DAGRunStatus) {
	t.Helper()
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), status))
	require.NoError(t, attempt.Close(t.Context()))
}
