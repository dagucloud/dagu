// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/resourcelimit"
	"github.com/dagucloud/dagu/v2/internal/runtime/untrusted"
)

// The executor of an agent.run step of the provider claude (Spec 091). The
// step runs as harness.run on its model connection: the adapter of claude
// points the CLI at the relay of the attempt (Spec 093). The executor
// passes the flags of Spec 091, keeps the raw stream of the CLI, and takes
// the result and the failure kind of the attempt from that stream.

var _ executor.OutputsProvider = (*agentHarness)(nil)
var _ executor.DeclaredOutputsProvider = (*agentHarness)(nil)

const (
	// agentStreamSuffix ends the name of the file that holds the raw stream
	// of the CLI, next to the stdout log of the step.
	agentStreamSuffix = ".stream.jsonl"
	// claudeMCPConfig is the MCP config of an attempt with no MCP server.
	claudeMCPConfig = `{"mcpServers":{}}`
)

// Reasons of a failed attempt of Spec 091, "Failure kinds".
const (
	reasonInterrupted = "interrupted"
	reasonMCPConfig   = "mcp_config"
	reasonStdout      = "stdout"
)

// errAgentRunOnWorker refuses an agent.run step on a worker: a later version
// routes it to an agent worker (Spec 092).
var errAgentRunOnWorker = errors.New("agent.run is not supported on a worker by this version of Dagu yet; run the DAG without a worker")

// agentHarness runs an agent.run step.
type agentHarness struct {
	*harnessExecutor
	// toolCalls are the normalized tool calls of a successful attempt. They
	// are nil before the attempt succeeds.
	toolCalls []string
}

// newAgentHarness returns the executor of the agent.run step of base. The
// step fails before its CLI starts on a worker, and when it has no model
// connection, since an untrusted step never uses the CLI's own sign-in
// (Spec 093, "Policy").
func newAgentHarness(ctx context.Context, base *harnessExecutor) (executor.Executor, error) {
	if rCtx, ok := runtime.LookupDAGContext(ctx); ok && dispatch.IsRemoteWorkerID(rCtx.WorkerID) {
		return nil, fmt.Errorf("step %q: %w", base.step.Name, errAgentRunOnWorker)
	}
	if base.step.AgentRun.Connection == "" {
		return nil, fmt.Errorf("step %q: connection_required: an agent.run step runs its CLI on a model connection; set with.connection, or llm.connection of the DAG", base.step.Name)
	}
	return &agentHarness{harnessExecutor: base}, nil
}

// GetOutputs implements executor.OutputsProvider. A successful attempt
// publishes tool_calls, and a failed one publishes nothing.
func (a *agentHarness) GetOutputs() map[string]any {
	if a.toolCalls == nil {
		return nil
	}
	return map[string]any{ir.AgentToolCallsOutput: a.toolCalls}
}

// PublishesDeclaredOutputs implements executor.DeclaredOutputsProvider.
func (a *agentHarness) PublishesDeclaredOutputs() bool { return true }

// Run makes one attempt of the CLI. A retry of the step is a new execution
// that retry_policy starts.
func (a *agentHarness) Run(ctx context.Context) error {
	err := a.run(ctx)
	a.exitCode = 0
	if err != nil {
		a.exitCode = 1
		if agentErr, ok := executor.AsAgentError(err); ok {
			a.exitCode = agentErr.ExitCode()
		}
	}
	return err
}

