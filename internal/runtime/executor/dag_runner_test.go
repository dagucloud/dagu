// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate/memstore"
	"github.com/dagucloud/dagu/v3/internal/runtime/workspacebundle"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestNewSubDAGExecutor_LocalDAG(t *testing.T) {
	t.Parallel()

	// Create a context with environment
	ctx := context.Background()

	// Create a parent DAG with local DAGs
	parentDAG := &ir.DAG{
		Name: "parent",
		LocalDAGs: map[string]*ir.DAG{
			"local-child": {
				Name: "local-child",
				Steps: []ir.Step{
					{Name: "step1", Commands: []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}}},
				},
				YamlData: []byte("name: local-child\nsteps:\n  - name: step1\n    command: echo hello"),
			},
		},
	}

	// Set up the DAG context
	mockLoader := new(mockDAGLoader)
	dagCtx := runctx.Context{
		DAG:        parentDAG,
		DAGLoader:  mockLoader,
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)
	seed := WorkspaceSeed{
		Descriptor: workspacebundle.Descriptor{Digest: "abc", DAGPath: "dag.yaml"},
		Archive:    []byte("archive"),
	}
	ctx = WithWorkspaceSeed(ctx, seed)

	// Test creating executor for local DAG
	executor, err := NewSubDAGExecutor(ctx, "local-child")
	require.NoError(t, err)
	require.NotNil(t, executor)

	// Verify it has yaml data (indicating it's local)
	assert.Equal(t, "local-child", executor.DAG.Name)
	assert.NotEmpty(t, executor.tempFile)
	assert.Contains(t, executor.tempFile, "local-child")
	assert.Contains(t, executor.tempFile, ".yaml")
	require.NotNil(t, executor.workspaceSeed)
	assert.Equal(t, seed.Descriptor, executor.workspaceSeed.Descriptor)
	assert.Equal(t, seed.Archive, executor.workspaceSeed.Archive)

	// Verify the temp file was created
	assert.FileExists(t, executor.tempFile)

	// Read and verify the content
	content, err := os.ReadFile(executor.tempFile)
	require.NoError(t, err)
	assert.Equal(t, parentDAG.LocalDAGs["local-child"].YamlData, content)

	// Cleanup
	err = executor.Cleanup(ctx)
	assert.NoError(t, err)
	assert.NoFileExists(t, executor.tempFile)
}

// A parent that runs from a copy of its file keeps the file as its source, but
// its local DAGs were loaded from the copy. The child came from the file too.
func TestNewSubDAGExecutor_LocalDAGSource(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct{ parent, want string }{
		"File":   {"/dags/etl/daily.yaml", "/dags/etl/daily.yaml"},
		"Inline": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := runctx.WithContext(t.Context(), runctx.Context{DAG: &ir.DAG{
				Name:       "daily",
				SourceFile: tt.parent,
				LocalDAGs: map[string]*ir.DAG{
					"child": {Name: "child", SourceFile: "/tmp/copy/daily.yaml", YamlData: []byte("name: child\nsteps:\n  - run: ls")},
				},
			}})
			executor, err := NewSubDAGExecutor(ctx, "child")
			require.NoError(t, err)
			t.Cleanup(func() { _ = executor.Cleanup(ctx) })
			assert.Equal(t, tt.want, executor.DAG.SourceFile)
		})
	}
}

