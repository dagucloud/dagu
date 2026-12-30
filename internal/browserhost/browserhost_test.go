// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package browserhost_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v3/internal/test/nettest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hungBrowserEnv makes the test binary run as a browser process that keeps
// running after Browser.close, and print its DevTools URL.
const hungBrowserEnv = "BROWSERHOST_TEST_HUNG_BROWSER"

// hungBrowserLifetime bounds a helper browser process the test failed to end.
const hungBrowserLifetime = time.Minute

func TestMain(m *testing.M) {
	if os.Getenv(hungBrowserEnv) != "" {
		fake := &fakeBrowser{hung: true}
		fake.start()
		fmt.Println(fake.server.URL)
		time.Sleep(hungBrowserLifetime)
		return
	}
	os.Exit(m.Run())
}

// fakeBrowser serves the subset of the DevTools protocol the package uses.
// Like Chrome, it stops accepting connections after Browser.close unless it
// is hung.
type fakeBrowser struct {
	server      *httptest.Server
	extensions  []browserhost.Extension
	commandLine string
	id          string
	hung        bool
	// hangup closes the connection after each command, as a browser that
	// drops idle DevTools connections does.
	hangup bool
	// silent leaves commands unanswered, as a browser that stopped
	// answering DevTools does.
	silent      bool
	mu          sync.Mutex
	methods     []string
	connections int
	open        int
	versions    int
}

var fakeBrowserIDs atomic.Int64

func newFakeBrowser(t *testing.T, extensions ...browserhost.Extension) *fakeBrowser {
	t.Helper()
	fake := &fakeBrowser{extensions: extensions}
	fake.start()
	t.Cleanup(fake.server.Close)
	return fake
}

func newHungBrowser(t *testing.T) *fakeBrowser {
	t.Helper()
	fake := &fakeBrowser{hung: true}
	fake.start()
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeBrowser) start() {
	if f.id == "" {
		f.id = fmt.Sprintf("test-%d", fakeBrowserIDs.Add(1))
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
}

func (f *fakeBrowser) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/json/version" {
		f.mu.Lock()
		f.versions++
		f.mu.Unlock()
		wsURL := "ws" + strings.TrimPrefix(f.server.URL, "http") + "/devtools/browser/" + f.id
		_ = json.NewEncoder(w).Encode(map[string]string{"webSocketDebuggerUrl": wsURL, "Browser": fakeProduct, "User-Agent": fakeUserAgent})
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	f.mu.Lock()
	f.connections++
	f.open++
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.open--
		f.mu.Unlock()
	}()
	for {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var request struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(data, &request)
		f.mu.Lock()
		f.methods = append(f.methods, request.Method)
		f.mu.Unlock()
		if f.silent {
			continue
		}
		result := map[string]any{}
		switch request.Method {
		case "Extensions.getExtensions":
			result["extensions"] = f.extensions
		case "SystemInfo.getInfo":
			result["commandLine"] = f.commandLine
		}
		response, _ := json.Marshal(map[string]any{"id": request.ID, "result": result})
		_ = conn.Write(r.Context(), websocket.MessageText, response)
		if f.hangup {
			return
		}
		if request.Method == "Browser.close" {
			if !f.hung {
				// Close waits for this handler to return.
				go f.server.Close()
			}
			return
		}
	}
}

func (f *fakeBrowser) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

func (f *fakeBrowser) connectionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connections
}

func (f *fakeBrowser) openConnections() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

func (f *fakeBrowser) versionRequests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.versions
}

// fakeProduct and fakeUserAgent are what a fakeBrowser says about itself.
const (
	fakeProduct   = "Chrome/155.0.8059.80"
	fakeUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/155.0.0.0 Safari/537.36"
)

// unreachableURL is a DevTools URL that refuses connections.
const unreachableURL = "http://" + nettest.RefusedAddr

func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()

	store := browserhost.NewStore(t.TempDir())
	record := browserhost.Record{
		ID:       browserhost.StepKey(host.Run{DAGRunID: "run-1"}, "", "login").ID,
		DAGRunID: "run-1",
		StepName: "login",
		State:    browserhost.StateDetached,
		CDPURL:   "http://127.0.0.1:9222",
		Cursor:   3,
		Outputs:  map[string]any{"total": 12.5},
	}
	require.NoError(t, store.Save(record))

	loaded, err := store.Load(record.ID)
	require.NoError(t, err)
	assert.Equal(t, record, loaded)

	listed, err := store.List()
	require.NoError(t, err)
	assert.Equal(t, []browserhost.Record{record}, listed)

	require.NoError(t, store.Delete(record.ID))
	_, err = store.Load(record.ID)
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.NoError(t, store.Delete(record.ID), "deleting a missing record is not an error")
}

