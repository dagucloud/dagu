// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/queue"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin/chat"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/test"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
)

func parseHostPort(addr string) (string, int) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0
	}
	port, _ := strconv.Atoi(portStr)
	return host, port
}

// hangGuard bounds calls that should end on their own. It is far longer than
// such a call takes on a loaded host, so it only keeps a broken call from
// hanging the test run.
const hangGuard = 30 * time.Second

// guardedContext returns a context for calls that should end on their own.
// It ends after hangGuard or with the test.
func guardedContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	t.Cleanup(cancel)
	return ctx
}

// requireCleanup fails the test unless client.Cleanup succeeds within
// hangGuard. Cleanup does not watch its context, so the wait happens here.
func requireCleanup(t *testing.T, client coordinator.Client) {
	t.Helper()
	ctx := guardedContext(t)
	result := make(chan error, 1)
	go func() {
		result <- client.Cleanup(ctx)
	}()
	select {
	case err := <-result:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("Cleanup did not return")
	}
}

func TestClientNew(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()
	monitor := &mockServiceMonitor{}

	client := coordinator.New(monitor, config)
	require.NotNil(t, client)

	// Check initial metrics
	metrics := client.Metrics()
	assert.True(t, metrics.IsConnected)
	assert.Equal(t, 0, metrics.ConsecutiveFails)
	assert.Equal(t, 0, metrics.FailCount)
	assert.Nil(t, metrics.LastError)
}

func TestClientRepairsCorruptWorkspaceBundle(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	data := []byte("valid workspace bundle")
	desc := workspacebundle.Descriptor{Digest: workspacebundle.Digest(data), Size: int64(len(data))}
	dir := t.TempDir()
	store := workspacebundle.NewStore(dir, workspacebundle.DefaultLimits())
	require.NoError(t, store.Put(ctx, desc, data))
	paths, err := filepath.Glob(filepath.Join(dir, "*", "*"))
	require.NoError(t, err)
	require.Len(t, paths, 1)
	require.NoError(t, os.WriteFile(paths[0], []byte("corrupt"), 0o600))

	server, addr := startMockServer(t, coordinator.NewHandler(coordinator.HandlerConfig{WorkspaceBundleDir: dir}))
	t.Cleanup(server.Stop)
	host, port := parseHostPort(addr)
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{{
		ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive,
	}}}, coordinator.DefaultConfig())
	bundleClient, ok := client.(workspacebundle.Client)
	require.True(t, ok)

	require.NoError(t, bundleClient.PutWorkspaceBundle(ctx, desc, data))
	actual, err := bundleClient.GetWorkspaceBundle(ctx, desc.Digest)
	require.NoError(t, err)
	assert.Equal(t, data, actual)
}

func TestClientDispatch(t *testing.T) {
	t.Parallel()

	t.Run("UploadsDeclaredFileDependencies", func(t *testing.T) {
		t.Parallel()

		dagRoot := t.TempDir()
		dependencyRoot := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dependencyRoot, "input.txt"), []byte("input"), 0o644))
		dagFile := filepath.Join(dagRoot, "dag.yaml")
		definition := fmt.Sprintf("name: test\nparams:\n  WORKSPACE: %q\nworking_dir: ${params.WORKSPACE}\nsteps:\n  - name: consume\n    run: cat input.txt\n    dependencies: input.txt\n", dagRoot)
		workspaceBundleDir := filepath.Join(t.TempDir(), "workspace-bundles")
		stagingDir := filepath.Join(workspaceBundleDir, "staging")
		dest := filepath.Join(t.TempDir(), "workspace")

		var uploaded []byte
		mockCoord := &mockCoordinatorService{
			hasWorkspaceBundleFunc: func(_ context.Context, _ *coordinatorv1.HasWorkspaceBundleRequest) (*coordinatorv1.HasWorkspaceBundleResponse, error) {
				return &coordinatorv1.HasWorkspaceBundleResponse{}, nil
			},
			putWorkspaceBundleFunc: func(stream coordinatorv1.CoordinatorService_PutWorkspaceBundleServer) error {
				entries, err := os.ReadDir(stagingDir)
				if err != nil {
					return fmt.Errorf("read workspace bundle staging directory: %w", err)
				}
				if len(entries) != 1 {
					return fmt.Errorf("workspace bundle staging directory contains %d entries, want 1", len(entries))
				}
				for {
					chunk, err := stream.Recv()
					if err == io.EOF {
						return stream.SendAndClose(&coordinatorv1.PutWorkspaceBundleResponse{Accepted: true})
					}
					if err != nil {
						return fmt.Errorf("receive workspace bundle chunk: %w", err)
					}
					uploaded = append(uploaded, chunk.Data...)
				}
			},
			dispatchFunc: func(_ context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
				if req.Task.WorkspaceBundleDigest == "" {
					return nil, fmt.Errorf("workspace bundle digest is empty")
				}
				if req.Task.WorkspaceBundleSize != int64(len(uploaded)) {
					return nil, fmt.Errorf("workspace bundle size is %d, want %d", req.Task.WorkspaceBundleSize, len(uploaded))
				}
				if req.Task.WorkspaceBundleDagPath == "" {
					return nil, fmt.Errorf("workspace bundle DAG path is empty")
				}
				if err := workspacebundle.Extract(uploaded, dest, workspacebundle.Descriptor{
					Digest:  req.Task.WorkspaceBundleDigest,
					Size:    req.Task.WorkspaceBundleSize,
					DAGPath: req.Task.WorkspaceBundleDagPath,
				}, workspacebundle.DefaultLimits()); err != nil {
					return nil, fmt.Errorf("extract uploaded workspace bundle: %w", err)
				}
				actualDAG, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(req.Task.WorkspaceBundleDagPath)))
				if err != nil {
					return nil, fmt.Errorf("read uploaded DAG: %w", err)
				}
				if string(actualDAG) != definition {
					return nil, fmt.Errorf("uploaded DAG does not match its definition")
				}
				return &coordinatorv1.DispatchResponse{}, nil
			},
		}

		server, addr := startMockServer(t, mockCoord)
		defer server.Stop()
		host, port := parseHostPort(addr)
		config := coordinator.DefaultConfig()
		config.MaxRetries = 0
		config.WorkspaceBundleDir = workspaceBundleDir
		client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{{
			ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive,
		}}}, config)

		err := client.Dispatch(context.Background(), dispatch.DispatchRequest{Task: &dispatch.DispatchTask{
			Operation:  dispatch.DispatchOperationRetry,
			DAGRunID:   "run-1",
			Target:     "test",
			Definition: definition,
			SourceFile: dagFile,
			PreviousStatus: &ir.DAGRunStatus{
				ParamsList: []string{"WORKSPACE=" + dependencyRoot},
			},
		}})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(dest, "input.txt"))
		entries, err := os.ReadDir(stagingDir)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})

	t.Run("DefersSourceLessFileDependenciesWithWorkingDirToCoordinator", func(t *testing.T) {
		t.Parallel()

		mockCoord := &mockCoordinatorService{
			dispatchFunc: func(_ context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
				assert.Empty(t, req.Task.WorkspaceBundleDigest)
				return &coordinatorv1.DispatchResponse{}, nil
			},
		}
		server, addr := startMockServer(t, mockCoord)
		defer server.Stop()

		host, port := parseHostPort(addr)
		config := coordinator.DefaultConfig()
		config.MaxRetries = 0
		config.WorkspaceBundleDir = filepath.Join(t.TempDir(), "workspace-bundles")
		client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{{
			ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive,
		}}}, config)
		workerOnlyDir := filepath.Join(t.TempDir(), "missing-source-workspace")

		err := client.Dispatch(context.Background(), dispatch.DispatchRequest{Task: &dispatch.DispatchTask{
			DAGRunID:   "run-remote-child",
			Target:     "remote-child",
			Definition: fmt.Sprintf("name: remote-child\nworking_dir: %q\nsteps:\n  - name: consume\n    run: cat input.txt\n    dependencies: input.txt\n", workerOnlyDir),
		}})
		require.NoError(t, err)
	})

	t.Run("Success", func(t *testing.T) {
		t.Parallel()
		config := coordinator.DefaultConfig()

		var received atomic.Pointer[coordinatorv1.Task]
		mockCoord := &mockCoordinatorService{
			dispatchFunc: func(_ context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
				received.Store(req.Task)
				return &coordinatorv1.DispatchResponse{}, nil
			},
		}

		server, addr := startMockServer(t, mockCoord)
		defer server.Stop()

		host, port := parseHostPort(addr)
		monitor := &mockServiceMonitor{
			members: []serviceregistry.HostInfo{
				{ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive},
			},
		}

		client := coordinator.New(monitor, config)

		task := &dispatch.DispatchTask{
			DAGRunID: "test-dag-run",
			Target:   "test.yaml",
		}

		err := client.Dispatch(guardedContext(t), dispatch.DispatchRequest{Task: task})
		require.NoError(t, err)
		got := received.Load()
		require.NotNil(t, got, "coordinator did not receive the dispatch")
		assert.Equal(t, "test-dag-run", got.DagRunId)
		assert.Equal(t, "test.yaml", got.Target)
	})

	t.Run("SendsAdmissionReservationToken", func(t *testing.T) {
		t.Parallel()
		config := coordinator.DefaultConfig()

		var receivedToken atomic.Pointer[string]
		mockCoord := &mockCoordinatorService{
			dispatchFunc: func(_ context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
				token := req.AdmissionReservationToken
				receivedToken.Store(&token)
				return &coordinatorv1.DispatchResponse{}, nil
			},
		}

		server, addr := startMockServer(t, mockCoord)
		defer server.Stop()

		host, port := parseHostPort(addr)
		monitor := &mockServiceMonitor{
			members: []serviceregistry.HostInfo{
				{ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive},
			},
		}

		client := coordinator.New(monitor, config)

		err := client.Dispatch(guardedContext(t), dispatch.DispatchRequest{
			Task: &dispatch.DispatchTask{
				DAGRunID: "test-dag-run",
				Target:   "test.yaml",
			},
			AdmissionReservationToken: "reservation-token-a",
		})
		require.NoError(t, err)
		token := receivedToken.Load()
		require.NotNil(t, token, "coordinator did not receive the dispatch")
		assert.Equal(t, "reservation-token-a", *token)
	})

	t.Run("NoCoordinators", func(t *testing.T) {
		t.Parallel()

		// The retry budget ends the call long before the hang guard, so the
		// error is the discovery failure.
		config := coordinator.DefaultConfig()
		config.RetryInterval = time.Millisecond

		monitor := &mockServiceMonitor{
			members: []serviceregistry.HostInfo{}, // No coordinators
		}

		client := coordinator.New(monitor, config)

		task := &dispatch.DispatchTask{
			DAGRunID: "test-dag-run",
			Target:   "test.yaml",
		}

		err := client.Dispatch(guardedContext(t), dispatch.DispatchRequest{Task: task})
		require.ErrorContains(t, err, "no coordinators available")
	})

	t.Run("StaleQueueDispatchReturnsPermanentTypedError", func(t *testing.T) {
		t.Parallel()

		// A permanent error ends the call at once. The retry budget ends it
		// quickly if the error is not permanent.
		config := coordinator.DefaultConfig()
		config.RetryInterval = time.Millisecond

		mockCoord := &mockCoordinatorService{
			dispatchFunc: func(_ context.Context, _ *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
				return nil, status.Error(codes.FailedPrecondition, (&queue.StaleQueueDispatchError{
					Reason: "queued attempt was superseded",
				}).Error())
			},
		}

		server, addr := startMockServer(t, mockCoord)
		defer server.Stop()

		host, port := parseHostPort(addr)
		monitor := &mockServiceMonitor{
			members: []serviceregistry.HostInfo{
				{ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive},
			},
		}

		client := coordinator.New(monitor, config)

		err := client.Dispatch(guardedContext(t), dispatch.DispatchRequest{
			Task: &dispatch.DispatchTask{
				DAGRunID: "run-123",
				Target:   "test-dag",
			},
		})
		require.Error(t, err)
		require.ErrorIs(t, err, backoff.ErrPermanent)

		var staleErr *queue.StaleQueueDispatchError
		require.ErrorAs(t, err, &staleErr)
		require.Equal(t, "queued attempt was superseded", staleErr.Reason)
	})

	t.Run("InvalidDefinitionReturnsDefinitionError", func(t *testing.T) {
		t.Parallel()

		client := coordinator.New(&mockServiceMonitor{}, coordinator.DefaultConfig())
		err := client.Dispatch(context.Background(), dispatch.DispatchRequest{
			Task: &dispatch.DispatchTask{
				DAGRunID:   "run-123",
				Target:     "test-dag",
				Operation:  dispatch.DispatchOperationRetry,
				Definition: "name: test-dag\nsteps:\n  - name: s1\n    command: echo hello\n",
				BaseConfig: `
actions:
  broken_action:
    input_schema:
      type: object
      properties: []
    template:
      action: artifact.write
      with: {path: out.txt}
`,
			},
		})

		var defErr *dispatch.DefinitionError
		require.ErrorAs(t, err, &defErr)
		assert.Contains(t, defErr.Error(), "actions.broken_action.input_schema")
	})

	// A schema host outage says nothing about the definition, so it must not
	// be reported as a definition error that would fail a queued run.
	t.Run("UnavailableSchemaIsNotDefinitionError", func(t *testing.T) {
		t.Parallel()

		schemaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer schemaServer.Close()

		client := coordinator.New(&mockServiceMonitor{}, coordinator.DefaultConfig())
		err := client.Dispatch(context.Background(), dispatch.DispatchRequest{
			Task: &dispatch.DispatchTask{
				DAGRunID:   "run-123",
				Target:     "test-dag",
				Operation:  dispatch.DispatchOperationRetry,
				Definition: fmt.Sprintf("name: test-dag\nparams:\n  schema: %s/params.json\nsteps:\n  - name: s1\n    command: echo hello\n", schemaServer.URL),
			},
		})

		require.Error(t, err)
		var defErr *dispatch.DefinitionError
		assert.NotErrorAs(t, err, &defErr)
	})

	// The queue a run was admitted to replaces the queue field, so a template
	// that would resolve to an invalid name does not fail the run.
	t.Run("AdmittedQueueReplacesQueueTemplate", func(t *testing.T) {
		t.Parallel()

		client := coordinator.New(&mockServiceMonitor{}, coordinator.DefaultConfig())
		err := client.Dispatch(context.Background(), dispatch.DispatchRequest{
			Task: &dispatch.DispatchTask{
				DAGRunID:   "run-123",
				Target:     "test-dag",
				Operation:  dispatch.DispatchOperationRetry,
				QueueName:  "manual",
				Params:     "DEVICE_ID=rack1/dev3",
				Definition: "name: test-dag\nparams:\n  DEVICE_ID: d1\nqueue: \"bench-${params.DEVICE_ID}\"\nsteps:\n  - name: s1\n    command: echo hello\n",
			},
		})

		require.Error(t, err)
		var defErr *dispatch.DefinitionError
		assert.NotErrorAs(t, err, &defErr)
	})
}

