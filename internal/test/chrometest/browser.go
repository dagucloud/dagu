// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package chrometest

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/browserhost"
	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
)

const (
	// startLimit only guards against a browser that hangs, as no test is
	// about how fast a browser starts. The first browser on a loaded CI host
	// can take long, loading its files from a cold disk.
	startLimit = 2 * time.Minute
	// exitLimit is how long a browser asked to close has to exit before it
	// is killed.
	exitLimit = 10 * time.Second
	// removeLimit is how long the removal of a profile is retried, and
	// removeRetryInterval spaces the tries.
	removeLimit         = 10 * time.Second
	removeRetryInterval = 200 * time.Millisecond
)

// ProfileDir returns a new browser profile directory, removed when the test
// ends. Chrome's processes can keep profile files open for a moment after
// the browser exits, so the removal is retried. Call it before starting the
// browser, so the removal runs after the browser is closed.
func ProfileDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dagu-chrome-test-")
	if err != nil {
		t.Fatalf("create the browser profile: %v", err)
	}
	t.Cleanup(func() {
		deadline := time.Now().Add(removeLimit)
		for {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("remove the browser profile: %v\n%s", err, profileHolders(dir))
				return
			}
			time.Sleep(removeRetryInterval)
		}
	})
	return dir
}

// Browser is a headless Chrome a test started.
type Browser struct {
	// URL is where the browser answers on DevTools.
	URL string
	// Profile is the browser's profile directory.
	Profile string
	// Ended is closed once the browser process has exited.
	Ended <-chan struct{}

	proc *cmdutil.ManagedProcess
}

// Start starts the Chrome at path without a window on profile, with args
// after the flags every test browser takes, and returns it once it answers
// on DevTools. The browser chooses its DevTools port and writes it to the
// profile, so no other process can take the port between choosing and
// listening. When the test ends, the browser is asked to close, and killed
// only when it does not exit in time; a failed test logs what it printed.
func Start(t testing.TB, path, profile string, args ...string) *Browser {
	t.Helper()
	activePort := filepath.Join(profile, "DevToolsActivePort")
	// A profile used before still names the port of the browser that used it.
	if err := os.Remove(activePort); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove the DevTools port of the profile's last browser: %v", err)
	}
	flags := []string{"--headless", "--no-sandbox", "--no-first-run", "--no-default-browser-check",
		"--remote-debugging-port=0", "--user-data-dir=" + profile}
	cmd := exec.Command(path, append(flags, args...)...) //nolint:gosec // the test's Chrome
	out := &output{}
	cmd.Stdout, cmd.Stderr = out, out
	// On Windows the browser runs in a job object, so the processes it starts
	// end with the job.
	proc, err := cmdutil.StartManagedProcess(cmd)
	if err != nil {
		t.Fatalf("start the browser: %v", err)
	}
	ended := make(chan struct{})
	var endState *os.ProcessState
	go func() {
		endState, _ = cmd.Process.Wait()
		close(ended)
	}()
	b := &Browser{Profile: profile, Ended: ended, proc: proc}
	t.Cleanup(func() {
		b.end()
		// The browser has exited, so what it printed is complete.
		if t.Failed() {
			t.Logf("the browser printed:\n%s", out)
		}
	})
	b.URL = waitForDevTools(t, activePort, out, ended, func() *os.ProcessState { return endState })
	return b
}

// end asks the browser to close and waits for it, killing it only when it
// does not exit in time or never answered on DevTools. Closing ends every
// process the browser started, which killing it alone would leave running;
// on macOS that includes the copy of itself it runs from. On Windows a
// helper can still outlive the browser and keep the profile's files open,
// so releasing the browser's job then ends it.
func (b *Browser) end() {
	defer func() { _ = b.proc.Release() }()
	if b.URL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), exitLimit)
		defer cancel()
		_ = browserhost.CloseBrowser(ctx, b.URL)
		select {
		case <-b.Ended:
			return
		case <-ctx.Done():
		}
	}
	_ = b.proc.Command().Process.Kill()
	<-b.Ended
}

// waitForDevTools returns the address where the browser answers on DevTools.
// A browser that ended never will, so the wait stops at once. Chrome prints
// nothing on Windows, so a failure says how far the browser came.
func waitForDevTools(t testing.TB, activePort string, out *output, ended <-chan struct{}, endState func() *os.ProcessState) string {
	t.Helper()
	limit := time.After(startLimit)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		data, err := os.ReadFile(activePort) //nolint:gosec // the test's own profile
		port, _, _ := strings.Cut(string(data), "\n")
		if err == nil && port != "" {
			address := "http://127.0.0.1:" + port
			if err = browserhost.Probe(t.Context(), address); err == nil {
				return address
			}
		}
		select {
		case <-ended:
			t.Fatalf("the browser ended before it answered on DevTools (%v); last check: %v; it printed:\n%s", endState(), err, out)
		case <-limit:
			t.Fatalf("the browser did not answer on DevTools in %v; last check: %v; it printed:\n%s", startLimit, err, out)
		case <-tick.C:
		}
	}
}

// output keeps what a browser prints.
type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}
