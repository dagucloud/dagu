// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// screenHub passes the screens of workers to those who watch them. It holds
// the latest frame of each watched screen and nothing of the others, and
// asks a worker for its screen only while someone watches it:
//
//	worker ──SendScreen──▶ latest frame ──WatchScreens──▶ server
//	   ▲                        │
//	   └──── Heartbeat ◀── width wanted
type screenHub struct {
	mu      sync.Mutex
	screens map[string]*watchedScreen // by worker ID
}

type watchedScreen struct {
	watchers map[*screenWatcher]struct{}
	// changed is closed and replaced when the width the watchers want changes.
	changed chan struct{}
	width   int32
	// frame is the latest state, with the latest image; nil before one.
	frame *coordinatorv1.ScreenFrame
	// frames and images count what arrived, so a watcher knows what it lacks.
	frames, images uint64
}

type screenWatcher struct {
	width int32
	// wake holds a token while a watched screen may have news.
	wake chan struct{}
	seen map[string]seenScreen
}

type seenScreen struct {
	screen         *watchedScreen
	frames, images uint64
}

func newScreenHub() *screenHub {
	return &screenHub{screens: map[string]*watchedScreen{}}
}

func (h *screenHub) watch(workerIDs []string, width int32) *screenWatcher {
	w := &screenWatcher{width: width, wake: make(chan struct{}, 1), seen: map[string]seenScreen{}}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range workerIDs {
		s := h.screens[id]
		if s == nil {
			s = &watchedScreen{watchers: map[*screenWatcher]struct{}{}, changed: make(chan struct{})}
			h.screens[id] = s
		}
		s.watchers[w] = struct{}{}
		w.seen[id] = seenScreen{screen: s}
		s.resize()
	}
	w.notify()
	return w
}

func (h *screenHub) unwatch(w *screenWatcher) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, seen := range w.seen {
		delete(seen.screen.watchers, w)
		seen.screen.resize()
		if len(seen.screen.watchers) == 0 {
			delete(h.screens, id)
		}
	}
}

// resize sets the width to the widest watcher's, 0 without one.
func (s *watchedScreen) resize() {
	var width int32
	for w := range s.watchers {
		width = max(width, w.width)
	}
	if width != s.width {
		s.width = width
		close(s.changed)
		s.changed = make(chan struct{})
	}
}

func (w *screenWatcher) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// wanted returns the width a worker's watchers want, 0 when it has none, and
// a channel that is closed once that changes.
func (h *screenHub) wanted(workerID string) (int32, <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.screens[workerID]; s != nil {
		return s.width, s.changed
	}
	return 0, nil
}

func (h *screenHub) put(frame *coordinatorv1.ScreenFrame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.screens[frame.WorkerId]
	if s == nil {
		return
	}
	if len(frame.Image) > 0 {
		s.images++
	} else if s.frame != nil {
		frame.Image = s.frame.Image
	}
	s.frame = frame
	s.frames++
	for w := range s.watchers {
		w.notify()
	}
}

// news returns the latest frame of each screen that changed since the last
// call, with its image only where that is new to the watcher.
func (h *screenHub) news(w *screenWatcher) []*coordinatorv1.ScreenFrame {
	h.mu.Lock()
	defer h.mu.Unlock()
	var frames []*coordinatorv1.ScreenFrame
	for id, seen := range w.seen {
		s := seen.screen
		if s.images == 0 || s.frames == seen.frames {
			continue
		}
		frame := &coordinatorv1.ScreenFrame{
			WorkerId: id, Width: s.frame.Width, Height: s.frame.Height,
			PointerX: s.frame.PointerX, PointerY: s.frame.PointerY,
		}
		if s.images != seen.images {
			frame.Image = s.frame.Image
		}
		w.seen[id] = seenScreen{screen: s, frames: s.frames, images: s.images}
		frames = append(frames, frame)
	}
	return frames
}

// screenWatch is what a heartbeat's answer asks of a worker, nil for nothing.
func (h *Handler) screenWatch(req *coordinatorv1.HeartbeatRequest) *coordinatorv1.ScreenWatch {
	if !req.SharesScreen {
		return nil
	}
	width, _ := h.screens.wanted(req.WorkerId)
	if width == 0 {
		return nil
	}
	return &coordinatorv1.ScreenWatch{
		Width:                width,
		OwnerCoordinatorId:   h.owner.ID,
		OwnerCoordinatorHost: h.owner.Host,
		OwnerCoordinatorPort: int32(h.owner.Port), //nolint:gosec // Configured network ports fit in int32.
	}
}

