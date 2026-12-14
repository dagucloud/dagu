// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withAgentRunMarker makes the step an agent.run step that never runs: a
// precondition skips it, and the steps that depend on it still run. The
// agent.run step itself runs with a fake CLI in the conformance suite of
// Spec 091.
func withAgentRunMarker() stepOption {
	return func(step *ir.Step) {
		step.AgentRun = &ir.AgentRun{Provider: "claude"}
		step.Preconditions = append(step.Preconditions, &ir.Condition{Condition: "false"})
		step.ContinueOn.Skipped = true
	}
}

// withSandboxedAgentRunMarker is withAgentRunMarker with sandbox: true.
func withSandboxedAgentRunMarker() stepOption {
	return func(step *ir.Step) {
		withAgentRunMarker()(step)
		step.AgentRun.Sandbox = true
	}
}

// errBeforeCLI is the error of an agent action that fails before its CLI
// starts.
var errBeforeCLI = errors.New("failed before the CLI started")

// agentAction is the action of an agent.run step. With startCLI, it starts
// its CLI, the command true, as an agent.run step starts its CLI; else it
// fails before it starts one.
type agentAction struct{ startCLI bool }

func (agentAction) SetStdout(io.Writer)  {}
func (agentAction) SetStderr(io.Writer)  {}
func (agentAction) Kill(os.Signal) error { return nil }
func (a agentAction) Run(ctx context.Context) error {
	if !a.startCLI {
		return errBeforeCLI
	}
	// An agent.run step starts its CLI in the working directory of the step.
	cmd := exec.Command("true")
	cmd.Dir = runtime.GetEnv(ctx).WorkingDir
	process, err := sandbox.StartManagedProcess(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = process.Release() }()
	return process.Wait()
}

// withAgentRunAction makes the step an agent.run step whose action starts its
// CLI or, without startCLI, fails before it does. A step that starts after
// the CLI gets the protections for later steps (Spec 103).
func withAgentRunAction(t *testing.T, startCLI bool) stepOption {
	t.Helper()
	executorType := fmt.Sprintf("test-agent-%s-%t", t.Name(), startCLI)
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return agentAction{startCLI: startCLI}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	return func(step *ir.Step) {
		step.AgentRun = &ir.AgentRun{Provider: "claude"}
		step.ExecutorConfig.Type = executorType
	}
}

// sandboxPlan plans steps with the sandbox block cfg. The DAG of the run
// context holds the steps, and workDir is both the work directory of the run
// and the working directory of its steps.
func sandboxPlan(t *testing.T, cfg config.SandboxConfig, workDir string, steps ...ir.Step) planHelper {
	t.Helper()
	r := setupRunner(t)
	r.Config.Sandbox = cfg
	ph := r.newPlan(t, steps...)
	ph.workDir = workDir
	ph.steps = steps
	ph.contextOpts = []runtime.ContextOption{runtime.WithWorkDir(workDir)}
	return ph
}

// sandboxHandlerPlan is sandboxPlan with the handlers of the run: both the
// runner and the DAG of the run context get them.
func sandboxHandlerPlan(t *testing.T, cfg config.SandboxConfig, handlers ir.HandlerOn, steps ...ir.Step) planHelper {
	t.Helper()
	r := setupRunner(t, func(c *runtime.Config) {
		c.OnInit, c.OnSuccess, c.OnFailure = handlers.Init, handlers.Success, handlers.Failure
		c.OnAbort, c.OnExit, c.OnWait = handlers.Abort, handlers.Exit, handlers.Wait
	})
	r.Config.Sandbox = cfg
	ph := r.newPlan(t, steps...)
	ph.steps = steps
	ph.handlerOn = handlers
	ph.contextOpts = []runtime.ContextOption{runtime.WithWorkDir(ph.workDir)}
	return ph
}

func skipWithoutPosixShell(t *testing.T) {
	t.Helper()
	if windowsShellTest() {
		t.Skip("the step scripts need a POSIX shell")
	}
}

// errorExecutor returns err from Run and counts the runs. With wait set, Run
// returns only once its context ends.
type errorExecutor struct {
	err  error
	wait bool
	runs atomic.Int32
}

