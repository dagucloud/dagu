//go:build linux

// Command init is PID 1 of the guest. It builds the root file system, makes
// the virtual network, runs one job, and powers the VM off.
package main

import (
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/mdlayher/vsock"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/prototype/sandbox/wire"
)

func main() {
	if err := run(); err != nil {
		fmt.Println("init:", err)
	}
	if hostDir != "" {
		return
	}
	unix.Sync()
	// Firecracker on x86-64 has no power switch. It ends on a reset.
	how := unix.LINUX_REBOOT_CMD_POWER_OFF
	if runtime.GOARCH == "amd64" {
		how = unix.LINUX_REBOOT_CMD_RESTART
	}
	_ = unix.Reboot(how)
}

// serving makes the guest run many steps instead of one job.
var serving bool

// hostDir holds the host's sockets where there is no vsock, as in gVisor.
var hostDir = os.Getenv("DAGU_HOST_DIR")

func dialPort(port uint32) (net.Conn, error) {
	if hostDir != "" {
		return net.Dial("unix", filepath.Join(hostDir, "v_"+strconv.Itoa(int(port))))
	}
	return vsock.Dial(vsock.Host, port, nil)
}

func run() error {
	if hostDir != "" {
		return serveSessions()
	}
	if err := mountRoot(); err != nil {
		return err
	}
	if serving {
		return serveSessions()
	}
	conn, err := dialPort(wire.ControlPort)
	if err != nil {
		return fmt.Errorf("control channel: %w", err)
	}
	defer func() { _ = conn.Close() }()
	enc, dec := gob.NewEncoder(conn), gob.NewDecoder(conn)
	code, err := serve(enc, dec)
	ev := wire.Event{Done: true, Exit: code}
	if err != nil {
		ev.Err = err.Error()
	}
	if err := enc.Encode(ev); err != nil {
		return err
	}
	// The host closes the channel once it has read everything.
	_, _ = io.Copy(io.Discard, conn)
	return nil
}

func serve(enc *gob.Encoder, dec *gob.Decoder) (int, error) {
	var job wire.Job
	if err := dec.Decode(&job); err != nil {
		return 1, err
	}
	if err := startNetwork(); err != nil {
		return 1, fmt.Errorf("network: %w", err)
	}
	if err := os.MkdirAll(job.Dir, 0o755); err != nil {
		return 1, err
	}
	for _, f := range job.Files {
		if err := writeFile(job.Dir, f); err != nil {
			return 1, err
		}
	}
	for _, kv := range job.Env {
		if name, value, _ := strings.Cut(kv, "="); name == "PATH" {
			if err := os.Setenv(name, value); err != nil {
				return 1, err
			}
		}
	}
	cmd := exec.Command(job.Argv[0], job.Argv[1:]...)
	cmd.Dir, cmd.Env = job.Dir, job.Env
	w := logWriter{enc}
	cmd.Stdout, cmd.Stderr = w, w
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return 1, err
		}
		code = exit.ExitCode()
	}
	for _, out := range job.Out {
		if err := sendFile(enc, job.Dir, out); err != nil {
			return code, err
		}
	}
	return code, nil
}

type logWriter struct{ enc *gob.Encoder }

func (w logWriter) Write(p []byte) (int, error) {
	return len(p), w.enc.Encode(wire.Event{Log: p})
}

func writeFile(dir string, f wire.File) error {
	path := filepath.Join(dir, f.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if f.Link != "" {
		return os.Symlink(f.Link, path)
	}
	return os.WriteFile(path, f.Data, os.FileMode(f.Mode))
}

// sendFile sends links as links, so that the host's checks are what is tested.
func sendFile(enc *gob.Encoder, dir, rel string) error {
	path := filepath.Join(dir, rel)
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	f := wire.File{Path: rel, Mode: uint32(info.Mode().Perm())}
	if info.Mode()&os.ModeSymlink != 0 {
		f.Link, err = os.Readlink(path)
	} else {
		f.Data, err = os.ReadFile(path)
	}
	if err != nil {
		return err
	}
	return enc.Encode(wire.Event{File: &f})
}

// mountRoot joins the read-only image (vda) and the run's disk (vdb), and
// makes the result the root.
func mountRoot() error {
	if err := mount("proc", "/proc", "proc", 0, ""); err != nil {
		return err
	}
	upper := "ext4"
	source := "/dev/vdb"
	cmdline, _ := os.ReadFile("/proc/cmdline")
	serving = strings.Contains(string(cmdline), "dagu.serve")
	if strings.Contains(string(cmdline), "scratch=tmpfs") {
		upper, source = "tmpfs", "tmpfs"
	}
	steps := []struct {
		source, target, fstype, data string
		flags                        uintptr
	}{
		{"dev", "/dev", "devtmpfs", "", 0},
		{"/dev/vda", "/lower", "ext4", "", unix.MS_RDONLY},
		{source, "/upper", upper, "", 0},
	}
	for _, m := range steps {
		if err := mount(m.source, m.target, m.fstype, m.flags, m.data); err != nil {
			return err
		}
	}
	for _, dir := range []string{"/upper/data", "/upper/work"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := mount("overlay", "/root", "overlay", 0, "lowerdir=/lower,upperdir=/upper/data,workdir=/upper/work"); err != nil {
		return err
	}
	for _, m := range [][3]string{{"proc", "/root/proc", "proc"}, {"sys", "/root/sys", "sysfs"}, {"dev", "/root/dev", "devtmpfs"}, {"tmp", "/root/tmp", "tmpfs"}, {"pts", "/root/dev/pts", "devpts"}, {"shm", "/root/dev/shm", "tmpfs"}} {
		if err := mount(m[0], m[1], m[2], 0, ""); err != nil {
			return err
		}
	}
	if err := unix.Chdir("/root"); err != nil {
		return err
	}
	if err := unix.Mount(".", "/", "", unix.MS_MOVE, ""); err != nil {
		return err
	}
	if err := unix.Chroot("."); err != nil {
		return err
	}
	return unix.Chdir("/")
}

func mount(source, target, fstype string, flags uintptr, data string) error {
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	if err := unix.Mount(source, target, fstype, flags, data); err != nil && !errors.Is(err, syscall.EBUSY) {
		return fmt.Errorf("mount %s on %s: %w", source, target, err)
	}
	return nil
}
