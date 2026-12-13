// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// The pool tests need root, as the isolation tests of isolation_linux_test.go
// do. A second Dagu process is the test binary started again, which runs
// TestPoolHelper.

// poolHelperEnv makes the test binary the second Dagu process of the pool
// tests. The helper finds its work directory by the process ID of the test
// (poolHelperWorkDir), and its range by usableRange, as the test does.
const poolHelperEnv = "DAGU_TEST_POOL_HELPER"

// poolHelperWorkDir is the work directory of the isolated step of the helper
// process of the test with the process ID pid.
func poolHelperWorkDir(pid int) string {
	return filepath.Join("/tmp", "dagu-pool-helper-"+strconv.Itoa(pid), "work")
}

// TestPoolHelper is the second Dagu process of the pool tests, not a test of
// its own: it begins an isolated step on its work directory as a restricted
// user of two IDs, prints the restricted user that the step took, and ends
// the step once its stdin closes.
func TestPoolHelper(t *testing.T) {
	if os.Getenv(poolHelperEnv) != "1" {
		t.Skip("the second process of the pool tests")
	}
	workDir := poolHelperWorkDir(os.Getppid())
	req := testRequest(t, workDir, workDir)
	req.Config.UID, req.Config.Size = usableRange(t, 2), 2
	step, err := Begin(context.Background(), req)
	require.NoError(t, err)
	fmt.Printf("uid %d\n", step.iso.uid)
	_, _ = io.Copy(io.Discard, os.Stdin)
	require.NoError(t, step.End(context.Background()))
}

// poolHelper is a second Dagu process that holds an isolated step.
type poolHelper struct {
	uid     uint32
	workDir string
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	drained chan struct{}
}

// startPoolHelper starts a second Dagu process that holds an isolated step
// on a new work directory in a private folder, as a restricted user of the two
// IDs of usableRange, and returns once the step took one. The step ends at
// end, or at the end of the test.
func startPoolHelper(t *testing.T) *poolHelper {
	t.Helper()
	workDir := poolHelperWorkDir(os.Getpid())
	private := filepath.Dir(workDir)
	// Mkdir fails on a folder that the test did not make.
	require.NoError(t, os.Mkdir(private, 0o700))
	t.Cleanup(func() { _ = os.RemoveAll(private) })
	require.NoError(t, os.Mkdir(workDir, 0o755))
	require.NoError(t, os.Chmod(workDir, 0o755))
	cmd := exec.Command(os.Args[0], "-test.run=^TestPoolHelper$", "-test.count=1") //nolint:gosec // the test binary
	cmd.Env = append(os.Environ(), poolHelperEnv+"=1")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	helper := &poolHelper{workDir: workDir, cmd: cmd, stdin: stdin, drained: make(chan struct{})}
	t.Cleanup(helper.end)
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		id, ok := strings.CutPrefix(lines.Text(), "uid ")
		if !ok {
			continue
		}
		uid, err := strconv.ParseUint(id, 10, 32)
		require.NoError(t, err)
		helper.uid = uint32(uid) // #nosec G115 -- ParseUint read 32 bits.
		go func() {
			defer close(helper.drained)
			_, _ = io.Copy(io.Discard, stdout)
		}()
		return helper
	}
	close(helper.drained)
	t.Fatalf("the helper process took no restricted user: %v", lines.Err())
	return nil
}

// end ends the step of the helper process and waits for the process.
func (h *poolHelper) end() {
	if h.stdin == nil {
		return
	}
	_ = h.stdin.Close()
	h.stdin = nil
	<-h.drained
	_ = h.cmd.Wait()
}

// poolRequest is testRequest with the range of two restricted users from
// first.
func poolRequest(t *testing.T, workDir string, first uint32) Request {
	t.Helper()
	req := testRequest(t, workDir, workDir)
	req.Config.UID, req.Config.Size = first, 2
	return req
}

// Spec 103, "Pool of restricted users": the isolated steps of two Dagu
// processes run at the same time, as two restricted users of the range.
func TestPoolTwoProcessesUseTwoUsers(t *testing.T) {
	requireIsolation(t)
	ctx := context.Background()
	first := usableRange(t, 2)
	other := startPoolHelper(t)

	workDir := testWorkDir(t)
	step, err := beginStep(t, ctx, poolRequest(t, workDir, first))
	require.NoError(t, err)
	assert.ElementsMatch(t, []uint32{first, first + 1}, []uint32{other.uid, step.iso.uid})
	assert.Equal(t, strconv.FormatUint(uint64(step.iso.uid), 10)+"\n", runAs(t, WithStep(ctx, step), workDir, "id -u"))
	require.NoError(t, step.End(ctx))
	other.end()
}

