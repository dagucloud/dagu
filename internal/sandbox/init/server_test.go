// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// The tests run one server in the test process, which reaps every child of
// the process, as init does in a sandbox.
var (
	testServer *server
	// streams are the session streams that the server opened, at the end of
	// the host.
	streams = make(chan net.Conn)
	// serviceStreams are its service streams.
	serviceStreams = make(chan net.Conn)
)

func TestMain(m *testing.M) {
	// The test binary makes the stage of shares, as init does.
	if slices.Equal(os.Args[1:], []string{stageArg}) {
		holdStage()
		return
	}
	// The process adopts the processes that a command leaves, as init does.
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testServer = newServer(func(kind wire.Kind) (net.Conn, error) {
		initEnd, hostEnd := net.Pipe()
		if kind == wire.KindService {
			serviceStreams <- hostEnd
		} else {
			streams <- hostEnd
		}
		return initEnd, nil
	})
	// The records of setups lie in a folder of the test.
	setupDir, err := os.MkdirTemp("", "setups")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testServer.setups = newSetups(setupDir)
	go func() { _ = testServer.serve() }()
	code := m.Run()
	_ = os.RemoveAll(setupDir)
	os.Exit(code)
}

// command returns a command of the server, with the PATH of the test.
func command(t *testing.T, ctx context.Context, name string, arg ...string) *guest.Cmd {
	t.Helper()
	cmd := guest.Command(ctx, <-streams, name, arg...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	cmd.Dir = t.TempDir()
	return cmd
}

// firstLine returns the first line that cmd writes, and discards the rest of
// its output.
func firstLine(t *testing.T, cmd *guest.Cmd) func() string {
	t.Helper()
	r, w := io.Pipe()
	// Closing the reader ends the copy below, and fails the writes of a
	// command that a failed test left running instead of blocking them.
	t.Cleanup(func() { _ = r.Close() })
	cmd.Stdout = w
	lines := bufio.NewReader(r)
	return func() string {
		line, err := lines.ReadString('\n')
		require.NoError(t, err)
		go func() { _, _ = io.Copy(io.Discard, r) }()
		return strings.TrimSpace(line)
	}
}

func pidOf(t *testing.T, text string) int {
	t.Helper()
	pid, err := strconv.Atoi(text)
	require.NoError(t, err)
	return pid
}

func requireGone(t *testing.T, pid int) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
		return errors.Is(err, os.ErrNotExist)
	}, 5*time.Second, 10*time.Millisecond, "process %d still runs", pid)
}

func TestRun(t *testing.T) {
	cmd := command(t, context.Background(), "sh", "-c", "echo out; echo err >&2; exit 3")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitErr *guest.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 3, exitErr.Code)
	assert.Equal(t, "out\n", stdout.String())
	assert.Equal(t, "err\n", stderr.String())
}

// TestServices checks that a program reaches a service of its command at the
// port of the host on 127.0.0.1, only while the command runs, and that a port
// that is taken in the sandbox fails the start.
func TestServices(t *testing.T) {
	taken, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	port := taken.Addr().(*net.TCPAddr).Port

	cmd := command(t, context.Background(), "true")
	cmd.Services = []int{port}
	require.ErrorContains(t, cmd.Run(), fmt.Sprintf("needs port %d of the sandbox", port))
	require.NoError(t, taken.Close())

	cmd = command(t, context.Background(), "cat")
	cmd.Services = []int{port}
	input, stdin := io.Pipe()
	cmd.Stdin = input
	require.NoError(t, cmd.Start())
	address := taken.Addr().String()
	conn, err := net.Dial("tcp4", address)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	stream := <-serviceStreams
	m, err := wire.NewHostReader(stream).Read()
	require.NoError(t, err)
	assert.Equal(t, wire.DialService{Port: port}, m)
	require.NoError(t, wire.NewWriter(stream).Write(wire.Answer{}))
	_, err = stream.Write([]byte("hello"))
	require.NoError(t, err)
	got := make([]byte, 5)
	_, err = io.ReadFull(conn, got)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(got))

	require.NoError(t, stdin.Close())
	require.NoError(t, cmd.Wait())
	_, err = net.Dial("tcp4", address)
	require.ErrorIs(t, err, syscall.ECONNREFUSED)
	// The host has not ended the stream yet.
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = conn.Read(got)
	require.ErrorIs(t, err, io.EOF)
}

// TestInput sends more input than the window of input, to a command that
// takes it slowly.
func TestInput(t *testing.T) {
	input := make([]byte, 4*wire.StdinWindow+5)
	_, _ = rand.Read(input)
	cmd := command(t, context.Background(), "sh", "-c", "sleep 0.2; cat")
	cmd.Stdin = bytes.NewReader(input)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	require.NoError(t, cmd.Run())
	assert.True(t, bytes.Equal(input, stdout.Bytes()), "the output differs from the input")
}