// A step and a shared browser each belong to one run, even when the
// caller chose the same run ID for all of them.
func TestRecordScope(t *testing.T) {
	t.Parallel()

	store := browserhost.NewStore(t.TempDir())
	for _, record := range []browserhost.Record{
		{DAGName: "orders"},
		{DAGName: "returns"},
		{DAGName: "orders", Namespace: "ops"},
		{DAGName: "orders", Namespace: "ops", Library: true},
	} {
		record.DAGRunID, record.StepName = "run-1", "shop"
		run := host.Run{DAGRunID: record.DAGRunID, DAGName: record.DAGName, Namespace: record.Namespace, Library: record.Library}
		record.ID = browserhost.StepKey(run, "", record.StepName).ID
		require.NoError(t, store.Save(record))
		record.ID = browserhost.SharedKey(run, "shop").ID
		require.NoError(t, store.Save(record))
	}
	records, err := store.List()
	require.NoError(t, err)
	assert.Len(t, records, 8)
}

func TestLegacyWorker(t *testing.T) {
	t.Parallel()

	store := browserhost.NewStore(t.TempDir())
	run := host.Run{Namespace: "ops", DAGName: "orders", DAGRunID: "run-1"}
	key := browserhost.StepKey(run, "", "login")
	record := browserhost.Record{
		ID: host.RecordID("run-1", "", "login"), DAGName: "orders", DAGRunID: "run-1", StepName: "login",
		State: browserhost.StateDetached, Deadline: time.Now().UTC().Add(time.Hour),
	}
	require.NoError(t, store.Save(record))
	for _, expiry := range []string{"", record.Deadline.Add(time.Nanosecond).Format(time.RFC3339Nano)} {
		_, err := key.Load(store, expiry)
		assert.ErrorIs(t, err, os.ErrNotExist, expiry)
	}
	require.NoError(t, key.Release(t.Context(), store))
	_, err := store.Load(record.ID)
	require.NoError(t, err)
	got, err := key.Load(store, record.Deadline.Format(time.RFC3339Nano))
	require.NoError(t, err)
	assert.Equal(t, record.ID, got.ID)
}

func TestNamespaceAlias(t *testing.T) {
	t.Parallel()

	store := browserhost.NewStore(t.TempDir())
	old := host.Run{Namespace: "@namespace-ops-id", DAGName: "orders", DAGRunID: "run-1"}
	run := old
	run.Namespace, run.NamespaceAlias = "ops", old.Namespace
	for _, key := range []func(host.Run) browserhost.Key{
		func(r host.Run) browserhost.Key { return browserhost.StepKey(r, "item", "login") },
		func(r host.Run) browserhost.Key { return browserhost.SharedKey(r, "shop") },
	} {
		record := browserhost.Record{ID: key(old).ID, Namespace: old.Namespace, DAGName: old.DAGName, DAGRunID: old.DAGRunID, StepName: "login"}
		require.NoError(t, store.Save(record))
		other := run
		other.Namespace, other.NamespaceAlias = "billing", "@namespace-billing-id"
		require.NoError(t, key(other).Release(t.Context(), store))
		_, err := key(other).Load(store, "")
		assert.ErrorIs(t, err, os.ErrNotExist)
		got, err := key(run).Load(store, "")
		assert.NoError(t, err)
		assert.Equal(t, record.ID, got.ID)

		record.ID, record.Namespace = key(run).ID, run.Namespace
		require.NoError(t, store.Save(record))
		got, err = key(run).Load(store, "")
		require.NoError(t, err)
		assert.Equal(t, record.ID, got.ID)
		require.NoError(t, key(run).Release(t.Context(), store))
		records, err := store.List()
		require.NoError(t, err)
		assert.Empty(t, records)
	}
}

