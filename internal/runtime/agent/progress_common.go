// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"fmt"
	"io"
	"os"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/output"
)

// progressWriter is the output half shared by the progress displays: where
// lines are written, whether the destination displays ANSI escape sequences, and
// the run header format. Writes are best-effort: a display that cannot be
// written must not affect the run.
type progressWriter struct {
	out io.Writer
	tty bool
}

// newProgressWriter writes to stderr, with colors and redraws enabled when
// stderr displays ANSI escape sequences.
func newProgressWriter() progressWriter {
	return progressWriter{
		out: os.Stderr,
		tty: output.SupportsANSI(os.Stderr),
	}
}

// statusIcon maps a run's final status to the mark shown on the closing line.
// Success is explicit rather than the default, so a status outside the known
// terminal set is never dressed up as one.
func statusIcon(status ir.Status) string {
	switch status {
	case ir.Succeeded, ir.PartiallySucceeded:
		return "✓"
	case ir.Failed, ir.Aborted:
		return "✗"
	case ir.Waiting:
		return "⏸"
	case ir.NotStarted, ir.Running, ir.Queued, ir.Rejected:
		return "●"
	default:
		return "●"
	}
}

// gray returns text in gray color when writing to a terminal.
func (w *progressWriter) gray(s string) string {
	if !w.tty {
		return s
	}
	return "\033[38;5;245m" + s + "\033[0m"
}

// printHeader prints the run header line naming the DAG, run ID, and params.
func (w *progressWriter) printHeader(dag *ir.DAG, dagRunID, params string) {
	dagName := "unknown"
	if dag != nil {
		dagName = dag.Name
	}
	runID := dagRunID
	if runID == "" {
		runID = "..."
	}
	if params != "" {
		_, _ = fmt.Fprintf(w.out, "▶ %s %s %s\n", dagName, w.gray("("+runID+")"), w.gray("["+params+"]"))
	} else {
		_, _ = fmt.Fprintf(w.out, "▶ %s %s\n", dagName, w.gray("("+runID+")"))
	}
}
