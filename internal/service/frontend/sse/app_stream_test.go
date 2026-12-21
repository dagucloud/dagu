// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/filenotify"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

func TestLegacySuspendFlagEvent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	legacy := filepath.Join(root, "legacy")
	require.NoError(t, os.Mkdir(legacy, 0o750))
	flag := filepath.Join(legacy, "alpha.suspend")
	require.NoError(t, os.WriteFile(flag, nil, 0o600))
	service, err := NewAppStreamService(AppStreamConfig{
		Namespace: config.NamespacePaths{
			SuspendFlagsDir:       filepath.Join(root, "suspend"),
			LegacySuspendFlagsDir: legacy,
		},
	})
	require.NoError(t, err)
	t.Cleanup(service.Shutdown)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events, unsubscribe := service.Subscribe(ctx)
	defer unsubscribe()
	require.NoError(t, os.Remove(flag))
	select {
	case event := <-events:
		assert.Equal(t, AppEventTypeDAGChanged, event.Type)
		assert.Equal(t, "suspend_flag_removed", event.Reason)
	case <-ctx.Done():
		t.Fatal("legacy flag removal did not trigger a DAG refresh")
	}
}

// A slot taken in a queue that every namespace shares refreshes the queues
// of every namespace, and so does the queue's index, which puts a run in line
// after its item is written.
func TestSharedQueueEvent(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"admitted_0a1b.json", ".queue-index.json"} {
		queueDir := filepath.Join(t.TempDir(), "queues", "shared")
		require.NoError(t, os.MkdirAll(queueDir, 0o750))
		service, err := NewAppStreamService(AppStreamConfig{SharedQueueDir: filepath.Dir(queueDir)})
		require.NoError(t, err)
		t.Cleanup(service.Shutdown)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		events, unsubscribe := service.Subscribe(ctx)
		require.NoError(t, os.WriteFile(filepath.Join(queueDir, name), []byte("{}"), 0o600))
		select {
		case event := <-events:
			assert.Equal(t, AppEventTypeSharedQueue, event.Type)
		case <-ctx.Done():
			t.Fatalf("writing %s in a shared queue did not refresh the queues", name)
		}
		unsubscribe()
		cancel()
	}
}

// Changes of several shared queues in one window merge into one event,
// since each wake reads every shared queue.
func TestSharedQueueEventsMerge(t *testing.T) {
	t.Parallel()
	service, err := NewAppStreamService(AppStreamConfig{})
	require.NoError(t, err)
	t.Cleanup(service.Shutdown)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events, unsubscribe := service.Subscribe(ctx)
	defer unsubscribe()

	service.handleSharedQueueEvent("", filepath.Join("nightly", "item_a.json"), fsnotify.Create)
	service.handleSharedQueueEvent("", filepath.Join("shared", "admitted_b.json"), fsnotify.Create)
	select {
	case event := <-events:
		assert.Equal(t, AppEventTypeSharedQueue, event.Type)
	case <-ctx.Done():
		t.Fatal("the shared queue changes raised no event")
	}
	select {
	case event := <-events:
		t.Fatalf("the changes raised a second event: %+v", event)
	case <-time.After(3 * appStreamDebounceInterval):
	}
}

// The queues every namespace shares failing to be watched cost only their
// own live updates: the other directories are still watched.
func TestUnwatchableSharedQueuesSpareOthers(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dagsDir := filepath.Join(root, "dags")
	require.NoError(t, os.MkdirAll(dagsDir, 0o750))
	// A file where the directory belongs cannot be watched.
	sharedDir := filepath.Join(root, "queues")
	require.NoError(t, os.WriteFile(sharedDir, nil, 0o600))
	service, err := NewAppStreamService(AppStreamConfig{
		Paths: config.PathsConfig{
			DAGsDir:    dagsDir,
			BaseConfig: filepath.Join(root, "base.yaml"),
		},
		SharedQueueDir: sharedDir,
	})
	require.NoError(t, err)
	t.Cleanup(service.Shutdown)

	writeBaseConfig(t, service, filepath.Join(root, "base.yaml"))
}

