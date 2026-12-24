// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner_test

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// The test binary runs as a program in a gVisor sandbox in these modes.
const (
	// dialMode runs the test binary as a program in a sandbox that
	// connects to a Unix socket.
	dialMode = "sandbox-test-dial"
	// serveMode runs the test binary as a program in a sandbox that
	// listens on a Unix socket.
	serveMode = "sandbox-test-serve"
	// takeMode runs the test binary as a program in a sandbox that tries
	// to take the descriptors of init.
	takeMode = "sandbox-test-take"
)

// sandboxProgram runs the test binary as the program of a sandbox that
// args name, and reports whether they name one.
func sandboxProgram(args []string) (int, bool) {
	switch args[0] {
	case dialMode:
		return dialMain(), true
	case serveMode:
		return serveMain(), true
	case takeMode:
		takeInit()
		return 0, true
	}
	return 0, false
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
