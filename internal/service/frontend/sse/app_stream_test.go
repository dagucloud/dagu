// Copyright (C) 2026 Yota Hamada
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
		Project: config.ProjectPaths{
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

type recordingFileWatcher struct {
	added []string
}

func (*recordingFileWatcher) Events() <-chan fsnotify.Event { return nil }
func (*recordingFileWatcher) Errors() <-chan error          { return nil }
func (w *recordingFileWatcher) Add(name string) error {
	w.added = append(w.added, name)
	return nil
}
func (*recordingFileWatcher) Remove(string) error { return nil }
func (*recordingFileWatcher) Close() error        { return nil }

func TestDirectoryWatcherStopIsIdempotent(t *testing.T) {
	t.Parallel()

	watcher := &directoryWatcher{
		done: make(chan struct{}),
	}

	require.NotPanics(t, func() {
		watcher.Stop()
		watcher.Stop()
	})
}

func TestAppStreamServiceShutdownIsIdempotent(t *testing.T) {
	t.Parallel()

	service := &AppStreamService{
		cancel: func() {},
		watchers: []appWatcher{
			&directoryWatcher{done: make(chan struct{})},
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
		Project: config.ProjectPaths{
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

	paths, err := recursiveWatchPaths(root, "")
	require.NoError(t, err)

	assert.Contains(t, paths, root)
	assert.Contains(t, paths, filepath.Join(root, "a"))
	assert.Contains(t, paths, filepath.Join(root, "a", "b"))
}

func TestRecursiveWatchPathsSkipsAttachmentSubtree(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "guides"), 0750))
	require.NoError(t, os.MkdirAll(filepath.Join(root, wikiPageAttachmentsDirName, "guides", "doc"), 0750))

	paths, err := recursiveWatchPaths(root, wikiPageAttachmentsDirName)
	require.NoError(t, err)

	assert.Contains(t, paths, filepath.Join(root, "guides"))
	assert.NotContains(t, paths, filepath.Join(root, wikiPageAttachmentsDirName))
	assert.NotContains(t, paths, filepath.Join(root, wikiPageAttachmentsDirName, "guides"))
}

func TestRecursiveWatcherSkipsCreatedAttachmentDirectory(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	attachmentDir := filepath.Join(root, wikiPageAttachmentsDirName)
	wikiDir := filepath.Join(root, "guides")
	require.NoError(t, os.MkdirAll(attachmentDir, 0750))
	require.NoError(t, os.MkdirAll(wikiDir, 0750))

	recorder := &recordingFileWatcher{}
	watcher := newRecursiveDirectoryWatcher(root, false, func(string, string, fsnotify.Op) {}, func(string) {})
	watcher.skipDirName = wikiPageAttachmentsDirName
	watcher.watcher = recorder

	require.NoError(t, watcher.addCreatedDirWatches(attachmentDir))
	assert.Empty(t, recorder.added)
	require.NoError(t, watcher.addCreatedDirWatches(wikiDir))
	assert.Equal(t, []string{wikiDir}, recorder.added)
}

// fsnotify on Windows serves Add and Remove on the goroutine that delivers its
// events and errors, which can be busy handing over an error and a later event
// when a created directory makes the watcher add a watch. The later event is
// reported after the directory.
func TestOneLevelWatcherAddsWatchWhileWatcherBusy(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	notes := filepath.Join(root, "notes.md")
	require.NoError(t, os.WriteFile(notes, []byte("# notes\n"), 0600))
	fileWatcher := newBusyFileWatcher()
	reported := make(chan string, 2)
	watcher := newOneLevelDirectoryWatcher(root, false, func(_, relPath string, _ fsnotify.Op) {
		reported <- relPath
	}, func(string) {})
	watcher.newFileWatcher = func() (filenotify.FileWatcher, error) { return fileWatcher, nil }
	require.NoError(t, watcher.Start(t.Context()))
	t.Cleanup(watcher.Stop)

	fileWatcher.queued <- fsnotify.Event{Name: notes, Op: fsnotify.Write}
	fileWatcher.busy.Store(true)
	dir := filepath.Join(root, "jobs")
	require.NoError(t, os.Mkdir(dir, 0750))
	fileWatcher.events <- fsnotify.Event{Name: dir, Op: fsnotify.Create}
	var got []string
	for len(got) < 2 {
		select {
		case relPath := <-reported:
			got = append(got, relPath)
		case <-time.After(5 * time.Second):
			t.Fatalf("reported %v, want the directory and the queued event", got)
		}
	}
	assert.Equal(t, []string{"jobs", "notes.md"}, got)
}

// busyFileWatcher models fsnotify on Windows once its event goroutine is busy:
// Add and Remove return only after that goroutine has handed over an error and
// the event queued behind it, if any.
type busyFileWatcher struct {
	events chan fsnotify.Event
	errors chan error
	queued chan fsnotify.Event
	closed chan struct{}
	busy   atomic.Bool
}

func newBusyFileWatcher() *busyFileWatcher {
	return &busyFileWatcher{
		events: make(chan fsnotify.Event),
		errors: make(chan error),
		queued: make(chan fsnotify.Event, 1),
		closed: make(chan struct{}),
	}
}

func (w *busyFileWatcher) Events() <-chan fsnotify.Event { return w.events }
func (w *busyFileWatcher) Errors() <-chan error          { return w.errors }
func (w *busyFileWatcher) Add(string) error              { w.handOver(); return nil }
func (w *busyFileWatcher) Remove(string) error           { w.handOver(); return nil }
func (w *busyFileWatcher) Close() error                  { close(w.closed); return nil }

func (w *busyFileWatcher) handOver() {
	if !w.busy.Load() {
		return
	}
	select {
	case w.errors <- fsnotify.ErrEventOverflow:
	case <-w.closed:
		return
	}
	select {
	case event := <-w.queued:
		select {
		case w.events <- event:
		case <-w.closed:
		}
	default:
	}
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
