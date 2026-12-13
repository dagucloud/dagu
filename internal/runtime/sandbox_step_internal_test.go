// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandbox"
	"github.com/stretchr/testify/require"
)

// syncLog is a step log that the test reads while the gate writes to it.
type syncLog struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *syncLog) has(line string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.buf.String(), line)
}

// gateNode returns a node of step whose stderr log the test reads.
func gateNode(step ir.Step) (*Node, *syncLog) {
	node := NewNode(step, NodeState{})
	log := &syncLog{}
	node.outputs.stderrWriter = log
	return node, log
}

// enterAsync takes a place of node in the gate and sends its release on the
// returned channel.
func enterAsync(ctx context.Context, enter func(context.Context, *Node) (func(), error), node *Node) <-chan func() {
	in := make(chan func(), 1)
	go func() {
		if leave, err := enter(ctx, node); err == nil {
			in <- leave
		}
	}()
	return in
}

// isolatedContext returns the context of a run of steps in a process with a
// restricted user.
func isolatedContext(steps ...ir.Step) context.Context {
	ctx := config.WithConfig(context.Background(), &config.Config{Sandbox: config.SandboxConfig{Mode: config.SandboxModeUser}})
	return NewContext(ctx, &ir.DAG{Steps: steps}, "run-1", "dag.log")
}

// holdRun lets a sandboxed agent step hold the run of ctx until the test
// ends.
func holdRun(t *testing.T, ctx context.Context, step ir.Step) {
	t.Helper()
	node, _ := gateNode(step)
	leave, err := enterStepGate(ctx, node)
	require.NoError(t, err)
	t.Cleanup(leave)
}

func assertWaits(t *testing.T, in <-chan func()) {
	t.Helper()
	select {
	case <-in:
		t.Fatal("the step entered the gate while it should wait")
	case <-time.After(50 * time.Millisecond):
	}
}

// Spec 103, "Isolation", rule 1: in a run with a sandboxed agent step, that
// step waits for the running steps of its run and then holds the run alone.
// Another step, its preconditions included, waits for its end.
func TestStepGateOrdersIsolatedRun(t *testing.T) {
	t.Parallel()

	agentStep := ir.Step{Name: "agent", AgentRun: &ir.AgentRun{Provider: "claude", Sandbox: true}}
	checkStep := ir.Step{Name: "check"}
	ctx := isolatedContext(agentStep, checkStep)

	running, _ := gateNode(checkStep)
	leaveRunning, err := enterStepGate(ctx, running)
	require.NoError(t, err)

	agent, agentLog := gateNode(agentStep)
	agentIn := enterAsync(ctx, enterStepGate, agent)
	require.Eventually(t, func() bool { return agentLog.has(sandbox.WaitingRunLine) }, 5*time.Second, 5*time.Millisecond)

	later, laterLog := gateNode(checkStep)
	laterIn := enterAsync(ctx, enterReaderGate, later)
	require.Eventually(t, func() bool { return laterLog.has(sandbox.WaitingAgentLine) }, 5*time.Second, 5*time.Millisecond)

	leaveRunning()
	leaveAgent := <-agentIn
	assertWaits(t, laterIn)
	leaveAgent()
	leaveLater := <-laterIn
	leaveLater()
}

// An agent step without sandbox: true, and any agent step without a
// restricted user, does not hold its run: the other steps run as the DAG
// schedules them (Spec 103, "What an agent step gets"). A foreach step takes
// no place, so it does not wait for a sandboxed agent step: its item
// bodies take their own places.
func TestStepGateLetsStepsPass(t *testing.T) {
	t.Parallel()

	sandboxed := ir.Step{Name: "agent", AgentRun: &ir.AgentRun{Provider: "claude", Sandbox: true}}
	unsandboxed := ir.Step{Name: "agent", AgentRun: &ir.AgentRun{Provider: "claude"}}
	user := config.SandboxConfig{Mode: config.SandboxModeUser}
	for name, tc := range map[string]struct {
		cfg   config.SandboxConfig
		agent ir.Step
		other ir.Step
	}{
		"agent without sandbox": {user, unsandboxed, ir.Step{Name: "check"}},
		"no restricted user":    {config.SandboxConfig{}, sandboxed, ir.Step{Name: "check"}},
		"foreach step":          {user, sandboxed, ir.Step{Name: "items", Foreach: &ir.ForeachConfig{}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := config.WithConfig(context.Background(), &config.Config{Sandbox: tc.cfg})
			ctx = NewContext(ctx, &ir.DAG{Steps: []ir.Step{tc.agent, tc.other}}, "run-1", "dag.log")

			agent, _ := gateNode(tc.agent)
			leaveAgent, err := enterStepGate(ctx, agent)
			require.NoError(t, err)
			defer leaveAgent()
			other, _ := gateNode(tc.other)
			leaveOther, err := enterStepGate(ctx, other)
			require.NoError(t, err)
			leaveOther()
		})
	}
}

