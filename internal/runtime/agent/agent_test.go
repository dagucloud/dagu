// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/sock"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/launcher"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/persis/testutil"
	"github.com/dagucloud/dagu/v3/internal/proc"
	profilepkg "github.com/dagucloud/dagu/v3/internal/profile"
	rt "github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/agent"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/runstate"
	secretpkg "github.com/dagucloud/dagu/v3/internal/secret"
	secretref "github.com/dagucloud/dagu/v3/internal/secret/ref"
	"github.com/dagucloud/dagu/v3/internal/service/scheduler"
	"github.com/dagucloud/dagu/v3/internal/test"

	"github.com/stretchr/testify/require"
)

func agentCommandEntry(command string) ir.CommandEntry {
	cmd, args, err := cmdutil.SplitCommand(command)
	if err != nil {
		panic(fmt.Errorf("failed to parse command %q: %w", command, err))
	}
	return ir.CommandEntry{
		Command:     cmd,
		Args:        args,
		CmdWithArgs: command,
	}
}

func setAllAgentStepCommands(dag *ir.DAG, command string) {
	entry := agentCommandEntry(command)
	for i := range dag.Steps {
		dag.Steps[i].Commands = []ir.CommandEntry{entry}
	}
}

func waitForFileScript(path string, pollInterval time.Duration) string {
	if runtime.GOOS == "windows" {
		millis := pollInterval.Milliseconds()
		if millis <= 0 {
			millis = 1
		}
		return fmt.Sprintf(`
while (-not (Test-Path %s)) {
  Start-Sleep -Milliseconds %d
}
`, test.PowerShellQuote(path), millis)
	}
	return fmt.Sprintf(`
while [ ! -f %s ]; do
  %s
done
`, test.PosixQuote(path), test.Sleep(pollInterval))
}

func signalFileThenWaitScript(signalPath, waitPath string, pollInterval time.Duration) string {
	return fmt.Sprintf("%s\n%s", writeFileCommand(signalPath, "started"), waitForFileScript(waitPath, pollInterval))
}

func writeFileCommand(path, content string) string {
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("Set-Content -Path %s -Value %s -NoNewline", test.PowerShellQuote(path), test.PowerShellQuote(content))
	}
	return fmt.Sprintf("printf '%%s' %s > %s", test.PosixQuote(content), test.PosixQuote(path))
}

func writeEnvFileCommand(path, name string) string {
	return test.ForOS(
		fmt.Sprintf("printf '%%s' \"${%s:-}\" > %s", name, test.PosixQuote(path)),
		fmt.Sprintf("Set-Content -Path %s -Value $env:%s -NoNewline", test.PowerShellQuote(path), name),
	)
}

// contextBoundExecutor runs until its context ends or it is killed, and
// returns at once on either, as a process killed by its context does.
type contextBoundExecutor struct {
	started  chan<- struct{}
	killed   chan struct{}
	killOnce sync.Once
}

func (*contextBoundExecutor) SetStdout(io.Writer) {}

func (*contextBoundExecutor) SetStderr(io.Writer) {}

func (e *contextBoundExecutor) Kill(os.Signal) error {
	e.killOnce.Do(func() { close(e.killed) })
	return nil
}

func (e *contextBoundExecutor) Run(ctx context.Context) error {
	close(e.started)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-e.killed:
		return errors.New("killed")
	}
}

// registerContextBoundExecutor registers a contextBoundExecutor for one step
// and returns its type and a channel closed when the step starts.
func registerContextBoundExecutor(t *testing.T) (string, <-chan struct{}) {
	t.Helper()

	executorType := "test-context-bound-" + t.Name()
	started := make(chan struct{})
	runtimeexec.RegisterExecutor(
		executorType,
		func(context.Context, ir.Step) (runtimeexec.Executor, error) {
			return &contextBoundExecutor{started: started, killed: make(chan struct{})}, nil
		},
		nil,
		registry.ExecutorCapabilities{},
	)
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(executorType)
	})
	return executorType, started
}

// gatedExecutor signals running when it starts and returns once gate is
// closed, whatever stops it.
type gatedExecutor struct {
	running chan<- struct{}
	gate    <-chan struct{}
}

func (gatedExecutor) SetStdout(io.Writer) {}

func (gatedExecutor) SetStderr(io.Writer) {}

func (gatedExecutor) Kill(os.Signal) error { return nil }

func (e gatedExecutor) Run(context.Context) error {
	close(e.running)
	<-e.gate
	return nil
}

// contextGatedExecutor is a gatedExecutor that its context ends too.
type contextGatedExecutor struct{ gatedExecutor }

func (e contextGatedExecutor) Run(ctx context.Context) error {
	close(e.running)
	select {
	case <-e.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// earlyDeadlineContext ends with context.DeadlineExceeded when expire is
// called, whatever deadline it reports, so a test orders its end against a
// timer another context sets for that deadline.
type earlyDeadlineContext struct {
	context.Context
	deadline time.Time
	done     chan struct{}
	once     sync.Once
}

func newEarlyDeadlineContext(parent context.Context, deadline time.Time) *earlyDeadlineContext {
	return &earlyDeadlineContext{Context: parent, deadline: deadline, done: make(chan struct{})}
}

func (c *earlyDeadlineContext) expire() { c.once.Do(func() { close(c.done) }) }

func (c *earlyDeadlineContext) Deadline() (time.Time, bool) { return c.deadline, true }

func (c *earlyDeadlineContext) Done() <-chan struct{} { return c.done }

func (c *earlyDeadlineContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func waitForTestFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, err := os.Stat(path)
		return err == nil
	}, timeout, 50*time.Millisecond)
}

func waitForCancel(t *testing.T, done <-chan struct{}, timeout time.Duration) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(timeout):
		require.FailNow(t, "timed out waiting for DAG cancellation")
	}
}

func agentRunStartTimeout() time.Duration {
	if runtime.GOOS == "windows" {
		return 30 * time.Second
	}
	return 5 * time.Second
}

// stopCleanupBudget is the cleanup time of a stop test whose steps run past
// it. The steps never finish on their own, so the budget only has to pass
// before the stop forces them to end.
const stopCleanupBudget = 200 * time.Millisecond

// The cleanup deadline includes steps and pauses between executions.
func TestStopCleanupDeadline(t *testing.T) {
	t.Parallel()

	for _, scenario := range []string{"Repeat", "RepeatInterval", "RetryInterval", "Delay"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)
			dir := t.TempDir()
			ready := filepath.Join(dir, "ready")
			release := filepath.Join(dir, "release")
			blocking := signalFileThenWaitScript(ready, release, 50*time.Millisecond)
			yaml := fmt.Sprintf("steps:\n  - name: probe\n    script: %q\n", blocking)
			switch scenario {
			case "Repeat":
				yaml += "    repeat_policy:\n      repeat: while\n      condition: \"true\"\n      expected: \"true\"\n"
			case "RepeatInterval":
				yaml = fmt.Sprintf("steps:\n  - name: probe\n    script: %q\n    repeat_policy:\n      repeat: while\n      condition: \"true\"\n      expected: \"true\"\n      interval_sec: 30\n", writeFileCommand(ready, "started"))
			case "RetryInterval":
				yaml = fmt.Sprintf("steps:\n  - name: probe\n    script: %q\n    retry_policy:\n      limit: 1\n      interval_sec: 30\n", writeFileCommand(ready, "started")+"\nexit 1")
			case "Delay":
				yaml = "delay_sec: 30\n" + yaml
			}
			dag := th.DAG(t, yaml)
			dag.MaxCleanUpTime = stopCleanupBudget
			dagAgent := dag.Agent()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = dagAgent.Run(th.Context)
			}()
			t.Cleanup(func() {
				_ = os.WriteFile(release, nil, 0600)
				dagAgent.Signal(th.Context, os.Kill)
				select {
				case <-done:
				case <-time.After(agentRunCompletionTimeout()):
					t.Error("run did not exit after releasing cleanup")
				}
			})
			waitForTestFile(t, ready, agentRunStartTimeout())
			if scenario == "RepeatInterval" || scenario == "RetryInterval" {
				require.Eventually(t, func() bool {
					node := dagAgent.Status(th.Context).Nodes[0]
					return node.DoneCount > 0 || node.RetryCount > 0
				}, agentRunStartTimeout(), 10*time.Millisecond)
			}
			go dagAgent.Signal(th.Context, os.Interrupt)
			select {
			case <-done:
			// Far less than the 30 seconds that the steps pause.
			case <-time.After(5 * time.Second):
				t.Fatal("run exceeded its cleanup deadline")
			}
			dag.AssertLatestStatus(t, ir.Aborted)
		})
	}
}

// Cleanup escalation cannot terminate an init or terminal handler. The
// handler still runs a second after the cleanup budget has passed.
func TestStopHandlerBudgets(t *testing.T) {
	t.Parallel()

	for _, handler := range []string{"init", "abort", "exit", "timeout-exit"} {
		t.Run(handler, func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)
			dir := t.TempDir()
			ready := filepath.Join(dir, "ready")
			handlerReady := filepath.Join(dir, "handler-ready")
			release := filepath.Join(dir, "release")
			finished := filepath.Join(dir, "finished")
			exited := filepath.Join(dir, "exited")
			step := signalFileThenWaitScript(ready, release, 50*time.Millisecond)
			blockedHandler := signalFileThenWaitScript(handlerReady, release, 50*time.Millisecond) + "\n" + writeFileCommand(finished, "done")
			yaml := fmt.Sprintf("steps:\n  - script: %q\nhandler_on:\n  %s:\n    script: %q\n", step, handler, blockedHandler)
			if handler == "timeout-exit" {
				yaml = fmt.Sprintf("steps:\n  - script: %q\nhandler_on:\n  exit:\n    script: %q\n", test.Sleep(30*time.Second), blockedHandler)
			}
			if handler != "exit" && handler != "timeout-exit" {
				yaml += fmt.Sprintf("  exit:\n    script: %q\n", writeFileCommand(exited, "done"))
			}
			dag := th.DAG(t, yaml)
			dag.MaxCleanUpTime = stopCleanupBudget
			if handler == "timeout-exit" {
				dag.Timeout = stopCleanupBudget
			}
			dagAgent := dag.Agent()
			done := make(chan struct{})
			go func() { defer close(done); _ = dagAgent.Run(th.Context) }()
			t.Cleanup(func() {
				_ = os.WriteFile(release, nil, 0600)
				dagAgent.Signal(th.Context, os.Kill)
				waitForCancel(t, done, agentRunCompletionTimeout())
			})
			if handler == "abort" || handler == "exit" {
				waitForTestFile(t, ready, agentRunStartTimeout())
			} else {
				waitForTestFile(t, handlerReady, agentRunStartTimeout())
			}
			go dagAgent.Signal(th.Context, os.Interrupt)
			waitForTestFile(t, handlerReady, agentRunStartTimeout())
			select {
			case <-done:
				t.Fatal("cleanup escalation terminated a lifecycle handler")
			case <-time.After(stopCleanupBudget + time.Second):
			}
			require.NoError(t, os.WriteFile(release, nil, 0600))
			waitForCancel(t, done, agentRunCompletionTimeout())
			data, err := os.ReadFile(finished)
			require.NoError(t, err)
			require.Equal(t, "done", string(data))
			status := dagAgent.Status(th.Context)
			require.Equal(t, ir.NodeSucceeded, status.OnExit.Status)
			switch handler {
			case "init":
				require.Equal(t, ir.NodeSucceeded, status.OnInit.Status)
				require.Equal(t, ir.NodeNotStarted, status.Nodes[0].Status)
			case "abort":
				require.Equal(t, ir.NodeSucceeded, status.OnAbort.Status)
			}
		})
	}
}

// A second stop shares the first stop's cleanup deadline. Both calls return
// once that deadline forces termination; a restarted deadline would hold them
// a second longer. Process teardown time is not part of the bound.
func TestStopConcurrentDeadline(t *testing.T) {
	t.Parallel()

	const budget, secondStopAfter = 1500 * time.Millisecond, time.Second
	th := test.Setup(t)
	ready := filepath.Join(t.TempDir(), "ready")
	dag := th.DAG(t, fmt.Sprintf(`
steps:
  - script: %q
    repeat_policy:
      repeat: while
      condition: "true"
      expected: "true"
`, writeFileCommand(ready, "started")+"\n"+test.Sleep(30*time.Second)))
	dag.MaxCleanUpTime = budget
	dagAgent := dag.Agent()
	done := make(chan struct{})
	go func() { defer close(done); _ = dagAgent.Run(th.Context) }()
	t.Cleanup(func() {
		dagAgent.Signal(th.Context, os.Kill)
		waitForCancel(t, done, agentRunCompletionTimeout())
	})
	waitForTestFile(t, ready, agentRunStartTimeout())
	started := time.Now()
	firstStop, secondStop := make(chan struct{}), make(chan struct{})
	go func() { defer close(firstStop); dagAgent.Signal(th.Context, os.Interrupt) }()
	time.Sleep(secondStopAfter)
	go func() { defer close(secondStop); dagAgent.Signal(th.Context, os.Interrupt) }()
	deadline := started.Add(secondStopAfter + budget)
	waitForCancel(t, firstStop, time.Until(deadline))
	waitForCancel(t, secondStop, time.Until(deadline))
	waitForCancel(t, done, agentRunCompletionTimeout())
	dag.AssertLatestStatus(t, ir.Aborted)
}

func agentRunCompletionTimeout() time.Duration {
	if runtime.GOOS == "windows" {
		return 3 * time.Minute
	}
	return 10 * time.Second
}

type startupBarrier struct {
	started  chan struct{}
	release  chan struct{}
	returned chan struct{}
	once     sync.Once
}

func (b *startupBarrier) wait() {
	close(b.started)
	<-b.release
	close(b.returned)
}

func (b *startupBarrier) unblock() {
	b.once.Do(func() { close(b.release) })
}

type startupSecretResolver struct{ barrier *startupBarrier }

func (r startupSecretResolver) ResolveReference(context.Context, secretref.Ref) (string, error) {
	r.barrier.wait()
	return "late-secret", nil
}

func (startupSecretResolver) CheckReferenceAccessibility(context.Context, secretref.Ref) error {
	return nil
}

type startupProfileResolver struct {
	barrier    *startupBarrier
	panicValue any
}

func (r startupProfileResolver) ResolveRuntime(context.Context, profilepkg.RuntimeRequest) (*profilepkg.RuntimeResolved, error) {
	r.barrier.wait()
	if r.panicValue != nil {
		panic(r.panicValue)
	}
	return &profilepkg.RuntimeResolved{Selected: &profilepkg.Resolved{Name: "late-profile"}}, nil
}

type startupSocketServer struct{ barrier *startupBarrier }

func (s startupSocketServer) Serve(ctx context.Context, listen chan error) error {
	close(s.barrier.started)
	<-ctx.Done()
	listen <- ctx.Err()
	close(s.barrier.returned)
	return ctx.Err()
}

func (startupSocketServer) Shutdown(context.Context) error { return nil }

type unreadableCancelAttempt struct{ dagrun.Attempt }

func (unreadableCancelAttempt) IsAborting(context.Context) (bool, error) {
	return false, os.ErrPermission
}

func TestStartupWithoutCancelRead(t *testing.T) {
	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo started\n")
	const id = "ordinary-start"
	attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), id, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	a := dag.Agent(test.WithDAGRunID(id), test.WithAgentOptions(agent.Options{
		RunStateStore: persis.NewRunStateStore(th.DAGRunRepository, unreadableCancelAttempt{attempt}),
	}))
	require.NoError(t, a.Run(th.Context))
	dag.AssertLatestStatus(t, ir.Succeeded)
}

