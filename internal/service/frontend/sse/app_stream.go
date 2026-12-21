// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sse

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/filenotify"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/fsnotify/fsnotify"
)

const (
	defaultAppStreamBufferSize = 32
	appStreamDebounceInterval  = 200 * time.Millisecond
	wikiPollingInterval        = 30 * time.Second
	schedulerStateFileName     = "state.json"
	schedulerPauseFileName     = "paused.json"
	queueIndexFileName         = ".queue-index.json"
)

type AppEventType string

const (
	AppEventTypeReset      AppEventType = "reset"
	AppEventTypeDAGChanged AppEventType = "dag.changed"
	AppEventTypeQueue      AppEventType = "queue.changed"
	AppEventTypeScheduler  AppEventType = "scheduler.state.changed"
	AppEventTypeWiki       AppEventType = "wiki.page.changed"

	// AppEventTypeSharedQueue is a change of a queue that every namespace
	// shares, which reaches the queue pages of every namespace.
	AppEventTypeSharedQueue AppEventType = "queue.shared.changed"
)

// AppEvent carries low-volume invalidations that tell the UI what to revalidate.
type AppEvent struct {
	Type       AppEventType `json:"type"`
	FileName   string       `json:"fileName,omitempty"`
	Path       string       `json:"path,omitempty"`
	QueueName  string       `json:"queueName,omitempty"`
	Reason     string       `json:"reason,omitempty"`
	Node       string       `json:"node,omitempty"`
	ServerTime string       `json:"serverTime,omitempty"`
	Version    int          `json:"version,omitempty"`
}

type appSubscriber struct {
	ch     chan AppEvent
	ctx    context.Context
	cancel context.CancelFunc
}

type AppHub struct {
	mu          sync.Mutex
	subscribers map[*appSubscriber]struct{}
}

func NewAppHub() *AppHub {
	return &AppHub{
		subscribers: make(map[*appSubscriber]struct{}),
	}
}

func (h *AppHub) Subscribe(ctx context.Context) (<-chan AppEvent, func()) {
	subCtx, cancel := context.WithCancel(ctx)
	sub := &appSubscriber{
		ch:     make(chan AppEvent, defaultAppStreamBufferSize),
		ctx:    subCtx,
		cancel: cancel,
	}

	h.mu.Lock()
	h.subscribers[sub] = struct{}{}
	h.mu.Unlock()

	return sub.ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subscribers[sub]; !ok {
			return
		}
		delete(h.subscribers, sub)
		close(sub.ch)
		sub.cancel()
	}
}

func (h *AppHub) Publish(event AppEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for sub := range h.subscribers {
		select {
		case <-sub.ctx.Done():
			delete(h.subscribers, sub)
			close(sub.ch)
		case sub.ch <- event:
		default:
			// Slow clients are disconnected so one stuck browser tab cannot
			// back up the shared invalidation stream.
			delete(h.subscribers, sub)
			close(sub.ch)
			sub.cancel()
		}
	}
}

type appEventCoalescer struct {
	mu      sync.Mutex
	pending map[string]AppEvent
	timer   *time.Timer
	delay   time.Duration
	publish func(AppEvent)
}

func newAppEventCoalescer(delay time.Duration, publish func(AppEvent)) *appEventCoalescer {
	return &appEventCoalescer{
		pending: make(map[string]AppEvent),
		delay:   delay,
		publish: publish,
	}
}