func (e *errorExecutor) SetStdout(io.Writer)  {}
func (e *errorExecutor) SetStderr(io.Writer)  {}
func (e *errorExecutor) Kill(os.Signal) error { return nil }
func (e *errorExecutor) Run(ctx context.Context) error {
	e.runs.Add(1)
	if e.wait {
		<-ctx.Done()
	}
	return e.err
}

// registerErrorExecutor registers action under a type of its own for the test.
func registerErrorExecutor(t *testing.T, action *errorExecutor) string {
	t.Helper()
	executorType := "test-sandbox-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return action, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	return executorType
}

// An agent.run step with sandbox: true on a host without a sandbox fails
// before its action runs, and the error names the step and the fix (Spec 103,
// "Default and errors").
func TestSandboxedStepNeedsHostSandbox(t *testing.T) {
	t.Parallel()

	action := &errorExecutor{}
	agentRun := func(step *ir.Step) { step.AgentRun = &ir.AgentRun{Provider: "claude", Sandbox: true} }
	result := sandboxPlan(t, config.SandboxConfig{}, t.TempDir(),
		newStep("fix", agentRun, withExecutorType(registerErrorExecutor(t, action)))).assertRun(t, ir.Failed)

	result.assertNodeStatus(t, "fix", ir.NodeFailed)
	assert.EqualError(t, result.nodeByName(t, "fix").Error(),
		`agent step "fix": with.sandbox: true needs a sandbox on this host: set "sandbox: {mode: user}" in the configuration file on Linux, or set with.sandbox: false`)
	assert.Zero(t, action.runs.Load())
}

// Once the CLI of an agent.run step of the run has started, in this attempt
// or in the attempt that a retry retries, git in a later step opens a bare
// repository only when the command names it. An agent.run step that is
// skipped, or fails before its CLI starts, changes nothing for the other
// steps (Spec 103, "Protections for later steps").
func TestStepAfterAgentRunGetsGitSafety(t *testing.T) {
	t.Parallel()
	skipWithoutPosixShell(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	for name, tc := range map[string]struct {
		agent stepOption
		// retried seeds the record of the start, as a retry takes it from
		// the saved status.
		retried bool
		status  ir.Status
		want    string
	}{
		"CLI started":             {agent: withAgentRunAction(t, true), status: ir.Succeeded, want: "explicit"},
		"failed before CLI":       {agent: withAgentRunAction(t, false), status: ir.PartiallySucceeded, want: "unset"},
		"agent skipped":           {agent: withAgentRunMarker(), status: ir.Succeeded, want: "unset"},
		"retry after a CLI start": {agent: withAgentRunMarker(), retried: true, status: ir.Succeeded, want: "explicit"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ph := sandboxPlan(t, config.SandboxConfig{}, t.TempDir(),
				newStep("verify", tc.agent, withCommand("true"), withContinueOn(ir.ContinueOn{Failure: true, Skipped: true})),
				newStep("check", withDepends("verify"), withScript("git config --get safe.bareRepository || echo unset"), withOutput("SETTING")),
			)
			ph.contextOpts = append(ph.contextOpts, runtime.WithAgentStart(runtime.NewAgentStart(tc.retried)))
			result := ph.assertRun(t, tc.status)

			assert.Equal(t, tc.want, result.nodeByName(t, "check").OutputVariablesMap()["SETTING"])
		})
	}
}

