// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build unix

package spec102_namespaces_test

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/stretchr/testify/require"
)

// TestStartTellsWaitOnTerminal proves Spec 102 "First Start": dagu start on
// a terminal, while a scheduler migrates and waits for a v2 scheduler, keeps
// one line up to date that names what the migration waits for. Ctrl+C
// erases the line before the signal ends the command. Once the migration
// is done, the line is erased and the run goes on.
func TestStartTellsWaitOnTerminal(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	home := filepath.Join(t.TempDir(), "dagu")
	env := []string{"DAGU_HOME=" + home, "TERM=xterm"}
	entry := registerV2Scheduler(t, home)
	dag := writeDAGFile(t, filepath.Join(t.TempDir(), "greet.yaml"), "steps:\n  - id: greet\n    run: echo hello\n")
	port := harness.FreePort(t)
	scheduler := dagu.StartWithEnv(append(env, fmt.Sprintf("DAGU_SCHEDULER_PORT=%d", port)), "scheduler")
	waitForHealth(t, scheduler, fmt.Sprintf("http://127.0.0.1:%d", port), func(body string) bool {
		now := time.Now()
		require.NoError(t, os.Chtimes(entry, now, now))
		return strings.Contains(body, `"phase":"waiting-for-v2"`)
	})
	line := "Updating data: waiting for v2 (scheduler v2-scheduler on old-host)"

	interrupted := startOnTerminal(t, dagu.Command(env, "start", dag))
	interrupted.await(t, line)
	interrupted.write(t, "\x03")
	state := interrupted.wait(t)
	require.True(t, state.Signaled() && state.Signal() == syscall.SIGINT, "the command ended with %v", state)
	require.True(t, strings.HasSuffix(interrupted.output(), "\r\033[K"), "the line stayed: %q", interrupted.output())

	finished := startOnTerminal(t, dagu.Command(env, "start", dag))
	finished.await(t, line)
	require.NoError(t, os.Remove(entry))
	state = finished.wait(t)
	require.Zero(t, state.ExitStatus(), finished.output())
	require.Contains(t, finished.output(), "\r\033[K▶ greet", "the run did not start where the line was")
}

// terminal is a command whose standard streams are a terminal.
type terminal struct {
	cmd    *exec.Cmd
	master *os.File
	mu     sync.Mutex
	out    strings.Builder
	copied chan struct{}
}

// startOnTerminal starts cmd on a terminal of 200 columns, as the
// controlling terminal of a session of its own.
func startOnTerminal(t *testing.T, cmd *exec.Cmd) *terminal {
	t.Helper()
	master, tty, err := pty.Open()
	require.NoError(t, err)
	t.Cleanup(func() { _ = master.Close() })
	require.NoError(t, pty.Setsize(master, &pty.Winsize{Rows: 24, Cols: 200}))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	require.NoError(t, cmd.Start())
	require.NoError(t, tty.Close())
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	term := &terminal{cmd: cmd, master: master, copied: make(chan struct{})}
	go func() {
		defer close(term.copied)
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			term.mu.Lock()
			term.out.Write(buf[:n])
			term.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return term
}

func (c *terminal) output() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.out.String()
}

// await waits until the terminal shows text.
func (c *terminal) await(t *testing.T, text string) {
	t.Helper()
	require.Eventually(t, func() bool { return strings.Contains(c.output(), text) },
		harness.WaitTimeout(t), 50*time.Millisecond, "the terminal did not show %q: %q", text, c.output())
}

// write types text on the terminal.
func (c *terminal) write(t *testing.T, text string) {
	t.Helper()
	_, err := io.WriteString(c.master, text)
	require.NoError(t, err)
}

// wait waits for the command to end and for its output to be read, and
// returns how it ended. A command that does not end is killed.
func (c *terminal) wait(t *testing.T) syscall.WaitStatus {
	t.Helper()
	ended := make(chan error, 1)
	go func() { ended <- c.cmd.Wait() }()
	var err error
	select {
	case err = <-ended:
	case <-time.After(harness.WaitTimeout(t)):
		_ = c.cmd.Process.Kill()
		<-ended
		t.Fatalf("the command did not end: %q", c.output())
	}
	if err != nil {
		_, exited := errors.AsType[*exec.ExitError](err)
		require.True(t, exited, "%v", err)
	}
	select {
	case <-c.copied:
	case <-time.After(harness.WaitTimeout(t)):
	}
	return c.cmd.ProcessState.Sys().(syscall.WaitStatus)
}
