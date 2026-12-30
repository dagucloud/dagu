// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/desktop"
	"github.com/spf13/cobra"
)

const (
	defaultWatchWidth = "1280"
	// watchPictureInterval spaces the pictures of a watched step, each of
	// which some systems start a process for.
	watchPictureInterval = 500 * time.Millisecond
)

var computerWatchWidthFlag = commandLineFlag{
	name:         "width",
	defaultValue: defaultWatchWidth,
	usage:        "Widest picture to send, in pixels (default: 1280)",
}

func computerWatchCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "watch <DAG-run ID> <step name>",
		Short: "Watch the windows a running computer step works in",
		Long: `Watch the windows a running computer step works in. Run it on the host that
runs the step, as the same user and in the same session. It shows only the
windows of the applications the step works in, also behind other windows, and
sends no input.

Each change is one line of JSON: the width and the height of the picture's
place on the display, the pointer's position in it as pointerX and pointerY,
which may lie outside, and image, a JPEG picture in base64, absent when only
the pointer moved. The command ends when the step ends or pauses, when its
standard input closes, or when it is interrupted.
`,
		Args: cobra.ExactArgs(2),
	}, []commandLineFlag{computerWatchWidthFlag}, runComputerWatch)
}

// computerWatchFrame is one line of dagu computer watch.
type computerWatchFrame struct {
	Image    []byte `json:"image,omitempty"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	PointerX int    `json:"pointerX"`
	PointerY int    `json:"pointerY"`
}

func runComputerWatch(ctx *Context, args []string) error {
	runID, stepName := args[0], args[1]
	widthText, err := ctx.StringParam(computerWatchWidthFlag.name)
	if err != nil {
		return fmt.Errorf("failed to get width: %w", err)
	}
	width, err := strconv.Atoi(widthText)
	if err != nil || width <= 0 {
		return fmt.Errorf("invalid width %q: use a positive number", widthText)
	}
	store := computerhost.NewWorkingStore(filepath.Join(ctx.Config.Paths.DataDir, computerhost.DataDirName))
	if _, err := store.Load(runID, stepName); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("step %q of DAG run %q works in no application on this host now", stepName, runID)
	} else if err != nil {
		return err
	}
	viewer, err := desktop.OpenViewer()
	if err != nil {
		return err
	}
	defer func() { _ = viewer.Close() }()
	return watchComputerStep(ctx, store, runID, stepName, width, viewer)
}

// stepView shows the windows of the applications a step works in now.
type stepView struct {
	desktop.Viewer
	apps []string
}

func (v *stepView) Capture() (*image.RGBA, error) {
	shot, err := v.CaptureApps(v.apps)
	return shot.Image, err
}

func watchComputerStep(ctx *Context, store *computerhost.WorkingStore, runID, stepName string, width int, viewer desktop.Viewer) error {
	watchCtx, stop := untilStdinCloses(ctx)
	defer stop()
	view := &stepView{Viewer: viewer}
	camera := desktop.Camera{View: view, Width: width, Interval: watchPictureInterval}
	encoder := json.NewEncoder(ctx.Command.OutOrStdout())
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	said := ""
	var loadedAt time.Time
	for {
		now := time.Now()
		if now.Sub(loadedAt) >= watchPictureInterval {
			loadedAt = now
			record, err := store.Load(runID, stepName)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			view.apps = record.Apps
		}
		frame, err := camera.Frame(now)
		switch {
		case err != nil:
			// A window may be closed, minimized or not open yet, and shows
			// again later.
			if message := err.Error(); message != said {
				said = message
				_, _ = fmt.Fprintln(ctx.Command.ErrOrStderr(), message)
			}
		case frame != nil:
			if err := encoder.Encode(computerWatchFrame{
				Image: frame.Image, Width: frame.Size.X, Height: frame.Size.Y,
				PointerX: frame.Pointer.X, PointerY: frame.Pointer.Y,
			}); err != nil {
				return err
			}
		}
		select {
		case <-watchCtx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
