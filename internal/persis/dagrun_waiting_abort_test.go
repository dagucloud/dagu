// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/stretchr/testify/require"
)

// A root run that waits on a sub-run, which itself waits on a leaf run, ends
// aborted together with both; steps that are not waiting keep their status.
func TestStopWaitingRunEndsWaitingSubRuns(t *testing.T) {
	ctx := context.Background()
	repository := newRetryPathRepository(filepath.Join(t.TempDir(), "dag-runs"))
	rootRef := ir.NewDAGRunRef("root", "root-run")

	reviewStep := ir.Step{Name: "review", Approval: &ir.ApprovalConfig{}}
	callStep := ir.Step{Name: "call-child", SubDAG: &ir.SubDAG{Name: "child"}, Parallel: &ir.ParallelConfig{}}
	laterStep := ir.Step{Name: "later"}
	rootDAG := &ir.DAG{Name: rootRef.Name, Steps: []ir.Step{reviewStep, callStep, laterStep}}
	createRetryTestAttempt(t, ctx, repository, rootDAG, rootRef.ID, ir.DAGRunRef{}, ir.DAGRunStatus{
		Name:       rootRef.Name,
		DAGRunID:   rootRef.ID,
		Status:     ir.Waiting,
		FinishedAt: stringutil.FormatTime(time.Now().Add(-time.Minute)),
		Nodes: []*ir.Node{
			{Step: reviewStep, Status: ir.NodeWaiting},
			{
				Step:   callStep,
				Status: ir.NodeWaiting,
				SubRuns: []ir.SubDAGRun{
					{DAGRunID: "child-waiting", DAGName: "child"},
					{DAGRunID: "child-done", DAGName: "child"},
				},
			},
			{Step: laterStep, Status: ir.NodeNotStarted},
		},
	})

	leafCall := ir.Step{Name: "call-leaf", SubDAG: &ir.SubDAG{Name: "leaf"}}
	childDAG := &ir.DAG{Name: "child", Steps: []ir.Step{leafCall}}
	createRetryTestAttempt(t, ctx, repository, childDAG, "child-waiting", rootRef, ir.DAGRunStatus{
		Root:     rootRef,
		Parent:   rootRef,
		Name:     childDAG.Name,
		DAGRunID: "child-waiting",
		Status:   ir.Waiting,
		Nodes: []*ir.Node{{
			Step:    leafCall,
			Status:  ir.NodeWaiting,
			SubRuns: []ir.SubDAGRun{{DAGRunID: "leaf-waiting", DAGName: "leaf"}},
		}},
	})
	createRetryTestAttempt(t, ctx, repository, childDAG, "child-done", rootRef, ir.DAGRunStatus{
		Root:     rootRef,
		Parent:   rootRef,
		Name:     childDAG.Name,
		DAGRunID: "child-done",
		Status:   ir.Succeeded,
		Nodes:    []*ir.Node{{Step: leafCall, Status: ir.NodeSucceeded}},
	})

	approveStep := ir.Step{Name: "approve", Approval: &ir.ApprovalConfig{}}
	leafDAG := &ir.DAG{Name: "leaf", Steps: []ir.Step{approveStep}}
	createRetryTestAttempt(t, ctx, repository, leafDAG, "leaf-waiting", rootRef, ir.DAGRunStatus{
		Root:     rootRef,
		Parent:   ir.NewDAGRunRef(childDAG.Name, "child-waiting"),
		Name:     leafDAG.Name,
		DAGRunID: "leaf-waiting",
		Status:   ir.Waiting,
		Nodes:    []*ir.Node{{Step: approveStep, Status: ir.NodeWaiting}},
	})

	stoppedAt := time.Now()
	finishedAt := stringutil.FormatTime(stoppedAt)
	require.NoError(t, stopRoot(t, ctx, repository, rootRef, stoppedAt))

	root := readRootStatus(t, ctx, repository, rootRef)
	require.Equal(t, ir.Aborted, root.Status)
	require.Equal(t, finishedAt, root.FinishedAt)
	require.Equal(t, ir.NodeAborted, root.Nodes[0].Status)
	require.Equal(t, finishedAt, root.Nodes[0].FinishedAt)
	require.Equal(t, ir.NodeAborted, root.Nodes[1].Status)
	require.Equal(t, ir.NodeNotStarted, root.Nodes[2].Status)
	require.Empty(t, root.Nodes[2].FinishedAt)

	child := readSubStatus(t, ctx, repository, rootRef, "child-waiting")
	require.Equal(t, ir.Aborted, child.Status)
	require.Equal(t, ir.NodeAborted, child.Nodes[0].Status)
	require.Equal(t, ir.Succeeded, readSubStatus(t, ctx, repository, rootRef, "child-done").Status)

	leaf := readSubStatus(t, ctx, repository, rootRef, "leaf-waiting")
	require.Equal(t, ir.Aborted, leaf.Status)
	require.Equal(t, ir.NodeAborted, leaf.Nodes[0].Status)
}