// A call or parallel step waits for a sandboxed agent step like any
// other step: its child runs have gates of their own, so no other step of
// the run runs while the agent step holds it (Spec 103, "Isolation",
// rule 1).
func TestStepGateHoldsChildRunStep(t *testing.T) {
	t.Parallel()

	agentStep := ir.Step{Name: "agent", AgentRun: &ir.AgentRun{Provider: "claude", Sandbox: true}}
	for name, step := range map[string]ir.Step{
		"call":     {Name: "sub", SubDAG: &ir.SubDAG{Name: "child"}},
		"parallel": {Name: "fan", SubDAG: &ir.SubDAG{Name: "child"}, Parallel: &ir.ParallelConfig{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := isolatedContext(agentStep, step)

			agent, _ := gateNode(agentStep)
			leaveAgent, err := enterStepGate(ctx, agent)
			require.NoError(t, err)
			sub, subLog := gateNode(step)
			subIn := enterAsync(ctx, enterStepGate, sub)
			require.Eventually(t, func() bool { return subLog.has(sandbox.WaitingAgentLine) }, 5*time.Second, 5*time.Millisecond)

			leaveAgent()
			leaveSub := <-subIn
			leaveSub()
		})
	}
}

// A stop of the run that ends the wait of a precondition for a sandboxed
// agent step interrupts the check: the step is aborted, not failed.
func TestStepGateStopInterruptsPrecondition(t *testing.T) {
	t.Parallel()

	agentStep := ir.Step{Name: "agent", AgentRun: &ir.AgentRun{Provider: "claude", Sandbox: true}}
	checkStep := ir.Step{Name: "check", Preconditions: []*ir.Condition{{Condition: "1", Expected: "1"}}}
	ctx := isolatedContext(agentStep, checkStep)
	holdRun(t, ctx, agentStep)

	check, checkLog := gateNode(checkStep)
	check.SetStatus(ir.NodeRunning)
	stepCtx, stop := context.WithCancel(WithEnv(ctx, NewEnv(ctx, checkStep)))
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := New(&Config{}).meetsPreconditions(stepCtx, check, nil)
		done <- err
	}()
	require.Eventually(t, func() bool { return checkLog.has(sandbox.WaitingAgentLine) }, 5*time.Second, 5*time.Millisecond)
	stop()

	require.ErrorIs(t, <-done, errConditionInterrupted)
	require.Equal(t, ir.NodeAborted, check.State().Status)
}

// A repeat condition waits for a sandboxed agent step. A step with no
// repeat condition runs no code of Dagu after its attempt, so it does not
// wait.
func TestStepGateHoldsRepeatCondition(t *testing.T) {
	t.Parallel()

	agentStep := ir.Step{Name: "agent", AgentRun: &ir.AgentRun{Provider: "claude", Sandbox: true}}
	pollStep := ir.Step{Name: "poll", RepeatPolicy: ir.RepeatPolicy{
		RepeatMode: ir.RepeatModeUntil,
		Condition:  &ir.Condition{Condition: "1", Expected: "1"},
	}}
	onceStep := ir.Step{Name: "once"}
	ctx := isolatedContext(agentStep, pollStep, onceStep)
	holdRun(t, ctx, agentStep)
	r := New(&Config{})

	once, _ := gateNode(onceStep)
	onceDone := make(chan bool, 1)
	go func() { onceDone <- r.shouldRepeatNode(WithEnv(ctx, NewEnv(ctx, onceStep)), once, nil) }()
	select {
	case repeat := <-onceDone:
		require.False(t, repeat)
	case <-time.After(5 * time.Second):
		t.Fatal("a step with no repeat condition waited for the sandboxed agent step")
	}

	// A stop or a timeout that ends the wait interrupts the check.
	poll, pollLog := gateNode(pollStep)
	poll.SetStatus(ir.NodeRunning)
	pollCtx, stop := context.WithCancel(WithEnv(ctx, NewEnv(ctx, pollStep)))
	defer stop()
	pollDone := make(chan bool, 1)
	go func() { pollDone <- r.shouldRepeatNode(pollCtx, poll, nil) }()
	require.Eventually(t, func() bool { return pollLog.has(sandbox.WaitingAgentLine) }, 5*time.Second, 5*time.Millisecond)
	stop()
	require.False(t, <-pollDone)
	require.Equal(t, ir.NodeAborted, poll.State().Status)
}

