// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"path"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

const (
	// drainDelay is how long init waits for the output of a command to end
	// after the command and its group ended, for a process that left the
	// group and holds the output open.
	drainDelay = time.Second
	// minRedial and maxRedial bound the wait before init opens another
	// session stream after the host closed one that waited for a command.
	minRedial = 10 * time.Millisecond
	maxRedial = time.Second
)

// server runs the commands of the host.
type server struct {
	dial      func(wire.Kind) (net.Conn, error)
	procs     *procs
	shares    *shares
	listeners *listeners
	setups    *setups
	// limits watches the limits of the VM on a Mac, and is nil in gVisor,
	// whose host watches them.
	limits *limits
	git    *gitConfig
}

func newServer(dial func(wire.Kind) (net.Conn, error)) *server {
	return &server{
		dial:      dial,
		procs:     newProcs(),
		shares:    newShares(wire.ShareRoot, excludeRoot),
		listeners: &listeners{set: map[*listener]struct{}{}},
		setups:    newSetups(setupRoot),
		git:       &gitConfig{root: "/"},
	}
}

// serve keeps a session stream open for the next command, and runs each
// command that arrives. It returns when it cannot open a stream.
func (s *server) serve() error {
	var redial time.Duration
	for {
		conn, err := s.dial(wire.KindSession)
		if err != nil {
			return fmt.Errorf("open a session stream: %w", err)
		}
		r := wire.NewInitReader(conn)
		m, err := r.Read()
		switch m := m.(type) {
		case wire.Start:
			redial = 0
			go s.run(conn, r, m)
		case wire.LookUp:
			redial = 0
			go s.lookUp(conn, m)
		case wire.Forget:
			redial = 0
			go s.forget(conn, m)
		default:
			// The host closed the stream that waited, or broke the protocol.
			if errors.Is(err, wire.ErrProtocol) {
				log.Printf("session: %v", err)
			} else if err == nil {
				log.Printf("session: %T before Start", m)
			}
			_ = conn.Close()
			// A host that closes each stream, as one of another version
			// does, gets them ever more slowly.
			redial = min(max(2*redial, minRedial), maxRedial)
			time.Sleep(redial)
		}
	}
}

// lookUp answers req with where a command would find each of its programs,
// and closes conn.
func (s *server) lookUp(conn net.Conn, req wire.LookUp) {
	defer func() { _ = conn.Close() }()
	w := wire.NewWriter(conn)
	paths, err := s.find(req)
	if err != nil {
		_ = w.Write(wire.StartFailed{Reason: err.Error()})
		return
	}
	_ = w.Write(wire.Found{Paths: paths})
}

