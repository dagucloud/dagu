// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/spf13/cobra"
)

// envKeyContainerUID is set by the official images to the UID that their
// entrypoint runs Dagu as. 0 keeps Dagu running as root.
const envKeyContainerUID = "PUID"

// Bits of the effective capability set in /proc/<pid>/status.
const (
	capabilitySetGID = 6
	capabilitySetUID = 7
)

// startEnviron is the environment before a command claims any of it.
var startEnviron = os.Environ()

// processIdentity is what /proc/<pid>/status says a process runs as.
type processIdentity struct {
	uid, gid     int
	groups       []int
	capabilities uint64
}

func (p processIdentity) canSwitchUser() bool {
	const required = 1<<capabilitySetGID | 1<<capabilitySetUID
	return p.capabilities&required == required
}

// runAsServiceUser restarts a one-off command that root runs in a container
// as the user of the Dagu service there. "docker exec" and "kubectl exec"
// skip the entrypoint, which drops root, so the command would otherwise
// create state in dataDir that the service cannot write to.
//
// The command keeps running as root when the service does too, when the
// service does not own dataDir, or when no service runs in the container.
func runAsServiceUser(cmd *cobra.Command, dataDir string) error {
	if os.Geteuid() != 0 || !keepsServiceUser(commandFamilyName(cmd)) {
		return nil
	}
	if uid := os.Getenv(envKeyContainerUID); uid == "" || uid == "0" {
		return nil
	}
	service, ok := findServiceUser("/proc", cmd.Root())
	if !ok || !ownedBy(dataDir, service.uid) {
		return nil
	}
	self, err := readProcessIdentity("/proc/self/status")
	if err != nil || !self.canSwitchUser() {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
			"Warning: running as root, but the Dagu service runs as UID %d and may not be able to write the files this command creates\n", service.uid)
		return nil
	}
	return restartAs(service)
}

// keepsServiceUser reports whether the command shares the state of a running
// service. The services themselves keep the user they were started as, and
// upgrade replaces the binary, which root owns.
func keepsServiceUser(commandName string) bool {
	return !isServiceCommand(commandName) && commandName != "upgrade"
}

func isServiceCommand(commandName string) bool {
	return servesNamespaces(commandName) || commandName == "worker"
}

// findServiceUser returns the user that the Dagu services under procDir run
// as. It finds none when they run as root or as different users.
func findServiceUser(procDir string, root *cobra.Command) (processIdentity, bool) {
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return processIdentity{}, false
	}
	var (
		service processIdentity
		found   bool
	)
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		dir := filepath.Join(procDir, entry.Name())
		cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline")) //nolint:gosec // dir is a process directory.
		if err != nil || !isServiceCmdline(cmdline, root) {
			continue
		}
		identity, err := readProcessIdentity(filepath.Join(dir, "status"))
		if err != nil {
			continue
		}
		if identity.uid == 0 || found && identity.uid != service.uid {
			return processIdentity{}, false
		}
		service, found = identity, true
	}
	return service, found
}

func isServiceCmdline(cmdline []byte, root *cobra.Command) bool {
	args := strings.Split(string(bytes.TrimRight(cmdline, "\x00")), "\x00")
	if filepath.Base(args[0]) != config.AppSlug {
		return false
	}
	found, _, err := root.Find(args[1:])
	return err == nil && isServiceCommand(commandFamilyName(found))
}

func readProcessIdentity(statusPath string) (processIdentity, error) {
	data, err := os.ReadFile(statusPath) //nolint:gosec // statusPath lies in a process directory.
	if err != nil {
		return processIdentity{}, err
	}
	identity := processIdentity{uid: -1, gid: -1}
	for line := range strings.Lines(string(data)) {
		key, value, _ := strings.Cut(line, ":")
		fields := strings.Fields(value)
		switch key {
		case "Uid", "Gid":
			// Real, effective, saved, and file system ID.
			if len(fields) != 4 {
				return processIdentity{}, fmt.Errorf("malformed %s in %s", key, statusPath)
			}
			id, err := strconv.Atoi(fields[1])
			if err != nil {
				return processIdentity{}, err
			}
			if key == "Uid" {
				identity.uid = id
			} else {
				identity.gid = id
			}
		case "Groups":
			for _, field := range fields {
				id, err := strconv.Atoi(field)
				if err != nil {
					return processIdentity{}, err
				}
				identity.groups = append(identity.groups, id)
			}
		case "CapEff":
			if identity.capabilities, err = strconv.ParseUint(strings.TrimSpace(value), 16, 64); err != nil {
				return processIdentity{}, err
			}
		}
	}
	if identity.uid < 0 || identity.gid < 0 {
		return processIdentity{}, fmt.Errorf("no user in %s", statusPath)
	}
	return identity, nil
}

func ownedBy(path string, uid int) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid
}

// restartAs replaces this process with the same command run as identity. It
// returns only on failure. The process may then be left without some of its
// privileges, so the command must not go on.
func restartAs(identity processIdentity) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the dagu binary: %w", err)
	}
	// Changing the user drops the privilege to change the groups.
	if err := syscall.Setgroups(identity.groups); err != nil {
		return fmt.Errorf("set the groups of the Dagu service: %w", err)
	}
	if err := syscall.Setgid(identity.gid); err != nil {
		return fmt.Errorf("switch to GID %d of the Dagu service: %w", identity.gid, err)
	}
	if err := syscall.Setuid(identity.uid); err != nil {
		return fmt.Errorf("switch to UID %d of the Dagu service: %w", identity.uid, err)
	}
	if err := syscall.Exec(executable, os.Args, userEnviron(startEnviron, identity.uid)); err != nil { //nolint:gosec // The process restarts itself.
		return fmt.Errorf("restart as UID %d of the Dagu service: %w", identity.uid, err)
	}
	return nil
}

// userEnviron returns env with the variables that name the user and the home
// directory set for uid, when uid has a passwd entry.
func userEnviron(env []string, uid int) []string {
	account, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return env
	}
	env = slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == "HOME" || key == "USER" || key == "LOGNAME"
	})
	return append(env, "HOME="+account.HomeDir, "USER="+account.Username, "LOGNAME="+account.Username)
}