// Worker registration can complete after the first availability snapshot.
// Direct and child dispatches must retain their configured retry budget.
func TestClientDispatchWorkerRegistration(t *testing.T) {
	t.Parallel()

	const workerID = "gpu-worker"
	labels := map[string]string{"type": "gpu"}
	for _, tt := range []struct {
		name      string
		selector  map[string]string
		target    string
		stale     bool
		child     bool
		mismatch  bool
		register  bool
		wantCode  codes.Code
		wantCalls int32
	}{
		{name: "Selector", selector: labels, register: true, wantCalls: 2},
		{name: "Target", target: workerID, register: true, wantCalls: 2},
		{name: "SelectorAndTarget", selector: labels, target: workerID, register: true, wantCalls: 2},
		{name: "ExpiredHeartbeat", selector: labels, stale: true, register: true, wantCalls: 2},
		{name: "Child", selector: labels, child: true, register: true, wantCalls: 2},
		{name: "MissingWorker", selector: labels, wantCode: codes.Unavailable, wantCalls: 3},
		{name: "WrongSelector", selector: labels, mismatch: true, wantCode: codes.FailedPrecondition, wantCalls: 1},
		{name: "WrongTarget", target: "other-worker", mismatch: true, wantCode: codes.FailedPrecondition, wantCalls: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			helper := test.Setup(t)
			t.Cleanup(helper.Cleanup)
			ctx := t.Context()
			h := coordinator.NewHandler(coordinator.HandlerConfig{
				DAGRunRepository:     helper.DAGRunRepository,
				DispatchTaskStore:    helper.DispatchTaskStore,
				WorkerHeartbeatStore: helper.WorkerHeartbeatStore,
			})
			t.Cleanup(func() { h.Close(context.Background()) })
			if tt.stale || tt.mismatch {
				record := dispatch.WorkerHeartbeatRecord{
					WorkerID: workerID, Labels: labels, LastHeartbeatAt: time.Now().UnixMilli(),
				}
				if tt.stale {
					record.LastHeartbeatAt = time.Now().Add(-time.Hour).UnixMilli()
				}
				if tt.mismatch {
					record.Labels = map[string]string{"type": "cpu"}
				}
				require.NoError(t, helper.WorkerHeartbeatStore.Upsert(ctx, record))
			}

			var calls atomic.Int32
			server, addr := startMockServer(t, &mockCoordinatorService{
				dispatchFunc: func(ctx context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
					call := calls.Add(1)
					response, err := h.Dispatch(ctx, req)
					if call == 1 && tt.register {
						_, heartbeatErr := h.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{
							WorkerId: workerID, Labels: labels,
						})
						if heartbeatErr != nil {
							return nil, heartbeatErr
						}
					}
					return response, err
				},
			})
			t.Cleanup(server.Stop)
			host, port := parseHostPort(addr)
			config := coordinator.DefaultConfig()
			config.MaxRetries = 2
			config.RetryInterval = time.Millisecond
			client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{{
				ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive,
			}}}, config)
			t.Cleanup(func() { require.NoError(t, client.Cleanup(context.Background())) })
			task := &dispatch.DispatchTask{
				Operation: dispatch.DispatchOperationStart,
				DAGRunID:  "registration-gap", Target: "registration-gap",
				Definition:     "name: registration-gap\nsteps:\n  - name: work\n    action: noop\n",
				WorkerSelector: tt.selector, TargetWorkerID: tt.target,
			}
			if tt.child {
				task.RootDAGRunName, task.ParentDAGRunName = "parent", "parent"
				task.RootDAGRunID, task.ParentDAGRunID = "parent-run", "parent-run"
				parent, err := helper.DAGRunRepository.CreateAttempt(ctx, &ir.DAG{Name: "parent"}, time.Now(), task.RootDAGRunID, persis.DAGRunCreateAttemptOptions{})
				require.NoError(t, err)
				require.NoError(t, parent.Open(ctx))
				require.NoError(t, parent.Write(ctx, ir.DAGRunStatus{
					Name: "parent", DAGRunID: task.RootDAGRunID, AttemptID: parent.ID(), Status: ir.Running,
				}))
				require.NoError(t, parent.Close(ctx))
			}

			err := client.Dispatch(ctx, dispatch.DispatchRequest{Task: task})
			require.Equal(t, tt.wantCalls, calls.Load())
			require.Equal(t, tt.wantCode, status.Code(err))
			if tt.wantCode != codes.OK {
				if tt.wantCode == codes.FailedPrecondition {
					require.ErrorIs(t, err, backoff.ErrPermanent)
				} else {
					require.NotErrorIs(t, err, backoff.ErrPermanent)
				}
				return
			}
			require.NoError(t, err)
			polled, err := h.Poll(ctx, &coordinatorv1.PollRequest{
				WorkerId: workerID, PollerId: "poller-1", Labels: labels,
			})
			require.NoError(t, err)
			require.Equal(t, task.DAGRunID, polled.Task.DagRunId)
			require.Equal(t, task.RootDAGRunID, polled.Task.RootDagRunId)
			require.Equal(t, workerID, polled.Task.WorkerId)
			duplicate, err := helper.DispatchTaskStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{
				WorkerID: workerID, PollerID: "poller-2", Labels: labels, ClaimTimeout: time.Minute,
			})
			require.NoError(t, err)
			require.Nil(t, duplicate, "dispatch retries must not enqueue a second task")
		})
	}
}

func TestClientDispatchRejectsFileDependenciesWithoutWorkspaceBundleDir(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	require.NoError(t, os.WriteFile(filepath.Join(root, "input.txt"), []byte("input"), 0o644))
	dagFile := filepath.Join(root, "dag.yaml")
	definition := "name: test\nsteps:\n  - name: consume\n    run: cat input.txt\n    dependencies: input.txt\n"

	client := coordinator.New(&mockServiceMonitor{}, coordinator.DefaultConfig())
	err := client.Dispatch(context.Background(), dispatch.DispatchRequest{Task: &dispatch.DispatchTask{
		DAGRunID:   "run-1",
		Target:     "test",
		Definition: definition,
		SourceFile: dagFile,
	}})
	require.ErrorContains(t, err, "workspace bundle directory is not configured")
	assert.NoDirExists(t, filepath.Join(root, "staging"))
}

// Each dispatch of a DAG whose steps use skills carries them. The client
// refuses a task that lists a skill it does not carry before any coordinator
// sees it: a start, a retry, and a DAG of the file that another one calls.
func TestClientDispatchChecksTheSkillsOfTheTask(t *testing.T) {
	t.Parallel()

	errNoCoordinator := errors.New("no coordinator")

	const chatStep = `steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
      skills: [tone]
`
	skills := []ir.SkillEntry{{Name: "tone", Description: "Voice", Hash: "h1"}}
	tests := []struct {
		name string
		task dispatch.DispatchTask
	}{
		{name: "Start", task: dispatch.DispatchTask{Operation: dispatch.DispatchOperationStart, Definition: chatStep}},
		{name: "Retry", task: dispatch.DispatchTask{
			Operation:      dispatch.DispatchOperationRetry,
			Definition:     chatStep,
			PreviousStatus: &ir.DAGRunStatus{Name: "flow"},
		}},
		{name: "LocalDAG", task: dispatch.DispatchTask{
			Operation:  dispatch.DispatchOperationStart,
			Definition: "steps:\n  - call: helper\n---\nname: helper\n" + chatStep,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dispatchTask := func(skills []ir.SkillEntry) error {
				task := tt.task
				task.DAGRunID = "run-1"
				task.Target = "flow"
				task.Skills = skills
				config := coordinator.DefaultConfig()
				config.MaxRetries = 1
				config.RetryInterval = time.Millisecond
				client := coordinator.New(&mockServiceMonitor{err: errNoCoordinator}, config)
				return client.Dispatch(context.Background(), dispatch.DispatchRequest{Task: &task})
			}

			var defErr *dispatch.DefinitionError
			err := dispatchTask(nil)
			require.ErrorAs(t, err, &defErr)
			assert.Contains(t, err.Error(), `skill "tone" is not among the skills that the run received`)

			// With its skills the task passes the check and looks for a
			// coordinator, which the test has none of.
			assert.ErrorIs(t, dispatchTask(skills), errNoCoordinator)
		})
	}
}

func TestClientPoll(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	expectedTask := &coordinatorv1.Task{
		DagRunId:  "test-dag-run",
		Target:    "test.yaml",
		Operation: coordinatorv1.Operation_OPERATION_START,
	}

	mockCoord := &mockCoordinatorService{
		pollFunc: func(_ context.Context, req *coordinatorv1.PollRequest) (*coordinatorv1.PollResponse, error) {
			assert.Equal(t, "test-worker", req.WorkerId)
			return &coordinatorv1.PollResponse{Task: expectedTask}, nil
		},
	}

	server, addr := startMockServer(t, mockCoord)
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}

	client := coordinator.New(monitor, config)

	req := &coordinatorv1.PollRequest{
		WorkerId: "test-worker",
		Labels:   map[string]string{"type": "test"},
	}

	// A finite retry budget ends a poll whose attempts fail at once. Poll
	// passes the caller's context straight to the RPC, so only hangGuard
	// bounds a stalled attempt.
	policy := backoff.NewConstantBackoffPolicy(10 * time.Millisecond)
	policy.MaxRetries = 3
	task, err := client.Poll(guardedContext(t), policy, req)
	require.NoError(t, err)
	require.NotNil(t, task)
	assert.Equal(t, expectedTask.DagRunId, task.DagRunId)
}

// A worker with namespaces on takes no task from a coordinator that answers
// without namespaces, and polls it no more; a poll without namespaces, as with
// namespaces off, takes its task as before.
func TestClientPollSkipsOlderCoordinators(t *testing.T) {
	t.Parallel()

	var olderPolls atomic.Int32
	older := &mockCoordinatorService{
		pollFunc: func(context.Context, *coordinatorv1.PollRequest) (*coordinatorv1.PollResponse, error) {
			olderPolls.Add(1)
			return &coordinatorv1.PollResponse{Task: &coordinatorv1.Task{DagRunId: "from-older"}}, nil
		},
	}
	current := &mockCoordinatorService{
		pollFunc: func(context.Context, *coordinatorv1.PollRequest) (*coordinatorv1.PollResponse, error) {
			return &coordinatorv1.PollResponse{Task: &coordinatorv1.Task{DagRunId: "from-current"}, Namespaces: true}, nil
		},
	}
	var members []serviceregistry.HostInfo
	for i, service := range []*mockCoordinatorService{older, current} {
		server, addr := startMockServer(t, service)
		t.Cleanup(server.Stop)
		host, port := parseHostPort(addr)
		members = append(members, serviceregistry.HostInfo{ID: fmt.Sprintf("coordinator-%d", i), Host: host, Port: port, Status: serviceregistry.ServiceStatusActive})
	}
	client := coordinator.New(&mockServiceMonitor{members: members}, coordinator.DefaultConfig())
	policy := backoff.NewConstantBackoffPolicy(10 * time.Millisecond)
	policy.MaxRetries = 3

	for range 5 {
		task, err := client.Poll(guardedContext(t), policy, &coordinatorv1.PollRequest{WorkerId: "worker", Namespaces: true})
		require.NoError(t, err)
		assert.Equal(t, "from-current", task.GetDagRunId())
	}
	assert.LessOrEqual(t, olderPolls.Load(), int32(1))

	olderOnly := coordinator.New(&mockServiceMonitor{members: members[:1]}, coordinator.DefaultConfig())
	_, err := olderOnly.Poll(guardedContext(t), policy, &coordinatorv1.PollRequest{WorkerId: "worker", Namespaces: true})
	require.Error(t, err)
	task, err := olderOnly.Poll(guardedContext(t), policy, &coordinatorv1.PollRequest{WorkerId: "worker"})
	require.NoError(t, err)
	assert.Equal(t, "from-older", task.GetDagRunId())
}

