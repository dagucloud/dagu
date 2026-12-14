// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows && (amd64 || arm64)

package desktop

import (
	"fmt"
	"image"
	"image/color"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// colorWindow starts the one-color fixture window with a shell, titled
// title at rect, and waits until the screen shows its color, want, at its
// centre: a window is listed before the screen shows what it draws. A
// topmost window stays above every window that is not.
func colorWindow(t *testing.T, driver *Driver, shell, title, colorName string, want color.RGBA, rect image.Rectangle, topMost bool) WindowID {
	t.Helper()
	args := []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", filepath.Join("testdata", "color.ps1"),
		"-Title", title, "-Color", colorName,
		"-X", strconv.Itoa(rect.Min.X), "-Y", strconv.Itoa(rect.Min.Y), "-Width", strconv.Itoa(rect.Dx()), "-Height", strconv.Itoa(rect.Dy())}
	if topMost {
		args = append(args, "-TopMost")
	}
	startApp(t, shell, args...)
	var found WindowID
	require.Eventually(t, func() bool {
		listed := driver.Windows()
		i := slices.IndexFunc(listed, func(w WindowID) bool { return w.Title == title })
		if i < 0 {
			return false
		}
		found = listed[i]
		return true
	}, 30*time.Second, 200*time.Millisecond, "the window %q never showed", title)
	at := centre(found.Bounds)
	var seen color.RGBA
	require.Eventually(t, func() bool {
		screen, err := driver.Screenshot()
		if err != nil {
			return false
		}
		seen = screen.RGBAAt(at.X, at.Y)
		return isColor(seen, want)
	}, 10*time.Second, 100*time.Millisecond, "the screen never showed %q: %v at %v", title, seen, at)
	return found
}

// isColor reports a pixel within a small distance of a color.
func isColor(c, want color.RGBA) bool {
	near := func(a, b uint8) bool { return max(a, b)-min(a, b) < 40 }
	return near(c.R, want.R) && near(c.G, want.G) && near(c.B, want.B)
}

// A window another application's window covers is captured as it draws
// itself: the screen shows the cover there, the capture the window.
func TestWindowsCaptureCoveredWindow(t *testing.T) {
	driver := e2eDesktop(t)
	magenta, lime := color.RGBA{R: 255, B: 255, A: 255}, color.RGBA{G: 255, A: 255}

	target := colorWindow(t, driver, "powershell.exe", "Dagu capture target", "Magenta", magenta, image.Rect(200, 200, 700, 500), false)
	// The cover runs in PowerShell 7, another application than the target's,
	// and the screen shows it over the target's centre once it is drawn.
	cover := colorWindow(t, driver, "pwsh.exe", "Dagu capture cover", "Lime", lime, image.Rect(150, 150, 750, 550), true)
	require.NotEqual(t, target.App, cover.App)
	at := centre(target.Bounds)
	require.Equal(t, cover.Handle, driver.WindowAt(at).Handle, "the cover lies over the target")
	screen, err := driver.Screenshot()
	require.NoError(t, err)
	require.True(t, isColor(screen.RGBAAt(at.X, at.Y), lime), "the screen shows the cover: %v", screen.RGBAAt(at.X, at.Y))

	capture, err := driver.CaptureApps([]string{target.App})
	require.NoError(t, err)
	handles := make([]uint64, 0, len(capture.Windows))
	for _, w := range capture.Windows {
		handles = append(handles, w.Handle)
	}
	assert.Contains(t, handles, target.Handle)
	assert.NotContains(t, handles, cover.Handle)
	assert.True(t, capture.Image.Bounds().In(image.Rect(0, 0, screen.Bounds().Dx(), screen.Bounds().Dy())), "%v", capture.Image.Bounds())
	got := capture.Image.RGBAAt(at.X, at.Y)
	assert.True(t, isColor(got, magenta), "the capture shows the target where the cover is: %v", got)
	for y := capture.Image.Bounds().Min.Y; y < capture.Image.Bounds().Max.Y; y += 10 {
		for x := capture.Image.Bounds().Min.X; x < capture.Image.Bounds().Max.X; x += 10 {
			require.False(t, isColor(capture.Image.RGBAAt(x, y), lime), "the cover shows at %d,%d", x, y)
		}
	}
}

// The list a combo box opens is a window of its own, and a capture of the
// application's windows shows it with the window it belongs to.
func TestWindowsCaptureShowsAComboBoxList(t *testing.T) {
	driver := e2eDesktop(t)
	els := e2eElements(t)
	window := elementsWindow(t, driver, els)

	combo, err := els.Find(Selector{Role: RoleComboBox, ID: "methodBox"})
	require.NoError(t, err)
	require.Len(t, combo, 1)
	open, err := els.Find(Selector{Role: RoleButton, In: &Selector{Role: RoleComboBox, Name: "支払方法"}})
	require.NoError(t, err)
	require.Len(t, open, 1, "%+v", open)
	require.NoError(t, els.Apply(open[0], PatternInvoke, ""))
	t.Cleanup(func() { _ = driver.PressKeys(t.Context(), []Key{KeyEscape}, 1) })
	below := image.Pt(combo[0].Bounds.Min.X+20, combo[0].Bounds.Max.Y+12)
	require.Eventually(t, func() bool {
		item, err := els.At(below.X, below.Y)
		return err == nil && item.Role == RoleListItem
	}, 3*time.Second, 100*time.Millisecond, "the list never opened")

	// UI Automation can see a list item before Windows has painted the
	// popup. Wait for its picture as well, as colorWindow does for a window.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		capture, err := driver.CaptureApps([]string{window.App})
		if !assert.NoError(c, err) {
			return
		}
		var list *WindowID
		for i, w := range capture.Windows {
			if w.Title != elementsWindowTitle && below.In(w.Bounds) {
				list = &capture.Windows[i]
			}
		}
		if !assert.NotNil(c, list, "the list is not among the captured windows: %s", describeWindows(capture.Windows)) {
			return
		}
		// The list's items are drawn on a light background, so most of its
		// place is not the black the capture shows where no window is.
		area := list.Bounds.Intersect(capture.Image.Bounds())
		lit := 0
		for y := area.Min.Y; y < area.Max.Y; y++ {
			for x := area.Min.X; x < area.Max.X; x++ {
				if !isColor(capture.Image.RGBAAt(x, y), color.RGBA{A: 255}) {
					lit++
				}
			}
		}
		assert.Greater(c, lit, area.Dx()*area.Dy()/2, "the capture shows the list")
	}, 10*time.Second, 100*time.Millisecond)
}

func describeWindows(windows []WindowID) string {
	var out string
	for _, w := range windows {
		out += fmt.Sprintf("\n%d %q %s %v", w.Handle, w.Title, w.App, w.Bounds)
	}
	return out
}
