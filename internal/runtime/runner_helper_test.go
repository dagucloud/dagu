// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/chat"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Executor types of the in-process actions that successStep, failStep, and
// waitStep run.
const (
	succeedExecutorType = "test-succeed"
	failExecutorType    = "test-fail"
)

// inProcessExecutor finishes at once without starting a process. Like a
// process start, it fails with its context's error once that context ends.
type inProcessExecutor struct {
	err error
}

func (inProcessExecutor) SetStdout(io.Writer) {}

func (inProcessExecutor) SetStderr(io.Writer) {}

func (inProcessExecutor) Kill(os.Signal) error { return nil }

func (e inProcessExecutor) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.err
}

func registerInProcessExecutor(executorType string, err error) {
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return inProcessExecutor{err: err}, nil
	}, nil, registry.ExecutorCapabilities{})
}

// failAfterContextExecutor runs until its context ends, waits for linger,
// and then fails with an error of its own, as a process killed by its
// context reports its exit.
type failAfterContextExecutor struct {
	linger time.Duration
}

func (failAfterContextExecutor) SetStdout(io.Writer) {}

func (failAfterContextExecutor) SetStderr(io.Writer) {}

func (failAfterContextExecutor) Kill(os.Signal) error { return nil }

func (e failAfterContextExecutor) Run(ctx context.Context) error {
	<-ctx.Done()
	time.Sleep(e.linger)
	return errors.New("signal: killed")
}

// registerFailAfterContextExecutor registers a failAfterContextExecutor
// for one test and returns its type.
func registerFailAfterContextExecutor(t *testing.T, linger time.Duration) string {
	t.Helper()
	executorType := "test-fail-after-context-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return failAfterContextExecutor{linger: linger}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	return executorType
}

// unsettledAfterContextExecutor runs until its context ends and then fails
// unsettled, as an action that could not confirm a change it started.
type unsettledAfterContextExecutor struct {
	failAfterContextExecutor
}

func (e unsettledAfterContextExecutor) Run(ctx context.Context) error {
	return runtimeexec.Unsettled(e.failAfterContextExecutor.Run(ctx))
}

// registerUnsettledAfterContextExecutor registers an
// unsettledAfterContextExecutor for one test and returns its type.
func registerUnsettledAfterContextExecutor(t *testing.T) string {
	t.Helper()
	executorType := "test-unsettled-after-context-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return unsettledAfterContextExecutor{}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	return executorType
}

// slowCloseExecutor ends at once with the error of an inProcessExecutor and
// closes only when the context it was made with ends, as an executor whose
// cleanup outlasts the step's timeout.
type slowCloseExecutor struct {
	inProcessExecutor
	ctx context.Context
}

func (e slowCloseExecutor) Close() error {
	<-e.ctx.Done()
	return nil
}

