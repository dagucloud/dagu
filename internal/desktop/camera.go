// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/imagefit"
)

const cameraJPEGQuality = 75

// CameraView is what a Camera shows: a display, or some windows of one.
type CameraView interface {
	// Capture returns the picture, whose bounds are its place on the display.
	Capture() (*image.RGBA, error)
	// Position reports the pointer's position on the display.
	Position() (x, y int, err error)
}

// Camera turns a view into frames of what changed in it.
type Camera struct {
	View CameraView
	// Width is the widest picture to send.
	Width int
	// Interval spaces the pictures. The pointer is read on every call.
	Interval time.Duration

	last    *image.RGBA
	lastAt  time.Time
	pointer image.Point
}

// Frame is a view at one moment.
type Frame struct {
	// Image is a JPEG picture, absent when only the pointer moved.
	Image []byte
	// Size is the view's size and Pointer the pointer's place in it, which
	// may lie outside, both in display pixels.
	Size, Pointer image.Point
}

// Frame returns what changed since the last call, or nil. After a failed
// capture, it captures again once Interval has passed.
func (c *Camera) Frame(now time.Time) (*Frame, error) {
	x, y, err := c.View.Position()
	if err != nil {
		return nil, err
	}
	moved := image.Pt(x, y) != c.pointer
	c.pointer = image.Pt(x, y)

	var picture []byte
	if now.Sub(c.lastAt) >= c.Interval {
		c.lastAt = now
		img, err := c.View.Capture()
		if err != nil {
			return nil, err
		}
		if c.last == nil || img.Rect != c.last.Rect || !bytes.Equal(img.Pix, c.last.Pix) {
			c.last = img
			if picture, err = c.encode(img); err != nil {
				return nil, err
			}
		}
	}
	if picture == nil && (!moved || c.last == nil) {
		return nil, nil
	}
	return &Frame{Image: picture, Size: c.last.Rect.Size(), Pointer: c.pointer.Sub(c.last.Rect.Min)}, nil
}

func (c *Camera) encode(img *image.RGBA) ([]byte, error) {
	size := img.Bounds()
	if c.Width < size.Dx() {
		img = imagefit.Resize(img, c.Width, max(1, size.Dy()*c.Width/size.Dx()))
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: cameraJPEGQuality}); err != nil {
		return nil, fmt.Errorf("encode the picture: %w", err)
	}
	return out.Bytes(), nil
}
