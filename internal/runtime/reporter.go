// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"io"
	"os"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

// StatusPusher reports DAG run status outside the current execution process.
type StatusPusher interface {
	Push(ctx context.Context, status ir.DAGRunStatus) error
}

// AcknowledgingStatusPusher is a StatusPusher whose receiver names the
// attempt whose status it saved.
type AcknowledgingStatusPusher interface {
	StatusPusher
	// PushAcknowledged pushes status as Push does and returns the attempt ID
	// of the status the receiver saved, or "" when the receiver does not
	// name one.
	PushAcknowledged(ctx context.Context, status ir.DAGRunStatus) (string, error)
}

// PushAcknowledged pushes status through pusher and returns the attempt ID
// that the receiver names as saved, or "" when pusher cannot name one.
func PushAcknowledged(ctx context.Context, pusher StatusPusher, status ir.DAGRunStatus) (string, error) {
	if acknowledging, ok := pusher.(AcknowledgingStatusPusher); ok {
		return acknowledging.PushAcknowledged(ctx, status)
	}
	return "", pusher.Push(ctx, status)
}

// RetryStatusPusher is a StatusPusher whose receiver can store each attempt of
// a sub DAG-run that runs more than once in the process of its caller.
type RetryStatusPusher interface {
	StatusPusher
	// ForRetry returns the pusher of the attempt that follows the attempt
	// attemptID, or false when the receiver stores no such attempt.
	ForRetry(attemptID string) (StatusPusher, bool)
}

// AttemptRejected marks a status push failure caused by a non-authoritative attempt.
type AttemptRejected interface {
	error
	AttemptRejectedReason() string
}

// SchedulerLogStreamer streams a completed scheduler log.
type SchedulerLogStreamer interface {
	runctx.LogWriterFactory
	NewSchedulerLogWriter(ctx context.Context, localFile *os.File) io.WriteCloser
	StreamSchedulerLog(ctx context.Context, logFilePath string) error
}

// ArtifactFinalizer persists artifacts before terminal status is reported.
type ArtifactFinalizer interface {
	Finalize(ctx context.Context, attemptID, dir string) error
}
