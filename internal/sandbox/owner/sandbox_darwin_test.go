// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner_test

import (
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
)

// The cases of the VM on a Mac alone.

// TestKillVM checks that a kill of the helper of the VM, or of the process
// that runs the VM, ends the sandbox and the command that ran in it, leaves
// no process of the VM, and that the next command starts the sandbox again
// with the files on its disk.
func TestKillVM(t *testing.T) {
	requireHost(t)
	for name, processesOf := range map[string]func(string) []int{
		"helper": helperProcesses,
		"vm":     vmProcesses,
	} {
		t.Run(name, func(t *testing.T) {
			dir := namedDir("kill-" + name)
			sb := open(t, named("kill-"+name))
			defer func() { _ = sb.Close() }()
			mustSh(t, sb, "echo written > /root/file && sync")
			done := startSh(t, sb, "echo started; exec sleep 1000")
			pids := processesOf(dir)
			require.Len(t, pids, 1)
			kill9(t, pids[0])
			assert.ErrorIs(t, <-done, guest.ErrEnded)
			eventually(t, 10*time.Second, func() bool { return len(sandboxProcesses(dir)) == 0 },
				"no process of the sandbox is left")
			assert.Equal(t, "written", mustSh(t, sb, "cat /root/file"))
		})
	}
}

// TestClock checks that the clock of the VM shows the time of the Mac when
// the VM starts, closer than the clock device of the VM, which counts whole
// seconds.
func TestClock(t *testing.T) {
	requireHost(t)
	req := named("clock")
	req.Sandbox.Image = busybox
	sb := open(t, req)
	defer func() { _ = sb.Close() }()
	before := time.Now()
	out := mustSh(t, sb, "adjtimex")
	after := time.Now()
	m := regexp.MustCompile(`time\.tv_sec:\s+(\d+)\s+time\.tv_usec:\s+(\d+)`).FindStringSubmatch(out)
	require.NotNil(t, m, out)
	sec, err := strconv.ParseInt(m[1], 10, 64)
	require.NoError(t, err)
	usec, err := strconv.ParseInt(m[2], 10, 64)
	require.NoError(t, err)
	now := time.Unix(sec, usec*1000)
	// Init leaves the clock as it is when it is off by less than 100ms.
	const tolerance = 200 * time.Millisecond
	assert.WithinRange(t, now, before.Add(-tolerance), after.Add(tolerance))
}
