// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package launcher

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"unsafe"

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
	if releases, err := releasesChildren(); err == nil && releases {
		t.Skip("this Windows session places every process of the user in a job, so none runs outside one")
	}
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

// jobFlagsEnv carries the limit flags of the job that TestJobHelper joins.
const jobFlagsEnv = "DAGU_TEST_JOB_LIMIT_FLAGS"

// A process inside a job that lets the processes it starts leave without
// asking, as some Windows sessions place every process of the user, still
// launches outside jobs; one inside a job that keeps them does not.
func TestLaunchOutsideJobsInJob(t *testing.T) {
	tests := map[string]struct {
		flags uint32
		want  bool
	}{
		"silent breakaway": {windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK, true},
		"no breakaway":     {0, false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^TestJobHelper$", "-test.v") //nolint:gosec // the test binary runs itself
			cmd.Env = append(os.Environ(), jobFlagsEnv+"="+strconv.FormatUint(uint64(tc.flags), 10))
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			assert.Contains(t, string(out), fmt.Sprintf("launches outside jobs: %t", tc.want))
		})
	}
}

// TestJobHelper runs only in the process that TestLaunchOutsideJobsInJob
// starts: it joins a job with the limit flags in jobFlagsEnv and prints what
// LaunchOutsideJobs reports.
func TestJobHelper(t *testing.T) {
	value, ok := os.LookupEnv(jobFlagsEnv)
	if !ok {
		t.Skip("runs only as the helper of TestLaunchOutsideJobsInJob")
	}
	flags, err := strconv.ParseUint(value, 10, 32)
	require.NoError(t, err)
	job, err := windows.CreateJobObject(nil, nil)
	require.NoError(t, err)
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = uint32(flags) | windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))) //nolint:gosec // the call reads the structure at this address
	require.NoError(t, err)
	require.NoError(t, windows.AssignProcessToJobObject(job, windows.CurrentProcess()))

	isolated, err := LaunchOutsideJobs()
	require.NoError(t, err)
	fmt.Printf("launches outside jobs: %t\n", isolated)
}