// A heartbeat that finds a coordinator older ends a poll of a worker with
// namespaces on that waits on it, so the poller does not idle there.
func TestClientHeartbeatEndsPollOnOlderCoordinator(t *testing.T) {
	t.Parallel()

	polling := make(chan struct{})
	older := &mockCoordinatorService{
		pollFunc: func(ctx context.Context, _ *coordinatorv1.PollRequest) (*coordinatorv1.PollResponse, error) {
			close(polling)
			<-ctx.Done()
			return nil, ctx.Err()
		},
		heartbeatFunc: func(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			return &coordinatorv1.HeartbeatResponse{}, nil
		},
	}
	server, addr := startMockServer(t, older)
	t.Cleanup(server.Stop)
	registry, err := coordinator.NewStaticRegistry([]string{addr})
	require.NoError(t, err)
	client := coordinator.New(registry, coordinator.DefaultConfig())
	policy := backoff.NewConstantBackoffPolicy(10 * time.Millisecond)
	policy.MaxRetries = 1

	polled := make(chan error, 1)
	go func() {
		_, err := client.Poll(guardedContext(t), policy, &coordinatorv1.PollRequest{WorkerId: "worker", Namespaces: true})
		polled <- err
	}()
	<-polling
	_, err = client.Heartbeat(guardedContext(t), &coordinatorv1.HeartbeatRequest{WorkerId: "worker", Namespaces: true})
	require.Error(t, err)
	select {
	case err := <-polled:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the poll still waits on the older coordinator")
	}
}

// A worker with namespaces on claims no agent session cleanup from a
// coordinator it refused, which could not take the cleanup's completion.
func TestClientClaimsNoCleanupFromRefusedCoordinator(t *testing.T) {
	t.Parallel()

	older := &mockCoordinatorService{
		heartbeatFunc: func(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			return &coordinatorv1.HeartbeatResponse{}, nil
		},
	}
	server, addr := startMockServer(t, older)
	t.Cleanup(server.Stop)
	registry, err := coordinator.NewStaticRegistry([]string{addr})
	require.NoError(t, err)
	client := coordinator.New(registry, coordinator.DefaultConfig())
	_, err = client.Heartbeat(guardedContext(t), &coordinatorv1.HeartbeatRequest{WorkerId: "worker", Namespaces: true})
	require.Error(t, err)

	cleanups, ok := client.(coordinator.AgentSessionCleanupClient)
	require.True(t, ok)
	_, err = cleanups.ClaimAgentSessionCleanup(guardedContext(t), &coordinatorv1.ClaimAgentSessionCleanupRequest{WorkerId: "worker"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no coordinator serves namespaces")
}

// A worker with namespaces on sends no call for another namespace's run to a
// coordinator it refused, which would look the run up among the default
// namespace's runs.
func TestClientSendsNoNamespaceCallToRefusedCoordinator(t *testing.T) {
	t.Parallel()

	var olderHeartbeats, olderStatusCalls atomic.Int32
	older := &mockCoordinatorService{
		heartbeatFunc: func(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			olderHeartbeats.Add(1)
			return &coordinatorv1.HeartbeatResponse{}, nil
		},
		getRunStatusFunc: func(context.Context, *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
			olderStatusCalls.Add(1)
			return &coordinatorv1.GetDAGRunStatusResponse{}, nil
		},
	}
	current := &mockCoordinatorService{
		heartbeatFunc: func(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			return &coordinatorv1.HeartbeatResponse{Namespaces: true}, nil
		},
		getRunStatusFunc: func(context.Context, *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
			return &coordinatorv1.GetDAGRunStatusResponse{}, nil
		},
	}
	registry, err := coordinator.NewStaticRegistry(startMockServers(t, older, current))
	require.NoError(t, err)
	client := coordinator.New(registry, coordinator.DefaultConfig())
	for olderHeartbeats.Load() == 0 {
		_, _ = client.Heartbeat(guardedContext(t), &coordinatorv1.HeartbeatRequest{WorkerId: "worker", Namespaces: true})
	}

	weather := coordinator.InNamespace(client, dispatch.NamespaceScope{ID: "weather"})
	for range 5 {
		_, err := weather.GetDAGRunStatus(guardedContext(t), "forecast", "run-1", nil)
		require.NoError(t, err)
	}
	assert.Zero(t, olderStatusCalls.Load())
}

// A client for a worker's attempt of another namespace names that attempt in
// its run status reads, so the coordinator can check the caller's lease.
func TestClientInAttemptSendsCallerWithStatusRead(t *testing.T) {
	t.Parallel()

	callers := make(chan *coordinatorv1.CallerAttempt, 1)
	service := &mockCoordinatorService{
		getRunStatusFunc: func(_ context.Context, req *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
			callers <- req.GetCaller()
			return &coordinatorv1.GetDAGRunStatusResponse{}, nil
		},
	}
	registry, err := coordinator.NewStaticRegistry(startMockServers(t, service))
	require.NoError(t, err)
	run := coordinator.WorkerAttempt{
		WorkerID: "worker-1", AttemptKey: "key-1", AttemptID: "attempt-1", Namespace: dispatch.NamespaceScope{ID: "weather"},
	}
	client := coordinator.InAttempt(coordinator.New(registry, coordinator.DefaultConfig()), run)

	_, err = client.GetDAGRunStatus(guardedContext(t), "forecast", "run-1", nil)
	require.NoError(t, err)
	caller := <-callers
	require.NotNil(t, caller)
	assert.Equal(t, "worker-1", caller.GetWorkerId())
	assert.Equal(t, "key-1", caller.GetAttemptKey())
	assert.Equal(t, "attempt-1", caller.GetAttemptId())
}

// startMockServers serves each of services and returns their addresses.
func startMockServers(t *testing.T, services ...*mockCoordinatorService) []string {
	t.Helper()
	addresses := make([]string, 0, len(services))
	for _, service := range services {
		server, addr := startMockServer(t, service)
		t.Cleanup(server.Stop)
		addresses = append(addresses, addr)
	}
	return addresses
}

func TestClientGetWorkers(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	expectedWorkers := []*coordinatorv1.WorkerInfo{
		{
			WorkerId:     "worker-1",
			TotalPollers: 5,
		},
		{
			WorkerId:     "worker-2",
			TotalPollers: 3,
		},
	}

	mockCoord := &mockCoordinatorService{
		getWorkersFunc: func(_ context.Context, _ *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
			return &coordinatorv1.GetWorkersResponse{Workers: expectedWorkers}, nil
		},
	}

	server, addr := startMockServer(t, mockCoord)
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}

	client := coordinator.New(monitor, config)

	workers, err := client.GetWorkers(guardedContext(t))
	require.NoError(t, err)
	assert.Len(t, workers, 2)
	assert.Equal(t, "worker-1", workers[0].WorkerId)
	assert.Equal(t, "worker-2", workers[1].WorkerId)
}

func TestClientGetWorkers_DeduplicatesAndSorts(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	olderHeartbeat := time.Now().Add(-2 * time.Minute).Unix()
	newerHeartbeat := time.Now().Unix()

	oldTask := &coordinatorv1.RunningTask{DagRunId: "old-run", DagName: "old-dag"}
	newTask := &coordinatorv1.RunningTask{DagRunId: "new-run", DagName: "new-dag"}

	coord1 := &mockCoordinatorService{
		getWorkersFunc: func(_ context.Context, _ *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
			return &coordinatorv1.GetWorkersResponse{
				Workers: []*coordinatorv1.WorkerInfo{
					{
						WorkerId:        "worker-b",
						Labels:          map[string]string{"source": "old"},
						TotalPollers:    2,
						BusyPollers:     1,
						RunningTasks:    []*coordinatorv1.RunningTask{oldTask},
						LastHeartbeatAt: olderHeartbeat,
						HealthStatus:    coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_WARNING,
					},
				},
			}, nil
		},
	}
	server1, addr1 := startMockServer(t, coord1)
	defer server1.Stop()

	coord2 := &mockCoordinatorService{
		getWorkersFunc: func(_ context.Context, _ *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
			return &coordinatorv1.GetWorkersResponse{
				Workers: []*coordinatorv1.WorkerInfo{
					{
						WorkerId:        "worker-a",
						Labels:          map[string]string{"role": "gpu"},
						TotalPollers:    4,
						BusyPollers:     0,
						LastHeartbeatAt: newerHeartbeat,
						HealthStatus:    coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_HEALTHY,
					},
					{
						WorkerId:        "worker-b",
						Labels:          map[string]string{"source": "new"},
						TotalPollers:    5,
						BusyPollers:     3,
						RunningTasks:    []*coordinatorv1.RunningTask{newTask},
						LastHeartbeatAt: newerHeartbeat,
						HealthStatus:    coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_HEALTHY,
					},
				},
			}, nil
		},
	}
	server2, addr2 := startMockServer(t, coord2)
	defer server2.Stop()

	host1, port1 := parseHostPort(addr1)
	host2, port2 := parseHostPort(addr2)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-2", Host: host2, Port: port2, Status: serviceregistry.ServiceStatusActive},
			{ID: "coord-1", Host: host1, Port: port1, Status: serviceregistry.ServiceStatusActive},
		},
	}

	client := coordinator.New(monitor, config)

	workers, err := client.GetWorkers(guardedContext(t))
	require.NoError(t, err)
	require.Len(t, workers, 2)

	assert.Equal(t, "worker-a", workers[0].WorkerId)
	assert.Equal(t, "worker-b", workers[1].WorkerId)

	assert.Equal(t, newerHeartbeat, workers[1].LastHeartbeatAt)
	assert.Equal(t, map[string]string{"source": "new"}, workers[1].Labels)
	assert.Equal(t, int32(5), workers[1].TotalPollers)
	assert.Equal(t, int32(3), workers[1].BusyPollers)
	assert.Equal(t, coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_HEALTHY, workers[1].HealthStatus)
	require.Len(t, workers[1].RunningTasks, 1)
	assert.Equal(t, "new-run", workers[1].RunningTasks[0].DagRunId)
}

func TestClientGetWorkers_TieBreakIsIndependentOfDiscoveryOrder(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	sameHeartbeat := time.Now().Unix()

	coordA := &mockCoordinatorService{
		getWorkersFunc: func(_ context.Context, _ *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
			return &coordinatorv1.GetWorkersResponse{
				Workers: []*coordinatorv1.WorkerInfo{
					{
						WorkerId:        "worker-1",
						Labels:          map[string]string{"source": "coord-a"},
						BusyPollers:     1,
						LastHeartbeatAt: sameHeartbeat,
					},
				},
			}, nil
		},
	}
	serverA, addrA := startMockServer(t, coordA)
	defer serverA.Stop()

	coordB := &mockCoordinatorService{
		getWorkersFunc: func(_ context.Context, _ *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
			return &coordinatorv1.GetWorkersResponse{
				Workers: []*coordinatorv1.WorkerInfo{
					{
						WorkerId:        "worker-1",
						Labels:          map[string]string{"source": "coord-b"},
						BusyPollers:     2,
						LastHeartbeatAt: sameHeartbeat,
					},
				},
			}, nil
		},
	}
	serverB, addrB := startMockServer(t, coordB)
	defer serverB.Stop()

	hostA, portA := parseHostPort(addrA)
	hostB, portB := parseHostPort(addrB)
	memberA := serviceregistry.HostInfo{ID: "coord-a", Host: hostA, Port: portA, Status: serviceregistry.ServiceStatusActive}
	memberB := serviceregistry.HostInfo{ID: "coord-b", Host: hostB, Port: portB, Status: serviceregistry.ServiceStatusActive}

	getWorker := func(members ...serviceregistry.HostInfo) *coordinatorv1.WorkerInfo {
		client := coordinator.New(&mockServiceMonitor{members: members}, config)

		workers, err := client.GetWorkers(guardedContext(t))
		require.NoError(t, err)
		require.Len(t, workers, 1)
		return workers[0]
	}

	forward := getWorker(memberA, memberB)
	reverse := getWorker(memberB, memberA)

	assert.Equal(t, forward.Labels, reverse.Labels)
	assert.Equal(t, forward.BusyPollers, reverse.BusyPollers)
	require.True(t,
		(forward.Labels["source"] == "coord-a" && forward.BusyPollers == 1) ||
			(forward.Labels["source"] == "coord-b" && forward.BusyPollers == 2),
		"selected worker fields must come from one coordinator report",
	)
}

func TestClientGetWorkers_PartialFailureStillReturnsWorkers(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	failingCoord := &mockCoordinatorService{
		getWorkersFunc: func(_ context.Context, _ *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
			return nil, status.Error(codes.Unavailable, "coordinator unavailable")
		},
	}
	failingServer, failingAddr := startMockServer(t, failingCoord)
	defer failingServer.Stop()

	successCoord := &mockCoordinatorService{
		getWorkersFunc: func(_ context.Context, _ *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
			return &coordinatorv1.GetWorkersResponse{
				Workers: []*coordinatorv1.WorkerInfo{
					{
						WorkerId:        "worker-1",
						LastHeartbeatAt: time.Now().Unix(),
					},
				},
			}, nil
		},
	}
	successServer, successAddr := startMockServer(t, successCoord)
	defer successServer.Stop()

	failingHost, failingPort := parseHostPort(failingAddr)
	successHost, successPort := parseHostPort(successAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-fail", Host: failingHost, Port: failingPort, Status: serviceregistry.ServiceStatusActive},
			{ID: "coord-ok", Host: successHost, Port: successPort, Status: serviceregistry.ServiceStatusActive},
		},
	}

	client := coordinator.New(monitor, config)

	workers, err := client.GetWorkers(guardedContext(t))
	require.Error(t, err)
	require.Len(t, workers, 1)
	assert.Equal(t, "worker-1", workers[0].WorkerId)
	assert.ErrorIs(t, err, coordinator.ErrPartialWorkers)
	assert.ErrorContains(t, err, "coordinator unavailable")
}