// registerSlowCloseExecutor registers a slowCloseExecutor that ends with err
// for one test. It returns the executor type and the number of attempts.
func registerSlowCloseExecutor(t *testing.T, err error) (string, *atomic.Int32) {
	t.Helper()
	executorType := "test-slow-close-" + t.Name()
	attempts := new(atomic.Int32)
	runtimeexec.RegisterExecutor(executorType, func(ctx context.Context, _ ir.Step) (runtimeexec.Executor, error) {
		attempts.Add(1)
		return slowCloseExecutor{inProcessExecutor: inProcessExecutor{err: err}, ctx: ctx}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	return executorType, attempts
}

// timedOutChildRuns runs the child runs of a parallel step by their params.
// In the first attempt of the step, "slow" runs until its context ends and
// stops a while later, as a child on another host does. It stops aborted,
// or with no result when lost is set, as when nothing confirms the stop.
// "stuck" runs on after its context ends, until done closes. "unsettled"
// fails unsettled at once, and "unknown" returns no result at once. Other
// runs succeed at once.
type timedOutChildRuns struct {
	childRuns
	lost bool
	done <-chan struct{}
	// stopping, when set, is closed once the context of "stuck" has ended.
	stopping chan struct{}

	mu      sync.Mutex
	running map[string]bool
	slow    int
	// overlapped is set when a child run starts while an earlier attempt
	// of it still runs.
	overlapped bool
}

func (c *timedOutChildRuns) Run(ctx context.Context, req runtimeexec.SubWorkflowRequest) (*ir.RunStatus, error) {
	c.record(req.RunID)
	c.mu.Lock()
	if c.running == nil {
		c.running = make(map[string]bool)
	}
	c.overlapped = c.overlapped || c.running[req.RunID]
	c.running[req.RunID] = true
	if req.Params == "slow" {
		c.slow++
	}
	hang := req.Params == "slow" && c.slow == 1
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.running, req.RunID)
		c.mu.Unlock()
	}()

	status := &ir.RunStatus{Name: req.DAG.Name, DAGRunID: req.RunID, Status: ir.Succeeded}
	switch {
	case req.Params == "unsettled":
		status.Status, status.Unsettled = ir.Failed, true
		return status, errors.New("unconfirmed change")
	case req.Params == "unknown":
		return nil, errors.New("status unknown")
	case req.Params == "stuck":
		<-ctx.Done()
		if c.stopping != nil {
			close(c.stopping)
		}
		<-c.done
		return nil, ctx.Err()
	case hang:
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		if c.lost {
			return nil, errors.New("cancellation timed out")
		}
		status.Status = ir.Aborted
		return status, ctx.Err()
	}
	return status, nil
}

func (c *timedOutChildRuns) hasOverlapped() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.overlapped
}

// newParallelPlan returns a plan of step, which runs the child DAG "child"
// through runs once for each of items.
func (th testHelper) newParallelPlan(t *testing.T, runs runtimeexec.SubWorkflowRunner, step ir.Step, items ...string) planHelper {
	t.Helper()
	step.ExecutorConfig.Type = ir.ExecutorTypeParallel
	step.Parallel = &ir.ParallelConfig{}
	for _, item := range items {
		step.Parallel.Items = append(step.Parallel.Items, ir.ParallelItem{Value: item})
	}
	return th.newCallPlan(t, runs, step, "")
}

// newCallPlan returns a plan of step, which runs the child DAG "child" with
// params through runs.
func (th testHelper) newCallPlan(t *testing.T, runs runtimeexec.SubWorkflowRunner, step ir.Step, params string) planHelper {
	t.Helper()
	if step.ExecutorConfig.Type == "" {
		step.ExecutorConfig.Type = ir.ExecutorTypeDAG
	}
	step.SubDAG = &ir.SubDAG{Name: "child", Params: params}
	th.Context = runtimeexec.WithSubWorkflowRunner(th.Context, runs)
	ph := th.newPlan(t, step)
	ph.steps = []ir.Step{step}
	ph.localDAGs = map[string]*ir.DAG{
		"child": {Name: "child", YamlData: []byte("name: child\nsteps:\n  - run: \"true\"\n")},
	}
	ph.contextOpts = []runtime.ContextOption{
		runtime.WithRootDAGRun(runtime.NewDAGRunRef("test_dag", th.cfg.DAGRunID)),
	}
	// Long enough for a child run to stop on a busy host.
	ph.maxCleanUpTime = time.Second
	return ph
}

// runWithDeadline runs plan, with the given DAG preconditions, on a context
// with the given deadline, as an agent gives the runner the deadline of its
// run, and returns the run's context and error.
func runWithDeadline(t *testing.T, r testHelper, plan planHelper, deadline time.Duration, conditions ...*ir.Condition) (context.Context, error) {
	t.Helper()
	deadlineCtx, cancel := context.WithTimeout(plan.Context, deadline)
	t.Cleanup(cancel)
	plan.Context = deadlineCtx
	ctx := dagPreconditionContext(r, plan, conditions...)
	return ctx, r.runner.Run(ctx, plan.Plan, nil)
}

