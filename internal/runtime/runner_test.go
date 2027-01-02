// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/computerhost"

	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/opencodehost"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/chat"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/stepmock"
	"github.com/dagucloud/dagu/v3/internal/runtime/transform"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stoppedStatusExecutor struct {
	ready    chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once
	stdout   io.Writer
	stderr   io.Writer
}

func newStoppedStatusExecutor() *stoppedStatusExecutor {
	return &stoppedStatusExecutor{
		ready:   make(chan struct{}),
		stopped: make(chan struct{}),
	}
}

func (e *stoppedStatusExecutor) SetStdout(out io.Writer) { e.stdout = out }

func (e *stoppedStatusExecutor) SetStderr(out io.Writer) { e.stderr = out }

func (e *stoppedStatusExecutor) Run(ctx context.Context) error {
	close(e.ready)

	select {
	case <-e.stopped:
		return fmt.Errorf("executor stopped")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *stoppedStatusExecutor) Kill(os.Signal) error {
	e.stopOnce.Do(func() {
		close(e.stopped)
	})
	return nil
}

func (e *stoppedStatusExecutor) DetermineNodeStatus() (ir.NodeStatus, error) {
	return ir.NodeFailed, nil
}

func registerStoppedStatusExecutor(t *testing.T) (string, <-chan *stoppedStatusExecutor) {
	t.Helper()

	executorType := "test-stopped-status-" + uuid.Must(uuid.NewV7()).String()
	execCh := make(chan *stoppedStatusExecutor, 1)
	runtimeexec.RegisterExecutor(
		executorType,
		func(context.Context, ir.Step) (runtimeexec.Executor, error) {
			exec := newStoppedStatusExecutor()
			execCh <- exec
			return exec, nil
		},
		nil,
		registry.ExecutorCapabilities{},
	)
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(executorType)
	})

	return executorType, execCh
}

// closingExecutor runs until finish is closed and returns success, or until
// its context ends. Closing it signals closing and waits for release, which
// holds the step between the return of its command and the end of its attempt.
type closingExecutor struct {
	running chan struct{}
	finish  chan struct{}
	closing chan struct{}
	release chan struct{}
}

func (*closingExecutor) SetStdout(io.Writer) {}

func (*closingExecutor) SetStderr(io.Writer) {}

func (*closingExecutor) Kill(os.Signal) error { return nil }

func (e *closingExecutor) Run(ctx context.Context) error {
	close(e.running)
	select {
	case <-e.finish:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *closingExecutor) Close() error {
	close(e.closing)
	<-e.release
	return nil
}

func registerClosingExecutor(t *testing.T) (string, *closingExecutor) {
	t.Helper()

	executorType := "test-closing-" + uuid.Must(uuid.NewV7()).String()
	exec := &closingExecutor{
		running: make(chan struct{}),
		finish:  make(chan struct{}),
		closing: make(chan struct{}),
		release: make(chan struct{}),
	}
	runtimeexec.RegisterExecutor(
		executorType,
		func(context.Context, ir.Step) (runtimeexec.Executor, error) { return exec, nil },
		nil,
		registry.ExecutorCapabilities{},
	)
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(executorType)
	})

	return executorType, exec
}

// reportedStatusExecutor finishes at once and reports its own node status,
// as executors such as dag.run do.
type reportedStatusExecutor struct {
	status ir.NodeStatus
	err    error
}

func (reportedStatusExecutor) SetStdout(io.Writer) {}

func (reportedStatusExecutor) SetStderr(io.Writer) {}

func (reportedStatusExecutor) Run(context.Context) error { return nil }

func (reportedStatusExecutor) Kill(os.Signal) error { return nil }

func (e reportedStatusExecutor) DetermineNodeStatus() (ir.NodeStatus, error) {
	return e.status, e.err
}

func registerReportedStatusExecutor(t *testing.T, status ir.NodeStatus) string {
	t.Helper()

	return registerReportedResultExecutor(t, status, nil)
}

// registerReportedResultExecutor registers an executor that reports status
// and err as its result.
func registerReportedResultExecutor(t *testing.T, status ir.NodeStatus, err error) string {
	t.Helper()

	executorType := "test-reported-status-" + uuid.Must(uuid.NewV7()).String()
	runtimeexec.RegisterExecutor(
		executorType,
		func(context.Context, ir.Step) (runtimeexec.Executor, error) {
			return reportedStatusExecutor{status: status, err: err}, nil
		},
		nil,
		registry.ExecutorCapabilities{},
	)
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(executorType)
	})

	return executorType
}

// exitCodeExecutor fails and reports its exit code only through ExitCoder,
// leaving no exit status in the error text.
type exitCodeExecutor struct {
	code int
}

func (exitCodeExecutor) SetStdout(io.Writer) {}

func (exitCodeExecutor) SetStderr(io.Writer) {}

func (exitCodeExecutor) Run(context.Context) error { return errors.New("request rejected") }

func (exitCodeExecutor) Kill(os.Signal) error { return nil }

func (e exitCodeExecutor) ExitCode() int { return e.code }

func registerExitCodeExecutor(t *testing.T, code int) string {
	t.Helper()

	executorType := "test-exit-code-" + uuid.Must(uuid.NewV7()).String()
	runtimeexec.RegisterExecutor(
		executorType,
		func(context.Context, ir.Step) (runtimeexec.Executor, error) {
			return exitCodeExecutor{code: code}, nil
		},
		nil,
		registry.ExecutorCapabilities{},
	)
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(executorType)
	})

	return executorType
}

func shellTestPath(path string) string {
	return filepath.ToSlash(path)
}

func windowsShellTest() bool {
	return os.PathSeparator == '\\'
}

func trimmedCounterReadCommand(counterFile string) string {
	if windowsShellTest() {
		return fmt.Sprintf(
			"(& { $content = Get-Content -Raw -LiteralPath %s -ErrorAction SilentlyContinue; if ($null -eq $content) { '' } else { ([string]$content).TrimEnd([char]13, [char]10) } })",
			test.PowerShellQuote(counterFile),
		)
	}
	return fmt.Sprintf("tr -d '\\r\\n' < %s", test.PosixQuote(counterFile))
}

func createEmptyFileCommand(path string) string {
	if windowsShellTest() {
		return fmt.Sprintf("New-Item -ItemType File -Path %s -Force | Out-Null", test.PowerShellQuote(path))
	}
	return fmt.Sprintf(": > %s", test.PosixQuote(path))
}

func fileExistsCommand(path string) string {
	if windowsShellTest() {
		return fmt.Sprintf("if (Test-Path %s) { exit 0 } else { exit 1 }", test.PowerShellQuote(path))
	}
	return fmt.Sprintf("test -f %s", test.PosixQuote(path))
}

// gatedCommand creates started and then waits until release exists.
func gatedCommand(started, release string) string {
	return createEmptyFileCommand(started) + "; " + test.ForOS(
		fmt.Sprintf("while [ ! -f %s ]; do sleep 0.05; done", test.PosixQuote(release)),
		fmt.Sprintf("while (-not (Test-Path %s)) { Start-Sleep -Milliseconds 50 }", test.PowerShellQuote(release)),
	)
}

func repeatExpectedCondition(counterFile, expected string) *ir.Condition {
	return &ir.Condition{Condition: repeatCounterEqualsCommand(counterFile, expected)}
}

func repeatConditionMutationTimeout() time.Duration {
	if windowsShellTest() {
		return 90 * time.Second
	}
	return 5 * time.Second
}

func readRepeatCounterValue(t *testing.T, counterFile string) int {
	t.Helper()

	data, err := os.ReadFile(counterFile)
	require.NoError(t, err)

	value, err := strconv.Atoi(strings.TrimSpace(string(data)))
	require.NoError(t, err)

	return value
}

func repeatCounterEqualsCommand(counterFile, expected string) string {
	if windowsShellTest() {
		return fmt.Sprintf(
			"if ((Test-Path %s) -and ((%s) -eq %s)) { exit 0 } else { exit 1 }",
			test.PowerShellQuote(counterFile),
			trimmedCounterReadCommand(counterFile),
			test.PowerShellQuote(expected),
		)
	}
	return fmt.Sprintf("test \"$(%s)\" = \"%s\"", trimmedCounterReadCommand(counterFile), expected)
}

func repeatCounterSetupScript(counterFile string) string {
	if windowsShellTest() {
		return fmt.Sprintf(`
					$counterFile = %s
					if (Test-Path $counterFile) {
						$COUNT = [int](([string](Get-Content -Raw -Path $counterFile)).TrimEnd([char]13, [char]10))
					} else {
						$COUNT = 0
					}
				`, test.PowerShellQuote(counterFile))
	}
	return fmt.Sprintf(`
					COUNTER_FILE="%s"
					if [ -f "$COUNTER_FILE" ]; then
						COUNT=$(%s)
					else
						COUNT=0
					fi
				`, shellTestPath(counterFile), trimmedCounterReadCommand(counterFile))
}

func repeatCounterScript(counterFile string, emitCount bool) string {
	if windowsShellTest() {
		emitLine := ""
		if emitCount {
			emitLine = "\n\t\t\t\t\tWrite-Output $COUNT"
		}
		return fmt.Sprintf(`
					%s
					$COUNT = $COUNT + 1
					Set-Content -Path $counterFile -Value $COUNT -NoNewline%s
				`, repeatCounterSetupScript(counterFile), emitLine)
	}
	emitLine := ""
	if emitCount {
		emitLine = "\n\t\t\t\t\tprintf '%s\\n' \"$COUNT\""
	}
	return fmt.Sprintf(`
					%s
					COUNT=$((COUNT + 1))
					printf '%%s' "$COUNT" > "$COUNTER_FILE"%s
				`, repeatCounterSetupScript(counterFile), emitLine)
}

// repeatCounterThenGateScript counts executions in counterFile and, from
// execution gateAfterCount on, runs gatedCommand(started, release).
func repeatCounterThenGateScript(counterFile string, gateAfterCount int, started, release string) string {
	if windowsShellTest() {
		return fmt.Sprintf(`
					%s
					$COUNT = $COUNT + 1
					Set-Content -Path $counterFile -Value $COUNT -NoNewline
					if ($COUNT -ge %d) {
						%s
					}
				`, repeatCounterSetupScript(counterFile), gateAfterCount, gatedCommand(started, release))
	}
	return fmt.Sprintf(`
					%s
					COUNT=$((COUNT + 1))
					printf '%%s' "$COUNT" > "$COUNTER_FILE"
					if [ "$COUNT" -ge %d ]; then
						%s
					fi
				`, repeatCounterSetupScript(counterFile), gateAfterCount, gatedCommand(started, release))
}

func repeatCounterExitCodeScript(counterFile string) string {
	if windowsShellTest() {
		return fmt.Sprintf(`
					$counterFile = %s
					if (Test-Path $counterFile) {
						exit 0
					}
					New-Item -ItemType File -Path $counterFile -Force | Out-Null
					exit 42
				`, test.PowerShellQuote(counterFile))
	}
	return fmt.Sprintf(`if [ -f %[1]s ]; then exit 0; fi; : > %[1]s; exit 42`, shellTestPath(counterFile))
}

func retrySpecificExitCodeScript(counterFile string) string {
	if windowsShellTest() {
		return fmt.Sprintf(`
					$counterFile = %s
					if (-not (Test-Path $counterFile)) {
						Set-Content -Path $counterFile -Value '1' -NoNewline
						exit 42
					}

					$COUNT = ([string](Get-Content -Raw -Path $counterFile)).TrimEnd([char]13, [char]10)
					if ($COUNT -eq '1') {
						Set-Content -Path $counterFile -Value '2' -NoNewline
						exit 100
					}
				`, test.PowerShellQuote(counterFile))
	}
	return fmt.Sprintf(`
					if [ ! -f "%s" ]; then
						printf '%%s' "1" > "%s"
						exit 42
					else
						COUNT=$(tr -d '\r\n' < "%s")
						if [ "$COUNT" -eq "1" ]; then
							printf '%%s' "2" > "%s"
							exit 100
						fi
					fi
				`, shellTestPath(counterFile), shellTestPath(counterFile), shellTestPath(counterFile), shellTestPath(counterFile))
}

func dagRunStatusUnsetScript() string {
	if windowsShellTest() {
		return `if ([string]::IsNullOrEmpty($env:DAG_RUN_STATUS)) { Write-Output unset } else { Write-Output set }`
	}
	return `if [ -z "$DAG_RUN_STATUS" ]; then echo unset; else echo set; fi`
}

func counterThresholdExitScript(counterFile string, threshold, exitAtOrBelow, exitAbove int) string {
	if windowsShellTest() {
		return fmt.Sprintf(`
					%s
					$COUNT = $COUNT + 1
					Set-Content -Path $counterFile -Value $COUNT -NoNewline
					if ($COUNT -le %d) {
						exit %d
					}
					exit %d
				`, repeatCounterSetupScript(counterFile), threshold, exitAtOrBelow, exitAbove)
	}
	return fmt.Sprintf(`
					%s
					COUNT=$((COUNT + 1))
					printf '%%s' "$COUNT" > "$COUNTER_FILE"
					if [ "$COUNT" -le %d ]; then
						exit %d
					fi
					exit %d
				`, repeatCounterSetupScript(counterFile), threshold, exitAtOrBelow, exitAbove)
}

func retryOutputSequenceScript(counterFile string, outputs []string, successAttempt int) string {
	if windowsShellTest() {
		var body strings.Builder
		fmt.Fprintf(&body, "\n\t\t\t\t\t$counterFile = %s\n", test.PowerShellQuote(counterFile))
		body.WriteString("\t\t\t\t\t$attempt = 1\n")
		body.WriteString("\t\t\t\t\tif (Test-Path $counterFile) {\n")
		body.WriteString("\t\t\t\t\t\t$attempt = [int](([string](Get-Content -Raw -Path $counterFile)).TrimEnd([char]13, [char]10)) + 1\n")
		body.WriteString("\t\t\t\t\t}\n")
		body.WriteString("\t\t\t\t\tSet-Content -Path $counterFile -Value $attempt -NoNewline\n")
		body.WriteString("\t\t\t\t\tswitch ($attempt) {\n")
		for i, output := range outputs {
			attempt := i + 1
			exitCode := 1
			if attempt == successAttempt {
				exitCode = 0
			}
			fmt.Fprintf(&body, "\t\t\t\t\t\t%d { Write-Output %s; exit %d }\n", attempt, test.PowerShellQuote(output), exitCode)
		}
		body.WriteString("\t\t\t\t\t\tdefault { exit 1 }\n")
		body.WriteString("\t\t\t\t\t}\n")
		return body.String()
	}

	var body strings.Builder
	fmt.Fprintf(&body, "\n\t\t\t\t\tCOUNTER_FILE=%q\n", shellTestPath(counterFile))
	body.WriteString("\t\t\t\t\tif [ ! -f \"$COUNTER_FILE\" ]; then\n")
	body.WriteString("\t\t\t\t\t\tATTEMPT=1\n")
	body.WriteString("\t\t\t\t\telse\n")
	body.WriteString("\t\t\t\t\t\tATTEMPT=$(($(tr -d '\\r\\n' < \"$COUNTER_FILE\") + 1))\n")
	body.WriteString("\t\t\t\t\tfi\n")
	body.WriteString("\t\t\t\t\tprintf '%s' \"$ATTEMPT\" > \"$COUNTER_FILE\"\n")
	body.WriteString("\t\t\t\t\tcase \"$ATTEMPT\" in\n")
	for i, output := range outputs {
		attempt := i + 1
		exitCode := 1
		if attempt == successAttempt {
			exitCode = 0
		}
		fmt.Fprintf(&body, "\t\t\t\t\t\t%d)\n\t\t\t\t\t\t\techo %q\n\t\t\t\t\t\t\texit %d\n\t\t\t\t\t\t\t;;\n", attempt, output, exitCode)
	}
	body.WriteString("\t\t\t\t\t\t*)\n\t\t\t\t\t\t\texit 1\n\t\t\t\t\t\t\t;;\n")
	body.WriteString("\t\t\t\t\tesac\n")
	return body.String()
}

func TestRunner(t *testing.T) {
	t.Parallel()

	t.Run("SequentialStepsSuccess", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withMaxActiveRuns(1))

		// 1 -> 2 -> 3
		plan := r.newPlan(t,
			successStep("1"),
			successStep("2", "1"),
			successStep("3", "2"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
	})
	t.Run("SequentialStepsWithFailure", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withMaxActiveRuns(1))

		// 1 -> 2 -> 3 -> 4
		plan := r.newPlan(t,
			successStep("1"),
			successStep("2", "1"),
			failStep("3", "2"),
			successStep("4", "3"),
		)

		result := plan.assertRun(t, ir.Failed)

		// 1, 2, 3 should be executed and 4 should be canceled because 3 failed
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
		result.assertNodeStatus(t, "3", ir.NodeFailed)
		result.assertNodeStatus(t, "4", ir.NodeAborted)
	})
	t.Run("ParallelSteps", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withMaxActiveRuns(3))

		// 1,2,3
		plan := r.newPlan(t,
			successStep("1"),
			successStep("2"),
			successStep("3"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
	})
	t.Run("ParallelStepsWithFailure", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> 3 -> 4, 2 (fail)
		plan := r.newPlan(t,
			successStep("1"),
			failStep("2"),
			successStep("3", "1"),
			successStep("4", "3"),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeFailed)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
		result.assertNodeStatus(t, "4", ir.NodeSucceeded)
	})
	t.Run("SkippedByRetryDependencyAllowsDownstream", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withMaxActiveRuns(1))

		plan, err := runtime.NewPlanFromNodes(
			runtime.NewNode(successStep("1"), runtime.NodeState{
				Status:         ir.NodeSkipped,
				SkippedByRetry: true,
			}),
			runtime.NewNode(successStep("2", "1"), runtime.NodeState{
				Status: ir.NodeNotStarted,
			}),
		)
		require.NoError(t, err)

		result := planHelper{
			testHelper: r,
			Plan:       plan,
			workDir:    t.TempDir(),
		}.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSkipped)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
	})
	t.Run("OrdinarySkippedDependencyStillSkipsDownstream", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withMaxActiveRuns(1))

		plan, err := runtime.NewPlanFromNodes(
			runtime.NewNode(successStep("1"), runtime.NodeState{
				Status: ir.NodeSkipped,
			}),
			runtime.NewNode(successStep("2", "1"), runtime.NodeState{
				Status: ir.NodeNotStarted,
			}),
		)
		require.NoError(t, err)

		result := planHelper{
			testHelper: r,
			Plan:       plan,
			workDir:    t.TempDir(),
		}.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSkipped)
		result.assertNodeStatus(t, "2", ir.NodeSkipped)
	})
	t.Run("ComplexCommand", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withMaxActiveRuns(1))

		plan := r.newPlan(t,
			newStep("1",
				withCommand("df / | awk 'NR==2 {exit $4 > 5000 ? 0 : 1}'"),
			))

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
	})
	t.Run("ContinueOnFailure", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> 2 (fail) -> 3
		plan := r.newPlan(t,
			successStep("1"),
			newStep("2",
				withDepends("1"),
				withExecutorType(failExecutorType),
				withContinueOn(ir.ContinueOn{
					Failure: true,
				}),
			),
			successStep("3", "2"),
		)

		result := plan.assertRun(t, ir.PartiallySucceeded)
		require.Error(t, result.Error, "a failed step allowed to continue still reports the failure")

		// 1, 2, 3 should be executed even though 2 failed
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeFailed)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
	})
	t.Run("ContinueOnSkip", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> 2 (skip) -> 3
		plan := r.newPlan(t,
			successStep("1"),
			newStep("2",
				withDepends("1"),
				withCommand("false"),
				withPrecondition(&ir.Condition{
					Condition: "1",
					Expected:  "0",
				}),
				withContinueOn(ir.ContinueOn{
					Skipped: true,
				}),
			),
			successStep("3", "2"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSkipped)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
	})
	t.Run("ContinueOnExitCode", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 (exit code 1) -> 2
		plan := r.newPlan(t,
			newStep("1",
				withCommand("false"),
				withContinueOn(ir.ContinueOn{
					ExitCode: []int{1},
				}),
			),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.PartiallySucceeded)
		require.Error(t, result.Error, "a failed step allowed to continue still reports the failure")

		// 1, 2 should be executed even though 1 failed
		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
	})
	t.Run("ContinueOnExitCodeSetupFailure", func(t *testing.T) {
		t.Parallel()
		// A step that fails during setup never runs, so its reset exit
		// code of 0 must not match continue_on.exit_code.
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withStdin("${no_such_step.stdout}"),
				withCommand("true"),
				withContinueOn(ir.ContinueOn{ExitCode: []int{0, 1}, MarkSuccess: true}),
			),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "2", ir.NodeAborted)
		require.ErrorContains(t, result.nodeByName(t, "1").State().Error, "must resolve before execution")
	})
	t.Run("ContinueOnOutputStdout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 (exit code 1) -> 2
		plan := r.newPlan(t,
			newStep("1",
				withCommand("echo test_output; false"), // stdout: test_output
				withContinueOn(ir.ContinueOn{
					Output: []string{
						"test_output",
					},
				}),
			),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.PartiallySucceeded)
		require.Error(t, result.Error, "a failed step allowed to continue still reports the failure")

		// 1, 2 should be executed even though 1 failed
		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
	})
	t.Run("ContinueOnOutputStderr", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		command := test.JoinShellCommands(
			test.Stderr("test_output"),
			test.Output("test_output"),
			"exit 1",
		)

		// 1 (exit code 1) -> 2
		plan := r.newPlan(t,
			newStep("1",
				withCommand(command), // write to stderr and stdout
				withContinueOn(ir.ContinueOn{
					Output: []string{
						"test_output",
					},
				}),
			),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.PartiallySucceeded)
		require.Error(t, result.Error, "a failed step allowed to continue still reports the failure")

		// Step 1 fails but matches continueOn output, allowing step 2 to run
		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		stderrData, err := os.ReadFile(node.GetStderr())
		require.NoError(t, err)
		assert.Contains(t, string(stderrData), "test_output")
	})
	t.Run("ContinueOnOutputRegexp", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 (exit code 1) -> 2
		plan := r.newPlan(t,
			newStep("1",
				withCommand("echo test_output; false"), // stdout: test_output
				withContinueOn(ir.ContinueOn{
					Output: []string{
						"re:^test_[a-z]+$",
					},
				}),
			),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.PartiallySucceeded)
		require.Error(t, result.Error, "a failed step allowed to continue still reports the failure")

		// 1, 2 should be executed even though 1 failed
		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
	})
	t.Run("ContinueOnMarkSuccess", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 (exit code 1) -> 2
		plan := r.newPlan(t,
			newStep("1",
				withCommand("false"),
				withContinueOn(ir.ContinueOn{
					ExitCode:    []int{1},
					MarkSuccess: true,
				}),
			),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		// 1, 2 should be executed even though 1 failed
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
	})
	t.Run("FailOnExitCode", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 (exit code 0, failed by fail_on) -> 2
		plan := r.newPlan(t,
			newStep("1",
				withCommand("true"),
				withFailOn(ir.FailOn{ExitCode: []int{0}}),
			),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "2", ir.NodeAborted)
		node := result.nodeByName(t, "1")
		require.ErrorContains(t, node.State().Error, "fail_on.exit_code")
		require.Equal(t, 0, node.State().ExitCode)
	})
	t.Run("FailOnOutput", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withCommand("echo FATAL: disk full"),
				withFailOn(ir.FailOn{Output: []string{"re:^FATAL"}}),
			),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		require.ErrorContains(t, result.nodeByName(t, "1").State().Error, "fail_on.output")
	})
	t.Run("FailOnNoMatch", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withCommand("echo all good"),
				withFailOn(ir.FailOn{Output: []string{"FATAL"}}),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
	})
	t.Run("FailOnContinueOnFailure", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// A step failed by fail_on is a failed step, so continue_on applies.
		plan := r.newPlan(t,
			newStep("1",
				withCommand("true"),
				withFailOn(ir.FailOn{ExitCode: []int{0}}),
				withContinueOn(ir.ContinueOn{Failure: true}),
			),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.PartiallySucceeded)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
	})
	t.Run("FailOnOutputRetry", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		testFile := path.Join(t.TempDir(), "testfile.txt")

		// The first attempt prints FATAL and is retried. The retry reads only
		// its own output, so the FATAL left in the log does not fail it.
		plan := r.newPlan(t,
			newStep("1",
				withScript(func() string {
					if windowsShellTest() {
						return fmt.Sprintf(`
							if (-not (Test-Path %s)) {
								%s
								Write-Output "FATAL"
							}
							exit 0
						`, test.PowerShellQuote(testFile), createEmptyFileCommand(testFile))
					}
					return fmt.Sprintf(`
						if [ ! -f %s ]; then
							%s
							echo FATAL
						fi
						exit 0
					`, test.PosixQuote(testFile), createEmptyFileCommand(testFile))
				}()),
				withFailOn(ir.FailOn{Output: []string{"FATAL"}}),
				withRetryPolicy(1, time.Millisecond*50),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		require.Equal(t, 1, result.nodeByName(t, "1").State().RetryCount)
	})
	t.Run("FailOnOutputStderr", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withCommand(test.JoinShellCommands(test.Stderr("FATAL"), "exit 0")),
				withFailOn(ir.FailOn{Output: []string{"FATAL"}}),
			),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		require.ErrorContains(t, result.nodeByName(t, "1").State().Error, "fail_on.output")
	})
	t.Run("FailOnReportedStatus", func(t *testing.T) {
		t.Parallel()

		// An executor that reports success, as dag.run does, or that leaves
		// it to the runner by reporting the step still running, as agent.run
		// does, does not undo the failure.
		for _, status := range []ir.NodeStatus{ir.NodeSucceeded, ir.NodeRunning} {
			t.Run(status.String(), func(t *testing.T) {
				t.Parallel()
				r := setupRunner(t)

				plan := r.newPlan(t,
					newStep("1",
						withExecutorType(registerReportedStatusExecutor(t, status)),
						withFailOn(ir.FailOn{ExitCode: []int{0}}),
					),
				)

				result := plan.assertRun(t, ir.Failed)

				result.assertNodeStatus(t, "1", ir.NodeFailed)
			})
		}
	})
	t.Run("FailOnRetryExitCodes", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name      string
			exitCodes []int
			retries   int
		}{
			{name: "Unfiltered", retries: 1},
			{name: "ListsZero", exitCodes: []int{0}, retries: 1},
			{name: "OmitsZero", exitCodes: []int{1}, retries: 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := setupRunner(t)

				plan := r.newPlan(t,
					newStep("1",
						withCommand("true"),
						withFailOn(ir.FailOn{ExitCode: []int{0}}),
						withRetryPolicy(1, 0),
						func(step *ir.Step) { step.RetryPolicy.ExitCodes = tc.exitCodes },
					),
				)

				result := plan.assertRun(t, ir.Failed)

				require.Equal(t, tc.retries, result.nodeByName(t, "1").State().RetryCount)
			})
		}
	})
	t.Run("FailOnReportedResult", func(t *testing.T) {
		t.Parallel()

		// fail_on judges only a result that its executor reports as a
		// success. A dag.run child that waits for approval, whose
		// precondition is not met, or that fails unsettled keeps its result,
		// and the unsettled failure is not retried.
		for _, tc := range []struct {
			name    string
			status  ir.NodeStatus
			err     error
			wantRun ir.Status
		}{
			{name: "Waiting", status: ir.NodeWaiting, wantRun: ir.Waiting},
			{name: "Skipped", status: ir.NodeSkipped, wantRun: ir.Succeeded},
			{name: "UnsettledFailure", status: ir.NodeFailed, err: runtimeexec.Unsettled(errors.New("child run rejected")), wantRun: ir.Failed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := setupRunner(t)

				plan := r.newPlan(t,
					newStep("1",
						withExecutorType(registerReportedResultExecutor(t, tc.status, tc.err)),
						withFailOn(ir.FailOn{ExitCode: []int{0}}),
						withRetryPolicy(1, 0),
					),
				)

				result := plan.assertRun(t, tc.wantRun)

				result.assertNodeStatus(t, "1", tc.status)
				require.Zero(t, result.nodeByName(t, "1").State().RetryCount)
			})
		}
	})
	t.Run("FailOnOutputCaptureError", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// The output variable overflows max_output_size after fail_on matched.
		// The retry still sees the fail_on failure and its exit code 0.
		plan := r.newPlan(t,
			newStep("1",
				withScript(test.ForOS(
					"echo FATAL; for i in $(seq 1 40); do echo xxxxxxxx; done",
					"Write-Output FATAL; 1..40 | ForEach-Object { Write-Output xxxxxxxx }",
				)),
				func(step *ir.Step) { step.Output = "RESULT" },
				withFailOn(ir.FailOn{Output: []string{"FATAL"}}),
				withRetryPolicy(1, 0),
				func(step *ir.Step) { step.RetryPolicy.ExitCodes = []int{0} },
			),
		)
		plan.maxOutputSize = 64

		result := plan.assertRun(t, ir.Failed)

		require.Equal(t, 1, result.nodeByName(t, "1").State().RetryCount)
	})
	t.Run("FailOnStreamedLogs", func(t *testing.T) {
		t.Parallel()

		// A step whose logs stream to a coordinator, as on a worker, keeps no
		// local log, and its output is still matched.
		for _, tc := range []struct {
			name   string
			output string
			want   ir.Status
		}{
			{name: "Match", output: "FATAL", want: ir.Failed},
			{name: "NoMatch", output: "all good", want: ir.Succeeded},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := setupRunner(t)

				plan := r.newPlan(t,
					newStep("1",
						withCommand("echo "+tc.output),
						withFailOn(ir.FailOn{Output: []string{"FATAL"}}),
					),
				)
				plan.contextOpts = []runtime.ContextOption{runtime.WithLogWriterFactory(&closeTrackingLogWriterFactory{})}

				result := plan.assertRun(t, tc.want)

				if tc.want == ir.Failed {
					require.ErrorContains(t, result.nodeByName(t, "1").State().Error, "output matched fail_on.output")
				}
			})
		}
	})
	t.Run("FailOnNodes", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		r.Context = runtimeexec.WithSubWorkflowRunner(r.Context, &childRuns{})

		// A step with nodes leaves fail_on to the child run of each node, so
		// the summary it writes of its nodes, with a "failed" count, is not
		// matched.
		step := newStep("rollout",
			withCommand("./deploy.sh"),
			withNodes("web"),
			withFailOn(ir.FailOn{Output: []string{"failed"}}),
		)
		plan := r.newPlan(t, step)
		plan.steps = []ir.Step{step}
		plan.contextOpts = []runtime.ContextOption{
			runtime.WithRootDAGRun(runtime.NewDAGRunRef("test_dag", r.cfg.DAGRunID)),
			runtime.WithNodeSelector(webNodes{}),
		}

		result := plan.assertRun(t, ir.Succeeded)

		require.Contains(t, readLog(t, result.nodeByName(t, "rollout").GetStdout()), `"failed"`)
	})
	t.Run("Cancel", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> 2 (cancel when running) -> 3 (should not be executed)
		plan := r.newPlan(t,
			successStep("1"),
			newStep("2", withDepends("1"), withCommand("sleep 0.5")),
			failStep("3", "2"),
		)

		go func() {
			waitForNodeStatus(plan.Plan, "2", ir.NodeRunning, 5*time.Second)
			plan.cancel(t)
		}()

		result := plan.assertRun(t, ir.Aborted)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeAborted)
		result.assertNodeStatus(t, "3", ir.NodeNotStarted)
	})
	t.Run("Timeout", func(t *testing.T) {
		t.Parallel()
		executorType, _ := registerStoppedStatusExecutor(t)
		r := setupRunner(t, withTimeout(2*time.Second))

		// 1 -> 2 (timeout) -> 3 (should not be executed)
		plan := r.newPlan(t,
			newStep("1", withExecutorType("noop")),
			newStep("2", withExecutorType(executorType), withDepends("1")),
			newStep("3", withExecutorType("noop"), withDepends("2")),
		)

		result := plan.assertRun(t, ir.Failed)

		// 1 should be executed and 2 should be canceled because of timeout
		// 3 should not be executed and should be canceled
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeAborted)
		result.assertNodeStatus(t, "3", ir.NodeAborted)
	})
	t.Run("RetryPolicyFail", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(failExecutorType),
				withRetryPolicy(2, 0),
			),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)

		node := result.nodeByName(t, "1")
		require.Equal(t, 2, node.State().RetryCount) // 2 retry
	})
	// A step that fails with an error of its own once the run's deadline
	// passes, as a killed process does, is not retried: the deadline aborts
	// the run.
	t.Run("RunDeadlineSkipsRetry", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(registerFailAfterContextExecutor(t, 0)),
				withRetryPolicy(3, 0),
			),
		)

		ctx, err := runWithDeadline(t, r, plan, 100*time.Millisecond)

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
		node := plan.GetNodeByName("1")
		assert.Equal(t, ir.NodeAborted, node.State().Status)
		assert.Zero(t, node.State().RetryCount)
	})
	// The run's deadline that passes before a step's own timeout aborts the
	// run. The step records it as its timeout, as on main.
	t.Run("RunDeadlineBeforeStepTimeout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(registerFailAfterContextExecutor(t, 0)),
				withStepTimeout(30*time.Second),
			),
		)

		ctx, err := runWithDeadline(t, r, plan, 100*time.Millisecond)

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
	})
	// A step's own timeout that passes before the run's deadline fails the
	// step. The run's deadline that passes while it stops still aborts the
	// run, as any step that ends failed when the deadline ends the run.
	t.Run("StepTimeoutBeforeRunDeadline", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(registerFailAfterContextExecutor(t, 300*time.Millisecond)),
				withStepTimeout(100*time.Millisecond),
			),
		)

		ctx, err := runWithDeadline(t, r, plan, 250*time.Millisecond)

		require.ErrorContains(t, err, "step timed out")
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
		assert.Equal(t, ir.NodeFailed, plan.GetNodeByName("1").State().Status)
	})
	// A step's own timeout that ends its executor's setup fails the step,
	// even when the run's deadline passes before the setup returns.
	t.Run("StepTimeoutDuringSetupBeforeRunDeadline", func(t *testing.T) {
		t.Parallel()
		executorType := "test-slow-setup-" + t.Name()
		runtimeexec.RegisterExecutor(executorType, func(ctx context.Context, _ ir.Step) (runtimeexec.Executor, error) {
			<-ctx.Done()
			time.Sleep(300 * time.Millisecond)
			return nil, ctx.Err()
		}, nil, registry.ExecutorCapabilities{})
		t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1", withExecutorType(executorType), withStepTimeout(100*time.Millisecond)),
		)

		_, err := runWithDeadline(t, r, plan, 250*time.Millisecond)

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, ir.NodeFailed, plan.GetNodeByName("1").State().Status)
	})
	// run's error, as well as the failure that started the retry.
	t.Run("RunDeadlineDuringRetryBackoff", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t, newStep("1", withExecutorType(failExecutorType), withRetryPolicy(3, time.Minute)))

		ctx, err := runWithDeadline(t, r, plan, 200*time.Millisecond)

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
	})
	// A run stopped by force before its deadline is not reported as ended by
	// the deadline when a step's cleanup outlasts it.
	t.Run("ForceStopBeforeRunDeadline", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1", withExecutorType(registerFailAfterContextExecutor(t, 300*time.Millisecond))),
		)
		deadlineCtx, cancel := context.WithTimeout(plan.Context, 200*time.Millisecond)
		defer cancel()
		plan.Context = deadlineCtx
		ctx := dagPreconditionContext(r, plan)
		done := make(chan error, 1)
		go func() { done <- r.runner.Run(ctx, plan.Plan, nil) }()

		waitForNodeStatus(plan.Plan, "1", ir.NodeRunning, 5*time.Second)
		r.runner.Stop(ctx, plan.Plan, cmdutil.ForceTermination(), nil, false)

		require.NoError(t, <-done)
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
	})
	// A DAG timeout during a retry's wait leaves the failed attempt as the
	// run's error, so a parent step running the DAG sees it fail.
	t.Run("DAGTimeoutDuringRetryBackoff", func(t *testing.T) {
		t.Parallel()
		// Long enough for the first attempt to fail on a busy host.
		r := setupRunner(t, withTimeout(2*time.Second))
		plan := r.newPlan(t, newStep("1", withExecutorType(failExecutorType), withRetryPolicy(3, time.Minute)))

		result := plan.assertRun(t, ir.Failed)

		require.EqualError(t, result.Error, "exit status 1")
	})
	// A DAG timeout that ends a step before the step's own timeout fails the
	// step as a timeout, so continue_on.failure still applies to it.
	t.Run("DAGTimeoutBeforeStepTimeout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withTimeout(100*time.Millisecond))
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(registerFailAfterContextExecutor(t, 0)),
				withStepTimeout(30*time.Second),
			),
		)

		result := plan.assertRun(t, ir.Failed)

		state := result.nodeByName(t, "1").State()
		assert.Equal(t, ir.NodeFailed, state.Status)
		assert.Equal(t, 124, state.ExitCode, "the timeout exit code")
	})
	// A DAG timeout that passes before the run's deadline fails the run, even
	// when the run's deadline passes while the steps stop.
	t.Run("DAGTimeoutBeforeRunDeadline", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withTimeout(50*time.Millisecond))
		plan := r.newPlan(t,
			newStep("1", withExecutorType(registerFailAfterContextExecutor(t, 300*time.Millisecond))),
		)

		ctx, err := runWithDeadline(t, r, plan, 200*time.Millisecond)

		require.Error(t, err)
		assert.Equal(t, ir.Failed, r.runner.Status(ctx, plan.Plan))
	})
	// A run deadline that passes before a later DAG timeout aborts the run
	// and is its error, even when the steps stop after the DAG timeout too.
	t.Run("RunDeadlineBeforeDAGTimeout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withTimeout(300*time.Millisecond))
		plan := r.newPlan(t,
			newStep("1", withExecutorType(registerFailAfterContextExecutor(t, 400*time.Millisecond))),
		)

		ctx, err := runWithDeadline(t, r, plan, 100*time.Millisecond)

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
	})
	// A deadline of the executor's own, such as a request timeout, fails a
	// step with a timeout, with the timeout exit code, while the run goes
	// on, also when the run's deadline comes before the step's timeout.
	t.Run("ExecutorDeadlineFailsTimedStep", func(t *testing.T) {
		t.Parallel()
		executorType := "test-executor-deadline-" + t.Name()
		registerInProcessExecutor(executorType, fmt.Errorf("request: %w", context.DeadlineExceeded))
		t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1", withExecutorType(executorType), withStepTimeout(30*time.Second)),
		)

		ctx, err := runWithDeadline(t, r, plan, 10*time.Second)

		require.Error(t, err)
		assert.Equal(t, ir.Failed, r.runner.Status(ctx, plan.Plan))
		state := plan.GetNodeByName("1").State()
		assert.Equal(t, ir.NodeFailed, state.Status)
		assert.Equal(t, 124, state.ExitCode, "the timeout exit code")
	})
	t.Run("RetryPolicyFailMarkSuccess", func(t *testing.T) {
		t.Parallel()
		// An exit code outside retryPolicy.exitCodes ends the step without
		// retrying; continueOn.markSuccess must still apply to it.
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withCommand("false"), // exit code 1
				withRetryPolicy(3, 0),
				func(step *ir.Step) { step.RetryPolicy.ExitCodes = []int{127} },
				withContinueOn(ir.ContinueOn{ExitCode: []int{0, 1}, MarkSuccess: true}),
			),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		require.Equal(t, 0, node.State().RetryCount)
	})
	t.Run("RetryWithScript", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		tmpDir := t.TempDir()
		testFile := path.Join(tmpDir, "testfile.txt")

		plan := r.newPlan(t,
			newStep("1",
				withScript(func() string {
					if windowsShellTest() {
						return fmt.Sprintf(`
							if (-not (Test-Path %s)) {
								%s
								exit 1
							}
							exit 0
						`, test.PowerShellQuote(testFile), createEmptyFileCommand(testFile))
					}
					return fmt.Sprintf(`
						if [ ! -f %s ]; then
							%s
							exit 1
						fi
						exit 0
					`, test.PosixQuote(testFile), createEmptyFileCommand(testFile))
				}()),
				withRetryPolicy(1, time.Millisecond*50),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		require.Equal(t, 1, node.State().DoneCount)  // 1 successful execution
		require.Equal(t, 1, node.State().RetryCount) // 1 retry
	})
	t.Run("RetryCanceled", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t, newStep("1", withScript("exit 23"), withRetryPolicy(1, 30*time.Second)))
		ctx, cancel := context.WithCancel(runtime.NewContext(r.Context,
			&ir.DAG{Name: "test_dag", WorkingDir: plan.workDir}, r.cfg.DAGRunID,
			filepath.Join(r.cfg.LogDir, "retry.log")))
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- r.runner.Run(ctx, plan.Plan, nil) }()
		node := plan.GetNodeByName("1")
		require.Eventually(t, func() bool { return node.GetRetryCount() == 1 },
			platformTestDuration(5*time.Second, 30*time.Second), 10*time.Millisecond)
		lastError := node.Error()
		require.Error(t, lastError)
		r.runner.Signal(ctx, plan.Plan, os.Kill, nil, false)
		select {
		case err := <-done:
			require.ErrorIs(t, err, lastError)
		case <-time.After(5 * time.Second):
			t.Fatal("canceled retry did not finish")
		}
		require.Equal(t, ir.NodeAborted, node.State().Status)
		require.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
		require.Equal(t, 1, node.GetRetryCount())
	})
	t.Run("RetryPolicySuccess", func(t *testing.T) {
		t.Parallel()
		file := filepath.Join(
			os.TempDir(), fmt.Sprintf("flag_test_retry_success_%s", uuid.Must(uuid.NewV7()).String()),
		)
		t.Cleanup(func() {
			_ = os.Remove(file)
		})

		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withCommand(fileExistsCommand(file)),
				withRetryPolicy(3, time.Millisecond*50),
			),
		)

		waitTimeout := 5 * time.Second
		if windowsShellTest() {
			waitTimeout = 30 * time.Second
		}
		fileReady := make(chan error, 1)
		go func() {
			// Wait until at least one retry has happened before creating the file
			// so that the first attempt and first retry both fail.
			deadline := time.After(waitTimeout)
			for {
				select {
				case <-deadline:
					fileReady <- fmt.Errorf("timed out waiting for retry count to increment")
					return
				default:
				}
				node := plan.GetNodeByName("1")
				if node != nil && node.State().RetryCount > 0 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}

			// Create file during the retry interval
			f, err := os.Create(file)
			if err != nil {
				fileReady <- err
				return
			}
			if err := f.Close(); err != nil {
				fileReady <- err
				return
			}
			fileReady <- nil
		}()

		result := plan.assertRun(t, ir.Succeeded)
		require.NoError(t, <-fileReady)

		// Check if the retry is successful
		state := result.nodeByName(t, "1").State()
		assert.Equal(t, 1, state.DoneCount)
		assert.Greater(t, state.RetryCount, 0)
		assert.NotEmpty(t, state.RetriedAt)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
	})
	t.Run("PreconditionMatch", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> 2 (precondition match) -> 3
		plan := r.newPlan(t,
			successStep("1"),
			newStep("2", withExecutorType(succeedExecutorType),
				withPrecondition(&ir.Condition{
					Condition: "1",
					Expected:  "1",
				}),
			),
			successStep("3", "2"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
	})
	t.Run("PreconditionNotMatch", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> 2 (precondition not match) -> 3
		plan := r.newPlan(t,
			successStep("1"),
			newStep("2", withCommand("echo 2"),
				withPrecondition(&ir.Condition{
					Condition: "1",
					Expected:  "0",
				})),
			successStep("3", "2"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		// 1 should be executed and 2, 3 should be skipped
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSkipped)
		result.assertNodeStatus(t, "3", ir.NodeSkipped)
	})
	t.Run("PreconditionWithCommandMet", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> 2 (precondition not match) -> 3
		plan := r.newPlan(t,
			successStep("1"),
			newStep("2", withExecutorType(succeedExecutorType),
				withPrecondition(&ir.Condition{
					Condition: "exit 0",
				})),
			successStep("3", "2"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
	})
	t.Run("PreconditionUsesSameRuntimeManagedStepEnvAsCommand", func(t *testing.T) {
		t.Parallel()

		if windowsShellTest() {
			t.Skip("Skipping Unix-specific env assertion on Windows")
		}

		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withCommand(`printf '%s' "$DAG_RUN_STEP_STDOUT_FILE"`),
				withOutput("RESULT"),
				withPrecondition(&ir.Condition{
					Condition: `test -n "$DAG_RUN_STEP_STDOUT_FILE"`,
				}),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		assert.Equal(t, result.nodeByName(t, "1").GetStdout(), result.nodeByName(t, "1").OutputVariablesMap()["RESULT"])
	})
	t.Run("PreconditionWithCommandNotMet", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> 2 (precondition not match) -> 3
		plan := r.newPlan(t,
			successStep("1"),
			newStep("2", withCommand("echo 2"),
				withPrecondition(&ir.Condition{
					Condition: "exit 1",
				})),
			successStep("3", "2"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		// 1 should be executed and 2, 3 should be skipped
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSkipped)
		result.assertNodeStatus(t, "3", ir.NodeSkipped)
	})
	t.Run("OnExitHandler", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withOnExit(successStep("onExit")))

		plan := r.newPlan(t, successStep("1"))

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
	})
	t.Run("OnExitHandlerFail", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withOnExit(failStep("onExit")))

		plan := r.newPlan(t, successStep("1"))

		// Overall status should be error because onExit failed
		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "onExit", ir.NodeFailed)
	})
	t.Run("OnAbortHandler", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withOnAbort(successStep("onAbort")))

		plan := r.newPlan(t,
			newStep("1", withCommand("sleep 0.5")),
		)

		go func() {
			waitForNodeStatus(plan.Plan, "1", ir.NodeRunning, 5*time.Second)
			plan.signal(syscall.SIGTERM)
		}()

		result := plan.assertRun(t, ir.Aborted)

		result.assertNodeStatus(t, "1", ir.NodeAborted)
		result.assertNodeStatus(t, "onAbort", ir.NodeSucceeded)
	})
	t.Run("OnSuccessHandler", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withOnSuccess(successStep("onSuccess")))

		plan := r.newPlan(t, successStep("1"))

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "onSuccess", ir.NodeSucceeded)
	})
	t.Run("OnFailureHandler", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withOnFailure(successStep("onFailure")))

		plan := r.newPlan(t, failStep("1"))

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
	})
	t.Run("TerminalHandlersRunAfterDAGTimeout", func(t *testing.T) {
		t.Parallel()
		executorType, _ := registerStoppedStatusExecutor(t)
		r := setupRunner(t,
			withTimeout(platformTestDuration(100*time.Millisecond, time.Second)),
			withOnFailure(successStep("onFailure")),
			withOnExit(successStep("onExit")),
		)

		plan := r.newPlan(t, newStep("1", withExecutorType(executorType)))
		result := plan.assertRun(t, ir.Failed)

		require.ErrorIs(t, result.Error, context.DeadlineExceeded)
		result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
	})
	t.Run("HandlersRunAfterDAGTimeoutInHandler", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withTimeout(platformTestDuration(time.Second, 3*time.Second)),
			withOnSuccess(newStep("onSuccess", withCommand(test.Sleep(10*time.Second)))),
			withOnExit(newStep("onExit", withCommand("echo exit"))),
		)

		plan := r.newPlan(t, successStep("1"))
		result := plan.assertRun(t, ir.Failed)

		require.ErrorIs(t, result.Error, context.DeadlineExceeded)
		result.assertNodeStatus(t, "onSuccess", ir.NodeFailed)
		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
	})
	t.Run("DeferredFailureHandlerRunsAfterDAGTimeoutInHandler", func(t *testing.T) {
		t.Parallel()
		executorType := registerUnsettledAfterContextExecutor(t)
		r := setupRunner(t,
			withTimeout(platformTestDuration(time.Second, 3*time.Second)),
			withDAGAutoRetry(0, 2, true),
			withOnFailure(successStep("onFailure")),
			withOnExit(newStep("onExit", withExecutorType(executorType))),
		)
		// Bounds onExit, which runs until its context ends.
		parentCtx, cancel := context.WithTimeout(r.Context, 30*time.Second)
		defer cancel()
		r.Context = parentCtx

		plan := r.newPlan(t, failStep("1"))
		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "onExit", ir.NodeFailed)
		result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
	})
	t.Run("TerminalHandlerTimeoutDoesNotBlockOnExit", func(t *testing.T) {
		t.Parallel()
		executorType, _ := registerStoppedStatusExecutor(t)
		handlerTimeout := platformTestDuration(100*time.Millisecond, time.Second)
		r := setupRunner(t,
			withTimeout(handlerTimeout),
			withOnFailure(newStep("onFailure",
				withCommand(test.Sleep(5*handlerTimeout)),
				withStepTimeout(handlerTimeout),
			)),
			withOnExit(successStep("onExit")),
		)

		plan := r.newPlan(t, newStep("1", withExecutorType(executorType)))
		result := plan.assertRun(t, ir.Failed)

		require.ErrorIs(t, result.Error, context.DeadlineExceeded)
		result.assertNodeStatus(t, "onFailure", ir.NodeFailed)
		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
	})
	t.Run("TerminalHandlersRetainParentCancellation", func(t *testing.T) {
		t.Parallel()
		executorType, execCh := registerStoppedStatusExecutor(t)
		r := setupRunner(t, withOnExit(successStep("onExit")))
		parentCtx, cancel := context.WithCancel(r.Context)
		r.Context = parentCtx

		plan := r.newPlan(t, newStep("1", withExecutorType(executorType)))
		go func() {
			<-execCh
			cancel()
		}()

		result := plan.assertRun(t, ir.Failed)

		require.ErrorIs(t, result.Error, context.Canceled)
		result.assertNodeStatus(t, "onExit", ir.NodeFailed)
	})
	// A handler that a cancellation keeps from running names it, and not the
	// timeout of the DAG that ended the steps before.
	t.Run("ParentCancellationAfterDAGTimeout", func(t *testing.T) {
		t.Parallel()
		executorType, execCh := registerStoppedStatusExecutor(t)
		r := setupRunner(t,
			withTimeout(platformTestDuration(100*time.Millisecond, time.Second)),
			withOnFailure(newStep("onFailure", withExecutorType(executorType))),
			withOnExit(successStep("onExit")),
		)
		parentCtx, cancel := context.WithCancel(r.Context)
		r.Context = parentCtx

		plan := r.newPlan(t, newStep("1", withExecutorType(registerFailAfterContextExecutor(t, 0))))
		go func() {
			<-execCh
			cancel()
		}()

		result := plan.assertRun(t, ir.Failed)

		require.ErrorIs(t, result.Error, context.Canceled)
		result.assertNodeStatus(t, "onExit", ir.NodeFailed)
	})
	// A selected-steps run without a graph end step sets SkipHandlers. The
	// handlers that run after the steps get no node, so they do not run and
	// the status has no node for them.
	t.Run("SkipHandlersOnSuccess", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withSkipHandlers(),
			withOnSuccess(successStep("onSuccess")),
			withOnExit(successStep("onExit")),
		)

		plan := r.newPlan(t, successStep("a"), successStep("b", "a"))
		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "b", ir.NodeSucceeded)
		require.Nil(t, r.runner.HandlerNode(ir.HandlerOnSuccess))
		require.Nil(t, r.runner.HandlerNode(ir.HandlerOnExit))
	})
	t.Run("SkipHandlersOnFailure", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withSkipHandlers(),
			withOnFailure(successStep("onFailure")),
			withOnExit(successStep("onExit")),
		)

		plan := r.newPlan(t, failStep("a"))
		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "a", ir.NodeFailed)
		require.Nil(t, r.runner.HandlerNode(ir.HandlerOnFailure))
		require.Nil(t, r.runner.HandlerNode(ir.HandlerOnExit))
	})
	t.Run("SkipHandlersOnAbort", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withSkipHandlers(),
			withOnAbort(successStep("onAbort")),
		)

		plan := r.newPlan(t, newStep("1", withCommand("sleep 0.5")))
		go func() {
			waitForNodeStatus(plan.Plan, "1", ir.NodeRunning, 5*time.Second)
			plan.signal(syscall.SIGTERM)
		}()
		result := plan.assertRun(t, ir.Aborted)

		result.assertNodeStatus(t, "1", ir.NodeAborted)
		require.Nil(t, r.runner.HandlerNode(ir.HandlerOnAbort))
	})
	t.Run("SkipHandlersKeepsInitHandler", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withSkipHandlers(),
			withOnInit(successStep("onInit")),
			withOnSuccess(successStep("onSuccess")),
		)

		plan := r.newPlan(t, successStep("a"))
		plan.assertRun(t, ir.Succeeded)

		require.NotNil(t, r.runner.HandlerNode(ir.HandlerOnInit))
		require.Equal(t, ir.NodeSucceeded, r.runner.HandlerNode(ir.HandlerOnInit).State().Status)
		require.Nil(t, r.runner.HandlerNode(ir.HandlerOnSuccess))
	})
	t.Run("OnFailureHandlerSkippedWhileRootDAGAutoRetryPending", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withDAGAutoRetry(0, 2, true),
			withOnFailure(successStep("onFailure")),
			withOnExit(successStep("onExit")),
		)

		plan := r.newPlan(t, failStep("1"))

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "onFailure", ir.NodeNotStarted)
		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
	})
	t.Run("OnFailureHandlerRunsWhenRootDAGAutoRetryExhausted", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withDAGAutoRetry(2, 2, true),
			withOnFailure(successStep("onFailure")),
			withOnExit(successStep("onExit")),
		)

		plan := r.newPlan(t, failStep("1"))

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
	})
	t.Run("OnFailureHandlerRunsForChildDAGFailure", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withDAGAutoRetry(0, 2, false),
			withOnFailure(successStep("onFailure")),
		)

		plan := r.newPlan(t, failStep("1"))

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
	})
	t.Run("OnFailureHandlerRunsForRejectedRootDAGWithAutoRetryPending", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withForcedStatus(ir.Rejected),
			withDAGAutoRetry(0, 2, true),
			withOnFailure(successStep("onFailure")),
			withOnExit(successStep("onExit")),
		)

		plan := r.newPlan(t, successStep("1"))

		result := plan.assertRun(t, ir.Rejected)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
	})
	t.Run("CancelOnSignal", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1", withCommand("sleep 0.5")),
		)

		go func() {
			waitForNodeStatus(plan.Plan, "1", ir.NodeRunning, 5*time.Second)
			plan.signal(syscall.SIGTERM)
		}()

		result := plan.assertRun(t, ir.Aborted)

		result.assertNodeStatus(t, "1", ir.NodeAborted)
	})
	t.Run("Repeat", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		repeatMarker := filepath.Join(t.TempDir(), "repeat.marker")

		plan := r.newPlan(t,
			newStep("1",
				withScript(func() string {
					if windowsShellTest() {
						return fmt.Sprintf(`
								if (-not (Test-Path %s)) {
									%s
									exit 0
								}
								%s
							`, test.PowerShellQuote(repeatMarker), createEmptyFileCommand(repeatMarker), test.Sleep(5*time.Second))
					}
					return fmt.Sprintf(`
							if [ ! -f %s ]; then
								%s
								exit 0
							fi
							%s
						`, test.PosixQuote(repeatMarker), createEmptyFileCommand(repeatMarker), test.Sleep(5*time.Second))
				}()),
				withRepeatPolicy(true, time.Millisecond*100),
			),
		)

		go func() {
			waitForNodeDoneCount(plan.Plan, "1", 1, 5*time.Second)
			plan.cancel(t)
		}()

		result := plan.assertRun(t, ir.Aborted)

		// 1 should be repeated 2 times
		result.assertNodeStatus(t, "1", ir.NodeAborted)

		node := result.nodeByName(t, "1")
		// Windows can report the cancellation before the first repeat is committed,
		// but it must never count a completed second execution.
		if windowsShellTest() {
			require.LessOrEqual(t, node.State().DoneCount, 1)
		} else {
			require.Equal(t, 1, node.State().DoneCount)
		}
	})
	t.Run("RepeatFail", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(failExecutorType),
				withRepeatPolicy(true, time.Millisecond*50),
			),
		)

		result := plan.assertRun(t, ir.Failed)

		// Done count should be 1 because it failed and not repeated
		result.assertNodeStatus(t, "1", ir.NodeFailed)

		node := result.nodeByName(t, "1")
		require.Equal(t, 1, node.State().DoneCount)
	})
	// The attempt blocks until released so the stop is certain to arrive while
	// it runs; a running node may not have started its first attempt yet.
	t.Run("StopRepetitiveTaskGracefully", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		started, release := filepath.Join(dir, "started"), filepath.Join(dir, "release")
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withCommand(gatedCommand(started, release)),
				withRepeatPolicy(true, time.Millisecond*50),
			),
		)

		running := make(chan bool, 1)
		go func() {
			running <- waitForFile(started, platformTestDuration(5*time.Second, 30*time.Second))
			plan.signal(syscall.SIGTERM)
			_ = os.WriteFile(release, nil, 0600)
		}()

		result := plan.assertRun(t, ir.Succeeded)
		require.True(t, <-running, "attempt did not start")

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
	})
	t.Run("WorkingDirNoExist", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		blockingFile := filepath.Join(t.TempDir(), "not-a-directory")
		require.NoError(t, os.WriteFile(blockingFile, nil, 0o600))
		workingDir := filepath.Join(blockingFile, "child")

		plan := r.newPlan(t,
			newStep("1", withWorkingDir(workingDir),
				withScript("echo 1"),
			),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)

		require.Contains(t, result.Error.Error(), "failed to create working directory")
	})
	t.Run("InvalidWorkingDirReferencePreservesLiteralPathForScript", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		sentinel := filepath.Join(t.TempDir(), "executed")
		plan := r.newPlan(t,
			newStep("1", withWorkingDir("${consts.missing}"),
				withScript(createEmptyFileCommand(sentinel)),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		node := plan.GetNodeByName("1")
		require.NotNil(t, node)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		assert.Equal(t, filepath.Join(plan.workDir, "${consts.missing}"), node.State().WorkingDir)
		require.FileExists(t, sentinel)
	})
	t.Run("OutputVariables", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1: echo hello > OUT
		// 2: echo $OUT > RESULT
		plan := r.newPlan(t,
			newStep("1", withCommand("echo hello"), withOutput("OUT")),
			newStep("2", withCommand("echo $OUT"), withDepends("1"), withOutput("RESULT")),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)

		node := result.nodeByName(t, "2")

		// check if RESULT variable is set to "hello"
		output, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		require.Equal(t, "RESULT=hello", output, "expected output %q, got %q", "hello", output)
	})
	t.Run("OutputInheritance", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1: echo hello > OUT
		// 2: echo world > OUT2 (depends on 1)
		// 3: echo $OUT $OUT2 > RESULT (depends on 2)
		// RESULT should be "hello world"
		plan := r.newPlan(t,
			newStep("1", withCommand("echo hello"), withOutput("OUT")),
			newStep("2", withCommand("echo world"), withOutput("OUT2"), withDepends("1")),
			newStep("3", withCommand("echo $OUT $OUT2"), withDepends("2"), withOutput("RESULT")),
			newStep("4", withCommand("sleep 0.1")),
			// 5 should not have reference to OUT or OUT2
			newStep("5", withCommand("echo $OUT $OUT2"), withDepends("4"), withOutput("RESULT2")),
		)

		result := plan.assertRun(t, ir.Succeeded)

		node := result.nodeByName(t, "3")
		output, _ := node.NodeData().State.OutputVariables.Load("RESULT")
		outputText, ok := output.(string)
		require.True(t, ok, "output variable is not a string")
		normalizedOutput := "RESULT=" + strings.Join(strings.Fields(strings.TrimPrefix(outputText, "RESULT=")), " ")
		require.Equal(t, "RESULT=hello world", normalizedOutput, "expected output %q, got %q", "hello world", output)

		node2 := result.nodeByName(t, "5")
		output2, _ := node2.NodeData().State.OutputVariables.Load("RESULT2")
		require.Equal(t, "RESULT2=", output2, "expected output %q, got %q", "", output)
	})
	t.Run("OutputJSONReference", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		jsonData := `{"key": "value"}`
		plan := r.newPlan(t,
			newStep("1", withCommand(test.Output(jsonData)), withOutput("OUT")),
			newStep("2", withCommand(test.ExpandedOutput("${OUT.key}")), withDepends("1"), withOutput("RESULT")),
		)

		result := plan.assertRun(t, ir.Succeeded)

		// check if RESULT variable is set to "value"
		node := result.nodeByName(t, "2")

		output, _ := node.NodeData().State.OutputVariables.Load("RESULT")
		require.Equal(t, "RESULT=value", output, "expected output %q, got %q", "value", output)
	})
	t.Run("HandlingJSONWithSpecialChars", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		jsonData := `{\n\t"key": "value"\n}\n`
		plan := r.newPlan(t,
			newStep("1", withCommand(test.OutputEscaped(jsonData)), withOutput("OUT")),
			newStep("2", withCommand(test.ExpandedOutput("${OUT.key}")), withDepends("1"), withOutput("RESULT")),
		)

		result := plan.assertRun(t, ir.Succeeded)

		// check if RESULT variable is set to "value"
		node := result.nodeByName(t, "2")

		output, _ := node.NodeData().State.OutputVariables.Load("RESULT")
		require.Equal(t, "RESULT=value", output, "expected output %q, got %q", "value", output)
	})
	t.Run("SpecialVarsDAGRUNLOGFILE", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1", withCommand(test.ExpandedOutput("${DAG_RUN_LOG_FILE}")), withOutput("RESULT")),
		)

		result := plan.assertRun(t, ir.Succeeded)
		node := result.nodeByName(t, "1")

		outputRaw, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		output, ok := outputRaw.(string)
		require.True(t, ok, "output variable is not a string")
		require.True(t, strings.HasPrefix(output, "RESULT="), "unexpected output %q", output)
		require.True(t, strings.HasSuffix(strings.TrimPrefix(output, "RESULT="), ".log"), "unexpected output %q", output)
	})
	t.Run("SpecialVarsDAGRUNSTEPSTDOUTFILE", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1", withCommand(test.ExpandedOutput("${DAG_RUN_STEP_STDOUT_FILE}")), withOutput("RESULT")),
		)

		result := plan.assertRun(t, ir.Succeeded)
		node := result.nodeByName(t, "1")

		outputRaw, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		output, ok := outputRaw.(string)
		require.True(t, ok, "output variable is not a string")
		require.True(t, strings.HasPrefix(output, "RESULT="), "unexpected output %q", output)
		require.True(t, strings.HasSuffix(strings.TrimPrefix(output, "RESULT="), ".out"), "unexpected output %q", output)
	})
	t.Run("SpecialVarsDAGRUNSTEPSTDERRFILE", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1", withCommand(test.ExpandedOutput("${DAG_RUN_STEP_STDERR_FILE}")), withOutput("RESULT")),
		)

		result := plan.assertRun(t, ir.Succeeded)
		node := result.nodeByName(t, "1")

		outputRaw, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		output, ok := outputRaw.(string)
		require.True(t, ok, "output variable is not a string")
		require.True(t, strings.HasPrefix(output, "RESULT="), "unexpected output %q", output)
		require.True(t, strings.HasSuffix(strings.TrimPrefix(output, "RESULT="), ".err"), "unexpected output %q", output)
	})
	t.Run("SpecialVarsDAGRUNID", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1", withCommand("echo $DAG_RUN_ID"), withOutput("RESULT")),
		)

		result := plan.assertRun(t, ir.Succeeded)
		node := result.nodeByName(t, "1")

		output, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		require.Regexp(t, `RESULT=[a-f0-9-]+`, output, "unexpected output %q", output)
	})
	t.Run("SpecialVarsDAGNAME", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1", withCommand("echo $DAG_NAME"), withOutput("RESULT")),
		)

		result := plan.assertRun(t, ir.Succeeded)
		node := result.nodeByName(t, "1")

		output, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		require.Equal(t, "RESULT=test_dag", output, "unexpected output %q", output)
	})
	t.Run("SpecialVarsDAGRUNSTEPNAME", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("step_test", withCommand("echo $DAG_RUN_STEP_NAME"), withOutput("RESULT")),
		)

		result := plan.assertRun(t, ir.Succeeded)
		node := result.nodeByName(t, "step_test")

		output, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		require.Equal(t, "RESULT=step_test", output, "unexpected output %q", output)
	})
	t.Run("StdoutPathExpandsStepNameBeforePrepare", func(t *testing.T) {
		t.Parallel()
		stdoutPath := filepath.Join(t.TempDir(), "dag_${DAG_RUN_STEP_NAME}_out.log")
		step := ir.Step{Name: "second", Stdout: stdoutPath}
		node := runtime.NewNode(step, runtime.NodeState{})
		node.Init()

		ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "test_dag"}, "test-run", "test.log")
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

		err := node.Prepare(ctx, t.TempDir(), "test-run")
		require.NoError(t, err)
		t.Cleanup(func() {
			require.NoError(t, node.Teardown())
		})
		require.Equal(t, strings.ReplaceAll(stdoutPath, "${DAG_RUN_STEP_NAME}", "second"), node.Step().Stdout)
	})
	t.Run("StdoutPathExpandsStepEnvBeforePrepare", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		stdoutPath := filepath.Join(t.TempDir(), "${LOG_NAME}.log")

		plan := r.newPlan(t,
			newStep("writer",
				withCommand("echo meh"),
				withEnvVars("LOG_NAME=prepared-output"),
				withStdout(stdoutPath),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		node := result.nodeByName(t, "writer")

		require.Equal(t, strings.ReplaceAll(stdoutPath, "${LOG_NAME}", "prepared-output"), node.Step().Stdout)
	})
	t.Run("StdoutPathExpandsUpstreamStepRefBeforePrepare", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		stdoutPath := "${first.stdout}.copy"

		plan := r.newPlan(t,
			newStep("first",
				withID("first"),
				withCommand("echo upstream"),
			),
			newStep("second",
				withDepends("first"),
				withCommand("echo downstream"),
				withStdout(stdoutPath),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		first := result.nodeByName(t, "first")
		second := result.nodeByName(t, "second")

		expected := first.GetStdout() + ".copy"
		require.Equal(t, expected, second.Step().Stdout)
		content, err := os.ReadFile(expected)
		require.NoError(t, err)
		assert.Contains(t, string(content), "downstream")
	})

	t.Run("RedirectToDevNull", func(t *testing.T) {
		t.Parallel()
		if windowsShellTest() {
			t.Skip("uses /dev/null")
		}
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("quiet",
				withCommand("echo discarded"),
				withStdout("/dev/null"),
				withStderr("/dev/null"),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "quiet", ir.NodeSucceeded)
	})

	t.Run("StdinPipesStepStdoutFileToProcess", func(t *testing.T) {
		t.Parallel()
		if windowsShellTest() {
			t.Skip("uses cat to read stdin")
		}
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("first",
				withID("first"),
				withCommand("echo upstream-data"),
			),
			newStep("second",
				withDepends("first"),
				withStdin("${first.stdout}"),
				withCommand("cat"),
				withOutput("OUT"),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "first", ir.NodeSucceeded)
		result.assertNodeStatus(t, "second", ir.NodeSucceeded)

		node := result.nodeByName(t, "second")
		output, ok := node.NodeData().State.OutputVariables.Load("OUT")
		require.True(t, ok, "output variable not found")
		assert.Equal(t, "OUT=upstream-data", output)
	})

	t.Run("StdinMissingFileFailsStep", func(t *testing.T) {
		t.Parallel()
		if windowsShellTest() {
			t.Skip("uses cat to read stdin")
		}
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("reader",
				withStdin("does-not-exist.txt"),
				withCommand("cat"),
			),
		)

		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "reader", ir.NodeFailed)
	})

	t.Run("StdinEmptyAfterResolutionFailsStep", func(t *testing.T) {
		t.Parallel()
		if windowsShellTest() {
			t.Skip("uses cat to read stdin")
		}
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("reader",
				withEnvVars("EMPTY="),
				withStdin("${env.EMPTY}"),
				withCommand("cat"),
			),
		)

		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "reader", ir.NodeFailed)
		node := result.nodeByName(t, "reader")
		require.ErrorContains(t, node.State().Error, "resolved to an empty path")
	})

	t.Run("StdinUnresolvedReferenceFailsStep", func(t *testing.T) {
		t.Parallel()
		if windowsShellTest() {
			t.Skip("uses cat to read stdin")
		}
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("reader",
				withStdin("${no_such_step.stdout}"),
				withCommand("cat"),
			),
		)

		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "reader", ir.NodeFailed)
		node := result.nodeByName(t, "reader")
		require.ErrorContains(t, node.State().Error, "must resolve before execution")
	})

	t.Run("DAGRunStatusNotAvailableToMainSteps", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withScript(dagRunStatusUnsetScript()),
				withOutput("RESULT"),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		node := result.nodeByName(t, "1")

		output, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		require.Equal(t, "RESULT=unset", output, "unexpected output %q", output)
	})

	t.Run("RepeatPolicyRepeatWhileConditionExits0", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		counterFile := filepath.Join(os.TempDir(), fmt.Sprintf("repeat_exit0_%s", uuid.Must(uuid.NewV7()).String()))
		defer func() { _ = os.Remove(counterFile) }()
		plan := r.newPlan(t,
			newStep("1",
				withScript(repeatCounterScript(counterFile, false)),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
					step.RepeatPolicy.Condition = &ir.Condition{
						Condition: repeatCounterEqualsCommand(counterFile, "1"),
					}
					step.RepeatPolicy.Interval = 20 * time.Millisecond
				},
			),
		)
		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		node := result.nodeByName(t, "1")
		assert.Equal(t, 2, node.State().DoneCount)
	})

	t.Run("RepeatPolicyRepeatsWhileCommandExitCodeMatches", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		countFile := filepath.Join(os.TempDir(), fmt.Sprintf("repeat_exitcode_%s", uuid.Must(uuid.NewV7()).String()))
		err := os.Remove(countFile)
		if err != nil && !os.IsNotExist(err) {
			require.NoError(t, err)
		}
		defer func() {
			err := os.Remove(countFile)
			if err != nil && !os.IsNotExist(err) {
				require.NoError(t, err)
			}
		}()
		plan := r.newPlan(t,
			newStep("1",
				withScript(repeatCounterExitCodeScript(countFile)),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
					step.RepeatPolicy.ExitCode = []int{42}
					step.RepeatPolicy.Interval = 50 * time.Millisecond
				},
			),
		)
		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		node := result.nodeByName(t, "1")
		assert.GreaterOrEqual(t, node.State().DoneCount, 2)
	})

	// Each repeat resolves the step again, so the index advances in
	// Dagu-resolved fields and step env as well as in the environment variable.
	// ACC refers to its own earlier value and must not grow across repeats.
	t.Run("RepeatIndex", func(t *testing.T) {
		t.Parallel()
		appendIndexes := func(file string) string {
			return test.ForOS(
				"printf '%s|%s|%s|%s\\n' '${context.step.repeat_index}' \"$IDX\" \"$DAG_RUN_STEP_REPEAT_INDEX\" \"$ACC\" >> "+test.PosixQuote(file),
				"Add-Content -Path "+test.PowerShellQuote(file)+" -Value ('${context.step.repeat_index}' + '|' + $env:IDX + '|' + $env:DAG_RUN_STEP_REPEAT_INDEX + '|' + $env:ACC)",
			)
		}
		cases := []struct {
			name string
			run  func(file string) stepOption
		}{
			{name: "Script", run: func(file string) stepOption { return withScript(appendIndexes(file)) }},
			{name: "Command", run: func(file string) stepOption { return withCommand(appendIndexes(file)) }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := setupRunner(t)
				file := filepath.Join(t.TempDir(), "indexes.log")
				plan := r.newPlan(t,
					newStep("1",
						tc.run(file),
						withEnvVars("IDX=${context.step.repeat_index}", "ACC=a", "ACC=${ACC}b"),
						func(step *ir.Step) {
							step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
							step.RepeatPolicy.Limit = 3
						},
					),
				)
				result := plan.assertRun(t, ir.Succeeded)
				assert.Equal(t, 3, result.nodeByName(t, "1").State().DoneCount)
				data, err := os.ReadFile(file)
				require.NoError(t, err)
				// PowerShell's Add-Content writes CRLF line endings.
				got := strings.ReplaceAll(string(data), "\r\n", "\n")
				assert.Equal(t, "0|0|0|ab\n1|1|1|ab\n2|2|2|ab\n", got)
			})
		}
	})

	// A parallel parent schedules the retries of its child's steps. The retry
	// resumes the repeat sequence, so the failed execution runs again with its
	// own index and the repeat limit still counts the earlier executions.
	t.Run("RepeatIndexAfterParentRetry", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		dir := t.TempDir()
		file := filepath.Join(dir, "indexes.log")
		failedOnce := filepath.Join(dir, "failed-once")
		step := newStep("1",
			withScript(test.ForOS(
				"printf '%s\\n' \"$DAG_RUN_STEP_REPEAT_INDEX\" >> "+test.PosixQuote(file)+"\n"+
					"if [ \"$DAG_RUN_STEP_REPEAT_INDEX\" = 1 ] && [ ! -e "+test.PosixQuote(failedOnce)+" ]; then : > "+test.PosixQuote(failedOnce)+"; exit 1; fi",
				"Add-Content -Path "+test.PowerShellQuote(file)+" -Value $env:DAG_RUN_STEP_REPEAT_INDEX\n"+
					"if ($env:DAG_RUN_STEP_REPEAT_INDEX -eq '1' -and -not (Test-Path "+test.PowerShellQuote(failedOnce)+")) { New-Item -ItemType File -Path "+test.PowerShellQuote(failedOnce)+" | Out-Null; exit 1 }",
			)),
			func(step *ir.Step) {
				step.RetryPolicy.Limit = 1
				step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
				step.RepeatPolicy.Limit = 3
			},
		)
		dag := &ir.DAG{Name: "test_dag", WorkingDir: dir, Steps: []ir.Step{step}}
		run := func(plan *runtime.Plan) {
			ctx := runtime.NewContext(r.Context, dag, r.cfg.DAGRunID,
				filepath.Join(r.cfg.LogDir, "test_dag.log"),
				runtime.WithEnvVars(runenv.EnvKeyExternalStepRetry+"=1"),
			)
			_ = r.runner.Run(ctx, plan, nil)
		}

		plan, err := runtime.NewPlan(step)
		require.NoError(t, err)
		run(plan)
		require.Equal(t, ir.NodeRetrying, plan.GetNodeByName("1").State().Status)

		retryPlan, err := runtime.CreateStepRetryPlan(dag, plan.Nodes(), "1")
		require.NoError(t, err)
		run(retryPlan)

		assert.Equal(t, ir.NodeSucceeded, retryPlan.GetNodeByName("1").State().Status)
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		// PowerShell's Add-Content writes CRLF line endings.
		got := strings.ReplaceAll(string(data), "\r\n", "\n")
		assert.Equal(t, "0\n1\n1\n2\n", got)
	})

	t.Run("RepeatErrorContinueOn", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name            string
			continueOn      ir.ContinueOn
			status          ir.Status
			nodeStatus      ir.NodeStatus
			dependentStatus ir.NodeStatus
		}{
			{
				name:            "Fail",
				status:          ir.Failed,
				nodeStatus:      ir.NodeFailed,
				dependentStatus: ir.NodeAborted,
			},
			{
				name:            "Continue",
				continueOn:      ir.ContinueOn{Failure: true},
				status:          ir.PartiallySucceeded,
				nodeStatus:      ir.NodeFailed,
				dependentStatus: ir.NodeSucceeded,
			},
			{
				name:            "MarkSuccess",
				continueOn:      ir.ContinueOn{Failure: true, MarkSuccess: true},
				status:          ir.Succeeded,
				nodeStatus:      ir.NodeSucceeded,
				dependentStatus: ir.NodeSucceeded,
			},
			{
				name:            "UnmatchedMarkSuccess",
				continueOn:      ir.ContinueOn{ExitCode: []int{1}, MarkSuccess: true},
				status:          ir.Failed,
				nodeStatus:      ir.NodeFailed,
				dependentStatus: ir.NodeAborted,
			},
		}
		for _, mode := range []ir.RepeatMode{ir.RepeatModeWhile, ir.RepeatModeUntil} {
			for _, tc := range cases {
				t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
					t.Parallel()
					r := setupRunner(t)
					plan := r.newPlan(t,
						newStep("1", withExecutorType(succeedExecutorType), withContinueOn(tc.continueOn),
							func(step *ir.Step) {
								step.RepeatPolicy.RepeatMode = mode
								step.RepeatPolicy.Condition = &ir.Condition{
									Condition: "not-a-number",
									Expected:  "num:>=1",
								}
							},
						),
						successStep("2", "1"),
					)

					// Evaluation errors stop repetition even when continuation permits success.
					result := plan.assertRun(t, tc.status)
					result.assertNodeStatus(t, "1", tc.nodeStatus)
					result.assertNodeStatus(t, "2", tc.dependentStatus)
					node := result.nodeByName(t, "1")
					assert.Equal(t, 1, node.State().DoneCount)
					require.NotErrorIs(t, node.State().Error, runtime.ErrConditionNotMet)
					require.ErrorContains(t, node.State().Error, "is not a number")
					if tc.status != ir.Succeeded {
						require.ErrorContains(t, result.Error, "is not a number")
					}
				})
			}
		}
	})

	t.Run("RepeatPolicyUntilConditionNotMetRespectsLimit", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(succeedExecutorType),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.Condition = &ir.Condition{
						Condition: "pending",
						Expected:  "done",
					}
					step.RepeatPolicy.Interval = 20 * time.Millisecond
					step.RepeatPolicy.Limit = 3
				},
			),
		)

		// A legitimately not-met condition repeats until the limit stops it.
		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		assert.Equal(t, 3, node.State().DoneCount)
	})

	t.Run("RepeatPolicyUntilConditionMetStopsAfterFirstAttempt", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(succeedExecutorType),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.Condition = &ir.Condition{
						Condition: "ready",
						Expected:  "ready",
					}
					step.RepeatPolicy.Interval = 20 * time.Millisecond
				},
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		assert.Equal(t, 1, node.State().DoneCount)
	})
	t.Run("RetryPolicyWithOutputCapture", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a counter file for tracking retry attempts
		counterFile := filepath.Join(os.TempDir(), fmt.Sprintf("retry_output_%s.txt", uuid.Must(uuid.NewV7()).String()))
		defer func() {
			_ = os.Remove(counterFile)
		}()

		// Step that outputs different values on each retry and fails until 3rd attempt
		plan := r.newPlan(t,
			newStep("1",
				withScript(retryOutputSequenceScript(counterFile, []string{
					"output_attempt_1",
					"output_attempt_2",
					"output_attempt_3_success",
				}, 3)),
				withOutput("RESULT"),
				withRetryPolicy(3, time.Millisecond*20),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		require.Equal(t, 1, node.State().DoneCount)  // 1 successful execution
		require.Equal(t, 2, node.State().RetryCount) // 2 retries

		// Verify that output contains only the final successful attempt's output
		output, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		require.Equal(t, "RESULT=output_attempt_3_success", output, "expected final output, got %q", output)
	})
	t.Run("RetryStructuredOutput", func(t *testing.T) {
		t.Parallel()
		// The first attempt writes "boom" to stdout and stderr and fails. The
		// retry writes {"attempt":"2"}, which alone must be published.
		const (
			failCommand = iota
			failOutputFile
			failDecode // the only failure that reads the output
		)
		stdoutJSON := ir.StepOutputEntry{From: ir.StepOutputSourceStdout, Decode: ir.StepOutputDecodeJSON, Select: ".attempt"}
		stderrJSON := ir.StepOutputEntry{From: ir.StepOutputSourceStderr, Decode: ir.StepOutputDecodeJSON, Select: ".attempt"}
		for _, tc := range []struct {
			name  string
			entry ir.StepOutputEntry
			fail  int
			want  string
		}{
			{name: "StdoutJSON", entry: stdoutJSON, fail: failCommand, want: `{"result":"2"}`},
			{name: "StdoutText", entry: ir.StepOutputEntry{From: ir.StepOutputSourceStdout}, fail: failCommand, want: `{"result":"{\"attempt\":\"2\"}"}`},
			{name: "StderrText", entry: ir.StepOutputEntry{From: ir.StepOutputSourceStderr}, fail: failCommand, want: `{"result":"{\"attempt\":\"2\"}"}`},
			{name: "InvalidOutputFile", entry: stdoutJSON, fail: failOutputFile, want: `{"result":"2"}`},
			{name: "StdoutDecodeFails", entry: stdoutJSON, fail: failDecode, want: `{"result":"2"}`},
			{name: "StderrDecodeFails", entry: stderrJSON, fail: failDecode, want: `{"result":"2"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := setupRunner(t)
				attempt := 0
				executorType := registerDeclaredOutputExecutor(t, func(ctx context.Context, e *declaredOutputExecutor) error {
					out := io.MultiWriter(e.stdout, e.stderr)
					attempt++
					if attempt > 1 {
						_, err := fmt.Fprintf(out, `{"attempt":"%d"}`, attempt)
						return err
					}
					if _, err := fmt.Fprintln(out, "boom"); err != nil {
						return err
					}
					switch tc.fail {
					case failOutputFile:
						return os.WriteFile(outputFilePathFromContext(t, ctx), []byte("invalid"), 0o600)
					case failDecode:
						return nil
					default:
						return errors.New("first attempt failed")
					}
				})
				plan := r.newPlan(t, newStep("flaky",
					withExecutorType(executorType), withRetryPolicy(1, time.Millisecond),
					func(step *ir.Step) {
						step.StructuredOutput = map[string]ir.StepOutputEntry{"result": tc.entry}
					},
				))

				result := plan.assertRun(t, ir.Succeeded)
				state := result.nodeByName(t, "flaky").State()
				require.Equal(t, 1, state.RetryCount)
				require.NotNil(t, state.OutputValue)
				assert.JSONEq(t, tc.want, *state.OutputValue)
			})
		}
	})
	t.Run("FailedStepWithOutputCapture", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Step that outputs data but fails
		plan := r.newPlan(t,
			newStep("1",
				withCommand("echo 'error_output'; exit 1"),
				withOutput("ERROR_MSG"),
			),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)

		node := result.nodeByName(t, "1")

		// Verify that output is captured even on failure
		output, ok := node.NodeData().State.OutputVariables.Load("ERROR_MSG")
		require.True(t, ok, "output variable not found")
		require.Equal(t, "ERROR_MSG=error_output", output, "expected output %q, got %q", "error_output", output)
	})
	t.Run("RepeatFailureClearsOutput", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		counterFile := filepath.Join(t.TempDir(), "counter")

		// The first attempt succeeds and publishes; the repeated attempt fails,
		// so its output must not resolve to the earlier attempt's value.
		plan := r.newPlan(t,
			newStep("1",
				withScript(retryOutputSequenceScript(counterFile, []string{`{"value":1}`, ""}, 1)),
				func(step *ir.Step) {
					step.StructuredOutput = map[string]ir.StepOutputEntry{
						"value": {From: ir.StepOutputSourceStdout, Decode: ir.StepOutputDecodeJSON, Select: ".value"},
					}
					step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
					step.RepeatPolicy.ExitCode = []int{0}
					step.RepeatPolicy.Interval = 20 * time.Millisecond
				},
			),
		)

		result := plan.assertRun(t, ir.Failed)
		node := result.nodeByName(t, "1")
		require.Equal(t, 2, node.State().DoneCount)
		require.Nil(t, node.State().OutputValue)
	})
	t.Run("RetryPolicySubDAGRunWithOutputCapture", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a counter file for tracking retry attempts
		counterFile := filepath.Join(os.TempDir(), fmt.Sprintf("retry_sub_output_%s.txt", uuid.Must(uuid.NewV7()).String()))
		defer func() {
			_ = os.Remove(counterFile)
		}()

		// Step that outputs different values on each retry and always fails
		plan := r.newPlan(t,
			newStep("1",
				withScript(retryOutputSequenceScript(counterFile, []string{
					"output_attempt_1",
					"output_attempt_2",
					"output_attempt_3",
				}, -1)),
				withOutput("RESULT"),
				withRetryPolicy(2, time.Millisecond*20),
			),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)

		node := result.nodeByName(t, "1")
		require.Equal(t, 1, node.State().DoneCount)  // 1 execution (failed)
		require.Equal(t, 2, node.State().RetryCount) // 2 retries

		// Verify that output contains the final retry attempt's output
		output, ok := node.NodeData().State.OutputVariables.Load("RESULT")
		require.True(t, ok, "output variable not found")
		require.Equal(t, "RESULT=output_attempt_3", output, "expected final output, got %q", output)
	})
}

// Step-level timeout tests
func TestRunner_StepLevelTimeout(t *testing.T) {
	t.Parallel()

	t.Run("SingleStepTimeoutFailsStep", func(t *testing.T) {
		t.Parallel()
		stepTimeout := platformTestDuration(100*time.Millisecond, 150*time.Millisecond)
		sleepDuration := platformTestDuration(200*time.Millisecond, 350*time.Millisecond)
		maxElapsed := platformTestDuration(1500*time.Millisecond, 3*time.Second)
		r := setupRunner(t, withTimeout(2*time.Second)) // large DAG timeout to ensure step-level fires first
		plan := r.newPlan(t,
			newStep("timeout_step",
				withCommand(test.Sleep(sleepDuration)), // longer than step timeout
				withStepTimeout(stepTimeout),
			),
			successStep("after", "timeout_step"),
		)

		start := time.Now()
		result := plan.assertRun(t, ir.Failed)
		elapsed := time.Since(start)

		// Step should be aborted quickly (< 2s DAG timeout)
		assert.Less(t, elapsed, maxElapsed)
		result.assertNodeStatus(t, "timeout_step", ir.NodeFailed)
		// Downstream dependency is aborted since runner cancels remaining steps after failure
		result.assertNodeStatus(t, "after", ir.NodeAborted)

		node := result.nodeByName(t, "timeout_step")
		// Exit code should be 124 (standard timeout) and error message should mention timeout
		assert.Equal(t, 124, node.State().ExitCode)
		require.NotNil(t, node.State().Error)
		assert.Contains(t, node.State().Error.Error(), "step timed out")
	})

	t.Run("TimeoutPreemptsRetriesAndMarksFailed", func(t *testing.T) {
		t.Parallel()
		stepTimeout := platformTestDuration(100*time.Millisecond, 150*time.Millisecond)
		sleepDuration := platformTestDuration(150*time.Millisecond, 300*time.Millisecond)
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("retry_timeout",
				withCommand(test.JoinShellCommands(
					test.Sleep(sleepDuration),
					"exit 1",
				)),
				withRetryPolicy(5, 50*time.Millisecond), // would retry many times if not timed out
				withStepTimeout(stepTimeout),            // shorter than sleep
			),
		)

		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "retry_timeout", ir.NodeFailed)
		node := result.nodeByName(t, "retry_timeout")
		// Should not have retried because first attempt exceeded timeout
		assert.Equal(t, 0, node.State().RetryCount)
		assert.Equal(t, 124, node.State().ExitCode)
	})

	retryOnTimeout := func(step *ir.Step) { step.RetryPolicy.OnTimeout = true }
	// Long enough for an attempt to start before its timeout on a busy host.
	// The setup of an attempt can take over a second on Windows.
	hangTimeout := platformTestDuration(200*time.Millisecond, 3*time.Second)

	t.Run("OnTimeoutRetriesStep", func(t *testing.T) {
		t.Parallel()
		executorType, attempts := registerFlakyExecutor(t, 1, 0, 0)
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(executorType),
				withStepTimeout(hangTimeout),
				withRetryPolicy(3, 0),
				retryOnTimeout,
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		assert.Equal(t, 1, result.nodeByName(t, "1").State().RetryCount)
		assert.EqualValues(t, 2, attempts.Load())
	})

	t.Run("OnTimeoutLimit", func(t *testing.T) {
		t.Parallel()
		executorType, attempts := registerFlakyExecutor(t, 100, 0, 0)
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(executorType),
				withStepTimeout(hangTimeout),
				withRetryPolicy(2, 0),
				retryOnTimeout,
			),
		)

		result := plan.assertRun(t, ir.Failed)

		state := result.nodeByName(t, "1").State()
		assert.Equal(t, ir.NodeFailed, state.Status)
		assert.Equal(t, 2, state.RetryCount)
		assert.Equal(t, 124, state.ExitCode)
		assert.EqualValues(t, 3, attempts.Load())
	})

	// on_timeout retries a timeout that exit_code does not list, and
	// exit_code still decides on the other failures.
	t.Run("OnTimeoutWithExitCode", func(t *testing.T) {
		t.Parallel()
		executorType, attempts := registerFlakyExecutor(t, 1, 100, 1)
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(executorType),
				withStepTimeout(hangTimeout),
				withRetryPolicy(3, 0),
				retryOnTimeout,
				func(step *ir.Step) { step.RetryPolicy.ExitCodes = []int{2} },
			),
		)

		result := plan.assertRun(t, ir.Failed)

		state := result.nodeByName(t, "1").State()
		assert.Equal(t, 1, state.RetryCount)
		assert.Equal(t, 1, state.ExitCode)
		assert.EqualValues(t, 2, attempts.Load())
	})

	t.Run("OnTimeoutSkipsDAGTimeout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withTimeout(100*time.Millisecond))
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(registerFailAfterContextExecutor(t, 0)),
				withStepTimeout(30*time.Second),
				withRetryPolicy(3, 0),
				retryOnTimeout,
			),
		)

		result := plan.assertRun(t, ir.Failed)

		state := result.nodeByName(t, "1").State()
		assert.Equal(t, ir.NodeFailed, state.Status)
		assert.Zero(t, state.RetryCount)
	})

	t.Run("OnTimeoutSkipsRunDeadline", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(registerFailAfterContextExecutor(t, 0)),
				withStepTimeout(30*time.Second),
				withRetryPolicy(3, 0),
				retryOnTimeout,
			),
		)

		ctx, err := runWithDeadline(t, r, plan, 100*time.Millisecond)

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
		assert.Zero(t, plan.GetNodeByName("1").State().RetryCount)
	})

	// An attempt that may have changed something it could not confirm is
	// never retried, also when the step's own timeout ended it.
	t.Run("OnTimeoutSkipsUnsettled", func(t *testing.T) {
		t.Parallel()
		executorType := registerUnsettledAfterContextExecutor(t)
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(executorType),
				withStepTimeout(hangTimeout),
				withRetryPolicy(3, 0),
				retryOnTimeout,
			),
		)

		result := plan.assertRun(t, ir.Failed)

		state := result.nodeByName(t, "1").State()
		assert.True(t, state.Unsettled)
		assert.Zero(t, state.RetryCount)
	})

	// A deadline of the executor's own, such as a request timeout, is not
	// the step's timeout, although the step fails as timed out.
	t.Run("OnTimeoutSkipsExecutorDeadline", func(t *testing.T) {
		t.Parallel()
		executorType := "test-executor-deadline-" + t.Name()
		registerInProcessExecutor(executorType, fmt.Errorf("request: %w", context.DeadlineExceeded))
		t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(executorType),
				withStepTimeout(30*time.Second),
				withRetryPolicy(3, 0),
				retryOnTimeout,
			),
		)

		result := plan.assertRun(t, ir.Failed)

		state := result.nodeByName(t, "1").State()
		assert.Equal(t, 124, state.ExitCode)
		assert.Zero(t, state.RetryCount)
	})

	// The step's timeout can end the setup of its executor, such as a
	// connection that the setup opens.
	t.Run("OnTimeoutDuringSetup", func(t *testing.T) {
		t.Parallel()
		executorType := "test-setup-timeout-" + t.Name()
		setups := new(atomic.Int32)
		runtimeexec.RegisterExecutor(executorType, func(ctx context.Context, _ ir.Step) (runtimeexec.Executor, error) {
			if setups.Add(1) == 1 {
				<-ctx.Done()
				return nil, fmt.Errorf("connect: %w", ctx.Err())
			}
			return inProcessExecutor{}, nil
		}, nil, registry.ExecutorCapabilities{})
		t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(executorType),
				withStepTimeout(hangTimeout),
				withRetryPolicy(1, 0),
				retryOnTimeout,
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		assert.Equal(t, 1, result.nodeByName(t, "1").State().RetryCount)
		assert.EqualValues(t, 2, setups.Load())
	})

	// A retry that fails before its executor starts, here as it reads the
	// earlier messages of a chat, did not time out, whatever the attempt
	// before it did.
	t.Run("OnTimeoutAfterTimedOutAttempt", func(t *testing.T) {
		t.Parallel()
		handler := newMockMessagesHandler()
		turn := &acpTurn{run: func(ctx context.Context, _ io.Writer) error {
			<-ctx.Done()
			handler.readErr = errors.New("read")
			return ctx.Err()
		}}
		r := setupRunner(t, withMessagesHandler(handler), func(cfg *runtime.Config) { cfg.ExecutorOverride = turn })
		step := newStep("plan",
			withStepTimeout(hangTimeout),
			withRetryPolicy(2, 0),
			retryOnTimeout,
			func(step *ir.Step) { step.RetryPolicy.ExitCodes = []int{2} },
		)
		step.Chat = true
		step.ExecutorConfig.Type = chat.MockExecutorType
		plan := r.newPlan(t, step)

		result := plan.assertRun(t, ir.Failed)

		state := result.nodeByName(t, "plan").State()
		assert.Equal(t, 1, state.RetryCount)
		require.ErrorContains(t, state.Error, "read")
		assert.Equal(t, 1, turn.turns)
	})

	// A manual retry in a live run starts without the timeout of the attempt
	// before it, so its own exit code decides whether the policy retries it.
	t.Run("ManualRetryAfterTimeout", func(t *testing.T) {
		t.Parallel()
		if windowsShellTest() {
			t.Skip("uses POSIX shell file gates")
		}
		r := setupRunner(t, withTimeout(10*time.Second))
		steps := []ir.Step{
			// Hangs on its first run, exits 2 on its second, succeeds on its third.
			newStep("A",
				withScript("n=$(cat runs 2>/dev/null || echo 0); echo $((n+1)) > runs; case $n in 0) sleep 30;; 1) exit 2;; esac"),
				// Long enough for the later runs to end by themselves.
				withStepTimeout(time.Second),
				withRetryPolicy(1, 0),
				func(step *ir.Step) { step.RetryPolicy.ExitCodes = []int{2} },
			),
			newStep("B", withScript("while [ ! -f release ]; do sleep 0.05; done")),
		}
		p := r.newPlan(t, steps...)
		ctx := runtime.NewContext(r.Context, &ir.DAG{Name: "manual", Steps: steps, WorkingDir: p.workDir}, r.cfg.DAGRunID, "")
		done := make(chan error, 1)
		go func() { done <- r.runner.Run(ctx, p.Plan, nil) }()
		var id string
		require.Eventually(t, func() bool {
			id = failureOf(p.Plan, "A")
			return id != ""
		}, 5*time.Second, 10*time.Millisecond)

		require.Empty(t, r.rerun(ctx, p.Plan, "A", id).Reason)
		require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))

		require.NoError(t, <-done)
		assert.Equal(t, 1, p.GetNodeByName("A").State().RetryCount)
	})

	// The error of a child run carries the timeout of the child's step, which
	// is not the calling step's own timeout.
	t.Run("OnTimeoutSkipsChildStepTimeout", func(t *testing.T) {
		t.Parallel()
		executorType, _ := registerFlakyExecutor(t, 1, 0, 0)
		child := setupRunner(t)
		childRun := child.newPlan(t,
			newStep("work", withExecutorType(executorType), withStepTimeout(hangTimeout)),
		).assertRun(t, ir.Failed)

		runs := &childRuns{err: childRun.Error}
		r := setupRunner(t)
		plan := r.newCallPlan(t, runs,
			newStep("call",
				withRetryPolicy(1, 0),
				retryOnTimeout,
				func(step *ir.Step) { step.RetryPolicy.ExitCodes = []int{2} },
			),
			"",
		)

		result := plan.assertRun(t, ir.Failed)

		assert.Zero(t, result.nodeByName(t, "call").State().RetryCount)
		assert.Len(t, runs.started(), 1)
	})

	// A child run that returned no result once the step's context ended,
	// such as one whose dispatch got no reply, may still run.
	t.Run("OnTimeoutSkipsChildWithoutResult", func(t *testing.T) {
		t.Parallel()
		runs := &timedOutChildRuns{lost: true}
		r := setupRunner(t)
		plan := r.newCallPlan(t, runs,
			newStep("call", withStepTimeout(hangTimeout), withRetryPolicy(1, 0), retryOnTimeout),
			"slow",
		)

		result := plan.assertRun(t, ir.Failed)

		state := result.nodeByName(t, "call").State()
		assert.True(t, state.Unsettled)
		assert.Zero(t, state.RetryCount)
		assert.Len(t, runs.started(), 1)
	})

	// An output that overflows max_output_size does not hide the timeout
	// from on_timeout.
	t.Run("OnTimeoutWithOutputError", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withScript(test.ForOS(
					"for i in $(seq 1 40); do echo xxxxxxxx; done; sleep 30",
					"1..40 | ForEach-Object { Write-Output xxxxxxxx }; Start-Sleep 30",
				)),
				withOutput("RESULT"),
				withStepTimeout(platformTestDuration(time.Second, 3*time.Second)),
				withRetryPolicy(1, 0),
				retryOnTimeout,
				func(step *ir.Step) { step.RetryPolicy.ExitCodes = []int{2} },
			),
		)
		plan.maxOutputSize = 64

		result := plan.assertRun(t, ir.Failed)

		state := result.nodeByName(t, "1").State()
		assert.Equal(t, 1, state.RetryCount)
		assert.Equal(t, 124, state.ExitCode)
	})

	// The timeout is decided when the action returns. A timeout that ends
	// while the executor closes changes neither a success nor a deadline of
	// the executor's own.
	t.Run("OnTimeoutAfterActionReturned", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			err      error
			status   ir.Status
			exitCode int
		}{
			{name: "Success", status: ir.Succeeded},
			{name: "ExecutorDeadline", err: fmt.Errorf("request: %w", context.DeadlineExceeded), status: ir.Failed, exitCode: 124},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				executorType, attempts := registerSlowCloseExecutor(t, tc.err)
				r := setupRunner(t)
				plan := r.newPlan(t,
					newStep("1",
						withExecutorType(executorType),
						withStepTimeout(hangTimeout),
						withRetryPolicy(3, 0),
						retryOnTimeout,
					),
				)

				result := plan.assertRun(t, tc.status)

				state := result.nodeByName(t, "1").State()
				assert.Equal(t, tc.exitCode, state.ExitCode)
				assert.Zero(t, state.RetryCount)
				assert.EqualValues(t, 1, attempts.Load())
			})
		}
	})

	// While a timed-out step waits to run again, it runs, as in the wait of
	// any other retry, so the run is not over.
	t.Run("OnTimeoutBackoffKeepsStepRunning", func(t *testing.T) {
		t.Parallel()
		executorType, attempts := registerFlakyExecutor(t, 1, 0, 0)
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(executorType),
				withStepTimeout(hangTimeout),
				withRetryPolicy(1, time.Second),
				retryOnTimeout,
			),
		)
		ctx := dagPreconditionContext(r, plan)
		done := make(chan error, 1)
		go func() { done <- r.runner.Run(ctx, plan.Plan, nil) }()

		node := plan.GetNodeByName("1")
		require.Eventually(t, func() bool { return node.GetRetryCount() == 1 }, 15*time.Second, 5*time.Millisecond)
		assert.Equal(t, ir.NodeRunning, node.State().Status)
		assert.Equal(t, ir.Running, r.runner.Status(ctx, plan.Plan))

		require.NoError(t, <-done)
		assert.Equal(t, ir.Succeeded, r.runner.Status(ctx, plan.Plan))
		assert.EqualValues(t, 2, attempts.Load())
	})

	// A parallel step that its timeout ends fails as timed out, though some
	// of its children succeeded. Its next attempt starts once the children
	// of the last one have stopped.
	t.Run("OnTimeoutParallelStep", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			onTimeout bool
			status    ir.Status
		}{
			{name: "WithoutOnTimeout", status: ir.Failed},
			{name: "WithOnTimeout", onTimeout: true, status: ir.Succeeded},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				runs := &timedOutChildRuns{}
				r := setupRunner(t)
				plan := r.newParallelPlan(t, runs,
					newStep("fan-out",
						withStepTimeout(hangTimeout),
						withRetryPolicy(1, 0),
						func(step *ir.Step) { step.RetryPolicy.OnTimeout = tc.onTimeout },
					),
					"fast", "slow",
				)

				result := plan.assertRun(t, tc.status)

				state := result.nodeByName(t, "fan-out").State()
				if tc.onTimeout {
					assert.Equal(t, 1, state.RetryCount)
					assert.False(t, runs.hasOverlapped(), "a child ran next to its earlier attempt")
					return
				}
				assert.Equal(t, ir.NodeFailed, state.Status)
				assert.Equal(t, 124, state.ExitCode)
				assert.Zero(t, state.RetryCount)
			})
		}
	})

	// A parallel step that its timeout ends is not retried when a child may
	// have done work that another attempt would do again: a child failed
	// unsettled, ended without a result, or did not stop in time.
	t.Run("OnTimeoutParallelStepUnsettled", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			lost  bool
			items []string
		}{
			{name: "UnsettledChild", items: []string{"unsettled", "slow"}},
			{name: "ChildWithoutResult", lost: true, items: []string{"fast", "slow"}},
			{name: "ResultLostEarlier", items: []string{"unknown", "slow"}},
			{name: "ChildThatDoesNotStop", items: []string{"fast", "stuck"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				runs := &timedOutChildRuns{lost: tc.lost, done: t.Context().Done()}
				r := setupRunner(t)
				plan := r.newParallelPlan(t, runs,
					newStep("fan-out",
						withStepTimeout(hangTimeout),
						withRetryPolicy(1, 0),
						retryOnTimeout,
					),
					tc.items...,
				)

				result := plan.assertRun(t, ir.Failed)

				state := result.nodeByName(t, "fan-out").State()
				assert.True(t, state.Unsettled)
				assert.Equal(t, 124, state.ExitCode)
				assert.Zero(t, state.RetryCount)
				assert.Len(t, runs.started(), 2)
			})
		}
	})

	// A stop ends a parallel step that waits for its child runs to stop
	// after its timeout.
	t.Run("OnTimeoutParallelStepStopped", func(t *testing.T) {
		t.Parallel()
		runs := &timedOutChildRuns{done: t.Context().Done(), stopping: make(chan struct{})}
		r := setupRunner(t)
		plan := r.newParallelPlan(t, runs,
			newStep("fan-out",
				withStepTimeout(hangTimeout),
				withRetryPolicy(1, 0),
				retryOnTimeout,
			),
			"stuck",
		)
		plan.maxCleanUpTime = time.Hour
		go func() {
			<-runs.stopping
			plan.signal(syscall.SIGTERM)
		}()

		result := plan.assertRun(t, ir.Aborted)

		assert.Zero(t, result.nodeByName(t, "fan-out").State().RetryCount)
	})

	t.Run("ParallelStepsTimeoutFailIndividually", func(t *testing.T) {
		t.Parallel()
		stepTimeout := platformTestDuration(80*time.Millisecond, 140*time.Millisecond)
		sleepDuration := platformTestDuration(200*time.Millisecond, 320*time.Millisecond)
		r := setupRunner(t, withMaxActiveRuns(3))
		plan := r.newPlan(t,
			newStep("p1", withCommand(test.Sleep(sleepDuration)), withStepTimeout(stepTimeout)),
			newStep("p2", withCommand(test.Sleep(sleepDuration)), withStepTimeout(stepTimeout)),
			newStep("p3", withCommand(test.Sleep(sleepDuration)), withStepTimeout(stepTimeout)),
		)

		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "p1", ir.NodeFailed)
		result.assertNodeStatus(t, "p2", ir.NodeFailed)
		result.assertNodeStatus(t, "p3", ir.NodeFailed)
	})

	t.Run("StepLevelTimeoutOverridesLongDAGTimeoutAndFails", func(t *testing.T) {
		t.Parallel()
		stepTimeout := platformTestDuration(120*time.Millisecond, 180*time.Millisecond)
		sleepDuration := platformTestDuration(300*time.Millisecond, 450*time.Millisecond)
		r := setupRunner(t, withTimeout(5*time.Second))
		plan := r.newPlan(t,
			newStep("short_timeout", withCommand(test.Sleep(sleepDuration)), withStepTimeout(stepTimeout)),
		)
		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "short_timeout", ir.NodeFailed)
		node := result.nodeByName(t, "short_timeout")
		assert.Equal(t, 124, node.State().ExitCode)
	})
}

func TestStatus_String(t *testing.T) {
	tests := []struct {
		status   ir.Status
		expected string
	}{
		{ir.NotStarted, "not_started"},
		{ir.Running, "running"},
		{ir.Failed, "failed"},
		{ir.Aborted, "aborted"},
		{ir.Succeeded, "succeeded"},
		{ir.Queued, "queued"},
		{ir.Status(999), "unknown"}, // Invalid status defaults to "unknown"
	}

	for _, tt := range tests {
		t.Run(tt.expected, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.status.String())
		})
	}
}

func TestStatus_IsActive(t *testing.T) {
	tests := []struct {
		status   ir.Status
		expected bool
	}{
		{ir.NotStarted, false},
		{ir.Running, true},
		{ir.Failed, false},
		{ir.Aborted, false},
		{ir.Succeeded, false},
		{ir.Queued, true},
	}

	for _, tt := range tests {
		t.Run(tt.status.String(), func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.status.IsActive())
		})
	}
}

func TestRunner_StatusPrecedence(t *testing.T) {
	t.Parallel()

	t.Run("RejectedTakesPrecedenceOverWaiting", func(t *testing.T) {
		t.Parallel()

		dag := &ir.DAG{Name: "precedence_test"}
		nodes := []*runtime.Node{
			runtime.NodeWithData(runtime.NodeData{
				Step:  ir.Step{Name: "rejected_step"},
				State: runtime.NodeState{Status: ir.NodeRejected},
			}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  ir.Step{Name: "waiting_step"},
				State: runtime.NodeState{Status: ir.NodeWaiting},
			}),
		}

		plan, err := runtime.NewPlanFromNodes(nodes...)
		require.NoError(t, err)

		runner := runtime.New(&runtime.Config{})
		ctx := runtime.NewContext(context.Background(), dag, "test-run-id", "/tmp/test.log")

		status := runner.Status(ctx, plan)
		require.Equal(t, ir.Rejected, status, "rejected should take precedence over waiting")
	})
}

func TestRunner_DryRun(t *testing.T) {
	t.Parallel()

	r := setupRunner(t, func(cfg *runtime.Config) {
		cfg.Dry = true
	})

	plan := r.newPlan(t,
		successStep("1"),
		successStep("2", "1"),
		successStep("3", "2"),
	)

	result := plan.assertRun(t, ir.Succeeded)

	// In dry run, steps should be marked as success without actual execution
	result.assertNodeStatus(t, "1", ir.NodeSucceeded)
	result.assertNodeStatus(t, "2", ir.NodeSucceeded)
	result.assertNodeStatus(t, "3", ir.NodeSucceeded)
}

func TestRunner_DryRunWithHandlers(t *testing.T) {
	t.Parallel()

	r := setupRunner(t,
		func(cfg *runtime.Config) {
			cfg.Dry = true
		},
		withOnExit(successStep("onExit")),
		withOnSuccess(successStep("onSuccess")),
	)

	plan := r.newPlan(t, successStep("1"))

	result := plan.assertRun(t, ir.Succeeded)

	result.assertNodeStatus(t, "1", ir.NodeSucceeded)
	result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
	result.assertNodeStatus(t, "onSuccess", ir.NodeSucceeded)
}

// A missing shell or command never fails a dry run: the real run may execute
// on another host, or an upstream step may create the executable first.
func TestRunner_DryRunStepChecks(t *testing.T) {
	t.Parallel()

	missing := "dagu-test-missing-9f3c2b1a"

	t.Run("MissingExecutablesSucceed", func(t *testing.T) {
		t.Parallel()
		handler := newStep("onSuccess", withCommand(missing+"-handler"))
		r := setupRunner(t,
			func(cfg *runtime.Config) {
				cfg.Dry = true
			},
			withOnSuccess(handler),
		)

		plan := r.newPlan(t,
			newStep("1", withCommand("true"), withShell(missing+"-shell")),
			newStep("2", withCommand(missing+"-command --flag")),
			newStep("3", withCommand("./no-exec.sh")),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
		result.assertNodeStatus(t, "onSuccess", ir.NodeSucceeded)
	})

	// The following subtests use a missing shell rather than a missing
	// command: command names are not checked under the Windows default
	// shell, while a missing shell is reported on every platform.
	missingShell := withShell(missing + "-shell")

	// A repeating step reports its problems once, not on every pass.
	t.Run("RepeatingStepCheckedOnce", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, func(cfg *runtime.Config) {
			cfg.Dry = true
		})
		step := newStep("1", withCommand("true"), missingShell, withRepeatPolicy(true, 0))
		step.RepeatPolicy.Limit = 3

		plan := r.newPlan(t, step)

		result := plan.assertRun(t, ir.Succeeded)
		require.Equal(t, []runtime.DryRunCheck{{
			Step:    "1",
			Field:   "shell",
			Message: fmt.Sprintf("shell %q not found on this host", missing+"-shell"),
		}}, result.runner.DryRunChecks(result.Plan))
	})

	t.Run("ChecksFollowRunOrder", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			func(cfg *runtime.Config) {
				cfg.Dry = true
			},
			withOnInit(newStep("onInit", withCommand("true"), missingShell)),
			withOnExit(newStep("onExit", withCommand("true"), missingShell)),
		)

		plan := r.newPlan(t, newStep("1", withCommand("true"), missingShell))

		result := plan.assertRun(t, ir.Succeeded)
		var steps []string
		for _, check := range result.runner.DryRunChecks(result.Plan) {
			steps = append(steps, check.Step)
		}
		require.Equal(t, []string{"onInit", "1", "onExit"}, steps)
	})

	t.Run("HandlerEnvErrorFailsHandler", func(t *testing.T) {
		t.Parallel()
		handler := successStep("onSuccess")
		handler.Env = []string{"DAGU_TEST_NO_EQUALS"}
		r := setupRunner(t,
			func(cfg *runtime.Config) {
				cfg.Dry = true
			},
			withOnSuccess(handler),
		)

		plan := r.newPlan(t, successStep("1"))

		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "onSuccess", ir.NodeFailed)
		require.ErrorContains(t, result.Error, "DAGU_TEST_NO_EQUALS")
	})
}

// The step limit holds the other steps back while one runs, and lets every
// step run at once when it allows them. The steps run in process, so the
// limit is all that keeps them apart.
func TestRunner_ConcurrentExecution(t *testing.T) {
	t.Parallel()

	sequentialType, sequential := registerForeachProbeExecutor(t)
	planSequential := setupRunner(t, withMaxActiveRuns(1)).newPlan(t,
		probeSteps(sequentialType, 3, map[string]any{"delay_ms": "50"})...)
	resultSequential := planSequential.assertRun(t, ir.Succeeded)
	resultSequential.assertNodeStatus(t, "1", ir.NodeSucceeded)
	resultSequential.assertNodeStatus(t, "2", ir.NodeSucceeded)
	resultSequential.assertNodeStatus(t, "3", ir.NodeSucceeded)
	assert.Equal(t, 1, sequential.maxActive())

	concurrentType, concurrent := registerForeachProbeExecutor(t)
	planConcurrent := setupRunner(t, withMaxActiveRuns(3)).newPlan(t,
		probeSteps(concurrentType, 3, map[string]any{"wait_for_active": "3"})...)
	resultConcurrent := planConcurrent.assertRun(t, ir.Succeeded)
	resultConcurrent.assertNodeStatus(t, "1", ir.NodeSucceeded)
	resultConcurrent.assertNodeStatus(t, "2", ir.NodeSucceeded)
	resultConcurrent.assertNodeStatus(t, "3", ir.NodeSucceeded)
	assert.Equal(t, 3, concurrent.maxActive())
}

// probeSteps returns count independent steps, named from "1", that run the
// probe action with config.
func probeSteps(probeType string, count int, config map[string]any) []ir.Step {
	steps := make([]ir.Step, 0, count)
	for i := 1; i <= count; i++ {
		steps = append(steps, newStep(strconv.Itoa(i), func(step *ir.Step) {
			step.ExecutorConfig = ir.ExecutorConfig{Type: probeType, Config: maps.Clone(config)}
		}))
	}
	return steps
}

// A negative child value must clear an inherited limit without blocking graph
// scheduling.
func TestRunner_NegativeMaxActiveSteps(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(`
max_active_steps: -1
steps:
  - run: "true"
`), spec.WithBaseConfigContent([]byte("max_active_steps: 1\n")))
	require.NoError(t, err)
	require.Equal(t, -1, dag.MaxActiveSteps)

	const stepCount = 3
	probeType, probe := registerForeachProbeExecutor(t)
	r := setupRunner(t, withMaxActiveRuns(dag.MaxActiveSteps))
	result := r.newPlan(t, probeSteps(probeType, stepCount, map[string]any{"wait_for_active": strconv.Itoa(stepCount)})...).
		assertRun(t, ir.Succeeded)
	for i := 1; i <= stepCount; i++ {
		result.assertNodeStatus(t, strconv.Itoa(i), ir.NodeSucceeded)
	}
	assert.Equal(t, stepCount, probe.maxActive())
}

func TestRunner_ErrorHandling(t *testing.T) {
	t.Parallel()

	t.Run("SetupError", func(t *testing.T) {
		t.Parallel()
		// Create a runner with invalid log directory
		invalidLogDir := "/nonexistent/path/that/should/not/exist"
		if windowsShellTest() {
			invalidLogDir = filepath.Join(t.TempDir(), "invalid*logdir")
		}
		r := setupRunner(t, func(cfg *runtime.Config) {
			cfg.LogDir = invalidLogDir
		})

		plan := r.newPlan(t, successStep("1"))

		// Should fail during setup
		dag := &ir.DAG{Name: "test_dag"}
		logFilename := fmt.Sprintf("%s_%s.log", dag.Name, r.cfg.DAGRunID)
		logFilePath := filepath.Join(r.cfg.LogDir, logFilename)

		ctx := runtime.NewContext(plan.Context, dag, r.cfg.DAGRunID, logFilePath)

		err := r.runner.Run(ctx, plan.Plan, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create log directory")
	})

	t.Run("PanicRecovery", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Exercise failed-step propagation without relying on shell-specific
		// process signaling behavior, which is slow on Windows runners.
		panicStep := newStep("panic", withScript(`
			`+test.Output("About to panic")+`
			exit 1
		`))

		plan := r.newPlan(t, panicStep)

		// The runner should recover from the panic and mark the step as error
		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "panic", ir.NodeFailed)
	})
}

func TestRunner_Metrics(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)

	plan := r.newPlan(t,
		successStep("1"),
		failStep("2"),
		newStep("3", withPrecondition(&ir.Condition{
			Condition: "1",
			Expected:  "0",
		})),
		successStep("4", "1"),
	)

	result := plan.assertRun(t, ir.Failed)

	// Get metrics
	metrics := r.runner.GetMetrics()

	assert.Equal(t, 4, metrics["totalNodes"])
	assert.Equal(t, 2, metrics["completedNodes"]) // 1 and 4
	assert.Equal(t, 1, metrics["failedNodes"])    // 2
	assert.Equal(t, 1, metrics["skippedNodes"])   // 3
	assert.Equal(t, 0, metrics["canceledNodes"])
	assert.NotEmpty(t, metrics["totalExecutionTime"])

	// Verify individual node statuses
	result.assertNodeStatus(t, "1", ir.NodeSucceeded)
	result.assertNodeStatus(t, "2", ir.NodeFailed)
	result.assertNodeStatus(t, "3", ir.NodeSkipped)
	result.assertNodeStatus(t, "4", ir.NodeSucceeded)
}

// A failing step or handler precondition is logged with the step it gates, so
// the run log shows which condition skipped which step.
func TestRunner_LogsFailedPreconditionStep(t *testing.T) {
	t.Parallel()

	notMet := func() stepOption {
		return withPrecondition(&ir.Condition{Condition: "ready", Expected: "waiting"})
	}
	r := setupRunner(t, withOnExit(newStep("onExit", withCommand("exit 0"), notMet())))
	plan := r.newPlan(t, newStep("gated", withCommand("exit 0"), notMet()))

	logPath := filepath.Join(t.TempDir(), "run.log")
	logFile, err := os.Create(logPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = logFile.Close() })
	plan.Context = withLogCapture(plan.Context, logFile)

	plan.assertRun(t, ir.Succeeded)

	logs, err := os.ReadFile(logPath)
	require.NoError(t, err)
	var steps []string
	for _, entry := range conditionLogs(t, bytes.NewReader(logs)) {
		steps = append(steps, entry.Step)
	}
	require.ElementsMatch(t, []string{"gated", "onExit"}, steps)
}

func TestRunner_DAGPreconditions(t *testing.T) {
	t.Parallel()

	t.Run("DAGPreconditionNotMet", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create DAG with precondition that will fail
		dag := &ir.DAG{
			Name: "test_dag",
			Preconditions: []*ir.Condition{
				{
					Condition: "exit 1", // This will fail
				},
			},
		}

		plan := r.newPlan(t, successStep("1"))

		// Custom schedule with DAG preconditions
		logFilename := fmt.Sprintf("%s_%s.log", dag.Name, r.cfg.DAGRunID)
		logFilePath := filepath.Join(r.cfg.LogDir, logFilename)

		ctx := runtime.NewContext(plan.Context, dag, r.cfg.DAGRunID, logFilePath)

		err := r.runner.Run(ctx, plan.Plan, nil)
		require.NoError(t, err) // No error, but dag should be canceled

		// Check that the runner was canceled
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
	})

	t.Run("DAGPreconditionAbortDoesNotLeakToNextRun", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		abortedPlan := r.newPlan(t, successStep("first"))
		abortedDAG := &ir.DAG{
			Name:       "test_dag_aborted",
			WorkingDir: abortedPlan.workDir,
			Preconditions: []*ir.Condition{
				{
					Condition: "$(exit 1)",
					Expected:  "ready",
				},
			},
		}
		abortedLogPath := filepath.Join(r.cfg.LogDir, fmt.Sprintf("%s_%s.log", abortedDAG.Name, r.cfg.DAGRunID))
		abortedCtx := runtime.NewContext(abortedPlan.Context, abortedDAG, r.cfg.DAGRunID, abortedLogPath)

		require.NoError(t, r.runner.Run(abortedCtx, abortedPlan.Plan, nil))
		assert.Equal(t, ir.Aborted, r.runner.Status(abortedCtx, abortedPlan.Plan))

		successPlan := r.newPlan(t, successStep("second"))
		successDAG := &ir.DAG{
			Name:       "test_dag_success",
			WorkingDir: successPlan.workDir,
		}
		successLogPath := filepath.Join(r.cfg.LogDir, fmt.Sprintf("%s_%s.log", successDAG.Name, r.cfg.DAGRunID))
		successCtx := runtime.NewContext(successPlan.Context, successDAG, r.cfg.DAGRunID, successLogPath)

		require.NoError(t, r.runner.Run(successCtx, successPlan.Plan, nil))
		assert.Equal(t, ir.Succeeded, r.runner.Status(successCtx, successPlan.Plan))
	})

	// A timeout that cuts a DAG-level check short fails the run like any
	// other workflow timeout.
	t.Run("DAGPreconditionInterruptedByTimeout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withTimeout(200*time.Millisecond))
		plan := r.newPlan(t, successStep("1"))
		ctx := dagPreconditionContext(r, plan, &ir.Condition{Condition: test.Sleep(30 * time.Second)})

		start := time.Now()
		err := r.runner.Run(ctx, plan.Plan, nil)
		assert.Less(t, time.Since(start), 10*time.Second)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, ir.Failed, r.runner.Status(ctx, plan.Plan))
		assert.Equal(t, ir.NodeNotStarted, plan.GetNodeByName("1").State().Status)
	})

	// The run's deadline that cuts a DAG-level check short aborts the run.
	t.Run("DAGPreconditionInterruptedByRunDeadline", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t, successStep("1"))

		ctx, err := runWithDeadline(t, r, plan, 200*time.Millisecond,
			&ir.Condition{Condition: test.Sleep(30 * time.Second)})

		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
	})

	// An abort that interrupts a DAG-level check aborts the run without
	// waiting for the check to finish.
	t.Run("DAGPreconditionInterruptedByAbort", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t, successStep("1"))
		ctx := dagPreconditionContext(r, plan, &ir.Condition{Condition: test.Sleep(30 * time.Second)})

		go func() {
			time.Sleep(200 * time.Millisecond)
			plan.signal(syscall.SIGTERM)
		}()

		start := time.Now()
		require.NoError(t, r.runner.Run(ctx, plan.Plan, nil))
		assert.Less(t, time.Since(start), 10*time.Second)
		assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
		assert.Equal(t, ir.NodeNotStarted, plan.GetNodeByName("1").State().Status)
	})
}

// dagPreconditionContext returns a run context for a DAG gated by conditions.
func dagPreconditionContext(r testHelper, plan planHelper, conditions ...*ir.Condition) context.Context {
	dag := &ir.DAG{
		Name:          "test_dag",
		WorkingDir:    plan.workDir,
		Preconditions: conditions,
	}
	logFilePath := filepath.Join(r.cfg.LogDir, fmt.Sprintf("%s_%s.log", dag.Name, r.cfg.DAGRunID))
	return runtime.NewContext(plan.Context, dag, r.cfg.DAGRunID, logFilePath)
}

func TestRunner_DAGPreconditionShellReferencePreserved(t *testing.T) {
	t.Parallel()

	if windowsShellTest() {
		t.Skip("DAG precondition shell reference test uses /bin/sh")
	}

	r := setupRunner(t)
	plan := r.newPlan(t, successStep("1"))

	dag := &ir.DAG{
		Name:       "test_dag",
		WorkingDir: plan.workDir,
		Shell:      "/bin/sh",
		ShellArgs:  []string{"${params.shell_arg}"},
		ParamDefs: []ir.ParamDef{{
			Name: "shell_arg",
			Type: ir.ParamDefTypeString,
		}},
		Preconditions: []*ir.Condition{{
			Condition: "exit 0",
		}},
	}
	logFilename := fmt.Sprintf("%s_%s.log", dag.Name, r.cfg.DAGRunID)
	logFilePath := filepath.Join(r.cfg.LogDir, logFilename)
	ctx := runtime.NewContext(plan.Context, dag, r.cfg.DAGRunID, logFilePath)

	err := r.runner.Run(ctx, plan.Plan, nil)
	require.NoError(t, err)
	assert.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
}

func TestRunner_StepPreconditionReferencePreserved(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)
	plan := r.newPlan(t,
		newStep("1",
			withPrecondition(&ir.Condition{Condition: "${params.ready}", Expected: "true"}),
			withCommand("echo should_not_run"),
		),
	)

	dag := &ir.DAG{
		Name:       "test_dag",
		WorkingDir: plan.workDir,
		ParamDefs: []ir.ParamDef{{
			Name: "ready",
			Type: ir.ParamDefTypeString,
		}},
	}
	logFilename := fmt.Sprintf("%s_%s.log", dag.Name, r.cfg.DAGRunID)
	logFilePath := filepath.Join(r.cfg.LogDir, logFilename)
	ctx := runtime.NewContext(plan.Context, dag, r.cfg.DAGRunID, logFilePath)

	err := r.runner.Run(ctx, plan.Plan, nil)
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, r.runner.Status(ctx, plan.Plan))

	node := plan.GetNodeByName("1")
	require.NotNil(t, node)
	assert.Equal(t, ir.NodeSkipped, node.State().Status)
}

func TestRunner_StatusDefersForcedStatusUntilTerminal(t *testing.T) {
	t.Parallel()

	t.Run("RunningStatusWinsBeforeForcedTerminalStatus", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withForcedStatus(ir.Failed))
		plan := r.newPlan(t, newStep("1", withCommand("sleep 0.2")))

		dag := &ir.DAG{Name: "test_dag", WorkingDir: plan.workDir}
		logFilename := fmt.Sprintf("%s_%s.log", dag.Name, r.cfg.DAGRunID)
		logFilePath := filepath.Join(r.cfg.LogDir, logFilename)
		ctx := runtime.NewContext(plan.Context, dag, r.cfg.DAGRunID, logFilePath)

		done := make(chan error, 1)
		go func() {
			done <- r.runner.Run(ctx, plan.Plan, nil)
		}()

		require.Eventually(t, func() bool {
			return r.runner.Status(ctx, plan.Plan) == ir.Running
		}, 2*time.Second, 10*time.Millisecond)

		require.NoError(t, <-done)
		require.Equal(t, ir.Failed, r.runner.Status(ctx, plan.Plan))
	})
}

func TestRunner_SignalHandling(t *testing.T) {
	t.Parallel()

	t.Run("ForceBeforeRun", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withOnAbort(successStep("onAbort")), withOnExit(successStep("onExit")))
		plan := r.newPlan(t, successStep("1"))
		r.runner.Stop(r.Context, plan.Plan, cmdutil.ForceTermination(), nil, false)
		result := plan.assertRun(t, ir.Aborted)
		result.assertNodeStatus(t, "1", ir.NodeNotStarted)
		result.assertNodeStatus(t, "onAbort", ir.NodeSucceeded)
		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
	})

	t.Run("SignalBeforeRun", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t, successStep("1"))

		r.runner.Signal(r.Context, plan.Plan, syscall.SIGTERM, nil, false)

		result := plan.assertRun(t, ir.Aborted)
		result.assertNodeStatus(t, "1", ir.NodeNotStarted)
	})

	t.Run("SignalWithDoneChannel", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Far longer than a busy host holds up the signal, so a run that ends
		// sooner was stopped.
		const stepDuration = 30 * time.Second
		plan := r.newPlan(t,
			newStep("1", withCommand(fmt.Sprintf("sleep %.0f", stepDuration.Seconds()))),
			successStep("2", "1"),
		)

		done := make(chan bool, 1)

		go func() {
			waitForNodeStatus(plan.Plan, "1", ir.NodeRunning, 5*time.Second)
			r.runner.Signal(r.Context, plan.Plan, syscall.SIGTERM, done, false)
		}()

		start := time.Now()
		result := plan.assertRun(t, ir.Aborted)
		elapsed := time.Since(start)

		// Wait for signal completion
		select {
		case <-done:
			// Signal handling completed
		case <-time.After(platformTestDuration(2*time.Second, 10*time.Second)):
			t.Fatal("Signal handling did not complete in time")
		}

		assert.Less(t, elapsed, stepDuration, "the signal must end the step")

		result.assertNodeStatus(t, "1", ir.NodeAborted)
		result.assertNodeStatus(t, "2", ir.NodeNotStarted)
	})

	t.Run("SignalWithOverride", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1", withCommand("sleep 0.5")),
		)

		go func() {
			waitForNodeStatus(plan.Plan, "1", ir.NodeRunning, 5*time.Second)
			r.runner.Signal(r.Context, plan.Plan, syscall.SIGKILL, nil, true)
		}()

		result := plan.assertRun(t, ir.Aborted)
		result.assertNodeStatus(t, "1", ir.NodeAborted)
	})
}

func TestRunner_CancelSuppressesPostStopExecutorStatusError(t *testing.T) {
	t.Parallel()

	executorType, execCh := registerStoppedStatusExecutor(t)
	r := setupRunner(t)

	plan := r.newPlan(t, newStep("1", withExecutorType(executorType)))
	dag := &ir.DAG{Name: "test_dag", WorkingDir: plan.workDir}
	logFilename := fmt.Sprintf("%s_%s.log", dag.Name, r.cfg.DAGRunID)
	logFilePath := path.Join(r.cfg.LogDir, logFilename)
	ctx := runtime.NewContext(plan.Context, dag, r.cfg.DAGRunID, logFilePath)

	done := make(chan error, 1)
	go func() {
		done <- r.runner.Run(ctx, plan.Plan, nil)
	}()

	exec := <-execCh
	<-exec.ready

	r.runner.Signal(ctx, plan.Plan, syscall.SIGTERM, nil, false)

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(platformTestDuration(2*time.Second, 10*time.Second)):
		t.Fatal("runner did not finish after cancellation")
	}

	require.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
	result := runResult{planHelper: plan}
	result.assertNodeStatus(t, "1", ir.NodeAborted)
}

func TestRunner_ComplexDependencyChains(t *testing.T) {
	t.Parallel()

	t.Run("DiamondDependency", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create diamond dependency: 1 -> 2,3 -> 4
		plan := r.newPlan(t,
			successStep("1"),
			successStep("2", "1"),
			successStep("3", "1"),
			successStep("4", "2", "3"),
		)

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
		result.assertNodeStatus(t, "4", ir.NodeSucceeded)
	})

	t.Run("ComplexFailurePropagation", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> 2 (fail) -> 4
		//   -> 3 -------->
		plan := r.newPlan(t,
			successStep("1"),
			failStep("2", "1"),
			successStep("3", "1"),
			successStep("4", "2", "3"),
		)

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeFailed)
		result.assertNodeStatus(t, "3", ir.NodeSucceeded)
		result.assertNodeStatus(t, "4", ir.NodeAborted) // Canceled due to 2's failure
	})
}

// A step must never record a start earlier than the finish of a step it
// depends on, even when the steps are instantaneous. The plan holds a chain
// and many diamonds, so that a join starts while its branches finish.
func TestRunner_StepTimesFollowDependencies(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)

	const length = 30
	const diamonds = 20
	var steps []ir.Step
	depends := map[string][]string{}
	add := func(name string, deps ...string) {
		steps = append(steps, successStep(name, deps...))
		depends[name] = deps
	}
	add("s0")
	for i := 1; i < length; i++ {
		add(fmt.Sprintf("s%d", i), fmt.Sprintf("s%d", i-1))
	}
	for i := range diamonds {
		top := fmt.Sprintf("d%d-top", i)
		add(top)
		add(fmt.Sprintf("d%d-left", i), top)
		add(fmt.Sprintf("d%d-right", i), top)
		add(fmt.Sprintf("d%d-join", i), fmt.Sprintf("d%d-left", i), fmt.Sprintf("d%d-right", i))
	}
	result := r.newPlan(t, steps...).assertRun(t, ir.Succeeded)

	for name, deps := range depends {
		state := result.GetNodeByName(name).State()
		require.False(t, state.StartedAt.IsZero(), name)
		require.False(t, state.FinishedAt.Before(state.StartedAt), "step %s finishes before it starts", name)
		for _, dep := range deps {
			finished := result.GetNodeByName(dep).State().FinishedAt
			require.False(t, state.StartedAt.Before(finished),
				"step %s starts at %s, before the finish of %s at %s", name,
				stringutil.FormatTime(state.StartedAt), dep, stringutil.FormatTime(finished))
		}
	}
}

// A clock that went back after a dependency finished must not give the next
// step a start earlier than that finish. The step keeps its real start when it
// is later.
func TestRunner_StepStartClampedToDependencyFinish(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)

	finished := time.Now().Add(time.Hour)
	plan, err := runtime.NewPlanFromNodes(
		runtime.NewNode(successStep("1"), runtime.NodeState{
			Status:     ir.NodeSucceeded,
			StartedAt:  finished.Add(-time.Second),
			FinishedAt: finished,
		}),
		runtime.NewNode(successStep("2", "1"), runtime.NodeState{Status: ir.NodeNotStarted}),
	)
	require.NoError(t, err)

	result := planHelper{testHelper: r, Plan: plan, workDir: t.TempDir()}.assertRun(t, ir.Succeeded)

	state := result.GetNodeByName("2").State()
	require.True(t, state.StartedAt.Equal(finished), "start %s, want %s",
		stringutil.FormatTime(state.StartedAt), stringutil.FormatTime(finished))
	require.False(t, state.FinishedAt.Before(state.StartedAt), "finish before start")
}

func TestRunner_EdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("EmptyPlan", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t) // No steps

		result := plan.assertRun(t, ir.Succeeded)
		assert.NoError(t, result.Error)
	})

	t.Run("SingleNodePlan", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t, successStep("single"))

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "single", ir.NodeSucceeded)
	})

	t.Run("AllNodesFail", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			failStep("1"),
			failStep("2"),
			failStep("3"),
		)

		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "1", ir.NodeFailed)
		result.assertNodeStatus(t, "2", ir.NodeFailed)
		result.assertNodeStatus(t, "3", ir.NodeFailed)
	})
}

func TestRunner_HandlerNodeAccess(t *testing.T) {
	t.Parallel()

	exitStep := successStep("onExit")
	successHandlerStep := successStep("onSuccess")
	failureStep := successStep("onFailure")
	cancelStep := successStep("onAbort")

	r := setupRunner(t,
		withOnExit(exitStep),
		withOnSuccess(successHandlerStep),
		withOnFailure(failureStep),
		withOnAbort(cancelStep),
	)

	// Run a simple plan to trigger setup
	plan := r.newPlan(t, successStep("1"))
	_ = plan.assertRun(t, ir.Succeeded)

	// Access handler nodes
	assert.NotNil(t, r.runner.HandlerNode(ir.HandlerOnExit))
	assert.NotNil(t, r.runner.HandlerNode(ir.HandlerOnSuccess))
	assert.NotNil(t, r.runner.HandlerNode(ir.HandlerOnFailure))
	assert.NotNil(t, r.runner.HandlerNode(ir.HandlerOnAbort))
	assert.Nil(t, r.runner.HandlerNode(ir.HandlerType("unknown")))
}

func TestRunner_PreconditionWithError(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)

	// Create a step with a precondition that will error (not just return false)
	plan := r.newPlan(t,
		newStep("1",
			withPrecondition(&ir.Condition{
				Condition: "exit 2", // Exit with non-zero code
			}),
			withCommand("echo should_not_run"),
		),
	)

	result := plan.assertRun(t, ir.Succeeded)

	// The step should be skipped but no error should be set for condition not met
	result.assertNodeStatus(t, "1", ir.NodeSkipped)
	// Conditions that exit with non-zero are just "not met", not errors
}

// A step precondition check cut short by workflow abort or timeout aborts the
// step, and the run ends as that abort or timeout defines instead of treating
// the step as skipped or failed.
func TestRunner_StepPreconditionInterrupted(t *testing.T) {
	t.Parallel()

	newInterruptedPlan := func(t *testing.T, r testHelper) planHelper {
		return r.newPlan(t, newStep("1",
			withPrecondition(&ir.Condition{Condition: test.Sleep(30 * time.Second)}),
			withCommand("echo should_not_run"),
		))
	}

	t.Run("Timeout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withTimeout(200*time.Millisecond), withOnFailure(successStep("onFailure")))
		plan := newInterruptedPlan(t, r)

		start := time.Now()
		result := plan.assertRun(t, ir.Failed)
		assert.Less(t, time.Since(start), 10*time.Second)
		require.ErrorIs(t, result.Error, context.DeadlineExceeded)
		result.assertNodeStatus(t, "1", ir.NodeAborted)
		result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
	})

	t.Run("Abort", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withOnAbort(successStep("onAbort")))
		plan := newInterruptedPlan(t, r)

		go func() {
			waitForNodeStatus(plan.Plan, "1", ir.NodeRunning, 5*time.Second)
			plan.signal(syscall.SIGTERM)
		}()

		start := time.Now()
		result := plan.assertRun(t, ir.Aborted)
		assert.Less(t, time.Since(start), 10*time.Second)
		result.assertNodeStatus(t, "1", ir.NodeAborted)
		result.assertNodeStatus(t, "onAbort", ir.NodeSucceeded)
	})
}

func TestRunner_MultipleHandlerExecution(t *testing.T) {
	t.Parallel()

	r := setupRunner(t,
		withOnExit(successStep("onExit")),
		withOnFailure(successStep("onFailure")),
	)

	plan := r.newPlan(t, failStep("1"))

	result := plan.assertRun(t, ir.Failed)

	// Both onFailure and onExit should execute
	result.assertNodeStatus(t, "1", ir.NodeFailed)
	result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
	result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
}

func TestRunner_TimeoutDuringRetry(t *testing.T) {
	t.Parallel()

	r := setupRunner(t, withTimeout(500*time.Millisecond))

	// Step that will keep retrying until timeout
	plan := r.newPlan(t,
		newStep("1",
			withCommand(test.JoinShellCommands(
				test.Sleep(100*time.Millisecond),
				"exit 1",
			)),
			withRetryPolicy(10, 50*time.Millisecond), // Many retries
		),
	)

	start := time.Now()
	result := plan.assertRun(t, ir.Failed)
	elapsed := time.Since(start)

	// Should timeout before completing all retries
	assert.Less(t, elapsed, 5*time.Second)
	result.assertNodeStatus(t, "1", ir.NodeAborted)
}

func TestRunner_CancelDuringHandlerExecution(t *testing.T) {
	t.Parallel()

	r := setupRunner(t,
		withOnExit(newStep("onExit", withScript(test.JoinLines(
			test.Output("handler started"),
			test.Sleep(100*time.Millisecond),
			test.Output("handler done"),
		)))),
	)

	plan := r.newPlan(t, successStep("1"))

	go func() {
		waitForHandlerNodeStatus(r.runner, ir.HandlerOnExit, ir.NodeRunning, 5*time.Second)
		r.runner.Cancel(plan.Plan)
	}()

	// Since we cancel during handler execution, the final status depends on timing
	// The plan completes successfully before cancel takes effect
	result := plan.assertRun(t, ir.Succeeded)

	result.assertNodeStatus(t, "1", ir.NodeSucceeded)
	// Handler should complete successfully
	result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
}

func TestRunner_RepeatErrorCanceled(t *testing.T) {
	t.Parallel()

	for _, mode := range []ir.RepeatMode{ir.RepeatModeWhile, ir.RepeatModeUntil} {
		for _, markSuccess := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/MarkSuccess=%t", mode, markSuccess), func(t *testing.T) {
				t.Parallel()
				executorType, execCh := registerStoppedStatusExecutor(t)
				r := setupRunner(t)
				plan := r.newPlan(t, newStep("1", withExecutorType(executorType),
					withContinueOn(ir.ContinueOn{Failure: true, MarkSuccess: markSuccess}),
					func(step *ir.Step) {
						step.RepeatPolicy.RepeatMode = mode
						step.RepeatPolicy.Condition = &ir.Condition{Condition: "not-a-number", Expected: "num:>=1"}
					},
				))
				ctx := runtime.NewContext(r.Context, &ir.DAG{Name: "test_dag", WorkingDir: plan.workDir}, r.cfg.DAGRunID, "")
				done := make(chan error, 1)
				go func() {
					done <- r.runner.Run(ctx, plan.Plan, nil)
				}()

				exec := <-execCh
				<-exec.ready
				// Cancellation precedes completion so the repeat check sees an aborted attempt.
				r.runner.Cancel(plan.Plan)
				require.NoError(t, exec.Kill(syscall.SIGTERM))

				select {
				case err := <-done:
					require.NoError(t, err)
				case <-time.After(platformTestDuration(2*time.Second, 10*time.Second)):
					t.Fatal("runner did not finish after cancellation")
				}
				require.Equal(t, ir.Aborted, r.runner.Status(ctx, plan.Plan))
				result := runResult{planHelper: plan}
				result.assertNodeStatus(t, "1", ir.NodeAborted)
				require.ErrorContains(t, result.nodeByName(t, "1").State().Error, "executor stopped")
			})
		}
	}
}

func TestRunner_RepeatErrorTimeout(t *testing.T) {
	t.Parallel()

	for _, mode := range []ir.RepeatMode{ir.RepeatModeWhile, ir.RepeatModeUntil} {
		for _, stepTimeout := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/StepTimeout=%t", mode, stepTimeout), func(t *testing.T) {
				t.Parallel()
				timeout := platformTestDuration(100*time.Millisecond, time.Second)
				executorType, _ := registerStoppedStatusExecutor(t)
				dagTimeout := timeout
				if stepTimeout {
					dagTimeout = 0
				}
				r := setupRunner(t, withTimeout(dagTimeout))
				plan := r.newPlan(t, newStep("1", withExecutorType(executorType), func(step *ir.Step) {
					if stepTimeout {
						step.Timeout = timeout
					}
					step.RepeatPolicy.RepeatMode = mode
					step.RepeatPolicy.Condition = &ir.Condition{Condition: "not-a-number", Expected: "num:>=1"}
				}))

				result := plan.assertRun(t, ir.Failed)
				require.ErrorIs(t, result.Error, context.DeadlineExceeded)
				if stepTimeout {
					result.assertNodeStatus(t, "1", ir.NodeFailed)
					assert.Equal(t, 124, result.nodeByName(t, "1").State().ExitCode)
				} else {
					result.assertNodeStatus(t, "1", ir.NodeAborted)
				}
				require.ErrorIs(t, result.nodeByName(t, "1").State().Error, context.DeadlineExceeded)
			})
		}
	}
}

func TestRunner_RepeatConditionTimeout(t *testing.T) {
	t.Parallel()

	for _, mode := range []ir.RepeatMode{ir.RepeatModeWhile, ir.RepeatModeUntil} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			r := setupRunner(t, withTimeout(platformTestDuration(200*time.Millisecond, 2*time.Second)))
			plan := r.newPlan(t, newStep("1", withExecutorType(succeedExecutorType), func(step *ir.Step) {
				step.RepeatPolicy.RepeatMode = mode
				step.RepeatPolicy.Condition = &ir.Condition{Condition: test.Sleep(30 * time.Second)}
			}))

			result := plan.assertRun(t, ir.Failed)
			require.ErrorIs(t, result.Error, context.DeadlineExceeded)
			result.assertNodeStatus(t, "1", ir.NodeAborted)
			assert.Equal(t, 1, result.nodeByName(t, "1").State().DoneCount)
		})
	}
}

func TestRunner_RepeatPolicyWithCancel(t *testing.T) {
	t.Parallel()

	if windowsShellTest() {
		t.Skip("Skipping flaky shell-based repeat cancellation test on Windows")
	}

	r := setupRunner(t)
	dir := t.TempDir()
	counterFile := filepath.Join(dir, "count")
	started, release := filepath.Join(dir, "started"), filepath.Join(dir, "release")

	// The second execution runs until released, so the cancel reaches it
	// while it runs.
	plan := r.newPlan(t,
		newStep("1",
			withScript(repeatCounterThenGateScript(counterFile, 2, started, release)),
			withRepeatPolicy(true, 20*time.Millisecond),
		),
	)

	running := make(chan bool, 1)
	go func() {
		running <- waitForFile(started, platformTestDuration(5*time.Second, 30*time.Second))
		r.runner.Cancel(plan.Plan)
		_ = os.WriteFile(release, nil, 0600)
	}()

	result := plan.assertRun(t, ir.Aborted)
	result.assertNodeStatus(t, "1", ir.NodeAborted)
	node := result.nodeByName(t, "1")
	assert.True(t, <-running, "the repeated execution did not start before the cancel")
	assert.GreaterOrEqual(t, readRepeatCounterValue(t, counterFile), 2)
	assert.Equal(t, 1, node.State().DoneCount)
}

// A stop that arrives while a repeating step checks its repeat condition
// aborts the pending repetition instead of completing the step with the
// finished attempt's outcome, also when the executor reports that outcome.
func TestRunner_RepeatStopDuringCheck(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		action func(t *testing.T) stepOption
	}{
		{
			name:   "Command",
			action: func(*testing.T) stepOption { return withCommand(test.Output("tick")) },
		},
		{
			name: "ReportedStatus",
			action: func(t *testing.T) stepOption {
				return withExecutorType(registerReportedStatusExecutor(t, ir.NodeSucceeded))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			started, release := filepath.Join(dir, "started"), filepath.Join(dir, "release")
			r := setupRunner(t)
			plan := r.newPlan(t, newStep("1", tt.action(t), func(step *ir.Step) {
				step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
				step.RepeatPolicy.Condition = &ir.Condition{Condition: gatedCommand(started, release)}
			}))

			checking := make(chan bool, 1)
			go func() {
				checking <- waitForFile(started, platformTestDuration(5*time.Second, 30*time.Second))
				r.runner.Signal(r.Context, plan.Plan, syscall.SIGTERM, nil, false)
				_ = os.WriteFile(release, nil, 0600)
			}()

			result := plan.assertRun(t, ir.Aborted)
			require.True(t, <-checking, "repeat condition did not start")
			result.assertNodeStatus(t, "1", ir.NodeAborted)
			require.Equal(t, 1, result.nodeByName(t, "1").State().DoneCount)
		})
	}
}

// A failed step that repeats has not ended while its repeat condition is
// checked. The other dependency of the join ends during that check, and the
// step after it lets the check finish.
func TestRunner_RepeatCheckKeepsJoinWaiting(t *testing.T) {
	t.Parallel()
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	dir := t.TempDir()
	checking, release := filepath.Join(dir, "checking"), filepath.Join(dir, "release")
	r := setupRunner(t, withTimeout(10*time.Second))
	plan := r.newPlan(t,
		newStep("repeating", withScript("[ -f failed ] || { touch failed; exit 1; }"), func(step *ir.Step) {
			step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
			step.RepeatPolicy.Condition = &ir.Condition{Condition: gatedCommand(checking, release)}
			step.RepeatPolicy.Limit = 2
		}),
		newStep("other", withScript(fmt.Sprintf("while [ ! -f %s ]; do sleep 0.05; done", test.PosixQuote(checking)))),
		successStep("join", "repeating", "other"),
		newStep("release", withDepends("other"), withCommand(createEmptyFileCommand(release))),
	)

	result := plan.assertRun(t, ir.Succeeded)
	result.assertNodeStatus(t, "join", ir.NodeSucceeded)
	require.Equal(t, 2, result.nodeByName(t, "repeating").State().DoneCount)
}

// A graceful stop lets the running attempt of a repeating step end with its
// own outcome. A forced stop that comes after the attempt's command returned,
// as one at the end of the cleanup time does, has nothing left to stop and
// keeps that outcome.
func TestRunner_RepeatForcedStopAfterCommand(t *testing.T) {
	t.Parallel()

	executorType, exec := registerClosingExecutor(t)
	r := setupRunner(t)
	plan := r.newPlan(t, newStep("1", withExecutorType(executorType), withRepeatPolicy(true, 0)))
	go func() {
		<-exec.running
		r.runner.Signal(r.Context, plan.Plan, os.Interrupt, nil, false)
		close(exec.finish)
		<-exec.closing
		r.runner.Stop(r.Context, plan.Plan, cmdutil.ForceTermination(), nil, false)
		close(exec.release)
	}()

	result := plan.assertRun(t, ir.Succeeded)
	result.assertNodeStatus(t, "1", ir.NodeSucceeded)
}

// A run waits its delay after each start of a step before it starts the next.
func TestRunnerDelay(t *testing.T) {
	t.Parallel()

	// Both steps are ready at once, so the second is queued during the wait.
	newSteps := func() []ir.Step {
		return []ir.Step{
			newStep("first", withExecutorType(succeedExecutorType)),
			newStep("second", withExecutorType(succeedExecutorType)),
		}
	}

	t.Run("BetweenStarts", func(t *testing.T) {
		t.Parallel()
		const delay = 300 * time.Millisecond
		r := setupRunner(t, withTimeout(time.Minute), withDelay(delay))

		start := time.Now()
		r.newPlan(t, newSteps()...).assertRun(t, ir.Succeeded)

		assert.GreaterOrEqual(t, time.Since(start), delay)
	})

	// The timeout of the run ends the wait.
	t.Run("EndsWithTimeout", func(t *testing.T) {
		t.Parallel()
		const delay = 30 * time.Second
		r := setupRunner(t, withTimeout(platformTestDuration(time.Second, 3*time.Second)), withDelay(delay))

		start := time.Now()
		result := r.newPlan(t, newSteps()...).assertRun(t, ir.Failed)

		assert.Less(t, time.Since(start), delay)
		result.assertNodeStatus(t, "first", ir.NodeSucceeded)
		result.assertNodeStatus(t, "second", ir.NodeAborted)
	})

	// The wait holds up neither the answer to a person nor what follows from
	// it: with the last step that can start on hold, the run waits for them.
	t.Run("AnswersCommands", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withDelay(time.Hour))
		steps := append(newSteps(), newStep("third", withDepends("second"), withExecutorType(succeedExecutorType)))
		p := r.newPlan(t, steps...)
		ctx, stop := context.WithCancel(r.Context)
		ctx = runtime.NewContext(ctx, &ir.DAG{Name: "delay", Steps: steps, WorkingDir: p.workDir}, r.cfg.DAGRunID, "")
		done := make(chan error, 1)
		go func() { done <- r.runner.Run(ctx, p.Plan, nil) }()
		defer func() {
			r.runner.RequestStop(p.Plan)
			stop()
		}()
		require.Eventually(t, func() bool { return p.GetNodeByName("first").Status() == ir.NodeSucceeded }, 10*time.Second, 10*time.Millisecond)

		hold, err := dagrun.NewHoldCommand(dagrun.Target{Step: "second"}, true, "alice", time.Now())
		require.NoError(t, err)
		answer, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		require.NoError(t, r.runner.AnswerCommand(answer, p.Plan, hold))

		assert.NotNil(t, p.GetNodeByName("second").State().Hold)
		select {
		case <-done:
			assert.Equal(t, ir.Waiting, r.runner.Status(ctx, p.Plan))
		case <-time.After(10 * time.Second):
			t.Fatal("the run waits for its delay")
		}
	})
}

// TestRunner_SkipWaits gives each skipped wait an hour, so a run that ends
// within runBound skipped it. The run timeout ends a run that waits, so a
// regression fails instead of hanging. The waits are the runner's, so the
// steps whose waits are tested run in process.
func TestRunner_SkipWaits(t *testing.T) {
	t.Parallel()

	const (
		longWait = time.Hour
		runBound = time.Minute
		keptWait = 300 * time.Millisecond
	)
	shortTimeout := platformTestDuration(time.Second, 3*time.Second)
	failOnce := stepmock.Step{Results: []stepmock.Result{{ExitCode: 1}, {}}}

	t.Run("Retry", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withSkipWaits(), withTimeout(runBound), withStepMocks(map[string]stepmock.Step{
			// The step fails twice and then succeeds.
			"1": {Results: []stepmock.Result{{ExitCode: 1}, {ExitCode: 1}, {}}},
		}))
		plan := r.newPlan(t, newStep("1",
			withExecutorType(succeedExecutorType),
			withRetryPolicy(2, longWait),
			func(step *ir.Step) {
				step.RetryPolicy.Backoff = 2
				step.RetryPolicy.MaxInterval = longWait
			},
		))

		start := time.Now()
		result := plan.assertRun(t, ir.Succeeded)

		assert.Less(t, time.Since(start), runBound)
		assert.Equal(t, 2, result.nodeByName(t, "1").State().RetryCount)
		assert.Equal(t, 3, executions(t, result.Plan, "1"))
	})

	t.Run("Repeat", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withSkipWaits(), withTimeout(runBound))
		plan := r.newPlan(t, newStep("1",
			withExecutorType(succeedExecutorType),
			withRepeatPolicy(true, longWait),
			func(step *ir.Step) {
				step.RepeatPolicy.Limit = 3
				step.RepeatPolicy.Backoff = 2
				step.RepeatPolicy.MaxInterval = longWait
			},
		))

		start := time.Now()
		result := plan.assertRun(t, ir.Succeeded)

		assert.Less(t, time.Since(start), runBound)
		assert.Equal(t, 3, result.nodeByName(t, "1").State().DoneCount)
	})

	t.Run("StartDelay", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withSkipWaits(), withTimeout(runBound), withDelay(longWait))
		plan := r.newPlan(t, successStep("1"), successStep("2", "1"))

		start := time.Now()
		result := plan.assertRun(t, ir.Succeeded)

		assert.Less(t, time.Since(start), runBound)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
	})

	t.Run("ForeachBody", func(t *testing.T) {
		t.Parallel()
		probeType, state := registerForeachProbeExecutor(t)
		r := setupRunner(t, withSkipWaits(), withTimeout(runBound))
		step := foreachRuntimeStep(probeType, []any{
			map[string]any{"slug": "one", "url": "https://example.com/one"},
		}, 1)
		step.Foreach.Steps[0].RepeatPolicy = ir.RepeatPolicy{
			RepeatMode: ir.RepeatModeWhile,
			Limit:      3,
			Interval:   longWait,
		}

		start := time.Now()
		r.newPlan(t, step).assertRun(t, ir.Succeeded)

		assert.Less(t, time.Since(start), runBound)
		assert.Len(t, state.records(), 3)
	})

	// A kept step waits its interval while another step of the same run
	// still skips an hour-long one.
	t.Run("KeepWaitsRetry", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withSkipWaits("kept"), withTimeout(runBound), withStepMocks(map[string]stepmock.Step{
			"kept":    failOnce,
			"skipped": failOnce,
		}))
		plan := r.newPlan(t,
			newStep("kept", withExecutorType(succeedExecutorType), withRetryPolicy(1, keptWait)),
			newStep("skipped", withExecutorType(succeedExecutorType), withRetryPolicy(1, longWait)),
		)

		start := time.Now()
		result := plan.assertRun(t, ir.Succeeded)

		assert.GreaterOrEqual(t, time.Since(start), keptWait)
		assert.Equal(t, 1, result.nodeByName(t, "kept").State().RetryCount)
		assert.Equal(t, 1, result.nodeByName(t, "skipped").State().RetryCount)
	})

	// Kept steps with hour-long intervals are still waiting when the run
	// ends, while a skipped step with the same interval finishes. The run
	// ends holdWindow after the skipped step finished and each kept step ran
	// once, which leaves a kept step that does not wait the time to run
	// again.
	t.Run("KeepWaitsHold", func(t *testing.T) {
		t.Parallel()
		const holdWindow = 100 * time.Millisecond
		r := setupRunner(t, withSkipWaits("retry", "repeat"), withTimeout(runBound), withStepMocks(map[string]stepmock.Step{
			"retry":   failOnce,
			"repeat":  {},
			"skipped": failOnce,
		}))
		ctx, cancel := context.WithCancel(r.Context)
		defer cancel()
		r.Context = ctx
		plan := r.newPlan(t,
			newStep("retry", withExecutorType(succeedExecutorType), withRetryPolicy(1, longWait)),
			newStep("repeat",
				withExecutorType(succeedExecutorType),
				withRepeatPolicy(true, longWait),
				func(step *ir.Step) { step.RepeatPolicy.Limit = 2 },
			),
			newStep("skipped", withExecutorType(succeedExecutorType), withRetryPolicy(1, longWait)),
		)
		settled := func() bool {
			return plan.GetNodeByName("skipped").State().Status == ir.NodeSucceeded &&
				plan.GetNodeByName("retry").State().RetryCount >= 1 &&
				plan.GetNodeByName("repeat").State().DoneCount >= 1
		}
		go func() {
			for !settled() && ctx.Err() == nil {
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(holdWindow)
			cancel()
		}()

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "retry", ir.NodeAborted)
		result.assertNodeStatus(t, "repeat", ir.NodeAborted)
		result.assertNodeStatus(t, "skipped", ir.NodeSucceeded)
		assert.Equal(t, 1, executions(t, result.Plan, "retry"))
		assert.Equal(t, 1, executions(t, result.Plan, "repeat"))
		assert.Equal(t, 2, executions(t, result.Plan, "skipped"))
	})

	// The commands outlast runBound, so a timeout that does not fire fails
	// the run status assertion.
	t.Run("StepTimeout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withSkipWaits())
		plan := r.newPlan(t, newStep("1",
			withCommand(test.Sleep(2*runBound)),
			withStepTimeout(shortTimeout),
		))

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeFailed)
		assert.Equal(t, 124, result.nodeByName(t, "1").State().ExitCode)
	})

	t.Run("RunTimeout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withSkipWaits(), withTimeout(shortTimeout))
		plan := r.newPlan(t, newStep("1", withCommand(test.Sleep(2*runBound))))

		result := plan.assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "1", ir.NodeAborted)
	})
}

func TestRunner_ComplexRetryScenarios(t *testing.T) {
	t.Parallel()

	// A stop that reaches the running script ends the attempt without a
	// retry, also when the script traps the signal and exits on its own.
	t.Run("RetryWithSignalTermination", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		started := filepath.Join(t.TempDir(), "started")
		loop := test.ForOS(
			"while :; do "+test.Sleep(50*time.Millisecond)+"; done",
			"while ($true) { "+test.Sleep(50*time.Millisecond)+" }",
		)

		plan := r.newPlan(t,
			newStep("1",
				withScript(test.JoinLines(
					test.ForOS("trap 'exit 143' TERM", ""),
					createEmptyFileCommand(started),
					loop,
				)),
				withRetryPolicy(2, 20*time.Millisecond),
			),
		)

		running := make(chan bool, 1)
		go func() {
			running <- waitForFile(started, platformTestDuration(5*time.Second, 30*time.Second))
			plan.signal(syscall.SIGTERM)
		}()

		result := plan.assertRun(t, ir.Aborted)
		require.True(t, <-running, "the script did not start")
		result.assertNodeStatus(t, "1", ir.NodeAborted)
	})

	t.Run("RetryWithSpecificExitCodes", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		counterFile := filepath.Join(os.TempDir(), fmt.Sprintf("retry_codes_%s", uuid.Must(uuid.NewV7()).String()))
		defer func() { _ = os.Remove(counterFile) }()

		// Step that returns different exit codes
		plan := r.newPlan(t,
			newStep("1",
				withScript(retrySpecificExitCodeScript(counterFile)),
				withRetryPolicy(3, 20*time.Millisecond),
				func(step *ir.Step) {
					step.RetryPolicy.ExitCodes = []int{42} // Only retry on exit code 42
				},
			),
		)

		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "1", ir.NodeFailed)

		node := result.nodeByName(t, "1")
		// Should retry once (first failure with code 42, then fail with code 100)
		assert.Equal(t, 1, node.State().RetryCount)
	})

	t.Run("RetryWithExecutorExitCode", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(registerExitCodeExecutor(t, 75)),
				withRetryPolicy(1, 20*time.Millisecond),
				func(step *ir.Step) { step.RetryPolicy.ExitCodes = []int{75} },
			),
		)

		result := plan.assertRun(t, ir.Failed)
		node := result.nodeByName(t, "1")
		assert.Equal(t, 1, node.State().RetryCount)
		assert.Equal(t, 75, node.State().ExitCode)
	})

	// Test cases for behaviors when neither condition nor exitCode are present
	t.Run("RepeatPolicyBooleanTrueRepeatsWhileStepSucceeds", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Test repeat: true (boolean mode) - should repeat while step succeeds (no condition/exitCode)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(succeedExecutorType),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile // This is what repeat: true becomes
					step.RepeatPolicy.Interval = 20 * time.Millisecond
					step.RepeatPolicy.Limit = 3 // Limit to prevent infinite loop
					// No condition, no exitCode - should repeat while step succeeds
				},
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		// Should have executed exactly 3 times (limit reached, step always succeeds)
		assert.Equal(t, 3, node.State().DoneCount)
	})

	t.Run("RepeatPolicyBooleanTrueWithFailureStopsOnFailure", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Test repeat: true (boolean mode) with step that eventually fails
		counterFile := filepath.Join(os.TempDir(), fmt.Sprintf("repeat_bool_fail_%s", uuid.Must(uuid.NewV7()).String()))
		defer func() { _ = os.Remove(counterFile) }()

		plan := r.newPlan(t,
			newStep("1",
				withScript(counterThresholdExitScript(counterFile, 2, 0, 1)),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile // Boolean true mode
					step.RepeatPolicy.Interval = 20 * time.Millisecond
					// No condition, no exitCode - should stop when step fails
				},
			),
		)

		result := plan.assertRun(t, ir.Failed)
		result.assertNodeStatus(t, "1", ir.NodeFailed)

		node := result.nodeByName(t, "1")
		// Should have executed exactly 3 times (2 successes, then 1 failure stops it)
		assert.Equal(t, 3, node.State().DoneCount)
	})

	t.Run("RepeatPolicyUntilModeWithoutConditionRepeatsOnFailure", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Test explicit until mode without condition/exitCode (repeats until step succeeds)
		counterFile := filepath.Join(os.TempDir(), fmt.Sprintf("repeat_until_none_%s", uuid.Must(uuid.NewV7()).String()))
		defer func() { _ = os.Remove(counterFile) }()

		plan := r.newPlan(t,
			newStep("1",
				withScript(counterThresholdExitScript(counterFile, 2, 1, 0)),
				withContinueOn(ir.ContinueOn{
					ExitCode:    []int{1},
					Failure:     true,
					MarkSuccess: true,
				}),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.Interval = 20 * time.Millisecond
					// No condition, no exitCode - should repeat until step succeeds
				},
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		// Should have executed exactly 3 times (fails twice, then succeeds)
		assert.Equal(t, 3, node.State().DoneCount)
	})

	t.Run("RepeatPolicyUntilWithConditionAndExpectedRepeatsUntilMatches", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Test explicit until mode with condition and expected value
		counterFile := filepath.Join(os.TempDir(), fmt.Sprintf("repeat_until_exp_counter_%s", uuid.Must(uuid.NewV7()).String()))
		stateFile := filepath.Join(os.TempDir(), fmt.Sprintf("repeat_until_exp_state_%s", uuid.Must(uuid.NewV7()).String()))
		defer func() {
			_ = os.Remove(counterFile)
			_ = os.Remove(stateFile)
		}()

		// Write initial value
		err := os.WriteFile(stateFile, []byte("waiting"), 0600)
		require.NoError(t, err)

		plan := r.newPlan(t,
			newStep("1",
				withScript(repeatCounterScript(counterFile, false)),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.Condition = repeatExpectedCondition(stateFile, "ready")
					step.RepeatPolicy.Interval = 20 * time.Millisecond
				},
			),
		)

		go func() {
			if !waitForNodeRepeatScheduled(plan.Plan, "1", repeatConditionMutationTimeout()) {
				return
			}
			_ = os.WriteFile(stateFile, []byte("ready"), 0600)
		}()

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		assert.GreaterOrEqual(t, readRepeatCounterValue(t, counterFile), 2)
	})

	t.Run("RepeatPolicyUntilWithExitCodeRepeatsUntilExitCodeMatches", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Test explicit until mode with exit codes
		counterFile := filepath.Join(os.TempDir(), fmt.Sprintf("repeat_until_exit_%s", uuid.Must(uuid.NewV7()).String()))
		defer func() { _ = os.Remove(counterFile) }()

		plan := r.newPlan(t,
			newStep("1",
				withScript(counterThresholdExitScript(counterFile, 2, 1, 42)),
				withContinueOn(ir.ContinueOn{
					ExitCode:    []int{1},
					Failure:     true,
					MarkSuccess: true,
				}),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.ExitCode = []int{42}
					step.RepeatPolicy.Interval = 20 * time.Millisecond
				},
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		// Should have executed at least 3 times (until exit code 42)
		assert.GreaterOrEqual(t, node.State().DoneCount, 3)
	})

	t.Run("RepeatPolicyLimit", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		plan := r.newPlan(t,
			newStep("1",
				withExecutorType(succeedExecutorType),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.Condition = &ir.Condition{
						Condition: "exit 1", // Will never be true
					}
					step.RepeatPolicy.Limit = 3
					step.RepeatPolicy.Interval = 20 * time.Millisecond
				},
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		// Should have executed exactly 3 times (limit reached)
		assert.Equal(t, 3, node.State().DoneCount)
	})

	// The output that a repeat command check reads reaches the shell as data.
	t.Run("RepeatPolicyCommandConditionReadsOutputAsData", func(t *testing.T) {
		t.Parallel()
		if windowsShellTest() {
			t.Skip("uses POSIX command snippets")
		}
		r := setupRunner(t)

		marker := filepath.Join(t.TempDir(), "ran")
		payload := fmt.Sprintf("$(touch %s)", marker)
		plan := r.newPlan(t,
			newStep("1",
				withScript(fmt.Sprintf("printf '%%s' '%s'", payload)),
				withOutput("RESULT"),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.Condition = &ir.Condition{
						Condition: fmt.Sprintf(`test "$RESULT" = '%s'`, payload),
					}
					step.RepeatPolicy.Limit = 2
				},
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		assert.Equal(t, 1, result.nodeByName(t, "1").State().DoneCount)
		assert.NoFileExists(t, marker)
	})

	t.Run("RepeatPolicyOutputVariablesReloadedBeforeConditionEval", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Test that output variables are reloaded before evaluating repeat condition
		// Use a file-based counter to track iterations properly
		counterFile := filepath.Join(os.TempDir(), fmt.Sprintf("repeat_output_var_%s", uuid.Must(uuid.NewV7()).String()))
		defer func() { _ = os.Remove(counterFile) }()

		plan := r.newPlan(t,
			newStep("1",
				withScript(repeatCounterScript(counterFile, true)),
				withOutput("COUNTER"),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.Condition = &ir.Condition{
						Condition: "$COUNTER",
						Expected:  "3",
					}
					step.RepeatPolicy.Interval = 20 * time.Millisecond
				},
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)

		node := result.nodeByName(t, "1")
		// Should have executed exactly 3 times (until COUNTER equals 3)
		assert.Equal(t, 3, node.State().DoneCount)

		// Verify final output variable value
		output, ok := node.NodeData().State.OutputVariables.Load("COUNTER")
		require.True(t, ok, "output variable not found")
		require.Equal(t, "COUNTER=3", output)
	})
}

func TestRunner_StepIDVariableExpansion(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)

	// Test step ID usage in environment setup
	plan := r.newPlan(t,
		newStep("step1",
			withCommand("echo output1"),
			withOutput("OUT1"),
			func(step *ir.Step) {
				step.ID = "s1"
			},
		),
		newStep("step2",
			withCommand("echo output2"),
			withOutput("OUT2"),
			func(step *ir.Step) {
				step.ID = "s2"
			},
			withDepends("step1"),
		),
		newStep("step3",
			// This should have access to both step1 and step2 outputs via IDs
			withCommand(test.EnvOutputWithSeparator(" ", "OUT1", "OUT2")),
			withOutput("COMBINED"),
			withDepends("step2"),
		),
	)

	result := plan.assertRun(t, ir.Succeeded)

	result.assertNodeStatus(t, "step1", ir.NodeSucceeded)
	result.assertNodeStatus(t, "step2", ir.NodeSucceeded)
	result.assertNodeStatus(t, "step3", ir.NodeSucceeded)

	node := result.nodeByName(t, "step3")
	output, ok := node.NodeData().State.OutputVariables.Load("COMBINED")
	require.True(t, ok)
	assert.Equal(t, "COMBINED=output1 output2", output)
}

func TestRunner_UnexpectedFinalStatus(t *testing.T) {
	t.Parallel()

	// This is a bit tricky to test as it requires the runner to be in an
	// unexpected state at the end. We'll simulate this by creating a custom
	// scenario that might trigger this edge case.
	r := setupRunner(t)

	// Create a plan with a step that might leave the runner in an unexpected state
	plan := r.newPlan(t, successStep("1"))

	// Schedule normally
	result := plan.assertRun(t, ir.Succeeded)
	result.assertNodeStatus(t, "1", ir.NodeSucceeded)

	// The warning log about unexpected final status would be logged internally
	// but we can't easily test for it without mock logging
}

func TestRunner_RetryPolicyDefaults(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)

	// Test retry with unhandled error type (not exec.ExitError)
	plan := r.newPlan(t,
		newStep("1",
			withScript(test.JoinLines(
				test.Stderr("Test error"),
				"exit 1",
			)),
			withRetryPolicy(1, 20*time.Millisecond),
		),
	)

	result := plan.assertRun(t, ir.Failed)
	result.assertNodeStatus(t, "1", ir.NodeFailed)

	node := result.nodeByName(t, "1")
	// Should have retried once
	assert.Equal(t, 1, node.State().RetryCount)
}

func TestRerunChecks(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	for _, mode := range []string{"precondition", "route", "downstream", "joined-output", "new-output"} {
		t.Run(mode, func(t *testing.T) {
			r := setupRunner(t, withTimeout(10*time.Second))
			steps := []ir.Step{
				successStep("A"),
				newStep("B", withDepends("A"), withScript("echo B >> runs; if test -f fixed; then exit 0; fi; exit 1")),
				newStep("C", withScript("while [ ! -f release ]; do sleep 0.05; done")),
				newStep("D", withDepends("B"), withScript("echo D >> runs")),
			}
			wantB, wantD, wantRuns := ir.NodeSkipped, ir.NodeSkipped, "B\n"
			switch mode {
			case "precondition":
				steps[1].Preconditions = []*ir.Condition{{Condition: "no", Expected: "yes"}}
			case "route":
				steps[0].Router = &ir.RouterConfig{Value: "no", Routes: []ir.RouteEntry{{Pattern: "yes", Targets: []string{"B"}}}}
			case "downstream":
				steps[3].Preconditions = []*ir.Condition{{Condition: "no", Expected: "yes"}}
				wantB, wantRuns = ir.NodeSucceeded, "B\nB\n"
			case "joined-output", "new-output":
				steps[1].Script = "echo B >> runs; if test -f fixed; then printf tail; else printf head; fi; exit 1"
				steps[1].ContinueOn.Output = []string{"headtail"}
				wantB, wantD, wantRuns = ir.NodeFailed, ir.NodeAborted, "B\nB\n"
				if mode == "new-output" {
					steps[1].ContinueOn.Output = []string{"re:^tail$"}
					wantD, wantRuns = ir.NodeSucceeded, "B\nB\nD\n"
				}
			}
			p := r.newPlan(t, steps...)
			dag := &ir.DAG{Name: "checks", Steps: steps, WorkingDir: p.workDir}
			p.GetNodeByName("A").SetStatus(ir.NodeSucceeded)
			plan, err := runtime.CreateStepRetryPlanWithOptions(dag, p.Nodes(), "B", runtime.StepRetryPlanOptions{
				BypassPreconditions: true, IncludeDownstream: mode == "downstream",
			})
			require.NoError(t, err)
			ctx := runtime.NewContext(r.Context, dag, r.cfg.DAGRunID, "")
			done := make(chan error, 1)
			go func() { done <- r.runner.Run(ctx, plan, nil) }()
			var id string
			require.Eventually(t, func() bool {
				id = failureOf(plan, "B")
				return id != "" && plan.GetNodeByName("C").Status() == ir.NodeRunning
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "fixed"), nil, 0600))
			require.Empty(t, r.rerun(ctx, plan, "B", id).Reason)
			require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))
			runErr := <-done
			b := plan.GetNodeByName("B")
			require.Equal(t, wantB, b.Status())
			require.Equal(t, wantD, plan.GetNodeByName("D").Status())
			if wantB == ir.NodeFailed {
				require.Error(t, runErr)
				log, err := os.ReadFile(b.State().Stdout)
				require.NoError(t, err)
				require.Equal(t, "headtail", string(log))
			} else {
				require.NoError(t, runErr)
			}
			got, err := os.ReadFile(filepath.Join(p.workDir, "runs"))
			require.NoError(t, err)
			require.Equal(t, wantRuns, string(got))
		})
	}
}

func TestRerunPushBack(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	for _, mode := range []string{"reopen", "fail", "stop", "stop-running"} {
		t.Run(mode, func(t *testing.T) {
			r := setupRunner(t, withTimeout(10*time.Second), func(cfg *runtime.Config) {
				cfg.MaxActiveSteps = 1
			})
			dir := t.TempDir()
			steps := []ir.Step{
				newStep("B", withScript(`echo "$DAG_PUSHBACK_ITERATION:$feedback:$DAG_PUSHBACK_PREVIOUS_STDOUT_FILE"
test -f fixed || exit 17
touch retried
while [ -f hold ]; do sleep 0.05; done`)),
				newStep("C", withScript("while [ ! -f release ]; do sleep 0.05; done")),
				newStep("review", withDepends("B"), withHumanTask(&ir.HumanTaskConfig{Prompt: "Review ${feedback}"})),
			}
			dag := &ir.DAG{Name: "pushback", Steps: steps, WorkingDir: dir}
			status := &ir.DAGRunStatus{Status: ir.Waiting, Nodes: []*ir.Node{
				{Step: steps[0], Status: ir.NodeSucceeded, StartedAt: "2026-09-23T09:00:00Z", Stdout: "previous.out"},
				{Step: steps[1], Status: ir.NodeNotStarted},
				{Step: steps[2], Status: ir.NodeWaiting},
			}}
			feedback := dagrun.PushBack{
				TargetName: "B", DeclaredInputs: []string{"feedback"}, Inputs: map[string]string{"feedback": "tests"}, By: "alice",
			}
			_, err := dagrun.ApplyPushBack(status, status.Nodes[2], feedback)
			require.NoError(t, err)
			nodes, err := transform.RetryNodes(dag, status.Nodes)
			require.NoError(t, err)
			ctx := runtime.NewContext(r.Context, dag, r.cfg.DAGRunID, "")
			plan, err := runtime.CreateRetryPlanWithOptions(ctx, dag, runtime.RetryPlanOptions{Resume: true}, nodes...)
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() { done <- r.runner.Run(ctx, plan, nil) }()
			var failure string
			require.Eventually(t, func() bool {
				failure = failureOf(plan, "B")
				return failure != "" && plan.GetNodeByName("C").Status() == ir.NodeRunning
			}, 5*time.Second, 10*time.Millisecond)
			require.Equal(t, ir.NodeAborted, plan.GetNodeByName("review").Status())
			log := plan.GetNodeByName("B").GetStdout()
			require.Empty(t, r.rerun(ctx, plan, "B", failure).Reason)
			hold := filepath.Join(dir, "hold")
			switch mode {
			case "stop":
				r.runner.RequestStop(plan)
			case "reopen", "stop-running":
				require.NoError(t, os.WriteFile(filepath.Join(dir, "fixed"), nil, 0600))
				if mode == "stop-running" {
					require.NoError(t, os.WriteFile(hold, nil, 0600))
				}
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, "release"), nil, 0600))
			if mode == "stop-running" {
				require.Eventually(t, func() bool {
					_, err := os.Stat(filepath.Join(dir, "retried"))
					return err == nil
				}, 5*time.Second, 10*time.Millisecond)
				r.runner.RequestStop(plan)
				require.NoError(t, os.Remove(hold))
			}
			err = <-done
			saved := &ir.DAGRunStatus{Status: r.runner.Status(ctx, plan)}
			transform.WithNodes(plan.NodeData())(saved)
			b, review := saved.Nodes[0], saved.Nodes[2]
			want := "1:tests:previous.out\n"
			if mode != "stop" {
				want += want
			}
			output, readErr := os.ReadFile(log)
			require.NoError(t, readErr)
			require.Equal(t, want, string(output))
			require.Equal(t, log, b.Stdout)
			require.Equal(t, "previous.out", b.PushBackPreviousStdout)
			for _, node := range []*ir.Node{b, review} {
				require.Equal(t, 1, node.ApprovalIteration)
				require.Equal(t, feedback.Inputs, node.PushBackInputs)
				require.Equal(t, status.Nodes[2].PushBackHistory, node.PushBackHistory)
			}
			switch mode {
			case "reopen":
				require.NoError(t, err)
				require.Equal(t, ir.Waiting, saved.Status)
				require.Equal(t, ir.NodeWaiting, review.Status)
				require.Equal(t, "Review tests", review.Step.HumanTask.Prompt)
				feedback.By = "bob"
				iteration, err := dagrun.ApplyPushBack(saved, review, feedback)
				require.NoError(t, err)
				require.Equal(t, 2, iteration)
				require.Len(t, review.PushBackHistory, 2)
				require.Equal(t, "alice", review.PushBackHistory[0].By)
				require.Equal(t, "bob", review.PushBackHistory[1].By)
			case "stop-running":
				require.Equal(t, ir.Aborted, saved.Status)
				require.Equal(t, ir.NodeAborted, b.Status)
				require.Equal(t, ir.NodeNotStarted, review.Status)
			default:
				require.Error(t, err)
				require.Equal(t, ir.NodeFailed, b.Status)
				require.Equal(t, ir.NodeAborted, review.Status)
			}
		})
	}
}

func TestRerunLastFailure(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	for _, mode := range []string{"untouched", "recover-B"} {
		t.Run(mode, func(t *testing.T) {
			r := setupRunner(t, withMaxActiveRuns(1), withTimeout(10*time.Second))
			steps := []ir.Step{
				newStep("A", withScript("exit 17")),
				newStep("B", withScript("test -f fixed || exit 23")),
			}
			if mode == "recover-B" {
				steps = append(steps, newStep("C", withScript("while [ ! -f release ]; do sleep 0.05; done")))
			}
			p := r.newPlan(t, steps...)
			ctx := runtime.NewContext(r.Context, &ir.DAG{Name: "last", Steps: steps, WorkingDir: p.workDir}, r.cfg.DAGRunID, "")
			if mode == "untouched" {
				require.ErrorContains(t, r.runner.Run(ctx, p.Plan, nil), "exit status 23")
				return
			}
			done := make(chan error, 1)
			go func() { done <- r.runner.Run(ctx, p.Plan, nil) }()
			var id string
			require.Eventually(t, func() bool {
				id = failureOf(p.Plan, "B")
				return id != "" && p.GetNodeByName("C").Status() == ir.NodeRunning
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "fixed"), nil, 0600))
			require.Empty(t, r.rerun(ctx, p.Plan, "B", id).Reason)
			require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))
			require.ErrorContains(t, <-done, "exit status 17")
			require.Equal(t, ir.NodeSucceeded, p.GetNodeByName("B").Status())
		})
	}
}

func TestRerunJoin(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	for _, tc := range []struct {
		parents []string
		before  ir.NodeStatus
	}{
		{[]string{"C", "B"}, ir.NodeNotStarted},
		{[]string{"B", "C"}, ir.NodeAborted},
	} {
		t.Run(strings.Join(tc.parents, ","), func(t *testing.T) {
			r := setupRunner(t, withTimeout(10*time.Second))
			gate := &ir.Condition{Condition: "no", Expected: "yes"}
			steps := []ir.Step{
				successStep("A"),
				newStep("B", withDepends("A"), withScript("echo B >> runs; test -f fixed")),
				newStep("C", withDepends("A"), withScript("while [ ! -f release ]; do sleep 0.05; done")),
				newStep("D", withDepends(tc.parents...), withPrecondition(gate), withScript("echo D >> runs")),
				newStep("E", withDepends("C"), withPrecondition(gate), withScript("echo E >> runs")),
			}
			p := r.newPlan(t, steps...)
			dag := &ir.DAG{Name: "join", Steps: steps, WorkingDir: p.workDir}
			plan, err := runtime.CreateStepRetryPlanWithOptions(dag, p.Nodes(), "A", runtime.StepRetryPlanOptions{
				IncludeDownstream: true, BypassPreconditions: true,
			})
			require.NoError(t, err)
			ctx := runtime.NewContext(r.Context, dag, r.cfg.DAGRunID, "")
			done := make(chan error, 1)
			go func() { done <- r.runner.Run(ctx, plan, nil) }()
			join := plan.GetNodeByName("D")
			var id string
			// B shows its failure shortly before the steps that it blocks do.
			require.Eventually(t, func() bool {
				id = failureOf(plan, "B")
				return id != "" && plan.GetNodeByName("C").Status() == ir.NodeRunning && join.Status() == tc.before
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "fixed"), nil, 0600))
			require.Empty(t, r.rerun(ctx, plan, "B", id).Reason)
			require.Eventually(t, func() bool {
				return plan.GetNodeByName("B").Status() == ir.NodeSucceeded
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))
			require.NoError(t, <-done)
			require.Equal(t, ir.NodeSkipped, join.Status())
			// The sibling branch keeps the waiver granted by the retry of A.
			require.Equal(t, ir.NodeSucceeded, plan.GetNodeByName("E").Status())
			runs, err := os.ReadFile(filepath.Join(p.workDir, "runs"))
			require.NoError(t, err)
			require.Equal(t, "B\nB\nE\n", string(runs))
		})
	}
}

func TestRerunBudget(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	r := setupRunner(t, withTimeout(10*time.Second))
	steps := []ir.Step{
		newStep("B", withScript("echo B >> runs; exit 1"), withRetryPolicy(1, time.Millisecond)),
		newStep("C", withScript("while [ ! -f release ]; do sleep 0.05; done")),
	}
	p := r.newPlan(t, steps...)
	ctx := runtime.NewContext(r.Context, &ir.DAG{Name: "budget", Steps: steps, WorkingDir: p.workDir}, r.cfg.DAGRunID, "")
	done := make(chan error, 1)
	go func() { done <- r.runner.Run(ctx, p.Plan, nil) }()
	var id string
	for range 2 {
		require.Eventually(t, func() bool {
			failure := failureOf(p.Plan, "B")
			return failure != "" && failure != id
		}, 4*time.Second, 10*time.Millisecond)
		if id == "" {
			id = failureOf(p.Plan, "B")
			require.Empty(t, r.rerun(ctx, p.Plan, "B", id).Reason)
		}
	}
	require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))
	require.Error(t, <-done)
	content, err := os.ReadFile(filepath.Join(p.workDir, "runs"))
	require.NoError(t, err)
	require.Equal(t, "B\nB\nB\n", string(content))
	require.Equal(t, 1, p.GetNodeByName("B").GetRetryCount())
}

// The status of a step that the run reaches and does not start is saved then, and
// not only when another step changes: that can take as long as a branch runs.
func TestReachedStepIsSaved(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	t.Parallel()
	for name, tc := range map[string]struct {
		exit   int
		deploy runtime.NodeState
		shown  ir.NodeStatus
		end    ir.Status
	}{
		"Hold":    {deploy: runtime.NodeState{Hold: &ir.StepHold{By: "alice"}}, shown: ir.NodeOnHold, end: ir.Waiting},
		"Blocked": {exit: 1, shown: ir.NodeAborted, end: ir.Failed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := setupRunner(t, withTimeout(10*time.Second))
			steps := []ir.Step{
				newStep("build", withScript(fmt.Sprintf("while [ ! -f started ]; do sleep 0.05; done; exit %d", tc.exit))),
				newStep("deploy", withDepends("build"), withScript("exit 1")),
				newStep("lint", withScript("touch started; while [ ! -f release ]; do sleep 0.05; done")),
			}
			dag := &ir.DAG{Name: "reached", Steps: steps, WorkingDir: t.TempDir()}
			plan, err := runtime.CreateRetryPlan(r.Context, dag,
				runtime.NewNode(steps[0], runtime.NodeState{}),
				runtime.NewNode(steps[1], tc.deploy),
				runtime.NewNode(steps[2], runtime.NodeState{}),
			)
			require.NoError(t, err)

			updates := make(chan runtime.ProgressUpdate)
			saved := make(chan bool, 1)
			go func() {
				reached := false
				for u := range updates {
					if !reached && plan.GetNodeByName("deploy").Status() == tc.shown && plan.GetNodeByName("lint").Status() == ir.NodeRunning {
						reached = true
						_ = os.WriteFile(filepath.Join(dag.WorkingDir, "release"), nil, 0600)
					}
					u.Ack(nil)
				}
				saved <- reached
			}()
			ctx := runtime.NewContext(r.Context, dag, r.cfg.DAGRunID, "")
			_ = r.runner.Run(ctx, plan, updates)
			close(updates)
			require.True(t, <-saved)
			require.Equal(t, tc.end, r.runner.Status(ctx, plan))
		})
	}
}

// An accepted rerun that cannot start gives the step its failure back, as if
// nobody had asked. One whose answer was not saved starts once it is.
func TestRerunNotStarted(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	for _, mode := range []string{"durable-stop", "queued-stop", "timeout", "save-fails"} {
		t.Run(mode, func(t *testing.T) {
			th := test.Setup(t)
			attempt := createLiveRootAttempt(t, th, th.DAG(t, "steps:\n  - run: echo hold\n").DAG, "dispatch")
			var stop func()
			// atDispatch tells whether the accepted retry of B waits to start.
			var atDispatch func() bool
			saveFailed := false
			r := setupRunner(t, withTimeout(10*time.Second), func(cfg *runtime.Config) {
				cfg.MaxActiveSteps = 1
				switch mode {
				case "save-fails":
					cfg.MaxActiveSteps = 2
					cfg.SaveStatus = func(context.Context) error {
						if saveFailed {
							return nil
						}
						saveFailed = true
						return errors.New("disk full")
					}
				case "timeout":
					cfg.Timeout = time.Second
				}
				cfg.CheckAttemptStop = func(context.Context) (bool, error) {
					if !atDispatch() {
						return false, nil
					}
					if mode == "durable-stop" {
						stop()
					}
					return mode == "durable-stop", nil
				}
			})
			steps := []ir.Step{
				newStep("B", withScript("echo B >> count; test -f fixed || exit 17")),
				newStep("C", withScript("while [ ! -f release ]; do sleep 0.05; done")),
				newStep("D", withDepends("B"), withScript("echo D >> count")),
			}
			p := r.newPlan(t, steps...)
			ctx := runtime.NewContext(r.Context, &ir.DAG{Name: "dispatch", Steps: steps, WorkingDir: p.workDir}, r.cfg.DAGRunID, "")
			stop = func() { r.runner.RequestStop(p.Plan) }
			atDispatch = func() bool { return p.GetNodeByName("B").Status() == ir.NodeNotStarted }
			updates := make(chan runtime.ProgressUpdate)
			var failures, aborted []runtime.NodeState
			var restored int
			reported := make(chan struct{})
			go func() {
				defer close(reported)
				for u := range updates {
					if u.Node.Name() == "B" {
						if u.Node.Status() == ir.NodeFailed {
							failures = append(failures, u.Node.State())
							if u.Restored {
								restored++
							}
						}
						if u.Node.Status() == ir.NodeAborted {
							aborted = append(aborted, u.Node.State())
						}
					}
					u.Ack(nil)
				}
			}()
			done := make(chan error, 1)
			go func() {
				done <- r.runner.Run(ctx, p.Plan, updates)
				close(updates)
			}()
			var id string
			require.Eventually(t, func() bool {
				id = failureOf(p.Plan, "B")
				return id != "" && p.GetNodeByName("C").Status() == ir.NodeRunning
			}, 5*time.Second, 10*time.Millisecond)
			original := p.GetNodeByName("B").State()
			child := p.GetNodeByName("D")
			child.SetBypassPreconditions(true)
			blocked := child.State()
			if mode == "save-fails" {
				require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "fixed"), nil, 0600))
			}
			require.Empty(t, r.rerun(ctx, p.Plan, "B", id).Reason)
			if mode == "queued-stop" {
				// C owns the only slot. Persist the same snapshot as a
				// sibling progress update, then repair it without cleanup.
				saved, err := attempt.ReadStatus(ctx)
				require.NoError(t, err)
				saved.Status = r.runner.Status(ctx, p.Plan)
				transform.WithNodes(p.NodeData())(saved)
				require.NoError(t, attempt.Open(ctx))
				require.NoError(t, attempt.Write(ctx, *saved))
				require.NoError(t, attempt.Close(ctx))
				repaired, changed, err := runtime.RepairStaleLocalRun(ctx, attempt, nil)
				require.NoError(t, err)
				require.True(t, changed)
				require.Equal(t, ir.Failed, repaired.Status)
				require.Equal(t, staleLocalRunErrorText(), repaired.Nodes[1].Error)
				require.Equal(t, original.Error.Error(), repaired.Nodes[0].Error)
				require.Equal(t, stringutil.FormatTime(original.FinishedAt), repaired.Nodes[0].FinishedAt)
				require.Equal(t, ir.NodeFailed, saved.Nodes[0].Status)
				require.True(t, saved.Nodes[0].RetryQueued)
				require.Equal(t, original.Stdout, repaired.Nodes[0].Stdout)
				stop()
			}
			if mode != "timeout" {
				require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))
			}
			err := <-done
			<-reported
			count, readErr := os.ReadFile(filepath.Join(p.workDir, "count"))
			require.NoError(t, readErr)
			if mode == "save-fails" {
				require.True(t, saveFailed)
				require.NoError(t, err)
				require.Equal(t, "B\nB\nD\n", string(count))
				require.Equal(t, ir.Succeeded, r.runner.Status(ctx, p.Plan))
				require.Zero(t, r.runner.GetMetrics()["failedNodes"])
				require.Len(t, failures, 1)
				return
			}
			require.Equal(t, "B\n", string(count))
			want := ir.Failed
			if mode == "durable-stop" || mode == "queued-stop" {
				want = ir.Aborted
			}
			require.Empty(t, aborted)
			wantErr := original.Error
			if mode == "timeout" {
				wantErr = context.DeadlineExceeded
			}
			require.ErrorIs(t, err, wantErr)
			require.Equal(t, 1, restored)
			require.Equal(t, original, p.GetNodeByName("B").State())
			require.Equal(t, want, r.runner.Status(ctx, p.Plan))
			require.Equal(t, 1, r.runner.GetMetrics()["failedNodes"])
			if mode == "queued-stop" || mode == "timeout" {
				// Only the sibling occupying the slot was interrupted.
				require.Equal(t, ir.NodeAborted, p.GetNodeByName("C").Status())
				require.Equal(t, 1, r.runner.GetMetrics()["canceledNodes"])
			} else {
				require.Zero(t, r.runner.GetMetrics()["canceledNodes"])
			}
			require.Equal(t, blocked, child.State())
			require.True(t, child.BypassPreconditions())
			require.Len(t, failures, 2)
			require.NotZero(t, failures[1].FinishedAt)
			require.Equal(t, failures[1].FinishedAt, p.GetNodeByName("B").State().FinishedAt)
		})
	}
}

// The dispatch of an accepted retry is refused because the store holds a stop
// that the run has not seen yet. The failure stands, so it blocks a step whose
// other dependency ends later.
func TestRerunDropped(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	var retryQueued func() bool
	r := setupRunner(t, withTimeout(10*time.Second), func(cfg *runtime.Config) {
		cfg.MaxActiveSteps = 2
		cfg.CheckAttemptStop = func(context.Context) (bool, error) { return retryQueued(), nil }
	})
	steps := []ir.Step{
		newStep("A", withScript("exit 1")),
		newStep("B", withScript("while [ ! -f end_b ]; do sleep 0.05; done")),
		newStep("C", withScript("while [ ! -f end_c ]; do sleep 0.05; done")),
		newStep("D", withDepends("B", "A"), withScript("true")),
	}
	p := r.newPlan(t, steps...)
	failed := p.GetNodeByName("A")
	retryQueued = func() bool { return failed.Status() == ir.NodeNotStarted }
	ctx := runtime.NewContext(r.Context, &ir.DAG{Name: "refused", Steps: steps, WorkingDir: p.workDir}, r.cfg.DAGRunID, "")
	done := make(chan error, 1)
	go func() { done <- r.runner.Run(ctx, p.Plan, nil) }()
	var id string
	require.Eventually(t, func() bool {
		id = failureOf(p.Plan, "A")
		return id != "" && p.GetNodeByName("C").Status() == ir.NodeRunning
	}, 5*time.Second, 10*time.Millisecond)
	require.Empty(t, r.rerun(ctx, p.Plan, "A", id).Reason)
	require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "end_c"), nil, 0600))
	require.Eventually(t, func() bool { return failed.Status() == ir.NodeFailed }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "end_b"), nil, 0600))
	require.NotErrorIs(t, <-done, runtime.ErrDeadlockDetected)
	require.Equal(t, ir.NodeAborted, p.GetNodeByName("D").Status())
	require.ErrorIs(t, p.GetNodeByName("D").Error(), runtime.ErrUpstreamFailed)
}

// The preconditions of a call are checked once for a retry in its child run,
// however often the run looks at the command. A slow check changes nothing and
// holds up neither other commands nor a stop.
func TestRerunSlowCallCheck(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	r := setupRunner(t, withTimeout(10*time.Second), func(cfg *runtime.Config) {
		cfg.ChildRefusal = func(context.Context, dagrun.Command) (reason, blocker string, err error) { return "", "", nil }
	})
	call := newStep("call", withPrecondition(&ir.Condition{Condition: "test ! -f closed || { echo check >> checks; sleep 60; }"}))
	call.SubDAG = &ir.SubDAG{Name: "missing"}
	steps := []ir.Step{call, failStep("other"), newStep("hold", withScript("sleep 60"))}
	p := r.newPlan(t, steps...)
	ctx := runtime.NewContext(r.Context, &ir.DAG{Name: "slow", Steps: steps, WorkingDir: p.workDir}, r.cfg.DAGRunID, "")
	done := make(chan error, 1)
	go func() { done <- r.runner.Run(ctx, p.Plan, nil) }()
	require.Eventually(t, func() bool {
		return !p.GetNodeByName("call").State().FinishedAt.IsZero() && failureOf(p.Plan, "other") != "" &&
			p.GetNodeByName("hold").Status() == ir.NodeRunning
	}, 5*time.Second, 10*time.Millisecond)
	failed := p.GetNodeByName("call").NodeData()
	require.Equal(t, ir.NodeFailed, failed.State.Status)
	require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "closed"), nil, 0600))

	cmd, err := dagrun.NewRerunCommand(dagrun.Target{
		Path: []dagrun.RetryHop{{Step: "call", RunID: "child"}}, Step: "work", Failure: "child.1",
	}, dagrun.RerunOptions{}, "", time.Now())
	require.NoError(t, err)
	look := func() error {
		ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		return r.runner.AnswerCommand(ctx, p.Plan, cmd)
	}
	require.Error(t, look())
	// The shell creates the file before it writes to it, and the stop below may come in between.
	require.Eventually(t, func() bool {
		checks, err := os.ReadFile(filepath.Join(p.workDir, "checks"))
		return err == nil && len(checks) > 0
	}, 5*time.Second, 10*time.Millisecond)
	require.Error(t, look())
	require.Empty(t, r.rerun(ctx, p.Plan, "other", failureOf(p.Plan, "other")).Reason)
	require.Equal(t, failed, p.GetNodeByName("call").NodeData())

	r.runner.Signal(ctx, p.Plan, syscall.SIGTERM, nil, false)
	<-done
	require.Equal(t, ir.Aborted, r.runner.Status(ctx, p.Plan))
	checks, err := os.ReadFile(filepath.Join(p.workDir, "checks"))
	require.NoError(t, err)
	require.Equal(t, "check\n", string(checks))
}

// A run finds the browser and the desktop session that a command goes to on its own
// host, in the scope of the run that holds the step. It passes on an answer to a session
// that is there, and every restart.
func TestAgentSessionCheck(t *testing.T) {
	const passedOn = dagrun.RefusedConsumed
	childRefusal := func(context.Context, dagrun.Command) (reason, blocker string, err error) { return passedOn, "", nil }
	r := setupRunner(t, withTimeout(10*time.Second), func(cfg *runtime.Config) {
		cfg.WorkerID, cfg.ChildRefusal = "worker-1", childRefusal
	})
	call := newStep("call", withScript("sleep 60"))
	call.SubDAG = &ir.SubDAG{Name: "missing"}
	steps := []ir.Step{call, newStep("hold", withScript("sleep 60"))}
	p := r.newPlan(t, steps...)
	ctx := runtime.NewContext(r.Context, &ir.DAG{Name: "sessions", Steps: steps, WorkingDir: p.workDir}, r.cfg.DAGRunID, "",
		runtime.WithNamespace("OPS"), runtime.WithLibrary(true))
	done := make(chan error, 1)
	go func() { done <- r.runner.Run(ctx, p.Plan, nil) }()
	defer func() {
		r.runner.Signal(ctx, p.Plan, syscall.SIGTERM, nil, false)
		<-done
	}()
	require.Eventually(t, func() bool { return p.GetNodeByName("hold").Status() == ir.NodeRunning }, 5*time.Second, 10*time.Millisecond)
	sessions := computerhost.NewStore(filepath.Join(r.Config.Paths.DataDir, computerhost.DataDirName))
	save := func(dag, id string) {
		t.Helper()
		require.NoError(t, sessions.Save(computerhost.Record{
			Namespace: "ops", Library: true, DAGName: dag, DAGRunID: id,
			StepName: "post", Deadline: time.Now().Add(time.Hour),
		}))
	}
	save("orders", "child")
	save("other", r.cfg.DAGRunID)

	devtools := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"webSocketDebuggerUrl":"ws://127.0.0.1/devtools/browser/x"}`)
	}))
	t.Cleanup(devtools.Close)
	browsers := browserhost.NewStore(filepath.Join(r.Config.Paths.DataDir, browserhost.DataDirName))
	deadline := time.Now().UTC().Add(time.Hour)
	// Older workers and coordinators may both have been upgraded since the pause.
	for _, tc := range []struct {
		id, namespace, rootID string
	}{
		{"owned", "ops", r.cfg.DAGRunID},
		{"foreign", "ops", "another-root"},
		{"billing", "billing", r.cfg.DAGRunID},
		{"legacy", "", ""},
	} {
		child := host.Run{Namespace: tc.namespace, Library: true, DAGName: "orders", DAGRunID: tc.id}
		browser := browserhost.Record{
			ID: browserhost.StepKey(child, "", "post").ID, DAGName: child.DAGName, DAGRunID: child.DAGRunID, StepName: "post",
			Namespace: child.Namespace, Library: child.Library, RootDAGName: "sessions", RootDAGRunID: tc.rootID,
			State: browserhost.StateDetached, Deadline: deadline, CDPURL: devtools.URL,
		}
		pause := computerhost.Record{
			Run: child, StepName: "post", Deadline: deadline, RootDAGName: "sessions", RootDAGRunID: tc.rootID,
		}
		if tc.id == "legacy" {
			browser.ID, browser.Library, browser.RootDAGName = host.RecordID(tc.id, "", "post"), false, ""
			pause.Library, pause.RootDAGName = false, ""
			path := filepath.Join(r.Config.Paths.DataDir, computerhost.DataDirName, "sessions", host.RecordID(tc.id, "post")+".json")
			require.NoError(t, fileutil.WriteJSONAtomic(path, pause, 0o600))
		} else {
			require.NoError(t, sessions.Save(pause))
		}
		require.NoError(t, browsers.Save(browser))
	}

	// The command names the child through its path. Its DAG name comes
	// from the status of the leaf, even for a nested call.
	nested := []dagrun.RetryHop{{Step: "call", RunID: "middle"}, {Step: "next", RunID: "child"}}
	for _, tc := range []struct {
		dag, id, provider string
		path              []dagrun.RetryHop
		want              string
	}{
		{"orders", "child", computerhost.AgentProvider, nested, passedOn},
		{"returns", "child", computerhost.AgentProvider, nested, dagrun.RefusedAgentSession},
		{"sessions", r.cfg.DAGRunID, computerhost.AgentProvider, nil, dagrun.RefusedAgentSession},
		{"orders", "legacy", browserhost.AgentProvider, []dagrun.RetryHop{{Step: "call", RunID: "legacy"}}, passedOn},
	} {
		t.Run(tc.provider+"/"+tc.dag, func(t *testing.T) {
			status := &ir.DAGRunStatus{Name: tc.dag, DAGRunID: tc.id, Status: ir.Waiting}
			status.Nodes = []*ir.Node{{Step: ir.Step{Name: "post"}, Status: ir.NodeWaiting, AgentSession: &ir.AgentSession{
				Provider: tc.provider, OwnerWorkerID: "worker-1", State: ir.AgentSessionWaiting,
				Interactions: []ir.AgentInteraction{{
					ID: "ask", Status: ir.AgentInteractionPending, Kind: ir.AgentInteractionQuestion, ExpiresAt: deadline.Format(time.RFC3339Nano),
					Questions: []ir.AgentQuestion{{Custom: true}},
				}},
			}}}
			_, err := r.DAGRunRepository.DecideStep(ctx, "post", func(target dagrun.Target) (dagrun.Command, error) {
				return dagrun.NewAnswerCommand(target, dagrun.AgentAnswer{InteractionID: "ask", Answers: [][]string{{"yes"}}}, "alice", time.Now())
			}, persis.StepChange{
				Find: func(context.Context) (persis.StepRun, error) {
					return persis.StepRun{RetryPathRun: persis.RetryPathRun{Status: status}, Path: tc.path}, nil
				},
				Parked: func(_ *ir.DAGRunStatus, cmd dagrun.Command) (bool, error) {
					require.NoError(t, r.runner.AnswerCommand(ctx, p.Plan, cmd))
					answers := r.runner.Answers()
					assert.Equal(t, tc.want, answers[len(answers)-1].Reason)
					return true, nil
				},
			})
			require.NoError(t, err)
		})
	}

	// The old coordinator sent neither the leaf DAG name nor any interactions.
	for _, provider := range []string{browserhost.AgentProvider, computerhost.AgentProvider} {
		for _, tc := range []struct{ id, dag, want string }{
			{"owned", "orders", passedOn},
			{"owned", "returns", dagrun.RefusedAgentSession},
			{"owned", "", passedOn},
			{"legacy", "", passedOn},
			{"foreign", "", dagrun.RefusedAgentSession},
			{"billing", "", dagrun.RefusedAgentSession},
		} {
			t.Run(provider+"/"+tc.id+"/"+tc.dag, func(t *testing.T) {
				target := dagrun.Target{
					Path: []dagrun.RetryHop{{Step: "call", RunID: "middle"}, {Step: "next", RunID: tc.id}},
					Step: "post", SessionDAGName: tc.dag, Session: &ir.AgentSession{Provider: provider, OwnerWorkerID: "worker-1"},
				}
				cmd, err := dagrun.NewAnswerCommand(target, dagrun.AgentAnswer{InteractionID: "ask"}, "alice", time.Now())
				require.NoError(t, err)
				require.NoError(t, r.runner.AnswerCommand(ctx, p.Plan, cmd))
				answers := r.runner.Answers()
				assert.Equal(t, tc.want, answers[len(answers)-1].Reason)
			})
		}
	}

	for name, tc := range map[string]struct {
		provider, worker, runID string
		restart                 bool
		want                    string
	}{
		"Waits":            {provider: computerhost.AgentProvider, worker: "worker-1", runID: "child", want: passedOn},
		"OfAnotherRun":     {provider: computerhost.AgentProvider, worker: "worker-1", runID: "sibling", want: dagrun.RefusedAgentSession},
		"BrowserGone":      {provider: browserhost.AgentProvider, worker: "worker-1", runID: "child", want: dagrun.RefusedAgentSession},
		"RestartOfGone":    {provider: browserhost.AgentProvider, worker: "worker-1", runID: "child", restart: true, want: passedOn},
		"OnOtherHost":      {provider: computerhost.AgentProvider, worker: "worker-2", runID: "child", want: dagrun.RefusedAgentWorker},
		"RestartElsewhere": {provider: opencodehost.AgentProvider, worker: "worker-2", runID: "child", restart: true, want: passedOn},
	} {
		t.Run(name, func(t *testing.T) {
			target := dagrun.Target{
				Path: []dagrun.RetryHop{{Step: "call", RunID: tc.runID}}, Step: "post", SessionDAGName: "orders",
				Session: &ir.AgentSession{Provider: tc.provider, OwnerWorkerID: tc.worker},
			}
			cmd, err := dagrun.NewAnswerCommand(target, dagrun.AgentAnswer{}, "alice", time.Now())
			if tc.restart {
				cmd, err = dagrun.NewDecisionCommand(target, dagrun.Decision{Outcome: dagrun.OutcomeSessionRestarted}, "alice", time.Now())
			}
			require.NoError(t, err)
			require.NoError(t, r.runner.AnswerCommand(ctx, p.Plan, cmd))
			answers := r.runner.Answers()
			require.Equal(t, tc.want, answers[len(answers)-1].Reason)
		})
	}
}

func TestRerunStep(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	for _, tc := range []string{"recover", "independent failure", "consumed", "stop", "finish", "fail again", "blocked join", "race finish", "race stop"} {
		t.Run(tc, func(t *testing.T) {
			r := setupRunner(t, withTimeout(10*time.Second))
			steps := []ir.Step{
				newStep("A", withScript("echo A >> runs")),
				newStep("B", withDepends("A"), withOutput("RESULT"), withScript("echo B >> runs; if test -f fixed; then echo new; else echo old; exit 1; fi")),
				newStep("C", withScript("while [ ! -f release ]; do sleep 0.05; done")),
				newStep("D", withDepends("B", "A"), withScript(`echo D "$RESULT" >> runs`)),
				newStep("F", withDepends("D"), withScript("echo F >> runs")),
			}
			if tc == "independent failure" || tc == "blocked join" {
				steps = append(steps, failStep("E"))
			}
			if tc == "blocked join" {
				steps[3].Depends = []string{"E", "B"}
			}
			if tc == "consumed" {
				steps[1].ContinueOn.Failure = true
			}
			p := r.newPlan(t, steps...)
			dag := &ir.DAG{Name: "retry", Steps: steps, WorkingDir: p.workDir}
			ctx := runtime.NewContext(r.Context, dag, r.cfg.DAGRunID, "")
			done := make(chan error, 1)
			go func() { done <- r.runner.Run(ctx, p.Plan, nil) }()
			status := func(name string) ir.NodeStatus { return p.GetNodeByName(name).State().Status }
			require.Eventually(t, func() bool {
				return status("B") == ir.NodeFailed && status("C") == ir.NodeRunning &&
					(status("D") == ir.NodeAborted || status("D") == ir.NodeSucceeded) &&
					(tc != "independent failure" || status("E") == ir.NodeFailed)
			}, 5*time.Second, 10*time.Millisecond)
			start := p.GetNodeByName("C").State().StartedAt
			token := func() string { return failureOf(p.Plan, "B") }
			id := token()
			answer := func() ir.CommandAnswer { return r.rerun(ctx, p.Plan, "B", id) }
			retry := func() bool { return answer().Verdict == ir.CommandApplied }
			if tc == "consumed" {
				refused := answer()
				require.Equal(t, dagrun.RefusedConsumed, refused.Reason)
				require.Equal(t, "D", refused.Blocker)
			}
			if tc == "stop" {
				r.runner.Signal(ctx, p.Plan, syscall.SIGTERM, nil, false)
			}
			if tc == "finish" {
				require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))
				require.Error(t, <-done)
				require.False(t, retry())
				require.Equal(t, ir.Failed, r.runner.Status(ctx, p.Plan))
				return
			}
			if tc == "fail again" {
				require.True(t, retry())
				require.Eventually(t, func() bool { return token() != "" && token() != id }, time.Second, 10*time.Millisecond)
				require.False(t, retry())
				id = token()
			}
			require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "fixed"), nil, 0600))
			if tc == "race finish" || tc == "race stop" {
				result := make(chan bool, 1)
				go func() { result <- retry() }()
				if tc == "race stop" {
					r.runner.Signal(ctx, p.Plan, syscall.SIGTERM, nil, false)
				} else {
					require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))
				}
				accepted, err := <-result, <-done
				require.False(t, retry())
				if tc == "race stop" {
					require.Equal(t, ir.Aborted, r.runner.Status(ctx, p.Plan))
				} else if accepted {
					require.NoError(t, err)
					require.Equal(t, ir.NodeSucceeded, status("F"))
				} else {
					require.Error(t, err)
					require.Equal(t, ir.NodeAborted, status("F"))
				}
				return
			}
			recoverable := tc != "stop" && tc != "consumed"
			accepted := make(chan bool, 2)
			for range 2 {
				go func() { accepted <- retry() }()
			}
			require.ElementsMatch(t, []bool{recoverable, false}, []bool{<-accepted, <-accepted})
			if recoverable && tc != "blocked join" {
				require.Eventually(t, func() bool { return status("F") == ir.NodeSucceeded }, 3*time.Second, 10*time.Millisecond)
				require.Equal(t, start, p.GetNodeByName("C").State().StartedAt)
				require.Equal(t, ir.NodeRunning, status("C"))
				content, err := os.ReadFile(filepath.Join(p.workDir, "runs"))
				require.NoError(t, err)
				want := "A\nB\nB\nD new\nF\n"
				if tc == "fail again" {
					want = "A\nB\nB\nB\nD new\nF\n"
				}
				require.Equal(t, want, string(content))
				log, err := os.ReadFile(p.GetNodeByName("B").State().Stdout)
				require.NoError(t, err)
				require.Contains(t, string(log), "old\nnew\n")
			}
			require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))
			err := <-done
			want := map[string]ir.Status{"recover": ir.Succeeded, "fail again": ir.Succeeded, "blocked join": ir.Failed, "independent failure": ir.Failed, "consumed": ir.PartiallySucceeded, "stop": ir.Aborted}
			require.Equal(t, want[tc], r.runner.Status(ctx, p.Plan))
			if tc == "blocked join" {
				require.Equal(t, ir.NodeAborted, status("F"))
			}
			if want[tc] == ir.Succeeded {
				require.NoError(t, err)
				require.Zero(t, r.runner.GetMetrics()["failedNodes"])
			}
			if tc == "independent failure" {
				require.ErrorIs(t, err, p.GetNodeByName("E").Error())
			}
			require.False(t, retry())
		})
	}
}

// A result set by hand for a failed step takes the place of the failure while another
// step runs: the steps that the failure blocked go on from it, and the run ends as if
// the step had ended that way.
func TestSetStepResult(t *testing.T) {
	if windowsShellTest() {
		t.Skip("uses POSIX shell file gates")
	}
	for _, tc := range []struct {
		name   string
		result dagrun.StepResult
		next   ir.NodeStatus
		runs   string
	}{
		{"Succeeded", dagrun.StepResult{Status: ir.NodeSucceeded, Outputs: map[string]string{"RESULT": "given"}}, ir.NodeSucceeded, "B\nD given\nE\n"},
		{"Skipped", dagrun.StepResult{Status: ir.NodeSkipped}, ir.NodeSkipped, "B\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := setupRunner(t, withTimeout(10*time.Second))
			steps := []ir.Step{
				newStep("B", withOutput("RESULT"), withScript("echo B >> runs; exit 1")),
				newStep("C", withScript("while [ ! -f release ]; do sleep 0.05; done")),
				newStep("D", withDepends("B"), withScript(`echo D "$RESULT" >> runs`)),
				newStep("E", withDepends("D"), withScript("echo E >> runs")),
			}
			p := r.newPlan(t, steps...)
			ctx := runtime.NewContext(r.Context, &ir.DAG{Name: "result", Steps: steps, WorkingDir: p.workDir}, r.cfg.DAGRunID, "")
			done := make(chan error, 1)
			go func() { done <- r.runner.Run(ctx, p.Plan, nil) }()
			await := func(want map[string]ir.NodeStatus) {
				t.Helper()
				require.Eventually(t, func() bool {
					for step, status := range want {
						if p.GetNodeByName(step).State().Status != status {
							return false
						}
					}
					return true
				}, 5*time.Second, 10*time.Millisecond)
			}
			await(map[string]ir.NodeStatus{"B": ir.NodeFailed, "C": ir.NodeRunning, "E": ir.NodeAborted})

			failure := failureOf(p.Plan, "B")
			require.Equal(t, ir.CommandApplied, r.setResult(ctx, p.Plan, "B", failure, tc.result).Verdict)
			require.Equal(t, dagrun.RefusedStale, r.setResult(ctx, p.Plan, "B", failure, tc.result).Reason)
			await(map[string]ir.NodeStatus{"B": tc.result.Status, "C": ir.NodeRunning, "D": tc.next, "E": tc.next})
			content, err := os.ReadFile(filepath.Join(p.workDir, "runs"))
			require.NoError(t, err)
			require.Equal(t, tc.runs, string(content))

			require.NoError(t, os.WriteFile(filepath.Join(p.workDir, "release"), nil, 0600))
			require.NoError(t, <-done)
			require.Equal(t, ir.Succeeded, r.runner.Status(ctx, p.Plan))
			require.Zero(t, r.runner.GetMetrics()["failedNodes"])
		})
	}
}

func TestRunner_StepRetryExecution(t *testing.T) {
	t.Parallel()

	t.Run("RetrySuccessfulStep", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// A -> B -> C, all successful
		dag := &ir.DAG{
			Steps: []ir.Step{
				successStep("A"),
				successStep("B", "A"),
				successStep("C", "B"),
			},
		}

		// Initial run - all successful
		plan := r.newPlan(t,
			successStep("A"),
			successStep("B", "A"),
			successStep("C", "B"),
		)
		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "A", ir.NodeSucceeded)
		result.assertNodeStatus(t, "B", ir.NodeSucceeded)
		result.assertNodeStatus(t, "C", ir.NodeSucceeded)

		// Create nodes with their current states
		nodes := []*runtime.Node{
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[0],
				State: runtime.NodeState{Status: ir.NodeSucceeded},
			}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[1],
				State: runtime.NodeState{Status: ir.NodeSucceeded},
			}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[2],
				State: runtime.NodeState{Status: ir.NodeSucceeded},
			}),
		}

		// Retry step B
		retryPlan, err := runtime.CreateStepRetryPlan(dag, nodes, "B")
		require.NoError(t, err)

		// Schedule the retry
		retryResult := planHelper{testHelper: r, Plan: retryPlan}.assertRun(t, ir.Succeeded)

		// A and C should remain unchanged, only B should be re-executed
		retryResult.assertNodeStatus(t, "A", ir.NodeSucceeded)
		retryResult.assertNodeStatus(t, "B", ir.NodeSucceeded)
		retryResult.assertNodeStatus(t, "C", ir.NodeSucceeded)
	})

	t.Run("RetryWithDownstreamResetsDescendantsOnly", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		dag := &ir.DAG{
			Steps: []ir.Step{
				successStep("A"),
				successStep("B", "A"),
				successStep("C", "B"),
				successStep("D", "A"),
			},
		}

		nodes := []*runtime.Node{
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[0],
				State: runtime.NodeState{Status: ir.NodeSucceeded},
			}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[1],
				State: runtime.NodeState{Status: ir.NodeSucceeded},
			}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[2],
				State: runtime.NodeState{Status: ir.NodeSucceeded},
			}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[3],
				State: runtime.NodeState{Status: ir.NodeSucceeded},
			}),
		}

		retryPlan, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, "B", runtime.StepRetryPlanOptions{
			IncludeDownstream: true,
		})
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded, nodes[0].State().Status)
		require.Equal(t, ir.NodeNotStarted, nodes[1].State().Status)
		require.Equal(t, ir.NodeNotStarted, nodes[2].State().Status)
		require.Equal(t, ir.NodeSucceeded, nodes[3].State().Status)

		retryResult := planHelper{testHelper: r, Plan: retryPlan}.assertRun(t, ir.Succeeded)
		retryResult.assertNodeStatus(t, "A", ir.NodeSucceeded)
		retryResult.assertNodeStatus(t, "B", ir.NodeSucceeded)
		retryResult.assertNodeStatus(t, "C", ir.NodeSucceeded)
		retryResult.assertNodeStatus(t, "D", ir.NodeSucceeded)
	})

	t.Run("RetryWithDownstreamRerunsJoinWhenSidePrerequisiteSkipped", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		dag := &ir.DAG{
			Steps: []ir.Step{
				successStep("A"),
				successStep("B", "A"),
				successStep("D", "A"),
				successStep("E", "B", "D"),
			},
		}

		nodes := []*runtime.Node{
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[0],
				State: runtime.NodeState{Status: ir.NodeSucceeded},
			}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[1],
				State: runtime.NodeState{Status: ir.NodeSucceeded},
			}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[2],
				State: runtime.NodeState{Status: ir.NodeSkipped},
			}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  dag.Steps[3],
				State: runtime.NodeState{Status: ir.NodeSkipped},
			}),
		}

		retryPlan, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, "B", runtime.StepRetryPlanOptions{
			IncludeDownstream: true,
		})
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded, nodes[0].State().Status)
		require.Equal(t, ir.NodeNotStarted, nodes[1].State().Status)
		require.Equal(t, ir.NodeSkipped, nodes[2].State().Status)
		require.True(t, nodes[2].State().SkippedByRetry)
		require.Equal(t, ir.NodeNotStarted, nodes[3].State().Status)
		require.False(t, nodes[3].State().SkippedByRetry)

		retryResult := planHelper{testHelper: r, Plan: retryPlan}.assertRun(t, ir.Succeeded)
		retryResult.assertNodeStatus(t, "A", ir.NodeSucceeded)
		retryResult.assertNodeStatus(t, "B", ir.NodeSucceeded)
		retryResult.assertNodeStatus(t, "D", ir.NodeSkipped)
		retryResult.assertNodeStatus(t, "E", ir.NodeSucceeded)
	})
}

// TestRunner_StepIDAccess tests that step ID variables are expanded correctly
func TestRunner_StepIDAccess(t *testing.T) {
	t.Parallel()

	t.Run("StepReferenceInCommand", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a DAG where step2 references step1's output
		plan := r.newPlan(t,
			newStep("step1",
				withID("first"),
				withExecutorType(succeedExecutorType),
				withOutput("STEP1_RESULT=success"),
			),
			newStep("step2",
				withID("second"),
				withDepends("step1"),
				withCommand("echo 'Step 1 stdout: ${first.stdout}'"),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "step1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "step2", ir.NodeSucceeded)

		// Step2 should have access to step1's stdout path
		node2 := result.nodeByName(t, "step2")
		stdoutFile := node2.GetStdout()
		stdoutContent, err := os.ReadFile(stdoutFile)
		require.NoError(t, err)
		assert.Contains(t, string(stdoutContent), "Step 1 stdout:")
	})
	t.Run("StepWithoutID", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a DAG where some steps don't have IDs
		plan := r.newPlan(t,
			newStep("step1",
				// No ID
				withExecutorType(succeedExecutorType),
			),
			newStep("step2",
				withID("with_id"),
				withExecutorType(succeedExecutorType),
				withOutput("VAR=value"),
			),
			newStep("step3",
				withID("third"),
				withDepends("step1", "step2"),
				// Can reference step2's stdout file path
				withCommand("echo 'Can reference: ${with_id.stdout}'"),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "step1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "step2", ir.NodeSucceeded)
		result.assertNodeStatus(t, "step3", ir.NodeSucceeded)

		node3 := result.nodeByName(t, "step3")
		stdoutFile := node3.GetStdout()
		stdoutContent, err := os.ReadFile(stdoutFile)
		require.NoError(t, err)
		// Should contain the path to step2's stdout file
		assert.Contains(t, string(stdoutContent), "Can reference:")
		assert.Contains(t, string(stdoutContent), ".out")
	})

	t.Run("StepExitCodeReference", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a step that checks another step's exit code
		plan := r.newPlan(t,
			newStep("check",
				withID("checker"),
				withExecutorType(registerExitCodeExecutor(t, 42)),
				withContinueOn(ir.ContinueOn{
					ExitCode: []int{42},
				}),
			),
			newStep("verify",
				withID("verifier"),
				withDepends("check"),
				withCommand("echo 'Checker exit code: ${checker.exit_code}'"),
			),
		)

		result := plan.assertRun(t, ir.PartiallySucceeded)
		require.Error(t, result.Error, "a failed step allowed to continue still reports the failure")
		result.assertNodeStatus(t, "check", ir.NodeFailed)
		result.assertNodeStatus(t, "verify", ir.NodeSucceeded)

		nodeVerify := result.nodeByName(t, "verify")
		stdoutFile := nodeVerify.GetStdout()
		stdoutContent, err := os.ReadFile(stdoutFile)
		require.NoError(t, err)
		assert.Contains(t, string(stdoutContent), "Checker exit code: 42")
	})
}

// TestRunner_EventHandlerStepIDAccess tests that step ID references work in event handlers
func TestRunner_EventHandlerStepIDAccess(t *testing.T) {
	t.Parallel()

	t.Run("OnSuccessHandlerWithStepReferences", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withOnSuccess(newHandlerStep(t, "success_handler", "on_success",
				"echo 'Main output: ${main.stdout}, Worker result: ${worker.exit_code}'")),
		)

		plan := r.newPlan(t,
			newStep("main_step",
				withID("main"),
				withExecutorType(succeedExecutorType),
			),
			newStep("worker_step",
				withID("worker"),
				withExecutorType(succeedExecutorType),
				withDepends("main_step"),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		// All steps should succeed
		result.assertNodeStatus(t, "main_step", ir.NodeSucceeded)
		result.assertNodeStatus(t, "worker_step", ir.NodeSucceeded)

		// The handler should have executed
		result.assertNodeStatus(t, "success_handler", ir.NodeSucceeded)

		// Get the handler node
		handlerNode := result.nodeByName(t, "success_handler")
		require.NotNil(t, handlerNode, "Success handler should have executed")

		// Check handler output contains references to main steps
		handlerOutput, err := os.ReadFile(handlerNode.GetStdout())
		require.NoError(t, err)
		output := string(handlerOutput)
		assert.Contains(t, output, "Main output:")
		assert.Contains(t, output, ".out") // Should contain stdout file path
		assert.Contains(t, output, "Worker result: 0")
	})

	t.Run("OnFailureHandlerWithStepReferences", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withOnFailure(newHandlerStep(t, "failure_handler", "on_fail",
				"echo 'Failed step stderr: ${failing.stderr}, exit code: ${failing.exit_code}'")),
		)

		plan := r.newPlan(t,
			newStep("setup",
				withID("setup_step"),
				withExecutorType(succeedExecutorType),
			),
			newStep("failing_step",
				withID("failing"),
				withExecutorType(failExecutorType),
				withDepends("setup"),
			),
		)

		result := plan.assertRun(t, ir.Failed)

		// Check step statuses
		result.assertNodeStatus(t, "setup", ir.NodeSucceeded)
		result.assertNodeStatus(t, "failing_step", ir.NodeFailed)

		// The failure handler should have executed
		result.assertNodeStatus(t, "failure_handler", ir.NodeSucceeded)

		// Get the handler node
		handlerNode := result.nodeByName(t, "failure_handler")
		require.NotNil(t, handlerNode, "Failure handler should have executed")

		// Check handler output
		handlerOutput, err := os.ReadFile(handlerNode.GetStdout())
		require.NoError(t, err)
		output := string(handlerOutput)
		assert.Contains(t, output, "Failed step stderr:")
		assert.Contains(t, output, ".err") // Should contain stderr file path
		assert.Contains(t, output, "exit code: 1")
	})

	t.Run("OnExitHandlerWithMultipleStepReferences", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withOnExit(newHandlerStep(t, "exit_handler", "on_exit",
				"echo 'Step1: ${step1.stdout}, Step2: ${step2.exit_code}, Step3: ${step3.stderr}'")),
		)

		plan := r.newPlan(t,
			newStep("first",
				withID("step1"),
				withExecutorType(succeedExecutorType),
			),
			newStep("second",
				withID("step2"),
				withExecutorType(succeedExecutorType),
				withDepends("first"),
			),
			newStep("third",
				withID("step3"),
				withExecutorType(succeedExecutorType),
				withDepends("second"),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)

		// All main steps should succeed
		result.assertNodeStatus(t, "first", ir.NodeSucceeded)
		result.assertNodeStatus(t, "second", ir.NodeSucceeded)
		result.assertNodeStatus(t, "third", ir.NodeSucceeded)

		// The exit handler should have executed
		result.assertNodeStatus(t, "exit_handler", ir.NodeSucceeded)

		// Get the handler node
		handlerNode := result.nodeByName(t, "exit_handler")
		require.NotNil(t, handlerNode, "Exit handler should have executed")

		// Check handler output contains all step references
		handlerOutput, err := os.ReadFile(handlerNode.GetStdout())
		require.NoError(t, err)
		output := string(handlerOutput)
		assert.Contains(t, output, "Step1:")
		assert.Contains(t, output, ".out") // step1 stdout path
		assert.Contains(t, output, "Step2: 0")
		assert.Contains(t, output, "Step3:")
		assert.Contains(t, output, ".err") // step3 stderr path
	})

	t.Run("HandlerWithoutIDCannotBeReferenced", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t,
			withOnExit(newHandlerStep(t, "exit_handler_no_id", "", "echo 'Handler executed'")),
		)

		plan := r.newPlan(t,
			newStep("main",
				withID("main_step"),
				withExecutorType(succeedExecutorType),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "main", ir.NodeSucceeded)

		// Handler should execute
		result.assertNodeStatus(t, "exit_handler_no_id", ir.NodeSucceeded)

		// Get the handler node to verify it has no ID
		handlerNode := result.nodeByName(t, "exit_handler_no_id")
		assert.Empty(t, handlerNode.Step().ID, "Handler should have no ID")
	})

	t.Run("HandlersCanOnlyReferenceMainSteps", func(t *testing.T) {
		t.Parallel()
		// Test that handlers can reference main steps but not other handlers
		// This is because handlers execute after all main steps are complete
		r := setupRunner(t,
			withOnSuccess(newHandlerStep(t, "first_handler", "handler1",
				"echo 'SUCCESS: Main returned ${main.exit_code}'")),
			withOnExit(newHandlerStep(t, "final_handler", "handler2",
				"echo 'FINAL: Main step output at ${main.stdout}, trying handler ref: ${handler1.stdout}'")),
		)

		plan := r.newPlan(t,
			newStep("main",
				withID("main"),
				withExecutorType(succeedExecutorType),
			),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "main", ir.NodeSucceeded)

		// Both handlers should have executed
		result.assertNodeStatus(t, "first_handler", ir.NodeSucceeded)
		result.assertNodeStatus(t, "final_handler", ir.NodeSucceeded)

		// Get the handler nodes
		successHandler := result.nodeByName(t, "first_handler")
		exitHandler := result.nodeByName(t, "final_handler")

		// Check success handler output
		successOutput, err := os.ReadFile(successHandler.GetStdout())
		require.NoError(t, err)
		assert.Contains(t, string(successOutput), "SUCCESS: Main returned 0")

		// Check exit handler output - it can reference main steps but not other handlers
		exitOutput, err := os.ReadFile(exitHandler.GetStdout())
		require.NoError(t, err)
		output := string(exitOutput)
		assert.Contains(t, output, "FINAL: Main step output at")
		assert.Contains(t, output, ".out") // Should contain main's stdout path
		// Handler reference should not be resolved
		assert.Contains(t, output, "${handler1.stdout}") // Should remain unresolved
	})
}

func TestRunner_DAGRunStatusHandlerEnv(t *testing.T) {
	t.Parallel()

	r := setupRunner(t,
		withOnExit(newHandlerStep(t, "exit_handler", "", "echo status=${DAG_RUN_STATUS}")),
	)

	plan := r.newPlan(t, successStep("main"))
	result := plan.assertRun(t, ir.Succeeded)

	handlerNode := result.nodeByName(t, "exit_handler")
	handlerOutput, err := os.ReadFile(handlerNode.GetStdout())
	require.NoError(t, err)

	assert.Equal(t, "status=succeeded", strings.TrimSpace(string(handlerOutput)))
}

// Approving a gate of a child run resumes the run at the step that called the
// child and keeps every other step. A step that an earlier attempt left failed
// still decides how the run ends, as if one attempt had run both.
func TestRunnerKeptFailure(t *testing.T) {
	t.Parallel()

	bad := func(opts ...stepOption) ir.Step {
		script := withScript(test.ForOS("echo tolerable\nexit 3", "Write-Output tolerable\nexit 3"))
		return newStep("bad", append([]stepOption{script}, opts...)...)
	}
	timesOut := func(t *testing.T, continueOn ir.ContinueOn) ir.Step {
		return newStep("bad",
			withExecutorType(registerFailAfterContextExecutor(t, 0)),
			withStepTimeout(50*time.Millisecond),
			withContinueOn(continueOn))
	}
	// resume parks a run at gate beside step, then resumes it at gate alone, with
	// the state that a stored status keeps and without the log of step.
	resume := func(t *testing.T, step ir.Step, want ir.Status, downstream ...ir.Step) runResult {
		t.Helper()
		r := setupRunner(t, withOnSuccess(successStep("onSuccess")), withOnFailure(successStep("onFailure")))
		first := r.newPlan(t, append([]ir.Step{step, waitStep("gate")}, downstream...)...)
		dag := &ir.DAG{Name: "test_dag", WorkingDir: first.workDir}
		ctx := runtime.NewContext(first.Context, dag, r.cfg.DAGRunID, filepath.Join(r.cfg.LogDir, "test_dag.log"))
		_ = r.runner.Run(ctx, first.Plan, nil)
		require.Equal(t, ir.Waiting, r.runner.Status(ctx, first.Plan))

		var saved ir.DAGRunStatus
		transform.WithNodes(first.NodeData())(&saved)
		data, err := json.Marshal(saved)
		require.NoError(t, err)
		var restored ir.DAGRunStatus
		require.NoError(t, json.Unmarshal(data, &restored))
		require.NoError(t, fileutil.Remove(restored.Nodes[0].Stdout))

		dag.Steps = append([]ir.Step{step, successStep("gate")}, downstream...)
		nodes, err := transform.RetryNodes(dag, restored.Nodes)
		require.NoError(t, err)
		plan, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, "gate", runtime.StepRetryPlanOptions{IncludeDownstream: true})
		require.NoError(t, err)

		r.runner = runtime.New(r.cfg)
		result := planHelper{testHelper: r, Plan: plan, workDir: first.workDir}.assertRun(t, want)
		result.assertNodeStatus(t, "gate", ir.NodeSucceeded)
		if want == ir.Failed {
			require.ErrorContains(t, result.Error, `step "bad" failed`)
			result.assertNodeStatus(t, "onFailure", ir.NodeSucceeded)
			result.assertNodeStatus(t, "onSuccess", ir.NodeNotStarted)
		} else {
			result.assertNodeStatus(t, "onSuccess", ir.NodeSucceeded)
			result.assertNodeStatus(t, "onFailure", ir.NodeNotStarted)
		}
		return result
	}

	cases := []struct {
		name       string
		continueOn ir.ContinueOn
		want       ir.Status
	}{
		{name: "NotCovered", want: ir.Failed},
		{name: "Failure", continueOn: ir.ContinueOn{Failure: true}, want: ir.PartiallySucceeded},
		{name: "ExitCode", continueOn: ir.ContinueOn{ExitCode: []int{3}}, want: ir.PartiallySucceeded},
		// The exit code of a kept step is not stored and reads as 0.
		{name: "OtherExitCode", continueOn: ir.ContinueOn{ExitCode: []int{0, 4}}, want: ir.Failed},
		{name: "Output", continueOn: ir.ContinueOn{Output: []string{"tolerable"}}, want: ir.PartiallySucceeded},
		{name: "OtherOutput", continueOn: ir.ContinueOn{Output: []string{"fine"}}, want: ir.Failed},
		{name: "MarkSuccess", continueOn: ir.ContinueOn{Failure: true, MarkSuccess: true}, want: ir.Succeeded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resume(t, bad(withContinueOn(tc.continueOn)), tc.want)
		})
	}

	t.Run("TimeoutExitCode", func(t *testing.T) {
		t.Parallel()
		resume(t, timesOut(t, ir.ContinueOn{ExitCode: []int{124}}), ir.PartiallySucceeded)
	})

	// A timeout is never marked successful, so the step stays failed.
	t.Run("TimeoutMarkSuccess", func(t *testing.T) {
		t.Parallel()
		resume(t, timesOut(t, ir.ContinueOn{Failure: true, MarkSuccess: true}), ir.Failed)
	})

	t.Run("JoinRunsAfterCoveredExitCode", func(t *testing.T) {
		t.Parallel()
		result := resume(t, bad(withContinueOn(ir.ContinueOn{ExitCode: []int{3}})), ir.PartiallySucceeded,
			successStep("join", "bad", "gate"))
		result.assertNodeStatus(t, "join", ir.NodeSucceeded)
	})
}

// A step retry can keep steps that never ran. The run is then not a success,
// although the retried step succeeded.
func TestRunnerStepRetryKeepsAborted(t *testing.T) {
	t.Parallel()

	succeeded := runtime.NodeState{Status: ir.NodeSucceeded}
	failed := runtime.NodeState{Status: ir.NodeFailed}
	aborted := runtime.NodeState{Status: ir.NodeAborted}
	stopped := runtime.NodeState{Status: ir.NodeAborted, StartedAt: time.Now()}
	chain := []ir.Step{successStep("a"), successStep("b", "a"), successStep("c", "b"), successStep("d", "c")}

	cases := []struct {
		name       string
		steps      []ir.Step
		states     map[string]runtime.NodeState
		downstream bool
		want       ir.Status
		wantErr    string
	}{
		{
			name:    "LaterSteps",
			steps:   chain,
			states:  map[string]runtime.NodeState{"a": succeeded, "b": failed, "c": aborted, "d": aborted},
			want:    ir.Aborted,
			wantErr: "steps not completed: c, d; to run them, retry the run, or retry a step together with its downstream steps (--downstream)",
		},
		{
			name:       "Downstream",
			steps:      chain,
			states:     map[string]runtime.NodeState{"a": succeeded, "b": failed, "c": aborted, "d": aborted},
			downstream: true,
			want:       ir.Succeeded,
		},
		{
			name:    "StoppedBranch",
			steps:   []ir.Step{successStep("b"), successStep("other")},
			states:  map[string]runtime.NodeState{"b": stopped, "other": stopped},
			want:    ir.Aborted,
			wantErr: "steps not completed: other",
		},
		{
			// A stop leaves the later steps unstarted, so they run now.
			name:   "StoppedChain",
			steps:  chain,
			states: map[string]runtime.NodeState{"a": succeeded, "b": stopped},
			want:   ir.Succeeded,
		},
		{
			name: "CoveredFailure",
			steps: []ir.Step{
				newStep("bad", withExecutorType(failExecutorType), withContinueOn(ir.ContinueOn{Failure: true})),
				successStep("b"),
				successStep("c", "b"),
			},
			states:  map[string]runtime.NodeState{"bad": failed, "b": failed, "c": aborted},
			want:    ir.Aborted,
			wantErr: "steps not completed: c",
		},
		{
			name:    "OtherFailure",
			steps:   []ir.Step{failStep("bad"), successStep("b"), successStep("c", "b")},
			states:  map[string]runtime.NodeState{"bad": failed, "b": failed, "c": aborted},
			want:    ir.Failed,
			wantErr: `step "bad" failed`,
		},
		{
			name:    "RetriedStepFails",
			steps:   []ir.Step{failStep("b"), successStep("c", "b")},
			states:  map[string]runtime.NodeState{"b": failed, "c": aborted},
			want:    ir.Failed,
			wantErr: "exit status 1",
		},
		{
			name:   "Skipped",
			steps:  chain,
			states: map[string]runtime.NodeState{"a": succeeded, "b": failed, "c": {Status: ir.NodeSkipped}, "d": {Status: ir.NodeSkipped}},
			want:   ir.Succeeded,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := setupRunner(t, withOnSuccess(successStep("onSuccess")),
				withOnFailure(successStep("onFailure")), withOnAbort(successStep("onAbort")))
			nodes := make([]*runtime.Node, 0, len(tc.steps))
			for _, step := range tc.steps {
				nodes = append(nodes, runtime.NodeWithData(runtime.NodeData{Step: step, State: tc.states[step.Name]}))
			}
			dag := &ir.DAG{Name: "test_dag", WorkingDir: t.TempDir(), Steps: tc.steps}
			plan, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, "b", runtime.StepRetryPlanOptions{IncludeDownstream: tc.downstream})
			require.NoError(t, err)
			ctx := runtime.NewContext(r.Context, dag, r.cfg.DAGRunID, filepath.Join(r.cfg.LogDir, "test_dag.log"))

			err = r.runner.Run(ctx, plan, nil)
			require.Equal(t, tc.want.String(), r.runner.Status(ctx, plan).String())
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			for handler, status := range map[ir.HandlerType]ir.Status{
				ir.HandlerOnSuccess: ir.Succeeded,
				ir.HandlerOnFailure: ir.Failed,
				ir.HandlerOnAbort:   ir.Aborted,
			} {
				want := ir.NodeNotStarted
				if status == tc.want {
					want = ir.NodeSucceeded
				}
				assert.Equal(t, want, r.runner.HandlerNode(handler).State().Status, handler)
			}
		})
	}
}

// A run that its own timeout cut off fails, also when the only failed step is
// one that continue_on covers.
func TestRunnerTimeoutBesideCoveredFailure(t *testing.T) {
	t.Parallel()

	r := setupRunner(t, withTimeout(500*time.Millisecond), withOnSuccess(successStep("onSuccess")),
		withOnFailure(successStep("onFailure")), withOnAbort(successStep("onAbort")))
	plan := r.newPlan(t,
		successStep("ok"),
		newStep("covered", withExecutorType(failExecutorType), withContinueOn(ir.ContinueOn{Failure: true})),
		newStep("slow", withDepends("ok", "covered"), withExecutorType(registerFailAfterContextExecutor(t, 0))),
	)

	result := plan.assertRun(t, ir.Failed)
	require.NotContains(t, result.Error.Error(), "incomplete")
	result.assertNodeStatus(t, "slow", ir.NodeAborted)
	assert.Equal(t, ir.NodeSucceeded, r.runner.HandlerNode(ir.HandlerOnFailure).State().Status)
	assert.Equal(t, ir.NodeNotStarted, r.runner.HandlerNode(ir.HandlerOnAbort).State().Status)
	assert.Equal(t, ir.NodeNotStarted, r.runner.HandlerNode(ir.HandlerOnSuccess).State().Status)
}

// A repeating step that recovers clears its own failure, not that of a step
// that failed before it.
func TestRunnerRepeatKeepsOtherFailure(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)
	marker := filepath.Join(t.TempDir(), "marker")
	loop := newStep("loop",
		withScript(test.ForOS(
			"test -f "+test.PosixQuote(marker)+" && exit 0\nsleep 0.3\ntouch "+test.PosixQuote(marker)+"\nexit 1",
			"if (Test-Path "+test.PowerShellQuote(marker)+") { exit 0 }\nNew-Item -ItemType File -Path "+test.PowerShellQuote(marker)+" | Out-Null\nexit 1",
		)),
		func(step *ir.Step) {
			step.RepeatPolicy = ir.RepeatPolicy{RepeatMode: ir.RepeatModeUntil, ExitCode: []int{0}, Limit: 3, Interval: time.Millisecond}
		})
	result := r.newPlan(t, failStep("bad"), loop).assertRun(t, ir.Failed)
	result.assertNodeStatus(t, "bad", ir.NodeFailed)
	result.assertNodeStatus(t, "loop", ir.NodeSucceeded)
}

func TestRunnerPartialSuccess(t *testing.T) {
	t.Parallel()

	t.Run("NodeStatusPartialSuccess", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a plan where:
		// - step1 succeeds
		// - step2 fails but has continueOn.failure = true
		// - step3 depends on step2 and succeeds
		plan := r.newPlan(t,
			successStep("step1"),
			newStep("step2",
				withDepends("step1"),
				withExecutorType(failExecutorType),
				withContinueOn(ir.ContinueOn{
					Failure: true,
				}),
			),
			successStep("step3", "step2"),
		)

		// The overall DAG should complete with partial success
		result := plan.assertRun(t, ir.PartiallySucceeded)
		require.Error(t, result.Error, "a failed step allowed to continue still reports the failure")

		// Verify individual node statuses
		result.assertNodeStatus(t, "step1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "step2", ir.NodeFailed)
		result.assertNodeStatus(t, "step3", ir.NodeSucceeded)
	})

	t.Run("NodeStatusPartialSuccessWithMarkSuccess", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a plan where:
		// - step1 succeeds
		// - step2 fails but has continueOn.failure = true and markSuccess = true
		// - step3 depends on step2 and succeeds
		plan := r.newPlan(t,
			successStep("step1"),
			newStep("step2",
				withDepends("step1"),
				withExecutorType(failExecutorType),
				withContinueOn(ir.ContinueOn{
					Failure:     true,
					MarkSuccess: true,
				}),
			),
			successStep("step3", "step2"),
		)

		// When markSuccess is true, the overall DAG should complete with success
		result := plan.assertRun(t, ir.Succeeded)

		// Verify individual node statuses
		result.assertNodeStatus(t, "step1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "step2", ir.NodeSucceeded) // Marked as success
		result.assertNodeStatus(t, "step3", ir.NodeSucceeded)
	})

	t.Run("MultipleFailuresWithContinueOn", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a plan where multiple steps fail but have continueOn
		plan := r.newPlan(t,
			newStep("step1",
				withExecutorType(failExecutorType),
				withContinueOn(ir.ContinueOn{
					Failure: true,
				}),
			),
			newStep("step2",
				withDepends("step1"),
				withExecutorType(failExecutorType),
				withContinueOn(ir.ContinueOn{
					Failure: true,
				}),
			),
			successStep("step3", "step2"),
		)

		// The overall DAG should complete with partial success
		result := plan.assertRun(t, ir.PartiallySucceeded)
		require.Error(t, result.Error, "a failed step allowed to continue still reports the failure")

		// Verify individual node statuses
		result.assertNodeStatus(t, "step1", ir.NodeFailed)
		result.assertNodeStatus(t, "step2", ir.NodeFailed)
		result.assertNodeStatus(t, "step3", ir.NodeSucceeded)
	})

	t.Run("NoSuccessfulStepsWithContinueOn", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a plan where all steps fail but have continueOn
		// This should still be an error, not partial success,
		// because partial success requires at least one successful step
		plan := r.newPlan(t,
			newStep("step1",
				withExecutorType(failExecutorType),
				withContinueOn(ir.ContinueOn{
					Failure: true,
				}),
			),
			newStep("step2",
				withDepends("step1"),
				withExecutorType(failExecutorType),
				withContinueOn(ir.ContinueOn{
					Failure: true,
				}),
			),
		)

		// The overall DAG should complete with error since no steps succeeded
		result := plan.assertRun(t, ir.Failed)

		// Verify individual node statuses
		result.assertNodeStatus(t, "step1", ir.NodeFailed)
		result.assertNodeStatus(t, "step2", ir.NodeFailed)
	})

	t.Run("FailureWithoutContinueOn", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Create a plan where a step fails without continueOn
		// This should result in an error status, not partial success
		plan := r.newPlan(t,
			successStep("step1"),
			failStep("step2", "step1"),    // This will fail without continueOn
			successStep("step3", "step1"), // This depends on step1, not step2
		)

		// The overall DAG should complete with error
		result := plan.assertRun(t, ir.Failed)

		// Verify individual node statuses
		result.assertNodeStatus(t, "step1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "step2", ir.NodeFailed)
		result.assertNodeStatus(t, "step3", ir.NodeSucceeded)
	})
}

func TestRunner_DeadlockDetection(t *testing.T) {
	t.Parallel()

	steps := []ir.Step{
		{Name: "a"},
		{Name: "b", Depends: []string{"a"}},
	}

	plan, err := runtime.NewPlan(steps...)
	require.NoError(t, err)

	// Corrupt dependencies to create an unschedulable plan (self-dependency).
	for _, n := range plan.Nodes() {
		plan.DependencyMap[n.ID()] = []int{n.ID()}
	}

	cfg := &runtime.Config{
		LogDir:   t.TempDir(),
		DAGRunID: uuid.NewString(),
	}
	r := runtime.New(cfg)
	dag := &ir.DAG{Name: "deadlock_dag"}
	logFile := filepath.Join(cfg.LogDir, dag.Name+".log")
	ctx := runtime.NewContext(context.Background(), dag, cfg.DAGRunID, logFile)

	progressCh := make(chan runtime.ProgressUpdate)
	drained := drainProgress(progressCh)
	err = r.Run(ctx, plan, progressCh)
	close(progressCh)
	<-drained

	require.ErrorIs(t, err, runtime.ErrDeadlockDetected)
	require.Equal(t, ir.Failed, r.Status(ctx, plan))
}

func TestRunner_ClosesPreparedOutputWritersOnFailedProgress(t *testing.T) {
	t.Parallel()

	writers := &closeTrackingLogWriterFactory{}
	helper := setupRunner(t)
	plan := helper.newPlan(t, failStep("fail"))
	dag := &ir.DAG{Name: "test_dag", WorkingDir: plan.workDir}
	logFile := filepath.Join(helper.cfg.LogDir, fmt.Sprintf("%s_%s.log", dag.Name, helper.cfg.DAGRunID))
	ctx := runtime.NewContext(
		helper.Context,
		dag,
		helper.cfg.DAGRunID,
		logFile,
		runtime.WithLogWriterFactory(writers),
	)

	progressCh := make(chan runtime.ProgressUpdate)
	drained := drainProgress(progressCh)
	err := helper.runner.Run(ctx, plan.Plan, progressCh)
	close(progressCh)

	require.Error(t, err)
	require.GreaterOrEqual(t, len(<-drained), 2)
	require.Equal(t, 2, writers.closes)
}

type closeTrackingLogWriterFactory struct {
	closes int
}

func (f *closeTrackingLogWriterFactory) NewStepWriter(_ context.Context, _ string, _ int) io.WriteCloser {
	return &closeTrackingWriter{closes: &f.closes}
}

type closeTrackingWriter struct {
	closes *int
}

func (w *closeTrackingWriter) Write(p []byte) (int, error) { return len(p), nil }

func (w *closeTrackingWriter) Close() error {
	(*w.closes)++
	return nil
}

func TestNewEnvWithStepInfo(t *testing.T) {
	t.Parallel()

	plan, err := runtime.NewPlan(
		ir.Step{ID: "s1", Name: "s1"},
		ir.Step{ID: "s2", Name: "s2"},
		ir.Step{Name: "no-id"},
	)
	require.NoError(t, err)

	env := runtime.NewPlanEnv(context.Background(), ir.Step{Name: "current"}, plan)

	require.Len(t, env.StepMap, 2)
	require.Contains(t, env.StepMap, "s1")
	require.Contains(t, env.StepMap, "s2")
	require.Equal(t, "0", env.StepMap["s1"].ExitCode)
	require.Equal(t, "0", env.StepMap["s2"].ExitCode)
	require.NotContains(t, env.StepMap, "no-id")
}

func TestRunner_ChatMessagesHandler(t *testing.T) {
	t.Parallel()

	t.Run("CLIHarnessDoesNotSupportChatMessages", func(t *testing.T) {
		t.Parallel()

		step := newStep("harness1", withExecutorType("harness"))
		step.ExecutorConfig.Config = map[string]any{"provider": "codex"}

		assert.False(t, runtime.StepSupportsChatMessages(step))
	})

	t.Run("HandlerNotCalledForNonChatSteps", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		r := setupRunner(t, withMessagesHandler(handler))

		// Run non-chat steps
		plan := r.newPlan(t,
			successStep("step1"),
			successStep("step2", "step1"),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "step1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "step2", ir.NodeSucceeded)

		// Handler should not have been called for writes since no chat steps
		assert.Equal(t, 0, handler.writeCalls)
	})

	t.Run("HandlerConfiguredCorrectly", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		r := setupRunner(t, withMessagesHandler(handler))

		// Verify handler is configured
		assert.NotNil(t, r.cfg.MessagesHandler)

		plan := r.newPlan(t, successStep("step1"))
		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "step1", ir.NodeSucceeded)
	})

	t.Run("SetupChatMessagesNoDependencies", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		r := setupRunner(t, withMessagesHandler(handler))

		// Chat step with no dependencies - should not read from handler
		plan := r.newPlan(t, chatStep("chat1"))
		// Step will fail (no LLM config), but setupChatMessages is called first
		_ = plan.assertRun(t, ir.Failed)
	})

	t.Run("SetupChatMessagesWithDependencies", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		// Pre-populate handler with messages for dependency
		handler.messages["step1"] = []ir.LLMMessage{
			{Role: ir.LLMRoleSystem, Content: "be helpful"},
			{Role: ir.LLMRoleUser, Content: "hello"},
		}

		r := setupRunner(t, withMessagesHandler(handler))

		// First step succeeds, then chat step depends on it
		plan := r.newPlan(t,
			successStep("step1"),
			chatStep("chat1", "step1"),
		)
		// Chat step will fail (no LLM config), but messages should be read
		_ = plan.assertRun(t, ir.Failed)

		// Messages were read from handler (verified by no panic/error)
	})

	t.Run("SetupChatMessagesReadError", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		handler.readErr = fmt.Errorf("read error")

		r := setupRunner(t, withMessagesHandler(handler))

		plan := r.newPlan(t,
			successStep("step1"),
			chatStep("chat1", "step1"),
		)
		// Should handle read error gracefully (logs warning, continues)
		_ = plan.assertRun(t, ir.Failed)
	})

	t.Run("SetupChatMessagesDeduplicatesSystem", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		// Multiple system messages from different dependencies
		handler.messages["step1"] = []ir.LLMMessage{
			{Role: ir.LLMRoleSystem, Content: "first system"},
			{Role: ir.LLMRoleUser, Content: "msg1"},
		}
		handler.messages["step2"] = []ir.LLMMessage{
			{Role: ir.LLMRoleSystem, Content: "second system"},
			{Role: ir.LLMRoleUser, Content: "msg2"},
		}

		r := setupRunner(t, withMessagesHandler(handler))

		plan := r.newPlan(t,
			successStep("step1"),
			successStep("step2"),
			chatStep("chat1", "step1", "step2"),
		)
		// Chat step will fail, but deduplication logic is exercised
		_ = plan.assertRun(t, ir.Failed)
	})

	t.Run("SaveChatMessagesOnSuccess", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		r := setupRunner(t, withMessagesHandler(handler))

		plan := r.newPlan(t, newStep("mock1", withExecutorType(chat.MockExecutorType)))
		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "mock1", ir.NodeSucceeded)

		assert.Equal(t, 1, handler.writeCalls)
		assert.NotEmpty(t, handler.messages["mock1"])
	})

	t.Run("SaveChatMessagesWriteError", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		handler.writeErr = fmt.Errorf("write error")

		r := setupRunner(t, withMessagesHandler(handler))

		plan := r.newPlan(t, newStep("mock1", withExecutorType(chat.MockExecutorType)))
		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "mock1", ir.NodeSucceeded)
	})

	t.Run("SaveChatMessagesWithInheritedContext", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		handler.messages["step1"] = []ir.LLMMessage{
			{Role: ir.LLMRoleSystem, Content: "be helpful"},
		}

		r := setupRunner(t, withMessagesHandler(handler))

		plan := r.newPlan(t,
			successStep("step1"),
			newStep("mock1", withDepends("step1"), withExecutorType(chat.MockExecutorType)),
		)
		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "mock1", ir.NodeSucceeded)

		assert.Equal(t, 1, handler.writeCalls)
	})

	t.Run("SaveChatMessagesNoMessages", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		r := setupRunner(t, withMessagesHandler(handler))

		plan := r.newPlan(t, newStep("empty1", withExecutorType(chat.MockEmptyExecutorType)))
		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "empty1", ir.NodeSucceeded)

		assert.Equal(t, 0, handler.writeCalls)
	})

}

// A turn of a chat step continues the step's stored messages and leaves the
// step waiting. So does a message whose turn cannot read or save them, with the
// error and without a change of the messages.
func TestRunner_ChatStep(t *testing.T) {
	t.Parallel()

	earlier := []ir.LLMMessage{
		{Role: ir.LLMRoleUser, Content: "Propose a plan."},
		{Role: ir.LLMRoleAssistant, Content: "Plan A."},
	}
	message := &ir.ChatMessage{Content: "Take plan B."}
	answered := func(prompt string) []ir.LLMMessage {
		return append(slices.Clone(earlier),
			ir.LLMMessage{Role: ir.LLMRoleUser, Content: prompt},
			ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: "test response"},
		)
	}
	for _, tc := range []struct {
		name         string
		message      *ir.ChatMessage
		readErr      error
		readFailures int
		retries      int
		writeErr     error
		failure      string
		stored       []ir.LLMMessage
	}{
		// A message turn answers the message after the earlier messages.
		{name: "message", message: message, stored: answered("Take plan B.")},
		// A retry with no message runs the prompt again in the conversation.
		{name: "retry", stored: answered("test message")},
		{name: "read error", message: message, readErr: errors.New("read"), failure: "read", stored: earlier},
		// A retry of the turn reads the earlier messages again.
		{name: "read error retried", message: message, readFailures: 1, retries: 1, stored: answered("Take plan B.")},
		{name: "write error", message: message, writeErr: errors.New("write"), failure: "write", stored: earlier},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			handler := newMockMessagesHandler()
			handler.messages["plan"] = earlier
			handler.readErr, handler.readFailures, handler.writeErr = tc.readErr, tc.readFailures, tc.writeErr
			r := setupRunner(t, withMessagesHandler(handler))

			step := newStep("plan", withExecutorType(chat.MockExecutorType), withRetryPolicy(tc.retries, 0))
			step.Chat = true
			plan := r.newPlan(t, step, successStep("after", "plan"))
			node := plan.GetNodeByName("plan")
			node.SetChat(&ir.NodeChat{Message: tc.message})

			result := plan.assertRun(t, ir.Waiting)
			result.assertNodeStatus(t, "plan", ir.NodeWaiting)
			result.assertNodeStatus(t, "after", ir.NodeNotStarted)
			state := node.State()
			assert.Nil(t, state.Chat.PendingMessage())
			if tc.failure == "" {
				require.NoError(t, state.Error)
			} else {
				require.ErrorContains(t, state.Error, tc.failure)
			}
			assert.Equal(t, tc.stored, handler.messages["plan"])
		})
	}
}

// acpTurn stands for the agent of the step "plan". run decides the outcome of
// a turn, and promptSeen tells that the agent may have seen its prompt.
type acpTurn struct {
	run        func(ctx context.Context, stdout io.Writer) error
	promptSeen bool
	stdout     io.Writer
	turns      int
	// personRetries tells that a person asked for the last turn as a retry.
	personRetries bool
	// maskSecrets masks the values that the turn registers while it runs.
	maskSecrets func(values ...string)
}

func (a *acpTurn) Executor(_ context.Context, step ir.Step) (runtimeexec.Executor, bool) {
	return a, step.Name == "plan"
}
func (a *acpTurn) SetStdout(out io.Writer) { a.stdout = out }
func (a *acpTurn) SetStderr(io.Writer)     {}
func (a *acpTurn) Kill(os.Signal) error    { return nil }
func (a *acpTurn) Unsettled() bool         { return a.promptSeen }
func (a *acpTurn) SetSecretMasker(mask func(values ...string)) {
	a.maskSecrets = mask
}
func (a *acpTurn) Run(ctx context.Context) error {
	a.turns++
	a.personRetries = runtime.GetDAGContext(ctx).PersonRetries
	return a.run(ctx, a.stdout)
}

// newACPChatPlan returns a plan whose chat step "plan" runs the turns of turn
// with two retries, and whose step "after" depends on it.
func newACPChatPlan(t *testing.T, turn *acpTurn, opts ...stepOption) planHelper {
	t.Helper()

	r := setupRunner(t, func(cfg *runtime.Config) { cfg.ExecutorOverride = turn })
	step := newStep("plan", append(opts, withRetryPolicy(2, 0))...)
	step.Chat, step.Output = true, "RESULT"
	step.ExecutorConfig = ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "agent"}}
	plan := r.newPlan(t, step, successStep("after", "plan"))
	plan.harnesses = ir.HarnessDefinitions{"agent": {Protocol: ir.HarnessProtocolACP, Binary: "agent"}}
	return plan
}

// The retry policy runs a failed turn again, unless the agent may have seen its
// prompt. A turn that still fails leaves the chat waiting with the error and the
// result of the last reply when it answers a person, or when the agent may have
// seen its prompt. Any other first turn fails its step.
func TestRunner_ChatFailedTurn(t *testing.T) {
	t.Parallel()

	message := &ir.ChatMessage{Content: "Take plan B."}
	reply := &ir.ChatReply{Stdout: "reply.out", Stderr: "reply.err"}
	for _, tc := range []struct {
		name           string
		chat           *ir.NodeChat
		pushedBack     bool
		previousStdout string
		promptSeen     bool
		turns          int
		waits          bool
	}{
		{name: "message", chat: &ir.NodeChat{Message: message, Reply: reply}, turns: 3, waits: true},
		{name: "message that the agent may have seen", chat: &ir.NodeChat{Message: message, Reply: reply}, promptSeen: true, turns: 1, waits: true},
		{name: "message before any reply", chat: &ir.NodeChat{Message: message}, turns: 3, waits: true},
		{name: "push-back", pushedBack: true, previousStdout: "before.out", turns: 3, waits: true},
		{name: "first turn", turns: 3, waits: false},
		{name: "first turn after a push-back of an earlier step", pushedBack: true, turns: 3, waits: false},
		{name: "first turn that the agent may have seen", promptSeen: true, turns: 1, waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			turn := &acpTurn{promptSeen: tc.promptSeen, run: func(_ context.Context, stdout io.Writer) error {
				_, _ = io.WriteString(stdout, "half of a reply")
				return errors.New("the agent failed")
			}}
			plan := newACPChatPlan(t, turn)
			node := plan.GetNodeByName("plan")
			node.SetChat(tc.chat)
			if tc.pushedBack {
				node.SetApprovalIteration(1)
				node.SetPushBackPreviousStdout(tc.previousStdout)
			}
			replied := tc.chat != nil && tc.chat.Reply != nil
			if replied {
				node.SetOutputValue(new("earlier"))
			}

			if !tc.waits {
				plan.assertRun(t, ir.Failed).assertNodeStatus(t, "plan", ir.NodeFailed)
				assert.Equal(t, tc.turns, turn.turns)
				return
			}
			result := plan.assertRun(t, ir.Waiting)
			result.assertNodeStatus(t, "plan", ir.NodeWaiting)
			result.assertNodeStatus(t, "after", ir.NodeNotStarted)
			assert.Equal(t, tc.turns, turn.turns)
			state := node.State()
			require.ErrorContains(t, state.Error, "the agent failed")
			if !replied {
				assert.Equal(t, &ir.NodeChat{}, state.Chat)
				assert.Nil(t, state.OutputValue)
				return
			}
			assert.Equal(t, &ir.NodeChat{Reply: reply}, state.Chat)
			require.NotNil(t, state.OutputValue)
			assert.Equal(t, "earlier", *state.OutputValue)
			// The variable of the output is kept with its value.
			require.NotNil(t, state.OutputVariables)
			value, _ := state.OutputVariables.Load("RESULT")
			assert.Equal(t, "RESULT=earlier", value)
		})
	}
}

// A turn that exceeds the time limit of its step is a failed turn like any
// other: the run does not fail.
func TestRunner_ChatTimeoutWaits(t *testing.T) {
	t.Parallel()

	turn := &acpTurn{promptSeen: true, run: func(ctx context.Context, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	r := setupRunner(t, func(cfg *runtime.Config) { cfg.ExecutorOverride = turn })
	step := newStep("plan")
	step.Chat, step.Timeout = true, 50*time.Millisecond
	step.ExecutorConfig = ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "agent"}}
	plan := r.newPlan(t, step)
	plan.harnesses = ir.HarnessDefinitions{"agent": {Protocol: ir.HarnessProtocolACP, Binary: "agent"}}

	plan.assertRun(t, ir.Waiting).assertNodeStatus(t, "plan", ir.NodeWaiting)
	require.ErrorContains(t, plan.GetNodeByName("plan").State().Error, "step timed out")
}

// A time limit inside the turn, such as that of a connection, is no time limit
// of the step or the run: the turn failed, and the chat waits.
func TestRunner_ChatConnectionTimeoutWaits(t *testing.T) {
	t.Parallel()

	turn := &acpTurn{run: func(context.Context, io.Writer) error {
		return fmt.Errorf("connect to the agent: %w", context.DeadlineExceeded)
	}}
	plan := newACPChatPlan(t, turn)
	node := plan.GetNodeByName("plan")
	reply := &ir.ChatReply{Stdout: "reply.out"}
	node.SetChat(&ir.NodeChat{Message: &ir.ChatMessage{Content: "Take plan B."}, Reply: reply})

	plan.assertRun(t, ir.Waiting).assertNodeStatus(t, "plan", ir.NodeWaiting)
	require.ErrorContains(t, node.State().Error, "connect to the agent")
	assert.Equal(t, &ir.NodeChat{Reply: reply}, node.State().Chat)
}

// A message whose turn cannot start is a failed turn too: the chat waits with
// the result of its last reply.
func TestRunner_ChatTurnCannotStart(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	for _, tc := range []struct {
		name string
		opt  stepOption
		want string
	}{
		{"stdout", withStdout(filepath.Join(file, "out")), "failed to setup stdout file"},
		{"precondition", withPrecondition(&ir.Condition{Eval: "x"}), "expected is required when eval is set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			turn := &acpTurn{run: func(context.Context, io.Writer) error { return nil }}
			r := setupRunner(t, func(cfg *runtime.Config) { cfg.ExecutorOverride = turn })
			step := newStep("plan", tc.opt, withOutput("RESULT"))
			step.Chat = true
			step.ExecutorConfig = ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "agent"}}
			plan := r.newPlan(t, step)
			plan.harnesses = ir.HarnessDefinitions{"agent": {Protocol: ir.HarnessProtocolACP, Binary: "agent"}}
			node := plan.GetNodeByName("plan")
			node.SetChat(&ir.NodeChat{Message: &ir.ChatMessage{Content: "Take plan B."}, Reply: &ir.ChatReply{Stdout: "reply.out"}})
			node.SetOutputValue(new("earlier"))

			plan.assertRun(t, ir.Waiting).assertNodeStatus(t, "plan", ir.NodeWaiting)
			assert.Zero(t, turn.turns)
			state := node.State()
			require.ErrorContains(t, state.Error, tc.want)
			assert.Equal(t, &ir.NodeChat{Reply: &ir.ChatReply{Stdout: "reply.out"}}, state.Chat)
			value, _ := state.OutputVariables.Load("RESULT")
			assert.Equal(t, "RESULT=earlier", value)
		})
	}
}

// A step whose log cannot be saved fails after its agent answered. That failure
// is unsettled too, so that no automatic retry sends the prompt again. Not
// parallel, since it turns on syncs for the whole process.
func TestRunner_ACPLogFailureUnsettled(t *testing.T) {
	fileutil.OnSyncDirForTest(t, func(string) error { return nil })
	followUp := &ir.NodeChat{Message: &ir.ChatMessage{Content: "more"}, Reply: &ir.ChatReply{Stdout: "reply.out"}}
	for _, tc := range []struct {
		name   string
		chat   bool
		state  *ir.NodeChat
		run    ir.Status
		status ir.NodeStatus
	}{
		{"chat", true, nil, ir.Waiting, ir.NodeWaiting},
		{"chat with a reply", true, followUp, ir.Waiting, ir.NodeWaiting},
		{"conversation", false, nil, ir.Failed, ir.NodeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var node *runtime.Node
			turn := &acpTurn{promptSeen: true, run: func(context.Context, io.Writer) error { return node.CloseStdoutFile() }}
			plan := newACPChatPlan(t, turn)
			node = plan.GetNodeByName("plan")
			step := node.Step()
			step.Chat = tc.chat
			node.SetStep(step)
			if tc.state != nil {
				node.SetChat(tc.state)
				node.SetOutputValue(new("earlier"))
			}

			plan.assertRun(t, tc.run).assertNodeStatus(t, "plan", tc.status)
			assert.Equal(t, 1, turn.turns)
			state := node.State()
			assert.True(t, state.Unsettled)
			if tc.state != nil {
				// The chat keeps the reply whose log it has.
				assert.Equal(t, &ir.NodeChat{Reply: tc.state.Reply}, state.Chat)
				require.NotNil(t, state.OutputValue)
				assert.Equal(t, "earlier", *state.OutputValue)
			}
		})
	}
}

// A person who runs an unsettled step again while its run is still running
// decides to send its prompt again.
func TestRunner_RerunUnsettledStep(t *testing.T) {
	t.Parallel()

	turn := &acpTurn{promptSeen: true}
	turn.run = func(context.Context, io.Writer) error {
		if turn.personRetries {
			return nil
		}
		return errors.New("the agent failed")
	}
	executorType, other := registerClosingExecutor(t)
	close(other.release)
	r := setupRunner(t, withTimeout(time.Minute), func(cfg *runtime.Config) { cfg.ExecutorOverride = turn })
	plan := r.newPlan(t, newStep("plan"), newStep("other", withExecutorType(executorType)))
	go func() {
		defer close(other.finish)
		<-other.running
		assert.Eventually(t, func() bool { return failureOf(plan.Plan, "plan") != "" }, 10*time.Second, 5*time.Millisecond)
		assert.Empty(t, r.rerun(r.Context, plan.Plan, "plan", failureOf(plan.Plan, "plan")).Reason)
		assert.Eventually(t, func() bool { return plan.GetNodeByName("plan").Status().IsDone() }, 10*time.Second, 5*time.Millisecond)
	}()

	plan.assertRun(t, ir.Succeeded).assertNodeStatus(t, "plan", ir.NodeSucceeded)
	assert.True(t, turn.personRetries)
}

// The ID of a session, which its turn learns while it runs, is masked in the
// log of the step, also in a run without secrets.
func TestRunner_ACPSessionMaskedInLog(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		edit func(*ir.Step)
		want ir.Status
	}{
		{"chat", func(step *ir.Step) { step.Chat = true }, ir.Waiting},
		{"conversation", func(step *ir.Step) { step.Conversation = "main" }, ir.Succeeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			turn := &acpTurn{}
			turn.run = func(_ context.Context, stdout io.Writer) error {
				turn.maskSecrets("session-1")
				_, err := io.WriteString(stdout, "reply in session-1")
				return err
			}
			r := setupRunner(t, func(cfg *runtime.Config) { cfg.ExecutorOverride = turn })
			step := newStep("plan")
			tc.edit(&step)
			step.ExecutorConfig = ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "agent"}}
			plan := r.newPlan(t, step)
			plan.harnesses = ir.HarnessDefinitions{"agent": {Protocol: ir.HarnessProtocolACP, Binary: "agent"}}

			plan.assertRun(t, tc.want)
			log, err := os.ReadFile(plan.GetNodeByName("plan").GetStdout())
			require.NoError(t, err)
			assert.Contains(t, string(log), "reply in ")
			assert.NotContains(t, string(log), "session-1")
		})
	}
}

// The outputs of the last reply stay in the node while each attempt of the next
// turn runs, so a snapshot taken then, or a crash, keeps them. A reply replaces
// them whole.
func TestRunner_ChatReplyReplacesOutputs(t *testing.T) {
	t.Parallel()

	var plan planHelper
	turn := &acpTurn{}
	turn.run = func(_ context.Context, stdout io.Writer) error {
		if value := plan.GetNodeByName("plan").State().OutputValue; assert.NotNil(t, value) {
			assert.Equal(t, "earlier", *value)
		}
		if turn.turns == 1 {
			_, _ = io.WriteString(stdout, "half of a reply")
			return errors.New("the agent failed")
		}
		_, err := io.WriteString(stdout, "later")
		return err
	}
	plan = newACPChatPlan(t, turn)
	node := plan.GetNodeByName("plan")
	node.SetChat(&ir.NodeChat{Message: &ir.ChatMessage{Content: "Take plan B."}})
	node.SetOutputValue(new("earlier"))

	plan.assertRun(t, ir.Waiting)
	state := node.State()
	assert.Equal(t, &ir.NodeChat{Reply: &ir.ChatReply{Stdout: state.Stdout, Stderr: state.Stderr}}, state.Chat)
	require.NotNil(t, state.OutputValue)
	assert.Equal(t, "later", *state.OutputValue)
}

// A run that ends while a failed turn waits for its retry ends the step with the
// outputs of the last reply.
func TestRunner_ChatEndedInBackoffKeepsOutputs(t *testing.T) {
	t.Parallel()

	turn := &acpTurn{run: func(_ context.Context, stdout io.Writer) error {
		_, _ = io.WriteString(stdout, "half of a reply")
		return errors.New("the agent failed")
	}}
	plan := newACPChatPlan(t, turn)
	node := plan.GetNodeByName("plan")
	step := node.Step()
	step.RetryPolicy.Interval = time.Minute
	node.SetStep(step)
	node.SetChat(&ir.NodeChat{Message: &ir.ChatMessage{Content: "Take plan B."}, Reply: &ir.ChatReply{Stdout: "reply.out"}})
	node.SetOutputValue(new("earlier"))

	_, err := runWithDeadline(t, plan.testHelper, plan, 200*time.Millisecond)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	state := node.State()
	assert.Equal(t, 1, turn.turns)
	assert.Equal(t, ir.NodeAborted, state.Status)
	assert.NotNil(t, state.Chat.PendingMessage())
	require.NotNil(t, state.OutputValue)
	assert.Equal(t, "earlier", *state.OutputValue)
}

// A run that was stopped while a chat waited waits for the same message after a
// retry, as the last turn left it. The agent does not get a prompt that it
// answered.
func TestRunner_ChatRetryWaitsAgain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		chat *ir.NodeChat
		err  error
	}{
		{name: "reply"},
		{
			name: "failed message",
			chat: &ir.NodeChat{Message: &ir.ChatMessage{Content: "Take plan B."}, Reply: &ir.ChatReply{Stdout: "reply.out"}},
			err:  errors.New("the agent is gone"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			turn := &acpTurn{run: func(_ context.Context, stdout io.Writer) error {
				_, _ = io.WriteString(stdout, "answer")
				return tc.err
			}}
			plan := newACPChatPlan(t, turn)
			node, after := plan.GetNodeByName("plan"), plan.GetNodeByName("after")
			node.SetChat(tc.chat)
			plan.assertRun(t, ir.Waiting)
			waiting, turns := node.State(), turn.turns
			node.Cancel()

			dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{node.Step(), after.Step()}}
			retry, err := runtime.CreateRetryPlan(context.Background(), dag, node, after)
			require.NoError(t, err)
			plan.Plan = retry
			plan.runner = setupRunner(t, func(cfg *runtime.Config) { cfg.ExecutorOverride = turn }).runner

			plan.assertRun(t, ir.Waiting).assertNodeStatus(t, "after", ir.NodeNotStarted)
			assert.Equal(t, turns, turn.turns)
			assert.Equal(t, waiting, retry.GetNodeByName("plan").State())
		})
	}
}

// A stop during a turn ends the step with the outputs of the last reply. A
// retry of the run, whose turn the agent refuses, leaves the chat waiting with
// the same outputs.
func TestRunner_ChatStoppedTurnKeepsOutputs(t *testing.T) {
	t.Parallel()

	var plan planHelper
	turn := &acpTurn{promptSeen: true, run: func(_ context.Context, stdout io.Writer) error {
		_, _ = io.WriteString(stdout, "half of a reply")
		plan.runner.Cancel(plan.Plan)
		return context.Canceled
	}}
	plan = newACPChatPlan(t, turn)
	node := plan.GetNodeByName("plan")
	node.SetChat(&ir.NodeChat{Message: &ir.ChatMessage{Content: "Take plan B."}, Reply: &ir.ChatReply{Stdout: "reply.out"}})
	node.SetOutputValue(new("earlier"))

	plan.assertRun(t, ir.Aborted).assertNodeStatus(t, "plan", ir.NodeAborted)
	dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{node.Step(), plan.GetNodeByName("after").Step()}}
	retry, err := runtime.CreateRetryPlan(context.Background(), dag, node, plan.GetNodeByName("after"))
	require.NoError(t, err)
	assert.NotNil(t, retry.GetNodeByName("plan").State().Chat.PendingMessage())

	again := newACPChatPlan(t, &acpTurn{promptSeen: true, run: func(context.Context, io.Writer) error {
		return errors.New("refused")
	}})
	again.Plan = retry
	again.assertRun(t, ir.Waiting)
	state := retry.GetNodeByName("plan").State()
	assert.Equal(t, &ir.NodeChat{Reply: &ir.ChatReply{Stdout: "reply.out"}}, state.Chat)
	require.NotNil(t, state.OutputValue)
	assert.Equal(t, "earlier", *state.OutputValue)
	value, _ := state.OutputVariables.Load("RESULT")
	assert.Equal(t, "RESULT=earlier", value)
}

// A turn of an ask_user step that asks leaves the step waiting for the
// answer. A turn that asks nothing ends the conversation: the step succeeds,
// or waits for its approval with its conversation ended.
func TestRunner_AskUserStep(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		message  string
		approval bool
		run      ir.Status
		status   ir.NodeStatus
		after    ir.NodeStatus
		ended    bool
	}{
		{name: "asks", message: chat.MockAskPrompt, run: ir.Waiting, status: ir.NodeWaiting, after: ir.NodeNotStarted},
		{name: "no question", message: "Use plan B.", run: ir.Succeeded, status: ir.NodeSucceeded, after: ir.NodeSucceeded, ended: true},
		{name: "no question with approval", message: "Use plan B.", approval: true, run: ir.Waiting, status: ir.NodeWaiting, after: ir.NodeNotStarted, ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := setupRunner(t, withMessagesHandler(newMockMessagesHandler()))
			step := newStep("plan", withExecutorType(chat.MockExecutorType))
			step.AskUser = true
			if tc.approval {
				step.Approval = &ir.ApprovalConfig{}
			}
			plan := r.newPlan(t, step, successStep("after", "plan"))
			node := plan.GetNodeByName("plan")
			node.SetChat(&ir.NodeChat{Message: &ir.ChatMessage{Content: tc.message}})

			result := plan.assertRun(t, tc.run)
			result.assertNodeStatus(t, "plan", tc.status)
			result.assertNodeStatus(t, "after", tc.after)
			state := node.State()
			assert.Nil(t, state.Chat.PendingMessage(), "the turn answered the message")
			assert.Equal(t, tc.ended, state.Chat.Ended())
		})
	}
}

// The last turn of an ask_user step asks nothing, but its log cannot be saved.
// That turn failed, so the conversation waits with its last reply and does not
// end. Not parallel, since it turns on syncs for the whole process.
func TestRunner_AskUserLogFailure(t *testing.T) {
	fileutil.OnSyncDirForTest(t, func(string) error { return nil })
	var node *runtime.Node
	turn := &acpTurn{run: func(context.Context, io.Writer) error { return node.CloseStdoutFile() }}
	r := setupRunner(t, func(cfg *runtime.Config) { cfg.ExecutorOverride = turn })
	step := newStep("plan")
	step.AskUser = true
	plan := r.newPlan(t, step)
	node = plan.GetNodeByName("plan")
	reply := &ir.ChatReply{Stdout: "reply.out"}
	node.SetChat(&ir.NodeChat{Message: &ir.ChatMessage{Content: "Use plan B."}, Reply: reply})

	plan.assertRun(t, ir.Waiting).assertNodeStatus(t, "plan", ir.NodeWaiting)
	require.Error(t, node.State().Error)
	assert.Equal(t, &ir.NodeChat{Reply: reply}, node.State().Chat)
}

// continue_on.mark_success does not promote a first turn whose messages were
// not saved: the step fails.
func TestRunner_ChatStepMarkSuccess(t *testing.T) {
	t.Parallel()

	handler := newMockMessagesHandler()
	handler.writeErr = errors.New("write")
	r := setupRunner(t, withMessagesHandler(handler))

	step := newStep("plan", withExecutorType(chat.MockExecutorType),
		withContinueOn(ir.ContinueOn{Failure: true, MarkSuccess: true}))
	step.Chat = true
	plan := r.newPlan(t, step)

	plan.assertRun(t, ir.Failed).assertNodeStatus(t, "plan", ir.NodeFailed)
}

// A retry of a chat step keeps the message that its failed turn answered.
func TestRetryKeepsChatMessage(t *testing.T) {
	t.Parallel()

	step := newStep("plan", withExecutorType(chat.MockExecutorType))
	step.Chat = true
	dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{step}}
	message := &ir.ChatMessage{Content: "Take plan B.", By: "alice"}

	plan, err := runtime.CreateRetryPlan(context.Background(), dag, runtime.NewNode(step, runtime.NodeState{
		Status: ir.NodeFailed,
		Chat:   &ir.NodeChat{Message: message},
	}))
	require.NoError(t, err)

	node := plan.GetNodeByName("plan")
	assert.Equal(t, ir.NodeNotStarted, node.State().Status)
	assert.Equal(t, message, node.State().Chat.PendingMessage())
}

// A retry of a turn that answers a message keeps the last reply of the chat with
// its outputs, or that it has none, so that the chat ends as before if the retry
// fails too.
func TestRetryKeepsLastReply(t *testing.T) {
	t.Parallel()

	step := newStep("plan", withExecutorType(chat.MockExecutorType))
	step.Chat = true
	dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{step}}
	message := &ir.ChatMessage{Content: "Take plan B."}
	for _, tc := range []struct {
		name string
		chat *ir.NodeChat
	}{
		{"message", &ir.NodeChat{Message: message, Reply: &ir.ChatReply{Stdout: "reply.out"}}},
		{"message before any reply", &ir.NodeChat{Message: message}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			state := runtime.NodeState{Status: ir.NodeAborted, Chat: tc.chat, OutputValue: new("earlier")}
			plan, err := runtime.CreateRetryPlan(context.Background(), dag, runtime.NewNode(step, state))
			require.NoError(t, err)

			got := plan.GetNodeByName("plan").State()
			assert.Equal(t, ir.NodeNotStarted, got.Status)
			assert.Equal(t, tc.chat, got.Chat)
			assert.Equal(t, tc.chat.Reply != nil, got.OutputValue != nil)
		})
	}
}

// A chat that waited for a message when its run was stopped has no turn to run
// again. A retry of the run or of the step opens the wait again and changes
// nothing else. A retry of an earlier step starts the chat over.
func TestRetryReopensWaitingChat(t *testing.T) {
	t.Parallel()

	step := newStep("plan", withDepends("prepare"), withExecutorType(chat.MockExecutorType))
	step.Chat = true
	prepare := successStep("prepare")
	dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{prepare, step}}
	for _, tc := range []struct {
		name string
		chat *ir.NodeChat
		err  error
	}{
		{"reply", &ir.NodeChat{Reply: &ir.ChatReply{Stdout: "reply.out"}}, nil},
		{"failed message", &ir.NodeChat{Reply: &ir.ChatReply{Stdout: "reply.out"}}, errors.New("the agent failed")},
		{"failed first turn", &ir.NodeChat{}, errors.New("the agent failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stopped := runtime.NodeState{Status: ir.NodeAborted, Stdout: "turn.out", Error: tc.err, Chat: tc.chat, OutputValue: new("earlier")}
			nodes := func() []*runtime.Node {
				return []*runtime.Node{runtime.NewNode(prepare, runtime.NodeState{Status: ir.NodeSucceeded}), runtime.NewNode(step, stopped)}
			}
			waiting := stopped
			waiting.Status = ir.NodeWaiting

			plan, err := runtime.CreateRetryPlan(context.Background(), dag, nodes()...)
			require.NoError(t, err)
			assert.Equal(t, waiting, plan.GetNodeByName("plan").State())

			plan, err = runtime.CreateStepRetryPlan(dag, nodes(), "plan")
			require.NoError(t, err)
			assert.Equal(t, waiting, plan.GetNodeByName("plan").State())

			plan, err = runtime.CreateStepRetryPlanWithOptions(dag, nodes(), "prepare", runtime.StepRetryPlanOptions{IncludeDownstream: true})
			require.NoError(t, err)
			restarted := plan.GetNodeByName("plan").State()
			assert.Equal(t, ir.NodeNotStarted, restarted.Status)
			assert.Nil(t, restarted.Chat)
			assert.Nil(t, restarted.OutputValue)
		})
	}
}

func TestSetupPushBackConversation(t *testing.T) {
	t.Parallel()

	t.Run("LoadsOwnMessagesForPushedBackChatStep", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		handler.messages["chat1"] = []ir.LLMMessage{
			{Role: ir.LLMRoleSystem, Content: "be concise"},
			{Role: ir.LLMRoleUser, Content: "original prompt"},
			{Role: ir.LLMRoleAssistant, Content: "previous response"},
		}
		handler.messages["dep1"] = []ir.LLMMessage{
			{Role: ir.LLMRoleUser, Content: "dep message"},
		}

		r := setupRunner(t, withMessagesHandler(handler))

		step := newStep("chat1",
			withExecutorType(ir.ExecutorTypeChat),
			withDepends("dep1"),
			withApproval(&ir.ApprovalConfig{
				Prompt: "review this",
				Input:  []string{"FEEDBACK"},
			}),
		)

		plan := r.newPlan(t, successStep("dep1"), step)
		node := plan.GetNodeByName("chat1")
		require.NotNil(t, node)
		node.SetApprovalIteration(1)

		ctx := context.Background()
		r.runner.SetupChatMessages(ctx, node)
		msgs := node.GetChatMessages()
		require.Len(t, msgs, 1)
		assert.Equal(t, "dep message", msgs[0].Content)

		require.NoError(t, r.runner.SetupPushBackConversation(ctx, node))
		msgs = node.GetChatMessages()
		require.Len(t, msgs, 3)
		assert.Equal(t, "be concise", msgs[0].Content)
		assert.Equal(t, "original prompt", msgs[1].Content)
		assert.Equal(t, "previous response", msgs[2].Content)
	})

	t.Run("NoOpForFirstExecution", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		handler.messages["chat1"] = []ir.LLMMessage{
			{Role: ir.LLMRoleUser, Content: "should not load"},
		}

		r := setupRunner(t, withMessagesHandler(handler))

		step := newStep("chat1",
			withExecutorType(ir.ExecutorTypeChat),
			withApproval(&ir.ApprovalConfig{}),
		)

		plan := r.newPlan(t, step)
		node := plan.GetNodeByName("chat1")
		// ApprovalIteration is 0 (default) — no push-back

		ctx := context.Background()
		require.NoError(t, r.runner.SetupPushBackConversation(ctx, node))

		// Should not load any messages.
		msgs := node.GetChatMessages()
		assert.Empty(t, msgs)
	})

	t.Run("NoOpForNonLLMStep", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		handler.messages["cmd1"] = []ir.LLMMessage{
			{Role: ir.LLMRoleUser, Content: "should not load"},
		}

		r := setupRunner(t, withMessagesHandler(handler))

		step := newStep("cmd1",
			withCommand("echo hello"),
			withApproval(&ir.ApprovalConfig{}),
		)

		plan := r.newPlan(t, step)
		node := plan.GetNodeByName("cmd1")
		node.SetApprovalIteration(1)

		ctx := context.Background()
		require.NoError(t, r.runner.SetupPushBackConversation(ctx, node))

		msgs := node.GetChatMessages()
		assert.Empty(t, msgs)
	})

	t.Run("LoadsOwnMessagesForPushedBackChatStepWithoutApprovalConfig", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		handler.messages["chat1"] = []ir.LLMMessage{
			{Role: ir.LLMRoleUser, Content: "previous prompt"},
			{Role: ir.LLMRoleAssistant, Content: "previous response"},
		}

		r := setupRunner(t, withMessagesHandler(handler))

		step := newStep("chat1",
			withExecutorType(ir.ExecutorTypeChat),
		)

		plan := r.newPlan(t, step)
		node := plan.GetNodeByName("chat1")
		node.SetApprovalIteration(1)

		ctx := context.Background()
		require.NoError(t, r.runner.SetupPushBackConversation(ctx, node))

		msgs := node.GetChatMessages()
		require.Len(t, msgs, 2)
		assert.Equal(t, "previous prompt", msgs[0].Content)
		assert.Equal(t, "previous response", msgs[1].Content)
	})

	t.Run("GracefulOnReadError", func(t *testing.T) {
		t.Parallel()

		handler := newMockMessagesHandler()
		handler.readErr = fmt.Errorf("storage error")

		r := setupRunner(t, withMessagesHandler(handler))

		step := newStep("chat1",
			withExecutorType(ir.ExecutorTypeChat),
			withApproval(&ir.ApprovalConfig{}),
		)

		plan := r.newPlan(t, step)
		node := plan.GetNodeByName("chat1")
		node.SetApprovalIteration(1)

		ctx := context.Background()
		// Should not panic on read error.
		require.NoError(t, r.runner.SetupPushBackConversation(ctx, node))

		msgs := node.GetChatMessages()
		assert.Empty(t, msgs)
	})
}

func TestPushBackInputsExposeJSONHistoryEnv(t *testing.T) {
	t.Parallel()

	if windowsShellTest() {
		t.Skip("Skipping Unix-specific env assertion on Windows")
	}

	r := setupRunner(t)
	step := newStep("review",
		withScript("printf '%s\\n' \"$FEEDBACK\"\nprintf '%s\\n' \"$DAG_PUSHBACK_ITERATION\"\nprintf '%s\\n' \"$DAG_PUSHBACK_PREVIOUS_STDOUT_FILE\"\nprintf '%s' \"$DAG_PUSHBACK\""),
		withApproval(&ir.ApprovalConfig{
			Input: []string{"FEEDBACK"},
		}),
	)

	plan := r.newPlan(t, step)
	node := plan.GetNodeByName("review")
	require.NotNil(t, node)

	node.SetApprovalIteration(1)
	node.SetPushBackInputs(map[string]string{"FEEDBACK": "needs more detail"})
	node.SetPushBackPreviousStdout("/tmp/review-prev.out")

	result := plan.assertRun(t, ir.Waiting)
	result.assertNodeStatus(t, "review", ir.NodeWaiting)

	output, err := os.ReadFile(result.nodeByName(t, "review").GetStdout())
	require.NoError(t, err)

	lines := strings.SplitN(strings.TrimSpace(string(output)), "\n", 4)
	require.Len(t, lines, 4)
	assert.Equal(t, "needs more detail", lines[0])
	assert.Equal(t, "1", lines[1])
	assert.Equal(t, "/tmp/review-prev.out", lines[2])

	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[3]), &payload))

	assert.Equal(t, float64(1), payload["iteration"])

	inputs, ok := payload["inputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "needs more detail", inputs["FEEDBACK"])

	history, ok := payload["history"].([]any)
	require.True(t, ok)
	require.Len(t, history, 1)

	first, ok := history[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(1), first["iteration"])

	historyInputs, ok := first["inputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "needs more detail", historyInputs["FEEDBACK"])
}

func TestPushBackInputsExposeJSONHistoryEnvForRewoundStep(t *testing.T) {
	t.Parallel()

	if windowsShellTest() {
		t.Skip("Skipping Unix-specific env assertion on Windows")
	}

	r := setupRunner(t)
	step := newStep("prepare",
		withScript("printf '%s\\n' \"$FEEDBACK\"\nprintf '%s' \"$DAG_PUSHBACK\""),
	)

	plan := r.newPlan(t, step)
	node := plan.GetNodeByName("prepare")
	require.NotNil(t, node)

	node.SetApprovalIteration(2)
	node.SetPushBackInputs(map[string]string{"FEEDBACK": "rerun from review"})
	node.SetPushBackHistory([]ir.PushBackEntry{
		{
			Iteration: 1,
			By:        "reviewer-a",
			At:        "2026-04-26T06:10:00Z",
			Inputs:    map[string]string{"FEEDBACK": "first pass"},
		},
		{
			Iteration: 2,
			By:        "reviewer-b",
			At:        "2026-04-26T06:20:00Z",
			Inputs:    map[string]string{"FEEDBACK": "rerun from review"},
		},
	})

	result := plan.assertRun(t, ir.Succeeded)
	result.assertNodeStatus(t, "prepare", ir.NodeSucceeded)

	output, err := os.ReadFile(result.nodeByName(t, "prepare").GetStdout())
	require.NoError(t, err)

	lines := strings.SplitN(strings.TrimSpace(string(output)), "\n", 2)
	require.Len(t, lines, 2)
	assert.Equal(t, "rerun from review", lines[0])

	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &payload))

	assert.Equal(t, float64(2), payload["iteration"])
	assert.Equal(t, "reviewer-b", payload["by"])
	assert.Equal(t, "2026-04-26T06:20:00Z", payload["at"])

	inputs, ok := payload["inputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "rerun from review", inputs["FEEDBACK"])

	history, ok := payload["history"].([]any)
	require.True(t, ok)
	require.Len(t, history, 2)
	second, ok := history[1].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "reviewer-b", second["by"])
	assert.Equal(t, "2026-04-26T06:20:00Z", second["at"])
}

// An approval step's input allowlist limits approval push-back inputs, but
// human-task feedback holds only declared properties and reaches it unchanged.
func TestPushBackEnvScopesApprovalAllowlistBySource(t *testing.T) {
	t.Parallel()

	if windowsShellTest() {
		t.Skip("Skipping Unix-specific env assertion on Windows")
	}

	tests := []struct {
		name      string
		humanTask bool
		want      string
	}{
		{name: "HumanTaskFeedback", humanTask: true, want: "feedback=add tests extra=kept"},
		{name: "ApprovalInputs", want: "feedback= extra="},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := setupRunner(t)
			step := newStep("draft",
				withScript("printf 'feedback=%s extra=%s\\n' \"$feedback\" \"$extra\"\nprintf '%s' \"$DAG_PUSHBACK\""),
				withApproval(&ir.ApprovalConfig{Input: []string{"FEEDBACK"}}),
			)
			plan := r.newPlan(t, step)
			node := plan.GetNodeByName("draft")
			require.NotNil(t, node)

			inputs := map[string]string{"feedback": "add tests", "extra": "kept"}
			node.SetApprovalIteration(1)
			node.SetPushBackInputs(inputs)
			node.SetPushBackHistory([]ir.PushBackEntry{{Iteration: 1, Inputs: inputs, Step: "review", HumanTask: tt.humanTask}})

			result := plan.assertRun(t, ir.Waiting)
			output, err := os.ReadFile(result.nodeByName(t, "draft").GetStdout())
			require.NoError(t, err)
			lines := strings.SplitN(strings.TrimSpace(string(output)), "\n", 2)
			require.Len(t, lines, 2)
			assert.Equal(t, tt.want, lines[0])

			var payload struct {
				Inputs map[string]string `json:"inputs"`
			}
			require.NoError(t, json.Unmarshal([]byte(lines[1]), &payload))
			if tt.humanTask {
				assert.Equal(t, inputs, payload.Inputs)
			} else {
				assert.Empty(t, payload.Inputs)
			}
		})
	}
}

// Feedback with a name that the gate does not declare reaches a step in
// DAG_PUSHBACK alone.
func TestPushBackKeepsUndeclaredInputsOutOfEnv(t *testing.T) {
	t.Parallel()

	if windowsShellTest() {
		t.Skip("Skipping Unix-specific env assertion on Windows")
	}

	r := setupRunner(t)
	step := newStep("draft",
		withScript("printf 'note=%s\n' \"$NOTE\"\nprintf '%s' \"$DAG_PUSHBACK\""),
		withApproval(&ir.ApprovalConfig{}),
	)
	status := &ir.DAGRunStatus{Nodes: []*ir.Node{{Step: step, Status: ir.NodeWaiting}}}
	feedback := map[string]string{"NOTE": "shorter"}
	_, err := dagrun.ApplyPushBack(status, status.Nodes[0], dagrun.PushBack{TargetName: "draft", Inputs: feedback})
	require.NoError(t, err)

	plan := r.newPlan(t, step)
	node := plan.GetNodeByName("draft")
	node.SetApprovalIteration(status.Nodes[0].ApprovalIteration)
	node.SetPushBackInputs(status.Nodes[0].PushBackInputs)
	node.SetPushBackHistory(status.Nodes[0].PushBackHistory)

	result := plan.assertRun(t, ir.Waiting)
	output, err := os.ReadFile(result.nodeByName(t, "draft").GetStdout())
	require.NoError(t, err)
	variable, payload, found := strings.Cut(strings.TrimSpace(string(output)), "\n")
	require.True(t, found)
	assert.Equal(t, "note=", variable)
	var got struct {
		Inputs map[string]string `json:"inputs"`
	}
	require.NoError(t, json.Unmarshal([]byte(payload), &got))
	assert.Equal(t, feedback, got.Inputs)
}

// TestPushBackPreconditionUsesSameEnvAsCommand verifies that rewound steps
// evaluate preconditions with the same push-back env seen by the step command.
func TestPushBackPreconditionUsesSameEnvAsCommand(t *testing.T) {
	t.Parallel()

	if windowsShellTest() {
		t.Skip("Skipping Unix-specific env assertion on Windows")
	}

	r := setupRunner(t)
	step := newStep("prepare",
		withScript(`printf '%s' "$FEEDBACK"`),
		withPrecondition(&ir.Condition{
			Condition: `test -n "$FEEDBACK"`,
		}),
	)

	plan := r.newPlan(t, step)
	node := plan.GetNodeByName("prepare")
	require.NotNil(t, node)

	node.SetApprovalIteration(1)
	node.SetPushBackInputs(map[string]string{"FEEDBACK": "rerun from review"})

	result := plan.assertRun(t, ir.Succeeded)
	result.assertNodeStatus(t, "prepare", ir.NodeSucceeded)

	output, err := os.ReadFile(result.nodeByName(t, "prepare").GetStdout())
	require.NoError(t, err)
	assert.Equal(t, "rerun from review", strings.TrimSpace(string(output)))
}

func TestHumanTask(t *testing.T) {
	t.Parallel()

	t.Run("WaitsWithoutExecutorAfterResolvingPrompt", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("review",
				withEnvVars("SUBJECT=production deployment"),
				withHumanTask(&ir.HumanTaskConfig{Prompt: "Review ${SUBJECT}"}),
			),
			successStep("deploy", "review"),
		)

		result := plan.assertRun(t, ir.Waiting)
		result.assertNodeStatus(t, "review", ir.NodeWaiting)
		result.assertNodeStatus(t, "deploy", ir.NodeNotStarted)
		review := result.nodeByName(t, "review")
		state := review.State()
		assert.Equal(t, "Review production deployment", review.Step().HumanTask.Prompt)
		assert.False(t, state.StartedAt.IsZero())
		assert.True(t, state.FinishedAt.IsZero())
	})

	t.Run("DoesNotOpenWhenPreconditionDoesNotMatch", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		plan := r.newPlan(t,
			newStep("review",
				withHumanTask(&ir.HumanTaskConfig{Prompt: "Review deployment"}),
				withPrecondition(&ir.Condition{Condition: "1", Expected: "0"}),
			),
			successStep("deploy", "review"),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "review", ir.NodeSkipped)
		result.assertNodeStatus(t, "deploy", ir.NodeSkipped)
	})

	t.Run("DryRunCompletesWithoutWaiting", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, func(cfg *runtime.Config) {
			cfg.Dry = true
		})

		plan := r.newPlan(t,
			newStep("review",
				withEnvVars("SUBJECT=production deployment"),
				withHumanTask(&ir.HumanTaskConfig{Prompt: "Review ${SUBJECT}"}),
			),
			successStep("deploy", "review"),
		)

		result := plan.assertRun(t, ir.Succeeded)
		result.assertNodeStatus(t, "review", ir.NodeSucceeded)
		result.assertNodeStatus(t, "deploy", ir.NodeSucceeded)
		assert.Equal(t, "Review production deployment", result.nodeByName(t, "review").Step().HumanTask.Prompt)
	})

	t.Run("RetryMakesCompletionOutputAvailableToDependent", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)
		stepOutputs := `{"window":"night"}`
		review := newStep("review",
			withID("review"),
			withHumanTask(&ir.HumanTaskConfig{Prompt: "Review"}),
		)
		review.Outputs = []ir.StepOutputDeclaration{{Name: "window", Type: ir.StepDeclaredOutputTypeString}}
		deploy := newStep("deploy",
			withDepends("review"),
			withCommand(`echo ${steps.review.outputs.window}`),
		)
		dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{review, deploy}}
		nodes := []*runtime.Node{
			runtime.NewNode(review, runtime.NodeState{Status: ir.NodeSucceeded, StepOutputsValue: &stepOutputs}),
			runtime.NewNode(deploy, runtime.NodeState{Status: ir.NodeNotStarted}),
		}
		plan, err := runtime.CreateRetryPlan(r.Context, dag, nodes...)
		require.NoError(t, err)
		result := (planHelper{testHelper: r, Plan: plan, workDir: t.TempDir()}).assertRun(t, ir.Succeeded)

		output, err := os.ReadFile(result.nodeByName(t, "deploy").GetStdout())
		require.NoError(t, err)
		assert.Equal(t, "night", strings.TrimSpace(string(output)))
		require.NotNil(t, result.nodeByName(t, "review").State().StepOutputsValue)
		assert.JSONEq(t, stepOutputs, *result.nodeByName(t, "review").State().StepOutputsValue)
	})
}

// A retry restores fetch with its token stored masked. A step that resolves
// the token fails instead of running on starred text, but only once its
// preconditions hold, unless a field resolved before them, which a
// precondition can decide on, reads the token.
func TestRetryMaskedOutputs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		use      []stepOption
		wantNode ir.NodeStatus
		wantRead string // the output named in the error; empty when none is read
	}{
		{name: "PublishedOutput", use: []stepOption{withCommand(`echo ${steps.fetch.outputs.token}`)}, wantNode: ir.NodeFailed, wantRead: "token"},
		{name: "UnmaskedPublishedOutput", use: []stepOption{withCommand(`echo ${steps.fetch.outputs.region}`)}, wantNode: ir.NodeSucceeded},
		{name: "EnvNamespace", use: []stepOption{withCommand(`echo ${env.TOKEN}`)}, wantNode: ir.NodeFailed, wantRead: "TOKEN"},
		// The step's env resolves in order, so an entry after the one that
		// defines TOKEN reads the step's own value.
		{
			name:     "OwnEnvShadows",
			use:      []stepOption{withEnvVars("TOKEN=local", "BODY=${TOKEN}"), withCommand(`echo "$BODY $TOKEN"`)},
			wantNode: ir.NodeSucceeded,
		},
		{
			name:     "OwnEnvReadsBeforeShadowing",
			use:      []stepOption{withEnvVars("BODY=${TOKEN}", "TOKEN=local"), withCommand(`echo "$BODY"`)},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		{
			name:     "PreconditionNotMet",
			use:      []stepOption{withCommand(`echo ${env.TOKEN}`), withPrecondition(&ir.Condition{Condition: "run", Expected: "skip"})},
			wantNode: ir.NodeSkipped,
		},
		{
			name: "EnvReadPreconditionNotMet",
			use: []stepOption{
				withEnvVars("LOCAL=${TOKEN}"), withCommand("true"),
				withPrecondition(&ir.Condition{Condition: "${LOCAL}", Expected: "real"}),
			},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// The same read fails every attempt, so it is not retried or
		// repeated, and the step that did not run is not marked successful.
		{
			name:     "RetryPolicy",
			use:      []stepOption{withCommand(`echo ${env.TOKEN}`), withRetryPolicy(3, time.Hour)},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		{
			name:     "RepeatPolicy",
			use:      []stepOption{withCommand(`echo ${env.TOKEN}`), func(step *ir.Step) { step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil }},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		{
			name: "RepeatConditionMarkSuccess",
			use: []stepOption{
				withCommand("true"),
				withContinueOn(ir.ContinueOn{Failure: true, MarkSuccess: true}),
				func(step *ir.Step) {
					step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
					step.RepeatPolicy.Condition = &ir.Condition{Condition: "${TOKEN}", Expected: "real"}
				},
			},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// A repeat condition that reads one fails the step even when the
		// execution failed in setup, before reads were rejected.
		{
			name: "RepeatConditionAfterSetupFailure",
			use: []stepOption{
				withCommand("true"),
				func(step *ir.Step) {
					step.Stdin = "${no_such_step.stdout}"
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.Condition = &ir.Condition{Condition: "${TOKEN}", Expected: "real"}
					step.RepeatPolicy.Limit = 3
				},
			},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		{
			name: "RepeatLimitAfterSetupFailure",
			use: []stepOption{
				withCommand("true"),
				func(step *ir.Step) {
					step.Stdin = "${no_such_step.stdout}"
					step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
					step.RepeatPolicy.Condition = &ir.Condition{Condition: "${TOKEN}", Expected: "real"}
					step.RepeatPolicy.Limit = 1
					step.RepeatPolicy.OnLimit = ir.RepeatOnLimitFail
				},
			},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// Building an executor can use the values, so the read fails the
		// step before an executor is built, here one that does not exist.
		{
			name:     "BeforeExecutorIsBuilt",
			use:      []stepOption{withCommand(`echo ${env.TOKEN}`), withExecutorType("no-such-executor")},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// A step that did not run has no exit code to continue on.
		{
			name:     "ContinueOnExitCode",
			use:      []stepOption{withCommand(`echo ${env.TOKEN}`), withContinueOn(ir.ContinueOn{ExitCode: []int{0, 3}})},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// A human task's precondition decides on the task's env too.
		{
			name: "HumanTaskEnvReadPrecondition",
			use: []stepOption{
				withHumanTask(&ir.HumanTaskConfig{Prompt: "Approve"}), withEnvVars("LOCAL=${TOKEN}"),
				withPrecondition(&ir.Condition{Condition: "${LOCAL}", Expected: "real"}),
			},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// The wait for a service comes before the attempt, and checks no
		// service at an address that holds starred text.
		{
			name:     "WaitForURL",
			use:      []stepOption{withCommand("true"), withWaitFor("http://"+closedAddr(t)+"/?token=${env.TOKEN}", 0)},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// With a script, the command runs directly instead of through the
		// shell.
		{
			name:     "CommandWithScript",
			use:      []stepOption{withCommand("echo ${TOKEN}"), withScript("exit 0")},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// An output field is resolved after the step runs.
		{
			name: "OutputFieldAfterRun",
			use: []stepOption{withCommand("true"), func(step *ir.Step) {
				step.StructuredOutput = map[string]ir.StepOutputEntry{"fwd": {HasValue: true, Value: "${env.TOKEN}"}}
			}},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// A field that fails to parse the mask reports the masked read.
		{
			name:     "UnparsableField",
			use:      []stepOption{withCommand("true"), func(step *ir.Step) { step.RetryPolicy.LimitStr = "${env.TOKEN}" }},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		{
			name:     "MarkSuccess",
			use:      []stepOption{withCommand(`echo ${env.TOKEN}`), withContinueOn(ir.ContinueOn{Failure: true, MarkSuccess: true})},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		// A precondition decides on what it reads, so the step fails
		// whatever it decides.
		{
			name:     "PreconditionReadNotMet",
			use:      []stepOption{withCommand("true"), withPrecondition(&ir.Condition{Condition: "${TOKEN}", Expected: "real"})},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
		{
			name:     "PreconditionRead",
			use:      []stepOption{withCommand("true"), withPrecondition(&ir.Condition{Condition: "${TOKEN}", Expected: "*******"})},
			wantNode: ir.NodeFailed,
			wantRead: "TOKEN",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := setupRunner(t)
			fetch := newStep("fetch", withID("fetch"), withOutput("TOKEN"))
			use := newStep("use", append([]stepOption{withDepends("fetch")}, tc.use...)...)
			dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{fetch, use}}
			plan, err := runtime.CreateRetryPlan(r.Context, dag,
				restoredNode(fetch, "*******", &ir.MaskedOutputs{Variables: []string{"TOKEN"}, Published: []string{"token"}}),
				runtime.NewNode(use, runtime.NodeState{Status: ir.NodeNotStarted}),
			)
			require.NoError(t, err)
			wantRun := ir.Succeeded
			if tc.wantNode == ir.NodeFailed {
				wantRun = ir.Failed
			}
			result := (planHelper{testHelper: r, Plan: plan, workDir: t.TempDir()}).assertRun(t, wantRun)

			result.assertNodeStatus(t, "use", tc.wantNode)
			if tc.wantRead != "" {
				assert.ErrorContains(t, result.nodeByName(t, "use").Error(),
					fmt.Sprintf(`step "use" reads output %q of step "fetch"`, tc.wantRead))
			}
		})
	}
}

// A precondition command that reads a masked output fails the step without
// running, also when the variable is left to the shell.
func TestRetryMaskedOutputPreconditionCommand(t *testing.T) {
	t.Parallel()

	for _, token := range []string{"${TOKEN}", `"${TOKEN}"`, `"$TOKEN"`} {
		t.Run(token, func(t *testing.T) {
			t.Parallel()
			r := setupRunner(t)
			ran := filepath.Join(t.TempDir(), "ran")
			fetch := newStep("fetch", withID("fetch"), withOutput("TOKEN"))
			use := newStep("use", withDepends("fetch"), withCommand("true"),
				withPrecondition(&ir.Condition{Condition: "echo " + token + " > " + ran}))
			dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{fetch, use}}
			plan, err := runtime.CreateRetryPlan(r.Context, dag,
				restoredNode(fetch, "*******", &ir.MaskedOutputs{Variables: []string{"TOKEN"}}),
				runtime.NewNode(use, runtime.NodeState{Status: ir.NodeNotStarted}),
			)
			require.NoError(t, err)
			result := (planHelper{testHelper: r, Plan: plan, workDir: t.TempDir()}).assertRun(t, ir.Failed)
			assert.ErrorContains(t, result.nodeByName(t, "use").Error(), `reads output "TOKEN" of step "fetch"`)
			assert.NoFileExists(t, ran)
		})
	}
}

// The error names the producing step by its name, which retry selects it by,
// though the reference names it by id.
func TestRetryMaskedOutputNamesProducer(t *testing.T) {
	t.Parallel()

	r := setupRunner(t)
	fetch := newStep("Fetch the token", withID("fetch"), withOutput("TOKEN"))
	use := newStep("use", withDepends("Fetch the token"), withCommand(`echo ${steps.fetch.outputs.token}`))
	dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{fetch, use}}
	plan, err := runtime.CreateRetryPlan(r.Context, dag,
		restoredNode(fetch, "*******", &ir.MaskedOutputs{Published: []string{"token"}}),
		runtime.NewNode(use, runtime.NodeState{Status: ir.NodeNotStarted}),
	)
	require.NoError(t, err)
	result := (planHelper{testHelper: r, Plan: plan, workDir: t.TempDir(), steps: dag.Steps}).assertRun(t, ir.Failed)
	assert.ErrorContains(t, result.nodeByName(t, "use").Error(), `reads output "token" of step "Fetch the token"`)
}

// Predecessors' output variables enter scope nearest first, so of two that
// set TOKEN, a step reads the farther one.
func TestRetryMaskedOutputShadowed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		masked   string // the predecessor whose TOKEN is masked
		wantNode ir.NodeStatus
	}{
		{masked: "near", wantNode: ir.NodeSucceeded},
		{masked: "far", wantNode: ir.NodeFailed},
	} {
		t.Run(tc.masked, func(t *testing.T) {
			t.Parallel()
			r := setupRunner(t)
			far := newStep("far", withID("far"), withOutput("TOKEN"))
			near := newStep("near", withID("near"), withDepends("far"), withOutput("TOKEN"))
			use := newStep("use", withDepends("near"), withCommand(`echo ${env.TOKEN}`))
			dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{far, near, use}}
			record := func(name string) *ir.MaskedOutputs {
				if name != tc.masked {
					return nil
				}
				return &ir.MaskedOutputs{Variables: []string{"TOKEN"}}
			}
			plan, err := runtime.CreateRetryPlan(r.Context, dag,
				restoredNode(far, "far", record("far")),
				restoredNode(near, "near", record("near")),
				runtime.NewNode(use, runtime.NodeState{Status: ir.NodeNotStarted}),
			)
			require.NoError(t, err)
			wantRun := ir.Succeeded
			if tc.wantNode == ir.NodeFailed {
				wantRun = ir.Failed
			}
			result := (planHelper{testHelper: r, Plan: plan, workDir: t.TempDir()}).assertRun(t, wantRun)
			result.assertNodeStatus(t, "use", tc.wantNode)
		})
	}
}

// A handler reports on the run, so it reads an output stored masked as it is
// instead of failing the retry.
func TestRetryMaskedOutputInHandler(t *testing.T) {
	t.Parallel()

	r := setupRunner(t, withOnExit(newStep("onExit", withCommand(`echo ${env.TOKEN}`))))
	fetch := newStep("fetch", withID("fetch"), withOutput("TOKEN"))
	dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{fetch}}
	plan, err := runtime.CreateRetryPlan(r.Context, dag,
		restoredNode(fetch, "*******", &ir.MaskedOutputs{Variables: []string{"TOKEN"}}),
	)
	require.NoError(t, err)
	result := (planHelper{testHelper: r, Plan: plan, workDir: t.TempDir()}).assertRun(t, ir.Succeeded)
	result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
}

// restoredNode returns step as a retry restores it: succeeded, with its
// output variable and published outputs, and the record of what masking
// changed.
func restoredNode(step ir.Step, token string, masked *ir.MaskedOutputs) *runtime.Node {
	variables := &collections.SyncMap{}
	variables.Store(step.Output, step.Output+"="+token)
	outputs := fmt.Sprintf(`{"token":%q,"region":"us"}`, token)
	return runtime.NewNode(step, runtime.NodeState{
		Status:           ir.NodeSucceeded,
		OutputVariables:  variables,
		StepOutputsValue: &outputs,
		MaskedOutputs:    masked,
	})
}

// flakyExecutor counts its runs in runs. The first hangs runs hang until
// their context ends, as a connection that never answers, and then fail as a
// killed process. The next failures runs fail with its exit code. Later runs
// succeed.
type flakyExecutor struct {
	runs     *atomic.Int32
	hangs    int32
	failures int32
	code     int
}

func (flakyExecutor) SetStdout(io.Writer) {}

func (flakyExecutor) SetStderr(io.Writer) {}

func (flakyExecutor) Kill(os.Signal) error { return nil }

func (e flakyExecutor) Run(ctx context.Context) error {
	switch run := e.runs.Add(1); {
	case run <= e.hangs:
		<-ctx.Done()
		return errors.New("signal: killed")
	case run <= e.hangs+e.failures:
		return errors.New("service unavailable")
	}
	return nil
}

func (e flakyExecutor) ExitCode() int { return e.code }

// registerFlakyExecutor registers a flakyExecutor and returns its type and the
// count of its runs.
func registerFlakyExecutor(t *testing.T, hangs, failures int32, code int) (string, *atomic.Int32) {
	t.Helper()

	executorType := "test-flaky-" + uuid.Must(uuid.NewV7()).String()
	runs := &atomic.Int32{}
	runtimeexec.RegisterExecutor(
		executorType,
		func(context.Context, ir.Step) (runtimeexec.Executor, error) {
			return flakyExecutor{runs: runs, hangs: hangs, failures: failures, code: code}, nil
		},
		nil,
		registry.ExecutorCapabilities{},
	)
	t.Cleanup(func() {
		runtimeexec.UnregisterExecutor(executorType)
	})

	return executorType, runs
}

// A failed handler runs again by its retry_policy, as a step does. Only its
// last attempt decides its status and that of the run.
func TestHandlerRetry(t *testing.T) {
	t.Parallel()

	t.Run("Succeeds", func(t *testing.T) {
		t.Parallel()
		executorType, runs := registerFlakyExecutor(t, 0, 2, 1)
		r := setupRunner(t, withOnExit(newStep("onExit",
			withExecutorType(executorType),
			withRetryPolicy(3, 0),
		)))

		result := r.newPlan(t, successStep("1")).assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
		require.Equal(t, 2, result.nodeByName(t, "onExit").State().RetryCount)
		require.EqualValues(t, 3, runs.Load())
	})
	t.Run("Limit", func(t *testing.T) {
		t.Parallel()
		executorType, runs := registerFlakyExecutor(t, 0, 3, 1)
		r := setupRunner(t, withOnExit(newStep("onExit",
			withExecutorType(executorType),
			withRetryPolicy(2, 0),
		)))

		result := r.newPlan(t, successStep("1")).assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "onExit", ir.NodeFailed)
		require.Equal(t, 2, result.nodeByName(t, "onExit").State().RetryCount)
		require.EqualValues(t, 3, runs.Load())
	})
	t.Run("ExitCode", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			exitCodes []int
			run       ir.Status
			handler   ir.NodeStatus
			retries   int
		}{
			{name: "Listed", exitCodes: []int{75}, run: ir.Succeeded, handler: ir.NodeSucceeded, retries: 1},
			{name: "NotListed", exitCodes: []int{42}, run: ir.Failed, handler: ir.NodeFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				executorType, _ := registerFlakyExecutor(t, 0, 1, 75)
				r := setupRunner(t, withOnExit(newStep("onExit",
					withExecutorType(executorType),
					withRetryPolicy(1, 0),
					func(step *ir.Step) { step.RetryPolicy.ExitCodes = tc.exitCodes },
				)))

				result := r.newPlan(t, successStep("1")).assertRun(t, tc.run)

				result.assertNodeStatus(t, "onExit", tc.handler)
				require.Equal(t, tc.retries, result.nodeByName(t, "onExit").State().RetryCount)
			})
		}
	})
	// An attempt that may have done its work is not repeated.
	t.Run("Unsettled", func(t *testing.T) {
		t.Parallel()
		executorType := registerReportedResultExecutor(t, ir.NodeFailed, runtimeexec.Unsettled(errors.New("outcome unknown")))
		r := setupRunner(t, withOnExit(newStep("onExit",
			withExecutorType(executorType),
			withRetryPolicy(1, 0),
		)))

		result := r.newPlan(t, successStep("1")).assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "onExit", ir.NodeFailed)
		require.Zero(t, result.nodeByName(t, "onExit").State().RetryCount)
	})
	// The body of a foreach that a handler runs rejects a restored masked
	// output, which fails the same way on every attempt.
	t.Run("MaskedRead", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withOnExit(newStep("onExit",
			withExecutorType(ir.ExecutorTypeForeach),
			withRetryPolicy(1, 0),
			func(step *ir.Step) {
				step.Foreach = &ir.ForeachConfig{
					Items: []any{"a"},
					Steps: []ir.Step{newStep("use", withID("use"), withCommand(`echo ${env.TOKEN}`))},
				}
			},
		)))
		fetch := newStep("fetch", withID("fetch"), withOutput("TOKEN"))
		dag := &ir.DAG{Name: "test_dag", Steps: []ir.Step{fetch}}
		plan, err := runtime.CreateRetryPlan(r.Context, dag,
			restoredNode(fetch, "*******", &ir.MaskedOutputs{Variables: []string{"TOKEN"}}),
		)
		require.NoError(t, err)

		result := (planHelper{testHelper: r, Plan: plan, workDir: t.TempDir()}).assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "onExit", ir.NodeFailed)
		require.ErrorContains(t, result.nodeByName(t, "onExit").Error(), `reads output "TOKEN" of step "fetch"`)
		require.Zero(t, result.nodeByName(t, "onExit").State().RetryCount)
	})
	t.Run("Timeout", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t, withOnExit(newStep("onExit",
			withExecutorType(registerFailAfterContextExecutor(t, 0)),
			withStepTimeout(platformTestDuration(50*time.Millisecond, time.Second)),
			withRetryPolicy(1, 0),
		)))

		result := r.newPlan(t, successStep("1")).assertRun(t, ir.Failed)

		require.ErrorIs(t, result.Error, context.DeadlineExceeded)
		result.assertNodeStatus(t, "onExit", ir.NodeFailed)
		require.Zero(t, result.nodeByName(t, "onExit").State().RetryCount)
	})
	// on_timeout retries a handler that its own timeout ended. While the
	// retry waits, the handler runs, as a step does.
	t.Run("OnTimeout", func(t *testing.T) {
		t.Parallel()
		executorType, runs := registerFlakyExecutor(t, 1, 0, 0)
		r := setupRunner(t, withOnExit(newStep("onExit",
			withExecutorType(executorType),
			withStepTimeout(platformTestDuration(200*time.Millisecond, 3*time.Second)),
			withRetryPolicy(1, time.Second),
			func(step *ir.Step) { step.RetryPolicy.OnTimeout = true },
		)))
		plan := r.newPlan(t, successStep("1"))
		ctx := dagPreconditionContext(r, plan)
		done := make(chan error, 1)
		go func() { done <- r.runner.Run(ctx, plan.Plan, nil) }()

		var handler *runtime.Node
		require.Eventually(t, func() bool {
			handler = r.runner.HandlerNode(ir.HandlerOnExit)
			return handler != nil && handler.State().ExitCode == 124
		}, 15*time.Second, 5*time.Millisecond)
		require.Equal(t, ir.NodeRunning, handler.State().Status)

		require.NoError(t, <-done)
		require.Equal(t, ir.Succeeded, r.runner.Status(ctx, plan.Plan))
		require.Equal(t, ir.NodeSucceeded, handler.State().Status)
		require.Equal(t, 1, handler.State().RetryCount)
		require.EqualValues(t, 2, runs.Load())
	})
	// The timeout of the DAG ends the wait before the retry, which then does
	// not count: the retry count tells how often the handler ran again.
	t.Run("WaitCut", func(t *testing.T) {
		t.Parallel()
		executorType, runs := registerFlakyExecutor(t, 0, 1, 1)
		r := setupRunner(t,
			withTimeout(platformTestDuration(200*time.Millisecond, 3*time.Second)),
			withOnExit(newStep("onExit",
				withExecutorType(executorType),
				withRetryPolicy(1, time.Hour),
			)),
		)

		result := r.newPlan(t, successStep("1")).assertRun(t, ir.Failed)

		result.assertNodeStatus(t, "onExit", ir.NodeFailed)
		require.Zero(t, result.nodeByName(t, "onExit").State().RetryCount)
		require.EqualValues(t, 1, runs.Load())
	})
	// A stop does not end a handler, so it does not end its retries either.
	t.Run("AfterStop", func(t *testing.T) {
		t.Parallel()
		stepType, execCh := registerStoppedStatusExecutor(t)
		handlerType, _ := registerFlakyExecutor(t, 0, 1, 1)
		r := setupRunner(t, withOnAbort(newStep("onAbort",
			withExecutorType(handlerType),
			withRetryPolicy(1, 10*time.Millisecond),
		)))
		plan := r.newPlan(t, newStep("1", withExecutorType(stepType)))
		go func() {
			<-(<-execCh).ready
			plan.signal(syscall.SIGTERM)
		}()

		result := plan.assertRun(t, ir.Aborted)

		result.assertNodeStatus(t, "onAbort", ir.NodeSucceeded)
		require.Equal(t, 1, result.nodeByName(t, "onAbort").State().RetryCount)
	})
	// A child run leaves the retries of its steps to the run above it, which
	// does not run the handlers of the child again.
	t.Run("ChildRun", func(t *testing.T) {
		t.Parallel()
		executorType, _ := registerFlakyExecutor(t, 0, 1, 1)
		r := setupRunner(t, withOnExit(newStep("onExit",
			withExecutorType(executorType),
			withRetryPolicy(1, 0),
		)))
		plan := r.newPlan(t, successStep("1"))
		plan.contextOpts = []runtime.ContextOption{runtime.WithEnvVars(runenv.EnvKeyExternalStepRetry + "=1")}

		result := plan.assertRun(t, ir.Succeeded)

		result.assertNodeStatus(t, "onExit", ir.NodeSucceeded)
		require.Equal(t, 1, result.nodeByName(t, "onExit").State().RetryCount)
	})
}

func TestWaitStep(t *testing.T) {
	t.Parallel()

	t.Run("WaitStepResultsInWaitStatus", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> wait -> 3
		// When wait step completes, DAG should be in Wait status
		plan := r.newPlan(t,
			successStep("1"),
			waitStep("wait", "1"),
			successStep("3", "wait"),
		)

		result := plan.assertRun(t, ir.Waiting)

		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "wait", ir.NodeWaiting)
		result.assertNodeStatus(t, "3", ir.NodeNotStarted)
	})

	t.Run("WaitStepBlocksDependentNodes", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// 1 -> wait -> 2 -> 3
		plan := r.newPlan(t,
			successStep("1"),
			waitStep("wait", "1"),
			successStep("2", "wait"),
			successStep("3", "2"),
		)

		result := plan.assertRun(t, ir.Waiting)

		// Node 1 should succeed, wait should be waiting, 2 and 3 should not start
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "wait", ir.NodeWaiting)
		result.assertNodeStatus(t, "2", ir.NodeNotStarted)
		result.assertNodeStatus(t, "3", ir.NodeNotStarted)
	})

	t.Run("ParallelBranchWithWaitStep", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Two parallel branches: 1 -> 2 (normal), wait -> 3 (wait)
		plan := r.newPlan(t,
			successStep("1"),
			successStep("2", "1"),
			waitStep("wait"),
			successStep("3", "wait"),
		)

		result := plan.assertRun(t, ir.Waiting)

		// Normal branch completes, wait branch blocks
		result.assertNodeStatus(t, "1", ir.NodeSucceeded)
		result.assertNodeStatus(t, "2", ir.NodeSucceeded)
		result.assertNodeStatus(t, "wait", ir.NodeWaiting)
		result.assertNodeStatus(t, "3", ir.NodeNotStarted)
	})

	t.Run("WaitStepAtStart", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// wait -> 1 -> 2
		plan := r.newPlan(t,
			waitStep("wait"),
			successStep("1", "wait"),
			successStep("2", "1"),
		)

		result := plan.assertRun(t, ir.Waiting)

		result.assertNodeStatus(t, "wait", ir.NodeWaiting)
		result.assertNodeStatus(t, "1", ir.NodeNotStarted)
		result.assertNodeStatus(t, "2", ir.NodeNotStarted)
	})

	t.Run("WaitStepWithInputConfig", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Wait step with input configuration
		waitWithInputs := newStep("wait-inputs",
			withExecutorType(succeedExecutorType),
			withApproval(&ir.ApprovalConfig{
				Prompt:   "Please provide approval",
				Input:    []string{"reason", "approver"},
				Required: []string{"reason"},
			}),
		)

		plan := r.newPlan(t,
			waitWithInputs,
			successStep("after", "wait-inputs"),
		)

		result := plan.assertRun(t, ir.Waiting)

		result.assertNodeStatus(t, "wait-inputs", ir.NodeWaiting)
		result.assertNodeStatus(t, "after", ir.NodeNotStarted)
	})

	t.Run("MultipleWaitSteps", func(t *testing.T) {
		t.Parallel()
		r := setupRunner(t)

		// Multiple wait steps in sequence: wait1 -> wait2 -> final
		plan := r.newPlan(t,
			waitStep("wait1"),
			waitStep("wait2", "wait1"),
			successStep("final", "wait2"),
		)

		result := plan.assertRun(t, ir.Waiting)

		// First wait should be waiting, others not started
		result.assertNodeStatus(t, "wait1", ir.NodeWaiting)
		result.assertNodeStatus(t, "wait2", ir.NodeNotStarted)
		result.assertNodeStatus(t, "final", ir.NodeNotStarted)
	})
}

// A handler reports its start before it runs, so that a worker's status
// shows it running while it executes.
func TestRunner_ReportsHandlerStart(t *testing.T) {
	t.Parallel()

	helper := setupRunner(t, withOnExit(successStep("onExit")))
	plan := helper.newPlan(t, successStep("1"))
	dag := &ir.DAG{Name: "test_dag", WorkingDir: plan.workDir}
	logFile := filepath.Join(helper.cfg.LogDir, dag.Name+".log")
	ctx := runtime.NewContext(helper.Context, dag, helper.cfg.DAGRunID, logFile)

	progressCh := make(chan runtime.ProgressUpdate)
	drained := make(chan []ir.NodeStatus, 1)
	go func() {
		var statuses []ir.NodeStatus
		for update := range progressCh {
			// Read before the ack, while the runner waits for it.
			if update.Node.Name() == "onExit" {
				statuses = append(statuses, update.Node.State().Status)
			}
			update.Ack(nil)
		}
		drained <- statuses
	}()
	err := helper.runner.Run(ctx, plan.Plan, progressCh)
	close(progressCh)

	require.NoError(t, err)
	require.Equal(t, []ir.NodeStatus{ir.NodeRunning, ir.NodeSucceeded}, <-drained)
}

// A step that fails before it starts is reported, so that its failure shows
// while other steps run.
func TestRunner_ReportsSetupFailure(t *testing.T) {
	t.Parallel()

	helper := setupRunner(t)
	step := successStep("deploy")
	step.Stdout = os.DevNull + "/deploy.log"
	plan := helper.newPlan(t, step)
	dag := &ir.DAG{Name: "test_dag", WorkingDir: plan.workDir}
	logFile := filepath.Join(helper.cfg.LogDir, dag.Name+".log")
	ctx := runtime.NewContext(helper.Context, dag, helper.cfg.DAGRunID, logFile)

	progressCh := make(chan runtime.ProgressUpdate)
	drained := make(chan []ir.NodeStatus, 1)
	go func() {
		var statuses []ir.NodeStatus
		for update := range progressCh {
			statuses = append(statuses, update.Node.State().Status)
			update.Ack(nil)
		}
		drained <- statuses
	}()
	err := helper.runner.Run(ctx, plan.Plan, progressCh)
	close(progressCh)

	require.Error(t, err)
	require.Equal(t, []ir.NodeStatus{ir.NodeFailed}, <-drained)
}

// Each inline retry is reported, so that its count is persisted before the
// step finishes.
func TestRunner_ReportsEachRetry(t *testing.T) {
	t.Parallel()

	helper := setupRunner(t)
	plan := helper.newPlan(t, newStep("fail",
		withExecutorType(failExecutorType),
		withRetryPolicy(3, 0),
	))
	dag := &ir.DAG{Name: "test_dag", WorkingDir: plan.workDir}
	logFile := filepath.Join(helper.cfg.LogDir, dag.Name+".log")
	ctx := runtime.NewContext(helper.Context, dag, helper.cfg.DAGRunID, logFile)

	progressCh := make(chan runtime.ProgressUpdate)
	drained := make(chan []int, 1)
	go func() {
		var counts []int
		for update := range progressCh {
			// Read before the ack, while the runner waits for it.
			if state := update.Node.State(); state.Status == ir.NodeRunning {
				counts = append(counts, state.RetryCount)
			}
			update.Ack(nil)
		}
		drained <- counts
	}()
	err := helper.runner.Run(ctx, plan.Plan, progressCh)
	close(progressCh)

	require.Error(t, err)
	counts := <-drained
	for retry := 1; retry <= 3; retry++ {
		require.Contains(t, counts, retry)
	}
}

// errSettle is the error of a receipt that could not be dropped.
var errSettle = errors.New("conversation locked")

// receiptExecutor is an executor whose turn leaves a receipt.
type receiptExecutor struct {
	runs    atomic.Int32
	settled atomic.Int32
	// settleFails is how often the receipt cannot be dropped at first.
	settleFails int32
}

func (*receiptExecutor) SetStdout(io.Writer) {}

func (*receiptExecutor) SetStderr(io.Writer) {}

func (*receiptExecutor) Kill(os.Signal) error { return nil }

func (e *receiptExecutor) Run(context.Context) error {
	e.runs.Add(1)
	return nil
}

func (e *receiptExecutor) SettleTurnReceipt(context.Context) error {
	if e.settled.Add(1) <= e.settleFails {
		return errSettle
	}
	return nil
}

func (e *receiptExecutor) Executor(context.Context, ir.Step) (runtimeexec.Executor, bool) {
	return e, true
}

// A repetition sends its prompt again, so the receipt of the turn before it goes
// first, once the wait is over. The step fails when it still cannot after a few
// tries.
func TestRunner_RepeatSettlesTurnReceipt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		settleFails int32
		// stop stops the run while the step waits for its repetition.
		stop    bool
		runs    int32
		settled int32
		want    ir.NodeStatus
		wantErr error
	}{
		{name: "Settled", runs: 3, settled: 2, want: ir.NodeSucceeded},
		{name: "FailedOnce", settleFails: 1, runs: 3, settled: 3, want: ir.NodeSucceeded},
		{name: "Failed", settleFails: 4, runs: 1, settled: 4, want: ir.NodeFailed, wantErr: errSettle},
		{name: "StoppedInWait", stop: true, runs: 1, want: ir.NodeAborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exec := &receiptExecutor{settleFails: tc.settleFails}
			r := setupRunner(t, func(cfg *runtime.Config) { cfg.ExecutorOverride = exec })
			step := newStep("repeat")
			step.RepeatPolicy = ir.RepeatPolicy{RepeatMode: ir.RepeatModeWhile, Limit: 3, Interval: time.Millisecond}
			if tc.stop {
				step.RepeatPolicy.Interval = time.Minute
			}
			plan := r.newPlan(t, step)
			node := plan.GetNodeByName("repeat")
			dag := &ir.DAG{Name: "test_dag", WorkingDir: plan.workDir}
			runCtx, cancel := context.WithCancel(r.Context)
			defer cancel()
			ctx := runtime.NewContext(runCtx, dag, r.cfg.DAGRunID, filepath.Join(r.cfg.LogDir, dag.Name+".log"))
			if tc.stop {
				go func() {
					for node.State().DoneCount == 0 && runCtx.Err() == nil {
						time.Sleep(time.Millisecond)
					}
					r.runner.Cancel(plan.Plan)
					cancel()
				}()
			}

			err := r.runner.Run(ctx, plan.Plan, nil)
			require.ErrorIs(t, err, tc.wantErr)
			assert.Equal(t, tc.want, node.State().Status)
			assert.Equal(t, tc.runs, exec.runs.Load())
			assert.Equal(t, tc.settled, exec.settled.Load())
		})
	}
}
