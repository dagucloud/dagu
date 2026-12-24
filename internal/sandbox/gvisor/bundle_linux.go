// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strconv"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// initPath is where init is in the sandbox.
const initPath = "/.dagu/init"

// capabilities are those of init, and of the commands that it starts: the
// ones that a container runtime gives root by default, and what init needs
// to mount shares and to make its network interface.
var capabilities = []string{
	"CAP_AUDIT_WRITE", "CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_FOWNER", "CAP_FSETID", "CAP_KILL",
	"CAP_MKNOD", "CAP_NET_ADMIN", "CAP_NET_BIND_SERVICE", "CAP_NET_RAW", "CAP_SETFCAP",
	"CAP_SETGID", "CAP_SETPCAP", "CAP_SETUID", "CAP_SYS_ADMIN", "CAP_SYS_CHROOT",
}

// bundle is the part of an OCI runtime config that a sandbox sets.
type bundle struct {
	OCIVersion  string            `json:"ociVersion"`
	Process     process           `json:"process"`
	Root        root              `json:"root"`
	Hostname    string            `json:"hostname"`
	Mounts      []mount           `json:"mounts"`
	Annotations map[string]string `json:"annotations"`
	Linux       linux             `json:"linux"`
}

type process struct {
	User         user                `json:"user"`
	Args         []string            `json:"args"`
	Env          []string            `json:"env"`
	Cwd          string              `json:"cwd"`
	Capabilities map[string][]string `json:"capabilities"`
}

type user struct {
	UID int `json:"uid"`
	GID int `json:"gid"`
}

type root struct {
	Path string `json:"path"`
}

type mount struct {
	Destination string   `json:"destination"`
	Type        string   `json:"type"`
	Source      string   `json:"source"`
	Options     []string `json:"options,omitempty"`
}

type linux struct {
	Namespaces []namespace `json:"namespaces"`
	Resources  resources   `json:"resources"`
}

type namespace struct {
	Type string `json:"type"`
}

type resources struct {
	Memory memory `json:"memory"`
}

type memory struct {
	// Limit is the memory that the sandbox reports as its total. gVisor
	// does not enforce it without cgroups; Sandbox.watch does.
	Limit int64 `json:"limit"`
}

// writeBundle writes the OCI bundle of a sandbox: init as its first process,
// the image as its root file system, with what the sandbox writes kept in
// the folder overlay and limited to the size of its disk.
func writeBundle(cfg Config, p paths) error {
	caps := map[string][]string{}
	for _, set := range []string{"bounding", "effective", "permitted", "inheritable"} {
		caps[set] = capabilities
	}
	b := bundle{
		OCIVersion: "1.0.2",
		Process: process{
			Args:         []string{initPath},
			Env:          []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
			Cwd:          "/",
			Capabilities: caps,
		},
		// Runsc takes the root from the annotations; the path is not used.
		Root:     root{Path: "rootfs"},
		Hostname: "sandbox",
		Mounts: []mount{
			{Destination: "/proc", Type: "proc", Source: "proc"},
			{Destination: "/dev", Type: "tmpfs", Source: "tmpfs"},
			{Destination: "/sys", Type: "sysfs", Source: "sysfs", Options: []string{"ro", "nosuid", "nodev", "noexec"}},
			{Destination: initPath, Type: "bind", Source: cfg.Programs.Init(), Options: []string{"bind", "ro"}},
			// Runsc needs at least one bind mount to keep what the sandbox
			// writes on the disk.
			{Destination: path.Dir(wire.HostSocket), Type: "bind", Source: p.host, Options: []string{"bind", "ro"}},
			{Destination: wire.ShareRoot, Type: "bind", Source: p.shares, Options: []string{"rbind", "rw"}},
		},
		Annotations: map[string]string{
			"dev.gvisor.spec.rootfs.source":  cfg.RootFS,
			"dev.gvisor.spec.rootfs.type":    "erofs",
			"dev.gvisor.spec.rootfs.overlay": "dir=" + p.overlay,
			"dev.gvisor.spec.rootfs.options": "size=" + strconv.FormatInt(cfg.Disk, 10),
		},
		Linux: linux{
			Namespaces: []namespace{{"pid"}, {"ipc"}, {"uts"}, {"mount"}, {"network"}},
			Resources:  resources{Memory: memory{Limit: cfg.Memory}},
		},
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(p.bundle, "config.json"), data, 0o600)
}
