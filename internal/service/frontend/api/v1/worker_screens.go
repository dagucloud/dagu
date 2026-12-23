// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// maxScreenWidth is the widest picture a watcher asks for.
const maxScreenWidth = 7680

// WatchWorkerScreens implements the watchWorkerScreens operation.
func (a *API) WatchWorkerScreens(ctx context.Context, request api.WatchWorkerScreensRequestObject) (api.WatchWorkerScreensResponseObject, error) {
	// A worker's screen shows the runs of every namespace.
	require := a.requireDeveloperOrAbove
	if a.NamespacesEnabled() {
		require = a.requireAdmin
	}
	if err := require(ctx); err != nil {
		return nil, err
	}
	if a.coordinatorCli == nil {
		return nil, &Error{Code: api.ErrorCodeNotFound, HTTPStatus: http.StatusNotFound, Message: "Coordinator service not configured"}
	}
	if request.Body == nil || len(request.Body.WorkerIds) == 0 || request.Body.Width < 1 || request.Body.Width > maxScreenWidth {
		return nil, &Error{Code: api.ErrorCodeBadRequest, HTTPStatus: http.StatusBadRequest, Message: fmt.Sprintf("workerIds must name a worker, and width must be from 1 to %d", maxScreenWidth)}
	}
	return screenStream{ctx: ctx, cli: a.coordinatorCli, watch: &coordinatorv1.WatchScreensRequest{
		WorkerIds: request.Body.WorkerIds,
		Width:     int32(request.Body.Width), //nolint:gosec // Bounded above.
	}}, nil
}

// screenFrameHead is the JSON that leads each frame of a screenStream.
type screenFrameHead struct {
	WorkerID   string `json:"workerId"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	PointerX   int    `json:"pointerX"`
	PointerY   int    `json:"pointerY"`
	ImageBytes int    `json:"imageBytes"`
}

// screenStream answers with the frames the operation describes.
type screenStream struct {
	ctx   context.Context
	cli   coordinator.Client
	watch *coordinatorv1.WatchScreensRequest
}

func (s screenStream) VisitWatchWorkerScreensResponse(w http.ResponseWriter) error {
	header := w.Header()
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	// The answer has begun, so a failure only ends it, and the page asks again.
	if err := s.cli.WatchScreens(s.ctx, s.watch, func(frame *coordinatorv1.ScreenFrame) error {
		head, err := json.Marshal(screenFrameHead{
			WorkerID: frame.WorkerId,
			Width:    int(frame.Width), Height: int(frame.Height),
			PointerX: int(frame.PointerX), PointerY: int(frame.PointerY),
			ImageBytes: len(frame.Image),
		})
		if err != nil {
			return err
		}
		out := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(head)+len(frame.Image)), uint32(len(head))) //nolint:gosec // The JSON is short.
		out = append(append(out, head...), frame.Image...)
		if err := rc.SetWriteDeadline(time.Now().Add(eventWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if _, err := w.Write(out); err != nil {
			return err
		}
		if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		return nil
	}); err != nil && s.ctx.Err() == nil {
		logger.Warn(s.ctx, "Stopped sending the screens of workers", tag.Error(err))
	}
	return nil
}

// isScreenStream matches the request that watches the screens of workers.
func isScreenStream(r *http.Request, apiBasePath string) bool {
	return r.Method == http.MethodPost && r.URL.Path == strings.TrimRight(apiBasePath, "/")+"/workers/screens"
}
