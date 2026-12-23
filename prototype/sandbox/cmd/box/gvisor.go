package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		"--network=none", "--host-uds=open", "run", "--bundle", bundle, "box")
	return exec.Command(os.Getenv("GVISOR"), args...), nil
}
