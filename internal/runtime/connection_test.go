// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// tokenConnections hands out one token for every connection. When release
// is set, a token request closes asked and waits for release.
type tokenConnections struct {
	token   string
	account string
	// err fails every token request.
	err     error
	asked   chan struct{}
	release chan struct{}
}

func (c *tokenConnections) Connection(_ context.Context, name string) (*connection.Connection, error) {
	return &connection.Connection{Name: name}, nil
}

func (c *tokenConnections) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	if c.release != nil {
		close(c.asked)
		<-c.release
	}
	return c.token, time.Hour, c.err
}

func (c *tokenConnections) Rejected(context.Context, *connection.Connection, string, string, time.Duration) (string, time.Duration, error) {
	return c.token, time.Hour, nil
}

func (c *tokenConnections) Account(context.Context, *connection.Connection) (string, error) {
	return c.account, nil
}

// tokenPrinter prints the token of its connection, then a token it learns
// while it runs. With file set, it writes both tokens there too, and with
// fail set, it fails with an error that quotes them.
type tokenPrinter struct {
	stdout io.Writer
	mask   func(...string)
	file   string
	fail   bool
}

func (e *tokenPrinter) SetStdout(out io.Writer)              { e.stdout = out }
func (e *tokenPrinter) SetStderr(io.Writer)                  {}
func (e *tokenPrinter) Kill(os.Signal) error                 { return nil }
func (e *tokenPrinter) SetSecretMasker(mask func(...string)) { e.mask = mask }
func (e *tokenPrinter) Run(context.Context) error {
	e.mask("refreshed-token")
	const tokens = "issued-token refreshed-token"
	if _, err := fmt.Fprintln(e.stdout, tokens); err != nil {
		return err
	}
	if e.file != "" {
		if err := os.WriteFile(e.file, []byte(tokens), 0o600); err != nil {
			return err
		}
	}
	if e.fail {
		return fmt.Errorf("server refused %s", tokens)
	}
	return nil
}

// connectionNode returns a node whose step uses connection work and runs
// exec, in a run whose connections are conns. Each of opts changes the step.
func connectionNode(t *testing.T, conns runtime.Connections, exec runtimeexec.Executor, opts ...func(*ir.Step)) (context.Context, *runtime.Node) {
	t.Helper()
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "connection-dag"}, "run-1", "dag.log",
		runtime.WithConnections(conns))
	step := ir.Step{
		Name:           "print",
		ExecutorConfig: ir.ExecutorConfig{Type: registerConnectionExecutor(t, exec)},
	}
	for _, opt := range opts {
		opt(&step)
	}
	return ctx, runtime.NewNode(step, runtime.NodeState{})
}

// The token of a step's connection, taken before the step's output is set
// up, and a token the step learns while it runs are masked in its log.
func TestConnectionTokensMaskedInStepLog(t *testing.T) {
	t.Parallel()

	ctx, node := connectionNode(t, &tokenConnections{token: "issued-token"}, &tokenPrinter{})
	require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
	require.NoError(t, node.Teardown())

	log, err := os.ReadFile(node.StdoutFile())
	require.NoError(t, err)
	require.NotContains(t, string(log), "issued-token")
	require.NotContains(t, string(log), "refreshed-token")
}

// A step with mcp_servers, and no secret or connection of its own, masks in
// its log a secret that it learns while it runs, such as the secret of its
// MCP gateway (Spec 095 "Loopback Listener").
func TestMCPServersSecretMaskedInStepLog(t *testing.T) {
	t.Parallel()

	executorType := "test-mcp-executor-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &tokenPrinter{}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(executorType)
		registry.UnregisterExecutorCapabilities(executorType)
	})
	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "mcp-dag"}, "run-1", "dag.log")
	node := runtime.NewNode(ir.Step{
		Name:              "print",
		ExecutorConfig:    ir.ExecutorConfig{Type: executorType},
		HarnessMCPServers: []ir.MCPServer{},
	}, runtime.NodeState{})
	require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
	require.NoError(t, node.Teardown())

	log, err := os.ReadFile(node.StdoutFile())
	require.NoError(t, err)
	require.Contains(t, string(log), "issued-token")
	require.NotContains(t, string(log), "refreshed-token")
}

// registerConnectionExecutor registers exec as an executor type whose steps
// use connection work, and returns the type.
func registerConnectionExecutor(t *testing.T, exec runtimeexec.Executor) string {
	t.Helper()
	executorType := "test-connection-executor-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return exec, nil
	}, nil, registry.ExecutorCapabilities{
		Connection: func(*ir.DAG, ir.Step) string { return "work" },
	})
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(executorType)
		registry.UnregisterExecutorCapabilities(executorType)
	})
	return executorType
}

