// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// newProjectGateHandler returns a handler with projects on that serves
// project weather, and dispatches a weather task with dispatch.
func newProjectGateHandler(t *testing.T) (*Handler, func(dagRunID string) error) {
	t.Helper()
	registerCommandExecutorCapsForCoordinatorTest()
	baseDir := t.TempDir()
	weather := dispatch.ProjectScope{ID: "weather-id"}
	weatherRuns := newMockDAGRunStore()
	h := NewHandler(HandlerConfig{
		DAGRunRepository:     newMockDAGRunStore().repository,
		DispatchTaskStore:    newTestDispatchTaskStore(baseDir),
		DAGRunLeaseStore:     newTestDAGRunLeaseStore(baseDir),
		WorkerHeartbeatStore: newTestWorkerHeartbeatStore(baseDir),
		Projects:             stubProjects{scope: weather, stores: &ProjectStores{DAGRunRepository: weatherRuns.repository}},
	})
	t.Cleanup(func() { h.Close(context.Background()) })
	dispatchTask := func(dagRunID string) error {
		weatherRuns.addAttempt(ir.DAGRunRef{Name: "forecast", ID: dagRunID}, &ir.DAGRunStatus{
			Name: "forecast", DAGRunID: dagRunID, AttemptID: "queued-" + dagRunID, Status: ir.Queued,
		}).SetDAG(&ir.DAG{Name: "forecast"})
		_, err := h.Dispatch(t.Context(), &coordinatorv1.DispatchRequest{Task: &coordinatorv1.Task{
			Operation:  coordinatorv1.Operation_OPERATION_START,
			DagRunId:   dagRunID,
			Target:     "forecast",
			Definition: "steps:\n  - name: wait\n    run: sleep 2\n",
			Project:    convert.ProjectScopeToProto(weather),
		}})
		return err
	}
	return h, dispatchTask
}

// A worker whose heartbeat and polls do not say it has projects gets no
// task of another project, the workers page says so, and a dispatch with
// no other matching worker says why. A worker with projects gets the task
// and learns that the coordinator serves every project.
func TestHandlerGivesOlderWorkersDefaultTasks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h, dispatchTask := newProjectGateHandler(t)

	_, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{WorkerId: "older"})
	require.NoError(t, err)
	err = dispatchTask("run-1")
	require.Equal(t, codes.FailedPrecondition, status.Code(err), err)
	assert.Contains(t, err.Error(), "no matching worker has projects on: older (a Dagu version that reports none); upgrade them to Dagu "+config.Version)

	_, err = h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{WorkerId: "current", Projects: true})
	require.NoError(t, err)
	require.NoError(t, dispatchTask("run-1"))

	pollCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err = h.Poll(pollCtx, &coordinatorv1.PollRequest{WorkerId: "older", PollerId: "poller-older"})
	require.Error(t, err, "the older worker got the weather task")

	polled, err := h.Poll(ctx, &coordinatorv1.PollRequest{WorkerId: "current", PollerId: "poller-current", Projects: true})
	require.NoError(t, err)
	assert.True(t, polled.Projects)
	require.Equal(t, "run-1", polled.Task.GetDagRunId())

	workers, err := h.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
	require.NoError(t, err)
	defaultOnly := map[string]bool{}
	for _, worker := range workers.Workers {
		defaultOnly[worker.WorkerId] = worker.DefaultProjectOnly
	}
	assert.Equal(t, map[string]bool{"older": true, "current": false}, defaultOnly)
}

// A coordinator without projects does not list a worker with projects as
// available: the worker takes no task from it.
func TestHandlerWithoutProjectsSkipsProjectWorkers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := NewHandler(HandlerConfig{WorkerHeartbeatStore: newTestWorkerHeartbeatStore(t.TempDir())})
	t.Cleanup(func() { h.Close(context.Background()) })

	resp, err := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{WorkerId: "current", Projects: true})
	require.NoError(t, err)
	assert.False(t, resp.Projects)
	workers, err := h.GetWorkers(ctx, &coordinatorv1.GetWorkersRequest{})
	require.NoError(t, err)
	assert.Empty(t, workers.Workers)
}

// The worker list says whether the coordinator serves projects, as a poll
// does, whether it keeps worker heartbeats in memory or in a store, so the
// check of a worker with projects on reads it there.
func TestGetWorkersSaysWhetherItServesProjects(t *testing.T) {
	t.Parallel()

	for name, cfg := range map[string]HandlerConfig{
		"InMemory": {},
		"Store":    {WorkerHeartbeatStore: newTestWorkerHeartbeatStore(t.TempDir())},
	} {
		h := NewHandler(cfg)
		resp, err := h.GetWorkers(t.Context(), &coordinatorv1.GetWorkersRequest{})
		require.NoError(t, err, name)
		assert.False(t, resp.Projects, name)

		h.projects = stubProjects{}
		resp, err = h.GetWorkers(t.Context(), &coordinatorv1.GetWorkersRequest{})
		require.NoError(t, err, name)
		assert.True(t, resp.Projects, name)
		h.Close(context.Background())
	}
}