// Startup termination cannot wait for a provider that ignores cancellation.
func TestStopStartup(t *testing.T) {
	t.Parallel()

	for _, phase := range []string{"BeforeRun", "Dry", "Secrets", "Profile", "LatePanic", "Factory", "Socket"} {
		for _, signal := range []os.Signal{os.Interrupt, os.Kill} {
			t.Run(phase+"/"+signal.String(), func(t *testing.T) {
				t.Parallel()
				th := test.Setup(t)
				marker := filepath.Join(t.TempDir(), "executed")
				script := writeFileCommand(marker, "started")
				yaml := fmt.Sprintf("max_clean_up_time_sec: 1\nsteps:\n  - script: %q\nhandler_on:\n  init:\n    script: %q\n  abort:\n    script: %q\n  exit:\n    script: %q\n", script, script, script, script)
				barrier := &startupBarrier{started: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
				opts := agent.Options{Dry: phase == "Dry"}
				// blocksInProvider is whether the phase blocks inside a provider
				// that ignores cancellation.
				blocksInProvider := false
				switch phase {
				case "Secrets":
					blocksInProvider = true
					yaml += "secrets:\n  - name: TOKEN\n    ref: prod/token\n"
					opts.SecretReferenceResolver = startupSecretResolver{barrier: barrier}
				case "Profile", "LatePanic":
					blocksInProvider = true
					opts.ProfileName = "initial-profile"
					resolver := startupProfileResolver{barrier: barrier}
					if phase == "LatePanic" {
						resolver.panicValue = "late startup panic"
					}
					opts.ProfileResolver = resolver
				case "Factory":
					opts.SubWorkflowRunnerFactory = func(ctx context.Context) (runtimeexec.SubWorkflowRunner, error) {
						close(barrier.started)
						<-ctx.Done()
						close(barrier.returned)
						return nil, ctx.Err()
					}
				case "Socket":
					opts.SocketServerFactory = func(string, sock.HTTPHandlerFunc) (agent.SocketServer, error) {
						return startupSocketServer{barrier: barrier}, nil
					}
				}
				dag := th.DAG(t, yaml)
				dagAgent := dag.Agent(test.WithAgentOptions(opts))
				done := make(chan struct{})
				var runErr error
				t.Cleanup(func() {
					barrier.unblock()
					dagAgent.Signal(th.Context, os.Kill)
					waitForCancel(t, done, agentRunCompletionTimeout())
				})
				beforeRun := phase == "BeforeRun" || phase == "Dry"
				if beforeRun {
					dagAgent.Signal(th.Context, signal)
				}
				go func() {
					defer close(done)
					runErr = dagAgent.Run(th.Context)
				}()
				if !beforeRun {
					waitForCancel(t, barrier.started, agentRunStartTimeout())
					go dagAgent.Signal(th.Context, signal)
				}
				// Aborting startup only records the aborted attempt; no cleanup
				// budget applies, so the run is bounded by the platform completion
				// timeout and must return while the provider is still blocked.
				waitForCancel(t, done, agentRunCompletionTimeout())
				if blocksInProvider {
					select {
					case <-barrier.returned:
						t.Fatal("startup termination waited for the provider")
					default:
					}
				}
				require.NoError(t, runErr)
				if opts.Dry {
					dag.AssertDAGRunCount(t, 0)
				} else {
					dag.AssertLatestStatus(t, ir.Aborted)
				}
				status := dagAgent.Status(th.Context)
				require.Equal(t, ir.Aborted, status.Status)
				require.NotEmpty(t, status.FinishedAt)
				if !beforeRun {
					barrier.unblock()
					waitForCancel(t, barrier.returned, time.Second)
				}
				require.Never(t, func() bool {
					_, err := os.Stat(marker)
					return err == nil || dagAgent.Status(th.Context).ProfileName != opts.ProfileName
				}, 200*time.Millisecond, 10*time.Millisecond, "late startup completion changed an aborted run")
			})
		}
	}
}

func TestStartupPanic(t *testing.T) {
	t.Parallel()

	th := test.Setup(t, test.WithCaptureLoggingOutput())
	barrier := &startupBarrier{started: make(chan struct{}), release: make(chan struct{}), returned: make(chan struct{})}
	barrier.unblock()
	dag := th.DAG(t, "steps:\n  - run: echo done\n")
	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{ProfileResolver: startupProfileResolver{barrier: barrier, panicValue: "startup panic"}}))
	require.PanicsWithValue(t, "startup panic", func() { _ = dagAgent.Run(th.Context) })
	require.Contains(t, th.LoggingOutput.String(), "startupProfileResolver.ResolveRuntime")
}

func TestStopStartupDuplicate(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - action: noop\n")
	first := dag.Agent()
	first.RunSuccess(t)
	second := dag.Agent(test.WithDAGRunID(first.Status(th.Context).DAGRunID))
	second.Signal(th.Context, os.Interrupt)
	require.ErrorIs(t, second.Run(th.Context), dagrun.ErrDAGRunAlreadyExists)
	dag.AssertLatestStatus(t, ir.Succeeded)
}

// A retry stopped in its startup ran no step, so its status keeps the steps and
// the working directory of the run, and the next retry runs only what is left.
func TestStopStartupKeepsRetriedSteps(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - id: first\n    run: exit 0\n  - id: second\n    run: exit 1\n    depends: first\n")
	run := dag.Agent()
	run.RunError(t)
	failed := run.Status(th.Context)

	retry := dag.Agent(test.WithDAGRunID(failed.DAGRunID), test.WithAgentOptions(agent.Options{RetryTarget: &failed}))
	retry.Signal(th.Context, os.Interrupt)
	require.NoError(t, retry.Run(th.Context))

	dag.AssertLatestStatus(t, ir.Aborted)
	stopped, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Len(t, stopped.Nodes, 2)
	require.Equal(t, ir.NodeSucceeded, stopped.Nodes[0].Status)
	require.Equal(t, ir.NodeFailed, stopped.Nodes[1].Status)
	require.Equal(t, failed.Nodes[0].StartedAt, stopped.Nodes[0].StartedAt)
	require.Equal(t, failed.WorkingDir, stopped.WorkingDir)
}

// The log of a retry holds the warning that came with its checkpoint, and not
// why the run waited for a worker before.
func TestRetryLogsCheckpointWarning(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: exit 1\n")
	run := dag.Agent()
	run.RunError(t)
	failed := run.Status(th.Context)
	failed.Conditions = []ir.DAGRunCondition{
		ir.NewDAGRunCondition(ir.DAGRunConditionRunnable, ir.DAGRunConditionStatusTrue, "Test", "files may differ", time.Now()),
		ir.NewDAGRunCondition(ir.DAGRunConditionRunnable, ir.DAGRunConditionStatusFalse, "Test", "no worker yet", time.Now()),
	}

	var log bytes.Buffer
	retry := dag.Agent(test.WithDAGRunID(failed.DAGRunID), test.WithAgentOptions(agent.Options{RetryTarget: &failed}))
	require.Error(t, retry.Run(logger.WithLogger(th.Context, logger.NewLogger(logger.WithWriter(&log), logger.WithQuiet()))))

	require.Contains(t, log.String(), "files may differ")
	require.NotContains(t, log.String(), "no worker yet")
}

// A step retry stopped in its startup still owes the steps that it was to run
// again, whatever the run recorded for them.
func TestStopStartupOfStepRetry(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - id: build\n    run: exit 0\n  - id: deploy\n    run: exit 0\n    depends: build\n  - id: notify\n    run: exit 0\n    depends: deploy\n")
	for name, downstream := range map[string]bool{"Step": false, "Downstream": true} {
		t.Run(name, func(t *testing.T) {
			run := dag.Agent()
			run.RunSuccess(t)
			succeeded := run.Status(th.Context)

			retry := dag.Agent(test.WithDAGRunID(succeeded.DAGRunID), test.WithAgentOptions(agent.Options{
				RetryTarget: &succeeded, StepRetry: "deploy", IncludeDownstream: downstream,
			}))
			retry.Signal(th.Context, os.Interrupt)
			require.NoError(t, retry.Run(th.Context))

			stopped, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			require.NoError(t, err)
			require.Equal(t, ir.Aborted, stopped.Status)
			require.Len(t, stopped.Nodes, 3)
			require.Equal(t, ir.NodeSucceeded, stopped.Nodes[0].Status)
			require.Equal(t, ir.NodeNotStarted, stopped.Nodes[1].Status)
			wantNotify := ir.NodeSucceeded
			if downstream {
				wantNotify = ir.NodeNotStarted
			}
			require.Equal(t, wantNotify, stopped.Nodes[2].Status)
		})
	}
}

type rejectedAttempt struct{}

func (rejectedAttempt) Error() string                 { return "attempt rejected" }
func (rejectedAttempt) AttemptRejectedReason() string { return "stale attempt" }

type rejectingStatusPusher struct {
	status   ir.NodeStatus
	rejected chan struct{}
	once     sync.Once
}

func (p *rejectingStatusPusher) Push(_ context.Context, status ir.DAGRunStatus) error {
	if len(status.Nodes) == 0 || status.Nodes[0].Status != p.status {
		return nil
	}
	var err error
	p.once.Do(func() {
		close(p.rejected)
		err = rejectedAttempt{}
	})
	return err
}

// runStatusPusher keeps the run statuses that an agent pushes.
type runStatusPusher struct {
	mu       sync.Mutex
	statuses []ir.Status
}

func (p *runStatusPusher) Push(_ context.Context, status ir.DAGRunStatus) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statuses = append(p.statuses, status.Status)
	return nil
}

// The coordinator takes a run that reports waiting for one whose process
// ended. A resumed run reports it only when it ends, also when a step waits
// from the start.
func TestResumedRunReportsWaitingLast(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)
	dag := th.DAG(t, `type: graph
steps:
  - id: first
    run: exit 0
    approval: {}
  - id: second
    run: exit 0
    approval: {}
  - id: next
    run: exit 0
    depends: [first]
`)
	run := dag.Agent()
	require.NoError(t, run.Run(run.Context))
	waiting := run.Status(th.Context)
	require.Equal(t, ir.Waiting, waiting.Status)
	waiting.Nodes[0].Status = ir.NodeSucceeded

	pusher := &runStatusPusher{}
	resumed := dag.Agent(test.WithAgentOptions(agent.Options{RetryTarget: &waiting, StatusPusher: pusher}))
	require.NoError(t, resumed.Run(resumed.Context))

	require.Greater(t, len(pusher.statuses), 1)
	require.Equal(t, len(pusher.statuses)-1, slices.Index(pusher.statuses, ir.Waiting), "%v", pusher.statuses)
}

// Rejection must not block the consumer that drains runner progress and handlers.
func TestRejectedStatus(t *testing.T) {
	t.Parallel()

	for _, nodeStatus := range []ir.NodeStatus{ir.NodeNotStarted, ir.NodeRunning, ir.NodeSucceeded} {
		t.Run(nodeStatus.String(), func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)
			marker := filepath.Join(t.TempDir(), "exit")
			script := "echo done"
			if nodeStatus == ir.NodeRunning {
				script = test.Sleep(30 * time.Second)
			}
			dag := th.DAG(t, fmt.Sprintf("max_clean_up_time_sec: 5\nsteps:\n  - script: %q\nhandler_on:\n  abort:\n    run: echo abort\n  exit:\n    script: %q\n", script, writeFileCommand(marker, "done")))
			pusher := &rejectingStatusPusher{status: nodeStatus, rejected: make(chan struct{})}
			dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{StatusPusher: pusher}))
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = dagAgent.Run(th.Context)
			}()
			t.Cleanup(func() {
				dagAgent.Signal(th.Context, os.Kill)
				waitForCancel(t, done, agentRunCompletionTimeout())
			})
			waitForCancel(t, pusher.rejected, agentRunStartTimeout())
			waitForCancel(t, done, agentRunCompletionTimeout())
			data, err := os.ReadFile(marker)
			if nodeStatus == ir.NodeNotStarted {
				require.ErrorIs(t, err, os.ErrNotExist, "handler ran before startup completed")
				require.Equal(t, ir.Aborted, dagAgent.Status(th.Context).Status)
				return
			}
			require.NoError(t, err, "exit handler was skipped after rejection")
			require.Equal(t, "done", string(data))
		})
	}
}

func TestStopSharedDeadline(t *testing.T) {
	t.Parallel()

	const budget = 1500 * time.Millisecond
	th := test.Setup(t)
	dir := t.TempDir()
	ready, release := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
	handlerReady, handlerRelease := filepath.Join(dir, "handler-ready"), filepath.Join(dir, "handler-release")
	dag := th.DAG(t, fmt.Sprintf(`
steps:
  - name: probe
    script: %q
    repeat_policy:
      repeat: while
      condition: "true"
      expected: "true"
handler_on:
  exit:
    script: %q
`, signalFileThenWaitScript(ready, release, 50*time.Millisecond), signalFileThenWaitScript(handlerReady, handlerRelease, 50*time.Millisecond)))
	dag.MaxCleanUpTime = budget
	dagAgent := dag.Agent()
	done := make(chan struct{})
	go func() { defer close(done); _ = dagAgent.Run(th.Context) }()
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0600)
		_ = os.WriteFile(handlerRelease, nil, 0600)
		dagAgent.Signal(th.Context, os.Kill)
		waitForCancel(t, done, agentRunCompletionTimeout())
	})
	waitForTestFile(t, ready, agentRunStartTimeout())
	firstStop := make(chan struct{})
	started := time.Now()
	go func() { defer close(firstStop); dagAgent.Signal(th.Context, os.Interrupt) }()
	// Finishing steps releases stop callers without limiting the exit handler.
	// The steps are released a second before the deadline, and the handler
	// is checked a second after it.
	time.Sleep(budget - time.Second)
	require.NoError(t, os.WriteFile(release, nil, 0600))
	waitForTestFile(t, handlerReady, agentRunStartTimeout())
	waitForCancel(t, firstStop, time.Second)
	secondStop := make(chan struct{})
	go func() { defer close(secondStop); dagAgent.Signal(th.Context, os.Interrupt) }()
	waitForCancel(t, secondStop, time.Second)
	time.Sleep(time.Until(started.Add(budget + time.Second)))
	dagAgent.Signal(th.Context, os.Kill)
	select {
	case <-done:
		t.Fatal("step cleanup stopped the exit handler")
	default:
	}
	require.NoError(t, os.WriteFile(handlerRelease, nil, 0600))
	waitForCancel(t, done, agentRunCompletionTimeout())
	dag.AssertLatestStatus(t, ir.Succeeded)
	require.Equal(t, ir.NodeSucceeded, dagAgent.Status(th.Context).OnExit.Status)
}

func TestStopCallerCancellation(t *testing.T) {
	t.Parallel()

	for _, alreadyCanceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("AlreadyCanceled=%t", alreadyCanceled), func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t, test.WithCaptureLoggingOutput())
			dir := t.TempDir()
			ready, release := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
			dag := th.DAG(t, fmt.Sprintf(`
max_clean_up_time_sec: 30
steps:
  - name: probe
    script: %q
    repeat_policy:
      repeat: while
      condition: "true"
      expected: "true"
`, signalFileThenWaitScript(ready, release, 50*time.Millisecond)))
			dagAgent := dag.Agent()
			done := make(chan struct{})
			go func() { defer close(done); _ = dagAgent.Run(th.Context) }()
			t.Cleanup(func() {
				_ = os.WriteFile(release, nil, 0600)
				dagAgent.Signal(th.Context, os.Kill)
				waitForCancel(t, done, agentRunCompletionTimeout())
			})
			waitForTestFile(t, ready, agentRunStartTimeout())
			ctx, cancel := context.WithCancel(th.Context)
			defer cancel()
			if alreadyCanceled {
				cancel()
			}
			stopped := make(chan struct{})
			go func() { defer close(stopped); dagAgent.Signal(ctx, os.Interrupt) }()
			// Only a repetition that runs when the stop arrives keeps its
			// outcome, so the release waits for the stop.
			require.Eventually(t, func() bool {
				return strings.Contains(th.LoggingOutput.String(), "Waiting for repeat node to finish")
			}, agentRunStartTimeout(), 10*time.Millisecond)
			cancel()
			select {
			case <-done:
				t.Fatal("caller cancellation interrupted run cleanup")
			case <-time.After(100 * time.Millisecond):
			}
			require.NoError(t, os.WriteFile(release, nil, 0600))
			waitForCancel(t, done, agentRunCompletionTimeout())
			waitForCancel(t, stopped, 10*time.Second)
			dag.AssertLatestStatus(t, ir.Succeeded)
		})
	}
}

func pwdCommand() string {
	return test.ForOS("pwd", "(Get-Location).Path")
}

type statusContextObserver struct {
	mu sync.Mutex
	// stepStarted closes on the first write with a running node, and
	// snapshotWritten on the second.
	stepStarted       chan struct{}
	snapshotWritten   chan struct{}
	expectedDone      <-chan struct{}
	runningNodeWrites int
	invalidContext    bool
}

func newStatusContextObserver() *statusContextObserver {
	return &statusContextObserver{
		stepStarted:     make(chan struct{}),
		snapshotWritten: make(chan struct{}),
	}
}

func (o *statusContextObserver) observe(ctx context.Context, status ir.DAGRunStatus) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.expectedDone == nil {
		o.expectedDone = ctx.Done()
	}
	if o.expectedDone != ctx.Done() || ctx.Err() != nil {
		o.invalidContext = true
	}

	if status.Status != ir.Running {
		return
	}
	for _, node := range status.Nodes {
		if node.Status != ir.NodeRunning {
			continue
		}
		o.runningNodeWrites++
		switch o.runningNodeWrites {
		case 1:
			close(o.stepStarted)
		case 2:
			close(o.snapshotWritten)
		}
		return
	}
}