// The tokens a step uses are masked in what becomes its outputs and run
// status too: its captured stdout, a file an output reads, and its error
// (Spec 107 §Masking).
func TestConnectionTokensMaskedInOutput(t *testing.T) {
	t.Parallel()
	notTokens := func(t *testing.T, text string) {
		t.Helper()
		require.NotContains(t, text, "issued-token")
		require.NotContains(t, text, "refreshed-token")
	}

	t.Run("Stdout", func(t *testing.T) {
		t.Parallel()
		ctx, node := connectionNode(t, &tokenConnections{token: "issued-token"}, &tokenPrinter{},
			func(step *ir.Step) { step.Output = "TOKENS" })
		require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
		require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
		require.NoError(t, node.Teardown())

		value, ok := node.NodeData().State.OutputVariables.Load("TOKENS")
		require.True(t, ok)
		require.Contains(t, value, "TOKENS=")
		notTokens(t, value.(string))
	})

	t.Run("File", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(t.TempDir(), "tokens.txt")
		ctx, node := connectionNode(t, &tokenConnections{token: "issued-token"}, &tokenPrinter{file: file},
			func(step *ir.Step) {
				step.StructuredOutput = map[string]ir.StepOutputEntry{"body": {From: ir.StepOutputSourceFile, Path: file}}
			})
		require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
		require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
		require.NoError(t, node.Teardown())

		output := node.NodeData().State.OutputValue
		require.NotNil(t, output)
		require.Contains(t, *output, "body")
		notTokens(t, *output)
	})

	t.Run("Error", func(t *testing.T) {
		t.Parallel()
		ctx, node := connectionNode(t, &tokenConnections{token: "issued-token"}, &tokenPrinter{fail: true})
		require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
		returned := runtime.NewStepExecutor().Execute(ctx, node)
		require.NoError(t, node.Teardown())

		// The run logs and returns the error the step returns, and the
		// status records the stored one.
		for _, err := range []error{returned, node.NodeData().State.Error} {
			require.ErrorContains(t, err, "server refused")
			notTokens(t, err.Error())
		}
	})
}

// flakyStep fails its first attempt with an error that quotes its
// connection's token, and succeeds after.
type flakyStep struct {
	attempts atomic.Int32
}

func (*flakyStep) SetStdout(io.Writer)  {}
func (*flakyStep) SetStderr(io.Writer)  {}
func (*flakyStep) Kill(os.Signal) error { return nil }
func (e *flakyStep) Run(context.Context) error {
	if e.attempts.Add(1) == 1 {
		return errors.New("server refused issued-token")
	}
	return nil
}

// A repeating connection step that fails once with its token in the error,
// then succeeds, leaves the run succeeded: the masked error the step
// returns is the one it records, so its repeat clears the run's error.
func TestRepeatClearsMaskedError(t *testing.T) {
	t.Parallel()

	exec := &flakyStep{}
	th := setupRunner(t)
	plan := th.newPlan(t, ir.Step{
		Name:           "flaky",
		ExecutorConfig: ir.ExecutorConfig{Type: registerConnectionExecutor(t, exec)},
		RepeatPolicy:   ir.RepeatPolicy{RepeatMode: ir.RepeatModeUntil, ExitCode: []int{0}, Limit: 3, Interval: time.Millisecond},
	})
	plan.contextOpts = []runtime.ContextOption{runtime.WithConnections(&tokenConnections{token: "issued-token"})}
	plan.assertRun(t, ir.Succeeded)
	require.EqualValues(t, 2, exec.attempts.Load())
}

// A stop of a step that waits for its connection's token, which can take a
// refresh or a coordinator request, does not wait for the token.
func TestStopWhileConnectionTokenPending(t *testing.T) {
	t.Parallel()

	conns := &tokenConnections{token: "issued-token", asked: make(chan struct{}), release: make(chan struct{})}
	ctx, node := connectionNode(t, conns, &tokenPrinter{})
	prepared := make(chan error, 1)
	go func() { prepared <- node.Prepare(ctx, t.TempDir(), "run-1") }()
	<-conns.asked

	stopped := make(chan struct{})
	go func() {
		node.Cancel()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		close(conns.release)
		t.Fatal("the stop waited for the token")
	}
	close(conns.release)
	require.NoError(t, <-prepared)
	require.NoError(t, node.Teardown())
}

// tokenTaker asks the run's connections for the token of connection work,
// and fails as the request does.
type tokenTaker struct{}

func (tokenTaker) SetStdout(io.Writer)  {}
func (tokenTaker) SetStderr(io.Writer)  {}
func (tokenTaker) Kill(os.Signal) error { return nil }
func (tokenTaker) Run(ctx context.Context) error {
	conns := runtime.GetDAGContext(ctx).Connections
	conn, err := conns.Connection(ctx, "work")
	if err != nil {
		return err
	}
	_, _, err = conns.Token(ctx, conn, "", time.Minute)
	return err
}

// A step records its connection and account, and why the connection gave
// it no token, which decides whether a failed run was caused by a broken
// connection.
func TestConnectionRecordedOnNode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want ir.ConnectionFailure
	}{
		{name: "Used"},
		{name: "Pending", err: broker.ErrReconnectRequired, want: ir.ConnectionReconnectRequired},
		{
			name: "NeedsReconnect",
			err:  fmt.Errorf("%w: %w", broker.ErrReconnectRequired, broker.ErrNeedsAttention),
			want: ir.ConnectionNeedsAttention,
		},
		{name: "RefreshFailed", err: broker.ErrRefreshFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			conns := &tokenConnections{token: "issued-token", account: "ops@example.com", err: tt.err}
			ctx, node := connectionNode(t, conns, tokenTaker{})
			require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
			err := runtime.NewStepExecutor().Execute(ctx, node)
			require.ErrorIs(t, err, tt.err)
			require.NoError(t, node.Teardown())

			require.Equal(t, &ir.NodeConnection{Name: "work", Account: "ops@example.com", Failure: tt.want}, node.State().Connection)
		})
	}
}
