// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/desktop"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oneWindow is a desktop with one window, at 100,50, which onCapture hears
// being captured.
type oneWindow struct {
	desktop.Viewer
	onCapture func(apps []string)
}

func (w oneWindow) CaptureApps(apps []string) (desktop.Capture, error) {
	w.onCapture(apps)
	return desktop.Capture{Image: image.NewRGBA(image.Rect(100, 50, 740, 450))}, nil
}

func (w oneWindow) Position() (x, y int, err error) { return 110, 70, nil }

func TestComputerWatchShowsTheStepsAppsUntilItEnds(t *testing.T) {
	t.Parallel()

	store := computerhost.NewWorkingStore(t.TempDir())
	require.NoError(t, store.Save(computerhost.Working{DAGRunID: "run-1", StepName: "post", Apps: []string{"expense"}}))
	in, open := io.Pipe()
	defer func() { _ = open.Close() }()
	var out bytes.Buffer
	command := &cobra.Command{}
	command.SetIn(in)
	command.SetOut(&out)

	var shown [][]string
	err := watchComputerStep(&Context{Context: t.Context(), Command: command}, store, "run-1", "post", 320, oneWindow{onCapture: func(apps []string) {
		shown = append(shown, apps)
		require.NoError(t, store.Delete("run-1", "post"))
	}})
	require.NoError(t, err)

	assert.Equal(t, [][]string{{"expense"}}, shown)
	var frame computerWatchFrame
	require.NoError(t, json.Unmarshal(out.Bytes(), &frame), "one line for one change")
	assert.Equal(t, []int{640, 400, 10, 20}, []int{frame.Width, frame.Height, frame.PointerX, frame.PointerY})
	picture, err := jpeg.Decode(bytes.NewReader(frame.Image))
	require.NoError(t, err)
	assert.Equal(t, image.Pt(320, 200), picture.Bounds().Size())
}
