//go:build linux

package main

import (
	"bufio"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/dagucloud/dagu/v2/prototype/sandbox/tree"
	"github.com/dagucloud/dagu/v2/prototype/sandbox/wire"
)

// stateDir keeps what the host and the guest last agreed on, for each
// working directory.
const stateDir = "/var/lib/dagu-sandbox"

func serveSessions() error {
	if err := startNetwork(); err != nil {
		return fmt.Errorf("network: %w", err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	stop := make(chan struct{})
	folders := &folders{byPath: map[string]*folder{}}
	next := make(chan struct{}, 1)
	next <- struct{}{}
	for {
		select {
		case <-stop:
			return nil
		case <-next:
		}
		conn, err := dialPort(wire.SessionPort)
		if err != nil {
			return fmt.Errorf("session channel: %w", err)
		}
		go func() {
			defer func() { _ = conn.Close() }()
			s := newSession(conn)
			var open wire.Open
			if err := s.dec.Decode(&open); err != nil {
				next <- struct{}{}
				return
			}
			if open.Stop {
				close(stop)
				return
			}
			next <- struct{}{}
			out := wire.Out{Exited: true}
			if open.Shell {
				if err := s.shell(open); err != nil {
					out.Err = err.Error()
				}
				_ = s.send(out)
				return
			}
			if err := s.step(open, folders.get(open.Dir)); err != nil {
				out.Err = err.Error()
				_ = s.send(out)
			}
		}()
	}
}

// folder is one working directory, which several steps can use at once.
type folder struct {
	mu     sync.Mutex
	path   string
	base   tree.Tree
	active int
}

type folders struct {
	mu     sync.Mutex
	byPath map[string]*folder
}

func (f *folders) get(path string) *folder {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.byPath[path]
	if !ok {
		d = &folder{path: path, base: tree.Tree{}}
		if file, err := os.Open(d.state()); err == nil {
			_ = gob.NewDecoder(bufio.NewReader(file)).Decode(&d.base)
			_ = file.Close()
		}
		f.byPath[path] = d
	}
	return d
}

func (d *folder) state() string { return filepath.Join(stateDir, url.PathEscape(d.path)) }

func (d *folder) save() error {
	file, err := os.Create(d.state() + ".new")
	if err != nil {
		return err
	}
	w := bufio.NewWriter(file)
	err = errors.Join(gob.NewEncoder(w).Encode(d.base), w.Flush(), file.Close())
	if err != nil {
		return err
	}
	return os.Rename(d.state()+".new", d.state())
}

type session struct {
	conn net.Conn
	dec  *gob.Decoder
	mu   sync.Mutex
	buf  *bufio.Writer
	enc  *gob.Encoder
}

func newSession(conn net.Conn) *session {
	buf := bufio.NewWriterSize(conn, 256<<10)
	return &session{conn: conn, dec: gob.NewDecoder(bufio.NewReaderSize(conn, 256<<10)), buf: buf, enc: gob.NewEncoder(buf)}
}

func (s *session) send(v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.enc.Encode(v); err != nil {
		return err
	}
	return s.buf.Flush()
}

func (s *session) step(open wire.Open, d *folder) error {
	var copied [2]time.Duration
	start := time.Now()
	if !open.Shared {
		if err := s.copyIn(open, d); err != nil {
			return fmt.Errorf("copy in: %w", err)
		}
		copied[0] = time.Since(start)
		defer func() { d.mu.Lock(); d.active--; d.mu.Unlock() }()
	}

	usePath(open.Env)
	cmd := exec.Command(open.Argv[0], open.Argv[1:]...)
	cmd.Dir, cmd.Env = open.Dir, open.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	w := stepLog{s}
	cmd.Stdout, cmd.Stderr = w, w
	// A server that the step left running keeps its output open.
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	// The host says nothing while the command runs. An end of the channel
	// means that the step's owner is gone.
	kept := make(chan wire.Kept, 1)
	go func() {
		var k wire.Kept
		if err := s.dec.Decode(&k); err != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		kept <- k
	}()
	code := 0
	if err := cmd.Wait(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return err
		}
		code = exit.ExitCode()
	}
	if open.Shared {
		return s.send(wire.Out{Exited: true, Exit: code})
	}
	start = time.Now()
	if err := s.copyOut(open, d, kept, code, copied, start); err != nil {
		return fmt.Errorf("copy out: %w", err)
	}
	return nil
}

func (s *session) shell(open wire.Open) error {
	usePath(open.Env)
	cmd := exec.Command(open.Argv[0], open.Argv[1:]...)
	cmd.Dir, cmd.Env = open.Dir, open.Env
	tty, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: open.Rows, Cols: open.Cols})
	if err != nil {
		return err
	}
	defer func() { _ = tty.Close() }()
	go func() {
		for {
			var k wire.Kept
			if err := s.dec.Decode(&k); err != nil {
				_ = cmd.Process.Kill()
				return
			}
			_, _ = tty.Write(k.Input)
		}
	}()
	_, _ = io.Copy(stepLog{s}, tty)
	_ = cmd.Wait()
	return nil
}