// find returns the absolute path of each program of req, or "" for one that
// the sandbox lacks, as a command with the shares and the excluded folders
// of req finds it.
func (s *server) find(req wire.LookUp) ([]string, error) {
	for _, entry := range req.Exclude {
		if err := checkExclude(entry); err != nil {
			return nil, err
		}
	}
	find := func() []string {
		paths := make([]string, len(req.Names))
		for i, name := range req.Names {
			program, err := lookPath(name, req.Env, req.Dir)
			if err != nil {
				continue
			}
			if !path.IsAbs(program) {
				program = path.Join(req.Dir, program)
			}
			if isProgram(program) {
				paths[i] = program
			}
		}
		return paths
	}
	if len(req.Shares) == 0 && len(req.Exclude) == 0 {
		return find(), nil
	}
	var paths []string
	v, err := s.shares.enter(req.Shares, nil, nil, req.Dir, req.Exclude, func() error {
		paths = find()
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.shares.leave(v)
	return paths, nil
}

// session is a command that runs for the host.
type session struct {
	w    *wire.Writer
	proc *proc
	// stdin feeds the input of the command, or is nil when it gets none.
	stdin *feeder
	// outputs are the output of the command and its error output, or its
	// terminal.
	outputs  []*os.File
	terminal *os.File
	// limits is the watch of the limits of the command, or nil.
	limits *commandWatch
	// view is the view of a command with shares, excluded or hidden
	// folders, or links, or nil.
	view *view
}

// run runs a command until it ends, and closes conn. A setup runs in its
// turn, unless the sandbox ran it before.
func (s *server) run(conn net.Conn, r *wire.Reader, start wire.Start) {
	defer func() { _ = conn.Close() }()
	w := wire.NewWriter(conn)
	var in messages = r
	var turn *setupTurn
	if start.Setup != "" {
		if in, turn = s.setups.await(start.Setup, r, w); turn == nil {
			return
		}
		// A setup that did not start passes the turn on when run returns.
		defer func() { _ = turn.end(false) }()
	}
	started := wire.Started{}
	if start.GitConfig != "" {
		// A command whose configuration init cannot keep runs, and its
		// client hears why.
		if err := s.git.keep(start.GitConfig); err != nil {
			started.GitConfigErr = err.Error()
		}
	}
	services, err := listenServices(s.dial, start.Services)
	if err != nil {
		_ = w.Write(wire.StartFailed{Reason: err.Error()})
		return
	}
	defer services.close()
	// The command hears of refusals from its start, before it can connect.
	listener := s.listeners.add()
	sess, err := s.start(w, start)
	if err != nil {
		services.close()
		s.listeners.remove(listener)
		_ = w.Write(wire.StartFailed{Reason: err.Error()})
		return
	}
	started.Pid = sess.proc.pid
	if err := w.Write(started); err != nil {
		s.procs.signal(sess.proc, syscall.SIGKILL)
	}
	go sess.input(in, s.procs)
	var output sync.WaitGroup
	output.Go(func() { sess.pump(sess.outputs[0], func(p []byte) wire.Message { return wire.Stdout(p) }) })
	if len(sess.outputs) > 1 {
		output.Go(func() { sess.pump(sess.outputs[1], func(p []byte) wire.Message { return wire.Stderr(p) }) })
	}
	var notes sync.WaitGroup
	notes.Go(func() {
		for note := range listener.notes {
			_ = w.Write(note)
		}
	})

	status := <-sess.proc.exited
	// The output ends when each process that holds it closed it. Past
	// drainDelay, a process that left the group no longer holds it: each
	// output sends what it holds then, and ends.
	expire := time.AfterFunc(drainDelay, func() {
		for _, f := range sess.outputs {
			_ = f.SetReadDeadline(time.Now())
		}
	})
	output.Wait()
	expire.Stop()
	for _, f := range sess.outputs {
		_ = f.Close()
	}
	sess.stdin.stop()
	if sess.view != nil {
		s.shares.leave(sess.view)
	}
	services.close()
	s.listeners.remove(listener)
	notes.Wait()
	if sess.limits != nil {
		for _, m := range s.limits.finish(sess.limits) {
			_ = w.Write(m)
		}
	}
	// Init killed the rest of the process group of a setup as it reaped
	// the setup, so the next setup can run.
	if turn != nil {
		if err := turn.end(status.Exited() && status.ExitStatus() == 0); err != nil {
			_ = w.Write(wire.SetupNotRecorded{Reason: err.Error()})
		}
	}
	_ = w.Write(exitOf(status))
}

// start starts the command of req, with its shares, excluded and hidden
// folders, and links.
func (s *server) start(w *wire.Writer, req wire.Start) (*session, error) {
	for _, entry := range req.Exclude {
		if err := checkExclude(entry); err != nil {
			return nil, err
		}
	}

	sess := &session{w: w}
	// childFiles are the ends of the command: its input, output, and error
	// output. Init closes them once the command has them.
	var childFiles []*os.File
	attr := &syscall.ProcAttr{Dir: req.Dir, Env: req.Env}
	if req.Terminal != nil {
		terminal, child, err := openTerminal(*req.Terminal)
		if err != nil {
			return nil, err
		}
		sess.terminal, sess.outputs = terminal, []*os.File{terminal}
		sess.stdin = newFeeder(terminal, false, w)
		childFiles = []*os.File{child}
		attr.Files = []uintptr{child.Fd(), child.Fd(), child.Fd()}
		attr.Sys = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	} else {
		pipes, err := openPipes(req.NoStdin)
		if err != nil {
			return nil, err
		}
		sess.outputs = []*os.File{pipes[1].parent, pipes[2].parent}
		if !req.NoStdin {
			sess.stdin = newFeeder(pipes[0].parent, true, w)
		}
		for _, p := range pipes {
			childFiles = append(childFiles, p.child)
			attr.Files = append(attr.Files, p.child.Fd())
		}
		attr.Sys = &syscall.SysProcAttr{Setpgid: true}
	}
	defer func() {
		for _, f := range childFiles {
			_ = f.Close()
		}
	}()

	launch := func() (*proc, error) {
		program, err := lookPath(req.Args[0], req.Env, req.Dir)
		if err != nil {
			return nil, err
		}
		p, err := s.procs.start(func() (int, error) { return forkExec(program, req.Args, attr) })
		if err != nil {
			return nil, fmt.Errorf("run %s in %s: %w", program, req.Dir, err)
		}
		return p, nil
	}
	if s.limits != nil {
		c, err := s.limits.begin()
		if err != nil {
			sess.stdin.stop()
			for _, f := range sess.outputs {
				_ = f.Close()
			}
			return nil, err
		}
		sess.limits = c
		attr.Sys.UseCgroupFD, attr.Sys.CgroupFD = true, c.fd
	}
	var err error
	if len(req.Shares) == 0 && len(req.Exclude) == 0 && len(req.Hidden) == 0 && len(req.Links) == 0 {
		sess.proc, err = launch()
	} else {
		sess.view, err = s.shares.enter(req.Shares, req.Hidden, req.Links, req.Dir, req.Exclude, func() (err error) {
			sess.proc, err = launch()
			return err
		})
	}
	if sess.limits != nil {
		sess.limits.launched()
		if err != nil {
			s.limits.abandon(sess.limits)
		}
	}
	if err != nil {
		sess.stdin.stop()
		for _, f := range sess.outputs {
			_ = f.Close()
		}
		return nil, err
	}
	return sess, nil
}

// input carries what the host sends to the command, until the stream ends.
// The end of the stream before the end of the command kills the command.
func (sess *session) input(r messages, procs *procs) {
	for {
		m, err := r.Read()
		if err != nil {
			// The stream ended: the host lost the command, or the command
			// ended and init closed the stream.
			if errors.Is(err, wire.ErrProtocol) {
				log.Printf("session: %v", err)
			}
			procs.signal(sess.proc, syscall.SIGKILL)
			return
		}
		switch m := m.(type) {
		case wire.Stdin:
			if !sess.stdin.push(m) {
				log.Printf("session: the host sent more input than init granted")
				procs.signal(sess.proc, syscall.SIGKILL)
				return
			}
		case wire.CloseStdin:
			if sess.terminal == nil {
				sess.stdin.close()
			}
		case wire.Signal:
			procs.signal(sess.proc, syscall.Signal(m.Number))
		case wire.Resize:
			if sess.terminal != nil {
				if err := setTerminalSize(sess.terminal, wire.TerminalSize(m)); err != nil {
					log.Printf("session: resize the terminal: %v", err)
				}
			}
		default:
			log.Printf("session: %T while the command runs", m)
			procs.signal(sess.proc, syscall.SIGKILL)
			return
		}
	}
}

// pump sends what the command writes to f, until f ends. After the read
// deadline of f passed, a process that still holds f open no longer delays
// the end: pump sends what f holds then, and stops.
func (sess *session) pump(f *os.File, message func([]byte) wire.Message) {
	buf := make([]byte, wire.MaxData)
	// left is how many more bytes pump sends, or -1 for each until the end.
	left := -1
	for left != 0 {
		p := buf
		if left > 0 {
			p = buf[:min(left, len(buf))]
		}
		n, err := f.Read(p)
		if n > 0 {
			if sess.w.Write(message(p[:n])) != nil {
				return
			}
			if left > 0 {
				left -= n
			}
		}
		switch {
		case errors.Is(err, os.ErrDeadlineExceeded):
			held, open, err := pending(f)
			if err == nil {
				err = f.SetReadDeadline(time.Time{})
			}
			if err != nil {
				log.Printf("session: %v", err)
				return
			}
			if open {
				left = held
			}
		case err != nil:
			// The end of the output, or a terminal whose processes all
			// closed it (EIO).
			return
		}
	}
}

// pending returns how many bytes f holds, and whether a process holds its
// other end open: a writer of a pipe, or the command's side of a terminal.
// Of a terminal, it counts only what a read returns at once.
func pending(f *os.File) (int, bool, error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return 0, false, err
	}
	var held int
	var open bool
	var callErr error
	err = raw.Control(func(fd uintptr) {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}} //nolint:gosec // a descriptor fits in int32.
		if _, callErr = unix.Poll(fds, 0); callErr != nil {
			return
		}
		open = fds[0].Revents&unix.POLLHUP == 0
		// TIOCINQ is FIONREAD, for a pipe as for a terminal.
		held, callErr = unix.IoctlGetInt(int(fd), unix.TIOCINQ)
	})
	return held, open, errors.Join(err, callErr)
}

