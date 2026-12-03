// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package browser

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	stagehand "github.com/browserbase/stagehand/packages/sdk-go/v4"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/test/chrometest"
)

// Temporary diagnostic: traces each stage of ending a started browser and
// when the runtime's close returns after the browser has exited.
func TestDiagStartedBrowserEnd(t *testing.T) {
	t.Parallel()
	chrometest.Require(t)
	var mu sync.Mutex
	var durations []string
	t.Cleanup(func() { t.Logf("durations: %s", strings.Join(durations, " ")) })
	for w := range 6 {
		t.Run(fmt.Sprintf("worker%d", w), func(t *testing.T) {
			t.Parallel()
			for i := range 20 {
				t.Run(fmt.Sprintf("run%d", i), func(t *testing.T) {
					d := diagEnd(t)
					mu.Lock()
					durations = append(durations, fmt.Sprintf("%.1f", d.Seconds()))
					mu.Unlock()
				})
			}
		})
	}
	t.Error("diagnostic")
}

func diagEnd(t *testing.T) time.Duration {
	ctx := t.Context()
	profile := chrometest.ProfileDir(t)
	var port int
	var launched *stagehand.Browser
	require.NoError(t, withStartupSlot(func() (err error) {
		launched, err = onFreePort(func(free int) (*stagehand.Browser, error) {
			port = free
			browser, err := stagehand.LaunchLocalBrowser(ctx, &stagehand.LocalBrowserLaunchOptions{
				ExecutablePath:  chrometest.Path(),
				Headless:        true,
				Port:            free,
				UserDataDir:     profile,
				ChromiumSandbox: new(false),
			})
			return browser, markPortTaken(err, free)
		})
		return err
	}))
	cdpURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	var mu sync.Mutex
	var lines []string
	start := time.Now()
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf("%6.2fs ", time.Since(start).Seconds())+fmt.Sprintf(format, args...))
	}
	pid, err := browserhost.BrowserProcessID(ctx, cdpURL)
	startedAt, _ := procutil.StartTime(pid)
	logf("pid %d startedAt %d err %v", pid, startedAt, err)
	tree := recordBrowserProcessTree(pid, startedAt)
	require.NotNil(t, tree)
	defer tree.release()
	logf("tree: %s", tree.describeRunning())
	logf("askToExit: %v", askToExit(ctx, cdpURL))
	last := ""
	browserGone := false
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) && !tree.exited() {
		if !browserGone && !tree.browserRunning() {
			browserGone = true
			logf("browser exited; runtime close starts with %s", tree.describeRunning())
			go func() {
				closeCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				logf("runtime close started after browser exit returned: %v", launched.Close(closeCtx))
			}()
		}
		if running := tree.describeRunning(); running != last {
			last = running
			logf("running: %s (tearingDown %v) children now %v", running, tree.tearingDown(), childProcesses()[pid])
		}
		time.Sleep(50 * time.Millisecond)
	}
	logf("tree exited %v", tree.exited())
	closeCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	err = closeBrowser(closeCtx, pid, startedAt, func(ctx context.Context) error {
		err := launched.Close(ctx)
		logf("runtime close returned: %v", err)
		return err
	})
	logf("closeBrowser: %v; still running: %s", err, tree.describeRunning())
	mu.Lock()
	defer mu.Unlock()
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Errorf("slow end %s:\n%s", elapsed, strings.Join(lines, "\n"))
	}
	return time.Since(start)
}
