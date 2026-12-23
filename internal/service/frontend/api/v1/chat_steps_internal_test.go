// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"os/exec"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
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

// A message to a chat step of a sub-run on a worker of its own is left to the
// scheduler while no worker is up, and neither run changes until then. A second
// message is refused, as is a first one that no scheduler would pick up.
func TestSubRunMessageWithoutWorker(t *testing.T) {
	t.Parallel()
	for name, scheduler := range map[string]bool{"Scheduler": true, "NoScheduler": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
				ResumeWatches: store.NewResumeWatchStore(file.NewCollection(t.TempDir())),
			})
			root, child := ir.NewDAGRunRef("chat", "run"), ir.NewDAGRunRef("chat_child", "child")
			write := func(ref ir.DAGRunRef, dag *ir.DAG, status ir.DAGRunStatus, options persis.DAGRunCreateAttemptOptions) dagrun.Attempt {
				dag.Name, dag.BaseConfigWorkspace, dag.Steps = ref.Name, new(""), []ir.Step{status.Nodes[0].Step}
				attempt, err := repository.CreateAttempt(t.Context(), dag, time.Now(), ref.ID, options)
				require.NoError(t, err)
				status.Name, status.DAGRunID, status.AttemptID, status.Root = ref.Name, ref.ID, attempt.ID(), root
				status.Status, status.FinishedAt = ir.Waiting, time.Now().Format(time.RFC3339)
				require.NoError(t, attempt.Open(t.Context()))
				require.NoError(t, attempt.Write(t.Context(), status))
				require.NoError(t, attempt.Close(t.Context()))
				return attempt
			}
			rootAttempt := write(root, &ir.DAG{}, ir.DAGRunStatus{Nodes: []*ir.Node{{
				Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: child.Name}}, Status: ir.NodeWaiting,
				SubRuns: []ir.SubDAGRun{{DAGRunID: child.ID, DAGName: child.Name}},
			}}}, persis.DAGRunCreateAttemptOptions{})
			childAttempt := write(child, &ir.DAG{WorkerSelector: map[string]string{"gpu": "true"}}, ir.DAGRunStatus{
				Parent: root, ClaimKey: "child-claim", Nodes: []*ir.Node{{Step: ir.Step{Name: "plan", Chat: true}, Status: ir.NodeWaiting}},
			}, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
			var members []serviceregistry.HostInfo
			if scheduler {
				members = append(members, serviceregistry.HostInfo{Status: serviceregistry.ServiceStatusActive})
			}
			a := &API{
				config:           &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}},
				dagRunRepository: repository, procRepository: &manualStepProcRepository{},
				workerHeartbeatStore: store.NewWorkerHeartbeatStore(file.NewCollection(t.TempDir())),
				serviceRegistry:      schedulerMembers{members: members},
			}
			send := func(message string) error {
				_, err := a.SendSubDAGRunStepMessage(t.Context(), openapiv1.SendSubDAGRunStepMessageRequestObject{
					Name: root.Name, DagRunId: root.ID, SubDAGRunId: child.ID, StepName: "plan",
					Body: &openapiv1.SendStepMessageRequest{Message: message},
				})
				return err
			}

			err := send("Take plan B.")

			rootStatus, readErr := rootAttempt.ReadStatusUncached(t.Context())
			require.NoError(t, readErr)
			require.Equal(t, ir.Waiting, rootStatus.Status)
			childStatus, readErr := childAttempt.ReadStatusUncached(t.Context())
			require.NoError(t, readErr)
			require.Equal(t, ir.Waiting, childStatus.Status)
			watches, readErr := repository.ResumeWatches().List(t.Context())
			require.NoError(t, readErr)
			if !scheduler {
				require.Equal(t, http.StatusServiceUnavailable, httpStatus(t, err))
				require.Equal(t, ir.NodeWaiting, childStatus.Nodes[0].Status)
				require.Nil(t, childStatus.Nodes[0].Chat.PendingMessage())
				require.Empty(t, watches)
				return
			}
			require.NoError(t, err)
			require.Len(t, watches, 1)
			require.False(t, watches[0].Due.After(time.Now()), "the scheduler resumes the run as soon as a worker is up")

			require.Equal(t, http.StatusConflict, httpStatus(t, send("Take plan C.")))
			childStatus, readErr = childAttempt.ReadStatusUncached(t.Context())
			require.NoError(t, readErr)
			require.Equal(t, "Take plan B.", childStatus.Nodes[0].Chat.PendingMessage().Content)
		})
	}
}