// successStep and failStep return steps whose actions succeed, or fail with
// exit code 1, without starting a process. A test of what a process does
// builds its step with withCommand or withScript.
func successStep(name string, depends ...string) ir.Step {
	return newStep(name, withDepends(depends...), withExecutorType(succeedExecutorType))
}

func failStep(name string, depends ...string) ir.Step {
	return newStep(name, withDepends(depends...), withExecutorType(failExecutorType))
}

// waitStep returns a step that succeeds in process and then waits for
// approval.
func waitStep(name string, depends ...string) ir.Step {
	return newStep(name, withDepends(depends...), withExecutorType(succeedExecutorType), withApproval(&ir.ApprovalConfig{}))
}

type stepOption func(*ir.Step)

func withDepends(depends ...string) stepOption {
	return func(step *ir.Step) {
		step.Depends = depends
	}
}

func withContinueOn(c ir.ContinueOn) stepOption {
	return func(step *ir.Step) {
		step.ContinueOn = c
	}
}

func withFailOn(f ir.FailOn) stepOption {
	return func(step *ir.Step) {
		step.FailOn = f
	}
}

func withRetryPolicy(limit int, interval time.Duration) stepOption {
	return func(step *ir.Step) {
		step.RetryPolicy.Limit = limit
		step.RetryPolicy.Interval = interval
	}
}

func withRepeatPolicy(repeat bool, interval time.Duration) stepOption {
	return func(step *ir.Step) {
		if repeat {
			step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
		}
		step.RepeatPolicy.Interval = interval
	}
}

func withPrecondition(condition *ir.Condition) stepOption {
	return func(step *ir.Step) {
		step.Preconditions = []*ir.Condition{condition}
	}
}

func withScript(script string) stepOption {
	return func(step *ir.Step) {
		step.Script = script
	}
}

func withWorkingDir(dir string) stepOption {
	return func(step *ir.Step) {
		step.Dir = dir
	}
}

func withOutput(output string) stepOption {
	return func(step *ir.Step) {
		step.Output = output
	}
}

func withStdout(stdout string) stepOption {
	return func(step *ir.Step) {
		step.Stdout = stdout
	}
}

func withStderr(stderr string) stepOption {
	return func(step *ir.Step) {
		step.Stderr = stderr
	}
}

func withStdin(stdin string) stepOption {
	return func(step *ir.Step) {
		step.Stdin = stdin
	}
}

func withEnvVars(envs ...string) stepOption {
	return func(step *ir.Step) {
		step.Env = append(step.Env, envs...)
	}
}

