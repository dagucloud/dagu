// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop_test

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/desktop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stillView struct {
	img      *image.RGBA
	x, y     int
	captures int
	err      error
}

func (v *stillView) Capture() (*image.RGBA, error) {
	v.captures++
	if v.err != nil {
		return nil, v.err
	}
	shot := *v.img
	shot.Pix = bytes.Clone(v.img.Pix)
	return &shot, nil
}
func (v *stillView) Position() (int, int, error) { return v.x, v.y, nil }

func TestCameraSendsWhatChanged(t *testing.T) {
	t.Parallel()
	const interval = 200 * time.Millisecond
	view := &stillView{img: image.NewRGBA(image.Rect(0, 0, 1280, 800))}
	camera := desktop.Camera{View: view, Width: 320, Interval: interval}
	now := time.Now()

	first, err := camera.Frame(now)
	require.NoError(t, err)
	picture, err := jpeg.Decode(bytes.NewReader(first.Image))
	require.NoError(t, err)
	assert.Equal(t, image.Pt(320, 200), picture.Bounds().Size())
	assert.EqualValues(t, 1280, first.Size.X)

	// A pointer that moves sends no picture, and takes none before its time.
	view.x = 40
	moved, err := camera.Frame(now.Add(interval / 4))
	require.NoError(t, err)
	assert.EqualValues(t, 40, moved.Pointer.X)
	assert.Empty(t, moved.Image)
	assert.Equal(t, 1, view.captures)

	same, err := camera.Frame(now.Add(interval))
	require.NoError(t, err)
	assert.Nil(t, same)

	view.img.Pix[0] = 200
	changed, err := camera.Frame(now.Add(2 * interval))
	require.NoError(t, err)
	assert.NotEmpty(t, changed.Image)
}

// The pictures of some windows begin where the windows do, and a window that
// cannot be captured now may be later.
func TestCameraShowsAPartOfADisplay(t *testing.T) {
	t.Parallel()
	const interval = 500 * time.Millisecond
	view := &stillView{img: image.NewRGBA(image.Rect(100, 50, 300, 150)), x: 110, y: 55, err: errors.New("no window shows")}
	camera := desktop.Camera{View: view, Width: 320, Interval: interval}
	now := time.Now()

	_, err := camera.Frame(now)
	require.Error(t, err)
	view.x = 120
	none, err := camera.Frame(now.Add(interval / 10))
	require.NoError(t, err)
	assert.Nil(t, none, "there is no picture to point in yet")

	view.err = nil
	frame, err := camera.Frame(now.Add(interval))
	require.NoError(t, err)
	assert.Equal(t, image.Pt(200, 100), frame.Size)
	assert.Equal(t, image.Pt(20, 5), frame.Pointer)
	picture, err := jpeg.Decode(bytes.NewReader(frame.Image))
	require.NoError(t, err)
	assert.Equal(t, image.Pt(200, 100), picture.Bounds().Size(), "a picture is never enlarged")
}
