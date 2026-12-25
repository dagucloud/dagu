// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

const (
	// containerID is the name of the container in runsc. A restore needs
	// the name of the container that was saved.
	containerID = "sandbox"
	// startTimeout bounds the wait for init to reach the host.
	startTimeout = time.Minute
	// passedFD is the descriptor at which runsc gets the first of its
	// ExtraFiles.
	passedFD = 3
	// runSize and sharesSize bound the file systems in memory of a running
	// sandbox. The state of runsc and the bundle take a few kilobytes, and
	// each share an inode, of which shareNodes bounds the number.
	runSize    = "4m"
	sharesSize = "1m"
	shareNodes = "65536"
	// outputTail is how much of what runsc prints an error keeps.
	outputTail = 4 << 10
)

// Config describes a sandbox to start.
type Config struct {
	Programs Programs
	// Dir is the folder of the sandbox. It keeps what the sandbox wrote to
	// its files, as of its last save, from one start to the next.
	Dir string
	// RootFS is the EROFS file of the image.
	RootFS string
	// CPUs, Memory, and Disk are the limits of the sandbox: the number of
	// CPUs that it runs on, and bytes of memory and of written files.
	CPUs   int
	Memory int64
	Disk   int64
	// Log receives what runsc prints.
	Log io.Writer
	// OnLimit, if set, is called from another goroutine when the sandbox
	// reaches its memory limit, before Dagu kills a process or the sandbox
	// for it. No call comes once Done is closed.
	OnLimit func(Limit)
}

// Limit tells that the sandbox reached its memory limit.
type Limit struct {
	// Group is the process group in the sandbox of the process that Dagu
	// killed at the memory limit, or 0.
	Group int
	// Ended is true when Dagu ended the sandbox at the memory limit, in one
	// call at most.
	Ended bool
	// Text says what happened, for the log of a step.
	Text string
}

// Sandbox is a running gVisor sandbox. Its methods can be called at the
// same time.
type Sandbox struct {
	cfg   Config
	paths paths
	// restored tells whether the sandbox started with the files of its last
	// save, and discarded why a save that it had was not restored.
	restored  bool
	discarded error

	// host is the end on the host of the socket on which init asks for
	// streams.
	host *net.UnixConn
	// first is the stream that init asked for first, until Accept returns
	// it.
	first net.Conn

	runsc *exec.Cmd
	// output keeps the end of what runsc printed, for errors.
	output *sandbox.Tail
	done   chan struct{}
	// err is why the sandbox ended, set before done closes.
	err error

	// watching counts the goroutines of the watch.
	watching sync.WaitGroup

	// saving is held while runsc writes a save, and guards final, the save
	// that ends the sandbox, once one began. publishing is held while a save
	// is put in place. Method save tells how they order saves.
	saving     sync.Mutex
	final      *finalSave
	publishing sync.Mutex

	mu       sync.Mutex
	shared   map[shareKey]*share
	stopping bool
	// failure is why Dagu ended the sandbox, if it ended it for a failure.
	failure error
	// ended is set once runsc ended, after which no watch starts, and the
	// shares end with the folder of the run.
	ended bool
	// stopWatch ends the watch, and disk is the file whose blocks are what
	// the sandbox wrote to its files, while the watch runs.
	stopWatch context.CancelFunc
	disk      *os.File
	// fullAt is when the watch last found the disk nearly full, at fullUsed
	// bytes.
	fullAt   time.Time
	fullUsed int64
}

// fileID names a file of the host while it exists, and while a share holds
// it after its removal, so that its inode cannot pass to another file.
type fileID struct{ dev, ino uint64 }

// paths are the files of a sandbox:
//
//	<dir>/overlay/      where runsc keeps what the sandbox writes, unlinked
//	<dir>/saves/        saves, and their work
//	<dir>/saved         a symbolic link to the last complete save
//	<dir>/run/          a file system in memory of the owner while it runs:
//	    state/          the state of runsc, which the sandbox does not see
//	    bundle/         the OCI bundle
//	    shares/         another file system in memory, at wire.ShareRoot
type paths struct {
	dir, overlay, saves, saved, run, state, bundle, shares string
}

