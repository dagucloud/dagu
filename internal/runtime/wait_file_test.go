// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"io/fs"
	goruntime "runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Only a missing path keeps the wait going as "does not exist", and only a
// denied look fails the step. Any other error, such as of a network drive
// that is gone, is a failed check with the text of the system.
func TestFileCheckErrors(t *testing.T) {
	t.Parallel()

	type testCase struct {
		name   string
		err    error
		reason string
		fails  bool
	}
	tests := []testCase{
		{name: "Exists"},
		{name: "Missing", err: fs.ErrNotExist, reason: "does not exist"},
		{name: "ParentIsFile", err: syscall.ENOTDIR, reason: "does not exist"},
		{name: "NoAccess", err: syscall.EACCES, fails: true},
		{name: "StaleHandle", err: syscall.ESTALE, reason: syscall.ESTALE.Error()},
	}
	if goruntime.GOOS == "windows" {
		// ERROR_NOT_READY, as of a drive without its disk, and
		// ERROR_BAD_NETPATH, as of a server that cannot be reached.
		notReady, badNetPath := syscall.Errno(21), syscall.Errno(53)
		tests = append(tests,
			testCase{name: "DriveNotReady", err: notReady, reason: notReady.Error()},
			testCase{name: "NetworkPathUnreachable", err: badNetPath, reason: badNetPath.Error()},
		)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := "/Volumes/nas/" + tt.name
			condition := fileCondition{shown: path, path: path, look: func(path string) error {
				if tt.err == nil {
					return nil
				}
				return &fs.PathError{Op: "stat", Path: path, Err: tt.err}
			}}

			reason, err := condition.check(context.Background())

			if tt.fails {
				require.ErrorContains(t, err, "Dagu is not allowed to look at "+path+": ")
				require.NotContains(t, err.Error(), "stat "+path, "the error names the path once")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.reason, reason)
		})
	}
}

// A look that hangs blocks for good, so a later wait for the same path, such
// as that of the next run, starts no other look.
func TestFileChecksShareHungLook(t *testing.T) {
	t.Parallel()

	const path = "/Volumes/nas/hung"
	answer := make(chan error)
	var started atomic.Int32
	look := func(string) error {
		started.Add(1)
		return <-answer
	}
	for range 2 {
		condition := fileCondition{shown: path, path: path, look: look}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		reason, err := condition.check(ctx)
		cancel()
		require.NoError(t, err)
		require.NotEmpty(t, reason)
	}
	require.Equal(t, int32(1), started.Load())

	close(answer)
	reason, err := fileCondition{shown: path, path: path, look: look}.check(context.Background())
	require.NoError(t, err)
	require.Empty(t, reason, "the system answers again")
}