// parseCommand parses a command string into a CommandEntry.
func parseCommand(command string) ir.CommandEntry {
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

func withCommand(command string) stepOption {
	return func(step *ir.Step) {
		step.Commands = []ir.CommandEntry{parseCommand(command)}
	}
}

func withShell(shell string) stepOption {
	return func(step *ir.Step) {
		step.Shell = shell
	}
}

func sequentialGuardScript(name, lockDir string) string {
	if windowsShellTest() {
		return fmt.Sprintf(`
			$lockFile = %s
			try {
				$lock = [System.IO.File]::Open($lockFile, [System.IO.FileMode]::CreateNew, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
			} catch [System.IO.IOException] {
				Write-Error "sequential step %s overlapped another active step"
				exit 1
			}
			try {
				%s
			} finally {
				$lock.Dispose()
				Remove-Item -LiteralPath $lockFile -Force -ErrorAction SilentlyContinue
			}
		`, test.PowerShellQuote(shellTestPath(lockDir)), name,
			test.Sleep(platformTestDuration(300*time.Millisecond, 600*time.Millisecond)))
	}

	return fmt.Sprintf(`
		lock_dir=%s
		if ! mkdir "$lock_dir"; then
			echo "sequential step %s overlapped another active step" >&2
			exit 1
		fi
		trap 'rmdir "$lock_dir"' EXIT
		%s
	`, test.PosixQuote(lockDir), name, test.Sleep(300*time.Millisecond))
}

func concurrentBarrierScript(name, readyDir string, readyCount int, timeout time.Duration) string {
	timeoutSeconds := int(timeout / time.Second)
	if timeout%time.Second != 0 {
		timeoutSeconds++
	}
	if windowsShellTest() {
		return fmt.Sprintf(`
			$readyDir = %s
			New-Item -ItemType Directory -Path $readyDir -Force | Out-Null
			New-Item -ItemType File -Path (Join-Path $readyDir %s) -Force | Out-Null
			$deadline = (Get-Date).AddSeconds(%d)
			while (@(Get-ChildItem -LiteralPath $readyDir -File).Count -lt %d) {
				if ((Get-Date) -ge $deadline) {
					Write-Error "concurrent step %s did not observe all active steps"
					exit 1
				}
				Start-Sleep -Milliseconds 50
			}
		`, test.PowerShellQuote(shellTestPath(readyDir)), test.PowerShellQuote(name),
			timeoutSeconds, readyCount, name)
	}

	return fmt.Sprintf(`
		ready_dir=%s
		mkdir -p "$ready_dir"
		: > "$ready_dir/%s"
		deadline=$(( $(date +%%s) + %d ))
		while true; do
			ready_count=$(find "$ready_dir" -type f | wc -l | tr -d '[:space:]')
			if [ "$ready_count" -ge %d ]; then
				break
			fi
			if [ "$(date +%%s)" -ge "$deadline" ]; then
				echo "concurrent step %s did not observe all active steps" >&2
				exit 1
			fi
			%s
		done
	`, test.PosixQuote(readyDir), name, timeoutSeconds, readyCount, name,
		test.Sleep(50*time.Millisecond))
}

func withID(id string) stepOption {
	return func(step *ir.Step) {
		step.ID = id
	}
}

func withApproval(approval *ir.ApprovalConfig) stepOption {
	return func(step *ir.Step) {
		step.Approval = approval
	}
}

func withHumanTask(task *ir.HumanTaskConfig) stepOption {
	return func(step *ir.Step) {
		step.HumanTask = task
	}
}

func withStepTimeout(d time.Duration) stepOption {
	return func(step *ir.Step) {
		step.Timeout = d
	}
}

func newStep(name string, opts ...stepOption) ir.Step {
	step := ir.Step{Name: name}
	for _, opt := range opts {
		opt(&step)
	}

	return step
}

type testHelper struct {
	test.Helper

	runner *runtime.Runner
	cfg    *runtime.Config
}

type runnerOption func(*runtime.Config)

func withTimeout(d time.Duration) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.Timeout = d
	}
}

func withMaxActiveRuns(n int) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.MaxActiveSteps = n
	}
}

func withForcedStatus(status ir.Status) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.ForcedStatus = &status
	}
}

func withDAGAutoRetry(count, limit int, isRoot bool) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.DAGRunAutoRetryCount = count
		cfg.DAGRunAutoRetryLimit = limit
		cfg.DAGRunIsRoot = isRoot
	}
}

func newHandlerStep(_ *testing.T, name, id, command string) ir.Step {
	return ir.Step{
		Name:     name,
		ID:       id,
		Commands: []ir.CommandEntry{parseCommand(command)},
	}
}

func withOnInit(step ir.Step) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.OnInit = &step
	}
}

func withSkipHandlers() runnerOption {
	return func(cfg *runtime.Config) {
		cfg.SkipHandlers = true
	}
}

// withSkipWaits skips waits for every step except the kept ones.
func withSkipWaits(kept ...string) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.SkipWaits = true
		cfg.KeepWaits = kept
	}
}

func withDelay(d time.Duration) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.Delay = d
	}
}

func withOnSuccess(step ir.Step) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.OnSuccess = &step
	}
}

func withOnFailure(step ir.Step) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.OnFailure = &step
	}
}

func withOnExit(step ir.Step) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.OnExit = &step
	}
}

func withOnAbort(step ir.Step) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.OnAbort = &step
	}
}