func (o *statusContextObserver) observedInvalidContext() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.invalidContext
}

type observedRunStateStore struct {
	runstate.Store
	observer *statusContextObserver
}

func (s *observedRunStateStore) BeginAttempt(
	ctx context.Context,
	req runstate.BeginAttemptRequest,
) (runstate.Attempt, error) {
	attempt, err := s.Store.BeginAttempt(ctx, req)
	if err != nil {
		return nil, err
	}
	return &observedRunStateAttempt{Attempt: attempt, observer: s.observer}, nil
}

type observedRunStateAttempt struct {
	runstate.Attempt
	observer *statusContextObserver
}

func (a *observedRunStateAttempt) RecordStatus(ctx context.Context, status ir.DAGRunStatus) error {
	a.observer.observe(ctx, status)
	return a.Attempt.RecordStatus(ctx, status)
}

type blockedOutputRunStateStore struct {
	runstate.Store
	outputStarted chan struct{}
	releaseOutput chan struct{}
}

func (s *blockedOutputRunStateStore) BeginAttempt(
	ctx context.Context,
	req runstate.BeginAttemptRequest,
) (runstate.Attempt, error) {
	attempt, err := s.Store.BeginAttempt(ctx, req)
	if err != nil {
		return nil, err
	}
	return &blockedOutputRunStateAttempt{
		Attempt:       attempt,
		outputStarted: s.outputStarted,
		releaseOutput: s.releaseOutput,
	}, nil
}

type blockedOutputRunStateAttempt struct {
	runstate.Attempt
	outputStarted     chan struct{}
	releaseOutput     <-chan struct{}
	outputStartedOnce sync.Once
}

func (a *blockedOutputRunStateAttempt) RecordOutputs(ctx context.Context, outputs *ir.DAGRunOutputs) error {
	a.outputStartedOnce.Do(func() { close(a.outputStarted) })
	select {
	case <-a.releaseOutput:
	case <-ctx.Done():
		return ctx.Err()
	}
	return a.Attempt.RecordOutputs(ctx, outputs)
}

func TestAgent_Run(t *testing.T) {
	t.Parallel()

	t.Run("RunDAG", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - run: exit 0
`)
		dagAgent := dag.Agent()

		dag.AssertLatestStatus(t, ir.NotStarted)

		runDone := make(chan error, 1)
		go func() {
			runDone <- dagAgent.Run(th.Context)
		}()

		select {
		case err := <-runDone:
			require.NoError(t, err)
		case <-time.After(agentRunCompletionTimeout()):
			t.Fatalf("timed out waiting for DAG run to finish")
		}

		dag.AssertLatestStatus(t, ir.Succeeded)
	})
	t.Run("DelayedRunningStatusWriteRemainsActiveUntilTerminalStatus", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		releaseFile := filepath.Join(t.TempDir(), "release")
		t.Cleanup(func() {
			_ = os.WriteFile(releaseFile, []byte("done"), 0600)
		})
		dag := th.DAG(t, fmt.Sprintf(`steps:
  - name: wait-until-released
    run: %q
`, waitForFileScript(releaseFile, 10*time.Millisecond)))

		observer := newStatusContextObserver()
		stateStore := &observedRunStateStore{
			Store:    persis.NewRunStateStore(th.DAGRunRepository, nil),
			observer: observer,
		}
		dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{
			RunStateStore:       stateStore,
			SocketServerFactory: fakeSocketServerFactory(nil),
		}))
		snapshot := make(chan time.Time)
		agent.SetRunningStatusSnapshotForTest(dagAgent.Agent, snapshot)

		runDone := make(chan error, 1)
		go func() {
			runDone <- dagAgent.Run(th.Context)
		}()

		select {
		case <-observer.stepStarted:
		case <-time.After(agentRunStartTimeout()):
			require.FailNow(t, "timed out waiting for the step to start")
		}
		// The snapshot fires only once the step runs, so it records a running
		// node however long the runner takes to start the step.
		close(snapshot)
		select {
		case <-observer.snapshotWritten:
		case <-time.After(agentRunStartTimeout()):
			require.FailNow(t, "timed out waiting for delayed running-status write")
		}
		require.NoError(t, os.WriteFile(releaseFile, []byte("done"), 0600))

		select {
		case err := <-runDone:
			require.NoError(t, err)
		case <-time.After(agentRunCompletionTimeout()):
			require.FailNow(t, "timed out waiting for DAG run to finish")
		}

		require.False(t, observer.observedInvalidContext())
		dag.AssertLatestStatus(t, ir.Succeeded)
	})
	for _, tc := range []struct {
		name       string
		runID      string
		command    string
		finalState ir.Status
		wantErr    bool
	}{
		{name: "Success", runID: "outputs-before-completion-success", command: `echo "result"`, finalState: ir.Succeeded},
		{name: "Failure", runID: "outputs-before-completion-failure", command: `echo "result"; exit 1`, finalState: ir.Failed, wantErr: true},
	} {
		t.Run("PersistsOutputsBeforeTerminalStatus/"+tc.name, func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)
			dag := th.DAG(t, fmt.Sprintf(`steps:
  - name: emit
    run: %q
    output: RESULT
`, tc.command))
			outputStarted := make(chan struct{})
			releaseOutput := make(chan struct{})
			var releaseOutputOnce sync.Once
			release := func() { releaseOutputOnce.Do(func() { close(releaseOutput) }) }
			stateStore := &blockedOutputRunStateStore{
				Store:         persis.NewRunStateStore(th.DAGRunRepository, nil),
				outputStarted: outputStarted,
				releaseOutput: releaseOutput,
			}
			dagAgent := dag.Agent(
				test.WithDAGRunID(tc.runID),
				test.WithAgentOptions(agent.Options{
					RunStateStore:       stateStore,
					SocketServerFactory: fakeSocketServerFactory(nil),
				}),
			)

			runDone := make(chan error, 1)
			runExited := make(chan struct{})
			t.Cleanup(func() {
				release()
				select {
				case <-runExited:
				case <-time.After(agentRunCompletionTimeout()):
					t.Error("timed out waiting for DAG run cleanup")
				}
			})
			go func() {
				defer close(runExited)
				runDone <- dagAgent.Run(th.Context)
			}()

			select {
			case <-outputStarted:
			case <-time.After(agentRunCompletionTimeout()):
				t.Fatal("timed out waiting for output write")
			}

			storedAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, tc.runID))
			require.NoError(t, err)
			storedStatus, err := storedAttempt.ReadStatus(th.Context)
			require.NoError(t, err)
			require.Equal(t, ir.Running, storedStatus.Status)
			storedOutputs, err := storedAttempt.ReadOutputs(th.Context)
			require.NoError(t, err)
			require.Nil(t, storedOutputs)

			release()
			select {
			case err := <-runDone:
				if tc.wantErr {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
			case <-time.After(agentRunCompletionTimeout()):
				t.Fatal("timed out waiting for DAG run to finish")
			}

			storedStatus, err = storedAttempt.ReadStatus(th.Context)
			require.NoError(t, err)
			require.Equal(t, tc.finalState, storedStatus.Status)
			storedOutputs, err = storedAttempt.ReadOutputs(th.Context)
			require.NoError(t, err)
			require.NotNil(t, storedOutputs)
			require.Equal(t, dag.Name, storedOutputs.Metadata.DAGName)
			require.Equal(t, tc.runID, storedOutputs.Metadata.DAGRunID)
			require.Equal(t, storedStatus.AttemptID, storedOutputs.Metadata.AttemptID)
			require.Equal(t, storedStatus.Status.String(), storedOutputs.Metadata.Status)
			require.Equal(t, "result", storedOutputs.Outputs["result"])
		})
	}
	t.Run("RecordsTriggerActor", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - action: noop
`)
		dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{
			TriggerActor: "alice",
		}))

		dagAgent.RunSuccess(t)

		status := dagAgent.Status(th.Context)
		require.Equal(t, "alice", status.TriggerActor)
	})
	t.Run("HumanTaskAllowedOnRemoteWorker", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - id: review
    action: human.task
    with:
      prompt: Review the deployment
`)
		dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{WorkerID: "worker-1"}))

		err := dagAgent.Run(th.Context)
		require.NoError(t, err)
		dag.AssertLatestStatus(t, ir.Waiting)
	})
	// A worker gives the namespace of a run, which its coordinator names, to
	// the sandboxes of the run. Without one, as from a coordinator of an older
	// release, a sandboxed step fails before its command, which never runs on
	// the host, and the steps on the host run.
	t.Run("SandboxedStepWithoutNamespaceOnRemoteWorker", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `type: chain
steps:
  - id: host
    run: echo host
  - id: boxed
    sandbox: { image: alpine }
    run: echo boxed
`)
		dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{WorkerID: "worker-1"}))

		dagAgent.RunError(t)
		status := dagAgent.Status(th.Context)
		require.Len(t, status.Nodes, 2)
		host, boxed := status.Nodes[0], status.Nodes[1]
		require.Equal(t, ir.NodeSucceeded, host.Status)
		require.Equal(t, ir.NodeFailed, boxed.Status)
		require.Contains(t, boxed.Error, "on the host of the worker worker-1: the coordinator did not name the namespace of this run")
		require.NotNil(t, boxed.Sandbox)
		require.Empty(t, boxed.Sandbox.Digest, "no sandbox opened")
	})
	t.Run("HumanTaskRejectedInSubDAG", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - id: review
    action: human.task
    with:
      prompt: Review the deployment
`)
		dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{
			RootDAGRun:   ir.NewDAGRunRef("root", "root-run"),
			ParentDAGRun: ir.NewDAGRunRef("parent", "parent-run"),
		}))

		err := dagAgent.Run(th.Context)
		require.ErrorContains(t, err, "cannot run as a sub-DAG")
	})
	t.Run("DeleteOldHistory", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - action: noop
`)
		dagAgent := dag.Agent()

		// Create a history file by running a DAG
		dagAgent.RunSuccess(t)
		dag.AssertDAGRunCount(t, 1)

		// Retention keeps a run whose status file mtime is not before the
		// cutoff. With runs milliseconds apart, coarse Windows timestamps can
		// put the first run's mtime at the cutoff, so age it by an hour.
		past := time.Now().Add(-time.Hour)
		err := filepath.WalkDir(th.Config.Paths.DAGRunsDir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() {
				return os.Chtimes(path, past, past)
			}
			return nil
		})
		require.NoError(t, err)

		// Set the retention days to 0 (delete all history files except the latest one)
		dag.HistRetentionDays = 0

		// Run the DAG again
		dagAgent = dag.Agent()
		dagAgent.RunSuccess(t)

		// Check if only the latest history file exists
		dag.AssertDAGRunCount(t, 1)
	})
	t.Run("DeleteOldHistoryByRuns", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - action: noop
`)

		dag.HistRetentionRuns = 2
		dag.Agent().RunSuccess(t)
		dag.AssertDAGRunCount(t, 1)

		dag.Agent().RunSuccess(t)
		dag.AssertDAGRunCount(t, 2)

		dag.Agent().RunSuccess(t)
		dag.AssertDAGRunCount(t, 2)
	})
	t.Run("AlreadyRunning", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		runDir := t.TempDir()
		startedFile := filepath.Join(runDir, "started")
		releaseFile := filepath.Join(runDir, "release")
		dag := th.DAG(t, fmt.Sprintf(`steps:
  - name: wait-until-released
    run: %q
`, signalFileThenWaitScript(startedFile, releaseFile, 50*time.Millisecond)))
		dagAgent := dag.Agent(test.WithDAGRunID("test-dag-run"))
		runDone := false
		runErr := make(chan error, 1)

		go func() {
			// Run the DAG in the background so that it is running
			runErr <- dagAgent.Run(dagAgent.Context)
		}()
		t.Cleanup(func() {
			if runDone {
				return
			}
			_ = os.WriteFile(releaseFile, []byte("cleanup"), 0600)
			select {
			case <-runErr:
			case <-time.After(agentRunCompletionTimeout()):
				dagAgent.Abort()
			}
		})

		require.Eventually(t, func() bool {
			if _, err := os.Stat(startedFile); err != nil {
				if !os.IsNotExist(err) {
					require.NoError(t, err, "failed to stat started marker")
				}
				return false
			}
			return th.DAGRunMgr.IsRunning(context.Background(), dag.DAG, "test-dag-run")
		}, agentRunStartTimeout(), 50*time.Millisecond, "DAG should be running after the blocking step starts")

		alreadyRunningAgent := dag.Agent(test.WithDAGRunID("test-dag-run"))
		err := alreadyRunningAgent.Run(alreadyRunningAgent.Context)
		require.ErrorContains(t, err, "already running")

		require.NoError(t, os.WriteFile(releaseFile, []byte("ok"), 0600))

		// Wait for the DAG to finish
		select {
		case err := <-runErr:
			runDone = true
			require.NoError(t, err, "failed to run agent")
		case <-time.After(agentRunCompletionTimeout()):
			require.Fail(t, "DAG did not finish after release")
		}

		status := dagAgent.Status(context.Background())
		st := status.Status
		require.Equal(t, ir.Succeeded.String(), st.String(), "expected status %q, got %q", ir.Succeeded, st)
		for _, node := range status.Nodes {
			if node.Status == ir.NodeSkipped || node.Status == ir.NodeSucceeded {
				continue
			}
			t.Errorf("expected node %q to be in success state, got %q", node.Step.Name, node.Status.String())
		}
	})
	t.Run("RejectsAlreadyExecutedAttempt", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - run: exit 0
`)
		runID := "duplicate-attempt-run"
		prepared, err := th.DAGRunRepository.CreateAttempt(
			th.Context, dag.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{},
		)
		require.NoError(t, err)
		require.NoError(t, prepared.Open(th.Context))
		recorded := ir.NewStatusBuilder(dag.DAG).Create(
			runID, ir.Failed, 0, time.Now(), ir.WithAttemptID(prepared.ID()),
		)
		require.NoError(t, prepared.Write(th.Context, recorded))
		require.NoError(t, prepared.Close(th.Context))

		// The same attempt must not be executed again, and its recorded
		// status must survive; a re-run of `exit 0` would record success.
		dagAgent := dag.Agent(
			test.WithDAGRunID(runID),
			test.WithAgentOptions(agent.Options{
				RunStateStore: persis.NewRunStateStore(th.DAGRunRepository, prepared),
			}),
		)
		err = dagAgent.Run(th.Context)
		require.ErrorIs(t, err, dagrun.ErrDAGRunAlreadyExists)
		dag.AssertLatestStatus(t, ir.Failed)
	})
	t.Run("ResumesQueuedAttempt", func(t *testing.T) {
		t.Parallel()
		// Queue dispatch and seeded step selections persist a queued status
		// before the agent resumes the attempt, so reopening the attempt file
		// must not be rejected as a duplicate.
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - action: noop
`)
		runID := "queued-attempt-run"
		prepared, err := th.DAGRunRepository.CreateAttempt(
			th.Context, dag.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{},
		)
		require.NoError(t, err)
		require.NoError(t, prepared.Open(th.Context))
		queued := ir.NewStatusBuilder(dag.DAG).Create(
			runID, ir.Queued, 0, time.Time{}, ir.WithAttemptID(prepared.ID()),
		)
		require.NoError(t, prepared.Write(th.Context, queued))
		require.NoError(t, prepared.Close(th.Context))

		dagAgent := dag.Agent(
			test.WithDAGRunID(runID),
			test.WithAgentOptions(agent.Options{
				RunStateStore: persis.NewRunStateStore(th.DAGRunRepository, prepared),
			}),
		)
		dagAgent.RunSuccess(t)
		dag.AssertLatestStatus(t, ir.Succeeded)
	})
	t.Run("PreConditionNotMet", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, fmt.Sprintf(`steps:
  - %q
  - %q
`, "exit 0", "exit 0"))

		// Set a precondition that always fails
		dag.Preconditions = []*ir.Condition{
			{Condition: "1", Expected: "0"},
		}

		dagAgent := dag.Agent()
		dagAgent.RunCancel(t)

		// Check if all nodes are not executed
		dagRunStatus := dagAgent.Status(th.Context)
		require.Equal(t, ir.Aborted.String(), dagRunStatus.Status.String())
		require.Equal(t, ir.NodeNotStarted.String(), dagRunStatus.Nodes[0].Status.String())
		require.Equal(t, ir.NodeNotStarted.String(), dagRunStatus.Nodes[1].Status.String())
	})
	t.Run("FinishWithError", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		errDAG := th.DAG(t, fmt.Sprintf(`steps:
  - run: %q
`, "exit 1"))
		dagAgent := errDAG.Agent()
		dagAgent.RunError(t)

		// Check if the status is saved correctly
		require.Equal(t, ir.Failed, dagAgent.Status(th.Context).Status)
	})
	t.Run("WorkDirSnapshotFailureFailsSuccessfulRun", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - action: noop
`)
		runID := "snapshot-failure"
		snapshotErr := errors.New("snapshot unavailable")
		workDirs := &failingWorkDirStore{dir: t.TempDir(), snapshotErr: snapshotErr}
		repository := persis.NewDAGRunRepository(
			filedagrun.NewStore(th.Config.Paths.DAGRunsDir),
			workDirs,
			persis.DAGRunRepositoryOptions{},
		)
		dagAgent := dag.Agent(
			test.WithDAGRunID(runID),
			test.WithAgentOptions(agent.Options{
				RunStateStore:       persis.NewRunStateStore(repository, nil),
				SocketServerFactory: fakeSocketServerFactory(nil),
			}),
		)

		err := dagAgent.Run(th.Context)
		require.ErrorIs(t, err, snapshotErr)
		attempt, findErr := repository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, runID))
		require.NoError(t, findErr)
		status, readErr := attempt.ReadStatus(th.Context)
		require.NoError(t, readErr)
		require.Equal(t, ir.Failed, status.Status)
		require.ErrorContains(t, errors.New(status.Error), "snapshot DAG-run work directory")
		require.Equal(t, 1, workDirs.snapshotCalls)
	})
	t.Run("InitFailurePersistsFinishedAt", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(blockingFile, []byte("x"), 0600))

		dag := th.DAG(t, fmt.Sprintf(`working_dir: %q
steps:
  - run: echo hi
`, blockingFile+string(os.PathSeparator)+"subdir"))
		dagAgent := dag.Agent()

		err := dagAgent.Run(th.Context)
		require.ErrorContains(t, err, "failed to create working directory")

		latest, readErr := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, readErr)
		require.Equal(t, ir.Failed, latest.Status)
		require.NotEmpty(t, latest.FinishedAt)
	})
	t.Run("UnsupportedSocketTransportContinuesRun", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - action: noop
`)
		dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{
			SocketServerFactory: fakeSocketServerFactory(
				fmt.Errorf("%w: synthetic unsupported transport", sock.ErrUnsupported),
			),
		}))

		dagAgent.RunSuccess(t)
		dag.AssertLatestStatus(t, ir.Succeeded)
	})
	t.Run("SocketStartupFailureRemainsFatal", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `steps:
  - run: exit 0
`)
		dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{
			SocketServerFactory: fakeSocketServerFactory(errors.New("synthetic bind failure")),
		}))

		err := dagAgent.Run(th.Context)
		require.ErrorContains(t, err, "failed to start the unix socket server")
		require.ErrorContains(t, err, "synthetic bind failure")
	})
	t.Run("FailureHandlerRunsInlineWithoutDAGAutoRetry", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		marker := filepath.Join(t.TempDir(), "failure-marker")
		dag := th.DAG(t, fmt.Sprintf(`retry_policy:
  limit: 0
handler_on:
  failure:
    run: %q
steps:
  - %q
`, writeFileCommand(marker, "failed"), "exit 1"))
		dagAgent := dag.Agent()
		dagAgent.RunError(t)

		status := dagAgent.Status(th.Context)
		require.Equal(t, ir.Failed, status.Status)
		require.NotNil(t, status.OnFailure)
		require.Equal(t, ir.NodeSucceeded, status.OnFailure.Status)
		require.NotEmpty(t, status.StartedAt)
		require.NotEmpty(t, status.FinishedAt)

		data, err := os.ReadFile(marker)
		require.NoError(t, err)
		require.Equal(t, "failed", string(data))
	})
	t.Run("FailureHandlerSkipsRootDAGPendingAutoRetry", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		marker := filepath.Join(t.TempDir(), "failure-marker")
		dag := th.DAG(t, fmt.Sprintf(`retry_policy:
  limit: 1
handler_on:
  failure:
    run: %q
steps:
  - %q
`, writeFileCommand(marker, "failed"), "exit 1"))
		dagAgent := dag.Agent()
		dagAgent.RunError(t)

		status := dagAgent.Status(th.Context)
		require.Equal(t, ir.Failed, status.Status)
		require.NotNil(t, status.OnFailure)
		require.Equal(t, ir.NodeNotStarted, status.OnFailure.Status)

		_, err := os.Stat(marker)
		require.ErrorIs(t, err, os.ErrNotExist)
	})
	t.Run("FinishWithTimeout", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		timeoutDAG := th.DAG(t, fmt.Sprintf(`steps:
  - %q
  - %q
`, test.Sleep(100*time.Millisecond), test.Sleep(30*time.Second)))
		timeoutDAG.Timeout = 500 * time.Millisecond
		dagAgent := timeoutDAG.Agent()
		dagAgent.RunError(t)

		// Check if the status is saved correctly
		require.Equal(t, ir.Failed, dagAgent.Status(th.Context).Status)
	})
	t.Run("ReceiveSignal", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		releaseFile := filepath.Join(t.TempDir(), "release")
		dagRunID := "test-dag-run-receive-signal"
		t.Cleanup(func() {
			_ = os.WriteFile(releaseFile, []byte("ok"), 0600)
		})
		dag := th.DAG(t, fmt.Sprintf(`steps:
  - %q
`, waitForFileScript(releaseFile, 50*time.Millisecond)))
		dagAgent := dag.Agent(test.WithDAGRunID(dagRunID))
		done := make(chan struct{})

		go func() {
			defer close(done)
			dagAgent.RunCancel(t)
		}()

		require.Eventually(t, func() bool {
			status, err := th.DAGRunMgr.GetCurrentStatus(context.Background(), dag.DAG, dagRunID)
			if err != nil || status == nil || status.Status != ir.Running {
				return false
			}
			return th.DAGRunMgr.IsRunning(context.Background(), dag.DAG, dagRunID)
		}, 2*time.Minute, 250*time.Millisecond, "expected DAG to reach running state before abort")

		// send a signal to cancel the DAG
		dagAgent.Abort()

		waitForCancel(t, done, 30*time.Second)

		// wait for the DAG to be canceled
		dag.AssertLatestStatus(t, ir.Aborted)
	})
	// A worker stops a run by cancelling its context. A step that returns as
	// soon as the context ends must still end aborted, not failed.
	t.Run("ContextCancelAborts", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		executorType, started := registerContextBoundExecutor(t)
		dag := th.DAG(t, `steps:
  - name: wait
    action: noop
`)
		dag.Steps[0].ExecutorConfig = ir.ExecutorConfig{Type: executorType}
		dagAgent := dag.Agent()
		ctx, cancel := context.WithCancel(dagAgent.Context)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = dagAgent.Run(ctx)
		}()

		waitForCancel(t, started, agentRunStartTimeout())
		cancel()
		waitForCancel(t, done, agentRunCompletionTimeout())

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Aborted, status.Status)
		require.Equal(t, ir.NodeAborted, status.Nodes[0].Status)
	})
	// A stop does not end a handler, so the handlers run after a cancel.
	t.Run("ContextCancelRunsHandlers", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		executorType, started := registerContextBoundExecutor(t)
		dag := th.DAG(t, `steps:
  - name: wait
    action: noop
handler_on:
  abort:
    run: echo aborted
  exit:
    run: echo exit
`)
		dag.Steps[0].ExecutorConfig = ir.ExecutorConfig{Type: executorType}
		dagAgent := dag.Agent()
		ctx, cancel := context.WithCancel(dagAgent.Context)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = dagAgent.Run(ctx)
		}()

		waitForCancel(t, started, agentRunStartTimeout())
		cancel()
		waitForCancel(t, done, agentRunCompletionTimeout())

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Aborted, status.Status)
		require.Equal(t, ir.NodeAborted, status.Nodes[0].Status)
		require.Equal(t, ir.NodeSucceeded, status.OnAbort.Status, status.OnAbort.Error)
		require.Equal(t, ir.NodeSucceeded, status.OnExit.Status, status.OnExit.Error)
	})
	// The handler that already runs goes on after a stop, and ends once the
	// context given to WithEndHandlers does, also after a stop.
	for _, end := range []bool{false, true} {
		t.Run(fmt.Sprintf("ContextCancelDuringHandler/EndHandlers=%t", end), func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)
			executorType := "test-" + strings.ReplaceAll(t.Name(), "/", "-")
			started, release := make(chan struct{}), make(chan struct{})
			runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
				return contextGatedExecutor{gatedExecutor{running: started, gate: release}}, nil
			}, nil, registry.ExecutorCapabilities{})
			t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
			dag := th.DAG(t, `steps:
  - name: work
    action: noop
handler_on:
  exit:
    action: noop
`)
			dag.HandlerOn.Exit.ExecutorConfig = ir.ExecutorConfig{Type: executorType}
			dagAgent := dag.Agent()
			endCtx, endHandlers := context.WithCancel(context.Background())
			defer endHandlers()
			ctx, cancel := context.WithCancel(agent.WithEndHandlers(dagAgent.Context, endCtx))
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = dagAgent.Run(ctx)
			}()

			waitForCancel(t, started, agentRunStartTimeout())
			cancel()
			want := ir.NodeSucceeded
			if end {
				want = ir.NodeFailed
				endHandlers()
			} else {
				select {
				case <-done:
					require.FailNow(t, "the stop ended the handler")
				case <-time.After(200 * time.Millisecond):
				}
				close(release)
			}
			waitForCancel(t, done, agentRunCompletionTimeout())

			status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			require.NoError(t, err)
			require.Equal(t, want, status.OnExit.Status, status.OnExit.Error)
		})
	}
	// The context's deadline timer can fire before the steps' context, which
	// carries the same deadline, ends. The run must still end aborted on the
	// deadline and report it.
	t.Run("ContextDeadlineAborts", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		executorType, started := registerContextBoundExecutor(t)
		dag := th.DAG(t, `steps:
  - name: wait
    action: noop
`)
		dag.Steps[0].ExecutorConfig = ir.ExecutorConfig{Type: executorType}
		dagAgent := dag.Agent()
		ctx := newEarlyDeadlineContext(dagAgent.Context, time.Now().Add(time.Minute))
		defer ctx.expire()
		done := make(chan error, 1)
		go func() { done <- dagAgent.Run(ctx) }()

		waitForCancel(t, started, agentRunStartTimeout())
		ctx.expire()
		select {
		case err := <-done:
			require.ErrorIs(t, err, context.DeadlineExceeded)
		case <-time.After(agentRunCompletionTimeout()):
			require.FailNow(t, "timed out waiting for the run to end")
		}
		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Aborted, status.Status)
	})
	// The steps' context, with a timer of its own for the run's deadline,
	// can end the steps before the run's context ends and stops the run. The
	// run still ends aborted on the deadline, without the failure handler.
	t.Run("StepsDeadlineAborts", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		executorType, _ := registerContextBoundExecutor(t)
		dag := th.DAG(t, `steps:
  - name: wait
    action: noop
handler_on:
  failure:
    action: noop
`)
		dag.Steps[0].ExecutorConfig = ir.ExecutorConfig{Type: executorType}
		dagAgent := dag.Agent()
		ctx := newEarlyDeadlineContext(dagAgent.Context, time.Now().Add(200*time.Millisecond))
		defer ctx.expire()
		done := make(chan error, 1)
		go func() { done <- dagAgent.Run(ctx) }()

		select {
		case err := <-done:
			require.ErrorIs(t, err, context.DeadlineExceeded)
		case <-time.After(agentRunCompletionTimeout()):
			require.FailNow(t, "timed out waiting for the run to end")
		}
		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Aborted, status.Status)
		require.Equal(t, ir.NodeNotStarted, status.OnFailure.Status)
	})
	// A run stopped before its deadline is not reported as ended by the
	// deadline, even when the deadline passes while its abort handler runs.
	// A run stopped before its deadline, by hand or by an unmet
	// precondition, is not reported as ended by the deadline, even when the
	// deadline passes while its abort handler runs.
	for _, tc := range []struct {
		name string
		yaml string
		stop bool
	}{
		{name: "StopBeforeDeadlineIsNotDeadline", yaml: "steps:\n  - name: wait\n    action: noop\nhandler_on:\n  abort:\n    action: noop\n", stop: true},
		{name: "PreconditionAbortIsNotDeadline", yaml: "preconditions:\n  - condition: \"0\"\n    expected: \"1\"\nsteps:\n  - name: wait\n    action: noop\nhandler_on:\n  abort:\n    action: noop\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)
			executorType, started := registerContextBoundExecutor(t)
			handlerType := "test-gated-" + t.Name()
			handlerRunning, gate := make(chan struct{}), make(chan struct{})
			runtimeexec.RegisterExecutor(handlerType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
				return gatedExecutor{running: handlerRunning, gate: gate}, nil
			}, nil, registry.ExecutorCapabilities{})
			t.Cleanup(func() { runtimeexec.UnregisterExecutor(handlerType) })
			dag := th.DAG(t, tc.yaml)
			dag.Steps[0].ExecutorConfig = ir.ExecutorConfig{Type: executorType}
			dag.HandlerOn.Abort.ExecutorConfig = ir.ExecutorConfig{Type: handlerType}
			dagAgent := dag.Agent()
			ctx := newEarlyDeadlineContext(dagAgent.Context, time.Now().Add(time.Minute))
			defer ctx.expire()
			done := make(chan error, 1)
			go func() { done <- dagAgent.Run(ctx) }()

			if tc.stop {
				waitForCancel(t, started, agentRunStartTimeout())
				go dagAgent.Signal(th.Context, syscall.SIGTERM)
			}
			waitForCancel(t, handlerRunning, agentRunCompletionTimeout())
			ctx.expire()
			close(gate)
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(agentRunCompletionTimeout()):
				require.FailNow(t, "timed out waiting for the run to end")
			}
			status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			require.NoError(t, err)
			require.Equal(t, ir.Aborted, status.Status)
		})
	}
	t.Run("ExitHandler", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, `handler_on:
  exit:
    action: noop
steps:
  - action: noop
  - action: noop
`)
		dagAgent := dag.Agent()
		dagAgent.RunSuccess(t)

		// Check if the DAG is executed successfully
		dagRunStatus := dagAgent.Status(th.Context)
		require.Equal(t, ir.Succeeded.String(), dagRunStatus.Status.String())
		for _, s := range dagRunStatus.Nodes {
			require.Equal(t, ir.NodeSucceeded.String(), s.Status.String())
		}

		// Check if the exit handler is executed
		require.Equal(t, ir.NodeSucceeded.String(), dagRunStatus.OnExit.Status.String())
	})
}

