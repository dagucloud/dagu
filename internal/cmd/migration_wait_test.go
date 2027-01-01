// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/persis/file/migration"
	"github.com/stretchr/testify/assert"
)

// Elsewhere than on a terminal, a command that has waited a second for
// another process prints a line for each phase it sees, with what the
// phase waits for or how far it got, and a shorter wait prints nothing.
func TestMigrationWaitPrintsPhases(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	clock := time.Unix(0, 0)
	wait := &migrationWait{out: &out, label: "Updating data", now: func() time.Time { return clock }}
	stoppingRuns := migration.Progress{Phase: "stopping-runs", WaitingFor: []string{"etl:1", "etl:2", "etl:3", "etl:4"}}

	wait.waiting(true)
	clock = clock.Add(migrationWaitDelay - time.Millisecond)
	wait.show(stoppingRuns)
	assert.Empty(t, out.String())

	clock = clock.Add(time.Millisecond)
	wait.show(stoppingRuns)
	wait.show(stoppingRuns)
	wait.show(migration.Progress{Phase: "some-phase"})
	wait.show(migration.Progress{Phase: "moving", Moved: 1, Total: 4})
	wait.show(migration.Progress{Phase: "moving", Moved: 2, Total: 4})
	wait.show(migration.Progress{Phase: "waiting-for-space", Space: &migration.SpaceShortage{Path: "/mnt/nas"}})
	wait.waiting(false)

	assert.Equal(t, "Updating data: stopping runs (etl:1, etl:2, etl:3, and 1 more)\n"+
		"Updating data: some phase\n"+
		"Updating data: moving (1 of 4 items)\n"+
		"Updating data: waiting for space (/mnt/nas)\n", out.String())
}

// On a terminal, the line fits in the width, so that the erase at the end
// of the wait leaves nothing behind: the elapsed time goes first, then the
// end of the line. It has color only where color is on.
func TestMigrationWaitLineOnTerminal(t *testing.T) {
	t.Parallel()
	waitingForV2 := migration.Progress{Phase: "waiting-for-v2", WaitingFor: []string{"scheduler v2-scheduler on old-host"}}
	for _, tc := range []struct {
		name  string
		color bool
		width int
		line  string
	}{
		{name: "Wide", width: 80, line: "⠋ Updating data: waiting for v2 (scheduler v2-scheduler on old-host) 1.0s"},
		{name: "NoRoomForTime", width: 70, line: "⠋ Updating data: waiting for v2 (scheduler v2-scheduler on old-host)"},
		{name: "Narrow", width: 40, line: "⠋ Updating data: waiting for v2 (sched…"},
		{name: "Color", color: true, width: 80, line: "⠋ Updating data: waiting for v2 (scheduler v2-scheduler on old-host)\033[2m 1.0s\033[0m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			clock := time.Unix(0, 0)
			wait := &migrationWait{
				out:     &out,
				tty:     true,
				palette: palette{on: tc.color},
				label:   "Updating data",
				width:   func() int { return tc.width },
				now:     func() time.Time { return clock },
			}

			wait.waiting(true)
			clock = clock.Add(migrationWaitDelay)
			wait.show(waitingForV2)
			wait.waiting(false)

			assert.Equal(t, eraseLine+tc.line+eraseLine, out.String())
		})
	}
}
