// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordreport

import (
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// LogBufferSize exposes the step log buffer threshold to black-box tests.
const LogBufferSize = logBufferSize

// MaxChunkSize exposes the stream chunk limit to black-box tests.
const MaxChunkSize = maxChunkSize

// MaxRetainedStepLogSize exposes the failed-stream retention limit to black-box tests.
const MaxRetainedStepLogSize = maxRetainedStepLogSize

// StepLogWriter exposes the concrete step writer type to black-box tests.
type StepLogWriter = stepLogWriter

// StatusPusherSnapshot captures status pusher construction state for tests.
type StatusPusherSnapshot struct {
	WorkerID string
	ClaimKey string
	Client   coordinator.Client
}

// SnapshotStatusPusher captures status pusher construction state.
func SnapshotStatusPusher(p *StatusPusher) StatusPusherSnapshot {
	return StatusPusherSnapshot{
		WorkerID: p.workerID,
		ClaimKey: p.claimKey,
		Client:   p.client,
	}
}

// LogStreamerSnapshot captures log streamer construction state for tests.
type LogStreamerSnapshot struct {
	WorkerID  string
	DAGRunID  string
	DAGName   string
	AttemptID string
	RootRef   ir.DAGRunRef
}

// SnapshotLogStreamer captures log streamer construction state.
func SnapshotLogStreamer(s *LogStreamer) LogStreamerSnapshot {
	return LogStreamerSnapshot{
		WorkerID:  s.workerID,
		DAGRunID:  s.dagRunID,
		DAGName:   s.dagName,
		AttemptID: s.getAttemptID(),
		RootRef:   s.rootRef,
	}
}

// SetLogFlushInterval sets how long buffered output of the writers that s
// creates afterwards may wait before it is sent.
func SetLogFlushInterval(s *LogStreamer, interval time.Duration) {
	s.flushInterval = interval
}

// LogStreamerAttemptID returns the current attempt ID.
func LogStreamerAttemptID(s *LogStreamer) string {
	return s.getAttemptID()
}

// StepLogWriterSnapshot captures mutable step writer state for tests.
type StepLogWriterSnapshot struct {
	StepName         string
	StreamType       int
	Streamer         *LogStreamer
	Closed           bool
	StreamInitFailed bool
	BufferLen        int
	Sequence         uint64
	HasStream        bool
}

// SnapshotStepLogWriter captures step writer state under its lock.
func SnapshotStepLogWriter(w *StepLogWriter) StepLogWriterSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	return snapshotStepLogWriterLocked(w)
}

func snapshotStepLogWriterLocked(w *StepLogWriter) StepLogWriterSnapshot {
	return StepLogWriterSnapshot{
		StepName:         w.stepName,
		StreamType:       w.streamType,
		Streamer:         w.streamer,
		Closed:           w.closed,
		StreamInitFailed: w.streamingDisabled,
		BufferLen:        len(w.buffer) + len(w.remoteBuffer) - w.remoteSent,
		Sequence:         w.sequence,
		HasStream:        w.stream != nil,
	}
}

// StepLogWriterFlushResult captures a flush and the resulting writer state.
type StepLogWriterFlushResult struct {
	Err             error
	InitialSequence uint64
	FinalSequence   uint64
	BufferLen       int
	HasStream       bool
	StreamFailed    bool
}

// FlushStepLogWriterWithBuffer sets the writer buffer and flushes it under the writer lock.
func FlushStepLogWriterWithBuffer(w *StepLogWriter, data []byte) StepLogWriterFlushResult {
	w.mu.Lock()
	defer w.mu.Unlock()

	initialSequence := w.sequence
	w.buffer = data
	err := w.flushLocked()

	return StepLogWriterFlushResult{
		Err:             err,
		InitialSequence: initialSequence,
		FinalSequence:   w.sequence,
		BufferLen:       len(w.buffer) + len(w.remoteBuffer) - w.remoteSent,
		HasStream:       w.stream != nil,
		StreamFailed:    w.streamingDisabled,
	}
}

// ToProtoStreamType exposes stream type conversion to black-box tests.
func ToProtoStreamType(streamType int) coordinatorv1.LogStreamType {
	return toProtoStreamType(streamType)
}
