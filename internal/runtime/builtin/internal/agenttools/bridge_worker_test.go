// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools_test

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/test"
)

// On a worker, the child run of a call pushes its status to the coordinator
// and keeps none in the local store. The bridge records the child run that
// the coordinator holds, and none when the coordinator never got its status.
func TestBridgeRecordsChildRunsOnWorker(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	callTool := func(coord *workerCoordinator) (*agenttools.Bridge, ir.DAGRunRef) {
		runner, err := coordinator.NewSubWorkflowRunnerFactory(coordinator.SubWorkflowRunnerConfig{
			Dispatcher:    coord,
			DAGRunMgr:     th.DAGRunMgr,
			DAGRepository: th.DAGRepository,
			StatusPusher:  coord,
			WorkerID:      "worker-1",
		})(th.Context)
		require.NoError(t, err)

		dir := t.TempDir()
		tool := &ir.DAG{
			Name:       "lookup",
			YamlData:   []byte("name: lookup\nsteps:\n  - run: echo found\n"),
			SourceFile: filepath.Join(dir, "lookup.yaml"),
		}
		root := ir.NewDAGRunRef("parent", uuid.Must(uuid.NewV7()).String())
		ctx := executor.WithSubWorkflowRunner(th.Context, runner)
		ctx = runctx.NewContext(ctx, &ir.DAG{Name: "parent", LocalDAGs: map[string]*ir.DAG{"lookup": tool}}, root.ID, dir,
			runctx.WithRootDAGRun(root), runctx.WithWorkDir(dir))
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "ask"}))
		step, err := untrusted.Begin(ctx, untrusted.Request{StepName: "ask", Config: config.SandboxConfig{Mode: config.SandboxModeOff}, Log: io.Discard})
		require.NoError(t, err)
		ctx = untrusted.WithStep(ctx, step)

		registry, err := agenttools.BuildAgentToolRegistry(ctx, []ir.ToolEntry{{Kind: ir.ToolEntryDAG, Name: "lookup", DAG: "lookup"}})
		require.NoError(t, err)
		bridge, err := agenttools.StartBridge(ctx, agenttools.BridgeOptions{Registry: registry, DAGRunID: root.ID, Step: "ask"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = bridge.Close() })

		callCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "cli", Version: "v0"}, nil).Connect(callCtx,
			&mcpsdk.StreamableClientTransport{
				Endpoint:             bridge.URL(),
				HTTPClient:           &http.Client{Transport: bearer{token: bridge.Secret()}},
				DisableStandaloneSSE: true,
				MaxRetries:           -1,
			}, nil)
		require.NoError(t, err)
		defer func() { _ = session.Close() }()
		result, err := session.CallTool(callCtx, &mcpsdk.CallToolParams{Name: "lookup"})
		require.NoError(t, err)
		require.False(t, result.IsError)
		return bridge, root
	}

	coord := &workerCoordinator{}
	bridge, root := callTool(coord)
	runs := bridge.SubRuns()
	require.Len(t, runs, 1)
	assert.Equal(t, "lookup", runs[0].DAGName)
	_, pushed := coord.status(root, runs[0].DAGRunID)
	assert.True(t, pushed, "the record names the child run that the coordinator holds")
	_, err := th.DAGRunMgr.FindSubDAGRunStatus(th.Context, root, runs[0].DAGRunID)
	assert.Error(t, err, "the worker keeps no local status of the child run")

	bridge, _ = callTool(&workerCoordinator{lost: true})
	assert.Empty(t, bridge.SubRuns(), "the coordinator holds no status of the child run")
}

// bearer adds the header Authorization to each request.
type bearer struct{ token string }

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// workerCoordinator stands in for the coordinator of a worker: it keeps the
// statuses that child runs push, below their root run, and answers the
// status lookup from them. With lost, it keeps none.
type workerCoordinator struct {
	lost bool

	mu       sync.Mutex
	statuses map[string]ir.DAGRunStatus
}

func (c *workerCoordinator) Push(_ context.Context, status ir.DAGRunStatus) error {
	if c.lost {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.statuses == nil {
		c.statuses = make(map[string]ir.DAGRunStatus)
	}
	c.statuses[status.Root.ID+"/"+status.DAGRunID] = status
	return nil
}

func (c *workerCoordinator) GetDAGRunStatus(
	_ context.Context,
	_ string,
	dagRunID string,
	rootRef *ir.DAGRunRef,
) (*dispatch.DAGRunStatusResult, error) {
	if rootRef == nil {
		return &dispatch.DAGRunStatusResult{}, nil
	}
	status, ok := c.status(*rootRef, dagRunID)
	if !ok {
		return &dispatch.DAGRunStatusResult{}, nil
	}
	return &dispatch.DAGRunStatusResult{Found: true, Status: &status}, nil
}

func (c *workerCoordinator) status(root ir.DAGRunRef, dagRunID string) (ir.DAGRunStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	status, ok := c.statuses[root.ID+"/"+dagRunID]
	return status, ok
}

func (*workerCoordinator) Dispatch(context.Context, dispatch.DispatchRequest) error { return nil }

func (*workerCoordinator) Cleanup(context.Context) error { return nil }

func (*workerCoordinator) RequestCancel(context.Context, string, string, *ir.DAGRunRef) error {
	return nil
}