// SendScreen receives a worker's screen until its watchers leave or want
// another width.
func (h *Handler) SendScreen(stream coordinatorv1.CoordinatorService_SendScreenServer) error {
	ctx := stream.Context()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	workerID := first.WorkerId
	// A worker with a certificate sends no other worker's screen.
	h.mu.Lock()
	known := h.heartbeats[workerID]
	h.mu.Unlock()
	if known == nil || known.certificateID != h.callerCertificateID(ctx) {
		return status.Error(codes.PermissionDenied, "the screen is not of the worker that sends it")
	}

	width, changed := h.screens.wanted(workerID)
	failed := make(chan error, 1)
	go func() {
		for frame := first; ; {
			frame.WorkerId = workerID
			h.screens.put(frame)
			var err error
			if frame, err = stream.Recv(); err != nil {
				failed <- err
				return
			}
		}
	}()
	if width > 0 {
		select {
		case <-changed:
			width, _ = h.screens.wanted(workerID)
		case err := <-failed:
			if !errors.Is(err, io.EOF) {
				return err
			}
		}
	}
	return stream.SendAndClose(&coordinatorv1.SendScreenResponse{Width: width})
}

// WatchScreens streams the screens of the requested workers.
func (h *Handler) WatchScreens(req *coordinatorv1.WatchScreensRequest, stream coordinatorv1.CoordinatorService_WatchScreensServer) error {
	if req.Width <= 0 {
		return status.Error(codes.InvalidArgument, "width must be positive")
	}
	w := h.screens.watch(req.WorkerIds, req.Width)
	defer h.screens.unwatch(w)
	for {
		select {
		case <-stream.Context().Done():
			return nil
		case <-w.wake:
		}
		for _, frame := range h.screens.news(w) {
			if err := stream.Send(frame); err != nil {
				return err
			}
		}
	}
}

// SendScreenTo opens a stream of the worker's screen to the coordinator that
// asked for it.
func (cli *clientImpl) SendScreenTo(ctx context.Context, watch *coordinatorv1.ScreenWatch) (coordinatorv1.CoordinatorService_SendScreenClient, error) {
	owner := serviceregistry.HostInfo{
		ID: watch.OwnerCoordinatorId, Host: watch.OwnerCoordinatorHost, Port: int(watch.OwnerCoordinatorPort),
	}
	var stream coordinatorv1.CoordinatorService_SendScreenClient
	err := cli.callOwner(ctx, owner, true, func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		var callErr error
		stream, callErr = client.client.SendScreen(ctx)
		return callErr
	})
	return stream, err
}

// WatchScreens calls show with the screens of workers until ctx ends or no
// coordinator is left to send them. A worker sends its screen to any
// coordinator that asks, so every one is watched. show runs one call at a
// time.
func (cli *clientImpl) WatchScreens(ctx context.Context, req *coordinatorv1.WatchScreensRequest, show func(*coordinatorv1.ScreenFrame) error) error {
	members, err := cli.getCoordinatorMembers(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	frames := make(chan *coordinatorv1.ScreenFrame)
	ended := make(chan error, len(members))
	for _, member := range members {
		go func() { ended <- cli.watchMember(ctx, member, req, frames) }()
	}
	var failure error
	for left := len(members); left > 0; {
		select {
		case frame := <-frames:
			if err := show(frame); err != nil {
				return err
			}
		case err := <-ended:
			left--
			if err != nil && ctx.Err() == nil {
				logger.Warn(ctx, "Failed to watch screens through a coordinator", tag.Error(err))
				failure = moreTelling(failure, err)
			}
		}
	}
	return failure
}

func (cli *clientImpl) watchMember(ctx context.Context, member serviceregistry.HostInfo, req *coordinatorv1.WatchScreensRequest, frames chan<- *coordinatorv1.ScreenFrame) error {
	c, err := cli.getOrCreateDiscoveredClient(member)
	if err != nil {
		return err
	}
	stream, err := c.client.WatchScreens(ctx, req)
	if err != nil {
		return fmt.Errorf("watch screens: %w", err)
	}
	for {
		frame, err := stream.Recv()
		if err != nil {
			return fmt.Errorf("watch screens: %w", err)
		}
		select {
		case frames <- frame:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
