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

var stoppingRuns = migration.Progress{Phase: "stopping-runs", WaitingFor: []string{"etl:1"}}

// Elsewhere than on a terminal, a command that has waited a second for
// another process prints a line for each phase it sees, and a shorter wait
// prints nothing.
func TestMigrationWaitPrintsPhases(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	clock := time.Unix(0, 0)
	wait := &migrationWait{out: &out, now: func() time.Time { return clock }}

	wait.waiting(true)
	clock = clock.Add(migrationWaitDelay - time.Millisecond)
	wait.show(stoppingRuns)
	assert.Empty(t, out.String())

	clock = clock.Add(time.Millisecond)
	wait.show(stoppingRuns)
	wait.show(stoppingRuns)
	wait.show(migration.Progress{Phase: "moving", Moved: 1, Total: 4})
	wait.show(migration.Progress{Phase: "moving", Moved: 2, Total: 4})
	wait.waiting(false)

	assert.Equal(t, "Waiting for another process to update the data: stopping runs (etl:1)\n"+
		"Waiting for another process to update the data: moved 1 of 4 items\n", out.String())
}

// On a terminal, the line fits in the width, so that the erase at the end
// of the wait leaves nothing behind, and it has color only where color is
// on.
func TestMigrationWaitLineOnTerminal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		color bool
		width int
		line  string
	}{
		{name: "Narrow", width: 40, line: "⠋ Waiting for another process to updat…"},
		{name: "NoColor", width: 100, line: "⠋ Waiting for another process to update the data: stopping runs (etl:1) 1.0s"},
		{name: "Color", color: true, width: 100, line: "⠋ Waiting for another process to update the data: stopping runs (etl:1)\033[2m 1.0s\033[0m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			clock := time.Unix(0, 0)
			wait := &migrationWait{
				out:     &out,
				tty:     true,
				palette: palette{on: tc.color},
				width:   func() int { return tc.width },
				now:     func() time.Time { return clock },
			}

			wait.waiting(true)
			clock = clock.Add(migrationWaitDelay)
			wait.show(stoppingRuns)
			wait.waiting(false)

			assert.Equal(t, eraseLine+tc.line+eraseLine, out.String())
		})
	}
}