// A coordinator that refuses the server says what to change, so one that
// cannot be reached, read after it, does not hide the refusal.
func TestClientGetWorkers_KeepsRefusalOverUnreachable(t *testing.T) {
	t.Parallel()

	answers := make([]error, 2)
	services := make([]*mockCoordinatorService, len(answers))
	for i := range services {
		services[i] = &mockCoordinatorService{
			getWorkersFunc: func(context.Context, *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
				return nil, answers[i]
			},
		}
	}
	addresses := startMockServers(t, services...)
	// The client reads coordinators in address order: the refusal first.
	first := 0
	if addresses[1] < addresses[0] {
		first = 1
	}
	answers[first] = status.Error(codes.Unauthenticated, "peer token required")
	answers[1-first] = status.Error(codes.Unavailable, "coordinator unavailable")

	monitor := &mockServiceMonitor{}
	for i, address := range addresses {
		host, port := parseHostPort(address)
		monitor.members = append(monitor.members, serviceregistry.HostInfo{
			ID: fmt.Sprintf("coord-%d", i), Host: host, Port: port, Status: serviceregistry.ServiceStatusActive,
		})
	}

	_, err := coordinator.New(monitor, coordinator.DefaultConfig()).GetWorkers(guardedContext(t))
	require.Error(t, err)
	assert.Equal(t, codes.Unauthenticated, status.Code(err))
}

// stateMutationTestTimeout bounds the one call of a state mutation. The mock
// coordinators fail at once, so the bound only has to cover a slow first
// connection: a short one ended the call before it reached any coordinator.
const stateMutationTestTimeout = 5 * time.Second

func TestClientStateMutationDoesNotRetryAfterRPCError(t *testing.T) {
	t.Parallel()

	t.Run("PutState", func(t *testing.T) {
		t.Parallel()

		config := coordinator.DefaultConfig()
		config.RequestTimeout = stateMutationTestTimeout

		var firstCalls atomic.Int32
		firstCoord := &mockCoordinatorService{
			putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
				firstCalls.Add(1)
				return nil, status.Error(codes.Unavailable, "ambiguous write")
			},
		}
		firstServer, firstAddr := startMockServer(t, firstCoord)
		defer firstServer.Stop()

		var secondCalls atomic.Int32
		secondCoord := &mockCoordinatorService{
			putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
				secondCalls.Add(1)
				return nil, status.Error(codes.Unavailable, "ambiguous write")
			},
		}
		secondServer, secondAddr := startMockServer(t, secondCoord)
		defer secondServer.Stop()

		firstHost, firstPort := parseHostPort(firstAddr)
		secondHost, secondPort := parseHostPort(secondAddr)
		monitor := &mockServiceMonitor{
			members: []serviceregistry.HostInfo{
				{ID: "coord-b", Host: secondHost, Port: secondPort, Status: serviceregistry.ServiceStatusActive},
				{ID: "coord-a", Host: firstHost, Port: firstPort, Status: serviceregistry.ServiceStatusActive},
			},
		}

		stateClient, ok := coordinator.New(monitor, config).(coordinator.StateClient)
		require.True(t, ok)

		ctx, cancel := context.WithTimeout(context.Background(), 2*stateMutationTestTimeout)
		defer cancel()

		_, err := stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{
			Ref:   &coordinatorv1.StateRef{Scope: "dag", Store: "daily-agent", Key: "cursor"},
			Value: []byte(`1`),
		})
		require.Error(t, err)
		assert.Equal(t, int32(1), firstCalls.Load()+secondCalls.Load())
	})

	t.Run("DeleteState", func(t *testing.T) {
		t.Parallel()

		config := coordinator.DefaultConfig()
		config.RequestTimeout = stateMutationTestTimeout

		var firstCalls atomic.Int32
		firstCoord := &mockCoordinatorService{
			deleteStateFunc: func(context.Context, *coordinatorv1.DeleteStateRequest) (*coordinatorv1.DeleteStateResponse, error) {
				firstCalls.Add(1)
				return nil, status.Error(codes.Unavailable, "ambiguous delete")
			},
		}
		firstServer, firstAddr := startMockServer(t, firstCoord)
		defer firstServer.Stop()

		var secondCalls atomic.Int32
		secondCoord := &mockCoordinatorService{
			deleteStateFunc: func(context.Context, *coordinatorv1.DeleteStateRequest) (*coordinatorv1.DeleteStateResponse, error) {
				secondCalls.Add(1)
				return nil, status.Error(codes.Unavailable, "ambiguous delete")
			},
		}
		secondServer, secondAddr := startMockServer(t, secondCoord)
		defer secondServer.Stop()

		firstHost, firstPort := parseHostPort(firstAddr)
		secondHost, secondPort := parseHostPort(secondAddr)
		monitor := &mockServiceMonitor{
			members: []serviceregistry.HostInfo{
				{ID: "coord-b", Host: secondHost, Port: secondPort, Status: serviceregistry.ServiceStatusActive},
				{ID: "coord-a", Host: firstHost, Port: firstPort, Status: serviceregistry.ServiceStatusActive},
			},
		}

		stateClient, ok := coordinator.New(monitor, config).(coordinator.StateClient)
		require.True(t, ok)

		ctx, cancel := context.WithTimeout(context.Background(), 2*stateMutationTestTimeout)
		defer cancel()

		_, err := stateClient.DeleteState(ctx, &coordinatorv1.DeleteStateRequest{
			Ref: &coordinatorv1.StateRef{Scope: "dag", Store: "daily-agent", Key: "cursor"},
		})
		require.Error(t, err)
		assert.Equal(t, int32(1), firstCalls.Load()+secondCalls.Load())
	})
}

func TestClientStateOperationsUsePinnedCoordinator(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	ref := &coordinatorv1.StateRef{Scope: "dag", Store: "daily-agent", Key: "cursor"}
	entry := &coordinatorv1.StateEntry{Ref: ref, Value: []byte(`1`), Version: 1}

	var firstGets atomic.Int32
	var firstPuts atomic.Int32
	var firstDeletes atomic.Int32
	var firstLists atomic.Int32
	firstCoord := &mockCoordinatorService{
		getStateFunc: func(context.Context, *coordinatorv1.GetStateRequest) (*coordinatorv1.GetStateResponse, error) {
			firstGets.Add(1)
			return &coordinatorv1.GetStateResponse{Found: true, Entry: entry}, nil
		},
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			firstPuts.Add(1)
			return &coordinatorv1.PutStateResponse{Entry: entry}, nil
		},
		deleteStateFunc: func(context.Context, *coordinatorv1.DeleteStateRequest) (*coordinatorv1.DeleteStateResponse, error) {
			firstDeletes.Add(1)
			return &coordinatorv1.DeleteStateResponse{Deleted: true}, nil
		},
		listStateFunc: func(context.Context, *coordinatorv1.ListStateRequest) (*coordinatorv1.ListStateResponse, error) {
			firstLists.Add(1)
			return &coordinatorv1.ListStateResponse{Entries: []*coordinatorv1.StateEntry{entry}}, nil
		},
	}
	firstServer, firstAddr := startMockServer(t, firstCoord)
	defer firstServer.Stop()

	var secondCalls atomic.Int32
	secondCoord := &mockCoordinatorService{
		getStateFunc: func(context.Context, *coordinatorv1.GetStateRequest) (*coordinatorv1.GetStateResponse, error) {
			secondCalls.Add(1)
			return &coordinatorv1.GetStateResponse{Found: true, Entry: entry}, nil
		},
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			secondCalls.Add(1)
			return &coordinatorv1.PutStateResponse{Entry: entry}, nil
		},
		deleteStateFunc: func(context.Context, *coordinatorv1.DeleteStateRequest) (*coordinatorv1.DeleteStateResponse, error) {
			secondCalls.Add(1)
			return &coordinatorv1.DeleteStateResponse{Deleted: true}, nil
		},
		listStateFunc: func(context.Context, *coordinatorv1.ListStateRequest) (*coordinatorv1.ListStateResponse, error) {
			secondCalls.Add(1)
			return &coordinatorv1.ListStateResponse{Entries: []*coordinatorv1.StateEntry{entry}}, nil
		},
	}
	secondServer, secondAddr := startMockServer(t, secondCoord)
	defer secondServer.Stop()

	firstHost, firstPort := parseHostPort(firstAddr)
	secondHost, secondPort := parseHostPort(secondAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-b", Host: secondHost, Port: secondPort, Status: serviceregistry.ServiceStatusActive},
			{ID: "coord-a", Host: firstHost, Port: firstPort, Status: serviceregistry.ServiceStatusActive},
		},
	}

	stateClient, ok := coordinator.New(monitor, config).(coordinator.StateClient)
	require.True(t, ok)

	ctx := guardedContext(t)

	_, err := stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`1`)})
	require.NoError(t, err)
	_, err = stateClient.GetState(ctx, &coordinatorv1.GetStateRequest{Ref: ref})
	require.NoError(t, err)
	_, err = stateClient.ListState(ctx, &coordinatorv1.ListStateRequest{Scope: "dag", Store: "daily-agent"})
	require.NoError(t, err)
	_, err = stateClient.DeleteState(ctx, &coordinatorv1.DeleteStateRequest{Ref: ref})
	require.NoError(t, err)

	firstCalls := firstPuts.Load() + firstGets.Load() + firstLists.Load() + firstDeletes.Load()
	secondCallCount := secondCalls.Load()
	assert.True(t, firstCalls == 4 || secondCallCount == 4)
	assert.True(t, firstCalls == 0 || secondCallCount == 0)
}

func TestClientStateCoordinatorPinIsDeterministicByStoreAcrossClients(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	ref := &coordinatorv1.StateRef{Scope: "dag", Store: "daily-agent", Key: "cursor"}
	entry := &coordinatorv1.StateEntry{Ref: ref, Value: []byte(`1`), Version: 1}

	var firstPuts atomic.Int32
	firstCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			firstPuts.Add(1)
			return &coordinatorv1.PutStateResponse{Entry: entry}, nil
		},
	}
	firstServer, firstAddr := startMockServer(t, firstCoord)
	defer firstServer.Stop()

	var secondPuts atomic.Int32
	secondCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			secondPuts.Add(1)
			return &coordinatorv1.PutStateResponse{Entry: entry}, nil
		},
	}
	secondServer, secondAddr := startMockServer(t, secondCoord)
	defer secondServer.Stop()

	firstHost, firstPort := parseHostPort(firstAddr)
	secondHost, secondPort := parseHostPort(secondAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-b", Host: secondHost, Port: secondPort, Status: serviceregistry.ServiceStatusActive},
			{ID: "coord-a", Host: firstHost, Port: firstPort, Status: serviceregistry.ServiceStatusActive},
		},
	}

	firstClient, ok := coordinator.New(monitor, config).(coordinator.StateClient)
	require.True(t, ok)
	secondClient, ok := coordinator.New(monitor, config).(coordinator.StateClient)
	require.True(t, ok)

	ctx := guardedContext(t)

	_, err := firstClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`1`)})
	require.NoError(t, err)
	_, err = secondClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`2`)})
	require.NoError(t, err)

	firstCallCount := firstPuts.Load()
	secondCallCount := secondPuts.Load()
	assert.Equal(t, int32(2), firstCallCount+secondCallCount)
	assert.True(t, firstCallCount == 2 || secondCallCount == 2)
}

func TestClientStatePinnedCoordinatorDoesNotFailOverAfterUnavailable(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	ref := &coordinatorv1.StateRef{Scope: "dag", Store: "daily-agent", Key: "cursor"}
	entry := &coordinatorv1.StateEntry{Ref: ref, Value: []byte(`1`), Version: 1}

	var firstPuts atomic.Int32
	firstCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			if firstPuts.Add(1) == 1 {
				return &coordinatorv1.PutStateResponse{Entry: entry}, nil
			}
			return nil, status.Error(codes.Unavailable, "ambiguous write")
		},
	}
	firstServer, firstAddr := startMockServer(t, firstCoord)
	defer firstServer.Stop()

	var secondPuts atomic.Int32
	secondCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			if secondPuts.Add(1) == 1 {
				return &coordinatorv1.PutStateResponse{Entry: entry}, nil
			}
			return nil, status.Error(codes.Unavailable, "ambiguous write")
		},
	}
	secondServer, secondAddr := startMockServer(t, secondCoord)
	defer secondServer.Stop()

	firstHost, firstPort := parseHostPort(firstAddr)
	secondHost, secondPort := parseHostPort(secondAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-b", Host: secondHost, Port: secondPort, Status: serviceregistry.ServiceStatusActive},
			{ID: "coord-a", Host: firstHost, Port: firstPort, Status: serviceregistry.ServiceStatusActive},
		},
	}

	stateClient, ok := coordinator.New(monitor, config).(coordinator.StateClient)
	require.True(t, ok)

	ctx := guardedContext(t)

	_, err := stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`1`)})
	require.NoError(t, err)

	_, err = stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`2`)})
	require.Error(t, err)

	firstCallCount := firstPuts.Load()
	secondCallCount := secondPuts.Load()
	assert.True(t, firstCallCount == 2 || secondCallCount == 2)
	assert.True(t, firstCallCount == 0 || secondCallCount == 0)
}