// Every DAG inherits the global and its workspace base config, so a write to
// either has to refresh the DAGs.
func TestBaseConfigEvent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dagsDir := filepath.Join(root, "dags")
	workspaceDir := filepath.Join(dagsDir, "workspaces", "ops")
	require.NoError(t, os.MkdirAll(workspaceDir, 0o750))
	service, err := NewAppStreamService(AppStreamConfig{
		Paths: config.PathsConfig{
			DAGsDir:    dagsDir,
			BaseConfig: filepath.Join(root, "base.yaml"),
		},
	})
	require.NoError(t, err)
	t.Cleanup(service.Shutdown)

	writeBaseConfig(t, service, filepath.Join(root, "base.yaml"))
	writeBaseConfig(t, service, filepath.Join(workspaceDir, "base.yaml"))
}

// A workspace created after the service starts refreshes the DAGs with its
// base config, also when the workspaces directory did not exist yet.
func TestBaseConfigEventForNewWorkspace(t *testing.T) {
	t.Parallel()
	dagsDir := filepath.Join(t.TempDir(), "dags")
	service, err := NewAppStreamService(AppStreamConfig{
		Paths: config.PathsConfig{DAGsDir: dagsDir},
	})
	require.NoError(t, err)
	t.Cleanup(service.Shutdown)

	writeBaseConfig(t, service, workspace.BaseConfigPath(dagsDir, "ops"))
	writeBaseConfig(t, service, workspace.BaseConfigPath(dagsDir, "dev"))
}

// A global base config whose directory chain does not exist at startup
// refreshes the DAGs once the chain and the file appear.
func TestBaseConfigEventForMissingDirs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	baseConfig := filepath.Join(root, "config", "dagu", "base.yaml")
	service, err := NewAppStreamService(AppStreamConfig{
		Paths: config.PathsConfig{
			DAGsDir:    filepath.Join(root, "dags"),
			BaseConfig: baseConfig,
		},
	})
	require.NoError(t, err)
	t.Cleanup(service.Shutdown)

	writeBaseConfig(t, service, baseConfig)
}

// writeBaseConfig writes a base config, with its missing directories, and
// waits for the DAG refresh that the write raises.
func writeBaseConfig(t *testing.T, service *AppStreamService, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	events, unsubscribe := service.Subscribe(ctx)
	defer unsubscribe()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("env:\n  - A: 1\n"), 0o600))
	for {
		select {
		case event, ok := <-events:
			require.True(t, ok, "the subscription closed")
			if event.Type == AppEventTypeDAGChanged && strings.HasPrefix(event.Reason, "base_config_") {
				return
			}
		case <-ctx.Done():
			t.Fatalf("writing %s did not trigger a DAG refresh", path)
		}
	}
}

// recordingFileWatcher records the paths added to it, keeps the set of
// watched paths, and delivers the errors sent on errs. beforeAdd, when set,
// runs before each path is watched.
type recordingFileWatcher struct {
	added     []string
	watched   map[string]bool
	errs      chan error
	beforeAdd func(name string)
}

func (*recordingFileWatcher) Events() <-chan fsnotify.Event { return nil }
func (w *recordingFileWatcher) Errors() <-chan error        { return w.errs }
func (w *recordingFileWatcher) Add(name string) error {
	if w.beforeAdd != nil {
		w.beforeAdd(name)
	}
	w.added = append(w.added, name)
	if w.watched == nil {
		w.watched = make(map[string]bool)
	}
	w.watched[name] = true
	return nil
}
func (w *recordingFileWatcher) Remove(name string) error {
	delete(w.watched, name)
	return nil
}
func (*recordingFileWatcher) Close() error { return nil }

// recordedEvents collects the events that a directory watcher reports, named
// by their paths relative to its root.
type recordedEvents chan fsnotify.Event