// Spec 103, "Which steps still take turns": isolated steps on one private
// folder take turns across processes, here a step of a run and a step of
// its child run, whose work directory lies in the same folder.
func TestPoolStepsOnOneFolderTakeTurns(t *testing.T) {
	requireIsolation(t)
	ctx := context.Background()
	first := usableRange(t, 2)
	other := startPoolHelper(t)
	child := filepath.Join(filepath.Dir(other.workDir), "child")
	require.NoError(t, os.Mkdir(child, 0o700))

	req := poolRequest(t, child, first)
	var log bytes.Buffer
	req.Log = &log
	waitCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err := beginStep(t, waitCtx, req)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, log.String(), WaitingFolderLine)

	other.end()
	step, err := beginStep(t, ctx, poolRequest(t, child, first))
	require.NoError(t, err)
	require.NoError(t, step.End(ctx))
}

// Spec 103, "Pool of restricted users": two isolated steps of one process on
// two private folders run at the same time, as two restricted users. A third
// step waits while they hold the range. The end of one step leaves the
// process of the other running, and the third step takes the user it gave
// back.
func TestPoolOneProcessRunsTwoSteps(t *testing.T) {
	requireIsolation(t)
	// The deadline bounds a Begin that would wait for the end of the other
	// step.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first := usableRange(t, 2)
	workDirs := []string{testWorkDir(t), testWorkDir(t)}
	steps := make([]*Step, len(workDirs))
	for i, workDir := range workDirs {
		step, err := beginStep(t, ctx, poolRequest(t, workDir, first))
		require.NoError(t, err)
		steps[i] = step
	}
	assert.ElementsMatch(t, []uint32{first, first + 1}, []uint32{steps[0].iso.uid, steps[1].iso.uid})
	sleeper := exec.Command("sleep", "30")
	sleeper.Dir = workDirs[1]
	sleeper.Env = []string{"PATH=/usr/bin:/bin"}
	process, err := StartManagedProcess(WithStep(ctx, steps[1]), sleeper)
	require.NoError(t, err)
	defer func() { _ = process.Release() }()
	ended := make(chan error, 1)
	go func() { ended <- process.Wait() }()

	req := poolRequest(t, testWorkDir(t), first)
	var log bytes.Buffer
	req.Log = &log
	waitCtx, stopWait := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stopWait()
	_, err = beginStep(t, waitCtx, req)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, log.String(), WaitingLine)

	freed := steps[0].iso.uid
	require.NoError(t, steps[0].End(ctx))
	// The end of a step waits until no process of its user is left, so a
	// process that it stopped would have ended by now.
	select {
	case err := <-ended:
		t.Fatalf("the end of the other step stopped the process: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	kept := steps[1].iso.uid
	assert.Equal(t, strconv.FormatUint(uint64(kept), 10)+"\n", runAs(t, WithStep(ctx, steps[1]), workDirs[1], "id -u"))
	third, err := beginStep(t, ctx, poolRequest(t, testWorkDir(t), first))
	require.NoError(t, err)
	assert.Equal(t, freed, third.iso.uid)
	require.NoError(t, third.End(ctx))
	require.NoError(t, steps[1].End(ctx))
	<-ended
}

// Spec 103, "Which steps still take turns": two isolated steps of one
// process on one private folder take turns, here a step of a run and a step
// of its child run.
func TestPoolOneProcessTakesTurnsOnAFolder(t *testing.T) {
	requireIsolation(t)
	ctx := context.Background()
	first := usableRange(t, 2)
	workDir := testWorkDir(t)
	child := filepath.Join(filepath.Dir(workDir), "child")
	require.NoError(t, os.Mkdir(child, 0o700))
	held, err := beginStep(t, ctx, poolRequest(t, workDir, first))
	require.NoError(t, err)

	req := poolRequest(t, child, first)
	var log bytes.Buffer
	req.Log = &log
	waitCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err = beginStep(t, waitCtx, req)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, log.String(), WaitingFolderLine)

	require.NoError(t, held.End(ctx))
	step, err := beginStep(t, ctx, poolRequest(t, child, first))
	require.NoError(t, err)
	require.NoError(t, step.End(ctx))
}

