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

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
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

// Check returns a *sandbox.HostError that lists what this host lacks to
// start a sandbox with the programs p, run by the executable exe, or nil.
// fix says how to get the programs when they fail. An owner runs its copy
// of them from the folder runFrom. Check runs runsc only once it verified
// the programs.
func Check(p Programs, exe, fix, runFrom string) error {
	if _, err := GVisorFiles(runtime.GOARCH); err != nil {
		return &sandbox.HostError{Missing: []sandbox.Need{{What: err.Error(), Fix: "Run the sandboxed steps on a host with amd64 or arm64."}}}
	}
	var missing []sandbox.Need
	verifyErr := p.Verify()
	if verifyErr != nil {
		missing = append(missing, sandbox.Need{What: verifyErr.Error(), Fix: fix})
	}
	need, err := execNeed(runFrom)
	if err != nil {
		return err
	}
	missing = append(missing, need...)
	missing = append(missing, checkSettings(exe)...)
	if verifyErr == nil {
		missing = append(missing, probe(p, len(missing) > 0)...)
	}
	if len(missing) > 0 {
		return &sandbox.HostError{Missing: missing}
	}
	return nil
}

// execNeed returns the need of the folder dir on a file system mounted
// noexec, from which no program runs. A folder that does not exist yet is
// on the file system of the nearest folder above it.
func execNeed(dir string) ([]sandbox.Need, error) {
	var st unix.Statfs_t
	for at := dir; ; {
		err := unix.Statfs(at, &st)
		if err == nil {
			break
		}
		parent := filepath.Dir(at)
		if !errors.Is(err, unix.ENOENT) || parent == at {
			return nil, fmt.Errorf("statfs %s: %w", at, err)
		}
		at = parent
	}
	if st.Flags&unix.ST_NOEXEC == 0 {
		return nil, nil
	}
	return []sandbox.Need{{
		What: fmt.Sprintf("Sandboxes run their programs from %s, on a file system mounted noexec.", dir),
		Fix:  "Mount that file system without noexec, or set paths.data_dir to a folder on one that allows programs to run.",
	}}, nil
}

// checkSettings tells which settings of this host keep a process from
// running an owner of sandboxes, which needs a user namespace in which it
// can mount, and runsc, which makes user namespaces in it.
func checkSettings(exe string) []sandbox.Need {
	var missing []sandbox.Need
	if sysctl("kernel/unprivileged_userns_clone") == "0" {
		missing = append(missing, sandbox.Need{
			What: "Unprivileged user namespaces are off.",
			Fix:  sysctlFix("kernel.unprivileged_userns_clone", "1"),
		})
	}
	if sysctl("user/max_user_namespaces") == "0" {
		missing = append(missing, sandbox.Need{
			What: "The kernel allows no user namespace.",
			Fix:  sysctlFix("user.max_user_namespaces", "15000"),
		})
	}
	profile := currentProfile()
	container := inContainer()
	if container && strings.HasPrefix(profile, "docker-default") {
		missing = append(missing, sandbox.Need{
			What: "The AppArmor profile docker-default of the container refuses mounts.",
			Fix:  "Run the container with: --security-opt apparmor=unconfined",
		})
	}
	if sysctl("kernel/apparmor_restrict_unprivileged_userns") == "1" && profile == "unconfined" {
		if container {
			// The fix runs on the host, which does not know the paths of the
			// programs in the container that a profile names.
			missing = append(missing, sandbox.Need{
				What: "AppArmor on the host of the container restricts unprivileged user namespaces, as on Ubuntu 23.10 and later.",
				Fix:  "# On the host:\n" + sysctlFix("kernel.apparmor_restrict_unprivileged_userns", "0"),
			})
		} else {
			missing = append(missing, sandbox.Need{
				What: "AppArmor restricts unprivileged user namespaces, as on Ubuntu 23.10 and later.",
				Fix:  appArmorFix(exe),
			})
		}
	}
	return missing
}

// probe runs runsc in a user and a mount namespace that this process makes,
// as an owner does, since a policy that the settings do not show can refuse
// that. In a container, a seccomp filter is the likely cause of a refusal;
// a filter that allows the namespaces is no need. Otherwise a refusal is
// named unless a need that Check found explains it.
func probe(p Programs, explained bool) []sandbox.Need {
	cmd := exec.Command(p.Runsc(), "--version") //nolint:gosec // runsc of this release, verified
	cmd.SysProcAttr = OwnerAttr()
	out, err := cmd.CombinedOutput()
	switch {
	case err == nil:
		return nil
	case inContainer() && seccompFiltered():
		return []sandbox.Need{{
			What: "The seccomp profile of the container refuses user namespaces.",
			Fix:  "Run the container with: --security-opt seccomp=unconfined",
		}}
	case explained:
		return nil
	}
	return []sandbox.Need{{
		What: fmt.Sprintf("This process cannot make a user namespace and run runsc in it: %v %s", err, bytes.TrimSpace(out)),
		Fix:  "Allow unprivileged user namespaces and mounts in them for dagu and the programs in " + p.Dir + ".",
	}}
}

// sysctlFix returns the commands that set the kernel setting name to value
// now and after a restart, each setting in a file of its own.
func sysctlFix(name, value string) string {
	return fmt.Sprintf("sudo sysctl -w %[1]s=%[2]s\necho %[1]s=%[2]s | sudo tee /etc/sysctl.d/90-dagu-%[1]s.conf", name, value)
}

// appArmorFix returns the commands that let exe make user namespaces. The
// programs that it runs, runsc among them, stay under its profile.
func appArmorFix(exe string) string {
	return fmt.Sprintf(`sudo tee /etc/apparmor.d/dagu-sandbox <<'EOF'
abi <abi/4.0>,
include <tunables/global>
profile dagu-sandbox %s flags=(unconfined) {
  userns,
}
EOF
sudo apparmor_parser -r /etc/apparmor.d/dagu-sandbox`, exe)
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