func TestWaitingChild(t *testing.T) {
	t.Parallel()

	root := host.Run{Namespace: "ops", NamespaceAlias: "@namespace-ops-id", DAGName: "batch", DAGRunID: "root"}
	now := time.Now()
	for _, tc := range []struct {
		name                 string
		rootName, rootID, ns string
		legacy, want         bool
	}{
		{"Owned", "batch", "root", "OPS", false, true},
		{"Alias", "batch", "root", "@namespace-ops-id", false, true},
		{"OtherID", "batch", "root", "@namespace-other-id", false, false},
		{"OtherRoot", "batch", "other", "ops", false, false},
		{"OtherDAG", "other", "root", "ops", false, false},
		{"OtherNamespace", "batch", "root", "other", false, false},
		{"Default", "batch", "root", "", false, false},
		{"Rootless", "", "", "", false, false},
		{"OldWorker", "batch", "root", "", true, true},
		{"Legacy", "", "", "", true, true},
		{"PartialRoot", "", "root", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := browserhost.NewStore(t.TempDir())
			child := host.Run{Namespace: tc.ns, DAGName: "orders", DAGRunID: "child"}
			id := browserhost.StepKey(child, "", "login").ID
			if tc.legacy {
				id = host.RecordID(child.DAGRunID, "", "login")
			}
			record := browserhost.Record{
				ID: id, DAGName: child.DAGName, DAGRunID: child.DAGRunID, Namespace: tc.ns, StepName: "login",
				RootDAGName: tc.rootName, RootDAGRunID: tc.rootID, State: browserhost.StateDetached, Deadline: now.Add(time.Hour),
			}
			require.NoError(t, store.Save(record))
			lookup := func(want bool) {
				t.Helper()
				got, err := store.WaitingChild(root, child.DAGRunID, "login", now)
				if want {
					require.NoError(t, err)
					assert.Equal(t, id, got.ID)
				} else {
					require.ErrorIs(t, err, os.ErrNotExist)
				}
			}
			lookup(tc.want)
			record.State = browserhost.StateRunning
			require.NoError(t, store.Save(record))
			lookup(false)
			record.State, record.Deadline = browserhost.StateDetached, now
			require.NoError(t, store.Save(record))
			lookup(false)
		})
	}
}

