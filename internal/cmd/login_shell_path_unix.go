// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/loginshell"
)

// initPID is the process ID of launchd on macOS and of systemd on Linux.
const initPID = 1

// applyLoginShellPath gives the process, and the runs it launches, the PATH
// of the user's login shell, as Spec 109 describes.
func applyLoginShellPath(ctx context.Context, cfg *config.Config) {
	switch cfg.Core.LoginShellPath {
	case config.LoginShellPathNever:
		return
	case config.LoginShellPathAuto:
		if !startedByServiceManager(runtime.GOOS, os.Getppid(), os.Getenv, processName) {
			return
		}
	}

	current := os.Getenv("PATH")
	shell := os.Getenv("SHELL")
	var path string
	if shellPath, err := loginshell.PATH(ctx, shell); err == nil {
		path = mergePathLists(shellPath, current)
		logger.Info(ctx, "Steps use the PATH of the login shell",
			slog.String("shell", shell), slog.String("path", path))
	} else {
		path = mergePathLists(current, strings.Join(existingDirs(fallbackPathDirs()), string(os.PathListSeparator)))
		logger.Warn(ctx, "Could not read the PATH of the login shell; added common tool directories",
			tag.Error(err), slog.String("path", path))
	}

	_ = os.Setenv("PATH", path)
	cfg.Core.BaseEnv = config.NewBaseEnv(setEnvEntry(cfg.Core.BaseEnv.AsSlice(), "PATH", path))
}

// startedByServiceManager reports whether launchd or systemd started the
// process whose parent is ppid. name returns the command name of a process.
func startedByServiceManager(goos string, ppid int, getenv func(string) string, name func(int) string) bool {
	switch goos {
	case "darwin":
		return ppid == initPID
	case "linux":
		// systemd sets INVOCATION_ID for the processes of each unit it starts,
		// but descendants such as shells in a terminal inherit it, so the
		// parent must also be systemd: PID 1 or a user manager.
		return getenv("INVOCATION_ID") != "" && (ppid == initPID || name(ppid) == "systemd")
	default:
		return false
	}
}

// mergePathLists returns the entries of first, then the entries of second
// that first lacks, as one PATH without empty entries.
func mergePathLists(first, second string) string {
	seen := make(map[string]bool)
	var entries []string
	for _, list := range []string{first, second} {
		for entry := range strings.SplitSeq(list, string(os.PathListSeparator)) {
			if entry == "" || seen[entry] {
				continue
			}
			seen[entry] = true
			entries = append(entries, entry)
		}
	}
	return strings.Join(entries, string(os.PathListSeparator))
}

// fallbackPathDirs are the directories where package managers and language
// toolchains commonly install commands.
func fallbackPathDirs() []string {
	dirs := []string{
		"/opt/homebrew/bin",
		"/opt/homebrew/sbin",
		"/home/linuxbrew/.linuxbrew/bin",
		"/usr/local/bin",
		"/usr/local/sbin",
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, dir := range []string{".local/bin", "bin", ".cargo/bin", "go/bin"} {
			dirs = append(dirs, filepath.Join(home, dir))
		}
	}
	return dirs
}

// processName returns the command name of the process pid, or "" when it
// is unknown.
func processName(pid int) string {
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(comm))
}

// existingDirs returns the entries of dirs that are directories.
func existingDirs(dirs []string) []string {
	var existing []string
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			existing = append(existing, dir)
		}
	}
	return existing
}
