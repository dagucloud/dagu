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

	const path = "/Volumes/nas/reports"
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
			stats := newStatCalls(func(path string) error {
				if tt.err == nil {
					return nil
				}
				return &fs.PathError{Op: "stat", Path: path, Err: tt.err}
			})
			stats.hold(path)
			condition := fileCondition{stats: stats, shown: path, path: path}
			defer condition.close()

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

// A look at a path that hangs blocks for good, so the checks of all
// conditions that hold the path share it until it answers, and its answer
// counts for the next check. The path is forgotten once no condition holds it
// and no look blocks on it.
func TestStatCallsShareHungLook(t *testing.T) {
	t.Parallel()

	const path = "/Volumes/nas/reports"
	answer := make(chan error)
	var looks atomic.Int32
	stats := newStatCalls(func(string) error {
		looks.Add(1)
		return <-answer
	})
	check := func(timeout time.Duration) error {
		ctx, cancel := context.WithTimeoutCause(context.Background(), timeout, errNoAnswer)
		defer cancel()
		return stats.stat(ctx, path)
	}
	held := func() int {
		stats.mu.Lock()
		defer stats.mu.Unlock()
		return len(stats.paths)
	}

	// Two steps wait for the same path.
	stats.hold(path)
	stats.hold(path)
	require.ErrorIs(t, check(50*time.Millisecond), errNoAnswer)
	require.ErrorIs(t, check(50*time.Millisecond), errNoAnswer)
	require.Equal(t, int32(1), looks.Load())

	answer <- nil
	require.NoError(t, check(5*time.Second))
	require.Equal(t, int32(1), looks.Load(), "the answer counts for the next check")

	// The next check looks again, and both steps end their wait meanwhile.
	require.ErrorIs(t, check(50*time.Millisecond), errNoAnswer)
	require.Equal(t, int32(2), looks.Load())
	stats.release(path)
	stats.release(path)
	require.Equal(t, 1, held(), "a look that blocks keeps its path")

	answer <- nil
	require.Eventually(t, func() bool { return held() == 0 }, 5*time.Second, 10*time.Millisecond)
}