func (r recordedEvents) record(_, relPath string, op fsnotify.Op) {
	r <- fsnotify.Event{Name: relPath, Op: op}
}

// waitFor waits until an op event of relPath is reported, and returns the
// paths reported before it.
func (r recordedEvents) waitFor(t *testing.T, relPath string, op fsnotify.Op) []string {
	t.Helper()
	var seen []string
	timeout := time.After(5 * time.Second)
	for {
		select {
		case got := <-r:
			if got.Name == relPath && got.Op&op != 0 {
				return seen
			}
			seen = append(seen, got.Name)
		case <-timeout:
			t.Fatalf("%s %s was not reported; saw %v", op, relPath, seen)
		}
	}
}

// newTestWatchMux returns a watch mux over a real file watcher.
func newTestWatchMux(t *testing.T) *watchMux {
	t.Helper()
	watcher, err := filenotify.NewEventWatcher()
	require.NoError(t, err)
	mux := newWatchMux(t.Context(), watcher, func(reason string) {
		t.Errorf("unexpected reset: %s", reason)
	})
	t.Cleanup(mux.Close)
	return mux
}

type directoryWatcherConstructor func(*watchMux, string, bool, func(string, string, fsnotify.Op), func(string)) *directoryWatcher

// startSharedWatcher starts a directory watcher on root through mux and
// returns it with the paths it reports.
func startSharedWatcher(t *testing.T, mux *watchMux, newWatcher directoryWatcherConstructor, root string) (*directoryWatcher, recordedEvents) {
	t.Helper()
	events := make(recordedEvents, 64)
	watcher := newWatcher(mux, root, false, events.record, func(reason string) {
		t.Errorf("unexpected reset: %s", reason)
	})
	require.NoError(t, watcher.Start(t.Context()))
	t.Cleanup(watcher.Stop)
	return watcher, events
}

// Directory watchers that share a file watcher each receive the events
// their scope covers, also from a directory that both watch.
func TestSharedWatcherOverlappingRoots(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "sub"), 0o750))
	mux := newTestWatchMux(t)
	_, rootOnly := startSharedWatcher(t, mux, newDirectoryWatcher, root)
	_, recursive := startSharedWatcher(t, mux, newRecursiveDirectoryWatcher, root)

	require.NoError(t, os.WriteFile(filepath.Join(root, "sub", "page.md"), nil, 0o600))
	recursive.waitFor(t, "sub/page.md", fsnotify.Create)
	require.NoError(t, os.WriteFile(filepath.Join(root, "top.yaml"), nil, 0o600))
	recursive.waitFor(t, "top.yaml", fsnotify.Create)
	assert.NotContains(t, rootOnly.waitFor(t, "top.yaml", fsnotify.Create), "sub/page.md", "the root-only scope reports a nested file")
}

// A directory watcher that stops leaves the watches that another directory
// watcher still holds.
func TestSharedWatcherStopKeepsSharedWatch(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mux := newTestWatchMux(t)
	first, _ := startSharedWatcher(t, mux, newDirectoryWatcher, root)
	_, second := startSharedWatcher(t, mux, newDirectoryWatcher, root)

	first.Stop()
	require.NoError(t, os.WriteFile(filepath.Join(root, "after.yaml"), nil, 0o600))
	second.waitFor(t, "after.yaml", fsnotify.Create)
}

// A missing root is attached once it appears, while the parent it awaited in
// stays watched for the directory watcher whose root it is.
func TestSharedWatcherAwaitsMissingRoot(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	missing := filepath.Join(root, "missing")
	mux := newTestWatchMux(t)
	_, parent := startSharedWatcher(t, mux, newDirectoryWatcher, root)
	_, child := startSharedWatcher(t, mux, newDirectoryWatcher, missing)

	require.NoError(t, os.Mkdir(missing, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(missing, "flag.yaml"), nil, 0o600))
	child.waitFor(t, "flag.yaml", fsnotify.Create)
	require.NoError(t, os.WriteFile(filepath.Join(root, "later.yaml"), nil, 0o600))
	parent.waitFor(t, "later.yaml", fsnotify.Create)
}

