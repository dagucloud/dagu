// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package launcher

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// A command launched outside jobs never runs inside a job object of this
// process: it starts outside a job that lets it break away, and does not
// start inside one that forbids it, as the job of a hosted runner does. The
// test turns this on for the whole process, so it does not run in parallel
// with other launches.
func TestLaunchOutsideJobs(t *testing.T) {
	breakawayFromJob.Store(true)
	t.Cleanup(func() { breakawayFromJob.Store(false) })

	started, err := StartProcess(t.Context(), CmdSpec{Executable: "ping", Args: []string{"-n", "60", "127.0.0.1"}})
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		inJob, err := isInJob(windows.CurrentProcess())
		require.NoError(t, err)
		require.True(t, inJob, "the launch failed outside any job")
		return
	}
	require.NoError(t, err)
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(started.PID)) //nolint:gosec // process IDs fit in uint32
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = windows.TerminateProcess(process, 1)
		_ = windows.CloseHandle(process)
		<-started.Done
	})

	inJob, err := isInJob(process)
	require.NoError(t, err)
	assert.False(t, inJob, "the command runs inside a job")
}