func (c *appEventCoalescer) Enqueue(event AppEvent) {
	if event.Type == AppEventTypeReset {
		c.PublishReset(event.Reason)
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending[c.key(event)] = event
	if c.timer != nil {
		return
	}
	c.timer = time.AfterFunc(c.delay, c.flush)
}

func (c *appEventCoalescer) PublishReset(reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.pending = make(map[string]AppEvent)
	c.publish(AppEvent{
		Type:   AppEventTypeReset,
		Reason: reason,
	})
}

func (c *appEventCoalescer) key(event AppEvent) string {
	return string(event.Type) + "|" + event.FileName + "|" + event.Path + "|" + event.QueueName
}

func (c *appEventCoalescer) flush() {
	c.mu.Lock()
	events := make([]AppEvent, 0, len(c.pending))
	for _, event := range c.pending {
		events = append(events, event)
	}
	c.pending = make(map[string]AppEvent)
	c.timer = nil
	c.mu.Unlock()

	for _, event := range events {
		c.publish(event)
	}
}

type directoryWatcher struct {
	root       string
	createRoot bool
	scope      watchScope
	// skipDirName excludes directories with this base name (and their
	// subtrees) from watch registration; their events are unwanted and the
	// per-directory watches would consume kernel resources.
	skipDirName    string
	newFileWatcher fileWatcherFactory
	// mux delivers the events of the watched directories. Without a shared
	// one, Start opens one of its own through newFileWatcher and ownsMux
	// is set.
	mux     *watchMux
	ownsMux bool
	// awaitDir is the nearest existing ancestor of a missing root, watched
	// until the root appears; empty while the root itself is watched.
	awaitDir string
	onEvent  func(root, relPath string, op fsnotify.Op)
	onReset  func(reason string)
	stopOnce sync.Once
}

type appWatcher interface {
	Start(context.Context) error
	Stop()
}

type watchScope int

const (
	watchScopeRootOnly watchScope = iota
	watchScopeOneLevel
	watchScopeRecursive
)

type fileWatcherFactory func() (filenotify.FileWatcher, error)

func newDirectoryWatcher(mux *watchMux, root string, createRoot bool, onEvent func(root, relPath string, op fsnotify.Op), onReset func(reason string)) *directoryWatcher {
	return newWatcher(mux, root, createRoot, watchScopeRootOnly, onEvent, onReset)
}

func newOneLevelDirectoryWatcher(mux *watchMux, root string, createRoot bool, onEvent func(root, relPath string, op fsnotify.Op), onReset func(reason string)) *directoryWatcher {
	return newWatcher(mux, root, createRoot, watchScopeOneLevel, onEvent, onReset)
}

func newRecursiveDirectoryWatcher(mux *watchMux, root string, createRoot bool, onEvent func(root, relPath string, op fsnotify.Op), onReset func(reason string)) *directoryWatcher {
	return newWatcher(mux, root, createRoot, watchScopeRecursive, onEvent, onReset)
}

func newWikiDirectoryWatcher(mux *watchMux, root string, createRoot bool, onEvent func(root, relPath string, op fsnotify.Op), onReset func(reason string)) appWatcher {
	return &wikiDirectoryWatcher{
		root:       root,
		createRoot: createRoot,
		mux:        mux,
		onEvent:    onEvent,
		onReset:    onReset,
	}
}

// newWatcher returns a directory watcher that watches through mux, the
// shared watch mux, or through a file watcher of its own when mux is nil.
func newWatcher(mux *watchMux, root string, createRoot bool, scope watchScope, onEvent func(root, relPath string, op fsnotify.Op), onReset func(reason string)) *directoryWatcher {
	if root != "" {
		// Watched paths are compared with each other and with event names.
		root = filepath.Clean(root)
	}
	return &directoryWatcher{
		root:           root,
		createRoot:     createRoot,
		scope:          scope,
		mux:            mux,
		newFileWatcher: defaultFileWatcherFactory,
		onEvent:        onEvent,
		onReset:        onReset,
	}
}

func defaultFileWatcherFactory() (filenotify.FileWatcher, error) {
	return filenotify.New(time.Second), nil
}

// Start watches the root. A missing root is attached when it appears, with the
// entries it already holds reported as created.
func (w *directoryWatcher) Start(ctx context.Context) error {
	ready, err := prepareWatchRoot(w.root, w.createRoot)
	if err != nil {
		return err
	}
	if !ready && w.root == "" {
		return nil
	}

	if w.mux == nil {
		watcher, err := w.newFileWatcher()
		if err != nil {
			return err
		}
		w.mux = newWatchMux(ctx, watcher, w.onReset)
		w.ownsMux = true
	}
	err = w.mux.attach(w, func() error {
		if ready {
			return w.addRootWatches()
		}
		return w.awaitRoot()
	})
	if err == nil {
		return nil
	}
	if w.ownsMux {
		w.mux.Close()
	}
	if !ready {
		// A root that cannot be awaited stays unwatched.
		return nil
	}
	return err
}

// addRootWatches watches the root and the directories below it that the scope
// covers.
func (w *directoryWatcher) addRootWatches() error {
	hold := func(path string) error { return w.mux.hold(w, path) }
	if w.scope == watchScopeOneLevel || w.scope == watchScopeRecursive {
		return watchPathsForScope(w.root, w.scope, w.skipDirName, hold)
	}
	return hold(w.root)
}

// awaitRoot watches the nearest existing ancestor of the missing root, and
// attaches the root once it exists. A directory made before its parent was
// watched raises no event, so the watch moves down as far as the chain toward
// the root already exists.
func (w *directoryWatcher) awaitRoot() error {
	for !isDir(w.root) {
		dir := existingAncestor(w.root)
		if dir == "" {
			return fmt.Errorf("no existing ancestor of %s", w.root)
		}
		if dir == w.awaitDir {
			return nil
		}
		if err := w.mux.hold(w, dir); err != nil {
			return err
		}
		if w.awaitDir != "" {
			w.mux.release(w, w.awaitDir)
		}
		w.awaitDir = dir
	}
	return w.attachRoot()
}

// rewatch adds the watches of the scope again, including those of
// directories whose creation was not seen.
func (w *directoryWatcher) rewatch() error {
	if w.awaitDir == "" {
		return w.addRootWatches()
	}
	if err := w.awaitRoot(); err != nil {
		return err
	}
	if w.awaitDir != "" {
		return w.mux.hold(w, w.awaitDir)
	}
	return nil
}

// attachRoot moves the watch from the awaited ancestor to the root that
// appeared.
func (w *directoryWatcher) attachRoot() error {
	if err := w.addRootWatches(); err != nil {
		return err
	}
	if w.awaitDir != "" {
		w.mux.release(w, w.awaitDir)
		w.awaitDir = ""
	}
	w.reportEntries(w.root)
	return nil
}

// existingAncestor returns the nearest ancestor directory of path that exists,
// or an empty string when none does.
func existingAncestor(path string) string {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if isDir(dir) {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

// reportEntries reports the entries below a newly watched directory that the
// scope covers as created, since entries made before the watch raise no
// event.
func (w *directoryWatcher) reportEntries(dir string) {
	var maxDepth int // the depth below the root that the scope covers; zero has no limit
	switch w.scope {
	case watchScopeRootOnly:
		maxDepth = 1
	case watchScopeOneLevel:
		maxDepth = 2
	case watchScopeRecursive:
	}
	_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || path == dir {
			return nil
		}
		if entry.IsDir() && w.skipDirName != "" && entry.Name() == w.skipDirName {
			return filepath.SkipDir
		}
		relPath, err := filepath.Rel(w.root, path)
		if err != nil {
			return nil
		}
		relPath = filepath.ToSlash(relPath)
		w.onEvent(w.root, relPath, fsnotify.Create)
		if entry.IsDir() && maxDepth > 0 && strings.Count(relPath, "/")+1 >= maxDepth {
			return filepath.SkipDir
		}
		return nil
	})
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// isWithin reports whether path is dir or lies below it.
func isWithin(path, dir string) bool {
	relPath, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(relPath)
}

// Stop releases the watches of the directory watcher, and closes the file
// watcher it opened for itself.
func (w *directoryWatcher) Stop() {
	w.stopOnce.Do(func() {
		if w.mux == nil {
			return
		}
		w.mux.detach(w)
		if w.ownsMux {
			w.mux.Close()
		}
	})
}

// handleEvent reports an event that the scope covers, and watches the
// directories created within the scope. It receives the events of every
// directory that shares the file watcher.
func (w *directoryWatcher) handleEvent(event fsnotify.Event) {
	if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) == 0 {
		return
	}

	if w.awaitDir != "" {
		if event.Op&fsnotify.Create != 0 && isWithin(w.root, event.Name) {
			if err := w.awaitRoot(); err != nil {
				w.onReset(fmt.Sprintf("failed to register watcher for %s: %v", w.root, err))
			}
		}
		return
	}

	relPath, err := filepath.Rel(w.root, event.Name)
	if err != nil || relPath == "." || !filepath.IsLocal(relPath) {
		return
	}
	relPath = filepath.ToSlash(relPath)
	if !w.covers(relPath) {
		return
	}

	if event.Op&fsnotify.Create != 0 && (w.scope == watchScopeOneLevel || w.scope == watchScopeRecursive) {
		if err := w.addCreatedDirWatches(event.Name); err != nil {
			w.onReset(fmt.Sprintf("failed to register watcher for %s: %v", event.Name, err))
		}
	}
	w.onEvent(w.root, relPath, event.Op)
}

// covers reports whether the scope reaches relPath, a slash-separated path
// below the root, as the scope's own watches would report it.
func (w *directoryWatcher) covers(relPath string) bool {
	switch w.scope {
	case watchScopeRootOnly:
		return !strings.Contains(relPath, "/")
	case watchScopeOneLevel:
		return strings.Count(relPath, "/") <= 1
	case watchScopeRecursive:
	}
	if w.skipDirName == "" {
		return true
	}
	dirs := relPath[:max(strings.LastIndex(relPath, "/"), 0)]
	for segment := range strings.SplitSeq(dirs, "/") {
		if segment == w.skipDirName {
			return false
		}
	}
	return true
}

func (w *directoryWatcher) addCreatedDirWatches(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if w.skipDirName != "" && filepath.Base(path) == w.skipDirName {
		return nil
	}
	parent := filepath.Clean(filepath.Dir(path))
	if w.scope == watchScopeOneLevel && parent != filepath.Clean(w.root) {
		return nil
	}
	if err := w.addCreatedDirTree(path); err != nil {
		return err
	}
	w.reportEntries(path)
	return nil
}

func (w *directoryWatcher) addCreatedDirTree(path string) error {
	if w.scope != watchScopeRecursive {
		return w.mux.hold(w, path)
	}
	return filepath.WalkDir(path, func(childPath string, entry os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		if w.skipDirName != "" && entry.Name() == w.skipDirName {
			return filepath.SkipDir
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		return w.mux.hold(w, childPath)
	})
}

type wikiDirectoryWatcher struct {
	root       string
	createRoot bool
	mux        *watchMux
	onEvent    func(root, relPath string, op fsnotify.Op)
	onReset    func(reason string)
	active     appWatcher
}

func (w *wikiDirectoryWatcher) Start(ctx context.Context) error {
	ready, err := prepareWatchRoot(w.root, w.createRoot)
	if err != nil || w.root == "" {
		return err
	}
	if !ready {
		// The event watcher attaches a missing root once it appears.
		eventWatcher := newRecursiveDirectoryWatcher(w.mux, w.root, false, w.onEvent, w.onReset)
		eventWatcher.newFileWatcher = filenotify.NewEventWatcher
		eventWatcher.skipDirName = wikiPageAttachmentsDirName
		w.active = eventWatcher
		return eventWatcher.Start(ctx)
	}

	eventWatcher := newRecursiveDirectoryWatcher(w.mux, w.root, false, w.onEvent, w.onReset)
	eventWatcher.newFileWatcher = filenotify.NewEventWatcher
	eventWatcher.skipDirName = wikiPageAttachmentsDirName
	eventErr := eventWatcher.Start(ctx)
	if eventErr == nil {
		w.active = eventWatcher
		return nil
	}
	eventWatcher.Stop()

	pollingWatcher := newMarkdownPollingWatcher(w.root, false, wikiPollingInterval, w.onEvent, w.onReset)
	if pollingErr := pollingWatcher.Start(ctx); pollingErr != nil {
		return fmt.Errorf("start Wiki watcher: event watcher: %w; markdown poller: %v", eventErr, pollingErr)
	}
	w.active = pollingWatcher
	return nil
}

func (w *wikiDirectoryWatcher) Stop() {
	if w.active != nil {
		w.active.Stop()
	}
}

type markdownPollingWatcher struct {
	root       string
	createRoot bool
	interval   time.Duration
	onEvent    func(root, relPath string, op fsnotify.Op)
	onReset    func(reason string)
	snapshot   map[string]markdownFileState
	done       chan struct{}
	stopOnce   sync.Once
	wg         sync.WaitGroup
}

type markdownFileState struct {
	size    int64
	mode    os.FileMode
	modTime time.Time
}

func newMarkdownPollingWatcher(root string, createRoot bool, interval time.Duration, onEvent func(root, relPath string, op fsnotify.Op), onReset func(reason string)) *markdownPollingWatcher {
	return &markdownPollingWatcher{
		root:       root,
		createRoot: createRoot,
		interval:   interval,
		onEvent:    onEvent,
		onReset:    onReset,
		done:       make(chan struct{}),
	}
}

func (w *markdownPollingWatcher) Start(ctx context.Context) error {
	ready, err := prepareWatchRoot(w.root, w.createRoot)
	if err != nil || !ready {
		return err
	}
	snapshot, err := snapshotMarkdownFiles(w.root)
	if err != nil {
		return err
	}
	w.snapshot = snapshot
	w.wg.Go(func() {
		w.loop(ctx)
	})
	return nil
}

func (w *markdownPollingWatcher) Stop() {
	w.stopOnce.Do(func() {
		close(w.done)
	})
	w.wg.Wait()
}

func (w *markdownPollingWatcher) loop(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-w.done:
			return
		case <-ticker.C:
			w.check()
		}
	}
}

