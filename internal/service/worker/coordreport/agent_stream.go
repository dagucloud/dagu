// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordreport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var _ runctx.AgentStreamSaver = (*LogStreamer)(nil)

// SaveAgentStream implements runctx.AgentStreamSaver. The coordinator keeps
// the stream file of the step next to its stdout log. Each record starts at
// the size of the file that the earlier records of this attempt left, and
// ends the file, so a send that starts over, or the record after a failed
// one, writes over what a failed send left. A coordinator that keeps no logs
// fails the save.
func (s *LogStreamer) SaveAgentStream(ctx context.Context, stepName string, record io.ReadSeeker) error {
	s.agentStreamMu.Lock()
	defer s.agentStreamMu.Unlock()
	start := s.agentStreamSizes[stepName]

	retryCtx, cancel := context.WithTimeout(ctx, finalDeliveryRetryTimeout)
	defer cancel()
	var end uint64
	err := backoff.Retry(retryCtx, func(ctx context.Context) error {
		var err error
		end, err = s.sendAgentStream(ctx, stepName, record, start)
		return err
	}, finalDeliveryRetryPolicy(), isRetryableStreamError)
	if err != nil {
		// The next record writes over what a failed send left, so this
		// cut only keeps the file as it was in the meantime.
		_ = s.truncateAgentStream(ctx, stepName, start)
		return err
	}
	if s.agentStreamSizes == nil {
		s.agentStreamSizes = make(map[string]uint64)
	}
	s.agentStreamSizes[stepName] = end
	return nil
}

// sendAgentStream sends record as the part of the stream file of stepName
// that starts at start, and returns where the file ends.
func (s *LogStreamer) sendAgentStream(ctx context.Context, stepName string, record io.ReadSeeker, start uint64) (uint64, error) {
	if _, err := record.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	op := newStreamOperation(ctx)
	defer op.cancel()
	var stream coordinatorv1.CoordinatorService_StreamLogsClient
	if err := op.run(func() error {
		var err error
		stream, err = s.openStream(op.ctx)
		return err
	}); err != nil {
		return 0, agentStreamError(err)
	}

	offset := start
	var sequence uint64
	buf := make([]byte, maxChunkSize)
	for {
		n, readErr := io.ReadFull(record, buf)
		if n > 0 {
			sequence++
			chunk := s.newChunk(stepName, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_AGENT_STREAM, sequence)
			chunk.Data = append([]byte(nil), buf[:n]...)
			chunk.SetByteOffset(offset)
			if err := op.run(func() error { return stream.Send(chunk) }); err != nil {
				return 0, agentStreamError(closeAfterSendError(op, stream, err))
			}
			offset += uint64(n) // #nosec G115 -- n is non-negative
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			break
		}
		if readErr != nil {
			return 0, readErr
		}
	}
	final := s.newChunk(stepName, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_AGENT_STREAM, sequence+1)
	final.IsFinal = true
	final.SetByteOffset(offset)
	if err := op.run(func() error { return stream.Send(final) }); err != nil {
		return 0, agentStreamError(closeAfterSendError(op, stream, err))
	}
	if err := op.run(func() error {
		_, err := stream.CloseAndRecv()
		return err
	}); err != nil {
		return 0, agentStreamError(err)
	}
	return offset, nil
}

// truncateAgentStream ends the stream file of stepName at size.
func (s *LogStreamer) truncateAgentStream(ctx context.Context, stepName string, size uint64) error {
	op := newStreamOperation(ctx)
	defer op.cancel()
	var stream coordinatorv1.CoordinatorService_StreamLogsClient
	if err := op.run(func() error {
		var err error
		stream, err = s.openStream(op.ctx)
		return err
	}); err != nil {
		return err
	}
	final := s.newChunk(stepName, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_AGENT_STREAM, 1)
	final.IsFinal = true
	final.SetByteOffset(size)
	if err := op.run(func() error { return stream.Send(final) }); err != nil {
		return closeAfterSendError(op, stream, err)
	}
	return op.run(func() error {
		_, err := stream.CloseAndRecv()
		return err
	})
}

// closeAfterSendError returns the error of the coordinator that ended the
// stream when a send fails with io.EOF, or err otherwise.
func closeAfterSendError(op *streamOperation, stream coordinatorv1.CoordinatorService_StreamLogsClient, err error) error {
	if !errors.Is(err, io.EOF) {
		return err
	}
	if closeErr := op.run(func() error {
		_, err := stream.CloseAndRecv()
		return err
	}); closeErr != nil {
		return closeErr
	}
	return err
}

// agentStreamError names a coordinator that keeps no logs, which the save
// does not wait for.
func agentStreamError(err error) error {
	if isLogStreamingNotConfigured(err) {
		return fmt.Errorf("the coordinator keeps no logs of this run: %w", err)
	}
	return err
}

// streamOperation bounds each operation of one stream by
// logStreamOperationTimeout. Once an operation runs out of time, the stream
// ends, and each failed operation gives codes.DeadlineExceeded, which a retry
// starts over.
type streamOperation struct {
	ctx     context.Context
	cancel  context.CancelFunc
	expired atomic.Bool
}

func newStreamOperation(ctx context.Context) *streamOperation {
	ctx, cancel := context.WithCancel(ctx)
	return &streamOperation{ctx: ctx, cancel: cancel}
}

func (o *streamOperation) run(operation func() error) error {
	timer := time.AfterFunc(logStreamOperationTimeout, func() {
		o.expired.Store(true)
		o.cancel()
	})
	err := operation()
	timer.Stop()
	if err != nil && o.expired.Load() {
		return status.Error(codes.DeadlineExceeded, "log stream operation timed out")
	}
	return err
}
