// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package untrusted

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// startHelperArg is the argument that makes a Dagu binary the start helper of
// a process of an isolated step. Dagu starts the helper as root, so no process
// of the restricted user can stop the child before its execve, where Go waits
// with the whole runtime of the worker blocked. The helper changes to the user
// itself, after its execve, then enters the working directory and runs the
// command. The arguments that follow are the user ID, the group ID, the
// working directory, the path of the command and its argv.
const startHelperArg = "__dagu-untrusted-start__"

// startHelperEnvFD is the descriptor from which the helper reads the variables
// of the command, each one ended by a NUL byte. The variables do not go
// through the environment of the helper, which runs as root, or through its
// arguments, which any user can read.
const startHelperEnvFD = 3

// selfExe is the binary that the worker runs, also once its file is replaced
// or removed. The child of the worker resolves it, so no path is looked up.
const selfExe = "/proc/self/exe"

func init() {
	if len(os.Args) >= 7 && os.Args[1] == startHelperArg {
		os.Exit(runStartHelper(os.Args[2:]))
	}
}

// runStartHelper changes to the user and the group of its arguments, with no
// supplementary group, and replaces itself with the command. It returns only
// when that fails, with the exit code of a shell: 127 for a command that does
// not exist, else 126.
func runStartHelper(args []string) int {
	uid, gid, err := parseHelperIDs(args[0], args[1])
	dir, path, argv := args[2], args[3], args[4:]
	if err != nil {
		return helperFailed("read the user", err)
	}
	env, err := readHelperEnv()
	if err != nil {
		return helperFailed("read the variables", err)
	}
	if err := closeOnExec(); err != nil {
		return helperFailed("close the descriptors", err)
	}
	if err := changeToUser(uid, gid); err != nil {
		return helperFailed("change to the restricted user", err)
	}
	if err := syscall.Chdir(dir); err != nil {
		return helperFailed("enter "+dir, err)
	}
	err = syscall.Exec(path, argv, env) //nolint:gosec // Running the command of the step is the purpose of the helper.
	code := helperFailed("run "+path, err)
	if errors.Is(err, syscall.ENOENT) {
		code = 127
	}
	return code
}

// helperIDArgs returns the arguments that pass a user ID and a group ID to a
// helper, which reads them with parseHelperIDs.
func helperIDArgs(uid, gid uint32) []string {
	return []string{strconv.FormatUint(uint64(uid), 10), strconv.FormatUint(uint64(gid), 10)}
}

// parseHelperIDs reads the user ID and the group ID of a helper: each from 1
// to 4294967295, as helperIDArgs writes them.
func parseHelperIDs(uidArg, gidArg string) (uid, gid uint32, err error) {
	u, uidErr := strconv.ParseUint(uidArg, 10, 32)
	g, gidErr := strconv.ParseUint(gidArg, 10, 32)
	if uidErr != nil || gidErr != nil || u == 0 || g == 0 {
		return 0, 0, errors.New("invalid user or group ID")
	}
	return uint32(u), uint32(g), nil
}

// changeToUser changes the caller to the user and group, with no supplementary
// group or capability. The caller stays on its OS thread until the helper
// exits or replaces itself.
func changeToUser(uid, gid uint32) error {
	// Capabilities are per-thread; another runtime thread may retain them.
	runtime.LockOSThread()
	if err := syscall.Setgroups([]int{}); err != nil {
		return err
	}
	// The int of an ID keeps its 32 bits, also where int has 32.
	if err := syscall.Setgid(int(gid)); err != nil { //nolint:gosec // keeps the 32 bits
		return err
	}
	if err := syscall.Setuid(int(uid)); err != nil { //nolint:gosec // keeps the 32 bits
		return err
	}
	if err := checkChangedIDs(uid, gid); err != nil {
		return err
	}
	// Securebits can preserve capabilities across setuid, including CAP_KILL.
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if err := unix.Capset(&header, &caps[0]); err != nil {
		return fmt.Errorf("clear the capabilities: %w", err)
	}
	return nil
}

// checkChangedIDs checks, from a successful read of the identity of the
// process, that each of its user IDs is uid, each of its group IDs is gid,
// and it has no supplementary group.
func checkChangedIDs(uid, gid uint32) error {
	ids, err := config.CurrentProcessIDs()
	if err != nil {
		return err
	}
	if len(ids.Groups) != 0 || !allEqual(ids.UIDs, uid) || !allEqual(ids.GIDs, gid) {
		return errors.New("the IDs did not change")
	}
	return nil
}

// allEqual reports whether ids is not empty and each of its IDs is id.
func allEqual(ids []uint32, id uint32) bool {
	for _, each := range ids {
		if each != id {
			return false
		}
	}
	return len(ids) > 0
}

// readHelperEnv reads the variables of the command and closes their
// descriptor.
func readHelperEnv() ([]string, error) {
	file := os.NewFile(startHelperEnvFD, "variables")
	if file == nil {
		return nil, errors.New("no descriptor of the variables")
	}
	data, err := io.ReadAll(file)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	env := []string{}
	for entry := range strings.SplitSeq(string(data), "\x00") {
		if entry != "" {
			env = append(env, entry)
		}
	}
	return env, nil
}

func helperFailed(action string, err error) int {
	_, _ = fmt.Fprintf(os.Stderr, "dagu: untrusted step: %s: %v\n", action, err)
	return 126
}

// viaStartHelper makes cmd start the start helper as root with the user of the
// isolation, in the session of cmd. The returned file holds the variables of
// the command; the caller closes it once the start returns.
func (iso *isolation) viaStartHelper(cmd *exec.Cmd, dir string, env []string) (*os.File, error) {
	envFile, err := helperEnvFile(env)
	if err != nil {
		return nil, fmt.Errorf("pass the variables to the start helper: %w", err)
	}
	argv := cmd.Args
	if len(argv) == 0 {
		argv = []string{cmd.Path}
	}
	cmd.Args = append(append([]string{selfExe, startHelperArg}, helperIDArgs(iso.uid, iso.gid)...),
		append([]string{dir, cmd.Path}, argv...)...)
	cmd.Path = selfExe
	cmd.Dir = "/"
	cmd.Env = []string{}
	cmd.ExtraFiles = []*os.File{envFile}
	return envFile, nil
}

// helperEnvFile returns a file in memory with the variables, read from its
// start.
func helperEnvFile(env []string) (*os.File, error) {
	fd, err := unix.MemfdCreate("dagu-untrusted-env", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "dagu-untrusted-env")
	var data strings.Builder
	for _, entry := range env {
		data.WriteString(entry)
		data.WriteByte(0)
	}
	if _, err := io.WriteString(file, data.String()); err != nil {
		_ = file.Close()
		return nil, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}