// An error of the shared file watcher, such as dropped events, resets the
// stream, since every directory watcher may have missed events.
func TestSharedWatcherErrorResets(t *testing.T) {
	t.Parallel()

	errs := make(chan error)
	resets := make(chan string, 1)
	mux := newWatchMux(t.Context(), &recordingFileWatcher{errs: errs}, func(reason string) {
		resets <- reason
	})
	t.Cleanup(mux.Close)

	errs <- fsnotify.ErrEventOverflow
	select {
	case reason := <-resets:
		assert.Contains(t, reason, fsnotify.ErrEventOverflow.Error())
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher error did not reset the stream")
	}
}

// A watched directory that is removed and made again is watched anew each
// time. A queue's directory goes this way whenever the queue drains. The
// item is written only after the directory's creation is reported, so the
// entries reported on a new watch cannot stand in for a missing one.
func TestSharedWatcherRewatchesRecreatedDir(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	queue := filepath.Join(root, "q")
	mux := newTestWatchMux(t)
	_, events := startSharedWatcher(t, mux, newOneLevelDirectoryWatcher, root)

	for range 3 {
		require.NoError(t, os.Mkdir(queue, 0o750))
		events.waitFor(t, "q", fsnotify.Create)
		require.NoError(t, os.WriteFile(filepath.Join(queue, "item.json"), nil, 0o600))
		events.waitFor(t, "q/item.json", fsnotify.Create)
		require.NoError(t, os.RemoveAll(queue))
		events.waitFor(t, "q", fsnotify.Remove)
	}
}

// Dropped events can hide the removal and creation of directories. After an
// overflow, every directory in scope is watched: one made while events were
// dropped, one made again whose earlier removal is dispatched only after the
// overflow, and one removed and made again later.
func TestSharedWatcherOverflowRewatches(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	recreated := filepath.Join(root, "recreated")
	removed := filepath.Join(root, "removed")
	created := filepath.Join(root, "created")
	require.NoError(t, os.Mkdir(recreated, 0o750))
	require.NoError(t, os.Mkdir(removed, 0o750))
	errs := make(chan error)
	resets := make(chan string, 1)
	recorder := &recordingFileWatcher{errs: errs}
	mux := newWatchMux(t.Context(), recorder, func(reason string) { resets <- reason })
	t.Cleanup(mux.Close)
	watcher := newOneLevelDirectoryWatcher(mux, root, false, func(string, string, fsnotify.Op) {}, func(string) {})
	require.NoError(t, watcher.Start(t.Context()))

	// None of these changes is dispatched. A watch ends with the directory
	// it was added on, as inotify's does.
	require.NoError(t, os.Remove(recreated))
	delete(recorder.watched, recreated)
	require.NoError(t, os.Mkdir(recreated, 0o750))
	require.NoError(t, os.Remove(removed))
	delete(recorder.watched, removed)
	require.NoError(t, os.Mkdir(created, 0o750))
	errs <- fsnotify.ErrEventOverflow
	select {
	case <-resets:
	case <-time.After(5 * time.Second):
		t.Fatal("the overflow did not reset the stream")
	}
	mux.dispatch(fsnotify.Event{Name: recreated, Op: fsnotify.Remove})
	require.NoError(t, os.Mkdir(removed, 0o750))
	mux.dispatch(fsnotify.Event{Name: removed, Op: fsnotify.Create})

	for _, dir := range []string{recreated, removed, created} {
		assert.True(t, recorder.watched[dir], "%s is not watched", dir)
	}
}

