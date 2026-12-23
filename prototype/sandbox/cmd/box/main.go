// Command box runs steps in named VMs that stay between runs.
//
//	box run -name dev -image <disk> -dir <folder> [options] -- <command>
//	box shell <name> <image disk> [command]
//	box ls
//	box rm <name>
//
// Needs BUILD (binaries), KERNEL, EMPTY (an empty ext4 disk), and BOX_HOME.
package main

import (
	"bufio"
	"encoding/gob"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/prototype/sandbox/tree"
	"github.com/dagucloud/dagu/v2/prototype/sandbox/wire"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	if len(os.Args) < 2 {
		fail(errors.New("usage: box run | ls | rm"))
	}
	home := os.Getenv("BOX_HOME")
	switch os.Args[1] {
	case "run":
		code, err := run(home, os.Args[2:])
		if err != nil {
			fail(err)
		}
		os.Exit(code)
	case "shell":
		if err := shell(home, os.Args[2:]); err != nil {
			fail(err)
		}
	case "serve":
		if err := serve(os.Args[2:]); err != nil {
			fail(err)
		}
	case "ls":
		if err := ls(home); err != nil {
			fail(err)
		}
	case "rm":
		dir := filepath.Join(home, filepath.Base(os.Args[2]))
		lock, err := lockBox(dir)
		if err != nil {
			fail(fmt.Errorf("%s is in use", os.Args[2]))
		}
		defer func() { _ = lock.Close() }()
		if err := os.RemoveAll(dir); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "box:", err)
	os.Exit(125)
}

func ls(home string) error {
	entries, err := os.ReadDir(home)
	if err != nil {
		return err
	}
	for _, e := range entries {
		dir := filepath.Join(home, e.Name())
		info, err := os.Stat(filepath.Join(dir, "disk.ext4"))
		if err != nil {
			continue
		}
		state := "running"
		if lock, err := lockBox(dir); err == nil {
			state = "stopped"
			_ = lock.Close()
		}
		used := info.Sys().(*syscall.Stat_t).Blocks * 512
		fmt.Printf("%s\t%s\t%d MiB\n", e.Name(), state, used>>20)
	}
	return nil
}

