// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"fmt"
	"slices"
	"strings"
)

// maxNamed is how many names a message lists before it counts the rest.
const maxNamed = 3

// activeError refuses to migrate, for a process that neither cancels runs
// nor waits for v2, while something of v2 is active. Its message names what
// is active, and what to do about each kind.
type activeError struct {
	dataDir string
	// v2 names each live v2 scheduler and coordinator, runs each run that a
	// server would cancel, and legacy each run in a v2 namespace, which no
	// process can cancel. A server waits for v2 and legacy.
	v2, runs, legacy []string
}

func (e *activeError) Error() string {
	var msg strings.Builder
	fmt.Fprintf(&msg, "The data in %s still belongs to Dagu v2, which is active: %s.",
		e.dataDir, shortList(slices.Concat(e.v2, e.runs, e.legacy)))
	if len(e.v2) > 0 {
		msg.WriteString("\nStop every v2 scheduler and coordinator: the Dagu server only waits for them.")
	}
	if n := len(e.runs); n == 1 {
		msg.WriteString("\nWait until the run finishes, or start the Dagu server, which cancels active runs and updates the data.")
	} else if n > 1 {
		msg.WriteString("\nWait until the runs finish, or start the Dagu server, which cancels active runs and updates the data.")
	}
	if n := len(e.legacy); n == 1 {
		msg.WriteString("\nWait until the run in a v2 namespace finishes: the Dagu server only waits for it.")
	} else if n > 1 {
		msg.WriteString("\nWait until the runs in v2 namespaces finish: the Dagu server only waits for them.")
	}
	return msg.String()
}

// Activity says what the migration does in its phase, with what it waits
// for, as a clause such as "stopping runs (etl:0193f1c2)".
func (p Progress) Activity() string {
	switch p.Phase {
	case phaseWaitingForV2:
		return "waiting for v2 to stop (" + shortList(p.WaitingFor) + ")"
	case phaseStoppingRuns:
		return "stopping runs (" + shortList(p.WaitingFor) + ")"
	case phaseWaitingForRuns:
		return "waiting for runs to finish (" + shortList(p.WaitingFor) + ")"
	case phaseMoving:
		return fmt.Sprintf("moved %d of %d items", p.Moved, p.Total)
	case phaseWaitingForSpace:
		if p.Space != nil {
			return "waiting for free space in " + p.Space.Path
		}
		return "waiting for free space"
	default:
		return strings.ReplaceAll(string(p.Phase), "-", " ")
	}
}

// shortList joins names, counting those past maxNamed.
func shortList(names []string) string {
	if len(names) <= maxNamed {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s, and %d more", strings.Join(names[:maxNamed], ", "), len(names)-maxNamed)
}
