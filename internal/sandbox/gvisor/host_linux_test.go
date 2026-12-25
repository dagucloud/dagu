// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package gvisor

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// TestCheckRejectedRunsc checks that Check does not run a runsc of another
// release, which it names, also on a host whose settings let it probe.
func TestCheckRejectedRunsc(t *testing.T) {
	dir := t.TempDir()
	pinPrograms(t, dir, map[string]string{
		runscFile:                            "runsc",
		"gvisor-bin/gvisor_sentry":           "sentry",
		"gvisor-bin/gvisor-sentry-prewarmer": "prewarmer",
		initFile:                             "init",
	})
	ran := filepath.Join(t.TempDir(), "ran")
	writeProgram(t, dir, runscFile, "#!/bin/sh\ntouch "+ran+"\n")

	var hostErr *sandbox.HostError
	p := Programs{Dir: dir}
	require.ErrorAs(t, Check(p, p.Verify(), "/usr/local/bin/dagu", "Restart Dagu.", t.TempDir()), &hostErr)
	assert.Contains(t, hostErr.Missing[0].What, runscFile+" has the digest")
	assert.Equal(t, "Restart Dagu.", hostErr.Missing[0].Fix)
	assert.NoFileExists(t, ran, "Check ran the rejected runsc")
}

// TestCheckNoexec checks that Check names a folder from which owners run
// the programs on a file system mounted noexec, as dagu sandbox check
// reports it, also when the programs fail.
func TestCheckNoexec(t *testing.T) {
	dir := t.TempDir()
	pinPrograms(t, dir, map[string]string{runscFile: "runsc"})
	writeProgram(t, dir, runscFile, "runsc of another release")

	var hostErr *sandbox.HostError
	p := Programs{Dir: dir}
	require.ErrorAs(t, Check(p, p.Verify(), "/usr/local/bin/dagu", "Restart Dagu.", "/proc/sandboxes/programs"), &hostErr)
	assert.Contains(t, hostErr.Missing, sandbox.Need{
		What: "Sandboxes run their programs from /proc/sandboxes/programs, on a file system mounted noexec.",
		Fix:  "Mount that file system without noexec, or set paths.data_dir to a folder on one that allows programs to run.",
	})
}

// TestExecNeed checks that a folder from which programs run must not be on
// a file system mounted noexec, also before it exists. systemd and
// container runtimes mount /proc noexec.
func TestExecNeed(t *testing.T) {
	need, err := execNeed(filepath.Join(t.TempDir(), "sandboxes", "programs"))
	require.NoError(t, err)
	assert.Empty(t, need)

	need, err = execNeed("/proc/sandboxes/programs")
	require.NoError(t, err)
	require.Len(t, need, 1)
	assert.Equal(t, "Sandboxes run their programs from /proc/sandboxes/programs, on a file system mounted noexec.", need[0].What)
}