func lockBox(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func run(home string, args []string) (int, error) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	name := fs.String("name", "dev", "the VM to share")
	image := fs.String("image", "", "image disk")
	dir := fs.String("dir", "", "working directory")
	idle := fs.Duration("idle", 5*time.Second, "how long the VM stays without a step")
	shared := fs.Bool("shared", false, "the VM sees the folder itself")
	verbose := fs.Bool("v", false, "print timings")
	var env, exclude, network list
	fs.Var(&env, "env", "NAME=value")
	fs.Var(&exclude, "exclude", "path that is not copied (default node_modules, .venv)")
	fs.Var(&network, "network", "host[:port]; without it, the Internet")
	if err := fs.Parse(args); err != nil {
		return 0, err
	}
	if len(exclude) == 0 {
		exclude = list{"node_modules", ".venv"}
	}
	work, err := filepath.Abs(*dir)
	if err != nil {
		return 0, err
	}
	box := filepath.Join(home, *name)
	if err := os.MkdirAll(box, 0o700); err != nil {
		return 0, err
	}

	start := time.Now()
	serveArgs := []string{"serve", "-dir", box, "-image", *image, "-idle", idle.String()}
	for _, n := range network {
		serveArgs = append(serveArgs, "-network", n)
	}
	conn, err := connect(box, serveArgs)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	ready := time.Since(start)

	if *shared {
		return runShared(conn, wire.Open{Shared: true, Dir: work, Argv: fs.Args(), Env: env})
	}
	start = time.Now()
	host, err := tree.Scan(work, exclude)
	if err != nil {
		return 0, err
	}
	scanned := time.Since(start)
	start = time.Now()

	buf := bufio.NewWriterSize(conn, 256<<10)
	enc := gob.NewEncoder(buf)
	dec := gob.NewDecoder(bufio.NewReaderSize(conn, 256<<10))
	open := wire.Open{Dir: work, Exclude: exclude, Tree: host, Argv: fs.Args(), Env: env}
	if err := errors.Join(enc.Encode(open), buf.Flush()); err != nil {
		return 0, err
	}
	var want wire.Want
	if err := dec.Decode(&want); err != nil {
		return 0, fmt.Errorf("the VM ended: %w", err)
	}
	var sent int64
	for _, path := range want.Paths {
		m, ok := host[path]
		if !ok {
			return 0, fmt.Errorf("the VM asked for %q", path)
		}
		sent += m.Size
		if err := tree.Send(work, tree.Item{Path: path, Meta: m}, func(it tree.Item) error { return enc.Encode(it) }); err != nil {
			return 0, err
		}
	}
	if err := errors.Join(enc.Encode(tree.Item{End: true}), buf.Flush()); err != nil {
		return 0, err
	}

	root, err := os.OpenRoot(work)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	w := &tree.Writer{Root: root, Exclude: exclude, Check: true}
	code := 0
	var exited time.Time
	var got int64
	var copied [2]time.Duration
	for {
		var out wire.Out
		if err := dec.Decode(&out); err != nil {
			return 0, fmt.Errorf("the VM ended: %w", err)
		}
		switch {
		case out.Exited:
			if out.Err != "" {
				return 0, errors.New(out.Err)
			}
			code, exited, copied = out.Exit, time.Now(), out.Copied
			continue
		case out.Item == nil:
			_, _ = os.Stdout.Write(out.Log)
			continue
		}
		if out.Item.End {
			break
		}
		got += int64(len(out.Item.Data))
		if err := w.Put(*out.Item); err != nil {
			return 0, err
		}
	}
	if err := errors.Join(w.Close(), enc.Encode(wire.Kept{Paths: w.Applied}), buf.Flush()); err != nil {
		return 0, err
	}
	// The guest closes once it has stored what both sides agree on.
	_, _ = io.Copy(io.Discard, conn)
	if *verbose {
		fmt.Fprintf(os.Stderr, "[box] VM ready %d ms | host scan %d ms, %d paths | in %d paths, %.1f MB, guest %d ms | out %d paths, %.1f MB, %d ms after exit\n",
			ready.Milliseconds(), scanned.Milliseconds(), len(host), len(want.Paths), float64(sent)/1e6, copied[0].Milliseconds(),
			len(w.Applied), float64(got)/1e6, time.Since(exited).Milliseconds()+copied[1].Milliseconds())
	}
	for _, path := range w.Refused {
		fmt.Fprintln(os.Stderr, "[box] not copied back:", path)
	}
	for _, path := range w.Conflicts {
		fmt.Fprintln(os.Stderr, "[box] changed on both sides, the host's stays:", path)
	}
	if len(w.Conflicts) > 0 && code == 0 {
		code = 1
	}
	return code, nil
}

func runShared(conn net.Conn, open wire.Open) (int, error) {
	if err := gob.NewEncoder(conn).Encode(open); err != nil {
		return 0, err
	}
	dec := gob.NewDecoder(bufio.NewReader(conn))
	for {
		var out wire.Out
		if err := dec.Decode(&out); err != nil {
			return 0, fmt.Errorf("the VM ended: %w", err)
		}
		if out.Exited {
			if out.Err != "" {
				return 0, errors.New(out.Err)
			}
			return out.Exit, nil
		}
		_, _ = os.Stdout.Write(out.Log)
	}
}

// connect reaches the VM's process, and starts it when there is none.
func connect(box string, serveArgs []string) (net.Conn, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err := net.Dial("unix", filepath.Join(box, "sock")); err == nil {
			// The process greets once a VM serves the connection.
			hello := make([]byte, 1)
			if _, err := io.ReadFull(conn, hello); err == nil {
				return conn, nil
			}
			_ = conn.Close()
		}
		if lock, err := lockBox(box); err == nil {
			_ = lock.Close()
			logFile, err := os.OpenFile(filepath.Join(box, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return nil, err
			}
			cmd := exec.Command(self, serveArgs...)
			cmd.Stderr = logFile
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err := cmd.Start(); err != nil {
				return nil, err
			}
			go func() { _ = cmd.Wait() }()
			_ = logFile.Close()
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil, fmt.Errorf("the VM did not start, see %s", filepath.Join(box, "log"))
}
