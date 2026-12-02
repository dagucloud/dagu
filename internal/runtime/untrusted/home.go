// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package untrusted

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Spec 103, "Protections for later trusted steps". A trusted process reads
// files of its HOME: the git config and its hooks, the start files of Python
// (.pth), of jq or of a shell. When the restricted user can write or replace
// the HOME of the worker or an XDG folder, for example HOME=/tmp, a trusted
// step of an isolated run gets a new private HOME. The restricted user cannot
// reach it.

// homeFolders are the XDG variables that name a folder that a trusted process
// reads, with the folder below HOME that it reads when the variable is not set.
var homeFolders = []struct{ name, dir string }{
	{"XDG_CONFIG_HOME", ".config"},
	{"XDG_DATA_HOME", filepath.Join(".local", "share")},
	{"XDG_STATE_HOME", filepath.Join(".local", "state")},
	{"XDG_CACHE_HOME", ".cache"},
}

// PrivateHome is a new private HOME of a trusted process.
type PrivateHome struct {
	// Env holds HOME, an absolute path without links, and the XDG variables
	// that name folders below it.
	Env map[string]string
	// Reason names the folder that made the HOME of the worker unsafe, and
	// why.
	Reason string
	// Remove removes the private HOME.
	Remove func() error
}

// PrivateHomeLine is the line of the step log of a trusted step that gets the
// private HOME p. The files of the HOME of the worker, such as the CLI's own
// sign-in of Spec 093, do not reach the step, so the line says what to change.
func PrivateHomeLine(p *PrivateHome) string {
	return fmt.Sprintf("untrusted: this trusted step runs with the private HOME %s, without the files of the HOME of the worker, such as the CLI's own sign-in: %s. "+
		"To keep the HOME of the worker, put it and its XDG_ folders outside the work directory of the run, where only the worker user can write.", p.Env["HOME"], p.Reason)
}

// TrustedHome returns a new private HOME for a trusted process when the
// restricted user uid or its group gid can write or replace the folder home,
// or a folder of the XDG variables: the one that lookup gives, and its default
// below home when the value is not set or is relative. A folder in workDir,
// the work directory of the run, counts as one it can write. A relative path
// counts from workingDir, the working directory of the process. It returns nil
// when the folders are safe.
func TrustedHome(uid, gid uint32, workDir, workingDir, home string, lookup func(string) (string, bool)) (*PrivateHome, error) {
	// Not filepath.Join: a cleaned path drops a ".." after a link.
	inWorkingDir := func(path string) string {
		if path == "" || workingDir == "" || filepath.IsAbs(path) {
			return path
		}
		return workingDir + string(filepath.Separator) + path
	}
	// reason names the first unsafe folder; the checks stop there.
	var reason string
	check := func(dir string) {
		switch {
		case reason != "":
		case writableBy(dir, uid, gid):
			reason = fmt.Sprintf("the restricted user can write or replace %s, or a folder or a link on the way to it", dir)
		case inWorkDir(dir, workDir):
			reason = fmt.Sprintf("%s is in the work directory of the run", dir)
		}
	}
	home = inWorkingDir(home)
	if home == "" {
		reason = "HOME is not set"
	}
	check(home)
	for _, folder := range homeFolders {
		dir, ok := lookup(folder.name)
		if ok && dir != "" {
			check(inWorkingDir(dir))
		}
		// A program that follows the XDG Base Directory Specification ignores
		// a relative value and reads the default below HOME.
		if !filepath.IsAbs(dir) {
			check(home + string(filepath.Separator) + folder.dir)
		}
	}
	if reason == "" {
		return nil, nil
	}
	// A folder of the user of the worker with the mode 0700 and a random name.
	created, err := os.MkdirTemp("", "dagu-home-")
	if err != nil {
		return nil, err
	}
	// A temp folder that the restricted user can write lets it replace the
	// private HOME.
	if writableBy(created, uid, gid) {
		_ = os.RemoveAll(created)
		return nil, fmt.Errorf("the restricted user can replace the private HOME %s: its temp folder is not safe", created)
	}
	// The paths below HOME name the folder that Dagu made only when HOME has
	// no link, no ".." and no relative part, as TMPDIR can have.
	dir, err := filepath.EvalSymlinks(created)
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		_ = os.RemoveAll(created)
		return nil, err
	}
	entries := map[string]string{"HOME": dir}
	for _, folder := range homeFolders {
		entries[folder.name] = filepath.Join(dir, folder.dir)
	}
	return &PrivateHome{Env: entries, Reason: reason, Remove: func() error { return os.RemoveAll(dir) }}, nil
}

type childRunKeyType struct{}

// InChildRun reports whether ctx is the context of a child run that an
// untrusted step started, such as a DAG tool. Its steps are trusted processes
// while the restricted user runs.
func InChildRun(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	on, _ := ctx.Value(childRunKeyType{}).(bool)
	return on
}