func TestNewSubDAGExecutor_RegularDAG(t *testing.T) {
	t.Parallel()

	// Create a context with environment
	ctx := context.Background()

	// Create a parent DAG without local DAGs
	parentDAG := &ir.DAG{
		Name: "parent",
	}

	// Set up the DAG context
	mockLoader := new(mockDAGLoader)
	dagCtx := runctx.Context{
		DAG:        parentDAG,
		DAGLoader:  mockLoader,
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	expectedDAG := &ir.DAG{
		Name:     "regular-child",
		Location: "/path/to/regular-child.yaml",
	}
	mockLoader.On("GetDAG", ctx, "regular-child").Return(expectedDAG, nil)

	// Test creating executor for regular DAG
	executor, err := NewSubDAGExecutor(ctx, "regular-child")
	require.NoError(t, err)
	require.NotNil(t, executor)

	// Verify it doesn't have yaml data (not local)
	assert.Equal(t, "regular-child", executor.DAG.Name)
	assert.Empty(t, executor.tempFile)

	// Cleanup should do nothing for regular DAGs
	err = executor.Cleanup(ctx)
	assert.NoError(t, err)

	mockLoader.AssertExpectations(t)
}

func TestNewSubDAGExecutor_NotFound(t *testing.T) {
	t.Parallel()

	// Create a context with environment
	ctx := context.Background()

	// Create a parent DAG without the requested local DAG
	parentDAG := &ir.DAG{
		Name: "parent",
		LocalDAGs: map[string]*ir.DAG{
			"other-child": {Name: "other-child"},
		},
	}

	// Set up the DAG context
	mockLoader := new(mockDAGLoader)
	dagCtx := runctx.Context{
		DAG:        parentDAG,
		DAGLoader:  mockLoader,
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	mockLoader.On("GetDAG", ctx, "non-existent").Return(nil, assert.AnError)

	// Test creating executor for non-existent DAG
	executor, err := NewSubDAGExecutor(ctx, "non-existent")
	assert.Error(t, err)
	assert.Nil(t, executor)
	assert.Contains(t, err.Error(), "failed to find DAG")

	mockLoader.AssertExpectations(t)
}

func TestNewSubDAGExecutor_MissingDAGLoader(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	parentDAG := &ir.DAG{Name: "parent"}

	dagCtx := runctx.Context{
		DAG:        parentDAG,
		DAGLoader:  nil,
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	executor, err := NewSubDAGExecutor(ctx, "child-dag")
	require.Error(t, err)
	require.Nil(t, executor)
	assert.ErrorIs(t, err, persis.ErrDAGNotFound)
	assert.Contains(t, err.Error(), "worker_selector: local")
}

// TestNewSubDAGExecutor_NilDAGReturn verifies that NewSubDAGExecutor
// returns a structured error wrapping persis.ErrDAGNotFound when the DAG
// store's GetDAG call resolves to a nil DAG without an explicit error,
// instead of passing nil down to newSubDAGExecutor and panicking.
func TestNewSubDAGExecutor_NilDAGReturn(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	parentDAG := &ir.DAG{Name: "parent"}

	mockLoader := new(mockDAGLoader)
	dagCtx := runctx.Context{
		DAG:        parentDAG,
		DAGLoader:  mockLoader,
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	// Mock returns nil DAG with nil error
	mockLoader.On("GetDAG", ctx, "child-dag").Return(nil, nil)

	executor, err := NewSubDAGExecutor(ctx, "child-dag")
	require.Error(t, err)
	require.Nil(t, executor)
	assert.ErrorIs(t, err, persis.ErrDAGNotFound)
	assert.Contains(t, err.Error(), "worker_selector: local")

	mockLoader.AssertExpectations(t)
}

func TestExecute_NoRunID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Set up the DAG context
	mockLoader := new(mockDAGLoader)
	dagCtx := runctx.Context{
		DAG:        &ir.DAG{Name: "parent"},
		DAGLoader:  mockLoader,
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	executor := &SubDAGExecutor{
		DAG:    &ir.DAG{Name: "test-child"},
		killed: make(chan struct{}),
	}

	// Build command without RunID
	runParams := RunParams{
		RunID: "", // Empty RunID
	}

	result, err := executor.Execute(ctx, runParams, "/work/dir")
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "DAG run ID is not set")
}

func TestExecute_NoRootDAGRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Set up the DAG context without RootDAGRun
	mockLoader := new(mockDAGLoader)
	dagCtx := runctx.Context{
		DAG:       &ir.DAG{Name: "parent"},
		DAGLoader: mockLoader,
		// RootDAGRun is zero value
		DAGRunID: "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	executor := &SubDAGExecutor{
		DAG: &ir.DAG{Name: "test-child"},
	}

	runParams := RunParams{RunID: "child-789"}

	result, err := executor.Execute(ctx, runParams, "/work/dir")
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "root DAG run ID is not set")
}

func TestExecute_UsesInjectedSubWorkflowRunner(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagCtx := runctx.Context{
		DAG:        &ir.DAG{Name: "parent"},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	runner := &mockSubWorkflowRunner{
		shouldRun: true,
		runResult: &ir.RunStatus{
			Name:     "test-child",
			DAGRunID: "child-789",
			Status:   ir.Succeeded,
		},
	}
	executor := &SubDAGExecutor{
		DAG: &ir.DAG{
			Name:           "test-child",
			YamlData:       []byte("name: test-child"),
			WorkerSelector: map[string]string{"role": "worker"},
		},
		subWorkflowRunner: runner,
		externalStepRetry: true,
		activeRuns:        make(map[string]context.CancelFunc),
		dagCtx:            dagCtx,
		killed:            make(chan struct{}),
	}

	result, err := executor.Execute(ctx, RunParams{RunID: "child-789", Params: "ITEM=1"}, "/work/dir")
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, runner.runRequests, 1)
	req := runner.runRequests[0]
	assert.Equal(t, "child-789", req.RunID)
	assert.Equal(t, "ITEM=1", req.Params)
	assert.Equal(t, "/work/dir", req.WorkDir)
	assert.Equal(t, ir.NewDAGRunRef("parent", "root-123"), req.RootDAGRun)
	assert.Equal(t, ir.NewDAGRunRef("parent", "parent-456"), req.ParentDAGRun)
	assert.Equal(t, map[string]string{"role": "worker"}, req.WorkerSelector)
	assert.True(t, req.ExternalStepRetry)
	assert.NotContains(t, executor.activeRuns, "child-789")
}

func TestRetry_Distributed(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagCtx := runctx.Context{
		DAG:        &ir.DAG{Name: "parent"},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	runner := &mockSubWorkflowRunner{
		shouldRun: true,
		retryResult: &ir.RunStatus{
			Name:     "test-child",
			DAGRunID: "child-789",
			Status:   ir.Succeeded,
		},
	}
	executor := &SubDAGExecutor{
		DAG: &ir.DAG{
			Name:           "test-child",
			YamlData:       []byte("name: test-child"),
			WorkerSelector: map[string]string{"role": "worker"},
		},
		subWorkflowRunner: runner,
		externalStepRetry: true,
		activeRuns:        make(map[string]context.CancelFunc),
		dagCtx:            dagCtx,
		killed:            make(chan struct{}),
	}

	result, err := executor.Retry(ctx, RunParams{RunID: "child-789"}, "flaky", "", dagrun.RetryPath{})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, ir.Succeeded, result.Status)

	require.Len(t, runner.retryRequests, 1)
	req := runner.retryRequests[0]
	assert.Equal(t, "flaky", req.StepName)
	assert.Equal(t, "child-789", req.RunID)
	assert.True(t, req.ExternalStepRetry)
	assert.NotContains(t, executor.activeRuns, "child-789")

	require.NoError(t, executor.Kill(os.Interrupt))
	assert.Equal(t, 0, runner.cancelCalled)
}

// A step that calls a disabled DAG fails, whether it starts or retries the
// child, and the child gets no run. Reusing a result the child gave before
// starts none, so it is not refused.
func TestSubDAGExecutor_DisabledChild(t *testing.T) {
	t.Parallel()

	dagCtx := runctx.Context{
		DAG:        &ir.DAG{Name: "parent"},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx := runctx.WithContext(context.Background(), dagCtx)
	runner := &mockSubWorkflowRunner{shouldRun: true, runResult: &ir.RunStatus{Status: ir.Succeeded}}
	executor := &SubDAGExecutor{
		DAG:               &ir.DAG{Name: "child", Disabled: true},
		subWorkflowRunner: runner,
		activeRuns:        make(map[string]context.CancelFunc),
		dagCtx:            dagCtx,
		killed:            make(chan struct{}),
	}

	_, err := executor.Execute(ctx, RunParams{RunID: "child-1"}, "")
	require.ErrorIs(t, err, ir.ErrDAGDisabled)
	_, err = executor.Retry(ctx, RunParams{RunID: "child-1"}, "step", "", dagrun.RetryPath{})
	require.ErrorIs(t, err, ir.ErrDAGDisabled)
	assert.Empty(t, runner.runRequests)
	assert.Empty(t, runner.retryRequests)

	_, err = executor.Reuse(ctx, RunParams{RunID: "child-1"}, "")
	require.NoError(t, err)
}

// The child of a node step runs within the run of its DAG, which was already
// admitted. It starts even when that DAG reads as disabled, as a local DAG
// does in its own child run under a base config that sets disabled: true.
func TestNodeStepExecutor_DisabledRunDAG(t *testing.T) {
	t.Parallel()

	dagCtx := runctx.Context{
		DAG: &ir.DAG{Name: "deploy", Disabled: true, Steps: []ir.Step{{
			Name:     "restart",
			Commands: []ir.CommandEntry{{CmdWithArgs: "systemctl restart app"}},
			Nodes:    &ir.NodeTargets{Selector: "web", MaxConcurrent: 1},
		}}},
		RootDAGRun: ir.NewDAGRunRef("deploy", "root-123"),
		DAGRunID:   "root-123",
	}
	runner := &mockSubWorkflowRunner{shouldRun: true, runResult: &ir.RunStatus{Status: ir.Succeeded}}
	ctx := WithSubWorkflowRunner(runctx.WithContext(context.Background(), dagCtx), runner)

	executor, err := NewNodeStepExecutor(ctx, "restart")
	require.NoError(t, err)
	_, err = executor.Execute(ctx, RunParams{RunID: "child-1"}, "")
	require.NoError(t, err)
	assert.Len(t, runner.runRequests, 1)
}

// A child run's model usage counts toward the step that ran it, as the
// child's latest total: a retry of the same child replaces it rather than
// adding to it, since the child's total already covers its earlier attempts.
// A tool of the child that reported no usage is named on the step as well.
func TestSubDAGExecutor_ReportsChildModelUsage(t *testing.T) {
	t.Parallel()

	dagCtx := runctx.Context{
		DAG:        &ir.DAG{Name: "parent"},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	usage := func(calls int64) []ir.ModelUsage {
		return []ir.ModelUsage{{Provider: "openrouter", Model: "kitewell/included", Calls: calls, InputTokens: 100 * calls}}
	}
	runner := &mockSubWorkflowRunner{
		shouldRun:   true,
		runResult:   &ir.RunStatus{Name: "child", DAGRunID: "child-789", Status: ir.Failed, ModelUsage: usage(2)},
		retryResult: &ir.RunStatus{Name: "child", DAGRunID: "child-789", Status: ir.Succeeded, ModelUsage: usage(3), UsageNotReported: "gemini"},
	}
	executor := &SubDAGExecutor{
		DAG:               &ir.DAG{Name: "child", YamlData: []byte("name: child")},
		subWorkflowRunner: runner,
		externalStepRetry: true,
		activeRuns:        make(map[string]context.CancelFunc),
		dagCtx:            dagCtx,
		killed:            make(chan struct{}),
	}
	meter := modelusage.NewMeter(nil)
	ctx := modelusage.WithMeter(runctx.WithContext(context.Background(), dagCtx), meter)

	_, err := executor.Execute(ctx, RunParams{RunID: "child-789"}, "")
	require.NoError(t, err)
	assert.Equal(t, usage(2), meter.Snapshot().Total())

	_, err = executor.Retry(ctx, RunParams{RunID: "child-789"}, "flaky", "", dagrun.RetryPath{})
	require.NoError(t, err)
	assert.Equal(t, usage(3), meter.Snapshot().Total(), "the retried child's total replaces its earlier one")
	assert.Equal(t, "gemini", meter.Snapshot().NotReported)
}

func TestSubDAGExecutor_ExecuteDoesNotDispatchAfterPreRunKill(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dagCtx := runctx.Context{
		DAG:        &ir.DAG{Name: "parent"},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	runner := &mockSubWorkflowRunner{shouldRun: true}
	executor := &SubDAGExecutor{
		DAG: &ir.DAG{
			Name:           "test-child",
			YamlData:       []byte("name: test-child"),
			WorkerSelector: map[string]string{"role": "worker"},
		},
		subWorkflowRunner: runner,
		activeRuns:        make(map[string]context.CancelFunc),
		dagCtx:            dagCtx,
		killed:            make(chan struct{}),
	}

	require.NoError(t, executor.Kill(os.Interrupt))

	result, err := executor.Execute(ctx, RunParams{RunID: "child-789"}, "")
	require.ErrorIs(t, err, errSubDAGCancelled)
	require.Nil(t, result)
	assert.Empty(t, runner.runRequests)
	assert.NotContains(t, executor.activeRuns, "child-789")
}

func TestSubDAGExecutor_ReuseCanBeKilled(t *testing.T) {
	t.Parallel()

	dagCtx := runctx.Context{
		DAG:        &ir.DAG{Name: "parent"},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	ctx := runctx.WithContext(context.Background(), dagCtx)
	started := make(chan struct{})
	runner := &mockSubWorkflowRunner{
		shouldRun: true,
		runFunc: func(ctx context.Context, _ SubWorkflowRequest) (*ir.RunStatus, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	executor := &SubDAGExecutor{
		DAG:               &ir.DAG{Name: "test-child"},
		subWorkflowRunner: runner,
		activeRuns:        make(map[string]context.CancelFunc),
		dagCtx:            dagCtx,
		killed:            make(chan struct{}),
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := executor.Reuse(ctx, RunParams{RunID: "child-789"}, "")
		errCh <- err
	}()

	<-started
	require.NoError(t, executor.Kill(os.Interrupt))
	select {
	case err := <-errCh:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("reuse did not stop after kill")
	}
	assert.NotContains(t, executor.activeRuns, "child-789")
	assert.Equal(t, 1, runner.cancelCalled)
}

// A child run that gave no result once the context of its run ended may still
// run, so its failure is unsettled. In a live context the failure stays
// settled.
func TestSubDAGExecutor_UnsettledWithoutResult(t *testing.T) {
	t.Parallel()

	dagCtx := runctx.Context{
		DAG:        &ir.DAG{Name: "parent"},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-123"),
		DAGRunID:   "parent-456",
	}
	run := RunParams{RunID: "child-789"}
	calls := map[string]func(context.Context, *SubDAGExecutor) error{
		"Execute": func(ctx context.Context, e *SubDAGExecutor) error {
			_, err := e.Execute(ctx, run, "")
			return err
		},
		"Reuse": func(ctx context.Context, e *SubDAGExecutor) error {
			_, err := e.Reuse(ctx, run, "")
			return err
		},
		"Retry": func(ctx context.Context, e *SubDAGExecutor) error {
			_, err := e.Retry(ctx, run, "step", "", dagrun.RetryPath{})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(runctx.WithContext(context.Background(), dagCtx))
			defer cancel()
			errLost := errors.New("reply lost")
			endCtx := false
			lost := func(context.Context) (*ir.RunStatus, error) {
				if endCtx {
					cancel()
				}
				return nil, errLost
			}
			executor := &SubDAGExecutor{
				DAG: &ir.DAG{Name: "child", YamlData: []byte("name: child")},
				subWorkflowRunner: &mockSubWorkflowRunner{
					shouldRun: true,
					runFunc: func(ctx context.Context, _ SubWorkflowRequest) (*ir.RunStatus, error) {
						return lost(ctx)
					},
					retryFunc: func(ctx context.Context, _ SubWorkflowRetryRequest) (*ir.RunStatus, error) {
						return lost(ctx)
					},
				},
				activeRuns: make(map[string]context.CancelFunc),
				dagCtx:     dagCtx,
				killed:     make(chan struct{}),
			}

			err := call(ctx, executor)
			require.ErrorIs(t, err, errLost)
			assert.False(t, IsUnsettled(err))

			endCtx = true
			err = call(ctx, executor)
			require.ErrorIs(t, err, errLost)
			assert.True(t, IsUnsettled(err))
		})
	}
}

func TestRetry_NoRootDAGRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	mockLoader := new(mockDAGLoader)
	dagCtx := runctx.Context{
		DAG:       &ir.DAG{Name: "parent"},
		DAGLoader: mockLoader,
		DAGRunID:  "parent-456",
	}
	ctx = runctx.WithContext(ctx, dagCtx)

	executor := &SubDAGExecutor{
		DAG:    &ir.DAG{Name: "test-child"},
		killed: make(chan struct{}),
	}

	result, err := executor.Retry(ctx, RunParams{RunID: "child-789"}, "flaky", "/work/dir", dagrun.RetryPath{})
	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "root DAG run ID is not set")
}

func TestCleanup_LocalDAG(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	// Create a temporary file using t.TempDir() for automatic cleanup
	tempDir := t.TempDir()
	tempFile := filepath.Join(tempDir, "test.yaml")
	err := os.WriteFile(tempFile, []byte("test content"), 0600)
	require.NoError(t, err)

	executor := &SubDAGExecutor{
		DAG:      &ir.DAG{Name: "test-child"},
		tempFile: tempFile,
		killed:   make(chan struct{}),
	}

	// Verify file exists
	assert.FileExists(t, tempFile)

	// Cleanup
	err = executor.Cleanup(ctx)
	assert.NoError(t, err)

	// Verify file is removed
	assert.NoFileExists(t, tempFile)
}

func TestCleanup_NonExistentFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	executor := &SubDAGExecutor{
		DAG:      &ir.DAG{Name: "test-child"},
		tempFile: "/non/existent/file.yaml",
		killed:   make(chan struct{}),
	}

	// Cleanup should not error on non-existent file
	err := executor.Cleanup(ctx)
	assert.NoError(t, err)
}

func TestSubDAGExecutor_Kill_ActiveRunner(t *testing.T) {
	t.Parallel()

	dagCtx := runctx.Context{
		RootDAGRun: ir.NewDAGRunRef("root-dag", "root-run-id"),
		DAGRunID:   "parent-run-id",
	}
	subDAG := &ir.DAG{
		Name: "sub-dag",
	}
	runner := &mockSubWorkflowRunner{shouldRun: true}
	cancelCalled := false

	executor := &SubDAGExecutor{
		DAG:               subDAG,
		dagCtx:            dagCtx,
		subWorkflowRunner: runner,
		activeRuns: map[string]context.CancelFunc{
			"child-run": func() { cancelCalled = true },
		},
		killed: make(chan struct{}),
	}

	err := executor.Kill(os.Interrupt)

	assert.NoError(t, err)
	assert.True(t, cancelCalled)
	assert.Equal(t, 1, runner.cancelCalled)
}

func TestSubDAGExecutor_Kill_FallbackRunStateStore(t *testing.T) {
	t.Parallel()

	store := memstore.New()
	root := ir.NewDAGRunRef("root-dag", "root-run-id")
	attempt, err := store.BeginAttempt(context.Background(), runstate.BeginAttemptRequest{
		DAG:        &ir.DAG{Name: "sub-dag"},
		RunID:      "child-run",
		RootDAGRun: root,
	})
	require.NoError(t, err)
	dagCtx := runctx.Context{
		RunStateStore: store,
		RootDAGRun:    root,
		DAGRunID:      "parent-run-id",
	}
	subDAG := &ir.DAG{
		Name: "sub-dag",
	}

	executor := &SubDAGExecutor{
		DAG:    subDAG,
		dagCtx: dagCtx,
		activeRuns: map[string]context.CancelFunc{
			"child-run": func() {},
		},
		killed: make(chan struct{}),
	}

	err = executor.Kill(os.Interrupt)

	assert.NoError(t, err)
	cancelled, _, err := attempt.Commands(context.Background())
	require.NoError(t, err)
	assert.True(t, cancelled)
}

func TestSubDAGExecutor_Kill_Empty(t *testing.T) {
	t.Parallel()

	// Create a DAG context
	dagCtx := runctx.Context{
		RootDAGRun: ir.NewDAGRunRef("root-dag", "root-run-id"),
		DAGRunID:   "parent-run-id",
	}

	// Create a sub DAG
	subDAG := &ir.DAG{
		Name: "sub-dag",
	}

	executor := &SubDAGExecutor{
		DAG:        subDAG,
		dagCtx:     dagCtx,
		activeRuns: make(map[string]context.CancelFunc),
		killed:     make(chan struct{}),
	}

	// Call Kill
	err := executor.Kill(os.Interrupt)

	// Verify no error
	assert.NoError(t, err)

}

var _ runctx.DAGLoader = (*mockDAGLoader)(nil)

type mockDAGLoader struct {
	mock.Mock
}

type mockSubWorkflowRunner struct {
	shouldRun     bool
	runResult     *ir.RunStatus
	runErr        error
	retryResult   *ir.RunStatus
	retryErr      error
	runFunc       func(context.Context, SubWorkflowRequest) (*ir.RunStatus, error)
	retryFunc     func(context.Context, SubWorkflowRetryRequest) (*ir.RunStatus, error)
	runRequests   []SubWorkflowRequest
	retryRequests []SubWorkflowRetryRequest
	cancelCalled  int
}

func (m *mockSubWorkflowRunner) ShouldRun(context.Context, SubWorkflowRequest) bool {
	return m.shouldRun
}

func (m *mockSubWorkflowRunner) Run(ctx context.Context, req SubWorkflowRequest) (*ir.RunStatus, error) {
	m.runRequests = append(m.runRequests, req)
	if m.runFunc != nil {
		return m.runFunc(ctx, req)
	}
	return m.runResult, m.runErr
}

func (m *mockSubWorkflowRunner) Retry(ctx context.Context, req SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	m.retryRequests = append(m.retryRequests, req)
	if m.retryFunc != nil {
		return m.retryFunc(ctx, req)
	}
	return m.retryResult, m.retryErr
}

func (m *mockSubWorkflowRunner) Cancel(context.Context, SubWorkflowCancelRequest) error {
	m.cancelCalled++
	return nil
}

func (m *mockDAGLoader) GetDAG(ctx context.Context, name string) (*ir.DAG, error) {
	args := m.Called(ctx, name)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*ir.DAG), args.Error(1)
}