// A directory made just before the root's watch takes effect raises no
// event, so it is watched only if the root is listed after it is watched. A
// queue every namespace shares gets its directory this way on its first run,
// right after the directory of the shared queues appears and is attached.
func TestWatcherWatchesDirMadeWhileAttaching(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	queue := filepath.Join(root, "shared")
	recorder := &recordingFileWatcher{beforeAdd: func(name string) {
		if name == root {
			require.NoError(t, os.Mkdir(queue, 0o750))
		}
	}}
	mux := newWatchMux(t.Context(), recorder, func(string) {})
	t.Cleanup(mux.Close)
	watcher := newOneLevelDirectoryWatcher(mux, root, false, func(string, string, fsnotify.Op) {}, func(string) {})
	require.NoError(t, watcher.Start(t.Context()))

	assert.True(t, recorder.watched[queue], "the directory made while the root was attached is not watched")
}

func TestDirectoryWatcherStopIsIdempotent(t *testing.T) {
	t.Parallel()

	watcher := newDirectoryWatcher(nil, t.TempDir(), false, func(string, string, fsnotify.Op) {}, func(string) {})
	require.NoError(t, watcher.Start(t.Context()))

	require.NotPanics(t, func() {
		watcher.Stop()
		watcher.Stop()
	})
}

// Stop closes the watcher only after the loop stops adding and removing
// watches. On Windows, fsnotify's Add waits for the watcher's goroutine,
// which Close ends, so an Add that races Close never returns and Stop
// never returns either.
func TestDirectoryWatcherClosesWatcherAfterLastUse(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	fake := &addHoldingWatcher{
		events: make(chan fsnotify.Event), adding: make(chan struct{}, 1), release: make(chan struct{}),
		closedInUse: make(chan struct{}, 1),
	}
	w := newRecursiveDirectoryWatcher(nil, root, false, func(string, string, fsnotify.Op) {}, func(string) {})
	w.newFileWatcher = func() (filenotify.FileWatcher, error) { return fake, nil }
	require.NoError(t, w.Start(t.Context()))

	// A directory created under the root gets a watch of its own.
	created := filepath.Join(root, "created")
	require.NoError(t, os.Mkdir(created, 0o750))
	fake.hold.Store(true)
	fake.events <- fsnotify.Event{Name: created, Op: fsnotify.Create}
	<-fake.adding
	stopped := make(chan struct{})
	go func() { defer close(stopped); w.Stop() }()
	// The Add stays blocked while the check runs, so a Close that Stop
	// makes before the Add returns is seen.
	select {
	case <-fake.closedInUse:
		t.Error("the watcher was closed during an Add")
	case <-time.After(200 * time.Millisecond):
	}
	close(fake.release)
	<-stopped
	assert.Equal(t, int32(1), fake.closes.Load(), "the watcher is closed once the loop stops")
}

// addHoldingWatcher holds each Add made while hold is set until release
// closes, and reports on closedInUse a Close made during such an Add.
type addHoldingWatcher struct {
	events      chan fsnotify.Event
	adding      chan struct{}
	release     chan struct{}
	hold        atomic.Bool
	inAdd       atomic.Bool
	closedInUse chan struct{}
	closes      atomic.Int32
}

func (w *addHoldingWatcher) Events() <-chan fsnotify.Event { return w.events }
func (*addHoldingWatcher) Errors() <-chan error            { return nil }
func (*addHoldingWatcher) Remove(string) error             { return nil }

func (w *addHoldingWatcher) Add(string) error {
	if !w.hold.Load() {
		return nil
	}
	w.inAdd.Store(true)
	defer w.inAdd.Store(false)
	select {
	case w.adding <- struct{}{}:
	default:
	}
	<-w.release
	return nil
}

func (w *addHoldingWatcher) Close() error {
	if w.inAdd.Load() {
		w.closedInUse <- struct{}{}
	}
	w.closes.Add(1)
	return nil
}

func TestAppStreamServiceShutdownIsIdempotent(t *testing.T) {
	t.Parallel()

	service := &AppStreamService{
		cancel: func() {},
		watchers: []appWatcher{
			&directoryWatcher{},
		},
	}

	require.NotPanics(t, func() {
		service.Shutdown()
		service.Shutdown()
	})
}

