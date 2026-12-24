// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package owner_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// The tests of this package run real sandboxes; the documentation of the
// package tells how. Without DAGU_SANDBOX_TEST, they skip. With it, a host
// that cannot start a sandbox fails them.

const (
	// clientMode runs the test binary as a step's Dagu process.
	clientMode = "sandbox-test-client"
	// dialMode runs the test binary as a program in a sandbox that
	// connects to a Unix socket.
	dialMode = "sandbox-test-dial"
	// serveMode runs the test binary as a program in a sandbox that
	// listens on a Unix socket.
	serveMode = "sandbox-test-serve"
	// takeMode runs the test binary as a program in a sandbox that tries
	// to take the descriptors of init.
	takeMode = "sandbox-test-take"
	// testIdle is how long a sandbox stays idle in these tests.
	testIdle = 3 * time.Second
	// testSaveDelay is how long a named sandbox stays idle in these tests
	// before its owner saves it.
	testSaveDelay = time.Second
)

// Images of the tests, from the mirror of Docker Hub by Google, which does
// not limit anonymous pulls as Docker Hub does.
var (
	alpine  = envOr("DAGU_SANDBOX_TEST_IMAGE", "mirror.gcr.io/library/alpine:3.22")
	busybox = envOr("DAGU_SANDBOX_TEST_IMAGE2", "mirror.gcr.io/library/busybox:1.37")
)

// host is the host of every test, which shares its images.
var host owner.Host

func TestMain(m *testing.M) {
	owner.SetIdleTimeout(testIdle)
	owner.SetSaveDelay(testSaveDelay)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case owner.OwnerCommand:
			if err := owner.Serve(os.Stdin, os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		case clientMode:
			os.Exit(clientMain())
		case dialMode:
			os.Exit(dialMain())
		case serveMode:
			os.Exit(serveMain())
		case takeMode:
			takeInit()
			os.Exit(0)
		}
	}
	dir, err := os.MkdirTemp("", "dagu-sandbox-test-")
	if err != nil {
		panic(err)
	}
	host = owner.Host{Dir: dir, MaxDisk: 1 << 30}
	code := m.Run()
	// Owners end once their sandboxes are idle.
	if err := awaitNoOwner(dir, 2*time.Minute); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func envOr(name, value string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return value
}

// requireHost skips the test unless DAGU_SANDBOX_TEST is set, and fails it
// when the host cannot start a sandbox.
func requireHost(t *testing.T) {
	t.Helper()
	if os.Getenv("DAGU_SANDBOX_TEST") == "" {
		t.Skip("set DAGU_SANDBOX_TEST to run real sandboxes")
	}
	require.NoError(t, owner.Check())
}

// named returns the request of a step for the sandbox name, with the
// defaults of Spec 117 but a smaller disk.
func named(name string) owner.Request {
	return owner.Request{
		Namespace: "default",
		Sandbox:   ir.Sandbox{Name: name, Image: alpine, CPUs: 2, Memory: 1 << 30, Disk: 256 << 20},
		Log:       io.Discard,
	}
}

// namedDir returns the folder of the sandbox name of the namespace default.
func namedDir(name string) string {
	return filepath.Join(host.Dir, "named", "default", name)
}

func open(t *testing.T, req owner.Request) *owner.Sandbox {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sb, err := owner.Open(ctx, host, req)
	require.NoError(t, err)
	return sb
}

// sh runs script with /bin/sh in sb, and returns its output.
func sh(t *testing.T, sb *owner.Sandbox, script string, shares ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd, err := sb.Command(ctx, shares, "/bin/sh", "-c", script)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	cmd.Env, cmd.Dir = sb.Env(), "/"
	if len(shares) > 0 {
		cmd.Dir = shares[0]
	}
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	return out.String(), err
}

// mustSh runs script, which must succeed, and returns its output without
// the final newline.
func mustSh(t *testing.T, sb *owner.Sandbox, script string, shares ...string) string {
	t.Helper()
	out, err := sh(t, sb, script, shares...)
	require.NoError(t, err, out)
	return strings.TrimSuffix(out, "\n")
}

// processes returns the processes of this host whose command line holds
// all of parts.
func processes(parts ...string) []int {
	entries, _ := os.ReadDir("/proc")
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		line := string(bytes.ReplaceAll(cmdline, []byte{0}, []byte{' '}))
		match := true
		for _, part := range parts {
			match = match && strings.Contains(line, part)
		}
		if match {
			pids = append(pids, pid)
		}
	}
	return pids
}

// owners returns the processes that hold the lock of the owner of the
// sandbox in dir. A child that an owner forks has the file open until it
// runs its program, but /proc/locks names only the process that took the
// lock.
func owners(dir string) []int {
	var st syscall.Stat_t
	if syscall.Stat(filepath.Join(dir, "owner.lock"), &st) != nil {
		return nil
	}
	file := fmt.Sprintf("%02x:%02x:%d", unix.Major(st.Dev), unix.Minor(st.Dev), st.Ino)
	data, err := os.ReadFile("/proc/locks")
	if err != nil {
		panic(err)
	}
	var pids []int
	for line := range strings.Lines(string(data)) {
		// "1: FLOCK  ADVISORY  WRITE 42 00:2f:1234 0 EOF", where a process
		// that waits for the lock has "->" before FLOCK.
		f := strings.Fields(line)
		if len(f) > 5 && f[1] == "FLOCK" && f[5] == file {
			pid, _ := strconv.Atoi(f[4])
			pids = append(pids, pid)
		}
	}
	return pids
}