// In a retry of a run with isolation whose agent CLI started in an earlier
// attempt, a later step whose HOME the restricted user can write gets a new
// private HOME and XDG folders, which Dagu removes when the step ends, and its
// log names the folder that caused it (Spec 103, "Protections for later
// steps").
func TestLaterStepGetsAPrivateHome(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != "linux" {
		t.Skip("the restricted user exists on Linux only")
	}

	shared := t.TempDir()
	require.NoError(t, os.Chmod(shared, os.ModeSticky|0o777)) //nolint:gosec // a folder that any user can write, as /tmp
	cfg := config.SandboxConfig{Mode: config.SandboxModeUser, UID: 64011, Size: 1}
	ph := sandboxPlan(t, cfg, t.TempDir(),
		newStep("check", withEnvVars("HOME="+shared), withScript(`touch "$HOME/planted"; printf '%s\n%s' "$HOME" "$XDG_CONFIG_HOME"`), withOutput("HOMES")),
		// The agent.run step makes the run isolated and does not run again.
		newStep("verify", withDepends("check"), withSandboxedAgentRunMarker(), withCommand("true")),
	)
	ph.contextOpts = append(ph.contextOpts, runtime.WithAgentStart(runtime.NewAgentStart(true)))
	result := ph.assertRun(t, ir.Succeeded)

	result.assertNodeStatus(t, "check", ir.NodeSucceeded)
	check := result.nodeByName(t, "check")
	// One path per line: a path can hold a space.
	homes := strings.Split(check.OutputVariablesMap()["HOMES"], "\n")
	require.Len(t, homes, 2)
	// The private HOME is below the resolved temp folder.
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	require.NoError(t, err)
	tmp, err = filepath.Abs(tmp)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(homes[0], filepath.Join(tmp, "dagu-home-")), homes[0])
	assert.Equal(t, filepath.Join(homes[0], ".config"), homes[1])
	assert.NoFileExists(t, filepath.Join(shared, "planted"))
	assert.NoDirExists(t, homes[0], "the private HOME is removed after the step")
	stderr, err := os.ReadFile(check.NodeData().State.Stderr)
	require.NoError(t, err)
	assert.Contains(t, string(stderr), "sandbox: this step runs with the private HOME "+homes[0])
	assert.Contains(t, string(stderr), "the restricted user can write or replace "+shared)
}

// homeAgent is the action of an agent.run step whose CLI gets the variables
// of the step and prints its HOME and XDG_CONFIG_HOME to out.
type homeAgent struct{ out *bytes.Buffer }

func (homeAgent) SetStdout(io.Writer)  {}
func (homeAgent) SetStderr(io.Writer)  {}
func (homeAgent) Kill(os.Signal) error { return nil }
func (a homeAgent) Run(ctx context.Context) error {
	cmd := exec.Command("/bin/sh", "-c", `printf '%s\n%s' "$HOME" "$XDG_CONFIG_HOME"`)
	cmd.Dir = runtime.GetEnv(ctx).WorkingDir
	cmd.Env = runtime.AllEnvs(ctx)
	cmd.Stdout = a.out
	process, err := sandbox.StartManagedProcess(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = process.Release() }()
	return process.Wait()
}

// An agent.run step without sandbox: true runs as the Dagu user. As a later
// step of a run with isolation, its CLI gets a private HOME and XDG folders
// when the restricted user can write its HOME, as any other later step does
// (Spec 103, "Protections for later steps").
func TestTrustedAgentStepGetsAPrivateHome(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != "linux" {
		t.Skip("the restricted user exists on Linux only")
	}

	shared := t.TempDir()
	require.NoError(t, os.Chmod(shared, os.ModeSticky|0o777)) //nolint:gosec // a folder that any user can write, as /tmp
	var out bytes.Buffer
	executorType := "test-home-agent-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return homeAgent{out: &out}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	homeAgentStep := func(step *ir.Step) {
		step.AgentRun = &ir.AgentRun{Provider: "claude"}
		step.ExecutorConfig.Type = executorType
	}
	cfg := config.SandboxConfig{Mode: config.SandboxModeUser, UID: 64011, Size: 1}
	ph := sandboxPlan(t, cfg, t.TempDir(),
		newStep("agent", withEnvVars("HOME="+shared), homeAgentStep, withCommand("true")),
		// The sandboxed agent.run step makes the run isolated and does not run.
		newStep("verify", withDepends("agent"), withSandboxedAgentRunMarker(), withCommand("true")),
	)
	ph.contextOpts = append(ph.contextOpts, runtime.WithAgentStart(runtime.NewAgentStart(true)))
	result := ph.assertRun(t, ir.Succeeded)

	homes := strings.Split(out.String(), "\n")
	require.Len(t, homes, 2)
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	require.NoError(t, err)
	tmp, err = filepath.Abs(tmp)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(homes[0], filepath.Join(tmp, "dagu-home-")), homes[0])
	assert.Equal(t, filepath.Join(homes[0], ".config"), homes[1])
	stderr, err := os.ReadFile(result.nodeByName(t, "agent").NodeData().State.Stderr)
	require.NoError(t, err)
	assert.Contains(t, string(stderr), "sandbox: this step runs with the private HOME "+homes[0])
	assert.Contains(t, string(stderr), "the restricted user can write or replace "+shared)
}

