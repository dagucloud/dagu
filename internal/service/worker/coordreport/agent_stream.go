// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordreport

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var _ runctx.AgentStreamSaver = (*LogStreamer)(nil)

// SaveAgentStream implements runctx.AgentStreamSaver. It sends record as one
// upload, with an identity of its own and an order above that of each earlier
// upload of this process, which the coordinator adds to the stream file of
// the step at most once, only whole, and never after a later record. A send
// that the coordinator drops starts over with the same identity. The records of one
// step go one at a time, and those of other steps do not wait for them. A
// coordinator that keeps no logs fails the save.
func (s *LogStreamer) SaveAgentStream(ctx context.Context, stepName string, record io.ReadSeeker) error {
	unlock := s.lockAgentStream(stepName)
	defer unlock()

	uploadID, err := newUploadID()
	if err != nil {
		return err
	}
	order := s.nextAgentStreamOrder()
	retryCtx, cancel := context.WithTimeout(ctx, finalDeliveryRetryTimeout)
	defer cancel()
	return backoff.Retry(retryCtx, func(ctx context.Context) error {
		return s.sendAgentStream(ctx, stepName, uploadID, order, record)
	}, finalDeliveryRetryPolicy(), isRetryableStreamError)
}

// lockAgentStream takes the lock of the stream file of stepName and returns
// the func that releases it.
func (s *LogStreamer) lockAgentStream(stepName string) func() {
	s.agentStreamMu.Lock()
	if s.agentStreamLocks == nil {
		s.agentStreamLocks = make(map[string]*sync.Mutex)
	}
	lock := s.agentStreamLocks[stepName]
	if lock == nil {
		lock = &sync.Mutex{}
		s.agentStreamLocks[stepName] = lock
	}
	s.agentStreamMu.Unlock()
	lock.Lock()
	return lock.Unlock
}

// nextAgentStreamOrder returns the order of a new upload: the time, kept above
// the order of each earlier upload of the streamer.
func (s *LogStreamer) nextAgentStreamOrder() uint64 {
	s.agentStreamMu.Lock()
	defer s.agentStreamMu.Unlock()
	order := max(uint64(time.Now().UnixNano()), s.agentStreamOrder+1) // #nosec G115 -- the time is after 1970
	s.agentStreamOrder = order
	return order
}

// sendAgentStream sends record as the upload uploadID of order of the stream
// file of stepName, in one stream.
func (s *LogStreamer) sendAgentStream(ctx context.Context, stepName, uploadID string, order uint64, record io.ReadSeeker) error {
	if _, err := record.Seek(0, io.SeekStart); err != nil {
		return err
	}
	op := newStreamOperation(ctx)
	defer op.cancel()
	var stream coordinatorv1.CoordinatorService_StreamLogsClient
	if err := op.run(func() error {
		var err error
		stream, err = s.openStream(op.ctx)
		return err
	}); err != nil {
		return agentStreamError(err)
	}
	newChunk := func(sequence uint64) *coordinatorv1.LogChunk {
		chunk := s.newChunk(stepName, coordinatorv1.LogStreamType_LOG_STREAM_TYPE_AGENT_STREAM, sequence)
		chunk.UploadId = uploadID
		chunk.UploadOrder = order
		return chunk
	}

	var sequence uint64
	buf := make([]byte, maxChunkSize)
	for {
		n, readErr := io.ReadFull(record, buf)
		if n > 0 {
			sequence++
			chunk := newChunk(sequence)
			chunk.Data = append([]byte(nil), buf[:n]...)
			if err := op.run(func() error { return stream.Send(chunk) }); err != nil {
				return agentStreamError(closeAfterSendError(op, stream, err))
			}
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	final := newChunk(sequence + 1)
	final.IsFinal = true
	if err := op.run(func() error { return stream.Send(final) }); err != nil {
		return agentStreamError(closeAfterSendError(op, stream, err))
	}
	return agentStreamError(op.run(func() error {
		_, err := stream.CloseAndRecv()
		return err
	}))
}

// newUploadID returns a new identity for an upload.
func newUploadID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("make the identity of the upload: %w", err)
	}
	return hex.EncodeToString(id[:]), nil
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
	if err != nil && isLogStreamingNotConfigured(err) {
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