func setupRunner(t *testing.T, opts ...runnerOption) testHelper {
	t.Helper()

	th := test.Setup(t)

	cfg := &runtime.Config{
		LogDir:     th.Config.Paths.LogDir,
		DAGRunID:   uuid.Must(uuid.NewV7()).String(),
		AttemptID:  testAttemptID,
		SaveStatus: func(context.Context) error { return nil },
	}
	for _, opt := range opts {
		opt(cfg)
	}
	r := runtime.New(cfg)

	return testHelper{
		Helper: th,
		runner: r,
		cfg:    cfg,
	}
}

const testAttemptID = "attempt"

// failureOf returns the name of the failure that a step ended with, or "".
func failureOf(plan *runtime.Plan, step string) string {
	state := plan.GetNodeByName(step).State()
	if state.Status != ir.NodeFailed {
		return ""
	}
	return ir.FailureID(testAttemptID, state.Epoch)
}

// rerun asks the running plan to run a failed step again until it decides, and
// returns the answer.
func (th testHelper) rerun(ctx context.Context, plan *runtime.Plan, step, failure string) ir.CommandAnswer {
	cmd, err := dagrun.NewRerunCommand(dagrun.Target{Step: step, Failure: failure}, dagrun.RerunOptions{}, "", time.Now())
	return th.answer(ctx, plan, cmd, err)
}

// setResult does the same for a result that replaces the failure of a step.
func (th testHelper) setResult(ctx context.Context, plan *runtime.Plan, step, failure string, result dagrun.StepResult) ir.CommandAnswer {
	cmd, err := dagrun.NewResultCommand(dagrun.Target{Step: step, Failure: failure}, result, "", time.Now())
	return th.answer(ctx, plan, cmd, err)
}

func (th testHelper) answer(ctx context.Context, plan *runtime.Plan, cmd dagrun.Command, err error) ir.CommandAnswer {
	for err == nil && ctx.Err() == nil {
		err := th.runner.AnswerCommand(ctx, plan, cmd)
		if errors.Is(err, dagrun.ErrStepsEnded) {
			break
		}
		if err == nil {
			answers := th.runner.Answers()
			return answers[slices.IndexFunc(answers, func(a ir.CommandAnswer) bool { return a.ID == cmd.ID })]
		}
	}
	return ir.CommandAnswer{Verdict: ir.CommandRefused, Reason: dagrun.RefusedEnded}
}

func platformTestDuration(nonWindows, windows time.Duration) time.Duration {
	if windowsShellTest() {
		return windows
	}
	return nonWindows
}

func (th testHelper) newPlan(t *testing.T, steps ...ir.Step) planHelper {
	t.Helper()

	plan, err := runtime.NewPlan(steps...)
	require.NoError(t, err)

	return planHelper{
		testHelper: th,
		Plan:       plan,
		workDir:    t.TempDir(),
	}
}

type planHelper struct {
	testHelper
	*runtime.Plan
	workDir string
	// steps are the steps of the DAG the run context carries.
	steps []ir.Step
	// localDAGs are the local DAGs of the DAG the run context carries.
	localDAGs map[string]*ir.DAG
	// handlerOn are the handlers of the DAG the run context carries.
	handlerOn ir.HandlerOn
	// contextOpts are applied to the run context.
	contextOpts []runtime.ContextOption
	// maxOutputSize is the max output size of the DAG the run context carries.
	maxOutputSize int
	// harnesses are the harnesses of the DAG the run context carries.
	harnesses ir.HarnessDefinitions
	// maxCleanUpTime is the max clean up time of the DAG the run context
	// carries.
	maxCleanUpTime time.Duration
}

func (ph planHelper) assertRun(t *testing.T, expectedStatus ir.Status) runResult {
	t.Helper()

	ctx, result := ph.run()
	err := result.Error

	switch expectedStatus {
	case ir.Succeeded, ir.Aborted, ir.Waiting, ir.Rejected:
		require.NoError(t, err)

	case ir.Failed:
		require.Error(t, err)

	case ir.PartiallySucceeded:
		// A failed step allowed to continue reports an error; a step an
		// executor marked partially succeeded does not.

	case ir.Running, ir.NotStarted, ir.Queued:
		t.Errorf("unexpected status %s", expectedStatus)

	}

	require.Equal(t, expectedStatus.String(), ph.runner.Status(ctx, ph.Plan).String(),
		"expected status %s, got %s", expectedStatus, ph.runner.Status(ctx, ph.Plan))

	return result
}