func newPaths(dir string) paths {
	run := filepath.Join(dir, "run")
	return paths{
		dir:     dir,
		overlay: filepath.Join(dir, "overlay"),
		saves:   filepath.Join(dir, "saves"),
		saved:   filepath.Join(dir, "saved"),
		run:     run,
		state:   filepath.Join(run, "state"),
		bundle:  filepath.Join(run, "bundle"),
		shares:  filepath.Join(run, "shares"),
	}
}

// Start starts a sandbox with the files of its last save, and returns once
// init runs in it; Restored tells whether it had one. A save that is not as
// it was saved is deleted, and the sandbox starts with the files of its
// image; Discarded tells why. A save that cannot be read or restored stays
// for a later start, and Start fails.
// Start must run in a process that OwnerAttr started.
func Start(ctx context.Context, cfg Config) (*Sandbox, error) {
	p := newPaths(cfg.Dir)
	for _, dir := range []string{p.dir, p.overlay, p.saves, p.run} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	save, discarded, err := lastSave(p)
	if err != nil {
		return nil, fmt.Errorf("read the kept files of the sandbox: %w", err)
	}
	s, err := start(ctx, cfg, p, save)
	if err != nil {
		if save != "" {
			return nil, fmt.Errorf("restore the kept files of the sandbox, which stay for a later start: %w", err)
		}
		return nil, err
	}
	s.restored, s.discarded = save != "", discarded
	removeSaves(p, discarded != nil, cfg.Log)
	return s, nil
}

// start starts runsc, with the files of save unless it is empty.
func start(ctx context.Context, cfg Config, p paths, save string) (*Sandbox, error) {
	if err := mountRun(p); err != nil {
		return nil, fmt.Errorf("prepare the folders of the sandbox: %w", err)
	}
	if err := writeBundle(cfg, p); err != nil {
		return nil, fmt.Errorf("write the bundle of the sandbox: %w", err)
	}
	host, guest, err := hostSocket()
	if err != nil {
		return nil, fmt.Errorf("make the socket of init: %w", err)
	}
	s := &Sandbox{
		cfg:    cfg,
		paths:  p,
		host:   host,
		output: sandbox.NewTail(outputTail),
		done:   make(chan struct{}),
		shared: map[shareKey]*share{},
	}
	args := []string{"run", "--bundle", p.bundle, fmt.Sprintf("--pass-fd=%d:%d", passedFD, wire.HostFD)}
	if save != "" {
		args = append(args, "--fs-restore-image-path="+save)
	}
	s.runsc = s.command(context.Background(), append(args, containerID)...)
	s.runsc.ExtraFiles = []*os.File{guest}
	s.runsc.Stdout = io.MultiWriter(cfg.Log, s.output)
	s.runsc.Stderr = s.runsc.Stdout
	err = s.launch()
	// Runsc holds the end of init once it started, and passes it to init.
	_ = guest.Close()
	if err != nil {
		_ = host.Close()
		return nil, fmt.Errorf("start runsc: %w", err)
	}
	if err := s.awaitInit(ctx); err != nil {
		s.Kill()
		return nil, err
	}
	if err := s.watch(ctx); err != nil {
		s.Kill()
		return nil, fmt.Errorf("watch the memory and the disk of the sandbox: %w", err)
	}
	return s, nil
}

