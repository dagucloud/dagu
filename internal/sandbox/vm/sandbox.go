// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

const (
	// startTimeout bounds the wait for the console of init, and then for
	// its first stream.
	startTimeout = time.Minute
	// stopTimeout bounds the wait for the VM to power off once the console
	// closed. Init waits five seconds for the processes to end, and then
	// writes the disk.
	stopTimeout = 30 * time.Second
	// outputTail is how much of what the helper and init print an error
	// keeps.
	outputTail = 4 << 10
)

// The files of a sandbox in its folder.
const (
	diskFile      = "disk.img"
	hostSocket    = "host.sock"
	consoleSocket = "console.sock"
	// filesDir holds a folder for each file that the sandbox shares, with
	// a hard link of the file, since the helper shares only folders.
	filesDir = "files"
)

// Config describes a sandbox to start.
type Config struct {
	Programs Programs
	// Dir is the folder of the sandbox. It keeps the disk of the sandbox,
	// which keeps what the sandbox writes to its files, from one start to
	// the next.
	Dir string
	// RootFS is the EROFS file of the image.
	RootFS string
	// CPUs, Memory, and Disk are the limits of the sandbox: the CPUs, and
	// the bytes of memory and of disk of the VM. A larger Disk than at the
	// last start grows the disk; a smaller one fails the start.
	CPUs   int
	Memory int64
	Disk   int64
	// Log receives what the helper and init print.
	Log io.Writer
}

// Sandbox is a running sandbox VM. Its methods can be called at the same
// time.
type Sandbox struct {
	cfg Config
	// restored tells whether the disk held the files of an earlier start.
	restored bool

	host    *net.UnixListener
	console net.Conn
	// first is the stream that init opened first, until Accept returns it.
	first net.Conn

	helper *exec.Cmd
	// output keeps the end of what the helper and init printed, for errors.
	output *sandbox.Tail
	done   chan struct{}
	// err is why the sandbox ended, set before done closes.
	err error

	mu       sync.Mutex
	stopping bool
	// requests and replies are the standard input and output of the
	// helper, which carry the requests to share a folder.
	requests io.WriteCloser
	replies  *bufio.Reader
	shared   map[fileID]string
	shares   int
}

// Start starts the sandbox VM with its disk of the last start, and returns
// once init runs in it; Restored tells whether the disk held the files of an
// earlier start. A disk that is larger than Disk stays for a later start,
// and Start fails.
func Start(ctx context.Context, cfg Config) (*Sandbox, error) {
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	// The links of the files that a sandbox that ended at once shared.
	if err := os.RemoveAll(filepath.Join(cfg.Dir, filesDir)); err != nil {
		return nil, err
	}
	restored, err := prepareDisk(filepath.Join(cfg.Dir, diskFile), cfg.Disk)
	if err != nil {
		return nil, err
	}
	host, err := sandbox.ListenUnix(cfg.Dir, hostSocket)
	if err != nil {
		return nil, fmt.Errorf("listen for the streams of init: %w", err)
	}
	console, err := sandbox.ListenUnix(cfg.Dir, consoleSocket)
	if err != nil {
		_ = host.Close()
		return nil, fmt.Errorf("listen for the console of init: %w", err)
	}
	defer func() { _ = console.Close() }()
	s := &Sandbox{
		cfg:      cfg,
		restored: restored,
		host:     host,
		output:   sandbox.NewTail(outputTail),
		done:     make(chan struct{}),
		shared:   map[fileID]string{},
	}
	if err := s.launch(); err != nil {
		_ = host.Close()
		return nil, fmt.Errorf("start the helper of the VM: %w", err)
	}
	if err := s.awaitInit(ctx, console); err != nil {
		s.Kill()
		return nil, err
	}
	return s, nil
}

// launch starts the helper, which runs the VM until its standard input
// closes, as when this process ends. The helper reaches the sockets of the
// sandbox by their names in its working folder, since their paths may be
// too long for a socket.
func (s *Sandbox) launch() error {
	p := s.cfg.Programs
	cmd := exec.Command(p.Helper(), //nolint:gosec // the helper of this release, verified
		"--kernel", p.Kernel(),
		"--initrd", p.Initrd(),
		"--root", s.cfg.RootFS,
		"--disk", filepath.Join(s.cfg.Dir, diskFile),
		"--cpus", strconv.Itoa(min(s.cfg.CPUs, runtime.NumCPU())),
		"--memory", strconv.FormatInt(s.cfg.Memory>>20, 10),
		"--host", hostSocket,
		"--console", consoleSocket,
	)
	cmd.Dir = s.cfg.Dir
	cmd.Env = []string{}
	cmd.Stderr = io.MultiWriter(s.cfg.Log, s.output)
	requests, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	replies, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	s.helper, s.requests, s.replies = cmd, requests, bufio.NewReader(replies)
	go func() { s.end(cmd.Wait()) }()
	return nil
}