func exitOf(status syscall.WaitStatus) wire.Exit {
	if status.Signaled() {
		return wire.Exit{Signal: int(status.Signal())}
	}
	return wire.Exit{Code: status.ExitStatus()}
}

// forkExec starts program with no descriptor of init open but those of
// attr.Files. Init marks each of its descriptors close-on-exec first: a
// library can make one without the flag, as the TCP/IP stack of gVisor makes
// the eventfd that stops it, which a command could write to.
func forkExec(program string, args []string, attr *syscall.ProcAttr) (int, error) {
	if err := unix.CloseRange(3, math.MaxUint32, unix.CLOSE_RANGE_CLOEXEC); err != nil {
		return 0, fmt.Errorf("keep the descriptors of init from the command: %w", err)
	}
	return syscall.ForkExec(program, args, attr) //nolint:gosec // the command of a step.
}

// pipe is a pipe of which the command gets one end. The input of a command
// that gets none has no parent, and its child is /dev/null.
type pipe struct{ parent, child *os.File }

// openPipes returns the pipes of the input, output, and error output of a
// command.
func openPipes(noStdin bool) ([3]pipe, error) {
	var pipes [3]pipe
	for i := range pipes {
		var err error
		switch p := &pipes[i]; {
		case i > 0:
			p.parent, p.child, err = os.Pipe()
		case noStdin:
			p.child, err = os.Open(os.DevNull)
		default:
			p.child, p.parent, err = os.Pipe()
		}
		if err != nil {
			for _, p := range pipes[:i] {
				_ = p.parent.Close()
				_ = p.child.Close()
			}
			return pipes, err
		}
	}
	return pipes, nil
}

