// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

func screenFrame(image string, x int32) *coordinatorv1.ScreenFrame {
	return &coordinatorv1.ScreenFrame{WorkerId: "w1", Image: []byte(image), Width: 1280, Height: 800, PointerX: x}
}

func TestScreenHubAsksOnlyWhileWatched(t *testing.T) {
	t.Parallel()
	hub := newScreenHub()
	width, _ := hub.wanted("w1")
	assert.Zero(t, width)

	small := hub.watch([]string{"w1", "w2"}, 320)
	width, changed := hub.wanted("w1")
	assert.EqualValues(t, 320, width)

	// The widest watcher decides, and a change of it reaches the sender.
	large := hub.watch([]string{"w1"}, 1280)
	<-changed
	width, changed = hub.wanted("w1")
	assert.EqualValues(t, 1280, width)

	hub.unwatch(large)
	<-changed
	hub.unwatch(small)
	width, _ = hub.wanted("w1")
	assert.Zero(t, width)
	assert.Empty(t, hub.screens)
}

func TestScreenHubGivesASlowWatcherTheLatest(t *testing.T) {
	t.Parallel()
	hub := newScreenHub()
	w := hub.watch([]string{"w1"}, 320)
	assert.Empty(t, hub.news(w))

	hub.put(screenFrame("first", 1))
	hub.put(screenFrame("second", 2))
	hub.put(screenFrame("", 3))
	frames := hub.news(w)
	require.Len(t, frames, 1)
	assert.Equal(t, "second", string(frames[0].Image))
	assert.EqualValues(t, 3, frames[0].PointerX)
	assert.Empty(t, hub.news(w))

	// An image the watcher has is not sent again.
	hub.put(screenFrame("", 4))
	frames = hub.news(w)
	require.Len(t, frames, 1)
	assert.Empty(t, frames[0].Image)
	assert.EqualValues(t, 4, frames[0].PointerX)

	// One that joins late gets the image at once.
	frames = hub.news(hub.watch([]string{"w1"}, 320))
	require.Len(t, frames, 1)
	assert.Equal(t, "second", string(frames[0].Image))
}
