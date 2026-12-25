// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

type screenClient struct {
	stubCoordinatorClient
	frames []*coordinatorv1.ScreenFrame
}

func (c *screenClient) WatchScreens(_ context.Context, _ *coordinatorv1.WatchScreensRequest, show func(*coordinatorv1.ScreenFrame) error) error {
	for _, frame := range c.frames {
		if err := show(frame); err != nil {
			return err
		}
	}
	return nil
}

func TestWatchWorkerScreensFramesItsAnswer(t *testing.T) {
	t.Parallel()
	a := &API{coordinatorCli: &screenClient{frames: []*coordinatorv1.ScreenFrame{
		{WorkerId: "w1", Image: []byte("jpeg"), Width: 1280, Height: 800, PointerX: 3, PointerY: 4},
	}}}
	resp, err := a.WatchWorkerScreens(context.Background(), openapiv1.WatchWorkerScreensRequestObject{
		Body: &openapiv1.WatchWorkerScreensRequest{WorkerIds: []string{"w1"}, Width: 320},
	})
	require.NoError(t, err)
	w := httptest.NewRecorder()
	require.NoError(t, resp.VisitWatchWorkerScreensResponse(w))

	body := w.Body.Bytes()
	length := int(body[3]) // The JSON is shorter than 256 bytes.
	var head map[string]any
	require.NoError(t, json.Unmarshal(body[4:4+length], &head))
	assert.Equal(t, map[string]any{
		"workerId": "w1", "width": 1280.0, "height": 800.0, "pointerX": 3.0, "pointerY": 4.0, "imageBytes": 4.0,
	}, head)
	assert.Equal(t, "jpeg", string(body[4+length:]))
}

func TestWatchWorkerScreensRefusesAnInvalidRequest(t *testing.T) {
	t.Parallel()
	a := &API{coordinatorCli: &screenClient{}}
	for _, body := range []openapiv1.WatchWorkerScreensRequest{
		{Width: 320},
		{WorkerIds: []string{"w1"}},
		{WorkerIds: []string{"w1"}, Width: maxScreenWidth + 1},
	} {
		_, err := a.WatchWorkerScreens(context.Background(), openapiv1.WatchWorkerScreensRequestObject{Body: &body})
		var refused *Error
		require.ErrorAs(t, err, &refused)
		assert.Equal(t, http.StatusBadRequest, refused.HTTPStatus)
	}
}