// A command without input reads /dev/null, as on the host: some programs, such
// as rg, search their input instead of the working directory when it is a
// pipe.
func TestNoInput(t *testing.T) {
	cmd := command(t, context.Background(), "sh", "-c", "test -c /dev/stdin && cat")
	require.NoError(t, cmd.Run())
}

func TestStartFails(t *testing.T) {
	err := command(t, context.Background(), "no-such-program").Run()
	assert.ErrorContains(t, err, `"no-such-program" is not in the PATH`)

	cmd := command(t, context.Background(), "true")
	cmd.Exclude = []string{"../outside"}
	assert.ErrorContains(t, cmd.Run(), "not a path below the working directory")
}

// A command whose configuration of git init cannot keep, as through a
// symbolic link at /etc/gitconfig, runs, and its client hears why. So does
// a setup that runs.
func TestGitConfigNotKept(t *testing.T) {
	g, system, _ := gitRoot(t)
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "gitconfig"), system))
	kept := testServer.git
	testServer.git = g
	t.Cleanup(func() { testServer.git = kept })

	for kind, setupName := range map[string]string{"command": "", "setup": newSetupName()} {
		cmd := command(t, context.Background(), "true")
		cmd.Setup = setupName
		cmd.GitConfig = "[user]\n\tname = Ann\n"
		var reasons []string
		cmd.GitConfigFailed = func(reason string) { reasons = append(reasons, reason) }
		require.NoError(t, cmd.Run(), kind)
		assert.Equal(t, []string{"/etc/gitconfig is a symbolic link"}, reasons, kind)
	}
}

// TestLookUp checks that init finds a name in the PATH, and a path, absolute
// or relative to the folder, only when it leads to an executable regular
// file.
func TestLookUp(t *testing.T) {
	dir := t.TempDir()
	for name, mode := range map[string]os.FileMode{"tool": 0o755, "data": 0o644} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, mode))
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "folder"), 0o755))
	cmd := command(t, context.Background(), "tool")
	cmd.Env, cmd.Dir = []string{"PATH=/no-such-folder:" + dir}, dir

	paths, err := cmd.LookUp("tool", "missing", filepath.Join(dir, "tool"), "data", "./tool", filepath.Join(dir, "folder"))
	require.NoError(t, err)
	tool := filepath.Join(dir, "tool")
	assert.Equal(t, []string{tool, "", tool, "", tool, ""}, paths)
}

// TestGroupEndsWithCommand checks that the processes that a command leaves
// in its group end with it, and that no other command ends with it.
func TestGroupEndsWithCommand(t *testing.T) {
	other := command(t, context.Background(), "sleep", "1000")
	require.NoError(t, other.Start())
	otherDone := make(chan error, 1)
	go func() { otherDone <- other.Wait() }()

	cmd := command(t, context.Background(), "sh", "-c", "sleep 1000 & echo $!")
	line := firstLine(t, cmd)
	require.NoError(t, cmd.Start())
	left := pidOf(t, line())
	require.NoError(t, cmd.Wait())
	requireGone(t, left)

	select {
	case err := <-otherDone:
		t.Fatalf("the other command ended: %v", err)
	default:
	}
	require.NoError(t, other.Signal(syscall.SIGTERM))
	assert.EqualError(t, <-otherDone, "signal: SIGTERM")
}

func TestSignalReachesGroup(t *testing.T) {
	cmd := command(t, context.Background(), "sh", "-c", "sleep 1000 & echo $!; wait")
	line := firstLine(t, cmd)
	require.NoError(t, cmd.Start())
	child := pidOf(t, line())
	require.NoError(t, cmd.Signal(syscall.SIGTERM))
	assert.EqualError(t, cmd.Wait(), "signal: SIGTERM")
	requireGone(t, child)
}

func TestContextKillsGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cmd := command(t, ctx, "sh", "-c", "trap '' TERM; sleep 1000 & echo $!; wait")
	line := firstLine(t, cmd)
	require.NoError(t, cmd.Start())
	child := pidOf(t, line())
	cancel()
	assert.EqualError(t, cmd.Wait(), "signal: SIGKILL")
	requireGone(t, child)
}

// TestLostStreamKills checks that a command ends when the host loses its
// stream, and that Started names the process of the command.
func TestLostStreamKills(t *testing.T) {
	stream := <-streams
	w, r := wire.NewWriter(stream), wire.NewHostReader(stream)
	require.NoError(t, w.Write(wire.Start{
		Args: []string{"sh", "-c", "echo $$; exec sleep 1000"},
		Env:  []string{"PATH=" + os.Getenv("PATH")},
		Dir:  t.TempDir(),
	}))
	m, err := r.Read()
	require.NoError(t, err)
	started, ok := m.(wire.Started)
	require.True(t, ok, "%T", m)
	var output []byte
	for !bytes.Contains(output, []byte("\n")) {
		m, err := r.Read()
		require.NoError(t, err)
		if out, ok := m.(wire.Stdout); ok {
			output = append(output, out...)
		}
	}
	pid := pidOf(t, strings.TrimSpace(string(output)))
	assert.Equal(t, pid, started.Pid)
	require.NoError(t, stream.Close())
	requireGone(t, pid)
}