// A step timeout that ends the wait for a sandboxed agent step fails the
// step as a timeout, as at any other point of its attempt.
func TestStepGateWaitTimesOut(t *testing.T) {
	t.Parallel()

	agentStep := ir.Step{Name: "agent", AgentRun: &ir.AgentRun{Provider: "claude", Sandbox: true}}
	checkStep := ir.Step{Name: "check", Command: "true", Timeout: 10 * time.Millisecond}
	ctx := isolatedContext(agentStep, checkStep)
	holdRun(t, ctx, agentStep)

	check := NewNode(checkStep, NodeState{})
	err := NewStepExecutor().Execute(ctx, check)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "step timed out")
	require.Equal(t, ir.NodeFailed, check.Status())
	require.Equal(t, 124, check.GetExitCode())
}

// A failed capture of the outputs does not hide the error that stops the run.
func TestRunAbortedSurvivesFailedCapture(t *testing.T) {
	t.Parallel()

	executorType := registerOutputTestExecutor(t, func(ctx context.Context, exec *outputTestExecutor) error {
		_ = writeRepeatedX(ctx, exec.stdout, 4*1024)
		return fmt.Errorf("end: %w", sandbox.ErrRunAborted)
	})
	step := ir.Step{Name: "verify", Output: "RESULT", ExecutorConfig: ir.ExecutorConfig{Type: executorType}}
	ctx := NewContext(context.Background(), &ir.DAG{Name: "test", MaxOutputSize: 1024}, "run-1", "test.log")
	node := NewNode(step, NodeState{})
	require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
	defer func() { _ = node.Teardown() }()

	err := node.Execute(ctx)
	require.ErrorContains(t, err, "output exceeded maximum size limit")
	require.ErrorIs(t, err, sandbox.ErrRunAborted)
}

// An isolated step reads the webhook payload through a copy, since the
// restricted user cannot enter the folder of the file of the worker.
func TestShareWebhookPayload(t *testing.T) {
	t.Parallel()

	const payloadFile, sharedFile = "/tmp/dagu-webhook-1/payload", "/tmp/dagu-sandbox-1/shared-1"
	envWith := func(value string, source cmnvalue.EnvSource) Env {
		scope := cmnvalue.NewEnvScope(nil, false).WithEntry(runenv.EnvKeyWebhookPayloadFile, value, source)
		return Env{Scope: scope}
	}
	share := func(path string) (string, error) {
		require.Equal(t, payloadFile, path)
		return sharedFile, nil
	}
	noShare := func(path string) (string, error) {
		t.Errorf("shared %s", path)
		return "", nil
	}

	t.Run("PointsTheVariableAtTheCopy", func(t *testing.T) {
		t.Parallel()
		env, err := shareWebhookPayload(envWith(payloadFile, cmnvalue.EnvSourceDAGEnv), payloadFile, share)
		require.NoError(t, err)
		require.Contains(t, env.AllEnvs(), runenv.EnvKeyWebhookPayloadFile+"="+sharedFile)
	})

	// A path from the workflow, which the output of an agent step can
	// set, names no file to copy.
	t.Run("KeepsAPathOfTheWorkflow", func(t *testing.T) {
		t.Parallel()
		for _, source := range []cmnvalue.EnvSource{cmnvalue.EnvSourceDAGEnv, cmnvalue.EnvSourceStepEnv, cmnvalue.EnvSourceOutput} {
			env, err := shareWebhookPayload(envWith("/etc/shadow", source), payloadFile, noShare)
			require.NoError(t, err)
			require.Contains(t, env.AllEnvs(), runenv.EnvKeyWebhookPayloadFile+"=/etc/shadow")
		}
	})

	t.Run("SharesNothingWithoutAPayload", func(t *testing.T) {
		t.Parallel()
		env, err := shareWebhookPayload(envWith("/etc/shadow", cmnvalue.EnvSourceDAGEnv), "", noShare)
		require.NoError(t, err)
		require.Contains(t, env.AllEnvs(), runenv.EnvKeyWebhookPayloadFile+"=/etc/shadow")
	})

	t.Run("FailsWhenTheCopyFails", func(t *testing.T) {
		t.Parallel()
		copyErr := errors.New("copy failed")
		_, err := shareWebhookPayload(envWith(payloadFile, cmnvalue.EnvSourceDAGEnv), payloadFile, func(string) (string, error) {
			return "", copyErr
		})
		require.ErrorIs(t, err, copyErr)
	})
}

