// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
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
// service cannot write to dataDir, or when no service runs in the container.
func runAsServiceUser(cmd *cobra.Command, dataDir string) error {
	if os.Geteuid() != 0 || !sharesServiceState(cmd) || !canReloadConfig(cmd) {
		return nil
	}
	if uid := os.Getenv(envKeyContainerUID); uid == "" || uid == "0" {
		return nil
	}
	// The restart replaces root's home directory, so state below it would no
	// longer be found.
	if home := rootHome(); home != "" && isBelow(dataDir, home) {
		return nil
	}
	service, ok := findServiceUser("/proc", cmd.Root())
	if !ok || !service.canCreateIn(dataDir) {
		return nil
	}
	self, err := readProcessIdentity("/proc/self/status")
	if err != nil || !self.canSwitchUser() {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
			"Warning: running as root, but the Dagu service runs as UID %d and may not be able to write the files this command creates\n", service.uid)
		return nil
	}
	if quiet, _ := cmd.Flags().GetBool("quiet"); !quiet {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
			"Running as UID %d, the user of the Dagu service (set %s=0 to stay root)\n", service.uid, envKeyContainerUID)
	}
	return restartAs(service)
}

// sharesServiceState reports whether cmd is a one-off command on the state of
// a running service. The services themselves keep the user they were started
// as, and upgrade replaces the binary, which root owns.
func sharesServiceState(cmd *cobra.Command) bool {
	name := commandFamilyName(cmd)
	return name != "upgrade" && (!isServiceCommand(name) || isWorkerCheck(cmd))
}

// canReloadConfig reports whether the restarted command can read the config
// file again, which it cannot when the file is a pipe.
func canReloadConfig(cmd *cobra.Command) bool {
	path, err := cmd.Flags().GetString("config")
	if err != nil || path == "" {
		return err == nil
	}
	info, err := os.Stat(path)
	return err != nil || info.Mode().IsRegular()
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
	found, rest, err := root.Find(args[1:])
	if err != nil || !isServiceCommand(commandFamilyName(found)) {
		return false
	}
	// dagu worker --check prints a report and exits.
	return !slices.ContainsFunc(rest, func(arg string) bool {
		return arg == "--check" || strings.HasPrefix(arg, "--check=")
	})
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

// canCreateIn reports whether the permission bits let the process create
// entries in dir or, when dir is missing, in its nearest existing parent. The
// data directory is missing while a service starts for the first time, and
// root owns it when it is a Kubernetes volume writable through fsGroup.
func (p processIdentity) canCreateIn(dir string) bool {
	info, err := os.Stat(dir)
	for errors.Is(err, fs.ErrNotExist) && dir != filepath.Dir(dir) {
		dir = filepath.Dir(dir)
		info, err = os.Stat(dir)
	}
	if err != nil {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	const writeAndSearch = 0o3
	mode := info.Mode().Perm()
	switch gid := int(stat.Gid); {
	case int(stat.Uid) == p.uid:
		mode >>= 6
	case gid == p.gid || slices.Contains(p.groups, gid):
		mode >>= 3
	}
	return mode&writeAndSearch == writeAndSearch
}

// rootHome returns HOME when it is the home directory of root, which the
// restart replaces, or "". A HOME that the caller chose is kept.
func rootHome() string {
	home := os.Getenv("HOME")
	if account, err := user.LookupId("0"); err != nil || home != account.HomeDir {
		return ""
	}
	return home
}

func isBelow(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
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

// userEnviron returns env with the variables that name the user set for uid,
// when uid has a passwd entry, and with its home directory in place of root's.
func userEnviron(env []string, uid int) []string {
	account, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return env
	}
	values := map[string]string{"USER": account.Username, "LOGNAME": account.Username}
	if rootHome() != "" {
		values["HOME"] = account.HomeDir
	}
	env = slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		_, replaced := values[key]
		return replaced
	})
	for key, value := range values {
		env = append(env, key+"="+value)
	}
	return env
}
