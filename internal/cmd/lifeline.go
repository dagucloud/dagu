// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/spf13/cobra"
)

const (
	// lifelineStdin is the only value of --lifeline.
	lifelineStdin = "stdin"
	// admissionClosedMessage is what a request that would admit a run gets
	// once the desktop service stops.
	admissionClosedMessage = "Dagu is stopping and admits no new runs"
)

// lifelineFlag makes start-all the desktop service, which Dagu Desktop
// starts and which stops when its standard input closes (Spec 110).
var lifelineFlag = commandLineFlag{
	name:   "lifeline",
	usage:  "Run as the Dagu Desktop service, which stops when standard input closes (only value: stdin)",
	hidden: true,
}

var (
	// errLifelineClosed is why the desktop service stops when its standard
	// input reaches end of file or a read of it fails.
	errLifelineClosed = errors.New("standard input closed")
	// errStoppedStarting ends a desktop service that its lifeline or a
	// signal stopped before it started.
	errStoppedStarting = errors.New("stopped before it started")
)

// shutdownSignals are the signals that stop start-all.
var shutdownSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// runsDesktopService reports whether cmd runs the desktop service: start-all
// with --lifeline=stdin. Another value of --lifeline is an error, and so are
// the flags of a launch without the lifeline or of the wrong form.
func runsDesktopService(cmd *cobra.Command) (bool, error) {
	service := false
	if flag := cmd.Flags().Lookup(lifelineFlag.name); flag != nil && flag.Changed {
		if value := flag.Value.String(); value != lifelineStdin {
			return false, fmt.Errorf("--%s takes only %s, not %q", lifelineFlag.name, lifelineStdin, value)
		}
		service = true
	}
	return service, checkLaunchFlags(cmd, service)
}

// watchLifeline returns a channel that closes once r reaches end of file or
// a read of it fails. What r carries has no meaning.
func watchLifeline(r io.Reader) <-chan struct{} {
	closed := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, r)
		close(closed)
	}()
	return closed
}

// watchStop returns the context that ends the desktop service, and the
// function that stops watching. The context ends when lifeline closes, with
// the cause errLifelineClosed, or when a stopping signal arrives, with that
// signal. The service watches from before it waits for anything, until it
// exits, so that no stop is lost between its startup and its services.
func watchStop(ctx context.Context, lifeline <-chan struct{}) (context.Context, context.CancelFunc) {
	closed, cancel := context.WithCancelCause(ctx)
	go func() {
		select {
		case <-lifeline:
			cancel(errLifelineClosed)
		case <-closed.Done():
		}
	}()
	stopping, stopSignals := notifyShutdownContext(closed, shutdownSignals...)
	return stopping, func() {
		stopSignals()
		cancel(nil)
	}
}

// startError returns errStoppedStarting for err when the lifeline or a
// signal ended stopping, so that the desktop service exits cleanly, and err
// otherwise.
func startError(stopping context.Context, err error) error {
	if stopRequested(stopping) {
		return errStoppedStarting
	}
	return err
}

// stopRequested reports whether ctx ended because the lifeline closed or a
// stopping signal arrived.
func stopRequested(ctx context.Context) bool {
	var received os.Signal
	cause := context.Cause(ctx)
	return errors.Is(cause, errLifelineClosed) || errors.As(cause, &received)
}

// closeAdmissionFirst returns a context with the values of ctx that ends
// with the cause of stopping once stopping ends. gate closes just before,
// so every service refuses admission before it begins to stop.
func closeAdmissionFirst(ctx, stopping context.Context, gate *intake.Gate) context.Context {
	stopped, stop := context.WithCancelCause(context.WithoutCancel(ctx))
	go func() {
		<-stopping.Done()
		gate.Close(admissionClosedMessage)
		stop(context.Cause(stopping))
	}()
	return stopped
}
