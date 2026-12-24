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

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

const (
	// startTimeout bounds a start: the wait for a VM that still has the
	// disk, as one of an owner that was killed, and then for init.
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
	diskFile = "disk.img"
	// newDiskFile is a new disk until the VM started with it, which
	// formatted it.
	newDiskFile   = "disk.new"
	hostSocket    = "host.sock"
	consoleSocket = "console.sock"
	// filesDir holds a folder for each file that the sandbox shares, with
	// a hard link of the file, since the helper shares only folders.
	filesDir = "files"
)

// Config describes a sandbox to start.
type Config struct {
	// Programs are the programs of the VM, which Start checks.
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
	cfg  Config
	disk disk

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
	// helper, which carry the requests to share a folder, until it ended.
	requests, replyPipe *os.File
	replies             *bufio.Reader
	shared              map[fileID]string
	shares              int
}

// Start starts the sandbox VM with its disk of the last start, and returns
// once init runs in it; Restored tells whether the disk held the files of an
// earlier start, and Discarded why they were deleted. A disk that is larger
// than Disk, or that the VM cannot start with, stays for a later start, and
// Start fails.
func Start(ctx context.Context, cfg Config) (*Sandbox, error) {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	// The links of the files that a sandbox that ended at once shared.
	if err := sandbox.RemoveAll(filepath.Join(cfg.Dir, filesDir)); err != nil {
		return nil, err
	}
	d, err := prepareDisk(ctx, cfg.Dir, cfg.Disk)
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
		cfg:    cfg,
		disk:   d,
		host:   host,
		output: sandbox.NewTail(outputTail),
		done:   make(chan struct{}),
		shared: map[fileID]string{},
	}
	// The helper reaches the programs that were checked by their inodes,
	// so a start while an upgrade replaces them fails instead of running
	// those of another release. They stay open until init runs, which
	// keeps their inodes from naming other files until then.
	programs, err := cfg.Programs.open()
	if err != nil {
		_ = host.Close()
		return nil, err
	}
	defer closeFiles(programs)
	if err := s.launch(programs); err != nil {
		_ = host.Close()
		return nil, fmt.Errorf("start the helper of the VM: %w", err)
	}
	err = s.awaitInit(ctx, console)
	if err == nil && !d.kept {
		err = os.Rename(d.path, filepath.Join(cfg.Dir, diskFile))
	}
	if err != nil {
		s.Kill()
		if d.kept {
			err = fmt.Errorf("with the kept files of the sandbox, which stay for a later start: %w", err)
		}
		return nil, err
	}
	return s, nil
}

// launch starts the helper, which runs the VM until its standard input
// closes, as when this process ends. The helper reaches the sockets of the
// sandbox by their names in its working folder, since their paths may be
// too long for a socket. The programs are the opened helper, kernel, and
// RAM disk, which it reaches by their inodes.
func (s *Sandbox) launch(programs []*os.File) error {
	var paths []string
	for _, f := range programs {
		path, err := inodePath(f)
		if err != nil {
			return err
		}
		paths = append(paths, path)
	}
	cmd := exec.Command(paths[0], //nolint:gosec // the helper of this release, verified
		"--kernel", paths[1],
		"--initrd", paths[2],
		"--root", s.cfg.RootFS,
		"--disk", s.disk.path,
		"--cpus", strconv.Itoa(min(s.cfg.CPUs, runtime.NumCPU())),
		"--memory", strconv.FormatInt(s.cfg.Memory>>20, 10),
		"--host", hostSocket,
		"--console", consoleSocket,
	)
	cmd.Dir = s.cfg.Dir
	cmd.Env = []string{}
	cmd.Stderr = io.MultiWriter(s.cfg.Log, s.output)
	// The pipes of requests are not those of cmd, which closes them in
	// Wait, while a request may still use them.
	stdin, requests, err := os.Pipe()
	if err != nil {
		return err
	}
	replies, stdout, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		_ = requests.Close()
		return err
	}
	cmd.Stdin, cmd.Stdout = stdin, stdout
	err = cmd.Start()
	_ = stdin.Close()
	_ = stdout.Close()
	if err != nil {
		_ = requests.Close()
		_ = replies.Close()
		return err
	}
	s.helper, s.requests, s.replyPipe, s.replies = cmd, requests, replies, bufio.NewReader(replies)
	go func() { s.end(cmd.Wait()) }()
	return nil
}

