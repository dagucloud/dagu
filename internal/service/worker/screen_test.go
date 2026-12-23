// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"bytes"
	"image"
	"image/jpeg"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stillView struct {
	img      *image.RGBA
	x, y     int
	captures int
}

func (v *stillView) Capture() (*image.RGBA, error) {
	v.captures++
	shot := *v.img
	shot.Pix = bytes.Clone(v.img.Pix)
	return &shot, nil
}
func (v *stillView) Position() (int, int, error) { return v.x, v.y, nil }
func (v *stillView) Close() error                { return nil }

func TestScreenCameraSendsWhatChanged(t *testing.T) {
	t.Parallel()
	view := &stillView{img: image.NewRGBA(image.Rect(0, 0, 1280, 800))}
	camera := screenCamera{view: view, width: 320}
	now := time.Now()

	first, err := camera.frame(now)
	require.NoError(t, err)
	picture, err := jpeg.Decode(bytes.NewReader(first.Image))
	require.NoError(t, err)
	assert.Equal(t, image.Pt(320, 200), picture.Bounds().Size())
	assert.EqualValues(t, 1280, first.Width)

	// A pointer that moves sends no picture, and takes none before its time.
	view.x = 40
	moved, err := camera.frame(now.Add(screenPointerInterval))
	require.NoError(t, err)
	assert.EqualValues(t, 40, moved.PointerX)
	assert.Empty(t, moved.Image)
	assert.Equal(t, 1, view.captures)

	same, err := camera.frame(now.Add(screenImageInterval))
	require.NoError(t, err)
	assert.Nil(t, same)

	view.img.Pix[0] = 200
	changed, err := camera.frame(now.Add(2 * screenImageInterval))
	require.NoError(t, err)
	assert.NotEmpty(t, changed.Image)
}
