// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordreport

import (
	"context"
	"errors"
	"io"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

var _ runctx.AgentStreamSaver = (*LogStreamer)(nil)

// SaveAgentStream implements runctx.AgentStreamSaver. It writes record
// through the writer of the stream file of the step, which the step's logs
// create and close, so the executions of the step share it as they share the
// stdout writer, and each record follows the earlier ones. A save returns
// once the coordinator acknowledged every byte that the writer holds. The
// final chunk, which ends the file at its size, goes once, when the step's
// logs close. A writer that dropped part of what it held, or a coordinator
// that keeps no logs, fails the save.
func (s *LogStreamer) SaveAgentStream(ctx context.Context, stepName string, record io.Reader) error {
	w := s.agentStreamWriter(ctx, stepName)
	if _, err := io.Copy(w, record); err != nil {
		return err
	}
	return w.deliver()
}

// setAgentStreamWriter makes w the writer of the stream file of stepName.
func (s *LogStreamer) setAgentStreamWriter(stepName string, w *stepLogWriter) {
	s.agentStreamMu.Lock()
	defer s.agentStreamMu.Unlock()
	if s.agentStreams == nil {
		s.agentStreams = make(map[string]*stepLogWriter)
	}
	s.agentStreams[stepName] = w
}

// agentStreamWriter returns the writer of the stream file of stepName, or a
// new one when the step's logs made none.
func (s *LogStreamer) agentStreamWriter(ctx context.Context, stepName string) *stepLogWriter {
	s.agentStreamMu.Lock()
	w := s.agentStreams[stepName]
	s.agentStreamMu.Unlock()
	if w != nil {
		return w
	}
	return s.NewStepWriter(context.WithoutCancel(ctx), stepName, runctx.StreamTypeAgentStream).(*stepLogWriter)
}

var (
	errLogsNotKept   = errors.New("the coordinator keeps no logs of this run")
	errLogsTruncated = errors.New("part of the stream was dropped while the coordinator was unreachable")
)

// deliver sends what w holds and waits for the acknowledgment of the
// coordinator, with the retries of Close, and keeps the stream of the step
// open for Close. Each stream that it opens ends with the deadline of this
// delivery. Data that was not acknowledged stays in w.
func (w *stepLogWriter) deliver() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return io.ErrClosedPipe
	}
	base := w.parentCtx
	// A stop of the step does not stop the delivery of its stream.
	retryCtx, cancel := context.WithTimeout(context.WithoutCancel(base), finalDeliveryRetryTimeout)
	defer cancel()
	w.parentCtx = retryCtx
	if w.stream == nil {
		w.cancelStream()
		w.ctx, w.cancel = context.WithCancel(retryCtx)
	}
	defer func() {
		// Later streams of w end with their own deadlines.
		w.parentCtx = base
		if w.stream != nil {
			w.cancelStream()
			w.stream = nil
			w.remoteSent, w.remoteChunks = 0, 0
		}
		w.ctx, w.cancel = context.WithCancel(base)
	}()

	err := backoff.Retry(retryCtx, func(context.Context) error {
		if err := w.flushLocked(); err != nil {
			return err
		}
		return w.checkpointLocked()
	}, finalDeliveryRetryPolicy(), isRetryableStreamError)
	switch {
	case err != nil:
		return err
	case w.streamingDisabled:
		return errLogsNotKept
	case w.remoteTruncated:
		w.remoteTruncated = false
		return errLogsTruncated
	}
	return nil
}
