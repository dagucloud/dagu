// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v3/internal/cmn/signalctx"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/output"
	"github.com/dagucloud/dagu/v3/internal/persis/file/migration"
	"github.com/mattn/go-runewidth"
	"golang.org/x/term"
)

const (
	// migrationWaitDelay is how long a command waits for another process
	// that migrates before it says so.
	migrationWaitDelay = time.Second
	// migrationWaitFrame is how often the line on a terminal is drawn.
	migrationWaitFrame = 100 * time.Millisecond
	// eraseLine moves to the start of the line and clears it.
	eraseLine = "\r\033[K"
)

// runTellingWait runs migrator. While it waits for another process that
// migrates, after migrationWaitDelay, it tells out what that process does.
// A nil out tells nothing.
func runTellingWait(ctx context.Context, migrator *migration.Migrator, out io.Writer) error {
	if out == nil {
		return migrator.Run(ctx)
	}
	wait := newMigrationWait(out)
	migrator.OnWait(wait.waiting)
	done := make(chan error, 1)
	go func() { done <- migrator.Run(ctx) }()

	frames := time.NewTicker(migrationWaitFrame)
	defer frames.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-frames.C:
			wait.show(migrator.Progress())
		}
	}
}

// runUntilSignal runs run, whose context ends once the process receives
// SIGINT or SIGTERM. After run has returned, that signal ends the process. A
// migration that ends this way frees its lock, while one that is killed
// keeps the next start waiting until the lock is stale. A second SIGINT ends
// the process at once.
func runUntilSignal(ctx context.Context, run func(context.Context) error) error {
	if signalctx.OSSignalsDisabled(ctx) {
		return run(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()

	select {
	case err := <-done:
		signal.Stop(signals)
		select {
		case sig := <-signals:
			raise(sig)
		default:
		}
		return err
	case sig := <-signals:
		// A process manager may send SIGTERM more than once.
		repeated := make(chan os.Signal, 1)
		signal.Notify(repeated, syscall.SIGTERM)
		signal.Stop(signals)
		cancel()
		<-done
		signal.Stop(repeated)
		raise(sig)
		return ctx.Err()
	}
}

// raise ends the process by sig, which no channel receives any longer, so
// that a shell sees the command interrupted as if sig had not been caught.
// Where a process cannot signal itself, as on Windows, it exits with 1.
func raise(sig os.Signal) {
	buildenv.Release()
	if self, err := os.FindProcess(os.Getpid()); err == nil && self.Signal(sig) == nil {
		// The signal ends the process meanwhile.
		time.Sleep(time.Second)
	}
	os.Exit(1)
}

// migrationWait tells what a command waits for while another process
// migrates. On a terminal it keeps one line up to date and erases it when
// the wait ends; elsewhere it prints a line whenever the phase changes.
type migrationWait struct {
	out     io.Writer
	tty     bool
	palette palette
	// label goes before the progress.
	label string
	// width returns the columns of the terminal.
	width func() int
	now   func() time.Time

	mu sync.Mutex
	// since is when the wait began, zero while none goes on.
	since time.Time
	// phase is that of the last line printed elsewhere than on a terminal.
	phase migration.Phase
	// drawn reports a line on the terminal that has not been erased.
	drawn bool
	frame int
}

// newMigrationWait tells out, which is a terminal when it is one and its
// TERM can erase a line.
func newMigrationWait(out io.Writer) *migrationWait {
	file, ok := out.(*os.File)
	return &migrationWait{
		out:     out,
		tty:     ok && os.Getenv("TERM") != "dumb" && output.SupportsANSI(file),
		palette: paletteFor(out),
		label:   "Updating data",
		width: func() int {
			if cols, _, err := term.GetSize(int(file.Fd())); err == nil && cols > 0 {
				return cols
			}
			return 80
		},
		now: time.Now,
	}
}

// waiting records that the wait for another process begins or ends. An
// end erases the line on the terminal.
func (w *migrationWait) waiting(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if on {
		w.since = w.now()
		return
	}
	w.since, w.phase = time.Time{}, ""
	if w.drawn {
		_, _ = io.WriteString(w.out, eraseLine)
		w.drawn = false
	}
}

// show tells progress, once the wait has gone on for migrationWaitDelay.
func (w *migrationWait) show(progress migration.Progress) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.since.IsZero() || w.now().Sub(w.since) < migrationWaitDelay {
		return
	}
	text := w.label + ": " + progress.Activity()
	if !w.tty {
		if progress.Phase != w.phase {
			_, _ = fmt.Fprintln(w.out, text)
			w.phase = progress.Phase
		}
		return
	}
	line := stringutil.SpinnerFrames[w.frame%len(stringutil.SpinnerFrames)] + " " + text
	w.frame++
	elapsed := " " + stringutil.FormatDuration(w.now().Sub(w.since))
	// A line as wide as the terminal wraps, and an erase would leave its
	// first part behind. The elapsed time goes first, then the end.
	room := max(w.width()-1, 1)
	if runewidth.StringWidth(line+elapsed) > room {
		line, elapsed = runewidth.Truncate(line, room, "…"), ""
	}
	_, _ = io.WriteString(w.out, eraseLine+line+w.palette.paint(styleDim, elapsed))
	w.drawn = true
}