// A run that left the checkpoint it was read at, such as one queued for
// resume, is not stopped, and neither is the sub-run it waits on.
func TestStopWaitingRunRejectsChangedRun(t *testing.T) {
	ctx := context.Background()
	repository := newRetryPathRepository(filepath.Join(t.TempDir(), "dag-runs"))
	rootRef := ir.NewDAGRunRef("root", "root-run")
	callStep := ir.Step{Name: "call-child", SubDAG: &ir.SubDAG{Name: "child"}}
	rootDAG := &ir.DAG{Name: rootRef.Name, Steps: []ir.Step{callStep}}
	attempt := createRetryTestAttempt(t, ctx, repository, rootDAG, rootRef.ID, ir.DAGRunRef{}, ir.DAGRunStatus{
		Name:     rootRef.Name,
		DAGRunID: rootRef.ID,
		Status:   ir.Waiting,
		Nodes: []*ir.Node{{
			Step:    callStep,
			Status:  ir.NodeWaiting,
			SubRuns: []ir.SubDAGRun{{DAGRunID: "child-waiting", DAGName: "child"}},
		}},
	})
	approveStep := ir.Step{Name: "approve", Approval: &ir.ApprovalConfig{}}
	childDAG := &ir.DAG{Name: "child", Steps: []ir.Step{approveStep}}
	createRetryTestAttempt(t, ctx, repository, childDAG, "child-waiting", rootRef, ir.DAGRunStatus{
		Root:     rootRef,
		Parent:   rootRef,
		Name:     childDAG.Name,
		DAGRunID: "child-waiting",
		Status:   ir.Waiting,
		Nodes:    []*ir.Node{{Step: approveStep, Status: ir.NodeWaiting}},
	})
	waiting := readRootStatus(t, ctx, repository, rootRef)

	queued := *waiting
	queued.Status = ir.Queued
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, queued))
	require.NoError(t, attempt.Close(ctx))

	cmd, err := dagrun.NewStopCommand(time.Now())
	require.NoError(t, err)
	_, err = repository.SubmitCommand(ctx, statusAttempt{status: *waiting}, cmd, noRing)
	require.ErrorIs(t, err, dagrun.ErrWaitingAbortStateChanged)
	require.Equal(t, ir.Queued, readRootStatus(t, ctx, repository, rootRef).Status)
	require.Equal(t, ir.Waiting, readSubStatus(t, ctx, repository, rootRef, "child-waiting").Status)
}

func TestStopWaitingRunRejectsSubRun(t *testing.T) {
	repository := newRetryPathRepository(filepath.Join(t.TempDir(), "dag-runs"))
	rootRef := ir.NewDAGRunRef("root", "root-run")
	cmd, err := dagrun.NewStopCommand(time.Now())
	require.NoError(t, err)
	_, err = repository.SubmitCommand(context.Background(), statusAttempt{status: ir.DAGRunStatus{
		Root:     rootRef,
		Parent:   rootRef,
		Name:     "child",
		DAGRunID: "child-run",
		Status:   ir.Waiting,
	}}, cmd, noRing)
	require.ErrorIs(t, err, dagrun.ErrWaitingAbortNotRoot)
}