func TestClientStatePinnedCoordinatorRefreshesSameCoordinatorEndpoint(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	ref := &coordinatorv1.StateRef{Scope: "dag", Store: "daily-agent", Key: "cursor"}
	entry := &coordinatorv1.StateEntry{Ref: ref, Value: []byte(`1`), Version: 1}

	oldCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			return &coordinatorv1.PutStateResponse{Entry: entry}, nil
		},
	}
	oldServer, oldAddr := startMockServer(t, oldCoord)
	oldServerStopped := false
	defer func() {
		if !oldServerStopped {
			oldServer.Stop()
		}
	}()

	var newPuts atomic.Int32
	newCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			newPuts.Add(1)
			return &coordinatorv1.PutStateResponse{Entry: entry}, nil
		},
	}
	newServer, newAddr := startMockServer(t, newCoord)
	defer newServer.Stop()

	oldHost, oldPort := parseHostPort(oldAddr)
	newHost, newPort := parseHostPort(newAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-a", Host: oldHost, Port: oldPort, Status: serviceregistry.ServiceStatusActive},
		},
	}

	stateClient, ok := coordinator.New(monitor, config).(coordinator.StateClient)
	require.True(t, ok)

	ctx := guardedContext(t)

	_, err := stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`1`)})
	require.NoError(t, err)

	monitor.members = []serviceregistry.HostInfo{
		{ID: "coord-a", Host: newHost, Port: newPort, Status: serviceregistry.ServiceStatusActive},
	}
	oldServer.Stop()
	oldServerStopped = true

	_, err = stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`2`)})
	require.Error(t, err)

	_, err = stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`3`)})
	require.NoError(t, err)
	assert.Equal(t, int32(1), newPuts.Load())
}

func TestClientStatePinnedCoordinatorRefreshesSameCoordinatorEndpointAfterDeadlineExceeded(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	ref := &coordinatorv1.StateRef{Scope: "dag", Store: "daily-agent", Key: "cursor"}
	entry := &coordinatorv1.StateEntry{Ref: ref, Value: []byte(`1`), Version: 1}

	var oldPuts atomic.Int32
	oldCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			if oldPuts.Add(1) == 1 {
				return &coordinatorv1.PutStateResponse{Entry: entry}, nil
			}
			return nil, status.Error(codes.DeadlineExceeded, "stale endpoint")
		},
	}
	oldServer, oldAddr := startMockServer(t, oldCoord)
	defer oldServer.Stop()

	var newPuts atomic.Int32
	newCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			newPuts.Add(1)
			return &coordinatorv1.PutStateResponse{Entry: entry}, nil
		},
	}
	newServer, newAddr := startMockServer(t, newCoord)
	defer newServer.Stop()

	oldHost, oldPort := parseHostPort(oldAddr)
	newHost, newPort := parseHostPort(newAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-a", Host: oldHost, Port: oldPort, Status: serviceregistry.ServiceStatusActive},
		},
	}

	stateClient, ok := coordinator.New(monitor, config).(coordinator.StateClient)
	require.True(t, ok)

	ctx := guardedContext(t)

	_, err := stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`1`)})
	require.NoError(t, err)

	monitor.members = []serviceregistry.HostInfo{
		{ID: "coord-a", Host: newHost, Port: newPort, Status: serviceregistry.ServiceStatusActive},
	}

	_, err = stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`2`)})
	require.Error(t, err)

	_, err = stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`3`)})
	require.NoError(t, err)
	assert.Equal(t, int32(2), oldPuts.Load())
	assert.Equal(t, int32(1), newPuts.Load())
}

func TestClientStatePinnedCoordinatorReselectsWhenCoordinatorIDDisappears(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	ref := &coordinatorv1.StateRef{Scope: "dag", Store: "daily-agent", Key: "cursor"}
	entry := &coordinatorv1.StateEntry{Ref: ref, Value: []byte(`1`), Version: 1}

	var oldPuts atomic.Int32
	oldCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			if oldPuts.Add(1) == 1 {
				return &coordinatorv1.PutStateResponse{Entry: entry}, nil
			}
			return nil, status.Error(codes.Unavailable, "stale coordinator")
		},
	}
	oldServer, oldAddr := startMockServer(t, oldCoord)
	defer oldServer.Stop()

	var newPuts atomic.Int32
	newCoord := &mockCoordinatorService{
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			newPuts.Add(1)
			return &coordinatorv1.PutStateResponse{Entry: entry}, nil
		},
	}
	newServer, newAddr := startMockServer(t, newCoord)
	defer newServer.Stop()

	oldHost, oldPort := parseHostPort(oldAddr)
	newHost, newPort := parseHostPort(newAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-a", Host: oldHost, Port: oldPort, Status: serviceregistry.ServiceStatusActive},
		},
	}

	stateClient, ok := coordinator.New(monitor, config).(coordinator.StateClient)
	require.True(t, ok)

	ctx := guardedContext(t)

	_, err := stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`1`)})
	require.NoError(t, err)

	monitor.members = []serviceregistry.HostInfo{
		{ID: "coord-b", Host: newHost, Port: newPort, Status: serviceregistry.ServiceStatusActive},
	}

	_, err = stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`2`)})
	require.Error(t, err)

	_, err = stateClient.PutState(ctx, &coordinatorv1.PutStateRequest{Ref: ref, Value: []byte(`3`)})
	require.NoError(t, err)
	assert.Equal(t, int32(2), oldPuts.Load())
	assert.Equal(t, int32(1), newPuts.Load())
}

func TestClientHeartbeat(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	var receivedReq *coordinatorv1.HeartbeatRequest
	mockCoord := &mockCoordinatorService{
		heartbeatFunc: func(_ context.Context, req *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			receivedReq = req
			return &coordinatorv1.HeartbeatResponse{}, nil
		},
	}

	server, addr := startMockServer(t, mockCoord)
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}

	client := coordinator.New(monitor, config)

	req := &coordinatorv1.HeartbeatRequest{
		WorkerId: "test-worker",
		Stats: &coordinatorv1.WorkerStats{
			TotalPollers: 5,
			BusyPollers:  2,
		},
	}

	resp, err := client.Heartbeat(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, resp, "HeartbeatResponse should not be nil")
	require.NotNil(t, receivedReq)
	assert.Equal(t, "test-worker", receivedReq.WorkerId)
	assert.NotNil(t, receivedReq.Stats)
	assert.Equal(t, int32(5), receivedReq.Stats.TotalPollers)
	assert.Equal(t, int32(2), receivedReq.Stats.BusyPollers)
}

func TestClientHeartbeatWithSkipTLSVerify(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()
	config.Insecure = false
	config.SkipTLSVerify = true
	config.MaxRetries = 0
	require.NoError(t, config.Validate())

	mockCoord := &mockCoordinatorService{
		heartbeatFunc: func(_ context.Context, _ *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			return &coordinatorv1.HeartbeatResponse{}, nil
		},
	}

	server, addr := startMockTLSServer(t, mockCoord)
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}

	ctx := t.Context()
	client := coordinator.New(monitor, config)
	defer requireCleanup(t, client)

	_, err := client.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{WorkerId: "test-worker"})
	require.NoError(t, err)
}

func TestClientTreatsDiscoveredEndpointsAsDistinctOwners(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()
	config.MaxRetries = 0

	var oldHeartbeats atomic.Int32
	var oldReports atomic.Int32
	var oldPuts atomic.Int32
	oldCoord := &mockCoordinatorService{
		heartbeatFunc: func(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			oldHeartbeats.Add(1)
			return &coordinatorv1.HeartbeatResponse{}, nil
		},
		reportStatusFunc: func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			oldReports.Add(1)
			return &coordinatorv1.ReportStatusResponse{}, nil
		},
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			oldPuts.Add(1)
			return &coordinatorv1.PutStateResponse{}, nil
		},
	}
	oldServer, oldAddr := startMockServer(t, oldCoord)
	defer oldServer.Stop()

	var newHeartbeats atomic.Int32
	var newReports atomic.Int32
	var newPuts atomic.Int32
	newCoord := &mockCoordinatorService{
		heartbeatFunc: func(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			newHeartbeats.Add(1)
			return &coordinatorv1.HeartbeatResponse{}, nil
		},
		reportStatusFunc: func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			newReports.Add(1)
			return &coordinatorv1.ReportStatusResponse{}, nil
		},
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			newPuts.Add(1)
			return &coordinatorv1.PutStateResponse{}, nil
		},
	}
	newServer, newAddr := startMockServer(t, newCoord)
	defer newServer.Stop()

	oldHost, oldPort := parseHostPort(oldAddr)
	newHost, newPort := parseHostPort(newAddr)
	oldStartedAt := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	oldMember := serviceregistry.HostInfo{ID: "coord-a", Host: oldHost, Port: oldPort, Status: serviceregistry.ServiceStatusActive, StartedAt: oldStartedAt}
	newMember := serviceregistry.HostInfo{ID: "coord-a", Host: newHost, Port: newPort, Status: serviceregistry.ServiceStatusActive, StartedAt: oldStartedAt.Add(time.Minute)}
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{oldMember},
	}
	client := coordinator.New(monitor, config)

	request := &coordinatorv1.HeartbeatRequest{WorkerId: "test-worker"}
	_, err := client.Heartbeat(context.Background(), request)
	require.NoError(t, err)

	stateClient, ok := client.(coordinator.StateClient)
	require.True(t, ok)
	_, err = stateClient.PutState(context.Background(), &coordinatorv1.PutStateRequest{
		Ref: &coordinatorv1.StateRef{Scope: "dag", Store: "test", Key: "state"},
	})
	require.NoError(t, err)

	monitor.members = []serviceregistry.HostInfo{newMember}
	_, err = stateClient.PutState(context.Background(), &coordinatorv1.PutStateRequest{
		Ref: &coordinatorv1.StateRef{Scope: "dag", Store: "new", Key: "state"},
	})
	require.NoError(t, err)
	assert.Equal(t, int32(1), oldPuts.Load())
	assert.Equal(t, int32(1), newPuts.Load())

	_, err = client.Heartbeat(t.Context(), request)
	require.NoError(t, err)
	assert.Equal(t, int32(1), newHeartbeats.Load())

	_, err = stateClient.PutState(context.Background(), &coordinatorv1.PutStateRequest{
		Ref: &coordinatorv1.StateRef{Scope: "dag", Store: "test", Key: "state"},
	})
	require.NoError(t, err)
	assert.Equal(t, int32(2), oldPuts.Load())
	assert.Equal(t, int32(1), newPuts.Load())

	monitor.members = []serviceregistry.HostInfo{oldMember}
	_, err = client.Heartbeat(context.Background(), request)
	require.NoError(t, err)
	assert.Equal(t, int32(2), oldHeartbeats.Load())
	assert.Equal(t, int32(1), newHeartbeats.Load())

	_, err = client.ReportStatusTo(guardedContext(t), oldMember, &coordinatorv1.ReportStatusRequest{})
	require.NoError(t, err)
	assert.Equal(t, int32(1), oldReports.Load())
	assert.Zero(t, newReports.Load())
}

// failoverHeartbeatTimeout bounds heartbeats in failover tests. A stalled
// first attempt uses half of it, and the other half must cover a health
// check and the heartbeat on a loaded CI host.
const failoverHeartbeatTimeout = 4 * time.Second

// connectMembers opens the client's connection to each member before a
// failover test starts its timed call. A stalled first attempt leaves the
// next coordinator only the rest of the heartbeat timeout, which a new
// connection on a loaded host can use up before any RPC is sent.
func connectMembers(t *testing.T, client coordinator.Client, members []serviceregistry.HostInfo) {
	t.Helper()
	for _, member := range members {
		require.NoError(t, coordinator.ConnectForTest(guardedContext(t), client, member))
	}
}

func TestClientHeartbeatFailsOverWithinConfiguredTimeout(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()
	config.MaxRetries = 0
	config.HeartbeatTimeout = failoverHeartbeatTimeout

	var heartbeatCalls atomic.Int32
	heartbeatFunc := func(ctx context.Context, _ *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
		if heartbeatCalls.Add(1) == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &coordinatorv1.HeartbeatResponse{}, nil
	}

	firstServer, firstAddr := startMockServer(t, &mockCoordinatorService{
		heartbeatFunc: heartbeatFunc,
	})
	defer firstServer.Stop()
	secondServer, secondAddr := startMockServer(t, &mockCoordinatorService{
		heartbeatFunc: heartbeatFunc,
	})
	defer secondServer.Stop()

	firstHost, firstPort := parseHostPort(firstAddr)
	secondHost, secondPort := parseHostPort(secondAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-a", Host: firstHost, Port: firstPort, Status: serviceregistry.ServiceStatusActive},
			{ID: "coord-b", Host: secondHost, Port: secondPort, Status: serviceregistry.ServiceStatusActive},
		},
	}
	client := coordinator.New(monitor, config)
	connectMembers(t, client, monitor.members)

	resp, err := client.Heartbeat(context.Background(), &coordinatorv1.HeartbeatRequest{WorkerId: "test-worker"})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, int32(2), heartbeatCalls.Load())
}