type stepLog struct{ s *session }

func (w stepLog) Write(p []byte) (int, error) { return len(p), w.s.send(wire.Out{Log: p}) }

// copyIn takes what changed on the host since both sides last agreed. A file
// that only the guest changed belongs to a step that still runs, or to one
// that the host lost, so it stays.
func (s *session) copyIn(open wire.Open, d *folder) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := os.MkdirAll(d.path, 0o755); err != nil {
		return err
	}
	here, err := tree.Scan(d.path, open.Exclude)
	if err != nil {
		return err
	}
	var want wire.Want
	var gone []string
	for path, host := range open.Tree {
		mine, ok := here[path]
		if ok && mine == host {
			d.base[path] = host
			continue
		}
		base, had := d.base[path]
		hostChanged := !had || base != host
		guestChanged := ok != had || ok && mine != base
		if hostChanged && (!guestChanged || d.active == 0) {
			want.Paths = append(want.Paths, path)
		}
	}
	for path, mine := range here {
		if _, ok := open.Tree[path]; ok {
			continue
		}
		if base, had := d.base[path]; had && (mine == base || d.active == 0) {
			gone = append(gone, path)
		}
	}
	for path := range d.base {
		if _, ok := open.Tree[path]; !ok {
			delete(d.base, path)
		}
	}
	slices.Sort(want.Paths)
	if err := s.send(want); err != nil {
		return err
	}
	root, err := os.OpenRoot(d.path)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	w := tree.Writer{Root: root}
	slices.Sort(gone)
	for _, path := range slices.Backward(gone) {
		if err := w.Put(tree.Item{Path: path, Delete: true}); err != nil {
			return err
		}
	}
	for {
		var it tree.Item
		if err := s.dec.Decode(&it); err != nil {
			return err
		}
		if it.End {
			break
		}
		if err := w.Put(it); err != nil {
			return err
		}
		d.base[it.Path] = it.Meta
	}
	if err := w.Close(); err != nil {
		return err
	}
	d.active++
	return d.save()
}

func (s *session) copyOut(open wire.Open, d *folder, kept <-chan wire.Kept, code int, copied [2]time.Duration, start time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	here, err := tree.Scan(d.path, open.Exclude)
	if err != nil {
		return err
	}
	copied[1] = time.Since(start)
	if err := s.send(wire.Out{Exited: true, Exit: code, Copied: copied}); err != nil {
		return err
	}
	emit := func(it tree.Item) error { return s.enc.Encode(wire.Out{Item: &it}) }
	s.mu.Lock()
	for _, path := range here.Paths() {
		mine := here[path]
		base, had := d.base[path]
		if had && base == mine {
			continue
		}
		if err := tree.Send(d.path, tree.Item{Path: path, Meta: mine, Base: base, Had: had}, emit); err != nil {
			// Another step changes it now, and will send it at its own end.
			fmt.Println("init:", err)
		}
	}
	for _, path := range slices.Backward(d.base.Paths()) {
		if _, ok := here[path]; !ok && !tree.Excluded(path, open.Exclude) {
			if err := emit(tree.Item{Path: path, Base: d.base[path], Had: true, Delete: true}); err != nil {
				s.mu.Unlock()
				return err
			}
		}
	}
	err = errors.Join(emit(tree.Item{End: true}), s.buf.Flush())
	s.mu.Unlock()
	if err != nil {
		return err
	}
	k := <-kept
	for _, path := range k.Paths {
		if mine, ok := here[path]; ok {
			d.base[path] = mine
		} else {
			delete(d.base, path)
		}
	}
	return d.save()
}

// usePath makes the step's PATH the one that finds its command.
func usePath(env []string) {
	for _, kv := range env {
		if name, value, _ := strings.Cut(kv, "="); name == "PATH" && os.Getenv("PATH") != value {
			_ = os.Setenv(name, value)
		}
	}
}