func (w *markdownPollingWatcher) check() {
	next, err := snapshotMarkdownFiles(w.root)
	if err != nil {
		w.onReset(fmt.Sprintf("Wiki polling scan failed for %s: %v", w.root, err))
		return
	}

	for relPath, state := range next {
		prev, ok := w.snapshot[relPath]
		if !ok {
			w.onEvent(w.root, relPath, fsnotify.Create)
			continue
		}
		if !prev.equal(state) {
			w.onEvent(w.root, relPath, fsnotify.Write)
		}
	}
	for relPath := range w.snapshot {
		if _, ok := next[relPath]; !ok {
			w.onEvent(w.root, relPath, fsnotify.Remove)
		}
	}
	w.snapshot = next
}

func (s markdownFileState) equal(other markdownFileState) bool {
	return s.size == other.size &&
		s.mode == other.mode &&
		s.modTime.Equal(other.modTime)
}

func snapshotMarkdownFiles(root string) (map[string]markdownFileState, error) {
	files := map[string]markdownFileState{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry == nil || path == root {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			if entry.Name() == wikiPageAttachmentsDirName {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(entry.Name()) != ".md" {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relPath, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(relPath)] = markdownFileState{
			size:    info.Size(),
			mode:    info.Mode(),
			modTime: info.ModTime(),
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return files, nil
	}
	return files, err
}

// watchPathsForScope calls watch with root and each directory below it that
// scope covers. It watches each directory before listing it, so a directory
// made in it meanwhile is listed or raises an event; listing first would miss
// one made between the listing and the watch. A directory below root that is
// removed after it is listed, as a queue's directory is when the queue
// drains, is skipped; a missing root still fails.
func watchPathsForScope(root string, scope watchScope, skipDirName string, watch func(string) error) error {
	if scope == watchScopeRecursive {
		return recursiveWatchPaths(root, skipDirName, watch)
	}
	return oneLevelWatchPaths(root, watch)
}

func oneLevelWatchPaths(root string, watch func(string) error) error {
	if err := watch(root); err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, entry.Name())
		if err := unlessVanished(root, path, watch(path)); err != nil {
			return err
		}
	}
	return nil
}

// recursiveWatchPaths relies on WalkDir visiting each directory before
// reading its entries.
func recursiveWatchPaths(root string, skipDirName string, watch func(string) error) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return unlessVanished(root, path, err)
		}
		if !entry.IsDir() {
			return nil
		}
		if skipDirName != "" && entry.Name() == skipDirName && path != root {
			return filepath.SkipDir
		}
		info, err := entry.Info()
		if err != nil {
			return unlessVanished(root, path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		return unlessVanished(root, path, watch(path))
	})
}

