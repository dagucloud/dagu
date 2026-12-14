// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package runtime_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

// The tests named TestIsolatedRoot run in the CI job "Test agent sandbox
// isolation as root": they need the user ID 0 and no-new-privileges.

// rootHelperEnv makes the test binary the second Dagu process of
// TestIsolatedRootStepWaitsForTheFolder. The helper finds its work directory
// by the process ID of the test (rootHelperWorkDir).
const rootHelperEnv = "DAGU_TEST_ROOT_FOLDER_HELPER"

// rootHelperPrivateDir is the private folder of the work directory that the
// helper process of the test with the process ID pid holds.
func rootHelperPrivateDir(pid int) string {
	return filepath.Join("/tmp", "dagu-runtime-root-"+strconv.Itoa(pid))
}

// rootSandbox is the range of two restricted users of the root tests of this
// package, apart from the IDs of the tests of the package sandbox.
var rootSandbox = config.SandboxConfig{Mode: config.SandboxModeUser, UID: 64301, Size: 2}

// requireRoot skips the test without the user ID 0, and fails it there when
// DAGU_TEST_REQUIRE_ISOLATION is 1.
func requireRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		return
	}
	if os.Getenv("DAGU_TEST_REQUIRE_ISOLATION") == "1" {
		t.Fatal("the test needs the user ID 0")
	}
	t.Skip("the test needs the user ID 0")
}

// TestIsolatedRootFolderHelper is the second Dagu process of
// TestIsolatedRootStepWaitsForTheFolder, not a test of its own: it holds an
// isolated step on its work directory until its stdin closes.
func TestIsolatedRootFolderHelper(t *testing.T) {
	if os.Getenv(rootHelperEnv) != "1" {
		t.Skip("the second process of TestIsolatedRootStepWaitsForTheFolder")
	}
	work := filepath.Join(rootHelperPrivateDir(os.Getppid()), "work")
	ctx := context.Background()
	step, err := sandbox.Begin(ctx, sandbox.Request{
		StepName: "other", Sandbox: true, Config: rootSandbox,
		WorkDir: work, PrivateDir: filepath.Dir(work), WorkingDir: work,
		OutputLimit: 1 << 20, Log: io.Discard,
	})
	require.NoError(t, err)
	fmt.Println("held")
	_, _ = io.Copy(io.Discard, os.Stdin)
	require.NoError(t, step.End(ctx))
}

// Spec 103, "Which steps still take turns": a sandboxed agent step that the
// runner starts on a work directory, while an isolated step of another
// process holds it, waits for the end of that step, in its precondition and
// in its start, instead of taking its marker for one that no restore made
// safe. Then it runs. The run names its private folder by a link, which both
// waits resolve as Begin does.
func TestIsolatedRootStepWaitsForTheFolder(t *testing.T) {
	requireRoot(t)
	real := rootHelperPrivateDir(os.Getpid())
	// Mkdir and Symlink fail on a path that the test did not make.
	require.NoError(t, os.Mkdir(real, 0o700))
	t.Cleanup(func() { _ = os.RemoveAll(real) })
	require.NoError(t, os.Mkdir(filepath.Join(real, "work"), 0o755))
	require.NoError(t, os.Chmod(filepath.Join(real, "work"), 0o755))
	private := real + "-link"
	require.NoError(t, os.Symlink(real, private))
	t.Cleanup(func() { _ = os.Remove(private) })
	work := filepath.Join(private, "work")

	helper := exec.Command(os.Args[0], "-test.run=^TestIsolatedRootFolderHelper$", "-test.count=1") //nolint:gosec // the test binary
	helper.Env = append(os.Environ(), rootHelperEnv+"=1")
	helper.Stderr = os.Stderr
	stdin, err := helper.StdinPipe()
	require.NoError(t, err)
	stdout, err := helper.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, helper.Start())
	endHelper := func() {
		if stdin != nil {
			_ = stdin.Close()
			stdin = nil
			_ = helper.Wait()
		}
	}
	t.Cleanup(endHelper)
	lines := bufio.NewScanner(stdout)
	held := false
	for !held && lines.Scan() {
		held = lines.Text() == "held"
	}
	require.True(t, held, "the helper process holds no isolated step")
	go func() { _, _ = io.Copy(io.Discard, stdout) }()

	sandboxed := func(step *ir.Step) {
		step.AgentRun.Sandbox = true
		step.Preconditions = []*ir.Condition{{Condition: "true"}}
	}
	ph := sandboxPlan(t, rootSandbox, work, newStep("agent", withAgentRunAction(t, true), withWorkingDir(work), sandboxed))
	ph.contextOpts = append(ph.contextOpts, runtime.WithPrivateDir(private))
	dag := &ir.DAG{Name: "test_dag", WorkingDir: work, Steps: ph.steps}
	ctx := runtime.NewContext(ph.Context, dag, ph.cfg.DAGRunID, filepath.Join(ph.cfg.LogDir, "run.log"), ph.contextOpts...)
	done := make(chan error, 1)
	go func() { done <- ph.runner.Run(ctx, ph.Plan, nil) }()

	select {
	case err := <-done:
		t.Fatalf("the run ended while the other process held the folder: %v", err)
	case <-time.After(time.Second):
	}
	endHelper()
	require.NoError(t, <-done)
	require.Equal(t, ir.Succeeded, ph.runner.Status(ctx, ph.Plan))
}