// mountRun gives the sandbox a new folder run in memory, in the mount
// namespace of the owner, with shares as a mount of its own whose later
// mounts reach the gofer of runsc.
func mountRun(p paths) error {
	if err := unix.Unmount(p.run, unix.MNT_DETACH); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("unmount %s: %w", p.run, err)
	}
	const flags = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	if err := unix.Mount("tmpfs", p.run, "tmpfs", flags, "mode=0700,size="+runSize); err != nil {
		return fmt.Errorf("mount a file system in memory at %s: %w", p.run, err)
	}
	for _, dir := range []string{p.state, p.bundle, p.shares} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	if err := unix.Mount("tmpfs", p.shares, "tmpfs", flags, "mode=0700,size="+sharesSize+",nr_inodes="+shareNodes); err != nil {
		return fmt.Errorf("mount a file system in memory at %s: %w", p.shares, err)
	}
	if err := unix.Mount("", p.shares, "", unix.MS_SHARED, ""); err != nil {
		return fmt.Errorf("share the mounts of %s: %w", p.shares, err)
	}
	return nil
}

// command returns runsc with its global flags and args. Runsc gets
// SIGKILL when ctx is done, or when the thread that starts it ends. The
// sandbox reaches no Unix socket or named pipe of the host, also not in a
// shared folder: init gets its streams over the socket at wire.HostFD.
func (s *Sandbox) command(ctx context.Context, args ...string) *exec.Cmd {
	global := []string{
		"--root", s.paths.state,
		"--rootless", "--ignore-cgroups",
		"--network=none", "--host-uds=none", "--host-fifo=none",
		// The flag gives the folder of what the sandbox writes, and the
		// annotations of the bundle give its size.
		"--overlay2=root:dir=" + s.paths.overlay,
	}
	cmd := exec.CommandContext(ctx, s.cfg.Programs.Runsc(), append(global, args...)...) //nolint:gosec // runsc of this release
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	return cmd
}

// run runs runsc with args, and returns its output.
func (s *Sandbox) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := s.command(ctx, args...)
	var stdout bytes.Buffer
	stderr := sandbox.NewTail(outputTail)
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("runsc %s: %w: %s", args[0], err, bytes.TrimSpace([]byte(stderr.String())))
	}
	return stdout.Bytes(), nil
}

// launch starts runsc on a thread of its own, which runs only on the CPUs
// of the sandbox and lives as long as runsc. Runsc gets SIGKILL when the
// thread ends, which is at the latest when the owner ends, and its sandbox
// ends with it.
func (s *Sandbox) launch() error {
	started := make(chan error, 1)
	go func() {
		// The goroutine ends locked, which ends its thread, so that no other
		// goroutine runs on it with its CPUs.
		runtime.LockOSThread()
		if err := pinCPUs(s.paths.dir, s.cfg.CPUs); err != nil {
			started <- err
			return
		}
		if err := s.runsc.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		s.end(s.runsc.Wait())
	}()
	return <-started
}

// pinCPUs lets the calling thread, and the processes that it starts, run on
// n of the CPUs that this process may use. Sandboxes start at different
// CPUs, chosen by their folder, so that they spread over the host.
func pinCPUs(dir string, n int) error {
	var allowed unix.CPUSet
	if err := unix.SchedGetaffinity(0, &allowed); err != nil {
		return fmt.Errorf("read the CPUs of this process: %w", err)
	}
	var cpus []int
	for cpu := range len(allowed) * 64 {
		if allowed.IsSet(cpu) {
			cpus = append(cpus, cpu)
		}
	}
	if n >= len(cpus) {
		return nil
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(dir))
	first := int(h.Sum32() % uint32(len(cpus))) //nolint:gosec // a count of CPUs
	var set unix.CPUSet
	for i := range n {
		set.Set(cpus[(first+i)%len(cpus)])
	}
	if err := unix.SchedSetaffinity(0, &set); err != nil {
		return fmt.Errorf("limit the sandbox to %d CPUs: %w", n, err)
	}
	return nil
}

