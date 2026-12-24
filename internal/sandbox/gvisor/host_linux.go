// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// OwnerAttr returns the attributes of a process that owns sandboxes: a new
// session, and a user and a mount namespace of its own, in which it is root.
// It mounts the folders that it shares in its namespace, and they reach the
// running sandbox, but not the host.
func OwnerAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Setsid:      true,
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
}

// HostError is the error of a host that cannot start a sandbox.
type HostError struct {
	Missing []Need
}

// Need is something that a host lacks to start a sandbox, and how to add
// it.
type Need struct {
	What string
	// Fix is what to run, or to change, to add it.
	Fix string
}

func (e *HostError) Error() string {
	var b strings.Builder
	b.WriteString("this host cannot start a sandbox:")
	for _, n := range e.Missing {
		fmt.Fprintf(&b, "\n- %s\n  %s", n.What, strings.ReplaceAll(n.Fix, "\n", "\n  "))
	}
	return b.String()
}

// Check returns a *HostError that lists what this host lacks to start a
// sandbox with the programs p, run by the executable exe, or nil.
func Check(p Programs, exe string) error {
	if _, err := GVisorFiles(runtime.GOARCH); err != nil {
		return &HostError{Missing: []Need{{What: err.Error(), Fix: "Run the sandboxed steps on a host with amd64 or arm64."}}}
	}
	var missing []Need
	if err := p.Verify(); err != nil {
		missing = append(missing, Need{What: err.Error(), Fix: "Install the programs beside dagu, or build them with: make sandbox"})
	}
	missing = append(missing, checkNamespaces(p, exe)...)
	if len(missing) > 0 {
		return &HostError{Missing: missing}
	}
	return nil
}

// checkNamespaces tells why this process cannot run an owner of sandboxes,
// which needs a user namespace in which it can mount, and runsc, which makes
// user namespaces in it.
func checkNamespaces(p Programs, exe string) []Need {
	var missing []Need
	if sysctl("kernel/unprivileged_userns_clone") == "0" {
		missing = append(missing, Need{
			What: "Unprivileged user namespaces are off.",
			Fix: "sudo sysctl -w kernel.unprivileged_userns_clone=1\n" +
				"echo kernel.unprivileged_userns_clone=1 | sudo tee /etc/sysctl.d/90-dagu-sandbox.conf",
		})
	}
	if sysctl("user/max_user_namespaces") == "0" {
		missing = append(missing, Need{
			What: "The kernel allows no user namespace.",
			Fix: "sudo sysctl -w user.max_user_namespaces=15000\n" +
				"echo user.max_user_namespaces=15000 | sudo tee /etc/sysctl.d/90-dagu-sandbox.conf",
		})
	}
	profile := currentProfile()
	container := inContainer()
	if container && seccompFiltered() {
		missing = append(missing, Need{
			What: "The seccomp profile of the container refuses user namespaces and mounts.",
			Fix:  "Run the container with: --security-opt seccomp=unconfined",
		})
	}
	if container && strings.HasPrefix(profile, "docker-default") {
		missing = append(missing, Need{
			What: "The AppArmor profile docker-default of the container refuses mounts.",
			Fix:  "Run the container with: --security-opt apparmor=unconfined",
		})
	}
	if sysctl("kernel/apparmor_restrict_unprivileged_userns") == "1" && profile == "unconfined" {
		if container {
			// The fix runs on the host, which does not know the paths of the
			// programs in the container that a profile names.
			missing = append(missing, Need{
				What: "AppArmor on the host of the container restricts unprivileged user namespaces, as on Ubuntu 23.10 and later.",
				Fix: "# On the host:\n" +
					"sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0\n" +
					"echo kernel.apparmor_restrict_unprivileged_userns=0 | sudo tee /etc/sysctl.d/90-dagu-sandbox.conf",
			})
		} else {
			missing = append(missing, Need{
				What: "AppArmor restricts unprivileged user namespaces, as on Ubuntu 23.10 and later.",
				Fix:  appArmorFix(p, exe),
			})
		}
	}
	if len(missing) > 0 {
		return missing
	}
	// A user namespace that this process makes is the first thing that the
	// owner needs; a policy that the checks above do not know can refuse it.
	probe := exec.Command(p.Runsc(), "--version") //nolint:gosec // runsc of this release
	probe.SysProcAttr = OwnerAttr()
	if out, err := probe.CombinedOutput(); err != nil {
		missing = append(missing, Need{
			What: fmt.Sprintf("This process cannot make a user namespace and run runsc in it: %v %s", err, bytes.TrimSpace(out)),
			Fix:  "Allow unprivileged user namespaces and mounts in them for dagu and the programs in " + p.Dir + ".",
		})
	}
	return missing
}

// appArmorFix returns the commands that let exe and the programs p make
// user namespaces.
func appArmorFix(p Programs, exe string) string {
	return fmt.Sprintf(`sudo tee /etc/apparmor.d/dagu-sandbox <<'EOF'
abi <abi/4.0>,
include <tunables/global>
profile dagu-sandbox %s flags=(unconfined) {
  userns,
}
profile dagu-sandbox-programs %s flags=(unconfined) {
  userns,
}
EOF
sudo apparmor_parser -r /etc/apparmor.d/dagu-sandbox`, exe, filepath.Join(p.Dir, "{runsc,gvisor-bin/*}"))
}

// sysctl returns the value of the kernel setting at /proc/sys/name, or ""
// when it does not exist.
func sysctl(name string) string {
	data, err := os.ReadFile(filepath.Join("/proc/sys", name)) //nolint:gosec // a kernel setting
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// currentProfile returns the AppArmor profile of this process, such as
// "unconfined" or "docker-default (enforce)", or "" without AppArmor.
func currentProfile() string {
	data, err := os.ReadFile("/proc/self/attr/apparmor/current")
	if errors.Is(err, os.ErrNotExist) {
		data, err = os.ReadFile("/proc/self/attr/current")
	}
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(data), "\x00"))
}

// inContainer reports whether this process runs in a Docker or a Podman
// container.
func inContainer() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

// seccompFiltered reports whether a seccomp filter applies to this process.
func seccompFiltered() bool {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if value, ok := strings.CutPrefix(scanner.Text(), "Seccomp:"); ok {
			return strings.TrimSpace(value) == "2"
		}
	}
	return false
}