func TestStoreKeepsRecordsPrivate(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}

	dir := t.TempDir()
	store := browserhost.NewStore(dir)
	record := browserhost.Record{ID: "private"}
	require.NoError(t, store.Save(record))

	info, err := os.Stat(filepath.Join(dir, "sessions", "private.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestStagehandExtension(t *testing.T) {
	t.Parallel()

	fake := newFakeBrowser(t,
		browserhost.Extension{ID: "other", Name: "Other", Path: "/x", Enabled: true},
		browserhost.Extension{ID: "disabled", Name: browserhost.StagehandExtensionName, Path: "/y", Enabled: false},
		browserhost.Extension{ID: "runtime", Name: browserhost.StagehandExtensionName, Path: "/z", Enabled: true},
	)
	extension, err := browserhost.StagehandExtension(context.Background(), fake.server.URL)
	require.NoError(t, err)
	assert.Equal(t, "runtime", extension.ID)
	assert.Equal(t, "/z", extension.Path)

	empty := newFakeBrowser(t)
	_, err = browserhost.StagehandExtension(context.Background(), empty.server.URL)
	assert.ErrorIs(t, err, browserhost.ErrExtensionNotFound)
}

func TestCallsReuseOneConnection(t *testing.T) {
	t.Parallel()

	fake := newFakeBrowser(t,
		browserhost.Extension{ID: "runtime", Name: browserhost.StagehandExtensionName, Path: "/z", Enabled: true},
	)
	for range 3 {
		_, err := browserhost.StagehandExtension(context.Background(), fake.server.URL)
		require.NoError(t, err)
	}
	_, err := browserhost.UsesProfile(context.Background(), fake.server.URL, "/profile")
	require.NoError(t, err)
	require.NoError(t, browserhost.DenyDownloads(context.Background(), fake.server.URL))
	assert.Equal(t, 1, fake.connectionCount())
}

func TestCallsReconnectAfterTheBrowserClosesTheConnection(t *testing.T) {
	t.Parallel()

	fake := newFakeBrowser(t,
		browserhost.Extension{ID: "runtime", Name: browserhost.StagehandExtensionName, Path: "/z", Enabled: true},
	)
	fake.hangup = true
	for range 2 {
		_, err := browserhost.StagehandExtension(context.Background(), fake.server.URL)
		require.NoError(t, err)
	}
	assert.Equal(t, 2, fake.connectionCount())
}

// A call waiting for a shared connection stops when its own context ends,
// even though the command holding the connection never answers.
func TestQueuedCallStopsWhenItsContextEnds(t *testing.T) {
	t.Parallel()

	fake := newFakeBrowser(t)
	fake.silent = true

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	defer cancelFirst()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_, _ = browserhost.StagehandExtension(firstCtx, fake.server.URL)
	}()
	require.Eventually(t, func() bool {
		return len(fake.calls()) == 1
	}, time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	queued := make(chan error, 1)
	go func() {
		_, err := browserhost.StagehandExtension(ctx, fake.server.URL)
		queued <- err
	}()
	// A second version request means the call has passed dial setup and is
	// about to wait for the connection.
	require.Eventually(t, func() bool {
		return fake.versionRequests() == 2
	}, time.Second, 10*time.Millisecond)
	cancel()

	select {
	case err := <-queued:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("queued call ignored its context")
	}

	cancelFirst()
	<-firstDone
}

func TestConcurrentCallsShareOneConnection(t *testing.T) {
	t.Parallel()

	fake := newFakeBrowser(t,
		browserhost.Extension{ID: "runtime", Name: browserhost.StagehandExtensionName, Path: "/z", Enabled: true},
	)
	const calls = 8
	errs := make(chan error, calls)
	var wg sync.WaitGroup
	for range calls {
		wg.Go(func() {
			_, err := browserhost.StagehandExtension(context.Background(), fake.server.URL)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 1, fake.connectionCount())
}

// A connection left idle past the timeout closes, and the next call opens a
// new one. The test shortens the timeout of every call, so it does not run in
// parallel.
func TestIdleConnectionCloses(t *testing.T) {
	browserhost.SetConnIdleTimeout(t, 50*time.Millisecond)

	fake := newFakeBrowser(t,
		browserhost.Extension{ID: "runtime", Name: browserhost.StagehandExtensionName, Path: "/z", Enabled: true},
	)
	_, err := browserhost.StagehandExtension(context.Background(), fake.server.URL)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return fake.openConnections() == 0
	}, 5*time.Second, 10*time.Millisecond)

	_, err = browserhost.StagehandExtension(context.Background(), fake.server.URL)
	require.NoError(t, err)
	assert.Equal(t, 2, fake.connectionCount())
}

func TestProbeAndClose(t *testing.T) {
	t.Parallel()

	fake := newFakeBrowser(t)
	require.NoError(t, browserhost.Probe(context.Background(), fake.server.URL))
	// CloseBrowser returns nil only after the browser stops accepting connections.
	require.NoError(t, browserhost.CloseBrowser(context.Background(), fake.server.URL))
	assert.Equal(t, []string{"Browser.close"}, fake.calls())

	assert.ErrorIs(t, browserhost.Probe(context.Background(), unreachableURL), browserhost.ErrUnreachable)
	assert.NoError(t, browserhost.CloseBrowser(context.Background(), unreachableURL), "an unreachable browser is already closed")
}

func TestBrowserID(t *testing.T) {
	t.Parallel()

	first, second := newFakeBrowser(t), newFakeBrowser(t)
	id, err := browserhost.BrowserID(context.Background(), first.server.URL)
	require.NoError(t, err)
	again, err := browserhost.BrowserID(context.Background(), first.server.URL)
	require.NoError(t, err)
	assert.Equal(t, id, again)
	other, err := browserhost.BrowserID(context.Background(), second.server.URL)
	require.NoError(t, err)
	assert.NotEqual(t, id, other)

	_, err = browserhost.BrowserID(context.Background(), unreachableURL)
	assert.ErrorIs(t, err, browserhost.ErrUnreachable)
}

func TestBrowserVersion(t *testing.T) {
	t.Parallel()

	version, err := browserhost.BrowserVersion(context.Background(), newFakeBrowser(t).server.URL)
	require.NoError(t, err)
	assert.Equal(t, browserhost.Version{Product: fakeProduct, UserAgent: fakeUserAgent}, version)

	_, err = browserhost.BrowserVersion(context.Background(), unreachableURL)
	assert.ErrorIs(t, err, browserhost.ErrUnreachable)
}

func TestUsesProfile(t *testing.T) {
	t.Parallel()

	// The command line is set before the server starts serving it.
	// On Windows, Chromium quotes a switch value with backslashes in it.
	fake := &fakeBrowser{commandLine: `chrome --remote-debugging-port=9222 --user-data-dir=/tmp/profile-1 about:blank "--user-data-dir=C:\Temp\my profile" --user-data-dir="C:\Users\me\Temp\dagu-browser-probe-1" --user-data-dir="D:\profiles\\"`}
	fake.start()
	t.Cleanup(fake.server.Close)
	for dir, want := range map[string]bool{
		"/tmp/profile-1":                        true,
		`C:\Temp\my profile`:                    true,
		`C:\Users\me\Temp\dagu-browser-probe-1`: true,
		`C:\Users\me\Temp\dagu-browser-probe-`:  false,
		`D:\profiles\`:                          true,
		"/tmp/profile":                          false,
		"/tmp/profile-2":                        false,
	} {
		got, err := browserhost.UsesProfile(context.Background(), fake.server.URL, dir)
		require.NoError(t, err)
		assert.Equal(t, want, got, dir)
	}

	_, err := browserhost.UsesProfile(context.Background(), unreachableURL, "/tmp/profile-1")
	assert.ErrorIs(t, err, browserhost.ErrUnreachable)
}

// Sweep keeps sessions a step can still use and releases every other one.
func TestSweep(t *testing.T) {
	t.Parallel()

	now := time.Now()
	startedAt, _ := procutil.StartTime(os.Getpid())
	resumable := func(_ context.Context, record browserhost.Record) bool {
		return record.StepName != "cancelled"
	}

	for _, tc := range []struct {
		name   string
		record browserhost.Record
		kept   bool
	}{
		{
			name:   "running with live owner",
			record: browserhost.Record{State: browserhost.StateRunning, OwnerPID: os.Getpid(), OwnerStartedAt: startedAt},
			kept:   true,
		},
		{
			name:   "running with dead owner",
			record: browserhost.Record{State: browserhost.StateRunning, OwnerPID: 1 << 30},
		},
		{
			name:   "detached before deadline",
			record: browserhost.Record{State: browserhost.StateDetached, Deadline: now.Add(time.Hour)},
			kept:   true,
		},
		{
			name:   "detached past deadline",
			record: browserhost.Record{State: browserhost.StateDetached, Deadline: now.Add(-time.Minute)},
		},
		{
			name:   "detached for a step that cannot resume",
			record: browserhost.Record{State: browserhost.StateDetached, Deadline: now.Add(time.Hour), StepName: "cancelled"},
		},
		{
			name:   "running with a live write gate",
			record: browserhost.Record{State: browserhost.StateRunning, OwnerPID: os.Getpid(), OwnerStartedAt: startedAt, WriteGatePID: os.Getpid(), WriteGateStartedAt: startedAt},
			kept:   true,
		},
		{
			name:   "running after its write gate died",
			record: browserhost.Record{State: browserhost.StateRunning, OwnerPID: os.Getpid(), OwnerStartedAt: startedAt, WriteGatePID: 1 << 30},
		},
		{
			name:   "detached after its write gate died",
			record: browserhost.Record{State: browserhost.StateDetached, Deadline: now.Add(time.Hour), WriteGatePID: 1 << 30},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := newFakeBrowser(t)
			store := browserhost.NewStore(t.TempDir())
			extensionDir := t.TempDir()
			userDataDir := t.TempDir()
			record := tc.record
			record.ID = "session"
			record.CDPURL = fake.server.URL
			record.ExtensionDir = extensionDir
			record.UserDataDir = userDataDir
			record.OwnsUserDataDir = true
			require.NoError(t, store.Save(record))

			require.NoError(t, browserhost.Sweep(context.Background(), store, now, resumable))

			_, err := store.Load(record.ID)
			if tc.kept {
				require.NoError(t, err)
				assert.Empty(t, fake.calls())
				assert.DirExists(t, userDataDir)
				return
			}
			assert.ErrorIs(t, err, os.ErrNotExist)
			assert.Equal(t, []string{"Browser.close"}, fake.calls())
			assert.NoDirExists(t, extensionDir)
			assert.NoDirExists(t, userDataDir)
		})
	}
}

// A sweep closes the browser of a browser session nothing will use again,
// keeping the session's history for a day, and removes the history after
// that day. A session one of its commands holds is left alone.
func TestSweepSessions(t *testing.T) {
	t.Parallel()

	now := time.Now()
	startedAt, _ := procutil.StartTime(os.Getpid())
	history := json.RawMessage(`{"ops":[{"kind":"act"}]}`)

	for _, tc := range []struct {
		name   string
		record browserhost.Record
		// held makes a command hold the session while the sweep runs.
		held bool
		want string // kept, ended, or purged
	}{
		{name: "idle before its deadline", record: browserhost.Record{State: browserhost.StateInteractive, Deadline: now.Add(time.Minute)}, want: "kept"},
		{name: "idle past its deadline", record: browserhost.Record{State: browserhost.StateInteractive, Deadline: now.Add(-time.Second)}, want: "ended"},
		{name: "idle past its deadline while a command holds it", record: browserhost.Record{State: browserhost.StateInteractive, Deadline: now.Add(-time.Second)}, held: true, want: "kept"},
		{name: "running with a live command", record: browserhost.Record{State: browserhost.StateRunning, OwnerPID: os.Getpid(), OwnerStartedAt: startedAt}, want: "kept"},
		{name: "running after its command died", record: browserhost.Record{State: browserhost.StateRunning, OwnerPID: 1 << 30}, want: "ended"},
		{name: "idle after its write gate died", record: browserhost.Record{State: browserhost.StateInteractive, Deadline: now.Add(time.Minute), WriteGatePID: 1 << 30}, want: "ended"},
		{name: "ended within its retention", record: browserhost.Record{State: browserhost.StateEnded, Deadline: now.Add(time.Hour)}, want: "kept"},
		{name: "ended past its retention", record: browserhost.Record{State: browserhost.StateEnded, Deadline: now.Add(-time.Second)}, want: "purged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := newFakeBrowser(t)
			browserDir := t.TempDir()
			store := browserhost.NewInteractiveStore(browserDir)
			record := tc.record
			record.ID = "ab2cd3ef4g"
			record.Interactive = history
			if record.State != browserhost.StateEnded {
				record.CDPURL = fake.server.URL
				record.ExtensionDir = t.TempDir()
				record.UserDataDir = t.TempDir()
				record.OwnsUserDataDir = true
				record.WorkDir = store.WorkDir(record.ID)
				require.NoError(t, os.MkdirAll(record.WorkDir, 0o700))
			}
			require.NoError(t, store.Save(record))
			if tc.held {
				lock := store.SessionLock(record.ID)
				require.NoError(t, lock.TryLock())
				t.Cleanup(func() { _ = lock.Unlock() })
			}

			require.NoError(t, browserhost.SweepAll(context.Background(), browserDir, now, nil))

			current, err := store.Load(record.ID)
			switch tc.want {
			case "kept":
				require.NoError(t, err)
				assert.Equal(t, record.State, current.State)
				assert.Empty(t, fake.calls())
			case "ended":
				require.NoError(t, err)
				assert.Equal(t, browserhost.StateEnded, current.State)
				assert.WithinDuration(t, now.Add(browserhost.SessionRetention), current.Deadline, time.Second)
				assert.JSONEq(t, string(history), string(current.Interactive), "the history outlives the browser")
				assert.Empty(t, current.CDPURL)
				assert.Equal(t, []string{"Browser.close"}, fake.calls())
				assert.NoDirExists(t, record.ExtensionDir)
				assert.NoDirExists(t, record.UserDataDir)
				assert.NoDirExists(t, record.WorkDir)
			case "purged":
				assert.ErrorIs(t, err, os.ErrNotExist)
				assert.NoDirExists(t, store.WorkDir(record.ID))
				assert.NoDirExists(t, filepath.Join(browserDir, "interactive", record.ID+".lock"))
			}
		})
	}
}

// One sweep covers the browsers steps keep and the browser sessions.
func TestSweepAllCoversStepsAndSessions(t *testing.T) {
	t.Parallel()

	now := time.Now()
	browserDir := t.TempDir()
	stepBrowser, sessionBrowser := newFakeBrowser(t), newFakeBrowser(t)
	steps, sessions := browserhost.NewStore(browserDir), browserhost.NewInteractiveStore(browserDir)
	require.NoError(t, steps.Save(browserhost.Record{ID: "step", State: browserhost.StateDetached, Deadline: now.Add(-time.Second), CDPURL: stepBrowser.server.URL}))
	require.NoError(t, sessions.Save(browserhost.Record{ID: "session", State: browserhost.StateInteractive, Deadline: now.Add(-time.Second), CDPURL: sessionBrowser.server.URL}))

	require.NoError(t, browserhost.SweepAll(context.Background(), browserDir, now, nil))

	_, err := steps.Load("step")
	assert.ErrorIs(t, err, os.ErrNotExist)
	ended, err := sessions.Load("session")
	require.NoError(t, err)
	assert.Equal(t, browserhost.StateEnded, ended.State)
	assert.Equal(t, []string{"Browser.close"}, stepBrowser.calls())
	assert.Equal(t, []string{"Browser.close"}, sessionBrowser.calls())
}

// Releasing a browser session removes the files it owns with its record.
func TestReleaseRemovesSessionFiles(t *testing.T) {
	t.Parallel()

	store := browserhost.NewInteractiveStore(t.TempDir())
	workDir := store.WorkDir("session")
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "screenshots"), 0o700))
	record := browserhost.Record{ID: "session", State: browserhost.StateInteractive, CDPURL: newFakeBrowser(t).server.URL, WorkDir: workDir}
	require.NoError(t, store.Save(record))

	require.NoError(t, browserhost.Release(context.Background(), store, record))

	_, err := store.Load("session")
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.NoDirExists(t, workDir)
}

// A browser that keeps running after Browser.close keeps its record and
// files, so a later sweep can try again.
func TestReleaseKeepsHungBrowser(t *testing.T) {
	t.Parallel()

	fake := newHungBrowser(t)
	store := browserhost.NewStore(t.TempDir())
	record := ownedRecord(t, fake.server.URL)
	require.NoError(t, store.Save(record))

	assert.Error(t, browserhost.Release(context.Background(), store, record))

	_, err := store.Load(record.ID)
	require.NoError(t, err)
	assert.DirExists(t, record.ExtensionDir)
	assert.DirExists(t, record.UserDataDir)
}

// A browser process that ignores Browser.close is ended through its recorded
// process ID, but only while that ID still belongs to the same process.
func TestReleaseEndsHungBrowserProcess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		startDelta int64
		released   bool
	}{
		{name: "same process", released: true},
		{name: "reused process ID", startDelta: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pid, cdpURL, exited := startHungBrowserProcess(t)
			startedAt, ok := procutil.StartTime(pid)
			require.True(t, ok)
			store := browserhost.NewStore(t.TempDir())
			record := ownedRecord(t, cdpURL)
			record.BrowserPID = pid
			record.BrowserStartedAt = startedAt + tc.startDelta
			require.NoError(t, store.Save(record))

			err := browserhost.Release(context.Background(), store, record)

			_, loadErr := store.Load(record.ID)
			if !tc.released {
				assert.Error(t, err)
				require.NoError(t, loadErr)
				assert.NoError(t, browserhost.Probe(context.Background(), cdpURL), "the process keeps running")
				return
			}
			require.NoError(t, err)
			assert.ErrorIs(t, loadErr, os.ErrNotExist)
			assert.NoDirExists(t, record.UserDataDir)
			select {
			case <-exited:
			case <-time.After(10 * time.Second):
				t.Fatal("browser process did not exit")
			}
		})
	}
}

// ownedRecord returns a session record for the browser at cdpURL that owns
// its extension and profile directories.
func ownedRecord(t *testing.T, cdpURL string) browserhost.Record {
	t.Helper()
	return browserhost.Record{
		ID:              "session",
		State:           browserhost.StateDetached,
		CDPURL:          cdpURL,
		ExtensionDir:    t.TempDir(),
		UserDataDir:     t.TempDir(),
		OwnsUserDataDir: true,
	}
}

// startHungBrowserProcess runs a browser process that ignores Browser.close
// and returns its process ID, DevTools URL, and a channel closed on exit.
func startHungBrowserProcess(t *testing.T) (int, string, <-chan struct{}) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), hungBrowserEnv+"=1")
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	return cmd.Process.Pid, strings.TrimSpace(line), exited
}
