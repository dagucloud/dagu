//go:build linux

// Command jail starts Firecracker without root. Firecracker gets its own
// user, mount, PID, IPC, UTS, and network namespace, a root folder that holds
// only what it needs, no capability, and its own seccomp filter.
//
//	jail <folder> <firecracker> <name>=<file>...
//
// The folder holds vm.json and the sockets. Each file is mounted at /<name>,
// read-only when its name does not start with "rw-".
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	inside = "DAGU_JAIL_INSIDE"
	// bare starts Firecracker with no namespace and no root folder of its
	// own, for a container, whose default seccomp filter refuses them.
	bare = "DAGU_JAIL_BARE"
)

func main() {
	if len(os.Args) < 3 {
		fail(fmt.Errorf("usage: jail <folder> <firecracker> <name>=<file>..."))
	}
	if os.Getenv(inside) != "" {
		fail(enter(os.Args[1], os.Args[2], os.Args[3:]))
	}
	self, err := os.Executable()
	if err != nil {
		fail(err)
	}
	if os.Getenv(bare) != "" {
		cmd := exec.Command(os.Args[2], "--no-api", "--config-file", filepath.Join(os.Args[1], "vm.json"))
		cmd.Env = []string{}
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		watch(cmd)
		return
	}
	cmd := exec.Command(self, os.Args[1:]...)
	cmd.Env = []string{inside + "=1"}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: unix.CLONE_NEWUSER | unix.CLONE_NEWNS | unix.CLONE_NEWPID |
			unix.CLONE_NEWIPC | unix.CLONE_NEWUTS | unix.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		Pdeathsig:   syscall.SIGKILL,
	}
	watch(cmd)
}

// watch runs the command until it ends or the supervisor does.
func watch(cmd *exec.Cmd) {
	// Pdeathsig follows the thread that starts the process.
	runtime.LockOSThread()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fail(fmt.Errorf("start: %w", err))
	}
	go func() {
		// The supervisor holds the other end, so the VM ends with it.
		buf := make([]byte, 1)
		for {
			if _, err := os.Stdin.Read(buf); err != nil {
				_ = cmd.Process.Kill()
				return
			}
		}
	}()
	if err := cmd.Wait(); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "jail:", err)
	os.Exit(1)
}

func enter(root, firecracker string, files []string) error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("private mounts: %w", err)
	}
	if err := unix.Mount(root, root, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	files = append(files, "fc="+firecracker, "rw-kvm=/dev/kvm")
	for _, f := range files {
		name, source, _ := strings.Cut(f, "=")
		if err := bind(source, filepath.Join(root, name), !strings.HasPrefix(name, "rw-")); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "dev"), 0o755); err != nil {
		return err
	}
	if err := os.Symlink("/rw-kvm", filepath.Join(root, "dev/kvm")); err != nil {
		return err
	}
	if err := os.Chdir(root); err != nil {
		return err
	}
	// Both arguments as "." stack the old root over the new one, so that it
	// can be detached at once.
	if err := unix.PivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := unix.Unmount(".", unix.MNT_DETACH); err != nil {
		return err
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	for c := range uintptr(64) {
		_ = unix.Prctl(unix.PR_CAPBSET_DROP, c, 0, 0, 0)
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	return unix.Exec("/fc", []string{"fc", "--no-api", "--config-file", "/vm.json"}, nil)
}

func bind(source, target string, readOnly bool) error {
	f, err := os.Create(target)
	if err != nil {
		return err
	}
	_ = f.Close()
	if err := unix.Mount(source, target, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	if !readOnly {
		return nil
	}
	// A user namespace must keep the flags that the source is mounted with.
	var st unix.Statfs_t
	if err := unix.Statfs(target, &st); err != nil {
		return err
	}
	keep := uintptr(st.Flags) & (unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC | unix.MS_NOATIME | unix.MS_NODIRATIME)
	return unix.Mount("", target, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|keep, "")
}