// end records how runsc ended, and frees what the sandbox held. The watch
// ends before done closes, so that nothing that it does reaches a sandbox
// that starts next in the same folder.
func (s *Sandbox) end(err error) {
	s.mu.Lock()
	s.ended = true
	stopWatch := s.stopWatch
	s.mu.Unlock()
	if stopWatch != nil {
		stopWatch()
	}
	// The watch tells why it ended the sandbox before it returns.
	s.watching.Wait()
	s.mu.Lock()
	stopping, failure := s.stopping, s.failure
	if s.disk != nil {
		_ = s.disk.Close()
		s.disk = nil
	}
	s.mu.Unlock()
	switch {
	case failure != nil:
		err = fmt.Errorf("the sandbox ended: %w", failure)
	case err == nil && stopping:
	case err == nil:
		err = errors.New("the sandbox ended")
	default:
		err = fmt.Errorf("the sandbox ended: %w: %s", err, bytes.TrimSpace([]byte(s.output.String())))
	}
	s.err = err
	_ = s.host.Close()
	if err := unix.Unmount(s.paths.run, unix.MNT_DETACH); err != nil {
		_, _ = fmt.Fprintf(s.cfg.Log, "unmount %s: %v\n", s.paths.run, err)
	}
	close(s.done)
}

// awaitInit waits until init asks for its first stream.
func (s *Sandbox) awaitInit(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := s.accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- conn
	}()
	select {
	case conn, ok := <-accepted:
		if !ok {
			<-s.done
			return s.err
		}
		s.first = conn
		return nil
	case <-s.done:
		return s.err
	case <-ctx.Done():
		return fmt.Errorf("init did not reach the host: %w", ctx.Err())
	}
}

// Restored reports whether the sandbox started with the files of its last
// save, and not with those of its image.
func (s *Sandbox) Restored() bool { return s.restored }

// Discarded returns why the files of the last save were not restored, or
// nil.
func (s *Sandbox) Discarded() error { return s.discarded }

// Accept returns the next stream that init asked for, as a *net.UnixConn,
// which package net splices to and from a TCP connection. Calls of Accept
// must not overlap. It fails once the sandbox ends. When it cannot give
// init the stream, the sandbox ends, and Err tells why.
func (s *Sandbox) Accept() (net.Conn, error) {
	s.mu.Lock()
	first := s.first
	s.first = nil
	s.mu.Unlock()
	if first != nil {
		return first, nil
	}
	return s.accept()
}

// accept waits until init asks for a stream, which each message on the
// socket of init does, and answers with a message that carries the end of
// init of a new stream. Init waits for that answer before it asks again, so
// a sandbox that cannot get it is ended.
func (s *Sandbox) accept() (net.Conn, error) {
	if _, err := s.host.Read(make([]byte, 1)); err != nil {
		return nil, err
	}
	conn, err := s.answer()
	if err != nil {
		err = fmt.Errorf("give init a stream: %w", err)
		// Init closes its end only as it ends, and the sandbox then ends
		// with the reason of init.
		if !errors.Is(err, unix.EPIPE) {
			s.fail(err)
		}
		return nil, err
	}
	return conn, nil
}

// answer sends init the end of a new stream, and returns the other end.
func (s *Sandbox) answer() (net.Conn, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(fds[1]) }()
	conn, err := fileConn(fds[0])
	if err != nil {
		return nil, err
	}
	if _, _, err := s.host.WriteMsgUnix([]byte{0}, unix.UnixRights(fds[1]), nil); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// hostSocket returns the two ends of a new socket on which init asks for
// streams: the one of the host, and the one that runsc passes to init.
func hostSocket() (*net.UnixConn, *os.File, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	conn, err := fileConn(fds[0])
	if err != nil {
		_ = unix.Close(fds[1])
		return nil, nil, err
	}
	return conn.(*net.UnixConn), os.NewFile(uintptr(fds[1]), "init"), nil
}

// fileConn returns a connection of the Unix socket fd, which it takes.
func fileConn(fd int) (net.Conn, error) {
	f := os.NewFile(uintptr(fd), "")
	defer func() { _ = f.Close() }()
	return net.FileConn(f)
}

// Done is closed when the sandbox ended.
func (s *Sandbox) Done() <-chan struct{} { return s.done }