// The copy holds the bytes of the payload file, and the file stays as it is.
func TestCopyWebhookPayload(t *testing.T) {
	t.Parallel()

	session, err := sandbox.Begin(context.Background(), sandbox.Request{
		StepName: "verify",
		Log:      io.Discard,
	})
	require.NoError(t, err)
	// A payload over 128 KiB does not fit in one environment variable.
	payload := bytes.Repeat([]byte("A\x00B"), 90_000)
	payloadFile := filepath.Join(t.TempDir(), "payload")
	require.NoError(t, os.WriteFile(payloadFile, payload, 0o600))

	shared, err := copyWebhookPayload(session, payloadFile)
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(shared)) })

	require.NotEqual(t, payloadFile, shared)
	for _, path := range []string{shared, payloadFile} {
		got, err := os.ReadFile(path) //nolint:gosec // A file of the test.
		require.NoError(t, err)
		require.Equal(t, payload, got)
	}

	_, err = copyWebhookPayload(session, filepath.Join(t.TempDir(), "missing"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

// An open of a step file under a hold uses the start state that the hold
// reported and reads it no more: a start of an agent CLI that waits for the
// hold does not block the open, which would then never end (Spec 103).
func TestOpenStepFileWithPendingAgentStart(t *testing.T) {
	t.Parallel()

	work := t.TempDir()
	ctx := NewContext(context.Background(), &ir.DAG{Name: "agent"}, "run-1", "", WithWorkDir(work))
	rCtx := GetDAGContext(ctx)
	agentRan, release := rCtx.HoldAgentStart()
	marked := make(chan struct{})
	go func() {
		rCtx.MarkAgentStepRan()
		close(marked)
	}()
	// The start waits for the hold, as it does when it comes during an open.
	time.Sleep(50 * time.Millisecond)

	opened := make(chan error, 1)
	go func() {
		file, err := openStepFile(ctx, agentRan, filepath.Join(work, "out.txt"), os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			err = file.Close()
		}
		opened <- err
	}()
	select {
	case err := <-opened:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the open waited for the pending start of the agent CLI")
	}

	release()
	<-marked
	require.True(t, rCtx.AgentStepRan())
}

// The folders from the root of the work directories down to the private
// folder of a run get search permission for every user, except the folder of
// a project set apart below paths.dag_run_work_dir, which also holds the
// record of the project (Spec 103, "Folders above the work directory").
func TestSearchDirs(t *testing.T) {
	t.Parallel()

	paths := func(slashed ...string) []string {
		for i, path := range slashed {
			slashed[i] = filepath.FromSlash(path)
		}
		return slashed
	}
	cfg := &config.Config{}
	cfg.Paths.DataDir = filepath.FromSlash("/data")
	cfg.Paths.DAGRunWorkDir = filepath.FromSlash("/work")
	dirs := func(project, private string) []string {
		return searchDirs(cfg, Context{Project: project, RunPrivateDir: filepath.FromSlash(private)})
	}
	require.Equal(t, paths("/work/etl", "/work"), dirs("", "/work/etl/tree"))
	require.Nil(t, dirs("", "/tmp/dagu_etl_run-1"), "a bundled run in the temp folder")
	require.Nil(t, dirs("", ""), "a run without a private folder")

	cfg.ProjectsEnabled = true
	root := "/data/projects/team/state/dag-run-work"
	require.Equal(t, paths(root+"/etl", root), dirs("team", root+"/etl/tree"))

	cfg.Paths.Explicit.DAGRunWorkDir = true
	require.Equal(t, paths("/work/.projects/team/etl", "/work/.projects", "/work"), dirs("team", "/work/.projects/team/etl/tree"))
}