func TestClientOwnerCallFailsOverAndCachesSuccessfulRoute(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	var ownerCalls atomic.Int32
	ownerServer, ownerAddr := startMockServer(t, &mockCoordinatorService{
		reportStatusFunc: func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			ownerCalls.Add(1)
			return nil, status.Error(codes.Unavailable, "owner unavailable")
		},
	})
	defer ownerServer.Stop()

	var replacementCalls atomic.Int32
	replacementServer, replacementAddr := startMockServer(t, &mockCoordinatorService{
		reportStatusFunc: func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			replacementCalls.Add(1)
			return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
		},
	})
	defer replacementServer.Stop()

	ownerHost, ownerPort := parseHostPort(ownerAddr)
	replacementHost, replacementPort := parseHostPort(replacementAddr)
	owner := serviceregistry.HostInfo{ID: "coord-a", Host: ownerHost, Port: ownerPort, Status: serviceregistry.ServiceStatusActive}
	replacement := serviceregistry.HostInfo{ID: "coord-b", Host: replacementHost, Port: replacementPort, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{owner, replacement}}, config)

	for range 2 {
		resp, err := client.ReportStatusTo(guardedContext(t), owner, &coordinatorv1.ReportStatusRequest{})
		require.NoError(t, err)
		require.True(t, resp.Accepted)
	}

	assert.Equal(t, int32(1), ownerCalls.Load())
	assert.Equal(t, int32(2), replacementCalls.Load())
}

func TestClientOwnerCallDoesNotMaskApplicationRejection(t *testing.T) {
	t.Parallel()

	var replacementCalls atomic.Int32
	ownerServer, ownerAddr := startMockServer(t, &mockCoordinatorService{
		reportStatusFunc: func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			return nil, status.Error(codes.FailedPrecondition, "stale attempt")
		},
	})
	defer ownerServer.Stop()
	replacementServer, replacementAddr := startMockServer(t, &mockCoordinatorService{
		reportStatusFunc: func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			replacementCalls.Add(1)
			return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
		},
	})
	defer replacementServer.Stop()

	ownerHost, ownerPort := parseHostPort(ownerAddr)
	replacementHost, replacementPort := parseHostPort(replacementAddr)
	owner := serviceregistry.HostInfo{ID: "coord-a", Host: ownerHost, Port: ownerPort, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{
		owner,
		{ID: "coord-b", Host: replacementHost, Port: replacementPort, Status: serviceregistry.ServiceStatusActive},
	}}, coordinator.DefaultConfig())

	_, err := client.ReportStatusTo(t.Context(), owner, &coordinatorv1.ReportStatusRequest{})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Zero(t, replacementCalls.Load())
}

func TestClientOwnerCallRetriesLegacyNonOwnerRejection(t *testing.T) {
	t.Parallel()

	ownerServer, ownerAddr := startMockServer(t, &mockCoordinatorService{
		reportStatusFunc: func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			return nil, status.Error(codes.FailedPrecondition, "status update sent to non-owner coordinator")
		},
	})
	defer ownerServer.Stop()
	replacementServer, replacementAddr := startMockServer(t, &mockCoordinatorService{
		reportStatusFunc: func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
		},
	})
	defer replacementServer.Stop()

	ownerHost, ownerPort := parseHostPort(ownerAddr)
	replacementHost, replacementPort := parseHostPort(replacementAddr)
	owner := serviceregistry.HostInfo{ID: "coord-a", Host: ownerHost, Port: ownerPort, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{
		owner,
		{ID: "coord-b", Host: replacementHost, Port: replacementPort, Status: serviceregistry.ServiceStatusActive},
	}}, coordinator.DefaultConfig())

	resp, err := client.ReportStatusTo(t.Context(), owner, &coordinatorv1.ReportStatusRequest{})
	require.NoError(t, err)
	require.True(t, resp.Accepted)
}

func TestClientOwnerCallRetriesLegacyClaimEndpointRejection(t *testing.T) {
	t.Parallel()

	ownerServer, ownerAddr := startMockServer(t, &mockCoordinatorService{
		ackTaskClaimFunc: func(context.Context, *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error) {
			return &coordinatorv1.AckTaskClaimResponse{
				Error: "claim belongs to a different coordinator endpoint",
			}, nil
		},
	})
	defer ownerServer.Stop()
	replacementServer, replacementAddr := startMockServer(t, &mockCoordinatorService{
		ackTaskClaimFunc: func(context.Context, *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error) {
			return &coordinatorv1.AckTaskClaimResponse{Accepted: true}, nil
		},
	})
	defer replacementServer.Stop()

	ownerHost, ownerPort := parseHostPort(ownerAddr)
	replacementHost, replacementPort := parseHostPort(replacementAddr)
	owner := serviceregistry.HostInfo{ID: "coord-a", Host: ownerHost, Port: ownerPort, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{
		owner,
		{ID: "coord-b", Host: replacementHost, Port: replacementPort, Status: serviceregistry.ServiceStatusActive},
	}}, coordinator.DefaultConfig())

	resp, err := client.AckTaskClaimTo(t.Context(), owner, &coordinatorv1.AckTaskClaimRequest{})
	require.NoError(t, err)
	require.True(t, resp.Accepted)
}

func TestClientOwnerStreamMovesAfterLegacyNonOwnerRejection(t *testing.T) {
	t.Parallel()

	ownerServer, ownerAddr := startMockServer(t, &mockCoordinatorService{
		streamLogsFunc: func(stream coordinatorv1.CoordinatorService_StreamLogsServer) error {
			_, err := stream.Recv()
			if err != nil {
				return err
			}
			return status.Error(codes.FailedPrecondition, "log chunk sent to non-owner coordinator")
		},
	})
	defer ownerServer.Stop()

	received := make(chan string, 1)
	replacementServer, replacementAddr := startMockServer(t, &mockCoordinatorService{
		streamLogsFunc: func(stream coordinatorv1.CoordinatorService_StreamLogsServer) error {
			chunk, err := stream.Recv()
			if err != nil {
				return err
			}
			received <- string(chunk.Data)
			for {
				_, err = stream.Recv()
				if err == io.EOF {
					return stream.SendAndClose(&coordinatorv1.StreamLogsResponse{})
				}
				if err != nil {
					return err
				}
			}
		},
	})
	defer replacementServer.Stop()

	ownerHost, ownerPort := parseHostPort(ownerAddr)
	replacementHost, replacementPort := parseHostPort(replacementAddr)
	owner := serviceregistry.HostInfo{ID: "coord-a", Host: ownerHost, Port: ownerPort, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{
		owner,
		{ID: "coord-b", Host: replacementHost, Port: replacementPort, Status: serviceregistry.ServiceStatusActive},
	}}, coordinator.DefaultConfig())

	stream, err := client.StreamLogsTo(t.Context(), owner)
	require.NoError(t, err)
	require.NoError(t, stream.Send(&coordinatorv1.LogChunk{Data: []byte("old")}))
	_, err = stream.CloseAndRecv()
	require.Equal(t, codes.Unavailable, status.Code(err))

	stream, err = client.StreamLogsTo(t.Context(), owner)
	require.NoError(t, err)
	require.NoError(t, stream.Send(&coordinatorv1.LogChunk{Data: []byte("replacement")}))
	_, err = stream.CloseAndRecv()
	require.NoError(t, err)
	assert.Equal(t, "replacement", <-received)
}

func TestClientOwnerStreamSkipsUnhealthyOwner(t *testing.T) {
	t.Parallel()

	unhealthy := health.NewServer()
	unhealthy.SetServingStatus("", grpc_health_v1.HealthCheckResponse_NOT_SERVING)
	ownerServer, ownerAddr := startMockServerWithHealth(t, &mockCoordinatorService{}, unhealthy)
	defer ownerServer.Stop()

	received := make(chan string, 1)
	replacementServer, replacementAddr := startMockServer(t, &mockCoordinatorService{
		streamLogsFunc: func(stream coordinatorv1.CoordinatorService_StreamLogsServer) error {
			chunk, err := stream.Recv()
			if err != nil {
				return err
			}
			received <- string(chunk.Data)
			for {
				_, err = stream.Recv()
				if err == io.EOF {
					return stream.SendAndClose(&coordinatorv1.StreamLogsResponse{})
				}
				if err != nil {
					return err
				}
			}
		},
	})
	defer replacementServer.Stop()

	ownerHost, ownerPort := parseHostPort(ownerAddr)
	replacementHost, replacementPort := parseHostPort(replacementAddr)
	owner := serviceregistry.HostInfo{ID: "coord-a", Host: ownerHost, Port: ownerPort, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{
		owner,
		{ID: "coord-b", Host: replacementHost, Port: replacementPort, Status: serviceregistry.ServiceStatusActive},
	}}, coordinator.DefaultConfig())

	stream, err := client.StreamLogsTo(t.Context(), owner)
	require.NoError(t, err)
	require.NoError(t, stream.Send(&coordinatorv1.LogChunk{Data: []byte("replacement")}))
	_, err = stream.CloseAndRecv()
	require.NoError(t, err)
	assert.Equal(t, "replacement", <-received)
}

func TestClientHeartbeatFailsOverAfterHealthCheckStalls(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()
	config.MaxRetries = 0
	config.HeartbeatTimeout = failoverHeartbeatTimeout

	healthServer := &stallFirstHealthCheckServer{}
	var heartbeatCalls atomic.Int32
	mockCoord := &mockCoordinatorService{
		heartbeatFunc: func(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			heartbeatCalls.Add(1)
			return &coordinatorv1.HeartbeatResponse{}, nil
		},
	}
	firstServer, firstAddr := startMockServerWithHealth(t, mockCoord, healthServer)
	defer firstServer.Stop()
	secondServer, secondAddr := startMockServerWithHealth(t, mockCoord, healthServer)
	defer secondServer.Stop()

	firstHost, firstPort := parseHostPort(firstAddr)
	secondHost, secondPort := parseHostPort(secondAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-a", Host: firstHost, Port: firstPort, Status: serviceregistry.ServiceStatusActive},
			{ID: "coord-b", Host: secondHost, Port: secondPort, Status: serviceregistry.ServiceStatusActive},
		},
	}
	client := coordinator.New(monitor, config)
	connectMembers(t, client, monitor.members)

	resp, err := client.Heartbeat(context.Background(), &coordinatorv1.HeartbeatRequest{WorkerId: "test-worker"})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, int32(2), healthServer.calls.Load())
	assert.Equal(t, int32(1), heartbeatCalls.Load())
}

// A stalled health check of one coordinator takes only its share of the
// call's deadline, so the call still reaches the next one.
func TestClientStatusFailsOverAfterHealthCheckStalls(t *testing.T) {
	t.Parallel()

	healthServer := &stallFirstHealthCheckServer{}
	mockCoord := &mockCoordinatorService{
		getRunStatusFunc: func(context.Context, *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
			return &coordinatorv1.GetDAGRunStatusResponse{Found: true}, nil
		},
	}
	firstServer, firstAddr := startMockServerWithHealth(t, mockCoord, healthServer)
	defer firstServer.Stop()
	secondServer, secondAddr := startMockServerWithHealth(t, mockCoord, healthServer)
	defer secondServer.Stop()

	firstHost, firstPort := parseHostPort(firstAddr)
	secondHost, secondPort := parseHostPort(secondAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-a", Host: firstHost, Port: firstPort, Status: serviceregistry.ServiceStatusActive},
			{ID: "coord-b", Host: secondHost, Port: secondPort, Status: serviceregistry.ServiceStatusActive},
		},
	}
	client := coordinator.New(monitor, coordinator.DefaultConfig())
	connectMembers(t, client, monitor.members)

	ctx, cancel := context.WithTimeout(t.Context(), failoverHeartbeatTimeout)
	defer cancel()
	result, err := client.GetDAGRunStatus(ctx, "dag", "run-1", nil)
	require.NoError(t, err)
	assert.True(t, result.Found)
	assert.Equal(t, int32(2), healthServer.calls.Load())
}