// Err tells why the sandbox ended, once Done is closed. It is nil when a
// save ended it: after a Stop that saved, and after a save at the memory
// limit.
func (s *Sandbox) Err() error {
	<-s.done
	return s.err
}

// Kill ends the sandbox at once, and returns once it ended. What it wrote
// since its last save is lost.
func (s *Sandbox) Kill() {
	_ = s.runsc.Process.Kill()
	<-s.done
}

// fail ends the sandbox for err, which Err then tells, unless a stop
// already ends it.
func (s *Sandbox) fail(err error) {
	s.mu.Lock()
	stopping := s.stopping
	if !stopping {
		s.failure = err
	}
	s.mu.Unlock()
	if !stopping {
		s.Kill()
	}
}

// shareKey names a share: the file that it shows, and whether it is
// read-only.
type shareKey struct {
	file     fileID
	readOnly bool
}

// share is a folder or file of the host in the folder of shares.
type share struct {
	name   string
	folder bool
	// uses counts the callers of Share that have not released it.
	uses int
}

// Share makes the folder or file of the host that file holds appear in
// wire.ShareRoot, until release is called or the sandbox stops, and returns
// its name there, for the sandbox to see at path. File is opened with
// O_PATH, under the rule of sandbox.Folders, and the bind goes from it,
// whatever path names it now. A file that is shared again while it is
// shared gets the same share, which lasts until each of its callers
// released it. A path at which init mounts no share is refused. A
// read-only share is a read-only mount of the host, which shows no mount
// below it, so that the host refuses each write of the sandbox. Release is
// called once.
func (s *Sandbox) Share(path string, file *os.File, readOnly bool) (wire.Share, func(), error) {
	if err := wire.CheckSharePath(path); err != nil {
		return wire.Share{}, nil, fmt.Errorf("share %q: %w", path, err)
	}
	fd := int(file.Fd())
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return wire.Share{}, nil, fmt.Errorf("share %s: %w", path, err)
	}
	kind := st.Mode & unix.S_IFMT
	if kind != unix.S_IFDIR && kind != unix.S_IFREG {
		return wire.Share{}, nil, fmt.Errorf("share %s: neither a folder nor a file", path)
	}
	key := shareKey{file: fileID{dev: st.Dev, ino: st.Ino}, readOnly: readOnly}

	s.mu.Lock()
	defer s.mu.Unlock()
	sh, ok := s.shared[key]
	if !ok {
		name, err := bindShare(s.paths.shares, fd, kind == unix.S_IFDIR, readOnly)
		if err != nil {
			return wire.Share{}, nil, fmt.Errorf("share %s: %w", path, err)
		}
		sh = &share{name: name, folder: kind == unix.S_IFDIR}
		s.shared[key] = sh
	}
	sh.uses++
	return wire.Share{Name: sh.name, Path: path}, func() { s.release(key, sh) }, nil
}

// release ends a use of the share sh of key, and the share with its last
// use, unless the sandbox ended, which ended its shares.
func (s *Sandbox) release(key shareKey, sh *share) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sh.uses--; sh.uses > 0 {
		return
	}
	delete(s.shared, key)
	if s.ended {
		return
	}
	if err := unbindShare(s.paths.shares, sh.name, sh.folder); err != nil {
		_, _ = fmt.Fprintf(s.cfg.Log, "end the share %s: %v\n", sh.name, err)
	}
}

