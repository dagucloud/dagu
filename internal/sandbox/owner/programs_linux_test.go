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
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// Modes of the test binary as a program in a sandbox that only the tests on
// Linux use.
const (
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
	case shmMode:
		return shmMain(), true
	}
	return 0, false
}

// shmMain writes as many MiB of shared memory of System V as its argument
// names, in segments of 1 MiB, which keep the memory once the program
// ends. The kernel of the VM refuses a segment larger than its memory.
func shmMain() int {
	mib, err := strconv.Atoi(os.Args[2])
	if err != nil {
		fmt.Println(err)
		return 1
	}
	for range mib {
		id, err := unix.SysvShmGet(unix.IPC_PRIVATE, 1<<20, unix.IPC_CREAT|0o600)
		if err != nil {
			fmt.Println(err)
			return 1
		}
		mem, err := unix.SysvShmAttach(id, 0, 0)
		if err != nil {
			fmt.Println(err)
			return 1
		}
		for i := 0; i < len(mem); i += os.Getpagesize() {
			mem[i] = 1
		}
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
