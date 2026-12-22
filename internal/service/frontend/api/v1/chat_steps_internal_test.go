// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"os/exec"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

// A resumed retry that exits before it claims the run undoes the message, so
// the step waits for a message again instead of refusing every later one.
func TestChatMessageRetryExitsEarly(t *testing.T) {
	t.Parallel()
	goExecutable, err := exec.LookPath("go")
	require.NoError(t, err)
	repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
		ResumeWatches: store.NewResumeWatchStore(file.NewCollection(t.TempDir())),
	})
	dag := &ir.DAG{Name: "chat", BaseConfigWorkspace: new(""), Steps: []ir.Step{{Name: "plan", Chat: true}}}
	attempt, err := repository.CreateAttempt(t.Context(), dag, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	status := ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run", AttemptID: attempt.ID(), Status: ir.Waiting, FinishedAt: time.Now().Format(time.RFC3339),
		Nodes: []*ir.Node{{Step: dag.Steps[0], Status: ir.NodeWaiting}},
	}
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), status))
	require.NoError(t, attempt.Close(t.Context()))
	// The Go executable rejects "retry" before a Dagu attempt can start.
	cfg := &config.Config{
		Paths:  config.PathsConfig{Executable: goExecutable},
		Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}},
	}
	a := &API{config: cfg, dagRunRepository: repository, procRepository: &manualStepProcRepository{}, subCmdBuilder: launcher.NewSubCmdBuilder(cfg)}
	processes := launcher.NewProcessRegistry()
	ctx := launcher.ContextWithProcessRegistry(t.Context(), processes)

	response, err := a.SendDAGRunStepMessage(ctx, openapiv1.SendDAGRunStepMessageRequestObject{
		Name: dag.Name, DagRunId: "run", StepName: "plan",
		Body: &openapiv1.SendStepMessageRequest{Message: "Take plan B."},
	})
	require.NoError(t, err)
	require.IsType(t, openapiv1.SendDAGRunStepMessage200JSONResponse{}, response)

	// The retry counts as running until the undo that follows its exit ends.
	<-processes.Idle()
	latest, err := attempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	require.Equal(t, ir.Waiting, latest.Status)
	node, err := latest.NodeByName("plan")
	require.NoError(t, err)
	require.Equal(t, ir.NodeWaiting, node.Status)
	require.Nil(t, node.Chat.PendingMessage())
	watches, err := repository.ResumeWatches().List(t.Context())
	require.NoError(t, err)
	require.Empty(t, watches, "no resume is owed for an undone message")
}
