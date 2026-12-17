// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// ParseExitCodeFromError attempts to extract an exit code from an error string.
// It looks for patterns like "exit status N" and extracts the numeric value.
// Returns the exit code and a boolean indicating if an exit code was found.
func ParseExitCodeFromError(errStr string) (int, bool) {
	const prefix = "exit status "
	start := strings.LastIndex(errStr, prefix)
	if start < 0 {
		return 0, false
	}
	suffix := errStr[start+len(prefix):]
	end := 0
	for end < len(suffix) && suffix[end] >= '0' && suffix[end] <= '9' {
		end++
	}
	code, err := strconv.Atoi(suffix[:end])
	if err != nil {
		return 0, false
	}

	return code, true
}

// exitCodeFromError tries to extract an exit code from common error forms.
// It understands exec.ExitError, "exit status N" strings, and "signal:" markers.
func exitCodeFromError(execErr error) (int, bool) {
	if execErr == nil {
		return 0, false
	}

	// The failed attempt of an agent.run step carries the exit code of its
	// kind, also when its cause is the exit status of the CLI.
	if agentErr, ok := executor.AsAgentError(execErr); ok {
		return agentErr.ExitCode(), true
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](execErr); ok {
		return exitErr.ExitCode(), true
	}

	errStr := execErr.Error()
	if code, found := ParseExitCodeFromError(errStr); found {
		return code, true
	}

	if strings.Contains(errStr, "signal:") {
		return -1, true
	}

	return 0, false
}
