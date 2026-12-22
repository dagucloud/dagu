// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package pathresume_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
)

// Two actions on different sub DAG-runs of a root can find it waiting. The
// one that loses the root leaves its sub DAG-run untouched: the other's retry
// may be reading it, and would take a queued one for a failure.
func TestResumeLosesRoot(t *testing.T) {
	t.Parallel()
	root, child := ir.NewDAGRunRef("root", "root-run"), ir.NewDAGRunRef("child", "child-run")
	store := &recordingStore{DAGRunStore: filedagrun.NewStore(t.TempDir())}
	repository := persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})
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
	assert.Equal(t, []string{root.ID}, store.swapped)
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
	dag := &ir.DAG{Name: ref.Name, Steps: []ir.Step{node.Step}}
	attempt, err := repository.CreateAttempt(t.Context(), dag, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	status := ir.DAGRunStatus{
		Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Root: ref, Status: ir.Waiting,
		FinishedAt: time.Now().Format(time.RFC3339), Nodes: []*ir.Node{node},
	}
	if !root.Zero() {
		status.Root, status.Parent = root, root
	}
	writeStatus(t, attempt, status)
	return attempt
}

func writeStatus(t *testing.T, attempt dagrun.Attempt, status ir.DAGRunStatus) {
	t.Helper()
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), status))
	require.NoError(t, attempt.Close(t.Context()))
}