// openTerminal returns a new terminal of a size: the end of init, and the
// end of the command.
func openTerminal(size wire.TerminalSize) (*os.File, *os.File, error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open a terminal: %w", err)
	}
	// A file in non-blocking mode goes to the poller, so that a deadline
	// stops a Read.
	terminal := os.NewFile(uintptr(fd), "/dev/ptmx")
	child, err := func() (*os.File, error) {
		if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
			return nil, err
		}
		n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
		if err != nil {
			return nil, err
		}
		if err := setTerminalSize(terminal, size); err != nil {
			return nil, err
		}
		name := fmt.Sprintf("/dev/pts/%d", n)
		return os.OpenFile(name, os.O_RDWR|unix.O_NOCTTY, 0) //nolint:gosec // the terminal that the kernel named.
	}()
	if err != nil {
		_ = terminal.Close()
		return nil, nil, fmt.Errorf("open a terminal: %w", err)
	}
	return terminal, child, nil
}

func setTerminalSize(terminal *os.File, size wire.TerminalSize) error {
	raw, err := terminal.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr error
	err = raw.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: size.Rows, Col: size.Cols})
	})
	return errors.Join(err, ioctlErr)
}

// lookPath finds the program of a command as execvp does: a name with a
// slash is a path, which the working directory dir completes, and a name
// without one is looked up in the PATH of env.
func lookPath(name string, env []string, dir string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	list, found := "", false
	for _, kv := range env {
		if value, ok := strings.CutPrefix(kv, "PATH="); ok {
			list, found = value, true
		}
	}
	if !found {
		return "", fmt.Errorf("%q has no slash, and the command has no PATH", name)
	}
	for d := range strings.SplitSeq(list, ":") {
		if d == "" {
			d = "."
		}
		p := path.Join(d, name)
		if !path.IsAbs(p) {
			p = path.Join(dir, p)
		}
		if isProgram(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("%q is not in the PATH of the command", name)
}

// isProgram reports whether p leads to a regular file that someone may
// execute.
func isProgram(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}