// awaitInit waits until init opened the console, and then its first
// stream. It sets the clock of the VM once the console is open, and keeps
// it right while the VM runs.
func (s *Sandbox) awaitInit(ctx context.Context, console *net.UnixListener) error {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	conn, err := s.acceptWithin(ctx, console)
	if err != nil {
		return fmt.Errorf("init did not open the console: %w", err)
	}
	s.mu.Lock()
	s.console = conn
	s.mu.Unlock()
	go func() { _, _ = io.Copy(io.MultiWriter(s.cfg.Log, s.output), conn) }()
	go keepClock(conn, s.done)
	first, err := s.acceptWithin(ctx, s.host)
	if err != nil {
		return fmt.Errorf("init did not reach the host: %w", err)
	}
	s.first = first
	return nil
}

// acceptWithin returns the next connection to l, unless ctx is done or the
// sandbox ends first.
func (s *Sandbox) acceptWithin(ctx context.Context, l *net.UnixListener) (net.Conn, error) {
	type result struct {
		conn net.Conn
		err  error
	}
	accepted := make(chan result, 1)
	go func() {
		conn, err := l.Accept()
		accepted <- result{conn, err}
	}()
	select {
	case r := <-accepted:
		return r.conn, r.err
	case <-s.done:
		return nil, s.err
	case <-ctx.Done():
		// The deadline ends the wait of Accept, whose connection, if one
		// came meanwhile, is closed.
		_ = l.SetDeadline(time.Now())
		if r := <-accepted; r.err == nil {
			_ = r.conn.Close()
		}
		return nil, ctx.Err()
	}
}

// end records how the helper ended, and frees what the sandbox held.
func (s *Sandbox) end(err error) {
	s.mu.Lock()
	stopping := s.stopping
	if s.console != nil {
		_ = s.console.Close()
	}
	s.mu.Unlock()
	_ = s.host.Close()
	switch {
	case err == nil && stopping:
	case err == nil:
		// Init powers the VM off by itself only when it ends the sandbox, as
		// at its memory limit, and its log says why.
		err = fmt.Errorf("the sandbox ended: %s", bytes.TrimSpace([]byte(s.output.String())))
	default:
		err = fmt.Errorf("the sandbox ended: %w: %s", err, bytes.TrimSpace([]byte(s.output.String())))
	}
	if rmErr := os.RemoveAll(filepath.Join(s.cfg.Dir, filesDir)); rmErr != nil {
		_, _ = fmt.Fprintf(s.cfg.Log, "remove the links of the shared files: %v\n", rmErr)
	}
	s.err = err
	close(s.done)
}

// Restored reports whether the disk of the sandbox held the files of an
// earlier start.
func (s *Sandbox) Restored() bool { return s.restored }

// Discarded returns nil: the disk of a sandbox VM is never deleted for its
// state. A disk that its file system cannot be read from fails the start,
// and stays for a later one.
func (s *Sandbox) Discarded() error { return nil }

// FullDisk returns false: init reports a full disk with the command that
// filled it.
func (s *Sandbox) FullDisk(time.Time) (string, bool) { return "", false }

// Accept returns the next stream that init opened. It fails once the
// sandbox ends.
func (s *Sandbox) Accept() (net.Conn, error) {
	s.mu.Lock()
	first := s.first
	s.first = nil
	s.mu.Unlock()
	if first != nil {
		return first, nil
	}
	return s.host.Accept()
}

// Save returns nil: what the sandbox writes goes to its disk, which keeps
// it.
func (s *Sandbox) Save(context.Context) error { return nil }

// Stop asks init to end every process and power the VM off, which leaves
// the disk clean, and returns once the VM ended. A VM that does not power
// off within stopTimeout is killed, and Stop returns why, as it does when
// the VM ended otherwise.
func (s *Sandbox) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	_ = s.console.Close()
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	select {
	case <-s.done:
		return s.err
	case <-ctx.Done():
		s.Kill()
		return fmt.Errorf("the sandbox did not power off within %s, and Dagu killed it: %w", stopTimeout, ctx.Err())
	}
}

// Kill ends the VM at once, and returns once it ended. Its disk is then as
// after a power loss: what init had not written to it is lost.
func (s *Sandbox) Kill() {
	_ = s.helper.Process.Kill()
	<-s.done
}

// Done is closed when the sandbox ended.
func (s *Sandbox) Done() <-chan struct{} { return s.done }

// Err tells why the sandbox ended, once Done is closed. It is nil after a
// Stop that powered the VM off.
func (s *Sandbox) Err() error {
	<-s.done
	return s.err
}
