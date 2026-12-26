// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"bufio"
	"bytes"
	"context"
	"errors"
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
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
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
	newDiskFile = "disk.new"
	// grownDiskFile is a clone of the disk, larger, until the VM started
	// with it, which grew its file system.
	grownDiskFile = "disk.grown"
	hostSocket    = "host.sock"
	consoleSocket = "console.sock"
	// filesDir holds a folder for each file that the sandbox shares, with
	// a hard link of the file, since the helper shares only folders.
	filesDir = "files"
)

// Config describes a sandbox to start.
type Config struct {
	// Programs are the programs that the VM runs, which the caller checked,
	// and which stay open until Start returns.
	Programs *Opened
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
	// Started is called once init runs, before a new or grown disk
	// replaces that of the last start. When it fails, the VM ends, and
	// Start fails with its error.
	Started func() error
	// OnMemoryHeld is called once files in memory hold the memory of the
	// sandbox, which no kill frees, before the sandbox stops for it as Stop
	// stops it. No call comes once the sandbox ended.
	OnMemoryHeld func()
}

// Sandbox is a running sandbox VM. Its methods can be called at the same
// time.
type Sandbox struct {
	cfg  Config
	disk disk

	host    *net.UnixListener
	console net.Conn
	// control writes to the control stream of init.
	control *wire.Writer

	helper *exec.Cmd
	// output keeps the end of what the helper and init printed, for errors.
	output *sandbox.Tail
	done   chan struct{}
	// err is why the sandbox ended, set before done closes.
	err error

	// saving makes saves run one at a time.
	saving sync.Mutex

	mu sync.Mutex
	// exited is set once the helper ended. controlRead is closed once the
	// reader of the control stream ended, and is nil before it started.
	exited      bool
	controlRead chan struct{}
	// synced takes the answer to the Sync of the save that waits, and is
	// nil while none waits. staleSyncs counts the answers that come before
	// it, those to the Syncs of saves that gave up.
	synced     chan error
	staleSyncs int
	// stopped is what init said once it stopped the VM, or nil.
	stopped *wire.Stopped
	// requests and replies are the standard input and output of the
	// helper, which carry the requests to share a folder and to end a
	// share, until it ended.
	requests, replyPipe *os.File
	replies             *bufio.Reader
	shared              map[shareKey]*share
	shares              int
}

// Start starts the sandbox VM with its disk of the last start, and returns
// once init runs in it; Restored tells whether the disk held the files of an
// earlier start, and Discarded why they were deleted. A disk that is larger
// than Disk, or that the VM cannot start with, stays for a later start, and
// Start fails. A disk grows on a clone, which replaces it only once the VM
// started, so a start that fails leaves it as it was.
func Start(ctx context.Context, cfg Config) (*Sandbox, error) {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	d, err := prepareDisk(ctx, cfg.Dir, cfg.Disk)
	if err != nil {
		return nil, err
	}
	s, err := start(ctx, cfg, d)
	if err != nil && d.path != filepath.Join(cfg.Dir, diskFile) {
		// No VM has the new or grown disk once start failed.
		err = errors.Join(err, os.Remove(d.path))
	}
	switch {
	case err == nil:
		return s, nil
	case d.kept:
		return nil, fmt.Errorf("with the kept files of the sandbox, which stay for a later start: %w", err)
	case d.discarded != nil:
		return nil, discardedError(d.discarded, err)
	default:
		return nil, err
	}
}