// bindShare binds the file of fd, a folder if folder is set, at a new name
// in the folder of shares dir, and returns the name. The sandbox writes in
// dir too: the name is one that it cannot guess and make first, the target
// is made without following a link, and the bind goes from the file that
// was checked to the target that was made, through their descriptors, even
// if a path changed since. A read-only bind takes no mount below the file.
func bindShare(dir string, fd int, folder, readOnly bool) (string, error) {
	dirFD, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = unix.Close(dirFD) }()
	name := rand.Text()
	target, err := makeTarget(dirFD, name, folder)
	if err != nil {
		return "", fmt.Errorf("make %s in the folder of shares: %w", name, err)
	}
	if readOnly {
		err = bindReadOnly(fd, target)
	} else {
		err = unix.Mount(fdPath(fd), fdPath(target), "", unix.MS_BIND|unix.MS_REC, "")
	}
	_ = unix.Close(target)
	if err != nil {
		var flags int
		if folder {
			flags = unix.AT_REMOVEDIR
		}
		return "", errors.Join(err, unix.Unlinkat(dirFD, name, flags))
	}
	return name, nil
}

// bindReadOnly binds the file of fd, without the mounts below it, at the
// file of target, read-only. The bind is read-only before it is attached:
// the folder of shares hands each mount on to the gofer as a copy, which a
// later remount would not reach.
func bindReadOnly(fd, target int) error {
	tree, err := unix.OpenTree(fd, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
	if err != nil {
		return readOnlyError(err)
	}
	defer func() { _ = unix.Close(tree) }()
	if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_RDONLY}); err != nil {
		return readOnlyError(err)
	}
	return unix.MoveMount(tree, "", target, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH)
}

// readOnlyError is err of a read-only bind, which names the version of
// Linux that has the calls of a read-only bind when this one lacks them.
func readOnlyError(err error) error {
	if errors.Is(err, unix.ENOSYS) {
		return errors.New("make a read-only share: it needs Linux 5.12 or later")
	}
	return fmt.Errorf("make a read-only share: %w", err)
}

// unbindShare unmounts the share at name in the folder of shares dir, a
// folder if folder is set, and removes its target. What is open of the
// share stays usable.
func unbindShare(dir, name string, folder bool) error {
	dirFD, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dirFD) }()
	if err := unix.Unmount(fdPath(dirFD)+"/"+name, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW); err != nil {
		return fmt.Errorf("unmount: %w", err)
	}
	var flags int
	if folder {
		flags = unix.AT_REMOVEDIR
	}
	return unix.Unlinkat(dirFD, name, flags)
}

// makeTarget makes name in the folder dirFD, a folder or an empty file,
// and returns a descriptor of it. Name must not exist, and no link is
// followed.
func makeTarget(dirFD int, name string, folder bool) (int, error) {
	if !folder {
		return unix.Openat(dirFD, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	}
	if err := unix.Mkdirat(dirFD, name, 0o700); err != nil {
		return -1, err
	}
	return unix.Openat(dirFD, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// fdPath returns the path at which this process opens the file of fd.
func fdPath(fd int) string {
	return "/proc/self/fd/" + strconv.Itoa(fd)
}

// Save keeps what the sandbox wrote to its files, and leaves it running.
// The sandbox pauses while runsc writes the save, for a part of Save. Once
// a save ended the sandbox, Save returns how that save ended.
func (s *Sandbox) Save(ctx context.Context) error {
	return s.save(ctx, true)
}

// Stop saves what the sandbox wrote to its files, and ends it. It returns
// the error of the save. If the save fails, Stop ends the sandbox anyway,
// and the files of the last save stay; Err tells how the sandbox ended.
// Once a save ended the sandbox, Stop returns how that save ended.
func (s *Sandbox) Stop(ctx context.Context) error {
	err := s.save(ctx, false)
	select {
	case <-s.done:
	case <-ctx.Done():
		s.Kill()
	}
	return err
}

// pid returns the process ID of the sandbox on the host.
func (s *Sandbox) pid(ctx context.Context) (int, error) {
	out, err := s.run(ctx, "state", containerID)
	if err != nil {
		return 0, err
	}
	var state struct {
		Pid int `json:"pid"`
	}
	if err := json.Unmarshal(out, &state); err != nil {
		return 0, fmt.Errorf("read the state of the sandbox: %w", err)
	}
	if state.Pid <= 0 {
		return 0, errors.New("the state of the sandbox has no process")
	}
	return state.Pid, nil
}