// awaitInit waits until init opened the console, and then its first
// stream. It sets the clock of the VM once the console is open, and keeps
// it right while the VM runs.
func (s *Sandbox) awaitInit(ctx context.Context, console *net.UnixListener) error {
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
		if r.err != nil {
			// The end of the sandbox closed the listener, and why it ended
			// tells more.
			select {
			case <-s.done:
				return nil, s.err
			default:
			}
		}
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

// end records how the helper ended, and frees what the sandbox held. Done
// closes before the listener of the streams, so that a wait for one that
// fails then finds why the sandbox ended.
func (s *Sandbox) end(err error) {
	s.mu.Lock()
	stopping := s.stopping
	s.mu.Unlock()
	switch {
	case err == nil && stopping:
	case err == nil:
		// Init powers the VM off by itself only when it ends the sandbox, as
		// at its memory limit, and its log says why.
		err = fmt.Errorf("the sandbox ended: %s", bytes.TrimSpace([]byte(s.output.String())))
	default:
		err = fmt.Errorf("the sandbox ended: %w: %s", err, bytes.TrimSpace([]byte(s.output.String())))
	}
	if rmErr := sandbox.RemoveAll(filepath.Join(s.cfg.Dir, filesDir)); rmErr != nil {
		_, _ = fmt.Fprintf(s.cfg.Log, "remove the links of the shared files: %v\n", rmErr)
	}
	s.err = err
	close(s.done)
	_ = s.host.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.console != nil {
		_ = s.console.Close()
	}
	_ = s.requests.Close()
	_ = s.replyPipe.Close()
}

// Restored reports whether the disk of the sandbox held the files of an
// earlier start.
func (s *Sandbox) Restored() bool { return s.disk.kept }

// Discarded tells why the disk of an earlier start was deleted, for which
// the sandbox started with a new one, or is nil. Damage that the VM finds
// only once it starts fails the start, and the disk stays for a later one.
func (s *Sandbox) Discarded() error { return s.disk.discarded }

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
// the disk clean, and returns once the VM ended. It returns nil: the disk
// keeps what the sandbox wrote, with no save that can fail. A VM that does
// not power off within stopTimeout is killed, and the log says so; Err
// tells how the VM ended.
func (s *Sandbox) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	_ = s.console.Close()
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	select {
	case <-s.done:
	case <-ctx.Done():
		_, _ = fmt.Fprintf(s.cfg.Log, "the sandbox did not power off within %s, and Dagu killed it\n", stopTimeout)
		s.Kill()
	}
	return nil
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

// inodePath returns the path that names the opened file f by its inode,
// /.vol/<device>/<inode>. It reaches no file once another one replaced f
// at its path.
func inodePath(f *os.File) (string, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return "", fmt.Errorf("stat %s: %w", f.Name(), err)
	}
	path := fmt.Sprintf("/.vol/%d/%d", st.Dev, st.Ino)
	if names(path, st) {
		return path, nil
	}
	if !names(f.Name(), st) {
		return "", fmt.Errorf("%s was replaced while the sandbox started", f.Name())
	}
	return "", fmt.Errorf("the volume of %s does not reach its files by their inodes, as APFS does", f.Name())
}

// names reports whether path names the file whose status is st.
func names(path string, st unix.Stat_t) bool {
	var at unix.Stat_t
	return unix.Stat(path, &at) == nil && at.Dev == st.Dev && at.Ino == st.Ino
}
