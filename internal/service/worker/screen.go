// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/desktop"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

const (
	// screenPointerInterval is how often a watched screen's pointer is read,
	// which costs next to nothing.
	screenPointerInterval = 50 * time.Millisecond
	// screenImageInterval is how often its picture is.
	screenImageInterval = 200 * time.Millisecond
)

// screenSharer sends the worker's screen to coordinators that ask for it.
// Nothing is captured while nobody watches.
type screenSharer struct {
	workerID string
	open     func() (desktop.Viewer, error)
	send     func(context.Context, *coordinatorv1.ScreenWatch) (coordinatorv1.CoordinatorService_SendScreenClient, error)
	busy     atomic.Bool
}

// answer starts sending the screen, unless that is under way.
func (s *screenSharer) answer(ctx context.Context, watch *coordinatorv1.ScreenWatch) {
	if watch == nil || !s.busy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.busy.Store(false)
		// A failure ends the picture, never a run; the next heartbeat asks
		// again if someone still watches.
		if err := s.share(ctx, watch); err != nil && ctx.Err() == nil {
			logger.Warn(ctx, "Failed to send the screen", tag.WorkerID(s.workerID), tag.Error(err))
		}
	}()
}

func (s *screenSharer) share(ctx context.Context, watch *coordinatorv1.ScreenWatch) error {
	view, err := s.open()
	if err != nil {
		return err
	}
	defer func() { _ = view.Close() }()
	for watch.Width > 0 {
		width, err := s.stream(ctx, watch, view)
		if err != nil {
			return err
		}
		watch.Width = width
	}
	return nil
}

// stream sends the screen at the wanted width until the coordinator ends the
// call, and returns the width it wants next.
func (s *screenSharer) stream(ctx context.Context, watch *coordinatorv1.ScreenWatch, view desktop.Viewer) (int32, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := s.send(ctx, watch)
	if err != nil {
		return 0, err
	}
	var next coordinatorv1.SendScreenResponse
	ended := make(chan error, 1)
	go func() { ended <- stream.RecvMsg(&next) }()

	camera := desktop.Camera{View: view, Width: int(watch.Width), Interval: screenImageInterval}
	ticker := time.NewTicker(screenPointerInterval)
	defer ticker.Stop()
	for {
		frame, err := camera.Frame(time.Now())
		if err != nil {
			return 0, err
		}
		if frame != nil {
			// EOF means the coordinator ended the call; ended has its answer.
			if err := stream.Send(&coordinatorv1.ScreenFrame{
				WorkerId: s.workerID,
				Image:    frame.Image,
				Width:    int32(frame.Size.X), Height: int32(frame.Size.Y), //nolint:gosec // A display's size fits.
				PointerX: int32(frame.Pointer.X), PointerY: int32(frame.Pointer.Y), //nolint:gosec // So does a place on it.
			}); err != nil && !errors.Is(err, io.EOF) {
				return 0, fmt.Errorf("send the screen: %w", err)
			}
		}
		select {
		case err := <-ended:
			return next.Width, err
		case <-ticker.C:
		}
	}
}