// meetingAgent is the action of an agent.run step whose CLI marks its user in
// the folder meet, which every user can write, and waits until two users
// marked it. It fails after ten seconds: its step succeeds only while a step
// of another run runs at the same time.
type meetingAgent struct{ meet string }

func (meetingAgent) SetStdout(io.Writer)  {}
func (meetingAgent) SetStderr(io.Writer)  {}
func (meetingAgent) Kill(os.Signal) error { return nil }
func (a meetingAgent) Run(ctx context.Context) error {
	const script = `touch "$MEET/$(id -u)"
n=0
until [ "$(ls "$MEET" | wc -l)" -ge 2 ]; do
	n=$((n + 1))
	[ "$n" -le 200 ] || exit 1
	sleep 0.05
done`
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = runtime.GetEnv(ctx).WorkingDir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "MEET=" + a.meet}
	process, err := sandbox.StartManagedProcess(ctx, cmd)
	if err != nil {
		return err
	}
	defer func() { _ = process.Release() }()
	return process.Wait()
}

// Spec 103, "Pool of restricted users": the sandboxed agent steps of two runs
// of one process, on two work directories, run at the same time, each as its
// own restricted user.
func TestIsolatedRootTwoRunsAtOnce(t *testing.T) {
	requireRoot(t)
	meet, err := os.MkdirTemp("", "dagu-runtime-meet-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(meet) })
	require.NoError(t, os.Chmod(meet, os.ModeSticky|0o777)) //nolint:gosec // a folder that both restricted users write, as /tmp
	executorType := "test-meeting-agent-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return meetingAgent{meet: meet}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	meetingStep := func(step *ir.Step) {
		step.AgentRun = &ir.AgentRun{Provider: "claude", Sandbox: true}
		step.ExecutorConfig.Type = executorType
	}

	type run struct {
		ph   planHelper
		ctx  context.Context
		done chan error
	}
	runs := make([]run, 2)
	for i := range runs {
		private, err := os.MkdirTemp("", "dagu-runtime-root-")
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(private) })
		work := filepath.Join(private, "work")
		require.NoError(t, os.Mkdir(work, 0o755))
		require.NoError(t, os.Chmod(work, 0o755))
		ph := sandboxPlan(t, rootSandbox, work, newStep("agent", meetingStep, withWorkingDir(work)))
		ph.contextOpts = append(ph.contextOpts, runtime.WithPrivateDir(private))
		dag := &ir.DAG{Name: "test_dag", WorkingDir: work, Steps: ph.steps}
		runs[i] = run{
			ph:   ph,
			ctx:  runtime.NewContext(ph.Context, dag, ph.cfg.DAGRunID, filepath.Join(ph.cfg.LogDir, "run.log"), ph.contextOpts...),
			done: make(chan error, 1),
		}
	}
	for _, r := range runs {
		go func() { r.done <- r.ph.runner.Run(r.ctx, r.ph.Plan, nil) }()
	}
	for _, r := range runs {
		require.NoError(t, <-r.done)
		assert.Equal(t, ir.Succeeded, r.ph.runner.Status(r.ctx, r.ph.Plan))
	}
	marks, err := os.ReadDir(meet)
	require.NoError(t, err)
	var users []string
	for _, mark := range marks {
		users = append(users, mark.Name())
	}
	first := strconv.FormatUint(uint64(rootSandbox.UID), 10)
	second := strconv.FormatUint(uint64(rootSandbox.UID)+1, 10)
	assert.ElementsMatch(t, []string{first, second}, users)
}