// Spec 103, "When cleanup fails": a step that cannot stop the processes of
// its restricted user, before it starts or at its end, cannot undo a Begin
// that failed, cannot remove its folders or give the work directory back, or
// finds a change of git fails its run and keeps that user out of use. No step
// of this or another process takes it until the process exits.
func TestPoolUnsafeExitKeepsTheUser(t *testing.T) {
	requireIsolation(t)
	ctx := context.Background()
	failKill := func(t *testing.T) {
		listProcesses = func(uint32) ([]int, error) { return nil, unix.EACCES }
		t.Cleanup(func() { listProcesses = userProcesses })
	}
	failRemoval := func(t *testing.T) {
		removeStepFolder = func(string) error { return unix.EBUSY }
		t.Cleanup(func() { removeStepFolder = os.RemoveAll })
	}
	for name, unsafe := range map[string]func(t *testing.T, workDir string) error{
		"initial kill": func(t *testing.T, workDir string) error {
			failKill(t)
			_, err := beginStep(t, ctx, testRequest(t, workDir, workDir))
			return err
		},
		"rollback": func(t *testing.T, workDir string) error {
			// The handoff fails in a git folder too deep to walk, and so does
			// its undo.
			require.NoError(t, os.MkdirAll(filepath.Join(workDir, "repo", ".git", strings.Repeat("d/", maxWalkDepth-1)), 0o750))
			_, err := beginStep(t, ctx, testRequest(t, workDir, workDir))
			return err
		},
		"rollback removal": func(t *testing.T, workDir string) error {
			// The handoff fails at a device node, and the undo cannot
			// remove the folder of the step.
			require.NoError(t, unix.Mknod(filepath.Join(workDir, "disk"), unix.S_IFCHR|0o600, int(unix.Mkdev(1, 3)))) // #nosec G115 -- a small device number.
			failRemoval(t)
			_, err := beginStep(t, ctx, testRequest(t, workDir, workDir))
			return err
		},
		"teardown removal": func(t *testing.T, workDir string) error {
			step, err := beginStep(t, ctx, testRequest(t, workDir, workDir))
			require.NoError(t, err)
			failRemoval(t)
			return step.End(ctx)
		},
		"teardown chown": func(t *testing.T, workDir string) error {
			step, err := beginStep(t, ctx, testRequest(t, workDir, workDir))
			require.NoError(t, err)
			giveBack = func(*fsEntry, int, int) error { return unix.EIO }
			t.Cleanup(func() { giveBack = chownFD })
			err = step.End(ctx)
			assert.ErrorIs(t, CheckWorkDir(workDir), ErrRunAborted, "the work directory stays marked")
			return err
		},
		"teardown kill": func(t *testing.T, workDir string) error {
			step, err := beginStep(t, ctx, testRequest(t, workDir, workDir))
			require.NoError(t, err)
			failKill(t)
			return step.End(ctx)
		},
		"git change": func(t *testing.T, workDir string) error {
			step, err := beginStep(t, ctx, testRequest(t, workDir, workDir))
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(workDir, "repo", ".git", "config"), []byte("[core]\n\thooksPath = /tmp\n"), 0o644)) //nolint:gosec // a git config of the test
			return step.End(ctx)
		},
	} {
		t.Run(name, func(t *testing.T) {
			resetOutOfUse(t)
			require.ErrorIs(t, unsafe(t, testWorkDir(t)), ErrRunAborted)
			assert.True(t, isOutOfUse(testUID))
			lock, err := tryLockID(testUID)
			require.NoError(t, err)
			assert.Nil(t, lock, "another process can take the restricted user")

			next := testWorkDir(t)
			_, err = beginStep(t, ctx, testRequest(t, next, next))
			require.ErrorContains(t, err, fmt.Sprintf("%d is out of use until the process exits", testUID))
		})
	}
}

// Spec 103, "When cleanup fails": a work directory that a step did not give
// back safely keeps every isolated step from the private folder that holds
// it, also a step of a child run with its own work directory there.
func TestPoolMarkedWorkDirBlocksSiblings(t *testing.T) {
	requireIsolation(t)
	workDir := testWorkDir(t)
	private := filepath.Dir(workDir)
	child := filepath.Join(private, "child")
	require.NoError(t, os.Mkdir(child, 0o700))
	require.NoError(t, os.WriteFile(workDir+handoffSuffix, nil, 0o600))

	_, err := beginStep(t, context.Background(), testRequest(t, child, child))
	require.ErrorIs(t, err, ErrRunAborted)
	assert.ErrorContains(t, err, "the work directory "+workDir+" was given to the restricted user and not given back safely")
	assert.Equal(t, fs.FileMode(0o700), permOf(t, private), "the private folder got a grant")
	assert.False(t, isOutOfUse(testUID))
}

// Spec 103, "A user during one step": while no restricted user is free and
// another holder has one, a step waits, bounded by its context. When no user
// can become free, because each is out of use or refused, the step fails at
// once, and the error names each ID and the range.
func TestPoolExhaustedRange(t *testing.T) {
	requireIsolation(t)
	resetOutOfUse(t)
	ctx := context.Background()
	first := usableRange(t, 2)
	outLock, err := tryLockID(first)
	require.NoError(t, err)
	require.NotNil(t, outLock)
	keepOutOfUse(first, outLock)
	held, err := tryLockID(first + 1)
	require.NoError(t, err)
	require.NotNil(t, held)

	req := poolRequest(t, testWorkDir(t), first)
	var log bytes.Buffer
	req.Log = &log
	waitCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err = beginStep(t, waitCtx, req)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, log.String(), WaitingLine)

	// An account of the host has the second ID.
	unlockID(held)
	accounts := hostAccounts
	t.Cleanup(func() { hostAccounts = accounts })
	hostAccounts.passwd = func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(fmt.Sprintf("bob:x:%d:%d::/:/bin/sh\n", first+1, first+1))), nil
	}
	_, err = beginStep(t, ctx, poolRequest(t, testWorkDir(t), first))
	require.ErrorContains(t, err, fmt.Sprintf(`no restricted user of the range %d-%d (sandbox.uid %d, sandbox.size 2) can become free: `+
		`%d is out of use until the process exits; %d is refused: the restricted user ID %d is the user account "bob" of the host`,
		first, first+1, first, first, first+1, first+1))
}
