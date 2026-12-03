// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package browser

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
)

// A helper started under the browser is part of its recorded process tree.
// When the runtime ends the browser but leaves the helper behind, closing
// ends the helper before it returns, so the profile can be removed.
func TestCloseBrowserEndsHelpers(t *testing.T) {
	t.Parallel()

	browser, helperPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	tree := recordBrowserProcessTree(browser.Process.Pid, startedAt)
	t.Cleanup(tree.release)
	require.Equal(t, []int{min(browser.Process.Pid, helperPID), max(browser.Process.Pid, helperPID)}, tree.running())
	require.False(t, tree.exited())

	err := closeBrowser(context.Background(), browser.Process.Pid, startedAt, func(context.Context) error {
		if err := browser.Process.Kill(); err != nil {
			return err
		}
		_ = browser.Wait()
		return nil
	})
	require.NoError(t, err)
	assert.False(t, procutil.IsAlive(helperPID), "the helper is ended")
	assert.True(t, tree.exited())
}

// A browser that was ended before closing, as by a crash, leaves its helpers
// running under its old process ID. Closing still ends them.
func TestCloseBrowserEndsHelpersOfEndedBrowser(t *testing.T) {
	t.Parallel()

	browser, helperPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	require.NoError(t, browser.Process.Kill())
	_ = browser.Wait()

	err := closeBrowser(context.Background(), browser.Process.Pid, startedAt, func(context.Context) error { return nil })
	require.NoError(t, err)
	assert.False(t, procutil.IsAlive(helperPID), "the helper is ended")
}

// A process ID that no longer belongs to the browser identifies nothing, so
// closing leaves the process that holds it, and its children, alone.
func TestCloseBrowserLeavesReusedProcessIDAlone(t *testing.T) {
	t.Parallel()

	other, helperPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(other.Process.Pid)
	require.True(t, ok)

	require.Nil(t, recordBrowserProcessTree(other.Process.Pid, startedAt-1))
	require.Nil(t, recordBrowserProcessTree(other.Process.Pid, 0), "an unknown start time tracks nothing")

	err := closeBrowser(context.Background(), other.Process.Pid, startedAt-1, func(context.Context) error { return nil })
	require.NoError(t, err)
	assert.True(t, procutil.IsAlive(other.Process.Pid), "the process keeps running")
	assert.True(t, procutil.IsAlive(helperPID), "its child keeps running")
}

// A session's browser that exited long before the session closes may have
// passed its ID to another program. A child that program started looks like
// a helper the browser left, as the helper of the ended browser here does,
// so closing the session leaves it alone.
func TestExitSessionBrowserLeavesChildrenOfExitedBrowser(t *testing.T) {
	t.Parallel()

	browser, childPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	require.NoError(t, browser.Process.Kill())
	_ = browser.Wait()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	cdpURL := "http://" + listener.Addr().String()
	require.NoError(t, listener.Close())

	err = exitSessionBrowser(context.Background(), browserhost.Record{
		CDPURL:           cdpURL,
		BrowserPID:       browser.Process.Pid,
		BrowserStartedAt: startedAt,
	})
	require.NoError(t, err)
	assert.True(t, procutil.IsAlive(childPID), "the child keeps running")
}

// The browser runtime ends a launched browser with taskkill, whose exit
// status reports the processes it could not end. Once the browser and its
// helpers have exited, closing drops that status, the browser having gone as
// asked, and reports only what else went wrong.
func TestCloseBrowserDropsExitStatusOfExitedTree(t *testing.T) {
	t.Parallel()

	browser, helperPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	exitStatus := exec.Command("cmd", "/c", "exit 255").Run()
	require.ErrorAs(t, exitStatus, new(*exec.ExitError))
	profileErr := errors.New("remove profile: access is denied")

	err := closeBrowser(context.Background(), browser.Process.Pid, startedAt, func(context.Context) error {
		if err := browser.Process.Kill(); err != nil {
			return err
		}
		_ = browser.Wait()
		return errors.Join(exitStatus, profileErr)
	})
	require.ErrorIs(t, err, profileErr)
	assert.False(t, errors.As(err, new(*exec.ExitError)), "the exit status is dropped: %v", err)
	assert.False(t, procutil.IsAlive(helperPID), "the helper is ended")
}