// A run whose agent.run step does not set sandbox: true gives a later step
// no private HOME, also on a host with a sandbox (Spec 103, "What an agent
// step gets").
func TestUnsandboxedRunKeepsTheHome(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != "linux" {
		t.Skip("the restricted user exists on Linux only")
	}

	shared := t.TempDir()
	require.NoError(t, os.Chmod(shared, os.ModeSticky|0o777)) //nolint:gosec // a folder that any user can write, as /tmp
	cfg := config.SandboxConfig{Mode: config.SandboxModeUser, UID: 64011, Size: 1}
	result := sandboxPlan(t, cfg, t.TempDir(),
		newStep("check", withEnvVars("HOME="+shared), withScript(`printf '%s' "$HOME"`), withOutput("H")),
		newStep("verify", withDepends("check"), withAgentRunMarker(), withCommand("true")),
	).assertRun(t, ir.Succeeded)

	assert.Equal(t, shared, result.nodeByName(t, "check").OutputVariablesMap()["H"])
}

// A sandboxed agent.run handler that does not run gives no private HOME to
// another step or handler, even with isolation and a HOME that the restricted
// user could write: they keep the CLI sign-ins of the Dagu user.
func TestSkippedAgentRunHandlerKeepsHome(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != "linux" {
		t.Skip("the restricted user exists on Linux only")
	}

	shared := t.TempDir()
	require.NoError(t, os.Chmod(shared, os.ModeSticky|0o777)) //nolint:gosec // a folder that any user can write, as /tmp
	printHome := withScript(`printf '%s' "$HOME"`)
	notify := newStep("notify", withEnvVars("HOME="+shared), printHome, withOutput("H"))
	// The agent.run handler makes the run isolated and does not run.
	cleanup := newStep("cleanup", withSandboxedAgentRunMarker(), withCommand("true"))
	cfg := config.SandboxConfig{Mode: config.SandboxModeUser, UID: 64011, Size: 1}
	result := sandboxHandlerPlan(t, cfg, ir.HandlerOn{Success: &notify, Exit: &cleanup},
		newStep("check", withEnvVars("HOME="+shared), printHome, withOutput("H"))).assertRun(t, ir.Succeeded)

	result.assertNodeStatus(t, "cleanup", ir.NodeSkipped)
	for _, name := range []string{"check", "notify"} {
		assert.Equal(t, shared, result.nodeByName(t, name).OutputVariablesMap()["H"], name)
	}
}

// After the CLI of an agent.run step of the run started, a redirect into the
// work directory does not follow a link that the agent could have made to a
// file of the worker. When the agent.run step is skipped, the redirect
// follows a link as in any run.
func TestAgentRunRedirectRefusesLink(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != "linux" {
		t.Skip("the link checks need Linux")
	}

	for name, tc := range map[string]struct {
		agent  stepOption
		status ir.Status
	}{
		"agent ran":     {withAgentRunAction(t, true), ir.Failed},
		"agent skipped": {withAgentRunMarker(), ir.Succeeded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			work := t.TempDir()
			outside := filepath.Join(t.TempDir(), "worker-file")
			require.NoError(t, os.WriteFile(outside, []byte("kept"), 0o600))
			link := filepath.Join(work, "report.txt")
			require.NoError(t, os.Symlink(outside, link))

			result := sandboxPlan(t, config.SandboxConfig{}, work,
				newStep("verify", tc.agent, withCommand("true")),
				newStep("report", withDepends("verify"), withCommand("echo report"), withStdout(link)),
			).assertRun(t, tc.status)

			data, err := os.ReadFile(outside)
			require.NoError(t, err)
			if tc.status == ir.Failed {
				assert.ErrorContains(t, result.nodeByName(t, "report").Error(), "symbolic link")
				assert.Equal(t, "kept", string(data))
			} else {
				assert.Equal(t, "keptreport\n", string(data), "the redirect follows the link")
			}
		})
	}
}

