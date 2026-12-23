// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/imagefit"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/desktop"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

const (
	// screenPointerInterval is how often a watched screen's pointer is read,
	// which costs next to nothing.
	screenPointerInterval = 50 * time.Millisecond
	// screenImageInterval is how often its picture is.
	screenImageInterval = 200 * time.Millisecond
	screenJPEGQuality   = 75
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

	camera := screenCamera{view: view, width: int(watch.Width)}
	ticker := time.NewTicker(screenPointerInterval)
	defer ticker.Stop()
	for {
		frame, err := camera.frame(time.Now())
		if err != nil {
			return 0, err
		}
		if frame != nil {
			frame.WorkerId = s.workerID
			// EOF means the coordinator ended the call; ended has its answer.
			if err := stream.Send(frame); err != nil && !errors.Is(err, io.EOF) {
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

// screenCamera turns a display into frames of what changed on it.
type screenCamera struct {
	view  desktop.Viewer
	width int

	last    *image.RGBA
	lastAt  time.Time
	pointer image.Point
}

// frame returns what changed since the last call, or nil.
func (c *screenCamera) frame(now time.Time) (*coordinatorv1.ScreenFrame, error) {
	x, y, err := c.view.Position()
	if err != nil {
		return nil, err
	}
	moved := image.Pt(x, y) != c.pointer
	c.pointer = image.Pt(x, y)

	var picture []byte
	if now.Sub(c.lastAt) >= screenImageInterval {
		c.lastAt = now
		img, err := c.view.Capture()
		if err != nil {
			return nil, err
		}
		if c.last == nil || !bytes.Equal(img.Pix, c.last.Pix) {
			c.last = img
			if picture, err = c.encode(img); err != nil {
				return nil, err
			}
		}
	}
	if picture == nil && !moved {
		return nil, nil
	}
	size := c.last.Bounds()
	return &coordinatorv1.ScreenFrame{
		Image: picture,
		Width: int32(size.Dx()), Height: int32(size.Dy()), //nolint:gosec // A display's size fits.
		PointerX: int32(x), PointerY: int32(y), //nolint:gosec // So does a place on it.
	}, nil
}

func (c *screenCamera) encode(img *image.RGBA) ([]byte, error) {
	size := img.Bounds()
	if c.width < size.Dx() {
		img = imagefit.Resize(img, c.width, max(1, size.Dy()*c.width/size.Dx()))
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: screenJPEGQuality}); err != nil {
		return nil, fmt.Errorf("encode the screen: %w", err)
	}
	return out.Bytes(), nil
}