// unlessVanished returns err, or nil when err tells that path, a directory
// below root, no longer exists.
func unlessVanished(root, path string, err error) error {
	if path != root && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func prepareWatchRoot(root string, createRoot bool) (bool, error) {
	if root == "" {
		return false, nil
	}
	if createRoot {
		if err := os.MkdirAll(root, 0750); err != nil {
			return false, err
		}
		return true, nil
	}
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return true, nil
}

type AppStreamService struct {
	hub       *AppHub
	coalescer *appEventCoalescer
	watchers  []appWatcher
	ctx       context.Context
	cancel    context.CancelFunc
	stopOnce  sync.Once
	// mux shares one file watcher among the directory watchers. It is nil
	// when none could be opened; each directory watcher then opens its own,
	// polling when that fails too.
	mux *watchMux
	// parent is the stream whose file watcher a namespace's stream shares;
	// it is nil for the stream that owns mux.
	parent *AppStreamService
	// namespaces holds the namespace streams that share mux, which a reset of
	// mux leaves behind too.
	namespacesMu sync.Mutex
	namespaces   map[*AppStreamService]struct{}
}

type AppStreamConfig struct {
	Paths config.PathsConfig
	// Namespace holds the directories of the namespace whose scheduler state,
	// queue, and suspend flags the stream watches.
	Namespace config.NamespacePaths
	// SharedQueueDir, when set, holds the queues that every namespace shares,
	// which the stream watches as it watches the namespace's queue.
	SharedQueueDir string
}

func NewAppStreamService(cfg AppStreamConfig) (*AppStreamService, error) {
	service := newAppStream(context.Background())
	if watcher, err := filenotify.NewEventWatcher(); err == nil {
		service.mux = newWatchMux(service.ctx, watcher, service.resetAll)
	}
	return service.start(cfg)
}

// ForNamespace returns a stream of the directories of another namespace that
// cfg names. It shares the file watcher of s, so watching a namespace costs
// no file watcher of its own. It never makes the namespace's DAG or wiki
// directory, and watches a missing one once it appears. Shutdown of the
// returned stream leaves s running; Shutdown of s ends it.
func (s *AppStreamService) ForNamespace(cfg AppStreamConfig) (*AppStreamService, error) {
	service := newAppStream(s.ctx)
	service.mux = s.mux
	service.parent = s
	s.namespacesMu.Lock()
	s.namespaces[service] = struct{}{}
	s.namespacesMu.Unlock()
	return service.start(cfg)
}

func newAppStream(parent context.Context) *AppStreamService {
	ctx, cancel := context.WithCancel(parent)
	hub := NewAppHub()
	service := &AppStreamService{
		hub:        hub,
		ctx:        ctx,
		cancel:     cancel,
		namespaces: make(map[*AppStreamService]struct{}),
	}
	service.coalescer = newAppEventCoalescer(appStreamDebounceInterval, hub.Publish)
	return service
}

// resetAll tells the stream and the namespace streams that share its file
// watcher to read everything again.
func (s *AppStreamService) resetAll(reason string) {
	s.publishReset(reason)
	s.namespacesMu.Lock()
	defer s.namespacesMu.Unlock()
	for namespace := range s.namespaces {
		namespace.publishReset(reason)
	}
}

// start watches the directories of cfg.
func (s *AppStreamService) start(cfg AppStreamConfig) (*AppStreamService, error) {
	service, ctx := s, s.ctx
	// A namespace's stream never makes the namespace's DAG or wiki directory,
	// which would bring back a missing namespace; it watches each once it
	// appears.
	ownsDirs := s.parent == nil
	primaryDAGRoot := ""
	if cfg.Paths.DAGsDir != "" {
		primaryDAGRoot = filepath.Clean(cfg.Paths.DAGsDir)
	}

	paths := uniqueNonEmptyPaths(
		cfg.Paths.DAGsDir,
		cfg.Paths.AltDAGsDir,
	)
	for _, dagRoot := range paths {
		service.watchers = append(service.watchers, newDirectoryWatcher(
			service.mux,
			dagRoot,
			dagRoot == primaryDAGRoot && ownsDirs,
			service.handleDAGFileEvent,
			service.publishReset,
		))
	}
	if cfg.Paths.BaseConfig != "" {
		baseConfig := filepath.Clean(cfg.Paths.BaseConfig)
		// A DAG root watcher already reports a base config stored in that root.
		if baseDir := filepath.Dir(baseConfig); !slices.Contains(paths, baseDir) {
			service.watchers = append(service.watchers, newDirectoryWatcher(
				service.mux,
				baseDir,
				false,
				service.baseConfigEventHandler(filepath.Base(baseConfig)),
				service.publishReset,
			))
		}
	}
	if workspaceBaseDir := workspace.BaseConfigDir(cfg.Paths.DAGsDir); workspaceBaseDir != "" {
		service.watchers = append(service.watchers, newOneLevelDirectoryWatcher(
			service.mux,
			workspaceBaseDir,
			false,
			service.handleWorkspaceBaseConfigEvent,
			service.publishReset,
		))
	}
	if cfg.Paths.DataDir != "" {
		// The scheduler state and the pause flag share one watcher while they
		// share a directory.
		for _, dir := range uniqueNonEmptyPaths(persisfile.NamespaceSchedulerStateDir(cfg.Namespace), persisfile.SchedulerProcessDir(cfg.Paths)) {
			service.watchers = append(service.watchers, newDirectoryWatcher(
				service.mux,
				dir,
				true,
				service.handleSchedulerStateEvent,
				service.publishReset,
			))
		}
	}
	service.watchers = append(service.watchers,
		newWikiDirectoryWatcher(service.mux, cfg.Paths.WikiDir, ownsDirs, service.handleWikiPageEvent, service.publishReset),
		newOneLevelDirectoryWatcher(service.mux, cfg.Namespace.QueueDir, true, service.handleQueueEvent, service.publishReset),
	)
	for _, flagsDir := range uniqueNonEmptyPaths(cfg.Namespace.SuspendFlagsDir, cfg.Namespace.LegacySuspendFlagsDir) {
		service.watchers = append(service.watchers, newDirectoryWatcher(
			service.mux,
			flagsDir,
			flagsDir == filepath.Clean(cfg.Namespace.SuspendFlagsDir),
			service.handleSuspendFlagEvent,
			service.publishReset,
		))
	}

	for _, watcher := range service.watchers {
		if watcher == nil {
			continue
		}
		if err := watcher.Start(ctx); err != nil {
			service.Shutdown()
			return nil, err
		}
	}
	service.watchSharedQueues(ctx, cfg.SharedQueueDir)

	return service, nil
}

// watchSharedQueues watches dir, which holds the queues that every namespace
// shares. A failure costs only the live updates of those queues.
func (s *AppStreamService) watchSharedQueues(ctx context.Context, dir string) {
	if dir == "" {
		return
	}
	// A reset of this watch reads every queue again, in every namespace.
	reset := func(reason string) {
		s.coalescer.Enqueue(AppEvent{Type: AppEventTypeSharedQueue, Reason: reason})
	}
	watcher := newOneLevelDirectoryWatcher(s.mux, dir, false, s.handleSharedQueueEvent, reset)
	if err := watcher.Start(ctx); err != nil {
		logger.Warn(ctx, "Failed to watch the queues every namespace shares; open queue pages miss their changes until other changes refresh them",
			tag.Dir(dir), tag.Error(err))
		return
	}
	s.watchers = append(s.watchers, watcher)
}

func uniqueNonEmptyPaths(paths ...string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		cleaned := filepath.Clean(path)
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	return out
}

func (s *AppStreamService) Shutdown() {
	s.stopOnce.Do(func() {
		s.cancel()
		if s.parent != nil {
			s.parent.namespacesMu.Lock()
			delete(s.parent.namespaces, s)
			s.parent.namespacesMu.Unlock()
		}
		// Closing the shared watcher first spares the directory watchers
		// removing their watches one by one. A namespace's stream only
		// detaches from it.
		if s.mux != nil && s.parent == nil {
			s.mux.Close()
		}
		for _, watcher := range s.watchers {
			if watcher != nil {
				watcher.Stop()
			}
		}
	})
}

func (s *AppStreamService) Subscribe(ctx context.Context) (<-chan AppEvent, func()) {
	return s.hub.Subscribe(ctx)
}

func (s *AppStreamService) publishReset(reason string) {
	s.coalescer.PublishReset(reason)
}

func (s *AppStreamService) handleDAGFileEvent(_, relPath string, op fsnotify.Op) {
	ext := strings.ToLower(filepath.Ext(relPath))
	if ext != ".yaml" && ext != ".yml" {
		return
	}
	s.coalescer.Enqueue(AppEvent{
		Type:     AppEventTypeDAGChanged,
		FileName: filepath.ToSlash(relPath),
		Reason:   fileEventReason(op),
	})
}

func (s *AppStreamService) handleSuspendFlagEvent(_, relPath string, op fsnotify.Op) {
	if filepath.Ext(relPath) != ".suspend" {
		return
	}
	s.coalescer.Enqueue(AppEvent{
		Type:   AppEventTypeDAGChanged,
		Reason: "suspend_flag_" + fileEventReason(op),
	})
}

// baseConfigEventHandler refreshes every DAG when the named base config file
// changes, since each DAG inherits it.
func (s *AppStreamService) baseConfigEventHandler(name string) func(root, relPath string, op fsnotify.Op) {
	return func(_, relPath string, op fsnotify.Op) {
		if relPath != name {
			return
		}
		s.enqueueBaseConfigChange(op)
	}
}

// handleWorkspaceBaseConfigEvent refreshes every DAG when the base config of a
// workspace changes.
func (s *AppStreamService) handleWorkspaceBaseConfigEvent(_, relPath string, op fsnotify.Op) {
	parts := strings.Split(relPath, "/")
	if len(parts) != 2 || parts[1] != workspace.BaseConfigFileName {
		return
	}
	s.enqueueBaseConfigChange(op)
}

func (s *AppStreamService) enqueueBaseConfigChange(op fsnotify.Op) {
	s.coalescer.Enqueue(AppEvent{
		Type:   AppEventTypeDAGChanged,
		Reason: "base_config_" + fileEventReason(op),
	})
}

func (s *AppStreamService) handleSchedulerStateEvent(_, relPath string, op fsnotify.Op) {
	switch filepath.ToSlash(relPath) {
	case schedulerStateFileName, schedulerPauseFileName:
	default:
		return
	}
	s.coalescer.Enqueue(AppEvent{
		Type:   AppEventTypeScheduler,
		Reason: fileEventReason(op),
	})
}

func (s *AppStreamService) handleQueueEvent(_, relPath string, op fsnotify.Op) {
	if queueName, ok := queueOfFile(relPath); ok {
		s.coalescer.Enqueue(AppEvent{
			Type:      AppEventTypeQueue,
			QueueName: queueName,
			Reason:    fileEventReason(op),
		})
	}
}

func (s *AppStreamService) handleSharedQueueEvent(_, relPath string, op fsnotify.Op) {
	// The event names no queue: each wake reads every shared queue, so the
	// changes of all of them in one window merge into one wake.
	if _, ok := queueOfFile(relPath); ok {
		s.coalescer.Enqueue(AppEvent{Type: AppEventTypeSharedQueue, Reason: fileEventReason(op)})
	}
}

// queueOfFile returns the name of the queue whose line the file at relPath,
// in a queue directory, changes. An item waits in its queue, and the
// queue's index, written after each item that joins or leaves, puts it in
// line. An admitted record holds a slot of a queue that every namespace
// shares.
func queueOfFile(relPath string) (string, bool) {
	base := filepath.Base(relPath)
	queued := strings.HasPrefix(base, "item_") || strings.HasPrefix(base, "admitted_") || base == queueIndexFileName
	if !queued || filepath.Ext(base) != ".json" {
		return "", false
	}
	// The queue's directory holds its name escaped as a record ID segment.
	queueName, _, _ := strings.Cut(persisfile.RecordIDFromPath(relPath), "/")
	return queueName, true
}

// wikiPageAttachmentsDirName is the reserved attachment subtree inside the Wiki
// directory. Files under it are attachments rather than Wiki pages and must
// not produce Wiki page invalidations.
const wikiPageAttachmentsDirName = ".attachments"

func isWikiPageAttachmentPath(relPath string) bool {
	for segment := range strings.SplitSeq(filepath.ToSlash(relPath), "/") {
		if segment == wikiPageAttachmentsDirName {
			return true
		}
	}
	return false
}

func (s *AppStreamService) handleWikiPageEvent(_, relPath string, op fsnotify.Op) {
	if filepath.Ext(relPath) != ".md" || isWikiPageAttachmentPath(relPath) {
		return
	}
	s.coalescer.Enqueue(AppEvent{
		Type:   AppEventTypeWiki,
		Path:   strings.TrimSuffix(filepath.ToSlash(relPath), ".md"),
		Reason: fileEventReason(op),
	})
}

func fileEventReason(op fsnotify.Op) string {
	switch {
	case op&fsnotify.Create != 0:
		return "created"
	case op&fsnotify.Remove != 0:
		return "removed"
	case op&fsnotify.Rename != 0:
		return "renamed"
	default:
		return "updated"
	}
}
