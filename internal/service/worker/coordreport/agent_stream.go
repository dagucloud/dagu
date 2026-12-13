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

// SaveAgentStream implements runctx.AgentStreamSaver. The stream file of a
// step has a step log writer of its own, as the stdout log of the step has,
// which the executions of the step share, so each record follows the earlier
// ones. A save ends as Close ends a step log: it returns once the coordinator
// wrote, synced and acknowledged every byte that the writer holds, with the
// file ending at the record. A writer that dropped part of what it held, or a
// coordinator that keeps no logs, fails the save.
func (s *LogStreamer) SaveAgentStream(ctx context.Context, stepName string, record io.Reader) error {
	w := s.agentStreamWriter(ctx, stepName)
	if _, err := io.Copy(w, record); err != nil {
		return err
	}
	return w.deliver()
}

// agentStreamWriter returns the writer of the stream file of stepName.
func (s *LogStreamer) agentStreamWriter(ctx context.Context, stepName string) *stepLogWriter {
	s.agentStreamMu.Lock()
	defer s.agentStreamMu.Unlock()
	if w := s.agentStreams[stepName]; w != nil {
		return w
	}
	if s.agentStreams == nil {
		s.agentStreams = make(map[string]*stepLogWriter)
	}
	w := s.NewStepWriter(context.WithoutCancel(ctx), stepName, runctx.StreamTypeAgentStream).(*stepLogWriter)
	s.agentStreams[stepName] = w
	return w
}

var (
	errLogsNotKept   = errors.New("the coordinator keeps no logs of this run")
	errLogsTruncated = errors.New("part of the stream was dropped while the coordinator was unreachable")
)

// deliver ends one save of the stream as Close ends a step log, and keeps the
// writer for the next save: it sends what w holds with the final chunk, whose
// size ends the file and whose write and sync the coordinator acknowledges,
// with the retries of Close, and binds each stream that it opens to the
// deadline of this save. Data that was not acknowledged stays in w for the
// next save.
func (w *stepLogWriter) deliver() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return io.ErrClosedPipe
	}
	base := w.parentCtx
	retryCtx, cancel := context.WithTimeout(base, finalDeliveryRetryTimeout)
	defer cancel()
	w.parentCtx = retryCtx
	if w.stream == nil {
		w.cancelStream()
		w.ctx, w.cancel = context.WithCancel(retryCtx)
	}
	defer func() {
		// The next save starts with streams of its own deadline.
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
		return w.finishLocked()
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
