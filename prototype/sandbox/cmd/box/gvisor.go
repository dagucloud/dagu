package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// gvisorCommand runs the guest's init in gVisor. The image is a folder, and
// SHARE lists the host folders that the sandbox sees at their own paths.
func gvisorCommand(sockets, image, box string) (*exec.Cmd, error) {
	root := image
	if os.Getenv("GVISOR_OWN_ROOT") != "" {
		root = filepath.Join(box, "root")
		if _, err := os.Stat(root); err != nil {
			if err := exec.Command("cp", "-a", image, root).Run(); err != nil {
				return nil, err
			}
		}
	}
	type m = map[string]any
	mounts := []m{
		{"destination": "/proc", "type": "proc", "source": "proc"},
		{"destination": "/dev", "type": "tmpfs", "source": "tmpfs"},
		{"destination": "/tmp", "type": "tmpfs", "source": "tmpfs"},
		{"destination": "/.dagu", "type": "bind", "source": sockets, "options": []string{"rbind", "rw"}},
		{"destination": "/.dagu-init", "type": "bind", "source": filepath.Join(os.Getenv("BUILD"), "init"), "options": []string{"bind", "ro"}},
	}
	for _, dir := range strings.Fields(os.Getenv("SHARE")) {
		mounts = append(mounts, m{"destination": dir, "type": "bind", "source": dir, "options": []string{"rbind", "rw"}})
		own := filepath.Join(box, "own", dir, "node_modules")
		if err := os.MkdirAll(own, 0o755); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755); err != nil {
			return nil, err
		}
		mounts = append(mounts, m{"destination": filepath.Join(dir, "node_modules"), "type": "bind", "source": own, "options": []string{"rbind", "rw"}})
	}
	var caps []string
	for _, c := range strings.Fields("CHOWN DAC_OVERRIDE FOWNER FSETID SETUID SETGID SETPCAP NET_ADMIN NET_RAW NET_BIND_SERVICE SYS_CHROOT KILL MKNOD AUDIT_WRITE SETFCAP") {
		caps = append(caps, "CAP_"+c)
	}
	spec := m{
		"ociVersion": "1.0.0",
		"root":       m{"path": root},
		"mounts":     mounts,
		"hostname":   "sandbox",
		"process": m{"user": m{"uid": 0, "gid": 0}, "args": []string{"/.dagu-init"}, "cwd": "/",
			"env":          []string{"DAGU_HOST_DIR=/.dagu", "PATH=/usr/bin:/bin"},
			"capabilities": m{"bounding": caps, "effective": caps, "permitted": caps, "inheritable": caps}},
		"linux": m{"namespaces": []m{{"type": "pid"}, {"type": "ipc"}, {"type": "uts"}, {"type": "mount"}, {"type": "network"}}},
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	// Not below sockets, which the sandbox sees.
	if err := os.RemoveAll(filepath.Join(box, "state")); err != nil {
		return nil, err
	}
	bundle := filepath.Join(box, "bundle")
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(bundle, "config.json"), data, 0o600); err != nil {
		return nil, err
	}
	args := append(strings.Fields(os.Getenv("GVISOR_FLAGS")), "--root", filepath.Join(box, "state"), "--rootless", "--ignore-cgroups",
		"--network=none", "--host-uds=open")
	if saves() {
		store := filepath.Join(box, "store")
		if err := errors.Join(os.RemoveAll(store), os.MkdirAll(store, 0o700)); err != nil {
			return nil, err
		}
		size := os.Getenv("BOX_DISK")
		if size == "" {
			size = "20g"
		}
		args = append(args, "--overlay2=root:dir="+store+",size="+size)
	}
	args = append(args, "run", "--bundle", bundle)
	if _, err := os.Stat(filepath.Join(box, "saved", "fscheckpoint.pb")); err == nil && saves() {
		args = append(args, "--fs-restore-image-path="+filepath.Join(box, "saved"))
	}
	return exec.Command(os.Getenv("GVISOR"), append(args, "box")...), nil
}

func saves() bool { return os.Getenv("GVISOR") != "" && os.Getenv("BOX_SAVE") != "" }

// save keeps what the sandbox wrote to its root, and ends the sandbox.
func save(box string) error {
	next, saved, old := filepath.Join(box, "saving"), filepath.Join(box, "saved"), filepath.Join(box, "replaced")
	if err := errors.Join(os.RemoveAll(next), os.RemoveAll(old), os.MkdirAll(next, 0o700)); err != nil {
		return err
	}
	start := time.Now()
	out, err := exec.Command(os.Getenv("GVISOR"), "--root", filepath.Join(box, "state"), "--rootless", "--ignore-cgroups",
		"fscheckpoint", "--image-path", next, "box").CombinedOutput()
	if err != nil {
		return fmt.Errorf("save: %w: %s", err, out)
	}
	fmt.Fprintf(os.Stderr, "saved in %d ms\n", time.Since(start).Milliseconds())
	if err := os.Rename(saved, old); err != nil && !os.IsNotExist(err) {
		return err
	}
	return errors.Join(os.Rename(next, saved), os.RemoveAll(old))
}