// Two subtests set the process environment or working directory, so the test
// stays serial. They finish before the parallel subtests resume.
func TestAgent_WorkingDirExpansion(t *testing.T) {
	t.Run("WorkingDirWithEnvVar", func(t *testing.T) {
		th := test.Setup(t)
		// Set up a temp directory and env var
		tempDir := t.TempDir()
		t.Setenv("TEST_WORK_DIR", tempDir)

		// Create DAG with WorkingDir using env var
		dag := th.DAG(t, `working_dir: $TEST_WORK_DIR
steps:
  - name: check-pwd
    run: `+pwdCommand()+`
`)
		dagAgent := dag.Agent()
		dagAgent.RunSuccess(t)

		// Verify the DAG ran successfully
		dagRunStatus := dagAgent.Status(th.Context)
		require.Equal(t, ir.Succeeded.String(), dagRunStatus.Status.String())
	})

	t.Run("WorkingDirWithDAGEnvVar", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		tempDir := t.TempDir()
		origWD, err := os.Getwd()
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = os.Chdir(origWD)
		})

		// Create DAG with WorkingDir using DAG-defined env var
		dag := th.DAG(t, `env:
  - CUSTOM_DIR=`+tempDir+`
working_dir: $CUSTOM_DIR
steps:
  - name: check-pwd
    run: `+pwdCommand()+`
`)
		dagAgent := dag.Agent()
		dagAgent.RunSuccess(t)

		// Verify the DAG ran successfully
		dagRunStatus := dagAgent.Status(th.Context)
		require.Equal(t, ir.Succeeded.String(), dagRunStatus.Status.String())
	})

	t.Run("WorkingDirWithTildeExpansion", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		// Create DAG with WorkingDir using tilde
		dag := th.DAG(t, `working_dir: ~
steps:
  - name: check-pwd
    run: `+pwdCommand()+`
`)
		dagAgent := dag.Agent()
		dagAgent.RunSuccess(t)

		// Verify the DAG ran successfully
		dagRunStatus := dagAgent.Status(th.Context)
		require.Equal(t, ir.Succeeded.String(), dagRunStatus.Status.String())
	})

	t.Run("WorkingDirWithParamReference", func(t *testing.T) {
		th := test.Setup(t)
		workDir := t.TempDir()
		launchDir := t.TempDir()
		origWD, err := os.Getwd()
		require.NoError(t, err)
		require.NoError(t, os.Chdir(launchDir))
		t.Cleanup(func() {
			_ = os.Chdir(origWD)
		})

		dag := th.DAG(t, `working_dir: ${params.workspace}
params:
  workspace: `+workDir+`
steps:
  - name: check-pwd
    run: `+pwdCommand()+`
`)
		dagAgent := dag.Agent()
		dagAgent.RunSuccess(t)

		// The run must not create a directory named after the reference.
		require.NoDirExists(t, filepath.Join(launchDir, "${params.workspace}"))
	})
}