// start starts the VM with the disk d.
func start(ctx context.Context, cfg Config, d disk) (*Sandbox, error) {
	// The links of the files that a sandbox that ended at once shared,
	// which no VM reaches once the disk is free.
	if err := sandbox.RemoveAll(filepath.Join(cfg.Dir, filesDir)); err != nil {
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
		shared: map[shareKey]*share{},
	}
	if err := s.launch(); err != nil {
		_ = host.Close()
		return nil, fmt.Errorf("start the helper of the VM: %w", err)
	}
	err = s.awaitInit(ctx, console)
	if err == nil {
		err = cfg.Started()
	}
	if disk := filepath.Join(cfg.Dir, diskFile); err == nil && d.path != disk {
		err = os.Rename(d.path, disk)
	}
	if err != nil {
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
	paths, err := s.cfg.Programs.Paths()
	if err != nil {
		return err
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

// awaitInit waits until init opened the console, and then the control
// stream, the first stream that init opens to the host once it serves. It
// sets the clock of the VM once the console is open, and keeps it right
// while the VM runs.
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
	control, err := s.acceptWithin(ctx, s.host)
	if err != nil {
		return fmt.Errorf("init did not reach the host: %w", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = control.SetReadDeadline(deadline)
	}
	kind, err := wire.ReadHello(control)
	_ = control.SetReadDeadline(time.Time{})
	if err == nil && kind != wire.KindControl {
		err = fmt.Errorf("its first stream is of kind %d", kind)
	}
	if err != nil {
		_ = control.Close()
		return fmt.Errorf("init opened no control stream: %w", err)
	}
	s.mu.Lock()
	if s.exited {
		s.mu.Unlock()
		_ = control.Close()
		<-s.done
		return s.err
	}
	s.control = wire.NewWriter(control)
	s.controlRead = make(chan struct{})
	go s.readControl(control, s.controlRead)
	s.mu.Unlock()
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

// readControl reads what init says on the control stream conn, and closes
// read once the stream ended: the answers to Sync, that files in memory hold
// the memory, for which the sandbox stops, and that init stopped the VM.
// After Stopped, it closes the stream, which tells init that the host read
// it, so that init powers the VM off. A stream that ends before Stopped, or
// breaks the protocol, ends the VM.
func (s *Sandbox) readControl(conn net.Conn, read chan<- struct{}) {
	defer close(read)
	defer func() { _ = conn.Close() }()
	r := wire.NewHostControlReader(conn)
	held := false
	for {
		m, err := r.Read()
		if err != nil {
			// Without the stream the host learns of no save and of no stop,
			// so the VM ends, as it does anyway when init ends the stream.
			if !errors.Is(err, io.EOF) {
				_, _ = fmt.Fprintf(s.cfg.Log, "the control stream of init: %v\n", err)
			}
			_ = s.helper.Process.Kill()
			return
		}
		switch m := m.(type) {
		case wire.Synced:
			s.answerSync(m)
		case wire.MemoryHeld:
			if !held {
				held = true
				s.cfg.OnMemoryHeld()
				s.stop()
			}
		case wire.Stopped:
			s.mu.Lock()
			s.stopped = &m
			s.mu.Unlock()
			return
		}
	}
}

// answerSync gives m to the save that waits for it, unless it answers the
// Sync of a save that gave up.
func (s *Sandbox) answerSync(m wire.Synced) {
	s.mu.Lock()
	if s.staleSyncs > 0 {
		s.staleSyncs--
		s.mu.Unlock()
		return
	}
	synced := s.synced
	s.synced = nil
	s.mu.Unlock()
	if synced == nil {
		return
	}
	if m.Err != "" {
		synced <- errors.New(m.Err)
		return
	}
	synced <- nil
}

// end records how the helper ended, once the reader of the control stream
// saw all that init said, and frees what the sandbox held. Done closes
// before the listener of the streams, so that a wait for one that fails
// then finds why the sandbox ended.
func (s *Sandbox) end(exit error) {
	s.mu.Lock()
	s.exited = true
	read := s.controlRead
	s.mu.Unlock()
	// The stream ends with the helper.
	if read != nil {
		<-read
	}
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	output := bytes.TrimSpace([]byte(s.output.String()))
	var err error
	switch {
	case stopped != nil && stopped.Err == "":
		// Init wrote the disk before the VM ended.
	case stopped != nil:
		err = fmt.Errorf("the sandbox stopped without a save of its files: %s", stopped.Err)
	case exit != nil:
		err = fmt.Errorf("the sandbox ended: %w: %s", exit, output)
	default:
		// The VM powered off without Stopped from init.
		err = fmt.Errorf("the sandbox ended: %s", output)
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

// Scratch returns 0: the disk of the VM is a file of the folder of the
// sandbox.
func (s *Sandbox) Scratch() int64 { return 0 }

// FullDisk returns false: init reports a full disk with the command that
// filled it.
func (s *Sandbox) FullDisk(time.Time) (string, bool) { return "", false }

// Accept returns the next stream that init opened. It fails once the
// sandbox ends.
func (s *Sandbox) Accept() (net.Conn, error) {
	return s.host.Accept()
}

// Save has init write to the disk of the VM what the sandbox wrote to its
// files, so that a kill of the VM loses none of it, and returns once init
// did. Once the sandbox ended, Save returns how it ended.
func (s *Sandbox) Save(ctx context.Context) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	synced := make(chan error, 1)
	s.mu.Lock()
	s.synced = synced
	s.mu.Unlock()
	// A write that fails means that the VM ends, and Done tells how.
	_ = s.control.Write(wire.Sync{})
	select {
	case err := <-synced:
		return err
	case <-s.done:
		return s.err
	case <-ctx.Done():
	}
	s.mu.Lock()
	gaveUp := s.synced == synced
	if gaveUp {
		s.synced = nil
		s.staleSyncs++
	}
	s.mu.Unlock()
	if !gaveUp {
		// The answer came meanwhile.
		return <-synced
	}
	return fmt.Errorf("write the disk of the sandbox: %w", ctx.Err())
}

// Stop has init end every process, write the disk of the VM, and power the
// VM off, and returns once the VM ended. A VM that does not power off by the
// end of ctx, or within stopTimeout, is killed. Stop returns nil when init
// wrote the disk, also for a sandbox that ended so before Stop.
func (s *Sandbox) Stop(ctx context.Context) error {
	s.stop()
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	select {
	case <-s.done:
		return s.err
	case <-ctx.Done():
	}
	s.Kill()
	if s.err != nil {
		return fmt.Errorf("the sandbox did not power off in time, and Dagu killed it: %w", s.err)
	}
	return nil
}

// stop closes the console, after which init stops the VM.
func (s *Sandbox) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.console.Close()
}

// Kill ends the VM at once, and returns once it ended. Its disk is then as
// after a power loss: what init had not written to it is lost.
func (s *Sandbox) Kill() {
	_ = s.helper.Process.Kill()
	<-s.done
}

// Done is closed when the sandbox ended.
func (s *Sandbox) Done() <-chan struct{} { return s.done }

// Err tells why the sandbox ended, once Done is closed. It is nil when init
// wrote the disk as it stopped the VM: after Stop, and after files in
// memory held the memory.
func (s *Sandbox) Err() error {
	<-s.done
	return s.err
}

// Paths returns the paths that name the opened helper, kernel, and RAM
// disk by their inodes, in that order. Start runs these paths, which reach
// no file once an upgrade replaced the opened one, so that a VM never runs
// programs of another release.
func (o *Opened) Paths() ([]string, error) {
	paths := make([]string, 0, len(o.files))
	for _, f := range o.files {
		path, err := inodePath(f.File)
		if err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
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
