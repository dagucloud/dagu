// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cancelRecordingClient is a coordinator client that records the runs it is
// asked to cancel.
type cancelRecordingClient struct {
	stubCoordinatorClient
	cancelled []string
}

func (c *cancelRecordingClient) RequestCancel(_ context.Context, dagName, dagRunID string, _ *ir.DAGRunRef) error {
	c.cancelled = append(c.cancelled, dagName+"/"+dagRunID)
	return nil
}

// A stop of a run of a distributed DAG that waits as queued for a worker goes
// to the coordinator, which ends the run and drops its hold, instead of being
// refused as not running.
func TestTerminateDAGRunCancelsRunHeldForWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := &ir.DAG{
		Name:           "remote",
		WorkerSelector: map[string]string{"pool": "a"},
		Steps:          []ir.Step{{Name: "step", Command: "true"}},
	}
	attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	status := ir.InitialStatus(dag)
	status.DAGRunID, status.AttemptID, status.Status = "run-1", attempt.ID(), ir.Queued
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	cfg := &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}}
	client := &cancelRecordingClient{}
	a := &API{
		dagRunRepository: repository,
		dagRunMgr:        runtimepkg.NewManager(repository, stopDAGRunProcRepository{}, cfg),
		config:           cfg,
		coordinatorCli:   client,
	}

	resp, err := a.TerminateDAGRun(ctx, openapiv1.TerminateDAGRunRequestObject{Name: "remote", DagRunId: "run-1"})
	require.NoError(t, err)
	assert.IsType(t, openapiv1.TerminateDAGRun200Response{}, resp)
	assert.Equal(t, []string{"remote/run-1"}, client.cancelled)
}