func (a *agentHarness) run(ctx context.Context) error {
	run := a.step.AgentRun
	// The prompt and the system text have the value references of Spec 003
	// and no command substitution.
	prompt, err := runtime.ResolveString(ctx, run.Prompt, cmnvalue.WorkflowField("prompt"))
	if err != nil {
		return fmt.Errorf("agent.run: resolve the prompt: %w", err)
	}
	system, err := runtime.ResolveString(ctx, run.System, cmnvalue.WorkflowField("system"))
	if err != nil {
		return fmt.Errorf("agent.run: resolve the system text: %w", err)
	}

	cfg := a.configs[0]
	conn, err := a.startModelConnection(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.close(ctx)

	mcpConfig, removeMCPConfig, err := writeMCPConfig(untrusted.FromContext(ctx))
	if err != nil {
		return executor.NewAgentError(executor.AgentKindError, 1, reasonMCPConfig, err)
	}
	defer func() { _ = removeMCPConfig() }()

	spool, err := newStdoutSpool()
	if err != nil {
		return fmt.Errorf("agent.run: create the stdout spool: %w", err)
	}
	defer func() { _ = cleanupStdoutSpool(spool) }()

	// The adapter gave the attempt the model of its connection, with its
	// references resolved.
	model, _ := cfg.flags["model"].(string)
	args := claudeInvocation{
		prompt: prompt, model: model, effort: run.Effort, system: system,
		mcpConfig: mcpConfig, maxTurns: run.MaxToolIterations,
	}.args()
	tail, exitCode, waitErr, err := a.runCLI(ctx, cfg, args, spool, conn)
	if err != nil {
		return err
	}
	stream, err := a.readStream(ctx, spool, conn.relay.Secret())
	if err != nil {
		return a.endAttempt(conn, executor.NewAgentError(executor.AgentKindError, 1, reasonStdout, err))
	}

	if ctx.Err() != nil || a.isStopRequested() {
		return a.endAttempt(conn, executor.NewAgentError(executor.AgentKindError, exitCode, reasonInterrupted,
			errors.Join(ctx.Err(), waitErr)))
	}
	outcome := classifyClaude(exitCode, stream)
	if outcome.kind == executor.AgentKindOK {
		if result := stream.result.Result; result != nil && *result != "" {
			if _, err := io.WriteString(a.stdoutWriter(), *result+"\n"); err != nil {
				return a.endAttempt(conn, executor.NewAgentError(executor.AgentKindError, 1, reasonStdout, err))
			}
		}
		a.toolCalls = append([]string{}, stream.toolCalls...)
		return nil
	}

	// The CLI has exited, so the relay settles the reason that the gateway
	// gave the latest request, which names what the author must change.
	cause := conn.failed(formatProcessFailure(errors.New(outcome.detail), tail, ""))
	reason := outcome.reason
	if failure, ok := errors.AsType[*aigateway.Failure](conn.relay.Failure()); ok {
		reason = string(failure.Reason)
	}
	return a.endAttempt(conn, executor.NewAgentError(outcome.kind, exitCode, reason, cause))
}

// endAttempt writes the line of a failed attempt to the step log, and
// returns failure.
func (a *agentHarness) endAttempt(conn *modelConnection, failure *executor.AgentError) error {
	_, _ = fmt.Fprintf(conn.stepLog, "agent: attempt ended %s\n", failure.Kind)
	return failure
}

// runCLI runs claude with args on the relay of conn, with its stdout in
// spool. It returns the tail of the CLI's stderr, the exit code and the
// error of the process, or err when the CLI did not start. The step's
// timeout or cancel stops the CLI with the exit code 124.
func (a *agentHarness) runCLI(ctx context.Context, cfg providerConfig, args []string, spool *os.File, conn *modelConnection) (tail string, exitCode int, waitErr, err error) {
	a.mu.Lock()
	// Checked under the lock that registers the process, so a stop either
	// keeps it from starting or finds it to stop.
	if a.stopRequested {
		a.mu.Unlock()
		return "", 0, nil, context.Canceled
	}
	tw := executor.NewTailWriterWithEncoding(conn.stepLog, 0, runtime.GetEnv(ctx).LogEncodingCharset)
	a.stderrTail = tw
	cmd, err := a.invocationCommand(ctx, cfg, args, nil, spool, tw)
	if err != nil {
		a.mu.Unlock()
		return "", 0, nil, err
	}
	cmd.Env = conn.environ(cmd.Env)
	if cmd.Dir != "" {
		if err := os.MkdirAll(cmd.Dir, 0o750); err != nil {
			a.mu.Unlock()
			return "", 0, nil, fmt.Errorf("harness: failed to create working directory: %w", err)
		}
	}
	process, err := untrusted.StartManagedProcess(ctx, cmd)
	if err != nil {
		a.mu.Unlock()
		return "", 0, nil, formatProcessFailure(err, tw.Tail(), "")
	}
	a.process = process
	if guard := resourcelimit.FromContext(ctx); guard != nil {
		if err := guard.AssignProcess(process.PID()); err != nil {
			logger.Warn(ctx, "Resource limits requested but process assignment failed", tag.Error(err))
		}
	}
	a.mu.Unlock()
	defer func() { _ = process.Release() }()

	waitDone := make(chan error, 1)
	go func() { waitDone <- process.Wait() }()
	select {
	case <-ctx.Done():
		_ = a.stop(cmdutil.StopRequest{Intent: cmdutil.ForceTermination(), Reason: cmdutil.StopReasonTimeout})
		<-waitDone
		return tw.Tail(), 124, ctx.Err(), nil
	case waitErr := <-waitDone:
		return tw.Tail(), exitCodeFromError(waitErr), waitErr, nil
	}
}

// readStream reads the stream of the CLI from spool, and appends it to the
// stream file of the step with the relay secret and the secrets of the run
// masked. A step with no stdout log keeps no stream file.
func (a *agentHarness) readStream(ctx context.Context, spool *os.File, relaySecret string) (*claudeStream, error) {
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	stream := &claudeStream{}
	out := io.Writer(stream)
	if file := openStreamFile(ctx); file != nil {
		defer func() { _ = file.Close() }()
		secrets := []string{relaySecret}
		if env, ok := runtime.LookupEnv(ctx); ok && env.Scope != nil {
			secrets = slices.AppendSeq(secrets, maps.Values(env.Scope.AllSecrets()))
		}
		masked := masking.NewMaskingWriter(file, masking.NewValueMasker(secrets))
		defer func() { _ = masked.Flush() }()
		out = io.MultiWriter(stream, masked)
	}
	if _, err := io.Copy(out, spool); err != nil {
		return nil, err
	}
	stream.Flush()
	return stream, nil
}

// openStreamFile opens the stream file next to the stdout log of the step
// for append, so it keeps the stream of each retry. It opens the file as
// Dagu opens the stdout log, so it passes no link that an untrusted step
// made. It returns nil when the step has no stdout log or the file does not
// open.
func openStreamFile(ctx context.Context) *os.File {
	stdout := runtime.AllEnvsMap(ctx)[runenv.EnvKeyDAGRunStepStdoutFile]
	if stdout == "" {
		return nil
	}
	file, err := runtime.OpenStepFile(ctx, stdout+agentStreamSuffix, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		logger.Warn(ctx, "Failed to open the stream file of the agent", tag.Error(err))
		return nil
	}
	return file
}

// writeMCPConfig writes the MCP config of an attempt, which has no server,
// in a new folder of step that the CLI can read and cannot change. It
// returns the path of the file with the func that removes the folder.
func writeMCPConfig(step *untrusted.Step) (string, func() error, error) {
	dir, remove, err := step.ReadOnlyDir("dagu-claude-mcp-")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(path, []byte(claudeMCPConfig), 0o400); err != nil {
		_ = remove()
		return "", nil, err
	}
	if err := step.ShareReadOnly(path); err != nil {
		_ = remove()
		return "", nil, err
	}
	return path, remove, nil
}