func TestAgent_DryRun(t *testing.T) {
	t.Parallel()

	t.Run("DryRun", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		dag := th.DAG(t, fmt.Sprintf(`steps:
  - %q
`, "exit 0"))
		dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{Dry: true}))

		dagAgent.RunSuccess(t)

		curStatus := dagAgent.Status(th.Context)
		require.Equal(t, ir.Succeeded, curStatus.Status)

		// Check if the status is not saved
		dag.AssertDAGRunCount(t, 0)
	})
}

// A retry goes to the control log of the run, and the socket is only the bell:
// a run whose socket is lost finds the retry at its next look. A stop wins, also
// when only the store holds it, over a retry that has not started.
func TestRerunThroughDoor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	for _, mode := range []string{"after-stop", "queued-stop", "lost-bell", "recover"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(server.Context)
			defer cancel()
			dir := t.TempDir()
			limit := 2
			if mode == "queued-stop" {
				limit = 1 // C takes the only slot when B fails.
			}
			dag := server.DAG(t, fmt.Sprintf(`name: retry-%s
type: graph
working_dir: %q
max_active_steps: %d
steps:
  - name: B
    run: |
      echo B >> count
      test -f fixed || exit 1
  - name: C
    run: |
      touch started
      while [ ! -f release ]; do sleep 0.05; done
`, mode, dir, limit))
			ref := ir.NewDAGRunRef(dag.Name, mode)
			factory := func(addr string, handler sock.HTTPHandlerFunc) (agent.SocketServer, error) {
				return sock.NewServer(addr, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/stop" || (mode == "lost-bell" && r.URL.Path == rt.CommandsPath) {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					handler(w, r)
				})
			}
			a := dag.Agent(test.WithDAGRunID(mode), test.WithAgentOptions(agent.Options{SocketServerFactory: factory}))
			poll := time.Hour // Only the bell makes the run look at its log.
			if mode == "lost-bell" {
				poll = 50 * time.Millisecond
			}
			agent.SetCancelRequestPollForTest(a.Agent, poll)
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx) }()
			waitForTestFile(t, filepath.Join(dir, "started"), agentRunStartTimeout())
			attempt, err := server.DAGRunRepository.FindAttempt(ctx, ref)
			require.NoError(t, err)
			handle, err := server.ProcRepository.Acquire(ctx, dag.ProcGroup(), proc.ProcMeta{
				StartedAt: time.Now().Unix(), Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(),
				RootName: ref.Name, RootDAGRunID: ref.ID,
			})
			require.NoError(t, err)
			defer func() { _ = handle.Stop(ctx) }()
			saved := func() *ir.DAGRunStatus {
				status, err := attempt.ReadStatus(ctx)
				require.NoError(t, err)
				return status
			}
			require.Eventually(t, func() bool {
				nodes := saved().Nodes
				return nodes[0].Status == ir.NodeFailed && nodes[1].Status == ir.NodeRunning
			}, agentRunStartTimeout(), 10*time.Millisecond)

			touch := func(name string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600))
			}
			touch("fixed")
			step, failure := "B", saved().FailureID(saved().Nodes[0])
			retry := func(want int) string {
				return server.Client().Post("/api/v1/dag-runs/"+ref.Name+"/"+ref.ID+"/retry",
					api.RetryDAGRunJSONRequestBody{DagRunId: ref.ID, StepName: &step, FailureId: &failure},
				).ExpectStatus(want).Send(t).Body
			}
			stop := func() { require.NoError(t, server.DAGRunMgr.Stop(ctx, dag.DAG, ref.ID)) }

			want, runs := ir.Succeeded, "B\nB\n"
			switch mode {
			case "after-stop":
				stop()
				// The bell brings the stop first. C can end before the answer.
				require.Regexp(t, "The run is stopping|All steps of the run have ended", retry(http.StatusConflict))
				want, runs = ir.Aborted, "B\n"
			case "queued-stop":
				retry(http.StatusOK)
				require.True(t, saved().Nodes[0].RetryQueued)
				require.Contains(t, retry(http.StatusConflict), "The step already waits to run again.")
				stop()
				touch("release")
				want, runs = ir.Aborted, "B\n"
			case "lost-bell", "recover":
				if mode == "recover" {
					// The current definition decides whether anything may run.
					source, err := os.ReadFile(dag.SourceFile)
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(dag.SourceFile, append([]byte("disabled: true\n"), source...), 0600))
					retry(http.StatusConflict)
					require.NoError(t, os.WriteFile(dag.SourceFile, source, 0600))
				}
				retry(http.StatusOK)
				require.Eventually(t, func() bool {
					nodes := saved().Nodes
					return nodes[0].Status == ir.NodeSucceeded && nodes[1].Status == ir.NodeRunning
				}, agentRunStartTimeout(), 10*time.Millisecond)
				require.Contains(t, retry(http.StatusConflict), "This failure was already retried.")
				touch("release")
			}
			select {
			case runErr := <-done:
				require.Equal(t, want == ir.Succeeded, runErr == nil, "%v", runErr)
			case <-time.After(agentRunStartTimeout()):
				t.Fatal("run did not end")
			}
			final := saved()
			require.Equal(t, attempt.ID(), final.AttemptID)
			require.Equal(t, want, final.Status)
			if want == ir.Aborted {
				require.Equal(t, ir.NodeFailed, final.Nodes[0].Status)
				require.Contains(t, final.Nodes[0].Error, "exit status 1")
			}
			count, err := os.ReadFile(filepath.Join(dir, "count"))
			require.NoError(t, err)
			require.Equal(t, runs, string(count))
		})
	}
}

// A run finds a stop on its own when nothing reaches its socket: a command,
// and the abort flag that older versions leave.
func TestStopWithoutSocket(t *testing.T) {
	t.Parallel()

	command, err := dagrun.NewStopCommand(time.Now())
	require.NoError(t, err)
	for _, tc := range []struct {
		name    string
		stop    func(context.Context, *persis.DAGRunRepository, dagrun.Attempt) error
		answers []ir.CommandAnswer
	}{
		{
			name: "Command",
			stop: func(ctx context.Context, repository *persis.DAGRunRepository, attempt dagrun.Attempt) error {
				_, err := repository.SubmitCommand(ctx, attempt, command, func() error { return nil })
				return err
			},
			answers: []ir.CommandAnswer{{ID: command.ID, Verdict: ir.CommandApplied}},
		},
		{
			name: "AbortFlag",
			stop: func(ctx context.Context, _ *persis.DAGRunRepository, attempt dagrun.Attempt) error {
				return attempt.Abort(ctx)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)
			runDir := t.TempDir()
			startedFile := filepath.Join(runDir, "started")
			releaseFile := filepath.Join(runDir, "release")
			dagRunID := "test-dag-run-no-socket-stop"
			t.Cleanup(func() {
				_ = os.WriteFile(releaseFile, []byte("cleanup"), 0600)
			})
			dag := th.DAG(t, fmt.Sprintf(`steps:
  - run: %q
`, signalFileThenWaitScript(startedFile, releaseFile, 50*time.Millisecond)))
			dagAgent := dag.Agent(
				test.WithDAGRunID(dagRunID),
				test.WithAgentOptions(agent.Options{
					SocketServerFactory: fakeSocketServerFactory(
						fmt.Errorf("%w: synthetic unsupported transport", sock.ErrUnsupported),
					),
				}),
			)
			agent.SetCancelRequestPollForTest(dagAgent.Agent, 50*time.Millisecond)
			runErr := make(chan error, 1)
			go func() {
				runErr <- dagAgent.Run(th.Context)
			}()

			waitForTestFile(t, startedFile, 2*time.Minute)
			attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, dagRunID))
			require.NoError(t, err)
			require.NoError(t, tc.stop(th.Context, th.DAGRunRepository, attempt))

			select {
			case err := <-runErr:
				require.NoError(t, err)
			case <-time.After(30 * time.Second):
				require.FailNow(t, "timed out waiting for the DAG run to stop")
			}
			status, err := attempt.ReadStatus(th.Context)
			require.NoError(t, err)
			require.Equal(t, ir.Aborted, status.Status)
			require.Equal(t, tc.answers, status.Answers)
		})
	}
}

// stalledAttempt never finishes a write that stalls picks before release is
// closed, as on a stalled disk.
type stalledAttempt struct {
	dagrun.Attempt
	stalls  func(ir.DAGRunStatus) bool
	stalled chan struct{}
	release chan struct{}
}

func (a stalledAttempt) ControlLog() dagrun.ControlLog {
	return a.Attempt.(interface{ ControlLog() dagrun.ControlLog }).ControlLog()
}

func (a stalledAttempt) Write(ctx context.Context, status ir.DAGRunStatus) error {
	if a.stalls(status) {
		select {
		case <-a.release:
		default:
			close(a.stalled)
			<-a.release
		}
	}
	return a.Attempt.Write(ctx, status)
}

// A stop reaches the steps while a write of the status is stalled, through the
// socket and through the abort flag, also when that write saves the answer to a
// command.
func TestStopDuringStalledWrite(t *testing.T) {
	abort := func(t *testing.T, a *test.Agent, attempt dagrun.Attempt) {
		require.NoError(t, attempt.Abort(a.Context))
	}
	for _, tc := range []struct {
		name      string
		answering bool
		stop      func(*testing.T, *test.Agent, dagrun.Attempt)
	}{
		{
			name: "Socket",
			stop: func(t *testing.T, a *test.Agent, _ dagrun.Attempt) {
				replied := make(chan struct{})
				go func() {
					defer close(replied)
					a.HandleHTTP(a.Context)(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/stop", nil))
				}()
				select {
				case <-replied:
				case <-time.After(10 * time.Second):
					t.Error("the stop request got no reply")
				}
			},
		},
		{name: "AbortFlag", stop: abort},
		{name: "AbortFlagDuringAnswer", answering: true, stop: abort},
	} {
		t.Run(tc.name, func(t *testing.T) {
			th := test.Setup(t)
			longType, started := registerContextBoundExecutor(t)
			shortType := longType + "-short"
			runtimeexec.RegisterExecutor(shortType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
				return &gatedExecutor{running: make(chan struct{}), gate: started}, nil
			}, nil, registry.ExecutorCapabilities{})
			t.Cleanup(func() { runtimeexec.UnregisterExecutor(shortType) })
			dag := th.DAG(t, "steps:\n  - run: echo replaced\n")
			dag.Type = ir.TypeGraph
			dag.Steps = []ir.Step{
				{Name: "long", ExecutorConfig: ir.ExecutorConfig{Type: longType}},
				{Name: "short", ExecutorConfig: ir.ExecutorConfig{Type: shortType}},
			}

			const id = "stalled-write"
			created, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), id, persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			shortEnded := func(status ir.DAGRunStatus) bool {
				short, err := status.NodeByName("short")
				return err == nil && short.Status == ir.NodeSucceeded
			}
			attempt := stalledAttempt{Attempt: created, stalls: shortEnded, stalled: make(chan struct{}), release: make(chan struct{})}
			if tc.answering {
				attempt.stalls = func(status ir.DAGRunStatus) bool { return len(status.Answers) > 0 }
			}
			a := dag.Agent(test.WithDAGRunID(id), test.WithAgentOptions(agent.Options{
				RunStateStore: persis.NewRunStateStore(th.DAGRunRepository, attempt),
			}))
			agent.SetCancelRequestPollForTest(a.Agent, 10*time.Millisecond)
			done := make(chan error, 1)
			go func() { done <- a.Run(th.Context) }()
			release := sync.OnceFunc(func() { close(attempt.release) })
			defer release()

			if tc.answering {
				require.Eventually(t, func() bool {
					status, err := attempt.ReadStatus(th.Context)
					return err == nil && shortEnded(*status)
				}, agentRunStartTimeout(), 10*time.Millisecond)
				command, err := dagrun.NewRerunCommand(dagrun.Target{Step: "short", Failure: "none"}, dagrun.RerunOptions{}, "", time.Now())
				require.NoError(t, err)
				require.NoError(t, attempt.ControlLog().Append(command))
			}
			select {
			case <-attempt.stalled:
			case err := <-done:
				require.FailNow(t, "the run ended early", "%v", err)
			}
			tc.stop(t, a, attempt)
			require.Eventually(t, func() bool {
				status := a.Status(th.Context)
				long, err := status.NodeByName("long")
				return err == nil && long.Status == ir.NodeAborted
			}, 10*time.Second, 10*time.Millisecond, "the stop did not reach the step")

			release()
			require.NoError(t, <-done)
			dag.AssertLatestStatus(t, ir.Aborted)
		})
	}
}

// receiptSteps runs each step with the function of its name. The turn of each step
// leaves a receipt, and settle runs once, when it is settled.
type receiptSteps struct {
	run    map[string]func(context.Context) error
	settle func(step string)
}

func (s receiptSteps) Executor(_ context.Context, step ir.Step) (runtimeexec.Executor, bool) {
	return &receiptExecutor{step: step.Name, steps: s}, true
}

type receiptExecutor struct {
	step  string
	steps receiptSteps
	once  sync.Once
}

func (*receiptExecutor) SetStdout(io.Writer) {}

func (*receiptExecutor) SetStderr(io.Writer) {}

func (*receiptExecutor) Kill(os.Signal) error { return nil }

func (e *receiptExecutor) Run(ctx context.Context) error { return e.steps.run[e.step](ctx) }

func (e *receiptExecutor) SettleTurnReceipt(context.Context) error {
	e.once.Do(func() { e.steps.settle(e.step) })
	return nil
}

// writtenAttempt keeps the last status that it wrote, and fails each write of a
// run that ended with endErr, if set.
type writtenAttempt struct {
	dagrun.Attempt
	endErr error
	last   *atomic.Pointer[ir.DAGRunStatus]
}

func (a writtenAttempt) Write(ctx context.Context, status ir.DAGRunStatus) error {
	if a.endErr != nil && status.Status.IsTerminal() {
		return a.endErr
	}
	if err := a.Attempt.Write(ctx, status); err != nil {
		return err
	}
	a.last.Store(&status)
	return nil
}

// The receipt of a turn stays until the stored status holds the end of its step,
// which for the last step is the last write of the run.
func TestAgentSettlesTurnReceipts(t *testing.T) {
	succeed := func(context.Context) error { return nil }
	fail := func(context.Context) error { return errors.New("step failed") }
	for _, tc := range []struct {
		name string
		step ir.Step
		run  func(context.Context) error
		// stop stops the run while the step works.
		stop     bool
		writeErr error
		// wantErr is part of the error of the run, "" for none.
		wantErr string
		want    []ir.NodeStatus
	}{
		{name: "Succeeded", run: succeed, want: []ir.NodeStatus{ir.NodeSucceeded}},
		{name: "Failed", run: fail, wantErr: "step failed", want: []ir.NodeStatus{ir.NodeFailed}},
		{name: "MarkSuccess", step: ir.Step{ContinueOn: ir.ContinueOn{Failure: true, MarkSuccess: true}}, run: fail, want: []ir.NodeStatus{ir.NodeSucceeded}},
		{name: "Waiting", step: ir.Step{Approval: &ir.ApprovalConfig{}}, run: succeed, want: []ir.NodeStatus{ir.NodeWaiting}},
		// A retry of the run ends the step with the kept answer.
		{name: "Aborted", stop: true, run: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }},
		{name: "WriteFails", run: succeed, writeErr: errors.New("disk full"), wantErr: "disk full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			th := test.Setup(t)
			dag := th.DAG(t, "steps:\n  - run: echo replaced\n")
			dag.Type = ir.TypeGraph
			tc.step.Name = "only"
			dag.Steps = []ir.Step{tc.step}
			id := "receipt-" + strings.ToLower(tc.name)
			created, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), id, persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			attempt := writtenAttempt{Attempt: created, endErr: tc.writeErr, last: &atomic.Pointer[ir.DAGRunStatus]{}}

			var settled []ir.NodeStatus
			started := make(chan struct{})
			a := dag.Agent(test.WithDAGRunID(id), test.WithAgentOptions(agent.Options{
				RunStateStore: persis.NewRunStateStore(th.DAGRunRepository, attempt),
				ExecutorOverride: receiptSteps{
					run: map[string]func(context.Context) error{"only": func(ctx context.Context) error {
						close(started)
						return tc.run(ctx)
					}},
					settle: func(step string) {
						if node, err := attempt.last.Load().NodeByName(step); err == nil {
							settled = append(settled, node.Status)
						}
					},
				},
			}))
			ctx, cancel := context.WithCancel(th.Context)
			defer cancel()
			if tc.stop {
				go func() {
					<-started
					cancel()
				}()
			}
			err = a.Run(ctx)
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			require.Equal(t, tc.want, settled)
			if tc.stop {
				node, err := attempt.last.Load().NodeByName("only")
				require.NoError(t, err)
				require.Equal(t, ir.NodeAborted, node.Status)
			}
		})
	}
}

