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
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

const (
	// containerID is the name of the container in runsc. A restore needs
	// the name of the container that was saved.
	containerID = "sandbox"
	// startTimeout bounds the wait for init to reach the host.
	startTimeout = time.Minute
	// runSize and sharesSize bound the file systems in memory of a running
	// sandbox. The state of runsc and the bundle take a few kilobytes, and
	// each share an inode, of which shareNodes bounds the number.
	runSize    = "4m"
	sharesSize = "1m"
	shareNodes = "65536"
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
	// Ended is true when Dagu ended the sandbox at the memory limit.
	Ended bool
	// Text says what happened, for the log of a step.
	Text string
}

// Sandbox is a running gVisor sandbox. Its methods can be called at the
// same time.
type Sandbox struct {
	cfg   Config
	paths paths
	// discarded is why the files of the last save were not restored.
	discarded error

	streams *net.UnixListener
	// first is the stream by which init reached the host first, until
	// Accept returns it.
	first net.Conn

	runsc *exec.Cmd
	// output keeps the end of what runsc printed, for errors.
	output *tail
	done   chan struct{}
	// err is why the sandbox ended, set before done closes.
	err error

	// watching counts the goroutines of the watch.
	watching sync.WaitGroup

	mu       sync.Mutex
	shared   map[fileID]string
	stopping bool
	// ended is set once runsc ended, after which no watch starts.
	ended bool
	// stopWatch ends the watch, and disk is the file whose blocks are what
	// the sandbox wrote to its files, while the watch runs.
	stopWatch context.CancelFunc
	disk      *os.File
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
//	    host/init.sock  where init reaches the host, at /.dagu/host
//	    shares/         another file system in memory, at wire.ShareRoot
type paths struct {
	dir, overlay, saves, saved, run, state, bundle, host, shares string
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
		host:    filepath.Join(run, "host"),
		shares:  filepath.Join(run, "shares"),
	}
}

// Start starts a sandbox with the files of its last save, and returns once
// init runs in it. A save that is not as it was saved is deleted, and the
// sandbox starts with the files of its image; Discarded tells why. A save
// that cannot be read or restored stays for a later start, and Start fails.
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
	s.discarded = discarded
	if err := removeSaves(p, discarded != nil); err != nil {
		s.Kill()
		return nil, err
	}
	return s, nil
}