func TestClientRPCFailuresPreserveActiveLogStream(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	received := make(chan string, 2)
	mockCoord := &mockCoordinatorService{
		heartbeatFunc: func(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			return nil, status.Error(codes.DeadlineExceeded, "heartbeat deadline exceeded")
		},
		reportStatusFunc: func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
			return nil, status.Error(codes.Unavailable, "report unavailable")
		},
		getWorkersFunc: func(context.Context, *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
			return nil, status.Error(codes.Unavailable, "workers unavailable")
		},
		putStateFunc: func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
			return nil, status.Error(codes.DeadlineExceeded, "state deadline exceeded")
		},
		streamLogsFunc: func(stream coordinatorv1.CoordinatorService_StreamLogsServer) error {
			var chunksReceived uint64
			for {
				chunk, err := stream.Recv()
				if err == io.EOF {
					return stream.SendAndClose(&coordinatorv1.StreamLogsResponse{
						ChunksReceived: chunksReceived,
					})
				}
				if err != nil {
					return err
				}
				chunksReceived++
				received <- string(chunk.Data)
			}
		},
	}
	server, addr := startMockServer(t, mockCoord)
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{ID: "coord-a", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}
	client := coordinator.New(monitor, config)

	stream, err := client.StreamLogsTo(t.Context(), monitor.members[0])
	require.NoError(t, err)

	require.NoError(t, stream.Send(&coordinatorv1.LogChunk{Data: []byte("before")}))
	select {
	case chunk := <-received:
		require.Equal(t, "before", chunk)
	case <-time.After(time.Second):
		t.Fatal("coordinator did not receive the first log chunk")
	}

	_, err = client.Heartbeat(context.Background(), &coordinatorv1.HeartbeatRequest{WorkerId: "test-worker"})
	require.Equal(t, codes.DeadlineExceeded, status.Code(err))

	_, err = client.ReportStatusTo(
		context.Background(),
		monitor.members[0],
		&coordinatorv1.ReportStatusRequest{},
	)
	require.Equal(t, codes.Unavailable, status.Code(err))

	_, err = client.GetWorkers(context.Background())
	require.Error(t, err)

	stateClient, ok := client.(coordinator.StateClient)
	require.True(t, ok)
	_, err = stateClient.PutState(context.Background(), &coordinatorv1.PutStateRequest{})
	require.Equal(t, codes.DeadlineExceeded, status.Code(err))

	require.NoError(t, stream.Send(&coordinatorv1.LogChunk{Data: []byte("after")}))
	select {
	case chunk := <-received:
		require.Equal(t, "after", chunk)
	case <-time.After(time.Second):
		t.Fatal("coordinator did not receive the second log chunk")
	}

	resp, err := stream.CloseAndRecv()
	require.NoError(t, err)
	assert.Equal(t, uint64(2), resp.ChunksReceived)
}

func TestClientHeartbeatUsesConfiguredTimeout(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()
	config.HeartbeatTimeout = 200 * time.Millisecond

	mockCoord := &mockCoordinatorService{
		heartbeatFunc: func(ctx context.Context, _ *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	server, addr := startMockServer(t, mockCoord)
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{ID: "coord-a", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}
	client := coordinator.New(monitor, config)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := client.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{WorkerId: "test-worker"})
		result <- err
	}()

	select {
	case err := <-result:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("Heartbeat did not respect its configured timeout")
	}
}

func TestClientHeartbeatHonorsCallerDeadline(t *testing.T) {
	t.Parallel()

	// The wait below leaves room for a loaded host and still ends long
	// before the heartbeat timeout, so only the caller's deadline can end
	// the call within it. The heartbeat timeout stays under hangGuard, so a
	// call that ignores the caller's deadline still ends.
	config := coordinator.DefaultConfig()
	config.HeartbeatTimeout = 20 * time.Second

	monitor := &mockServiceMonitor{
		getMembers: func(ctx context.Context) ([]serviceregistry.HostInfo, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	client := coordinator.New(monitor, config)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := client.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{WorkerId: "test-worker"})
		result <- err
	}()

	select {
	case err := <-result:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(10 * time.Second):
		t.Fatal("Heartbeat did not respect the caller deadline")
	}
}

func TestClientHeartbeatReturnsDeadlineAfterFailoverExhaustion(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()
	config.HeartbeatTimeout = failoverHeartbeatTimeout

	var heartbeatCalls atomic.Int32
	mockCoord := &mockCoordinatorService{
		heartbeatFunc: func(ctx context.Context, _ *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			heartbeatCalls.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	firstServer, firstAddr := startMockServer(t, mockCoord)
	defer firstServer.Stop()
	secondServer, secondAddr := startMockServer(t, mockCoord)
	defer secondServer.Stop()

	firstHost, firstPort := parseHostPort(firstAddr)
	secondHost, secondPort := parseHostPort(secondAddr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{
			{ID: "coord-a", Host: firstHost, Port: firstPort, Status: serviceregistry.ServiceStatusActive},
			{ID: "coord-b", Host: secondHost, Port: secondPort, Status: serviceregistry.ServiceStatusActive},
		},
	}
	client := coordinator.New(monitor, config)
	connectMembers(t, client, monitor.members)

	_, err := client.Heartbeat(t.Context(), &coordinatorv1.HeartbeatRequest{WorkerId: "test-worker"})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, int32(2), heartbeatCalls.Load())
}

func TestClientHeartbeatReturnsCallerCancellation(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	mockCoord := &mockCoordinatorService{
		heartbeatFunc: func(ctx context.Context, _ *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	server, addr := startMockServer(t, mockCoord)
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{ID: "coord-a", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}
	client := coordinator.New(monitor, coordinator.DefaultConfig())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := client.Heartbeat(ctx, &coordinatorv1.HeartbeatRequest{WorkerId: "test-worker"})
		result <- err
	}()

	select {
	case <-started:
		cancel()
	case <-time.After(2 * time.Second):
		t.Fatal("Heartbeat RPC did not start")
	}

	select {
	case err := <-result:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("Heartbeat did not respect caller cancellation")
	}
}

func TestClientReportStatus(t *testing.T) {
	t.Parallel()

	t.Run("Success", func(t *testing.T) {
		t.Parallel()

		config := coordinator.DefaultConfig()

		var receivedReq *coordinatorv1.ReportStatusRequest
		mockCoord := &mockCoordinatorService{
			reportStatusFunc: func(_ context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
				receivedReq = req
				return &coordinatorv1.ReportStatusResponse{Accepted: true}, nil
			},
		}

		server, addr := startMockServer(t, mockCoord)
		defer server.Stop()

		host, port := parseHostPort(addr)
		monitor := &mockServiceMonitor{
			members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
		}

		client := coordinator.New(monitor, config)

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			DAGRunID:  "test-run-123",
			Status:    1, // Running status
			StartedAt: "2024-01-01T00:00:00Z",
		})
		require.NoError(t, convErr)

		req := &coordinatorv1.ReportStatusRequest{
			WorkerId: "test-worker",
			Status:   protoStatus,
		}

		resp, err := client.ReportStatus(guardedContext(t), req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.True(t, resp.Accepted)

		require.NotNil(t, receivedReq)
		assert.Equal(t, "test-worker", receivedReq.WorkerId)
		require.NotNil(t, receivedReq.Status)
		// Verify via JSON conversion
		s, convErr := convert.ProtoToDAGRunStatus(receivedReq.Status)
		require.NoError(t, convErr)
		require.NotNil(t, s)
		assert.Equal(t, "test-run-123", s.DAGRunID)
	})

	t.Run("NotAccepted", func(t *testing.T) {
		t.Parallel()

		config := coordinator.DefaultConfig()

		mockCoord := &mockCoordinatorService{
			reportStatusFunc: func(_ context.Context, _ *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
				return &coordinatorv1.ReportStatusResponse{Accepted: false}, nil
			},
		}

		server, addr := startMockServer(t, mockCoord)
		defer server.Stop()

		host, port := parseHostPort(addr)
		monitor := &mockServiceMonitor{
			members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
		}

		client := coordinator.New(monitor, config)

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			DAGRunID: "test-run-456",
			Status:   2, // Success status
		})
		require.NoError(t, convErr)

		req := &coordinatorv1.ReportStatusRequest{
			WorkerId: "test-worker",
			Status:   protoStatus,
		}

		resp, err := client.ReportStatus(guardedContext(t), req)
		require.NoError(t, err)
		require.NotNil(t, resp)
		assert.False(t, resp.Accepted)
	})

	t.Run("Error", func(t *testing.T) {
		t.Parallel()

		config := coordinator.DefaultConfig()
		config.MaxRetries = 0

		mockCoord := &mockCoordinatorService{
			reportStatusFunc: func(_ context.Context, _ *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
				return nil, status.Error(codes.Internal, "internal error")
			},
		}

		server, addr := startMockServer(t, mockCoord)
		defer server.Stop()

		host, port := parseHostPort(addr)
		monitor := &mockServiceMonitor{
			members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
		}

		client := coordinator.New(monitor, config)

		protoStatus, convErr := convert.DAGRunStatusToProto(&ir.DAGRunStatus{
			DAGRunID: "test-run-789",
			Status:   3, // Failed status
		})
		require.NoError(t, convErr)

		req := &coordinatorv1.ReportStatusRequest{
			WorkerId: "test-worker",
			Status:   protoStatus,
		}

		resp, err := client.ReportStatus(guardedContext(t), req)
		require.Equal(t, codes.Internal, status.Code(err))
		require.ErrorContains(t, err, "internal error")
		assert.Nil(t, resp)
	})
}

func TestClientGetDAGRunStatusReturnsResponseError(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()
	config.MaxRetries = 0

	mockCoord := &mockCoordinatorService{
		getRunStatusFunc: func(_ context.Context, req *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
			assert.Equal(t, "test-dag", req.DagName)
			assert.Equal(t, "run-123", req.DagRunId)
			return &coordinatorv1.GetDAGRunStatusResponse{Error: "failed to read status: storage unavailable"}, nil
		},
	}

	server, addr := startMockServer(t, mockCoord)
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}
	client := coordinator.New(monitor, config)

	_, err := client.GetDAGRunStatus(guardedContext(t), "test-dag", "run-123", nil)
	require.ErrorContains(t, err, "failed to read status: storage unavailable")
	assert.NotErrorIs(t, err, dispatch.ErrCoordinatorUnavailable)
}

// An error a coordinator answers with, other than Unavailable, is not an
// unavailable coordinator, and it stands when another coordinator, tried
// before or after it, does not answer. Members are tried in random order, so
// the lookup repeats until both orders are almost surely covered.
func TestClientGetDAGRunStatusKeepsAnsweredError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		answer func() (*coordinatorv1.GetDAGRunStatusResponse, error)
	}{
		{
			name: "response error",
			answer: func() (*coordinatorv1.GetDAGRunStatusResponse, error) {
				return &coordinatorv1.GetDAGRunStatusResponse{Error: "failed to read status"}, nil
			},
		},
		{
			name: "internal error",
			answer: func() (*coordinatorv1.GetDAGRunStatusResponse, error) {
				return nil, status.Error(codes.Internal, "failed to read status: disk error")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mockCoord := &mockCoordinatorService{
				getRunStatusFunc: func(context.Context, *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
					return tt.answer()
				},
			}
			server, addr := startMockServer(t, mockCoord)
			t.Cleanup(server.Stop)
			host, port := parseHostPort(addr)
			monitor := &mockServiceMonitor{members: []serviceregistry.HostInfo{
				{ID: "answering", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive},
				{ID: "refusing", Host: "127.0.0.1", Port: 1, Status: serviceregistry.ServiceStatusActive},
			}}
			client := coordinator.New(monitor, coordinator.DefaultConfig())

			for range 16 {
				_, err := client.GetDAGRunStatus(guardedContext(t), "test-dag", "run-123", nil)
				require.ErrorContains(t, err, "failed to read status")
				require.NotErrorIs(t, err, dispatch.ErrCoordinatorUnavailable)
			}
		})
	}
}

// A lookup that no coordinator can serve now reports the coordinator
// unavailable, so a caller can tell an unknown status from one the
// coordinator refused. A restarted coordinator answers Unavailable for a
// namespace until the namespace's stores open. A caller's deadline that passes
// before any coordinator answers also reports it unavailable, whether it
// ends a call or stops the client from trying the next coordinator.
func TestClientGetDAGRunStatusReportsUnavailableCoordinator(t *testing.T) {
	t.Parallel()

	notServing := health.NewServer()
	notServing.SetServingStatus("", grpc_health_v1.HealthCheckResponse_NOT_SERVING)
	server, addr := startMockServerWithHealth(t, &mockCoordinatorService{}, notServing)
	t.Cleanup(server.Stop)
	host, port := parseHostPort(addr)

	storesNotOpen := &mockCoordinatorService{
		getRunStatusFunc: func(context.Context, *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
			return nil, status.Error(codes.Unavailable, "namespace p1 is not registered, or its stores are not open yet")
		},
	}
	opening, openingAddr := startMockServer(t, storesNotOpen)
	t.Cleanup(opening.Stop)
	openingHost, openingPort := parseHostPort(openingAddr)

	neverAnswers := &mockCoordinatorService{
		getRunStatusFunc: func(ctx context.Context, _ *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	var stalledMembers []serviceregistry.HostInfo
	for _, id := range []string{"a", "b"} {
		stalled, stalledAddr := startMockServer(t, neverAnswers)
		t.Cleanup(stalled.Stop)
		stalledHost, stalledPort := parseHostPort(stalledAddr)
		stalledMembers = append(stalledMembers, serviceregistry.HostInfo{ID: id, Host: stalledHost, Port: stalledPort, Status: serviceregistry.ServiceStatusActive})
	}

	tests := []struct {
		name    string
		members []serviceregistry.HostInfo
		scope   dispatch.NamespaceScope
		// deadline, when set, bounds the lookup.
		deadline time.Duration
	}{
		{
			name:    "refused connection",
			members: []serviceregistry.HostInfo{{Host: "127.0.0.1", Port: 1, Status: serviceregistry.ServiceStatusActive}},
		},
		{
			name:    "not serving",
			members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
		},
		{
			name:    "namespace stores not open",
			members: []serviceregistry.HostInfo{{Host: openingHost, Port: openingPort, Status: serviceregistry.ServiceStatusActive}},
			scope:   dispatch.NamespaceScope{ID: "p1"},
		},
		{
			name: "no coordinator registered",
		},
		{
			name:     "deadline before any answer",
			members:  stalledMembers,
			deadline: 100 * time.Millisecond,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := coordinator.InNamespace(coordinator.New(&mockServiceMonitor{members: tt.members}, coordinator.DefaultConfig()), tt.scope)
			ctx := guardedContext(t)
			callCtx := ctx
			if tt.deadline > 0 {
				var cancel context.CancelFunc
				callCtx, cancel = context.WithTimeout(ctx, tt.deadline)
				defer cancel()
			}
			_, err := client.GetDAGRunStatus(callCtx, "test-dag", "run-123", nil)
			// The guard's deadline would also read as unavailable.
			require.NoError(t, ctx.Err(), "the lookup must end before the hang guard")
			require.ErrorIs(t, err, dispatch.ErrCoordinatorUnavailable)
		})
	}
}

func TestClientMetrics(t *testing.T) {
	t.Parallel()

	// Test metrics tracking during failures. The retry budget ends the
	// failing call long before the hang guard.
	config := coordinator.DefaultConfig()
	config.RetryInterval = time.Millisecond

	// Create a failing coordinator
	mockCoord := &mockCoordinatorService{
		dispatchFunc: func(_ context.Context, _ *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
			return nil, status.Error(codes.Unavailable, "service unavailable")
		},
	}

	server, addr := startMockServer(t, mockCoord)
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}

	client := coordinator.New(monitor, config)

	// Initial state
	metrics := client.Metrics()
	assert.True(t, metrics.IsConnected)
	assert.Equal(t, 0, metrics.ConsecutiveFails)

	task := &dispatch.DispatchTask{DAGRunID: "test"}

	// Attempt dispatch - should fail
	err := client.Dispatch(guardedContext(t), dispatch.DispatchRequest{Task: task})
	require.Error(t, err)

	// Check failure metrics
	metrics = client.Metrics()
	assert.False(t, metrics.IsConnected)
	assert.Greater(t, metrics.ConsecutiveFails, 0)
	assert.Greater(t, metrics.FailCount, 0)
}