// sandboxProcesses returns the processes of runsc for the sandbox in dir.
func sandboxProcesses(dir string) []int {
	return processes(filepath.Join(dir, "sandbox"))
}

// eventually waits until cond holds, for up to timeout.
func eventually(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("after %s: %s", timeout, what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func awaitNoOwner(dir string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var left []int
		for _, pid := range processes(owner.OwnerCommand) {
			if fds, err := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "fd")); err == nil {
				for _, fd := range fds {
					target, _ := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "fd", fd.Name()))
					if strings.HasPrefix(target, dir) {
						left = append(left, pid)
						break
					}
				}
			}
		}
		if len(left) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("owners %v still run after %s", left, timeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// client is the configuration of a test binary in clientMode.
type client struct {
	Host    owner.Host
	Request owner.Request
	Script  string
}

// startClient runs the test binary as a step's Dagu process that runs
// script in the sandbox of req on h, and returns once the script printed
// its first line.
func startClient(t *testing.T, h owner.Host, req owner.Request, script string) *exec.Cmd {
	t.Helper()
	req.Log = nil
	config, err := json.Marshal(client{Host: h, Request: req, Script: script})
	require.NoError(t, err)
	cmd := exec.Command(os.Args[0], clientMode)
	cmd.Stdin = bytes.NewReader(config)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err, "the client printed nothing")
	require.NotEmpty(t, strings.TrimSpace(line))
	return cmd
}

func clientMain() int {
	var c client
	if err := json.NewDecoder(os.Stdin).Decode(&c); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	c.Request.Log = os.Stderr
	ctx := context.Background()
	sb, err := owner.Open(ctx, c.Host, c.Request)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer func() { _ = sb.Close() }()
	cmd, err := sb.Command(ctx, nil, "/bin/sh", "-c", c.Script)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = sb.Env(), "/", os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if exit, ok := errors.AsType[*guest.ExitError](err); ok {
			return exit.Code
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}

// dialMain connects to the Unix socket that its argument names, and copies
// what it reads to stdout.
func dialMain() int {
	fmt.Println("dial", os.Args[2])
	conn, err := net.Dial("unix", os.Args[2])
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.Copy(os.Stdout, conn)
	return 0
}

// serveMain listens on the Unix socket that its argument names, prints a
// line once it listens, and answers the first connection with "sandbox".
func serveMain() int {
	l, err := net.Listen("unix", os.Args[2])
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer func() { _ = l.Close() }()
	fmt.Println("listening")
	conn, err := l.Accept()
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "sandbox\n"); err != nil {
		fmt.Println(err)
		return 1
	}
	return 0
}

// serveHost listens on the Unix socket addr of the host, a path or an
// abstract name after @, and counts the connections that it takes in
// conns.
func serveHost(t *testing.T, addr string, conns *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("unix", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			_ = conn.Close()
		}
	}()
}

// hostPipe makes a named pipe at path, and holds it open both ways with a
// line in it, for a reader in a sandbox.
func hostPipe(t *testing.T, path string) *os.File {
	t.Helper()
	require.NoError(t, unix.Mkfifo(path, 0o600))
	pipe, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = pipe.Close() })
	_, err = pipe.WriteString("host\n")
	require.NoError(t, err)
	return pipe
}

// takeInit turns Yama off, as root of the sandbox can, then tries each way
// to the descriptors of init, and prints how each went.
func takeInit() {
	const initPID = 1
	fmt.Println("yama:", outcome(os.WriteFile("/proc/sys/kernel/yama/ptrace_scope", []byte("0"), 0)))
	// A seized process does not stop, and the tracer ends at once.
	fmt.Println("trace:", outcome(unix.PtraceSeize(initPID)))
	fmt.Println("mem:", outcome(openFile(fmt.Sprintf("/proc/%d/mem", initPID))))
	fmt.Println("getfd:", outcome(takeFD(initPID)))
	fmt.Println("fd:", outcome(openFD(initPID)))
}

// outcome returns "ok" for a nil err, and otherwise the text of its errno,
// or of err if it has none.
func outcome(err error) string {
	if err == nil {
		return "ok"
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno.Error()
	}
	return err.Error()
}

// openFile opens path to read and write, and closes it.
func openFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// takeFD takes the lowest descriptor of process pid with pidfd_getfd.
func takeFD(pid int) error {
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(pidfd) }()
	for fd := range 1024 {
		taken, err := unix.PidfdGetfd(pidfd, fd, 0)
		if errors.Is(err, unix.EBADF) {
			continue
		}
		if err != nil {
			return err
		}
		return unix.Close(taken)
	}
	return fmt.Errorf("process %d has no descriptor below 1024", pid)
}

// openFD opens the lowest descriptor of process pid through /proc, to read
// and write.
func openFD(pid int) error {
	for fd := range 1024 {
		err := openFile(fmt.Sprintf("/proc/%d/fd/%d", pid, fd))
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return fmt.Errorf("process %d has no descriptor below 1024", pid)
}

// kill9 kills the process pid with SIGKILL.
func kill9(t *testing.T, pid int) {
	t.Helper()
	require.NoError(t, syscall.Kill(pid, syscall.SIGKILL))
}