func TestNewAppStreamServiceDoesNotCreateDAGRunsDir(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dagRunsDir := filepath.Join(root, "dag-runs")

	service, err := NewAppStreamService(AppStreamConfig{
		Paths: config.PathsConfig{DAGRunsDir: dagRunsDir},
		Namespace: config.NamespacePaths{
			SuspendFlagsDir: filepath.Join(root, "suspend"),
			DAGRunsDir:      dagRunsDir,
			QueueDir:        filepath.Join(root, "queue"),
		},
	})

	require.NoError(t, err)
	t.Cleanup(service.Shutdown)
	assert.NoDirExists(t, dagRunsDir)
}

func TestRecursiveWatchPathsIncludesNestedDirs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "a", "b", "doc.md"), []byte("# doc\n"), 0600))

	paths := recursiveWatchPathsOf(t, root, "")

	assert.Contains(t, paths, root)
	assert.Contains(t, paths, filepath.Join(root, "a"))
	assert.Contains(t, paths, filepath.Join(root, "a", "b"))
}

func TestRecursiveWatchPathsSkipsAttachmentSubtree(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "guides"), 0750))
	require.NoError(t, os.MkdirAll(filepath.Join(root, wikiPageAttachmentsDirName, "guides", "doc"), 0750))

	paths := recursiveWatchPathsOf(t, root, wikiPageAttachmentsDirName)

	assert.Contains(t, paths, filepath.Join(root, "guides"))
	assert.NotContains(t, paths, filepath.Join(root, wikiPageAttachmentsDirName))
	assert.NotContains(t, paths, filepath.Join(root, wikiPageAttachmentsDirName, "guides"))
}

// recursiveWatchPathsOf returns the directories that recursiveWatchPaths
// watches.
func recursiveWatchPathsOf(t *testing.T, root, skipDirName string) []string {
	t.Helper()
	var paths []string
	require.NoError(t, recursiveWatchPaths(root, skipDirName, func(path string) error {
		paths = append(paths, path)
		return nil
	}))
	return paths
}

func TestRecursiveWatcherSkipsCreatedAttachmentDirectory(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	recorder := &recordingFileWatcher{}
	mux := newWatchMux(t.Context(), recorder, func(string) {})
	t.Cleanup(mux.Close)
	watcher := newRecursiveDirectoryWatcher(mux, root, false, func(string, string, fsnotify.Op) {}, func(string) {})
	watcher.skipDirName = wikiPageAttachmentsDirName
	require.NoError(t, watcher.Start(t.Context()))

	attachmentDir := filepath.Join(root, wikiPageAttachmentsDirName)
	wikiDir := filepath.Join(root, "guides")
	require.NoError(t, os.MkdirAll(attachmentDir, 0750))
	require.NoError(t, os.MkdirAll(wikiDir, 0750))
	mux.dispatch(fsnotify.Event{Name: attachmentDir, Op: fsnotify.Create})
	mux.dispatch(fsnotify.Event{Name: wikiDir, Op: fsnotify.Create})
	assert.Equal(t, []string{root, wikiDir}, recorder.added)
}

func TestSnapshotMarkdownFilesIncludesOnlyMarkdown(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "nested"), 0750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "top.md"), []byte("# top\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "notes.txt"), []byte("ignore\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "upper.MD"), []byte("ignore\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "nested", "page.md"), []byte("# page\n"), 0600))
	require.NoError(t, os.MkdirAll(filepath.Join(root, wikiPageAttachmentsDirName, "nested"), 0750))
	require.NoError(t, os.WriteFile(filepath.Join(root, wikiPageAttachmentsDirName, "nested", "hidden.md"), []byte("attachment"), 0600))

	files, err := snapshotMarkdownFiles(root)
	require.NoError(t, err)

	assert.Contains(t, files, "top.md")
	assert.Contains(t, files, "nested/page.md")
	assert.NotContains(t, files, "notes.txt")
	assert.NotContains(t, files, "upper.MD")
	assert.NotContains(t, files, filepath.ToSlash(filepath.Join(wikiPageAttachmentsDirName, "nested", "hidden.md")))
}