// stallOnce returns a writer that waits past drainDelay at its first write,
// as a host that writes the output to slow storage does, and counts the
// bytes.
func stallOnce(written *int) io.Writer {
	var once sync.Once
	return writerFunc(func(p []byte) (int, error) {
		once.Do(func() { time.Sleep(drainDelay + 500*time.Millisecond) })
		*written += len(p)
		return len(p), nil
	})
}

// outputSize is more than a pipe holds, and less than the pipe, a read that
// the host holds, and a read that init holds: a command that writes it ends
// while the host stalls, with output left in the pipe.
const outputSize = 68 << 10

// TestSlowHost checks that the host gets all the output of a command that
// ended while the host did not read it.
func TestSlowHost(t *testing.T) {
	cmd := command(t, context.Background(), "head", "-c", strconv.Itoa(outputSize), "/dev/zero")
	var written int
	cmd.Stdout = stallOnce(&written)
	require.NoError(t, cmd.Run())
	assert.Equal(t, outputSize, written)
}

// TestOutputHeldOpen checks that a process that left the group of a command
// and holds its output open does not hold the end of the command, and that
// the host still gets what the command wrote.
func TestOutputHeldOpen(t *testing.T) {
	// The command goes on once the process has left its group: the shell reads
	// the PID until sleep closes the pipe that carries it.
	script := "exec 3>&1; echo $(setsid sh -c 'echo $$; exec sleep 1000 >&3' &); head -c " +
		strconv.Itoa(outputSize) + " /dev/zero"
	cmd := command(t, context.Background(), "sh", "-c", script)
	var written int
	var pidLine string
	stall := stallOnce(&written)
	cmd.Stdout = writerFunc(func(p []byte) (int, error) {
		if pidLine == "" {
			pidLine, _, _ = strings.Cut(string(p), "\n")
		}
		return stall.Write(p)
	})
	start := time.Now()
	require.NoError(t, cmd.Run())
	assert.Less(t, time.Since(start), 5*time.Second)
	left := pidOf(t, pidLine)
	require.NoError(t, syscall.Kill(left, syscall.SIGKILL))
	requireGone(t, left)
	assert.Equal(t, len(pidLine)+1+outputSize, written)
}

// TestServeBacksOff checks that init does not spin when the host closes
// each stream that waits for a command, as a host of another version does.
func TestServeBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var dials atomic.Int32
		var gone atomic.Bool
		s := &server{dial: func(wire.Kind) (net.Conn, error) {
			if dials.Add(1) > 100 || gone.Load() {
				return nil, errors.New("the host is gone")
			}
			initEnd, hostEnd := net.Pipe()
			_ = hostEnd.Close()
			return initEnd, nil
		}}
		served := make(chan error, 1)
		go func() { served <- s.serve() }()
		time.Sleep(time.Second)
		assert.LessOrEqual(t, dials.Load(), int32(10))
		gone.Store(true)
		assert.Error(t, <-served)
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestTerminal(t *testing.T) {
	cmd := command(t, context.Background(), "sh", "-c", "tty; stty size")
	cmd.Terminal = &guest.TerminalSize{Rows: 24, Cols: 80}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	require.NoError(t, cmd.Run())
	assert.Contains(t, stdout.String(), "/dev/pts/")
	assert.Contains(t, stdout.String(), "24 80")
}

// TestRefusals checks that a command hears of each refused destination once.
func TestRefusals(t *testing.T) {
	cmd := command(t, context.Background(), "sleep", "1000")
	heard := make(chan guest.Refusal, 10)
	cmd.Refused = func(r guest.Refusal) { heard <- r }
	require.NoError(t, cmd.Start())
	for _, r := range []wire.Refused{
		{Host: "example.com", Port: 443, Reason: sandbox.ErrNotListed},
		{Host: "example.com", Port: 443, Reason: sandbox.ErrNotListed},
		{Host: "example.com", Port: 80, Reason: sandbox.ErrNotListed},
	} {
		testServer.listeners.refused(r)
	}
	require.NoError(t, cmd.Signal(syscall.SIGKILL))
	assert.Error(t, cmd.Wait())
	close(heard)
	var got []guest.Refusal
	for r := range heard {
		got = append(got, r)
	}
	assert.Equal(t, []guest.Refusal{
		{Host: "example.com", Port: 443, Reason: sandbox.ErrNotListed},
		{Host: "example.com", Port: 80, Reason: sandbox.ErrNotListed},
	}, got)
}