// The receipt of a step that ended goes while another step still works.
func TestAgentSettlesTurnReceiptDuringRun(t *testing.T) {
	th := test.Setup(t)
	dag := th.DAG(t, "steps:\n  - run: echo replaced\n")
	dag.Type = ir.TypeGraph
	dag.Steps = []ir.Step{{Name: "short"}, {Name: "long"}}
	settled := make(chan struct{})
	a := dag.Agent(test.WithAgentOptions(agent.Options{ExecutorOverride: receiptSteps{
		run: map[string]func(context.Context) error{
			"short": func(context.Context) error { return nil },
			"long": func(context.Context) error {
				select {
				case <-settled:
					return nil
				case <-time.After(10 * time.Second):
					return errors.New("the receipt of the short step is not settled")
				}
			},
		},
		settle: func(step string) {
			if step == "short" {
				close(settled)
			}
		},
	}}))
	require.NoError(t, a.Run(th.Context))
}

func TestAgent_Retry(t *testing.T) {
	t.Parallel()

	t.Run("RetryDAG", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		// retry DAG that fails
		dag := th.DAG(t, fmt.Sprintf(`type: graph
steps:
  - name: "1"
    run: %q
  - name: "2"
    run: %q
    continue_on:
      failure: true
    depends: ["1"]
  - name: "3"
    run: %q
    depends: ["2"]
  - name: "4"
    run: %q
    preconditions:
      - condition: "`+"`"+`echo 0`+"`"+`"
        expected: "1"
    continue_on:
      skipped: true
  - name: "5"
    run: %q
    depends: ["4"]
  - name: "6"
    run: %q
    depends: ["5"]
  - name: "7"
    run: %q
    preconditions:
      - condition: "`+"`"+`echo 0`+"`"+`"
        expected: "1"
    depends: ["6"]
    continue_on:
      skipped: true
  - name: "8"
    run: %q
    preconditions:
      - condition: "`+"`"+`echo 0`+"`"+`"
        expected: "1"
  - name: "9"
    run: %q
`, "exit 0", "exit 1", "exit 0", "exit 0", "exit 1", "exit 0", "exit 0", "exit 0", "exit 1"))
		dagAgent := dag.Agent()

		dagAgent.RunError(t)
		require.Equal(t, 0, dagAgent.Status(th.Context).AutoRetryCount)

		// Modify the DAG to make it successful
		dagRunStatus := dagAgent.Status(th.Context)
		setAllAgentStepCommands(dag.DAG, "exit 0")

		// Retry the DAG and check if it is successful
		dagAgent = dag.Agent(test.WithAgentOptions(agent.Options{
			RetryTarget: &dagRunStatus,
		}))
		dagAgent.RunSuccess(t)
		require.Equal(t, 0, dagAgent.Status(th.Context).AutoRetryCount)

		for _, node := range dagAgent.Status(th.Context).Nodes {
			if node.Status != ir.NodeSucceeded &&
				node.Status != ir.NodeSkipped {
				t.Errorf("node %q is not successful: %s", node.Step.Name, node.Status)
			}
		}
	})

	t.Run("StepRetry", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)
		dag := th.DAG(t, fmt.Sprintf(`type: graph
steps:
  - name: "1"
    run: %q
  - name: "2"
    run: %q
    continue_on:
      failure: true
    depends: ["1"]
  - name: "3"
    run: %q
    depends: ["2"]
  - name: "4"
    run: %q
    preconditions:
      - condition: "`+"`"+`echo 0`+"`"+`"
        expected: "1"
    continue_on:
      skipped: true
  - name: "5"
    run: %q
    depends: ["4"]
  - name: "6"
    run: %q
    depends: ["5"]
  - name: "7"
    run: %q
    preconditions:
      - condition: "`+"`"+`echo 0`+"`"+`"
        expected: "1"
    depends: ["6"]
    continue_on:
      skipped: true
  - name: "8"
    run: %q
    preconditions:
      - condition: "`+"`"+`echo 0`+"`"+`"
        expected: "1"
  - name: "9"
    run: %q
`, "exit 0", "exit 1", "exit 0", "exit 0", "exit 1", "exit 0", "exit 0", "exit 0", "exit 1"))
		dagAgent := dag.Agent()

		// Run the DAG to get a failed status
		dagAgent.RunError(t)
		dagRunStatus := dagAgent.Status(th.Context)

		// Save FinishedAt for all nodes before retry
		prevFinishedAt := map[string]string{}
		for _, node := range dagRunStatus.Nodes {
			prevFinishedAt[node.Step.Name] = node.FinishedAt
		}

		// Modify the DAG to make all steps successful
		setAllAgentStepCommands(dag.DAG, "exit 0")

		// Wait until the current time (RFC3339, second precision) differs
		// from the previous FinishedAt timestamps so that retried steps
		// are guaranteed to have a newer formatted timestamp.
		prev := time.Now().Format(time.RFC3339)
		for time.Now().Format(time.RFC3339) == prev {
			time.Sleep(10 * time.Millisecond)
		}

		// Retry from step '5' using StepRetry
		dagAgent = dag.Agent(test.WithAgentOptions(agent.Options{
			RetryTarget: &dagRunStatus,
			StepRetry:   "5",
		}))
		// Step 9 is not retried, so its failure still fails the run.
		err := dagAgent.Run(context.Background())
		require.ErrorContains(t, err, `step "9" failed`)

		// Only node 5 is retried, downstream steps remain untouched
		retried := map[string]struct{}{"5": {}}
		// Node 2 is a false command and should remain failed
		// Downstream nodes (6, 7, 8, 9) should remain in their previous state
		falseSteps := map[string]struct{}{"2": {}}
		// Check that only step '5' is rerun, all other steps remain unchanged
		st := dagAgent.Status(th.Context)

		for _, node := range st.Nodes {
			name := node.Step.Name
			prev := prevFinishedAt[name]
			now := node.FinishedAt

			if _, isRetried := retried[name]; isRetried {
				// Only step '5' should be retried and successful
				if node.Status != ir.NodeSucceeded && node.Status != ir.NodeSkipped {
					t.Errorf("step %q is not successful or skipped after step retry: %s", name, node.Status)
				}
				// FinishedAt should be fresher (more recent) than before, if it was set
				if prev != "" && now != "" && now <= prev {
					t.Errorf("retried step %q FinishedAt not updated: was %v, now %v", name, prev, now)
				}
			} else {
				// Assert that steps with "false" commands are still failed
				if _, isFalseStep := falseSteps[name]; isFalseStep {
					if node.Status != ir.NodeFailed {
						t.Errorf("non-retried step %q (false command) should remain failed after step retry, got: %s", name, node.Status)
					}
				}
				// FinishedAt should be unchanged for all non-retried steps
				if prev != now {
					t.Errorf("non-retried step %q FinishedAt changed after step retry: was %v, now %v", name, prev, now)
				}
			}
		}
	})
}

func TestAgent_HandleHTTP(t *testing.T) {
	t.Parallel()

	t.Run("HTTPValid", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		tmpDir := t.TempDir()
		releaseFile := filepath.Join(tmpDir, "http-valid.release")
		startedFile := filepath.Join(tmpDir, "http-valid.started")
		t.Cleanup(func() {
			_ = os.WriteFile(releaseFile, []byte("ok"), 0600)
		})
		dag := th.DAG(t, fmt.Sprintf(`steps:
  - run: %q
`, writeFileCommand(startedFile, "started")+"\n"+waitForFileScript(releaseFile, 50*time.Millisecond)))
		dagAgent := dag.Agent()
		ctx := th.Context
		done := make(chan struct{})
		go func() {
			defer close(done)
			dagAgent.RunCancel(t)
		}()

		waitForTestFile(t, startedFile, 2*time.Minute)

		// Get the status of the DAG
		require.Eventually(t, func() bool {
			rw := mockResponseWriter{}
			dagAgent.HandleHTTP(ctx)(&rw, &http.Request{
				Method: "GET", URL: &url.URL{Path: "/status"},
			})
			if rw.status != http.StatusOK {
				return false
			}

			dagRunStatus, err := ir.StatusFromJSON(rw.body)
			return err == nil && dagRunStatus.Status == ir.Running
		}, 10*time.Second, 50*time.Millisecond)

		// Stop the DAG
		dagAgent.Abort()

		waitForCancel(t, done, 30*time.Second)
		dag.AssertLatestStatus(t, ir.Aborted)
	})
	t.Run("HTTPInvalidRequest", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		tmpDir := t.TempDir()
		releaseFile := filepath.Join(tmpDir, "http-invalid.release")
		startedFile := filepath.Join(tmpDir, "http-invalid.started")
		t.Cleanup(func() {
			_ = os.WriteFile(releaseFile, []byte("ok"), 0600)
		})
		dag := th.DAG(t, fmt.Sprintf(`steps:
  - run: %q
`, writeFileCommand(startedFile, "started")+"\n"+waitForFileScript(releaseFile, 50*time.Millisecond)))
		dagAgent := dag.Agent()

		done := make(chan struct{})
		go func() {
			defer close(done)
			dagAgent.RunCancel(t)
		}()

		waitForTestFile(t, startedFile, 2*time.Minute)

		rw := mockResponseWriter{}

		// Request with an invalid path
		dagAgent.HandleHTTP(th.Context)(&rw, &http.Request{
			Method: "GET",
			URL:    &url.URL{Path: "/invalid-path"},
		})
		require.Equal(t, http.StatusNotFound, rw.status)

		// Stop the DAG
		dagAgent.Abort()
		waitForCancel(t, done, 30*time.Second)
		dag.AssertLatestStatus(t, ir.Aborted)
	})
	t.Run("HTTPHandleCancel", func(t *testing.T) {
		t.Parallel()
		th := test.Setup(t)

		tmpDir := t.TempDir()
		releaseFile := filepath.Join(tmpDir, "http-cancel.release")
		startedFile := filepath.Join(tmpDir, "http-cancel.started")
		t.Cleanup(func() {
			_ = os.WriteFile(releaseFile, []byte("ok"), 0600)
		})
		dag := th.DAG(t, fmt.Sprintf(`steps:
  - run: %q
`, writeFileCommand(startedFile, "started")+"\n"+waitForFileScript(releaseFile, 50*time.Millisecond)))
		dagAgent := dag.Agent()

		done := make(chan struct{})
		go func() {
			defer close(done)
			dagAgent.RunCancel(t)
		}()

		waitForTestFile(t, startedFile, 2*time.Minute)

		// Cancel the DAG
		rw := mockResponseWriter{}
		dagAgent.HandleHTTP(th.Context)(&rw, &http.Request{
			Method: "POST",
			URL:    &url.URL{Path: "/stop"},
		})
		require.Equal(t, http.StatusOK, rw.status)
		require.Equal(t, "OK", rw.body)

		// Wait for the DAG to stop
		waitForCancel(t, done, 30*time.Second)
		dag.AssertLatestStatus(t, ir.Aborted)
	})
}

// A stop under way is sent again while the steps run, and a step that took
// the first one runs its cleanup through the ones after it, within the DAG's
// cleanup time.
func TestStopResendKeepsCleanup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the step traps a POSIX signal")
	}
	th := test.Setup(t, test.WithCaptureLoggingOutput())
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	release := filepath.Join(dir, "release")
	cleaned := filepath.Join(dir, "cleaned")
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	dag := th.DAG(t, fmt.Sprintf(`max_clean_up_time_sec: 20
steps:
  - id: probe
    run: |
      cleanup() {
        trap - TERM INT
        while [ ! -f %s ]; do sleep 0.05; done
        printf done > %s
        exit 0
      }
      trap cleanup TERM INT
      printf ready > %s
      while :; do sleep 0.05; done
    with:
      shell: /bin/sh
`, test.PosixQuote(release), test.PosixQuote(cleaned), test.PosixQuote(ready)))
	dagAgent := dag.Agent()
	agent.SetStopResendForTest(dagAgent.Agent, 50*time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- dagAgent.Run(th.Context) }()
	waitForTestFile(t, ready, agentRunStartTimeout())

	// Signal returns once the steps stop, which the cleanup holds off.
	go dagAgent.Signal(th.Context, syscall.SIGTERM)
	// The cleanup holds until the stop has been sent again twice, which the
	// default interval would take ten seconds for.
	require.Eventually(t, func() bool {
		return strings.Count(th.LoggingOutput.String(), "Sending the stop to the steps again") >= 2
	}, 5*time.Second, 10*time.Millisecond, "the stop was not sent again")
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not end")
	}
	require.FileExists(t, cleaned, "a resend cut the cleanup short")
	dag.AssertLatestStatus(t, ir.Aborted)
}

func TestAgent_SubDAGSocketUsesCurrentRunIdentity(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	dag := th.DAG(t, `name: child-dag
steps:
  - run: exit 0
`)
	const childRunID = "child-run"
	bindErr := errors.New("stop after capturing socket address")
	var socketAddr string
	dagAgent := agent.New(
		childRunID,
		dag.DAG,
		th.Config.Paths.LogDir,
		filepath.Join(th.Config.Paths.LogDir, childRunID+".log"),
		th.DAGRunMgr,
		th.DAGRepository,
		agent.Options{
			RootDAGRun:   ir.NewDAGRunRef("root-dag", "root-run"),
			ParentDAGRun: ir.NewDAGRunRef("root-dag", "root-run"),
			SocketServerFactory: func(addr string, _ sock.HTTPHandlerFunc) (agent.SocketServer, error) {
				socketAddr = addr
				return nil, bindErr
			},
		},
	)

	err := dagAgent.Run(th.Context)

	require.ErrorIs(t, err, bindErr)
	require.Equal(t, th.DAGRunMgr.SocketAddr(ir.NewDAGRunRef("child-dag", childRunID)), socketAddr)
}

// A stop sent over the control socket as soon as the run reads as running
// ends the run before its step starts.
func TestStopOnceRunning(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	marker := filepath.Join(t.TempDir(), "executed")
	dag := th.DAG(t, fmt.Sprintf("steps:\n  - script: %q\n", writeFileCommand(marker, "started")))
	const runID = "stop-once-running"
	stopErr := make(chan error, 1)
	store := runningHookStore{
		Store: persis.NewRunStateStore(th.DAGRunRepository, nil),
		// The hook holds the status write, so the run goes no further until
		// the stop is sent. The address resolves once the run's data exists.
		onRunning: sync.OnceFunc(func() {
			addr := th.DAGRunMgr.SocketAddr(ir.NewDAGRunRef(dag.Name, runID))
			_, err := sock.NewClient(addr).Request(http.MethodPost, "/stop")
			stopErr <- err
		}),
	}
	dagAgent := dag.Agent(test.WithDAGRunID(runID), test.WithAgentOptions(agent.Options{RunStateStore: store}))

	require.NoError(t, dagAgent.Run(th.Context))
	select {
	case err := <-stopErr:
		require.NoError(t, err, "the control socket takes a stop once the run reads as running")
	default:
		t.Fatal("the run never read as running")
	}
	dag.AssertLatestStatus(t, ir.Aborted)
	require.NoFileExists(t, marker)
}

// runningHookStore calls onRunning after an attempt records a running status.
type runningHookStore struct {
	runstate.Store
	onRunning func()
}

func (s runningHookStore) BeginAttempt(ctx context.Context, req runstate.BeginAttemptRequest) (runstate.Attempt, error) {
	attempt, err := s.Store.BeginAttempt(ctx, req)
	if err != nil {
		return nil, err
	}
	return runningHookAttempt{Attempt: attempt, onRunning: s.onRunning}, nil
}

type runningHookAttempt struct {
	runstate.Attempt
	onRunning func()
}

func (a runningHookAttempt) RecordStatus(ctx context.Context, status ir.DAGRunStatus) error {
	if err := a.Attempt.RecordStatus(ctx, status); err != nil {
		return err
	}
	if status.Status == ir.Running {
		a.onRunning()
	}
	return nil
}