// A run can park without seeing a stop when its lock is stuck. An approval then
// finds the run stopped.
func TestStopLeftOnWaitingRun(t *testing.T) {
	ctx := context.Background()
	repository := newRetryPathRepository(filepath.Join(t.TempDir(), "dag-runs"))
	ref := ir.NewDAGRunRef("root", "root-run")
	step := ir.Step{Name: "approve", Approval: &ir.ApprovalConfig{}}
	attempt := createRetryTestAttempt(t, ctx, repository, &ir.DAG{Name: ref.Name, Steps: []ir.Step{step}}, ref.ID, ir.DAGRunRef{},
		ir.DAGRunStatus{
			Name: ref.Name, DAGRunID: ref.ID, Status: ir.Waiting,
			Nodes: []*ir.Node{{Step: step, Status: ir.NodeWaiting}},
			Conditions: []ir.DAGRunCondition{ir.NewDAGRunCondition(ir.DAGRunConditionRunnable,
				ir.DAGRunConditionStatusFalse, "Waits", "waits for a worker", time.Now())},
		})
	cmd, err := dagrun.NewStopCommand(time.Now())
	require.NoError(t, err)
	log := attempt.(interface{ ControlLog() dagrun.ControlLog }).ControlLog()
	require.NoError(t, log.Append(cmd))

	latest, swapped, err := repository.CompareAndSwapLatestAttemptStatus(ctx, ref, attempt.ID(), ir.Waiting,
		func(status *ir.DAGRunStatus) error {
			status.Status = ir.Queued
			return nil
		}, persis.DAGRunCompareAndSwapOptions{})
	require.NoError(t, err)
	require.False(t, swapped)
	require.Equal(t, ir.Aborted, latest.Status)
	require.Empty(t, latest.Conditions)

	saved := readRootStatus(t, ctx, repository, ref)
	require.Equal(t, ir.Aborted, saved.Status)
	require.Equal(t, []ir.CommandAnswer{{ID: cmd.ID, Verdict: ir.CommandApplied}}, saved.Answers)
	left, err := log.Commands()
	require.NoError(t, err)
	require.Empty(t, left)
}

// The process of a run can die while the run, or a child run in it, has a message whose
// sender gave up. The end of the run answers the message and removes its text.
func TestMessageLeftOnDeadRun(t *testing.T) {
	ctx := context.Background()
	root := ir.NewDAGRunRef("root", "root-run")
	for name, ref := range map[string]ir.DAGRunRef{"Root": root, "Child": ir.NewDAGRunRef("child", "child-run")} {
		t.Run(name, func(t *testing.T) {
			repository := newRetryPathRepository(filepath.Join(t.TempDir(), "dag-runs"))
			step := ir.Step{Name: "plan"}
			create := func(run, root ir.DAGRunRef) dagrun.Attempt {
				return createRetryTestAttempt(t, ctx, repository, &ir.DAG{Name: run.Name, Steps: []ir.Step{step}}, run.ID, root,
					ir.DAGRunStatus{
						Name: run.Name, DAGRunID: run.ID, Root: root, Status: ir.Running, WorkerID: "worker-1",
						Nodes: []*ir.Node{{Step: step, Status: ir.NodeWaiting}},
					})
			}
			attempt := create(root, ir.DAGRunRef{})
			if ref != root {
				attempt = create(ref, root)
			}
			cmd, err := dagrun.NewMessageCommand(dagrun.Target{Step: step.Name}, ir.ChatMessage{Content: "Ship it."}, time.Now())
			require.NoError(t, err)
			log := attempt.(interface{ ControlLog() dagrun.ControlLog }).ControlLog()
			require.NoError(t, log.Append(cmd))

			_, swapped, err := repository.CompareAndSwapLatestAttemptStatus(ctx, ref, attempt.ID(), ir.Running,
				func(status *ir.DAGRunStatus) error {
					status.Status = ir.Failed
					return nil
				}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: root})
			require.NoError(t, err)
			require.True(t, swapped)

			saved, err := attempt.ReadStatusUncached(ctx)
			require.NoError(t, err)
			require.Equal(t, ir.Failed, saved.Status)
			require.Equal(t, []ir.CommandAnswer{{ID: cmd.ID, Verdict: ir.CommandRefused, Reason: dagrun.RefusedEnded}}, saved.Answers)
			left, err := log.Commands()
			require.NoError(t, err)
			require.Empty(t, left)
		})
	}
}

func stopRoot(t *testing.T, ctx context.Context, repository *persis.DAGRunRepository, ref ir.DAGRunRef, at time.Time) error {
	t.Helper()
	attempt, err := repository.FindAttempt(ctx, ref)
	require.NoError(t, err)
	cmd, err := dagrun.NewStopCommand(at)
	require.NoError(t, err)
	_, err = repository.SubmitCommand(ctx, attempt, cmd, noRing)
	return err
}

func readRootStatus(t *testing.T, ctx context.Context, repository *persis.DAGRunRepository, ref ir.DAGRunRef) *ir.DAGRunStatus {
	t.Helper()
	attempt, err := repository.FindAttempt(ctx, ref)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	return status
}

func readSubStatus(
	t *testing.T, ctx context.Context, repository *persis.DAGRunRepository, root ir.DAGRunRef, runID string,
) *ir.DAGRunStatus {
	t.Helper()
	attempt, err := repository.FindSubAttempt(ctx, root, runID)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	return status
}