// A work directory that an agent.run step got and that no restore made safe,
// as after a stop of the process during the step, keeps each step of the run
// from running, also a step that is not an agent step and a DAG precondition,
// and stops the run. A marker that appears during the run stops the next step
// at its gate.
func TestWorkDirNotGivenBackStopsTheRun(t *testing.T) {
	t.Parallel()
	skipWithoutPosixShell(t)

	for name, atStart := range map[string]bool{"at the start": true, "during the run": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			work := t.TempDir()
			marker := work + ".sandbox-handoff"
			if atStart {
				require.NoError(t, os.WriteFile(marker, nil, 0o600))
			}
			ran := t.TempDir()
			ph := sandboxPlan(t, config.SandboxConfig{}, work,
				newStep("mark", withCommand("touch "+marker)),
				newStep("check", withDepends("mark"), withCommand("touch "+filepath.Join(ran, "step"))),
				newStep("verify", withDepends("check"), withAgentRunMarker(), withCommand("true")),
			)
			dag := &ir.DAG{
				Name: "test_dag", WorkingDir: work, Steps: ph.steps,
				Preconditions: []*ir.Condition{{Condition: "touch " + filepath.Join(ran, "precondition")}},
			}
			ctx := runtime.NewContext(ph.Context, dag, ph.cfg.DAGRunID, filepath.Join(ph.cfg.LogDir, "run.log"), ph.contextOpts...)

			err := ph.runner.Run(ctx, ph.Plan, nil)

			require.ErrorIs(t, err, sandbox.ErrRunAborted)
			assert.ErrorContains(t, err, "not given back safely")
			assert.Equal(t, ir.Aborted, ph.runner.Status(ctx, ph.Plan))
			if atStart {
				assert.NoFileExists(t, filepath.Join(ran, "precondition"))
			}
			assert.NoFileExists(t, filepath.Join(ran, "step"))
		})
	}
}

// A step error that marks the run as unsafe fails the step and stops the run:
// a later step does not start, even when the failed step lets the run
// continue. In the body of a foreach step, the error also keeps the next item
// from running its body, and it stops the run when the timeout of the foreach
// step ends the body.
func TestRunAbortedStopsTheRun(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		inForeach bool
		// timeout ends the foreach step while its body waits. It leaves the
		// body time to start its action.
		timeout time.Duration
	}{
		"step":            {},
		"foreach body":    {inForeach: true},
		"foreach timeout": {inForeach: true, timeout: platformTestDuration(time.Second, 3*time.Second)},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			action := &errorExecutor{err: fmt.Errorf("end: %w", sandbox.ErrRunAborted), wait: tc.timeout > 0}
			actionType := registerErrorExecutor(t, action)
			continueOn := withContinueOn(ir.ContinueOn{Failure: true})
			verify := newStep("verify", withExecutorType(actionType), continueOn)
			if tc.inForeach {
				verify = newStep("verify", withExecutorType(ir.ExecutorTypeForeach), continueOn, withStepTimeout(tc.timeout))
				verify.Foreach = &ir.ForeachConfig{
					Items:         []any{"a", "b"},
					MaxConcurrent: 1,
					Steps:         []ir.Step{newStep("agent", withExecutorType(actionType))},
				}
			}
			ph := sandboxPlan(t, config.SandboxConfig{}, t.TempDir(),
				verify,
				newStep("next", withDepends("verify"), withCommand("true")),
			)
			dag := &ir.DAG{Name: "test_dag", WorkingDir: ph.workDir, Steps: ph.steps}
			ctx := runtime.NewContext(ph.Context, dag, ph.cfg.DAGRunID, filepath.Join(ph.cfg.LogDir, "run.log"), ph.contextOpts...)

			err := ph.runner.Run(ctx, ph.Plan, nil)

			require.ErrorIs(t, err, sandbox.ErrRunAborted)
			assert.Equal(t, int32(1), action.runs.Load())
			assert.Equal(t, ir.Aborted, ph.runner.Status(ctx, ph.Plan))
			assert.Equal(t, ir.NodeFailed, ph.GetNodeByName("verify").State().Status)
			assert.Equal(t, ir.NodeNotStarted, ph.GetNodeByName("next").State().Status)
		})
	}
}