// run runs the plan to its end, and returns the context of the run and its
// result, whatever its status.
func (ph planHelper) run() (context.Context, runResult) {
	dag := &ir.DAG{Name: "test_dag", WorkingDir: ph.workDir, Steps: ph.steps, LocalDAGs: ph.localDAGs, HandlerOn: ph.handlerOn, MaxOutputSize: ph.maxOutputSize, Harnesses: ph.harnesses, MaxCleanUpTime: ph.maxCleanUpTime}
	logFilename := fmt.Sprintf("%s_%s.log", dag.Name, ph.cfg.DAGRunID)
	logFilePath := path.Join(ph.cfg.LogDir, logFilename)

	ctx := runtime.NewContext(ph.Context, dag, ph.cfg.DAGRunID, logFilePath, ph.contextOpts...)

	progressCh := make(chan runtime.ProgressUpdate)
	drained := drainProgress(progressCh)

	err := ph.runner.Run(ctx, ph.Plan, progressCh)

	close(progressCh)

	return ctx, runResult{
		planHelper: ph,
		Done:       <-drained,
		Error:      err,
	}
}

func (ph planHelper) signal(sig syscall.Signal) {
	ph.runner.Signal(ph.Context, ph.Plan, sig, nil, false)
}

func (ph planHelper) cancel(t *testing.T) {
	t.Helper()

	ph.runner.Cancel(ph.Plan)
}

type runResult struct {
	planHelper
	Done  []*runtime.Node
	Error error
}

func (rr runResult) assertNodeStatus(t *testing.T, stepName string, expected ir.NodeStatus) {
	t.Helper()

	target := rr.GetNodeByName(stepName)
	if target == nil {
		if rr.cfg.OnExit != nil && rr.cfg.OnExit.Name == stepName {
			target = rr.runner.HandlerNode(ir.HandlerOnExit)
		}
		if rr.cfg.OnSuccess != nil && rr.cfg.OnSuccess.Name == stepName {
			target = rr.runner.HandlerNode(ir.HandlerOnSuccess)
		}
		if rr.cfg.OnFailure != nil && rr.cfg.OnFailure.Name == stepName {
			target = rr.runner.HandlerNode(ir.HandlerOnFailure)
		}
		if rr.cfg.OnAbort != nil && rr.cfg.OnAbort.Name == stepName {
			target = rr.runner.HandlerNode(ir.HandlerOnAbort)
		}
	}

	require.NotNil(t, target, "step %s not found", stepName)
	require.Equal(t, expected.String(), target.State().Status.String(), "expected status %q, got %q", expected.String(), target.State().Status.String())
}

func (rr runResult) nodeByName(t *testing.T, stepName string) *runtime.Node {
	t.Helper()

	if node := rr.GetNodeByName(stepName); node != nil {
		return node
	}

	if rr.cfg.OnExit != nil && rr.cfg.OnExit.Name == stepName {
		return rr.runner.HandlerNode(ir.HandlerOnExit)
	}
	if rr.cfg.OnSuccess != nil && rr.cfg.OnSuccess.Name == stepName {
		return rr.runner.HandlerNode(ir.HandlerOnSuccess)
	}
	if rr.cfg.OnFailure != nil && rr.cfg.OnFailure.Name == stepName {
		return rr.runner.HandlerNode(ir.HandlerOnFailure)
	}
	if rr.cfg.OnAbort != nil && rr.cfg.OnAbort.Name == stepName {
		return rr.runner.HandlerNode(ir.HandlerOnAbort)
	}

	require.FailNow(t, "step not found", "step %s not found in nodes", stepName)
	return nil
}

