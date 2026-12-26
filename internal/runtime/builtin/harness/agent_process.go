// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/runtime/stepprocess"
)

// systemVarPrefix is the prefix of the variables that the CLI of an agent
// step does not get.
const systemVarPrefix = "DAGU_"

// startAgentProcess starts cmd, the CLI of the agent step stepName, on the
// host with the variables of agentProcessEnv.
func startAgentProcess(ctx context.Context, cmd *exec.Cmd, stepName string, secrets []string, files []attemptFile) (*stepprocess.Host, error) {
	env, err := agentProcessEnv(stepName, cmd.Args, cmd.Env, secrets, files)
	if err != nil {
		return nil, err
	}
	cmd.Env = env
	return stepprocess.StartHost(ctx, cmd)
}

// agentProcessEnv returns env, the variables of the process of the CLI of
// the agent step stepName, with the variables of Dagu removed (Spec 103).
// It fails when one of args, the program of the process and its arguments,
// a variable of the result, or one of files that Dagu wrote for the CLI
// holds one of secrets; the error names the variable or the file, never the
// value.
func agentProcessEnv(stepName string, args, env, secrets []string, files []attemptFile) ([]string, error) {
	env = filterEnv(env)
	masker := masking.NewValueMasker(secrets)
	// An argument and a file are checked as the CLI reads them: an encoding,
	// such as a TOML string, can spell a secret that the text it encodes
	// does not.
	if slices.ContainsFunc(args, masker.Matches) {
		return nil, fmt.Errorf("agent step %q: an argument of the process holds the value of a secret of the run; the process does not start", stepName)
	}
	for _, file := range files {
		if masker.Matches(string(file.content)) {
			return nil, fmt.Errorf("agent step %q: the file %s that the process reads holds the value of a secret of the run; the process does not start", stepName, file.name)
		}
	}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if masker.Matches(value) {
			return nil, fmt.Errorf("agent step %q: the variable %s that the process needs holds the value of a secret of the run; the process does not start", stepName, key)
		}
	}
	return env, nil
}

// filterEnv returns the variables without those whose names start with DAGU_,
// except DAGU_OUTPUT_FILE. It never returns nil, so that a process never
// inherits the variables of Dagu.
func filterEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), systemVarPrefix) && key != runenv.EnvKeyDAGUOutputFile {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

// newTempDir makes a new empty folder in the temp folder of the system that
// only its owner can use, and returns it with the func that removes it.
func newTempDir(pattern string) (dir string, remove func() error, err error) {
	dir, err = os.MkdirTemp("", pattern)
	if err != nil {
		return "", nil, err
	}
	return dir, func() error { return removeOwnDir(dir) }, nil
}

// removeOwnDir removes dir, a folder of the process's own user, also when a
// process left a folder in it that its owner cannot write or read.
func removeOwnDir(dir string) error {
	if fileutil.RemoveAll(dir) == nil {
		return nil
	}
	// WalkDir passes each folder to the func before it reads the folder.
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = os.Chmod(path, 0o700) //nolint:gosec // a folder of the step's own user
		}
		return nil
	})
	return fileutil.RemoveAll(dir)
}