func TestAgentUsesProvidedWorkDir(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "input.txt"), []byte("input"), 0o600))
	dag := th.DAG(t, `name: workspace-dag
steps:
  - run: test -f "$DAG_RUN_WORK_DIR/input.txt"
`)

	dag.Agent(test.WithAgentOptions(agent.Options{WorkDir: workDir})).RunSuccess(t)
}

func TestAgentMaterializesLocalFileDependencies(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	t.Parallel()

	th := test.Setup(t)
	sourceDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "input.txt"), []byte("input"), 0o600))
	dag := th.DAG(t, fmt.Sprintf(`
name: local-workspace
env:
  SOURCE_DIR: %q
working_dir: $SOURCE_DIR
steps:
  - id: consume
    run: |
      test -f input.txt
      test "$PWD" != %s
    dependencies: input.txt
`, sourceDir, test.PosixQuote(sourceDir)))

	dag.Agent().RunSuccess(t)
}

// Assert that mockResponseWriter implements http.ResponseWriter
var _ http.ResponseWriter = (*mockResponseWriter)(nil)

type mockResponseWriter struct {
	status int
	body   string
	header *http.Header
}

type fakeSocketServer struct {
	serveErr error
}

// fakeSocketServerFactory returns a socket factory with deterministic serve behavior.
func fakeSocketServerFactory(serveErr error) agent.SocketServerFactory {
	return func(string, sock.HTTPHandlerFunc) (agent.SocketServer, error) {
		return &fakeSocketServer{serveErr: serveErr}, nil
	}
}

// Serve reports the configured startup result through the listen channel.
func (s *fakeSocketServer) Serve(_ context.Context, listen chan error) error {
	if listen != nil {
		listen <- s.serveErr
	}
	return s.serveErr
}

// Shutdown is a no-op for the fake socket server.
func (*fakeSocketServer) Shutdown(context.Context) error {
	return nil
}

func (h *mockResponseWriter) Header() http.Header {
	if h.header == nil {
		h.header = &http.Header{}
	}
	return *h.header
}

func (h *mockResponseWriter) Write(body []byte) (int, error) {
	h.body = string(body)
	return len([]byte(h.body)), nil
}

func (h *mockResponseWriter) WriteHeader(statusCode int) {
	h.status = statusCode
}

func TestAgent_OutputCollection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		dag      string
		expected map[string]string
	}{
		{
			name: "SimpleOutput",
			dag: `steps:
  - name: step1
    run: echo "hello"
    output: RESULT`,
			expected: map[string]string{"result": "hello"},
		},
		{
			name: "CamelCaseConversion",
			dag: `steps:
  - name: step1
    run: echo "value"
    output: MY_OUTPUT_VAR`,
			expected: map[string]string{"myOutputVar": "value"},
		},
		{
			name: "StructuredOutputParticipates",
			dag: `steps:
  - id: publish
    output:
      label: "value"`,
			expected: map[string]string{"label": "value"},
		},
		{
			name: "MultipleSteps",
			dag: `steps:
  - name: step1
    run: echo "one"
    output: OUTPUT_ONE
  - name: step2
    run: echo "two"
    output: OUTPUT_TWO`,
			expected: map[string]string{"outputOne": "one", "outputTwo": "two"},
		},
		{
			name: "LastOneWins",
			dag: `type: graph
steps:
  - name: step1
    run: echo "first"
    output: RESULT
  - name: step2
    run: echo "second"
    output: RESULT
    depends: [step1]`,
			expected: map[string]string{"result": "second"},
		},
		{
			name: "NoOutputs",
			dag: fmt.Sprintf(`steps:
  - name: step1
    run: %q`, "exit 0"),
			expected: map[string]string{},
		},
		{
			name: "LifecycleHandlerOutputs",
			dag: `handler_on:
  exit:
    run: echo '{"value":"from-handler"}'
    stdout:
      outputs:
        fields:
          from_handler:
            decode: json
            select: .value
steps:
  - name: step1
    run: echo '{"value":"from-step"}'
    stdout:
      outputs:
        fields:
          from_step:
            decode: json
            select: .value`,
			expected: map[string]string{"from_step": "from-step", "from_handler": "from-handler"},
		},
		{
			name: "LifecycleHandlerOutputVariable",
			dag: `handler_on:
  exit:
    run: echo "done"
    output: HANDLER_RESULT
steps:
  - name: step1
    run: echo "one"
    output: OUTPUT_ONE`,
			expected: map[string]string{"outputOne": "one", "handlerResult": "done"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)
			dag := th.DAG(t, tc.dag)
			dagAgent := dag.Agent()
			dagAgent.RunSuccess(t)

			outputs := dag.ReadOutputs(t)
			for k, v := range tc.expected {
				require.Equal(t, v, outputs[k], "output %s mismatch", k)
			}
			require.Len(t, outputs, len(tc.expected))
		})
	}
}

func TestAgent_OutputSecretMasking(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)

	secretValue := "super-secret-token-xyz123"
	secretFile := th.TempFile(t, "secret.txt", []byte(secretValue))

	dag := th.DAG(t, `
secrets:
  - name: API_TOKEN
    provider: file
    key: `+secretFile+`
steps:
  - name: step1
    run: echo "Token is ${API_TOKEN}"
    output: RESPONSE`)

	dagAgent := dag.Agent()
	dagAgent.RunSuccess(t)

	outputs := dag.ReadOutputs(t)
	require.NotContains(t, outputs["response"], secretValue, "secret should be masked")
	require.Contains(t, outputs["response"], "*******", "masked placeholder expected")
}

// A relative file secret is searched in the DAG working_dir first, including
// when working_dir is written with a value reference such as ${params.*}.
func TestAgent_FileSecretWorkingDirParamReference(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	th := test.Setup(t)

	checkoutDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(checkoutDir, "token.txt"), []byte("from-checkout"), 0o600))

	launchDir := t.TempDir()
	origWD, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(launchDir))
	t.Cleanup(func() {
		_ = os.Chdir(origWD)
	})

	dag := th.DAG(t, `working_dir: ${params.workspace}
params:
  workspace: `+checkoutDir+`
secrets:
  - name: TOKEN
    provider: file
    key: token.txt
steps:
  - name: check
    run: test "$TOKEN" = from-checkout
`)
	dag.Agent().RunSuccess(t)
}

// Spec 103, "Step scope": in a DAG with step scope, each step and each handler
// gets only the secrets that its list names, a step with no list gets none, as
// does a step in the body of a foreach step, and a retry of a step keeps its
// scope. A DAG precondition runs in no step, so it gets no secret.
func TestAgent_StepSecretScope(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	t.Parallel()
	th := test.Setup(t)

	gitFile := th.TempFile(t, "git.txt", []byte("git-secret-4f2a"))
	apiFile := th.TempFile(t, "api.txt", []byte("api-secret-9c3b"))
	marker := filepath.Join(t.TempDir(), "attempted")
	dag := th.DAG(t, `type: graph
secrets:
  - name: GIT_TOKEN
    provider: file
    key: `+gitFile+`
  - name: API_KEY
    provider: file
    key: `+apiFile+`
preconditions:
  - condition: "! env | grep -q -e '^GIT_TOKEN=' -e '^API_KEY='"
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: test "$GIT_TOKEN" = git-secret-4f2a && ! env | grep -q '^API_KEY='
  - id: plain
    retry_policy:
      limit: 1
      interval_sec: 0
    run: |
      test -f `+marker+` || { touch `+marker+`; exit 1; }
      ! env | grep -q -e '^GIT_TOKEN=' -e '^API_KEY='
  - id: each
    foreach:
      items: [a]
      steps:
        - run: "! env | grep -q '^GIT_TOKEN='"
handler_on:
  exit:
    secrets: [API_KEY]
    run: test "$API_KEY" = api-secret-9c3b && ! env | grep -q '^GIT_TOKEN='
`)
	dagAgent := dag.Agent()
	dagAgent.RunSuccess(t)

	status := dagAgent.Status(th.Context)
	plain, err := status.NodeByName("plain")
	require.NoError(t, err)
	require.Equal(t, 1, plain.RetryCount, "the step passes on its retry")
	require.Equal(t, ir.NodeSucceeded, status.OnExit.Status)
}

// A later step of the same run reads a published output with the secret
// intact, while stored run status keeps only the mask.
func TestAgent_StepOutputSecretMasking(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	t.Parallel()
	th := test.Setup(t)

	secretValue := "step-output-secret-5b7e"
	secretFile := th.TempFile(t, "secret.txt", []byte(secretValue))

	dag := th.DAG(t, `type: graph
secrets:
  - name: API_TOKEN
    provider: file
    key: `+secretFile+`
steps:
  - id: login
    run: printf 'token=%s\n' "$API_TOKEN" >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: token
  - id: use
    depends: [login]
    run: test '${steps.login.outputs.token}' = "$API_TOKEN"
`)
	dag.Agent().RunSuccess(t)

	latest, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	login, err := latest.NodeByName("login")
	require.NoError(t, err)
	require.NotNil(t, login.StepOutputsValue)
	require.JSONEq(t, `{"token":"*******"}`, *login.StepOutputsValue)

	statusJSON, err := json.Marshal(latest)
	require.NoError(t, err)
	require.NotContains(t, string(statusJSON), secretValue)
}

// A precondition that compares a secret quotes the resolved value in its
// error, while stored run status keeps only the mask.
func TestAgent_PreconditionSecretMasking(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		yaml string
	}{
		{"DAG", `preconditions:
  - condition: "${API_TOKEN}"
    expected: "nope"
steps:
  - run: echo gated
`},
		{"Step", `steps:
  - name: gated
    preconditions:
      - condition: "${API_TOKEN}"
        expected: "nope"
    run: echo gated
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)

			secretValue := "precondition-secret-8c1d"
			secretFile := th.TempFile(t, "secret.txt", []byte(secretValue))
			dag := th.DAG(t, `secrets:
  - name: API_TOKEN
    provider: file
    key: `+secretFile+"\n"+tc.yaml)
			require.NoError(t, dag.Agent().Run(th.Context))

			latest, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			require.NoError(t, err)
			statusJSON, err := json.Marshal(latest)
			require.NoError(t, err)
			require.Contains(t, string(statusJSON), `expected \"nope\"`)
			require.NotContains(t, string(statusJSON), secretValue)
		})
	}
}

func TestAgent_RegistryRefSecretResolution(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)

	enc, err := crypto.NewEncryptor("test-key")
	require.NoError(t, err)
	secretStore, err := store.NewSecretStore(testutil.NewMemoryBackend().Collection("secrets"), enc)
	require.NoError(t, err)

	sec, err := secretpkg.New(secretpkg.CreateInput{
		Ref:          "prod/db-password",
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "alice",
	}, time.Now().UTC())
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(context.Background(), sec, &secretpkg.WriteValueInput{
		Value:     "managed-secret",
		CreatedBy: "alice",
		CreatedAt: time.Now().UTC(),
	}))

	dag := th.DAG(t, `
secrets:
  - name: DB_PASSWORD
    ref: prod/db-password
steps:
  - name: step1
    run: test "${DB_PASSWORD}" = "managed-secret" && echo ok
    output: RESPONSE`)

	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{SecretStore: secretStore}))
	dagAgent.RunSuccess(t)

	outputs := dag.ReadOutputs(t)
	require.Equal(t, "ok", outputs["response"])
}

func TestAgent_RuntimeProfileInjection(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)

	enc, err := crypto.NewEncryptor("test-key")
	require.NoError(t, err)
	secretStore, err := store.NewSecretStore(testutil.NewMemoryBackend().Collection("secrets"), enc)
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(testutil.NewMemoryBackend().Collection("profiles"))
	require.NoError(t, err)

	sec, err := secretpkg.New(secretpkg.CreateInput{
		Ref:          "prod/api-token",
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "alice",
	}, time.Now().UTC())
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(context.Background(), sec, &secretpkg.WriteValueInput{
		Value:     "managed-secret",
		CreatedBy: "alice",
		CreatedAt: time.Now().UTC(),
	}))

	prof, err := profilepkg.New(profilepkg.CreateInput{
		Name:      "prod",
		CreatedBy: "alice",
	}, time.Now().UTC())
	require.NoError(t, err)
	require.NoError(t, prof.SetVariable("LOG_LEVEL", "debug", "alice", time.Now().UTC()))
	require.NoError(t, prof.SetSecret("API_TOKEN", sec.ID, "alice", time.Now().UTC()))
	require.NoError(t, profileStore.Create(context.Background(), prof))

	dag := th.DAG(t, `
steps:
  - name: step1
    run: echo "Level is ${LOG_LEVEL}; token is ${API_TOKEN}"
    output: RESPONSE`)

	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{
		ProfileStore: profileStore,
		SecretStore:  secretStore,
		ProfileName:  "prod",
	}))
	dagAgent.RunSuccess(t)

	outputs := dag.ReadOutputs(t)
	require.Contains(t, outputs["response"], "Level is debug")
	require.NotContains(t, outputs["response"], "managed-secret")
	require.Contains(t, outputs["response"], "*******")

	status := dagAgent.Status(th.Context)
	require.Equal(t, "prod", status.ProfileName)
	require.NotEmpty(t, status.ProfileResolvedAt)
	require.ElementsMatch(t, []ir.RuntimeProfileEntry{
		{Key: "LOG_LEVEL", Kind: "variable"},
		{Key: "API_TOKEN", Kind: "secret"},
	}, status.ProfileEntries)

	statusJSON, err := json.Marshal(status)
	require.NoError(t, err)
	require.NotContains(t, string(statusJSON), "managed-secret")
	require.Contains(t, string(statusJSON), "*******")

	latest, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	latestStatusJSON, err := json.Marshal(latest)
	require.NoError(t, err)
	require.NotContains(t, string(latestStatusJSON), "managed-secret")
	require.Contains(t, string(latestStatusJSON), "*******")
}

// A run records the digest of the YAML it runs.
func TestAgent_RecordsDefinitionDigest(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)
	dag := th.DAG(t, `
steps:
  - run: echo hi`)

	dagAgent := dag.Agent()
	dagAgent.RunSuccess(t)

	digest := dagAgent.Status(th.Context).DefinitionDigest
	require.NotEmpty(t, digest)
	require.Equal(t, ir.DefinitionDigest(dag.YamlData), digest)
}

func TestAgent_RuntimeConfigVarsUseRuntimeProfilePrecedence(t *testing.T) {
	t.Parallel()

	vars := agent.RuntimeConfigVarsForTest(
		[]string{
			"DAG_BEATS_DEFAULT=global",
			"DEFAULT_ONLY=global",
		},
		[]string{
			"DAG_BEATS_DEFAULT_SECRET=global-secret",
			"DEFAULT_SECRET=global-secret",
			"SECRET_SHARED=global-secret",
		},
		[]string{
			"DAG_BEATS_DEFAULT=dag",
			"DAG_BEATS_DEFAULT_SECRET=dag",
			"SELECTED_BEATS_DAG=dag",
			"SECRET_SHARED=dag-env",
		},
		[]string{
			"SELECTED_BEATS_DAG=selected",
			"SELECTED_ONLY=selected",
		},
		[]string{
			"SECRET_SHARED=selected-secret",
		},
		[]string{
			"SECRET_SHARED=dag-secret",
			"DAG_SECRET=dag-secret",
		},
	)

	require.Equal(t, "dag", vars["DAG_BEATS_DEFAULT"])
	require.Equal(t, "dag", vars["DAG_BEATS_DEFAULT_SECRET"])
	require.Equal(t, "global", vars["DEFAULT_ONLY"])
	require.Equal(t, "global-secret", vars["DEFAULT_SECRET"])
	require.Equal(t, "selected", vars["SELECTED_BEATS_DAG"])
	require.Equal(t, "selected", vars["SELECTED_ONLY"])
	require.Equal(t, "dag-secret", vars["SECRET_SHARED"])
	require.Equal(t, "dag-secret", vars["DAG_SECRET"])
}