func TestHandleWikiPageEventSkipsAttachmentPaths(t *testing.T) {
	t.Parallel()

	coalescer := newAppEventCoalescer(time.Hour, func(AppEvent) {})
	t.Cleanup(func() {
		coalescer.mu.Lock()
		defer coalescer.mu.Unlock()
		if coalescer.timer != nil {
			coalescer.timer.Stop()
		}
	})
	service := &AppStreamService{coalescer: coalescer}

	service.handleWikiPageEvent("", ".attachments/guide/page.md", fsnotify.Write)
	assert.Empty(t, coalescer.pending)

	service.handleWikiPageEvent("", "guide/page.md", fsnotify.Write)
	require.Len(t, coalescer.pending, 1)
	for _, event := range coalescer.pending {
		assert.Equal(t, AppEventTypeWiki, event.Type)
		assert.Equal(t, "guide/page", event.Path)
	}
}

// The pause flag and the watermark share a directory, and both have to invalidate
// DAG listings so next-run columns stay truthful.
func TestHandleSchedulerStateEventCoversWatermarkAndPause(t *testing.T) {
	t.Parallel()

	newService := func(t *testing.T) *AppStreamService {
		t.Helper()
		coalescer := newAppEventCoalescer(time.Hour, func(AppEvent) {})
		t.Cleanup(func() {
			coalescer.mu.Lock()
			defer coalescer.mu.Unlock()
			if coalescer.timer != nil {
				coalescer.timer.Stop()
			}
		})
		return &AppStreamService{coalescer: coalescer}
	}

	for _, name := range []string{schedulerStateFileName, schedulerPauseFileName} {
		service := newService(t)
		service.handleSchedulerStateEvent("", name, fsnotify.Write)
		require.Len(t, service.coalescer.pending, 1, "expected %s to raise an event", name)
		for _, event := range service.coalescer.pending {
			assert.Equal(t, AppEventTypeScheduler, event.Type)
		}
	}

	service := newService(t)
	service.handleSchedulerStateEvent("", "locks/some.lock", fsnotify.Write)
	assert.Empty(t, service.coalescer.pending)
}

func TestMarkdownPollingWatcherEmitsOnlyMarkdownEvents(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "existing.md"), []byte("old\n"), 0600))

	var events []fsnotify.Event
	watcher := newMarkdownPollingWatcher(
		root,
		false,
		time.Hour,
		func(_ string, relPath string, op fsnotify.Op) {
			events = append(events, fsnotify.Event{Name: relPath, Op: op})
		},
		func(reason string) {
			t.Fatalf("unexpected reset: %s", reason)
		},
	)
	snapshot, err := snapshotMarkdownFiles(root)
	require.NoError(t, err)
	watcher.snapshot = snapshot

	require.NoError(t, os.WriteFile(filepath.Join(root, "ignore.txt"), []byte("ignore\n"), 0600))
	watcher.check()
	assert.Empty(t, events)

	require.NoError(t, os.WriteFile(filepath.Join(root, "created.md"), []byte("new\n"), 0600))
	watcher.check()
	require.Len(t, events, 1)
	assert.Equal(t, "created.md", events[0].Name)
	assert.True(t, events[0].Op&fsnotify.Create != 0)
	events = nil

	require.NoError(t, os.WriteFile(filepath.Join(root, "existing.md"), []byte("changed\n"), 0600))
	watcher.check()
	require.Len(t, events, 1)
	assert.Equal(t, "existing.md", events[0].Name)
	assert.True(t, events[0].Op&fsnotify.Write != 0)
	events = nil

	require.NoError(t, os.Remove(filepath.Join(root, "existing.md")))
	watcher.check()
	require.Len(t, events, 1)
	assert.Equal(t, "existing.md", events[0].Name)
	assert.True(t, events[0].Op&fsnotify.Remove != 0)
}