// A poll that its caller cancels, as a worker renews its polls, counts as no
// failure of the coordinator, both while it waits for a task and while the
// health check before it runs.
func TestClientCanceledPoll(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// serve starts a coordinator that closes waiting once the call it
		// stalls waits for the cancel.
		serve func(t *testing.T, waiting chan<- struct{}) (*grpc.Server, string)
	}{
		{
			name: "WaitingForTask",
			serve: func(t *testing.T, waiting chan<- struct{}) (*grpc.Server, string) {
				return startMockServer(t, &mockCoordinatorService{
					pollFunc: func(ctx context.Context, _ *coordinatorv1.PollRequest) (*coordinatorv1.PollResponse, error) {
						close(waiting)
						<-ctx.Done()
						return nil, ctx.Err()
					},
				})
			},
		},
		{
			name: "CheckingHealth",
			serve: func(t *testing.T, waiting chan<- struct{}) (*grpc.Server, string) {
				return startMockServerWithHealth(t, &mockCoordinatorService{}, &stallFirstHealthCheckServer{stalled: waiting})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			waiting := make(chan struct{})
			server, addr := tt.serve(t, waiting)
			defer server.Stop()
			host, port := parseHostPort(addr)
			monitor := &mockServiceMonitor{
				members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
			}
			client := coordinator.New(monitor, coordinator.DefaultConfig())

			ctx, cancel := context.WithCancel(guardedContext(t))
			go func() {
				<-waiting
				cancel()
			}()
			_, err := client.Poll(ctx, backoff.NewConstantBackoffPolicy(time.Millisecond), &coordinatorv1.PollRequest{WorkerId: "worker-1", PollerId: "poller-1"})
			require.ErrorIs(t, err, context.Canceled)

			metrics := client.Metrics()
			assert.True(t, metrics.IsConnected)
			assert.Zero(t, metrics.FailCount)
		})
	}
}

func TestClientCleanup(t *testing.T) {
	t.Parallel()

	config := coordinator.DefaultConfig()

	mockCoord := &mockCoordinatorService{
		dispatchFunc: func(_ context.Context, _ *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
			return &coordinatorv1.DispatchResponse{}, nil
		},
	}

	connEnds := &connEndCounter{}
	server, addr := startMockServer(t, mockCoord, grpc.StatsHandler(connEnds))
	defer server.Stop()

	host, port := parseHostPort(addr)
	monitor := &mockServiceMonitor{
		members: []serviceregistry.HostInfo{{Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}},
	}

	client := coordinator.New(monitor, config)

	// Make a call to establish connection
	task := &dispatch.DispatchTask{DAGRunID: "test"}

	err := client.Dispatch(guardedContext(t), dispatch.DispatchRequest{Task: task})
	require.NoError(t, err)

	// Cleanup should close all connections
	requireCleanup(t, client)
	require.Eventually(t, func() bool { return connEnds.count.Load() == 1 }, hangGuard, 10*time.Millisecond,
		"server did not see the first connection close")

	// Future calls should still work (will create new connections)
	err = client.Dispatch(guardedContext(t), dispatch.DispatchRequest{Task: task})
	require.NoError(t, err)
}

func TestClientDispatch_NoCoordinators(t *testing.T) {
	t.Parallel()

	// The retry budget ends the call long before the hang guard, so the
	// error is the discovery failure.
	config := coordinator.DefaultConfig()
	config.RetryInterval = time.Millisecond
	monitor := &mockServiceMonitor{}
	client := coordinator.New(monitor, config)

	task := &dispatch.DispatchTask{
		DAGRunID: "test-dag-run",
		Target:   "test.yaml",
	}

	// Should fail gracefully with no coordinators
	monitor.members = []serviceregistry.HostInfo{}

	err := client.Dispatch(guardedContext(t), dispatch.DispatchRequest{Task: task})
	require.ErrorContains(t, err, "no coordinators available")
}

// Mock implementations

var _ serviceregistry.ServiceRegistry = (*mockServiceMonitor)(nil)

type mockServiceMonitor struct {
	members    []serviceregistry.HostInfo
	err        error
	onMembers  func()
	getMembers func(context.Context) ([]serviceregistry.HostInfo, error)
}

func (m *mockServiceMonitor) Register(_ context.Context, _ serviceregistry.ServiceName, _ serviceregistry.HostInfo) error {
	return nil
}

func (m *mockServiceMonitor) GetServiceMembers(ctx context.Context, _ serviceregistry.ServiceName) ([]serviceregistry.HostInfo, error) {
	if m.onMembers != nil {
		m.onMembers()
	}
	if m.getMembers != nil {
		return m.getMembers(ctx)
	}
	if m.err != nil {
		return nil, m.err
	}
	return m.members, nil
}

func (m *mockServiceMonitor) Unregister(_ context.Context) {
	// No-op
}

func (m *mockServiceMonitor) UpdateStatus(_ context.Context, _ serviceregistry.ServiceName, _ serviceregistry.ServiceStatus) error {
	return nil
}

var _ coordinatorv1.CoordinatorServiceServer = (*mockCoordinatorService)(nil)

type mockCoordinatorService struct {
	coordinatorv1.UnimplementedCoordinatorServiceServer

	dispatchFunc           func(context.Context, *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error)
	pollFunc               func(context.Context, *coordinatorv1.PollRequest) (*coordinatorv1.PollResponse, error)
	ackTaskClaimFunc       func(context.Context, *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error)
	getWorkersFunc         func(context.Context, *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error)
	heartbeatFunc          func(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error)
	reportStatusFunc       func(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error)
	getRunStatusFunc       func(context.Context, *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error)
	streamLogsFunc         func(coordinatorv1.CoordinatorService_StreamLogsServer) error
	getStateFunc           func(context.Context, *coordinatorv1.GetStateRequest) (*coordinatorv1.GetStateResponse, error)
	putStateFunc           func(context.Context, *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error)
	deleteStateFunc        func(context.Context, *coordinatorv1.DeleteStateRequest) (*coordinatorv1.DeleteStateResponse, error)
	listStateFunc          func(context.Context, *coordinatorv1.ListStateRequest) (*coordinatorv1.ListStateResponse, error)
	hasWorkspaceBundleFunc func(context.Context, *coordinatorv1.HasWorkspaceBundleRequest) (*coordinatorv1.HasWorkspaceBundleResponse, error)
	putWorkspaceBundleFunc func(coordinatorv1.CoordinatorService_PutWorkspaceBundleServer) error
}

// stallFirstHealthCheckServer answers its first health check only when that
// check ends, and the others at once. It closes stalled, when set, as the
// first check starts to wait.
type stallFirstHealthCheckServer struct {
	grpc_health_v1.UnimplementedHealthServer
	calls   atomic.Int32
	stalled chan<- struct{}
}

func (s *stallFirstHealthCheckServer) Check(ctx context.Context, _ *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	if s.calls.Add(1) == 1 {
		if s.stalled != nil {
			close(s.stalled)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}, nil
}

// connEndCounter counts the connections a mock server sees close.
type connEndCounter struct {
	count atomic.Int32
}

func (*connEndCounter) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}

func (*connEndCounter) HandleRPC(context.Context, stats.RPCStats) {}

func (*connEndCounter) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}

func (c *connEndCounter) HandleConn(_ context.Context, s stats.ConnStats) {
	if _, ok := s.(*stats.ConnEnd); ok {
		c.count.Add(1)
	}
}

func (m *mockCoordinatorService) Dispatch(ctx context.Context, req *coordinatorv1.DispatchRequest) (*coordinatorv1.DispatchResponse, error) {
	if m.dispatchFunc != nil {
		return m.dispatchFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) Poll(ctx context.Context, req *coordinatorv1.PollRequest) (*coordinatorv1.PollResponse, error) {
	if m.pollFunc != nil {
		return m.pollFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) AckTaskClaim(ctx context.Context, req *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error) {
	if m.ackTaskClaimFunc != nil {
		return m.ackTaskClaimFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) GetWorkers(ctx context.Context, req *coordinatorv1.GetWorkersRequest) (*coordinatorv1.GetWorkersResponse, error) {
	if m.getWorkersFunc != nil {
		return m.getWorkersFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) Heartbeat(ctx context.Context, req *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
	if m.heartbeatFunc != nil {
		return m.heartbeatFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) ReportStatus(ctx context.Context, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	if m.reportStatusFunc != nil {
		return m.reportStatusFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) GetDAGRunStatus(ctx context.Context, req *coordinatorv1.GetDAGRunStatusRequest) (*coordinatorv1.GetDAGRunStatusResponse, error) {
	if m.getRunStatusFunc != nil {
		return m.getRunStatusFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) StreamLogs(stream coordinatorv1.CoordinatorService_StreamLogsServer) error {
	if m.streamLogsFunc != nil {
		return m.streamLogsFunc(stream)
	}
	return m.UnimplementedCoordinatorServiceServer.StreamLogs(stream)
}

func (m *mockCoordinatorService) GetState(ctx context.Context, req *coordinatorv1.GetStateRequest) (*coordinatorv1.GetStateResponse, error) {
	if m.getStateFunc != nil {
		return m.getStateFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) PutState(ctx context.Context, req *coordinatorv1.PutStateRequest) (*coordinatorv1.PutStateResponse, error) {
	if m.putStateFunc != nil {
		return m.putStateFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) DeleteState(ctx context.Context, req *coordinatorv1.DeleteStateRequest) (*coordinatorv1.DeleteStateResponse, error) {
	if m.deleteStateFunc != nil {
		return m.deleteStateFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) ListState(ctx context.Context, req *coordinatorv1.ListStateRequest) (*coordinatorv1.ListStateResponse, error) {
	if m.listStateFunc != nil {
		return m.listStateFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) HasWorkspaceBundle(ctx context.Context, req *coordinatorv1.HasWorkspaceBundleRequest) (*coordinatorv1.HasWorkspaceBundleResponse, error) {
	if m.hasWorkspaceBundleFunc != nil {
		return m.hasWorkspaceBundleFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockCoordinatorService) PutWorkspaceBundle(stream coordinatorv1.CoordinatorService_PutWorkspaceBundleServer) error {
	if m.putWorkspaceBundleFunc != nil {
		return m.putWorkspaceBundleFunc(stream)
	}
	return status.Error(codes.Unimplemented, "not implemented")
}

// Helper to start a mock gRPC server
func startMockServer(t *testing.T, service coordinatorv1.CoordinatorServiceServer, opts ...grpc.ServerOption) (*grpc.Server, string) {
	t.Helper()
	healthServer := health.NewServer()
	healthServer.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	return startMockServerWithHealth(t, service, healthServer, opts...)
}

func startMockServerWithHealth(t *testing.T, service coordinatorv1.CoordinatorServiceServer, healthServer grpc_health_v1.HealthServer, opts ...grpc.ServerOption) (*grpc.Server, string) {
	t.Helper()
	server := grpc.NewServer(opts...)
	coordinatorv1.RegisterCoordinatorServiceServer(server, service)

	grpc_health_v1.RegisterHealthServer(server, healthServer)

	// Start server on random port
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	go func() {
		_ = server.Serve(listener)
	}()

	return server, listener.Addr().String()
}

func startMockTLSServer(t *testing.T, service coordinatorv1.CoordinatorServiceServer) (*grpc.Server, string) {
	t.Helper()

	creds, err := credentials.NewServerTLSFromFile(
		test.TestdataPath(t, "certs/cert.pem"),
		test.TestdataPath(t, "certs/key.pem"),
	)
	require.NoError(t, err)

	healthServer := health.NewServer()
	healthServer.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	return startMockServerWithHealth(t, service, healthServer, grpc.Creds(creds))
}