// While the runtime is still closing, a tree that has exited does not end
// the close on Windows: the runtime ends helpers the tree did not record.
func TestCloseBrowserWaitsForRuntimeOnWindows(t *testing.T) {
	t.Parallel()

	browser := startSleeper(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	runtimeBlocked := make(chan struct{})
	closed := make(chan error, 1)
	go func() {
		closed <- closeBrowser(context.Background(), browser.Process.Pid, startedAt, func(context.Context) error {
			<-runtimeBlocked
			return nil
		})
	}()

	require.NoError(t, browser.Process.Kill())
	_ = browser.Wait()
	select {
	case err := <-closed:
		t.Fatalf("returned before the runtime closed: %v", err)
	case <-time.After(500 * time.Millisecond):
	}

	close(runtimeBlocked)
	select {
	case err := <-closed:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("did not return after the runtime closed")
	}
}

// A browser still running after the runtime returned, as after a reattached
// close that only asks the browser to close, is given time to finish on its
// own. Its helpers are ended once the browser has gone.
func TestCloseBrowserLeavesRunningBrowserToExit(t *testing.T) {
	t.Parallel()

	browser, helperPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	closed := make(chan error, 1)
	go func() {
		closed <- closeBrowser(context.Background(), browser.Process.Pid, startedAt, func(context.Context) error { return nil })
	}()

	time.Sleep(helperExitGrace + time.Second)
	select {
	case err := <-closed:
		t.Fatalf("returned while the browser was running: %v", err)
	default:
	}
	require.True(t, procutil.IsAlive(browser.Process.Pid), "the browser keeps running")
	require.True(t, procutil.IsAlive(helperPID), "the helper keeps running with it")

	require.NoError(t, browser.Process.Kill())
	_ = browser.Wait()
	// The helper's grace starts when the browser goes, not when closing began.
	time.Sleep(helperExitGrace / 2)
	require.True(t, procutil.IsAlive(helperPID), "the helper gets its grace")
	select {
	case err := <-closed:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("did not return after the browser exited")
	}
	assert.False(t, procutil.IsAlive(helperPID), "the helper is ended")
}

// A browser asked to close that is still running once its time to exit has
// passed is ended with its helpers, so closing a browser always ends it.
func TestCloseBrowserEndsBrowserThatDoesNotExit(t *testing.T) {
	t.Parallel()

	browser, helperPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	tree := recordBrowserProcessTree(browser.Process.Pid, startedAt)
	require.NotNil(t, tree)
	t.Cleanup(tree.release)
	tree.browserExit = helperExitGrace + time.Second

	require.NoError(t, tree.awaitExit(context.Background()))
	assert.False(t, procutil.IsAlive(browser.Process.Pid), "the browser is ended")
	assert.False(t, procutil.IsAlive(helperPID), "the helper is ended")
}

// A close with less time left than the browser's time to exit ends the
// browser early enough for its helpers to follow before the time runs out.
func TestCloseBrowserEndsBrowserWithinItsContext(t *testing.T) {
	t.Parallel()

	browser, helperPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	tree := recordBrowserProcessTree(browser.Process.Pid, startedAt)
	require.NotNil(t, tree)
	t.Cleanup(tree.release)
	ctx, cancel := context.WithTimeout(context.Background(), helperExitGrace+exitSettle+3*time.Second)
	defer cancel()

	require.NoError(t, tree.awaitExit(ctx))
	assert.False(t, procutil.IsAlive(browser.Process.Pid), "the browser is ended")
	assert.False(t, procutil.IsAlive(helperPID), "the helper is ended")
}

// A process still running when closing gives up is named with its program
// and helper type, so the error tells which one outlived the browser.
func TestBrowserProcessTreeNamesRunningProcesses(t *testing.T) {
	t.Parallel()

	browser, helperPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	tree := recordBrowserProcessTree(browser.Process.Pid, startedAt)
	require.NotNil(t, tree)
	t.Cleanup(tree.release)
	executable, err := os.Executable()
	require.NoError(t, err)
	program := filepath.Base(executable)

	described := tree.describeRunning()
	assert.Contains(t, described, fmt.Sprintf("%d (%s)", browser.Process.Pid, program))
	assert.Contains(t, described, fmt.Sprintf("%d (%s sleeper)", helperPID, program))
}

// startSleeperTree starts a process that stands in for a browser and a child
// of it that stands in for a helper, and returns the child's process ID.
func startSleeperTree(t *testing.T) (*exec.Cmd, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestSleeperHelper$")
	cmd.Env = append(os.Environ(), sleeperHelperEnv+"=tree")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	var helperPID int
	_, err = fmt.Fscanf(bufio.NewReader(stdout), "SLEEPER %d\n", &helperPID)
	require.NoError(t, err)
	t.Cleanup(func() {
		if helper, err := os.FindProcess(helperPID); err == nil {
			_ = helper.Kill()
		}
	})
	return cmd, helperPID
}

// The runtime's close waits for every process that inherited the browser's
// output, and once the browser has exited the runtime can no longer reach
// the helpers it left. Closing ends those helpers while the runtime closes,
// so the runtime's close returns.
func TestCloseBrowserEndsHelpersTheRuntimeWaitsFor(t *testing.T) {
	t.Parallel()

	browser, helperPID := startSleeperTree(t)
	startedAt, ok := procutil.StartTime(browser.Process.Pid)
	require.True(t, ok)
	require.NoError(t, browser.Process.Kill())
	_ = browser.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), helperExitTimeout)
	defer cancel()

	err := closeBrowser(ctx, browser.Process.Pid, startedAt, func(ctx context.Context) error {
		for procutil.IsAlive(helperPID) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(exitPollInterval):
			}
		}
		return nil
	})
	require.NoError(t, err)
	assert.False(t, procutil.IsAlive(helperPID), "the helper is ended")
}