// A run layers the namespace's profile defaults under the selected profile. A
// DAG's workspace label adds no layer, as in a run that a command starts.
func TestAgent_LayeredRuntimeProfiles(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)

	backend := testutil.NewMemoryBackend()
	enc, err := crypto.NewEncryptor("test-key")
	require.NoError(t, err)
	secretStore, err := store.NewSecretStore(backend.Collection("secrets"), enc)
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	now := time.Now().UTC()
	globalRef := profilepkg.GlobalInheritedRef()
	globalDefaults, err := profilepkg.NewInherited(globalRef, profilepkg.InheritedCreateInput{
		CreatedBy: "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, globalDefaults.SetVariable("GLOBAL_ONLY", "global", "alice", now))
	require.NoError(t, globalDefaults.SetVariable("SHARED", "global", "alice", now))

	defaultToken, err := secretpkg.New(secretpkg.CreateInput{
		Ref:          globalRef.SecretRef("DEFAULT_TOKEN"),
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(context.Background(), defaultToken, &secretpkg.WriteValueInput{
		Value:     "default-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))
	require.NoError(t, globalDefaults.SetSecret("DEFAULT_TOKEN", defaultToken.ID, "alice", now))
	require.NoError(t, profileStore.Create(context.Background(), globalDefaults))

	selected, err := profilepkg.New(profilepkg.CreateInput{
		Name:      "prod",
		CreatedBy: "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, selected.SetVariable("SELECTED_ONLY", "selected", "alice", now))
	require.NoError(t, selected.SetVariable("SHARED", "selected", "alice", now))
	require.NoError(t, profileStore.Create(context.Background(), selected))

	dag := th.DAG(t, `
steps:
  - name: step1
    run: echo "$GLOBAL_ONLY|$SELECTED_ONLY|$SHARED|$DEFAULT_TOKEN"
    output: RESPONSE`)

	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{
		ProfileStore: profileStore,
		SecretStore:  secretStore,
		ProfileName:  "prod",
	}))
	dagAgent.RunSuccess(t)

	outputs := dag.ReadOutputs(t)
	require.Contains(t, outputs["response"], "global|selected|selected|*******")
	require.NotContains(t, outputs["response"], "default-secret")

	status := dagAgent.Status(th.Context)
	require.Equal(t, "prod", status.ProfileName)
	require.NotEmpty(t, status.ProfileResolvedAt)
	require.ElementsMatch(t, []ir.RuntimeProfileEntry{
		{Key: "GLOBAL_ONLY", Kind: "variable"},
		{Key: "SHARED", Kind: "variable"},
		{Key: "DEFAULT_TOKEN", Kind: "secret"},
		{Key: "SELECTED_ONLY", Kind: "variable"},
	}, status.ProfileEntries)

	statusJSON, err := json.Marshal(status)
	require.NoError(t, err)
	require.NotContains(t, string(statusJSON), "default-secret")
	require.Contains(t, string(statusJSON), "*******")
}

// The env secret provider reads runtime profile entries, both inherited
// defaults and the selected profile, as steps do.
func TestAgent_EnvSecretReadsRuntimeProfile(t *testing.T) {
	t.Parallel()
	th := test.Setup(t)

	backend := testutil.NewMemoryBackend()
	enc, err := crypto.NewEncryptor("test-key")
	require.NoError(t, err)
	secretStore, err := store.NewSecretStore(backend.Collection("secrets"), enc)
	require.NoError(t, err)
	profileStore, err := store.NewProfileStore(backend.Collection("profiles"))
	require.NoError(t, err)

	now := time.Now().UTC()
	globalRef := profilepkg.GlobalInheritedRef()
	globalDefaults, err := profilepkg.NewInherited(globalRef, profilepkg.InheritedCreateInput{
		CreatedBy: "alice",
	}, now)
	require.NoError(t, err)
	token, err := secretpkg.New(secretpkg.CreateInput{
		Ref:          globalRef.SecretRef("TEST_KEY"),
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(context.Background(), token, &secretpkg.WriteValueInput{
		Value:     "global-secret",
		CreatedBy: "alice",
		CreatedAt: now,
	}))
	require.NoError(t, globalDefaults.SetSecret("TEST_KEY", token.ID, "alice", now))
	require.NoError(t, profileStore.Create(context.Background(), globalDefaults))

	selected, err := profilepkg.New(profilepkg.CreateInput{
		Name:      "prod",
		CreatedBy: "alice",
	}, now)
	require.NoError(t, err)
	require.NoError(t, selected.SetVariable("REGION", "eu", "alice", now))
	require.NoError(t, profileStore.Create(context.Background(), selected))

	dag := th.DAG(t, `
secrets:
  - name: TOKEN
    provider: env
    key: TEST_KEY
  - name: SECRET_REGION
    provider: env
    key: REGION
steps:
  - name: step1
    run: test "$TOKEN|$SECRET_REGION" = "global-secret|eu" && echo ok
    output: RESPONSE`)

	dagAgent := dag.Agent(test.WithAgentOptions(agent.Options{
		ProfileStore: profileStore,
		SecretStore:  secretStore,
		ProfileName:  "prod",
	}))
	dagAgent.RunSuccess(t)

	outputs := dag.ReadOutputs(t)
	require.Equal(t, "ok", outputs["response"])
}

func TestAgent_SubDAGRunVisibleWhileRunning(t *testing.T) {
	t.Parallel()

	th := test.Setup(t, test.WithBuiltExecutable())
	releaseFile := filepath.Join(t.TempDir(), "release-child")
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("done"), 0600)
	})

	// Hold the child open until the test explicitly releases it so Windows can
	// observe persisted SubRuns without racing the child completion.
	th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "child-slow", fmt.Appendf(nil, `
steps:
  - name: slow-step
    run: %q
`, waitForFileScript(releaseFile, 100*time.Millisecond)))

	// The preceding step must run long enough for the one-shot 100ms status timer
	// to fire (and exhaust itself) BEFORE run-child starts. This replicates the
	// production scenario where the bug manifests.
	parent := th.DAG(t, fmt.Sprintf(`
type: graph
steps:
  - name: pre-step
    run: %q
  - name: run-child
    action: dag.run
    with:
      dag: child-slow
    depends:
      - pre-step
`, test.Sleep(time.Second)))

	a := parent.Agent()
	runErr := make(chan error, 1)
	go func() {
		runErr <- a.Run(parent.Context)
	}()

	// SubRuns must be visible in persisted history before the child DAG completes.
	// RecentStatuses observes the same persisted status returned by the API.
	require.Eventually(t, func() bool {
		statuses, err := th.DAGRunRepository.RecentStatuses(th.Context, parent.Name, 1)
		if err != nil {
			return false
		}
		if len(statuses) == 0 || statuses[0].Status != ir.Running {
			return false
		}
		for _, node := range statuses[0].Nodes {
			if node.Step.Name == "run-child" && node.Status == ir.NodeRunning {
				return len(node.SubRuns) > 0
			}
		}
		return false
	}, subDAGVisibleTimeout(), 100*time.Millisecond,
		"SubRuns must be present in stored status while subDAG step is running")

	require.NoError(t, os.WriteFile(releaseFile, []byte("done"), 0600))
	require.NoError(t, <-runErr)
}

func TestAgent_LocalSubDAGRunDoesNotRequireDaguExecutable(t *testing.T) {
	t.Parallel()

	const parentRunID = "parent-run-in-process"

	th := test.Setup(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Paths.Executable = filepath.Join(t.TempDir(), "missing-dagu")
		}),
	)

	th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "child-in-process", []byte(`
params:
  - TARGET: default
steps:
  - name: emit
    run: echo "child=${TARGET}"
    output: RESULT
`))

	parent := th.DAG(t, `
type: graph
steps:
  - name: run-child
    action: dag.run
    with:
      dag: child-in-process
      params:
        TARGET: from-parent
`)

	a := parent.Agent(test.WithDAGRunID(parentRunID))
	a.RunSuccess(t)

	status := a.Status(parent.Context)
	require.Len(t, status.Nodes, 1)
	require.Len(t, status.Nodes[0].SubRuns, 1)

	subRun := status.Nodes[0].SubRuns[0]
	attempt, err := th.DAGRunRepository.FindSubAttempt(
		th.Context,
		ir.NewDAGRunRef(parent.Name, parentRunID),
		subRun.DAGRunID,
	)
	require.NoError(t, err)

	childStatus, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, childStatus.Status)
	require.Equal(t, []string{"TARGET=from-parent"}, childStatus.ParamsList)
	require.Len(t, childStatus.Nodes, 1)
	require.NotNil(t, childStatus.Nodes[0].OutputVariables)
	result, ok := childStatus.Nodes[0].OutputVariables.Load("RESULT")
	require.True(t, ok)
	require.Equal(t, "RESULT=child=from-parent", result)
}

// The parent step's timeout ends its in-process child through the child
// run's context deadline. The child ends aborted, as it does on a worker.
func TestAgent_LocalSubDAGRunAbortsOnParentTimeout(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the child step is a POSIX sleep")
	}

	const parentRunID = "parent-run-timeout"
	th := test.Setup(t)
	th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "child-timeout", []byte(`
steps:
  - name: wait
    run: sleep 30
`))
	parent := th.DAG(t, `
steps:
  - name: run-child
    action: dag.run
    timeout_sec: 1
    with:
      dag: child-timeout
`)

	a := parent.Agent(test.WithDAGRunID(parentRunID))
	require.Error(t, a.Run(parent.Context))

	status := a.Status(parent.Context)
	require.Len(t, status.Nodes, 1)
	require.Len(t, status.Nodes[0].SubRuns, 1)
	attempt, err := th.DAGRunRepository.FindSubAttempt(
		th.Context,
		ir.NewDAGRunRef(parent.Name, parentRunID),
		status.Nodes[0].SubRuns[0].DAGRunID,
	)
	require.NoError(t, err)
	childStatus, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Aborted, childStatus.Status)
}

func TestAgent_LocalSubDAGRunSetsArtifactDir(t *testing.T) {
	t.Parallel()

	const parentRunID = "parent-run-artifact"

	th := test.Setup(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Paths.Executable = filepath.Join(t.TempDir(), "missing-dagu")
		}),
	)

	th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "child-artifact", []byte(`
steps:
  - name: write
    action: artifact.write
    with:
      path: reports/summary.txt
      content: child artifact
`))

	parent := th.DAG(t, `
type: graph
steps:
  - name: run-child
    action: dag.run
    with:
      dag: child-artifact
`)

	a := parent.Agent(test.WithDAGRunID(parentRunID))
	a.RunSuccess(t)

	status := a.Status(parent.Context)
	require.Len(t, status.Nodes, 1)
	require.Len(t, status.Nodes[0].SubRuns, 1)

	subRun := status.Nodes[0].SubRuns[0]
	attempt, err := th.DAGRunRepository.FindSubAttempt(
		th.Context,
		ir.NewDAGRunRef(parent.Name, parentRunID),
		subRun.DAGRunID,
	)
	require.NoError(t, err)

	childStatus, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, childStatus.Status)
	require.NotEmpty(t, childStatus.ArchiveDir)

	data, err := os.ReadFile(filepath.Join(childStatus.ArchiveDir, "reports", "summary.txt"))
	require.NoError(t, err)
	require.Equal(t, "child artifact", string(data))
}

func TestAgent_DAGEnqueueQueuesChildWithoutWaiting(t *testing.T) {
	t.Parallel()

	th := test.Setup(t)
	releaseFile := filepath.Join(t.TempDir(), "release-child")
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("done"), 0600)
	})

	th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "child-enqueued", fmt.Appendf(nil, `
params:
  - TARGET: default
  - OTHER: keep
steps:
  - name: wait
    run: %q
`, waitForFileScript(releaseFile, 100*time.Millisecond)))

	parent := th.DAG(t, `
type: graph
steps:
  - name: enqueue-child
    action: dag.enqueue
    with:
      dag: child-enqueued
      params:
        TARGET: async
      queue: background
`)

	a := parent.Agent()
	a.RunSuccess(t)

	status := a.Status(parent.Context)
	require.Len(t, status.Nodes, 1)
	require.Len(t, status.Nodes[0].SubRuns, 1)
	subRun := status.Nodes[0].SubRuns[0]
	require.Equal(t, "child-enqueued", subRun.DAGName)
	require.Contains(t, subRun.Params, `TARGET="async"`)

	items, err := th.QueueStore.List(th.Context, "background")
	require.NoError(t, err)
	require.Len(t, items, 1)

	ref, err := items[0].Data()
	require.NoError(t, err)
	require.Equal(t, ir.NewDAGRunRef("child-enqueued", subRun.DAGRunID), *ref)

	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, *ref)
	require.NoError(t, err)
	childStatus, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, childStatus.Status)
	require.Equal(t, ir.TriggerTypeSubDAG, childStatus.TriggerType)
	require.Equal(t, []string{"TARGET=async", "OTHER=keep"}, childStatus.ParamsList)
	require.Equal(t, *ref, childStatus.Root)
	require.True(t, childStatus.Parent.Zero())
}

func TestAgent_DAGEnqueueQueuedChildRunsFromQueue(t *testing.T) {
	t.Parallel()

	outputFile := filepath.Join(t.TempDir(), "child-output")
	th := test.Setup(t,
		test.WithBuiltExecutable(),
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Queues.Enabled = true
			cfg.Queues.Config = append(cfg.Queues.Config, config.QueueConfig{
				Name:          "background",
				MaxActiveRuns: 1,
			})
		}),
	)

	// The queued child runs in a process that reads the default namespace's
	// profiles.
	profileStore := file.NewProfileStore(
		th.Context,
		th.Config,
		file.NewNamespaceBackend(th.NamespacePaths).Collection(persis.CollectionProfiles),
	)
	prof, err := profilepkg.New(profilepkg.CreateInput{
		Name:      "prod",
		CreatedBy: "alice",
	}, time.Now().UTC())
	require.NoError(t, err)
	require.NoError(t, profileStore.Create(th.Context, prof))

	th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "child-queue-exec", fmt.Appendf(nil, `
params:
  - TARGET: default
steps:
  - name: write-output
    run: %q
`, writeEnvFileCommand(outputFile, ir.ParallelItemVariable)))

	parent := th.DAG(t, `
type: graph
steps:
  - name: enqueue-child
    action: dag.enqueue
    with:
      dag: child-queue-exec
      queue: background
      params:
        TARGET: async
    parallel:
      items:
        - preserved-item
`)

	a := parent.Agent(test.WithAgentOptions(agent.Options{
		ProfileStore: profileStore,
		ProfileName:  "prod",
	}))
	a.RunSuccess(t)

	status := a.Status(parent.Context)
	require.Len(t, status.Nodes, 1)
	require.Len(t, status.Nodes[0].SubRuns, 1)
	subRun := status.Nodes[0].SubRuns[0]
	require.Equal(t, "preserved-item", subRun.ParallelItem)
	ref := ir.NewDAGRunRef("child-queue-exec", subRun.DAGRunID)
	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ref)
	require.NoError(t, err)
	queuedStatus, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, "preserved-item", queuedStatus.ParallelItem)

	dagExecutor := scheduler.NewDAGExecutor(
		nil,
		launcher.NewSubCmdBuilder(th.Config),
		th.Config.DefaultExecMode,
		th.Config.Paths.BaseConfig,
		nil,
	)
	processor := scheduler.NewQueueProcessor(
		th.QueueStore,
		th.DAGRunRepository,
		th.ProcRepository,
		dagExecutor,
		th.Config.Queues,
		scheduler.WithBackoffConfig(scheduler.BackoffConfig{
			InitialInterval: 100 * time.Millisecond,
			MaxInterval:     250 * time.Millisecond,
			MaxRetries:      20,
		}),
	)
	processor.ProcessQueueItems(th.Context, "background")

	require.Eventually(t, func() bool {
		childStatus, err := th.DAGRunMgr.GetSavedStatus(th.Context, ref)
		return err == nil && childStatus.Status == ir.Succeeded
	}, subDAGVisibleTimeout(), 100*time.Millisecond)
	output, err := os.ReadFile(outputFile)
	require.NoError(t, err)
	require.Equal(t, "preserved-item", string(output))

	childStatus, err := th.DAGRunMgr.GetSavedStatus(th.Context, ref)
	require.NoError(t, err)
	require.Equal(t, "prod", childStatus.ProfileName)
	require.Equal(t, "preserved-item", childStatus.ParallelItem)

	require.Eventually(t, func() bool {
		processor.ProcessQueueItems(th.Context, "background")
		length, err := th.QueueStore.Len(th.Context, "background")
		return err == nil && length == 0
	}, subDAGVisibleTimeout(), 100*time.Millisecond)
}

func subDAGVisibleTimeout() time.Duration {
	if runtime.GOOS == "windows" {
		return 90 * time.Second
	}
	return 10 * time.Second
}

type failingWorkDirStore struct {
	dir           string
	snapshotErr   error
	snapshotCalls int
}

func (s *failingWorkDirStore) Materialize(context.Context, dagrun.WorkDirRef) (string, error) {
	return s.dir, nil
}

func (s *failingWorkDirStore) Snapshot(context.Context, dagrun.WorkDirRef, string) error {
	s.snapshotCalls++
	return s.snapshotErr
}

func (*failingWorkDirStore) Remove(context.Context, dagrun.WorkDirRef) error {
	return nil
}