// start starts runsc, with the files of save unless it is empty.
func start(ctx context.Context, cfg Config, p paths, save string) (*Sandbox, error) {
	if err := mountRun(p); err != nil {
		return nil, fmt.Errorf("prepare the folders of the sandbox: %w", err)
	}
	streams, err := listenUnix(p.host, filepath.Base(wire.HostSocket))
	if err != nil {
		return nil, fmt.Errorf("listen for init: %w", err)
	}
	if err := writeBundle(cfg, p); err != nil {
		_ = streams.Close()
		return nil, fmt.Errorf("write the bundle of the sandbox: %w", err)
	}
	s := &Sandbox{
		cfg:     cfg,
		paths:   p,
		streams: streams,
		output:  &tail{max: 4 << 10},
		done:    make(chan struct{}),
		shared:  map[fileID]string{},
	}
	args := []string{"run", "--bundle", p.bundle}
	if save != "" {
		args = append(args, "--fs-restore-image-path="+save)
	}
	s.runsc = s.command(context.Background(), append(args, containerID)...)
	s.runsc.Stdout = io.MultiWriter(cfg.Log, s.output)
	s.runsc.Stderr = s.runsc.Stdout
	if err := s.launch(); err != nil {
		_ = streams.Close()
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
	for _, dir := range []string{p.state, p.bundle, p.host, p.shares} {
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
// SIGKILL when ctx is done, or when the thread that starts it ends.
func (s *Sandbox) command(ctx context.Context, args ...string) *exec.Cmd {
	global := []string{
		"--root", s.paths.state,
		"--rootless", "--ignore-cgroups",
		"--network=none", "--host-uds=open",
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
	stderr := &tail{max: 4 << 10}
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
	stopping := s.stopping
	s.ended = true
	stopWatch := s.stopWatch
	s.mu.Unlock()
	if stopWatch != nil {
		stopWatch()
	}
	s.watching.Wait()
	s.mu.Lock()
	if s.disk != nil {
		_ = s.disk.Close()
		s.disk = nil
	}
	s.mu.Unlock()
	switch {
	case err == nil && stopping:
	case err == nil:
		err = errors.New("the sandbox ended")
	default:
		err = fmt.Errorf("the sandbox ended: %w: %s", err, bytes.TrimSpace([]byte(s.output.String())))
	}
	s.err = err
	_ = s.streams.Close()
	if err := unix.Unmount(s.paths.run, unix.MNT_DETACH); err != nil {
		_, _ = fmt.Fprintf(s.cfg.Log, "unmount %s: %v\n", s.paths.run, err)
	}
	close(s.done)
}

// awaitInit waits until init opens its first stream to the host.
func (s *Sandbox) awaitInit(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := s.streams.Accept()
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

// Discarded returns why the files of the last save were not restored, or
// nil.
func (s *Sandbox) Discarded() error { return s.discarded }

// Accept returns the next stream that init opened to the host.
func (s *Sandbox) Accept() (net.Conn, error) {
	s.mu.Lock()
	first := s.first
	s.first = nil
	s.mu.Unlock()
	if first != nil {
		return first, nil
	}
	return s.streams.Accept()
}

// Done is closed when the sandbox ended.
func (s *Sandbox) Done() <-chan struct{} { return s.done }

// Err tells why the sandbox ended, once Done is closed. It is nil after a
// Stop that saved.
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

// Share makes the folder or file of the host at path appear in
// wire.ShareRoot, until the sandbox stops, and returns its name there. A
// path that shows the same file again gets the same share. A path that
// passes through a symbolic link is refused: a program in a sandbox can
// make links in a shared folder, and one of them must not lead a later
// share out to another folder of the host.
func (s *Sandbox) Share(path string) (wire.Share, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return wire.Share{}, fmt.Errorf("share %q: not an absolute, clean path", path)
	}
	fd, err := openNoLinks(path)
	if err != nil {
		return wire.Share{}, fmt.Errorf("share %s: %w", path, err)
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return wire.Share{}, fmt.Errorf("share %s: %w", path, err)
	}
	kind := st.Mode & unix.S_IFMT
	if kind != unix.S_IFDIR && kind != unix.S_IFREG {
		return wire.Share{}, fmt.Errorf("share %s: neither a folder nor a file", path)
	}
	id := fileID{dev: st.Dev, ino: st.Ino}

	s.mu.Lock()
	defer s.mu.Unlock()
	if name, ok := s.shared[id]; ok {
		return wire.Share{Name: name, Path: path}, nil
	}
	name, err := bindShare(s.paths.shares, fd, kind == unix.S_IFDIR)
	if err != nil {
		return wire.Share{}, fmt.Errorf("share %s: %w", path, err)
	}
	s.shared[id] = name
	return wire.Share{Name: name, Path: path}, nil
}

// openNoLinks opens path with O_PATH, one component at a time, and fails
// at a component that is a symbolic link.
func openNoLinks(path string) (int, error) {
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	walked := "/"
	for name := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		next, err := unix.Openat(fd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd, walked = next, filepath.Join(walked, name)
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			_ = unix.Close(fd)
			return -1, err
		}
		if st.Mode&unix.S_IFMT == unix.S_IFLNK {
			_ = unix.Close(fd)
			return -1, fmt.Errorf("%s is a symbolic link, and a shared path cannot pass through one", walked)
		}
	}
	return fd, nil
}

// bindShare binds the file of fd, a folder if folder is set, at a new name
// in the folder of shares dir, and returns the name. The sandbox writes in
// dir too: the name is one that it cannot guess and make first, the target
// is made without following a link, and the bind goes from the file that
// was checked to the target that was made, through their descriptors, even
// if a path changed since.
func bindShare(dir string, fd int, folder bool) (string, error) {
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
	err = unix.Mount(fdPath(fd), fdPath(target), "", unix.MS_BIND|unix.MS_REC, "")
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

// Save keeps what the sandbox wrote to its files, while it runs on.
func (s *Sandbox) Save(ctx context.Context) error {
	return s.checkpoint(ctx, true)
}

// Stop saves what the sandbox wrote to its files, and ends it. It returns
// the error of the save. If the save fails, Stop ends the sandbox anyway,
// and the files of the last save stay; Err tells how the sandbox ended.
func (s *Sandbox) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	if err := s.checkpoint(ctx, false); err != nil {
		s.Kill()
		return err
	}
	select {
	case <-s.done:
	case <-ctx.Done():
		s.Kill()
	}
	return nil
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

// listenUnix listens on a Unix socket named name in dir. It reaches dir
// through a descriptor, since the path of a socket has a short limit.
func listenUnix(dir, name string) (*net.UnixListener, error) {
	d, err := os.Open(dir) //nolint:gosec // a folder of the sandbox
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	addr := &net.UnixAddr{Net: "unix", Name: "/proc/self/fd/" + strconv.Itoa(int(d.Fd())) + "/" + name}
	l, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, err
	}
	// The path through the descriptor is gone once d closes; the socket
	// goes with the file system in memory that holds it.
	l.SetUnlinkOnClose(false)
	return l, nil
}

// tail keeps the last max bytes written to it.
type tail struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