// mockMessagesHandler is a mock implementation of ChatMessagesHandler for testing.
type mockMessagesHandler struct {
	messages map[string][]ir.LLMMessage
	readErr  error
	// readFailures is how many reads fail before reads succeed.
	readFailures int
	writeErr     error
	writeCalls   int
}

var _ runtime.ChatMessagesHandler = (*mockMessagesHandler)(nil)

func newMockMessagesHandler() *mockMessagesHandler {
	return &mockMessagesHandler{
		messages: make(map[string][]ir.LLMMessage),
	}
}

func (m *mockMessagesHandler) ReadStepMessages(_ context.Context, stepName string) ([]ir.LLMMessage, error) {
	if m.readFailures > 0 {
		m.readFailures--
		return nil, errors.New("read")
	}
	if m.readErr != nil {
		return nil, m.readErr
	}
	return m.messages[stepName], nil
}

func (m *mockMessagesHandler) WriteStepMessages(_ context.Context, stepName string, messages []ir.LLMMessage) error {
	m.writeCalls++
	if m.writeErr != nil {
		return m.writeErr
	}
	m.messages[stepName] = messages
	return nil
}

func withMessagesHandler(handler runtime.ChatMessagesHandler) runnerOption {
	return func(cfg *runtime.Config) {
		cfg.MessagesHandler = handler
	}
}

func withExecutorType(t string) stepOption {
	return func(step *ir.Step) {
		step.ExecutorConfig.Type = t
	}
}

func chatStep(name string, depends ...string) ir.Step {
	return newStep(name, withDepends(depends...), withExecutorType(ir.ExecutorTypeChat))
}

// waitForNodeStatus polls until the named node reaches the given status or
// the timeout expires.
func waitForNodeStatus(plan *runtime.Plan, name string, status ir.NodeStatus, timeout time.Duration) {
	deadline := time.After(timeout)
	for {
		if node := plan.GetNodeByName(name); node != nil && node.State().Status == status {
			return
		}
		select {
		case <-deadline:
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// waitForNodeDoneCount polls until the named node's DoneCount reaches at
// least the given value or the timeout expires.
func waitForNodeDoneCount(plan *runtime.Plan, name string, minCount int, timeout time.Duration) {
	_ = waitForNodeDoneCountAtLeast(plan, name, minCount, timeout)
}

func waitForNodeDoneCountAtLeast(plan *runtime.Plan, name string, minCount int, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		if node := plan.GetNodeByName(name); node != nil && node.State().DoneCount >= minCount {
			return true
		}
		select {
		case <-deadline:
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func waitForNodeRepeatScheduled(plan *runtime.Plan, name string, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		if node := plan.GetNodeByName(name); node != nil && node.State().DoneCount >= 1 && node.State().Repeated {
			return true
		}
		select {
		case <-deadline:
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// waitForFile reports whether path exists before the timeout expires.
func waitForFile(path string, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		select {
		case <-deadline:
			return false
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// waitForHandlerNodeStatus polls until the runner's handler node for the given
// handler type reaches the specified status or the timeout expires.
func waitForHandlerNodeStatus(r *runtime.Runner, handler ir.HandlerType, status ir.NodeStatus, timeout time.Duration) {
	deadline := time.After(timeout)
	for {
		if node := r.HandlerNode(handler); node != nil && node.State().Status == status {
			return
		}
		select {
		case <-deadline:
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// drainProgress consumes progress updates until ch is closed, acknowledging
// each one so the runner is never left waiting on a durability ack. The
// returned channel yields the nodes seen, in order, once ch is drained.
func drainProgress(ch chan runtime.ProgressUpdate) <-chan []*runtime.Node {
	drained := make(chan []*runtime.Node, 1)
	go func() {
		var nodes []*runtime.Node
		for update := range ch {
			update.Ack(nil)
			nodes = append(nodes, update.Node)
		}
		drained <- nodes
	}()
	return drained
}

func init() {
	chat.RegisterMockExecutors()
	registerInProcessExecutor(succeedExecutorType, nil)
	registerInProcessExecutor(failExecutorType, errors.New("exit status 1"))
}
