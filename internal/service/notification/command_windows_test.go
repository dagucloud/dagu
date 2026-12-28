// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package notification

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestNotificationCommandStopKillsChildProcess(t *testing.T) {
	shell, args, err := notificationShellCommand("ping -n 30 127.0.0.1 > $null")
	require.NoError(t, err)

	proc, err := startNotificationProcess(shell, args, os.Environ(), io.Discard)
	require.NoError(t, err)
	t.Cleanup(func() { _ = proc.Release() })

	child := waitNotificationChild(t, uint32(proc.PID()), "ping.exe")

	_, err = proc.Stop(cmdutil.StopRequest{
		Intent: cmdutil.ForceTermination(),
		Reason: cmdutil.StopReasonTimeout,
	})
	require.NoError(t, err)
	_ = proc.Wait()

	// A loaded runner can take seconds to tear down a killed process.
	event, err := windows.WaitForSingleObject(child, uint32((15 * time.Second).Milliseconds()))
	require.NoError(t, err)
	require.EqualValues(t, windows.WAIT_OBJECT_0, event, "the child process still runs")
}

// waitNotificationChild waits until the process root has a child that runs
// image, and returns a handle to it. The handle keeps observing that child even
// after Windows gives its ID to a later process.
func waitNotificationChild(t *testing.T, root uint32, image string) windows.Handle {
	t.Helper()

	rootStarted, ok := procutil.StartTime(int(root))
	require.True(t, ok, "failed to read the start time of the command process")

	// PowerShell can take a few seconds to start on a cold CI runner.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if child, ok := findNotificationChild(t, root, rootStarted, image); ok {
			t.Cleanup(func() { _ = windows.CloseHandle(child) })
			return child
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the command process did not start %s", image)
	return 0
}

// findNotificationChild opens the child of root that runs image. A process
// keeps its parent ID after that parent exits, and Windows may have given the
// ID to root since, so a process that started before root is not its child.
func findNotificationChild(t *testing.T, root uint32, rootStarted int64, image string) (windows.Handle, bool) {
	t.Helper()

	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	require.NoError(t, err)
	defer func() { _ = windows.CloseHandle(snapshot) }()

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ParentProcessID != root || !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), image) {
			continue
		}
		child, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if err != nil {
			continue
		}
		if started, ok := procutil.HandleStartTime(child); ok && started >= rootStarted {
			return child, true
		}
		_ = windows.CloseHandle(child)
	}
	require.ErrorIs(t, err, windows.ERROR_NO_MORE_FILES)
	return 0, false
}
