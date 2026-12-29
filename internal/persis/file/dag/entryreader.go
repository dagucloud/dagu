// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/filenotify"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"

	"github.com/fsnotify/fsnotify"
)

// entryReaderImpl manages DAGs on local filesystem.
type entryReaderImpl struct {
	baseConfigPath         string
	baseConfigFallback     []string // Checked on each refresh, not watched
	workspaceBaseConfigDir string
	calendarsDir           string
	baseConfigState        string
	polledInputStamps      string // Stamps a poll last found baseConfigState current at
	polledInputState       string // baseConfigState those stamps were checked against
	baseWatchPaths         []baseWatchPath
	targetDir              string
	registry               map[string]*ir.DAG
	loads                  map[string]dagFileLoad
	watchedDirs            map[string]string // the path each resolved to when watched
	lock                   sync.Mutex
	dagRepository          *persis.DAGRepository
	dagSource              *dagFileSource
	watcher                filenotify.FileWatcher
	recursive              bool
	skipDirs               []string
	skipRoots              []string
	quit                   chan struct{}
	closeOnce              sync.Once
	events                 chan persis.DAGChangeEvent
	newWatcher             func() filenotify.FileWatcher
	resyncInterval         time.Duration
	symlinkPollInterval    time.Duration
	symlinkTargets         map[string]symlinkTarget
	marker                 *ChangeMarker
	markerInterval         time.Duration
	markerRefreshGap       time.Duration
	markerSeen             markerVersions
	reportedIssues         map[string]struct{}

	// stopInit cancels the context Init works under. While it is set,
	// Init rather than Stop closes the watcher. Guarded by lock.
	stopInit context.CancelFunc
	// stopStart cancels the context Start works under. While it is set,
	// Start rather than Stop closes the watcher. Guarded by lock.
	stopStart context.CancelFunc
	// running counts the Init or Start in progress, which Stop waits for.
	running sync.WaitGroup
	// rewatch makes the next refresh add every watch again, after the
	// watcher dropped events.
	rewatch bool
	// inPlace makes the reader read the files that run in place as its
	// namespace's too. inPlaceDirs holds, sorted, the directories of those
	// it has listed, which it watches until it stops, so a file that
	// returns to its recorded path is seen at once.
	inPlace     bool
	inPlaceDirs []string
}

// EntryReaderOption customizes a filesystem DAG entry reader.
type EntryReaderOption func(*entryReaderImpl)

// withResyncInterval sets how often the reader re-reads the whole DAG
// directory regardless of watcher events or the change marker. It is the safety
// net for changes that do not go through the Dagu store, such as DAG files
// edited directly or pulled by git sync. A non-positive value disables it.
func withResyncInterval(interval time.Duration) EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.resyncInterval = interval
	}
}

// withSymlinkPollInterval sets how often the reader checks what its symlinked
// DAG files resolve to, and its base config and calendar files. A
// non-positive value disables the check.
func withSymlinkPollInterval(interval time.Duration) EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.symlinkPollInterval = interval
	}
}

// CheckBaseConfigFallback makes the reader load its DAGs again when one of
// the base config files that apply while the base config file does not
// exist changes. The reader does not watch them: it checks them on each
// event and each full re-read.
func CheckBaseConfigFallback(files ...string) EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.baseConfigFallback = files
	}
}

// IncludeFilesInPlace makes the reader also read the files that run in
// place as its namespace's, which its DAG repository lists outside the DAG
// directory, and watch the directories that hold them. The reader then
// reads every change through that listing, and reads those files alone
// while its DAG directory does not exist; it does not watch for the
// directory to appear.
func IncludeFilesInPlace() EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.inPlace = true
	}
}

// SkipDirectories makes recursive discovery omit the named directories
// directly under the DAG directory, so their DAGs are neither scheduled nor
// watched.
func SkipDirectories(dirs []string) EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.skipDirs = dirs
	}
}

// SkipRoots makes discovery omit the given directories, and file symlinks
// into them, wherever they lie below the DAG directory, so their DAGs are
// neither scheduled nor watched.
func SkipRoots(dirs []string) EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.skipRoots = dirs
	}
}

// WatchCalendars makes the reader load DAGs again when a calendar file in
// dir changes, so schedules follow the calendars they name.
func WatchCalendars(dir string) EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.calendarsDir = dir
	}
}

// WithChangeMarker makes the reader refresh the registry when the change
// marker of another host changes, checked every interval. Such a refresh
// starts no sooner than 15 seconds after the previous refresh ends, so a burst
// of remote edits costs a few full re-reads rather than one per check.
// path is this host's marker, as returned by ChangeMarkerPath; the reader
// ignores it because its file watches already report this host's changes. An
// empty path disables the marker and a non-positive interval selects the
// default.
func WithChangeMarker(path string, interval time.Duration) EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.marker = nil
		if path == "" {
			return
		}
		er.marker = NewChangeMarker(path)
		if interval <= 0 {
			interval = defaultChangeMarkerInterval
		}
		er.markerInterval = interval
	}
}

// markerSignalsChange polls the change markers and reports whether the registry
// should be refreshed, which is when another host's marker is new or changed.
func (er *entryReaderImpl) markerSignalsChange(ctx context.Context) bool {
	next, changed := er.marker.poll(ctx, er.markerSeen)
	er.markerSeen = next
	return changed
}

// withMarkerRefreshGap sets the minimum time between refreshes triggered by
// change markers.
func withMarkerRefreshGap(gap time.Duration) EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.markerRefreshGap = gap
	}
}

// WithWatcher makes the reader take its file watcher from factory. The
// reader closes the watcher it takes when it stops.
func WithWatcher(factory func() filenotify.FileWatcher) EntryReaderOption {
	return func(er *entryReaderImpl) {
		er.newWatcher = factory
	}
}

const (
	// defaultChangeMarkerInterval is how often the change marker is checked.
	defaultChangeMarkerInterval = 5 * time.Second
	// defaultMarkerRefreshGap is the minimum time from the end of a refresh to
	// a refresh triggered by a change marker. Each refresh re-reads every DAG,
	// and the shared index is rebuilt after every store write, so sustained
	// remote edits would otherwise keep a large registry refreshing.
	defaultMarkerRefreshGap = 15 * time.Second
	// defaultResyncInterval is the full re-read period. The change marker covers
	// edits made through Dagu on another host; this covers edits made by other
	// tools (git, kubectl cp, editors), which native file watches also miss on a
	// network file system.
	defaultResyncInterval = 5 * time.Minute
	// defaultSymlinkPollInterval is how often symlinked DAG files are checked
	// for a new target, and base config and calendar files for a change.
	// Directory watches can miss both: a target can be outside the watched
	// directories, kqueue reports nothing when a link is re-pointed under the
	// same name, and a busy kqueue can miss a link's target being created.
	defaultSymlinkPollInterval = 5 * time.Second
	// watchStallTime is how long a failed Add must have waited for a
	// refresh to add no more watches until the next one.
	watchStallTime = time.Second
	// minStampAge is how long before its load a file must have been last
	// modified for a later load to trust an unchanged stamp. File systems
	// record modification times in ticks of up to 2s, so a write in the same
	// tick as the load can leave the stamp unchanged.
	minStampAge = 5 * time.Second
)

type dagFileStamp struct {
	size    int64
	modTime int64
}

// symlinkTarget is the file a symlinked DAG file resolved to when observed.
// The zero value records a link that did not resolve.
type symlinkTarget struct {
	path  string
	stamp dagFileStamp
}

// dagFileLoad records what a registry entry was loaded from, so a full refresh
// can keep the entry while none of it has changed.
type dagFileLoad struct {
	stamp dagFileStamp
	// statAt is when stamp was taken, before the load, in Unix nanoseconds.
	statAt int64
	// baseState describes the base configs the entry was loaded with.
	baseState string
}

type registryState struct {
	dags   map[string]*ir.DAG
	loads  map[string]dagFileLoad
	issues []string
	// inPlaceDirs holds the directories of the files that run in place
	// among dags, sorted.
	inPlaceDirs []string
}

// NewFileEntryReader creates a filesystem DAG entry reader.
func NewFileEntryReader(dir string, dagRepository *persis.DAGRepository, recursive bool, baseConfigPath, workspaceBaseConfigDir string, opts ...EntryReaderOption) *entryReaderImpl {
	er := &entryReaderImpl{
		targetDir:              dir,
		baseConfigPath:         baseConfigPath,
		workspaceBaseConfigDir: workspaceBaseConfigDir,
		registry:               make(map[string]*ir.DAG),
		loads:                  make(map[string]dagFileLoad),
		watchedDirs:            make(map[string]string),
		dagRepository:          dagRepository,
		dagSource:              newDAGFileSource(dir, dagRepository),
		recursive:              recursive,
		quit:                   make(chan struct{}),
		events:                 make(chan persis.DAGChangeEvent, 64),
		newWatcher:             func() filenotify.FileWatcher { return filenotify.New(time.Minute) },
		resyncInterval:         defaultResyncInterval,
		symlinkPollInterval:    defaultSymlinkPollInterval,
		markerRefreshGap:       defaultMarkerRefreshGap,
	}
	for _, opt := range opts {
		opt(er)
	}
	return er
}

// Init loads the initial DAG registry and starts watching the target directory.
// Once Stop has run, it loads the registry without watching. A Stop that runs
// meanwhile cuts the load short.
func (er *entryReaderImpl) Init(ctx context.Context) (err error) {
	for _, path := range []*string{&er.targetDir, &er.baseConfigPath, &er.workspaceBaseConfigDir, &er.calendarsDir} {
		if *path != "" {
			absolute, err := filepath.Abs(*path)
			if err != nil {
				return err
			}
			*path = absolute
		}
	}
	ctx, end := er.beginInit(ctx)
	defer func() { end(err) }()

	er.baseConfigState = er.describeInputState()
	// Read the marker before loading so a change made while loading is seen by
	// the next poll.
	er.markerSeen, _ = er.marker.poll(ctx, nil)
	if er.recursive || er.inPlace {
		return er.initListed(ctx)
	}

	er.lock.Lock()
	er.watcher = er.openWatcher()
	if err := er.addInitialWatches(ctx, []string{er.targetDir}); err != nil {
		er.lock.Unlock()
		return err
	}
	er.symlinkTargets = er.observeSymlinkTargets()
	er.lock.Unlock()

	// Stop takes the lock to end the load, so the load runs without it.
	dags, loads, err := er.loadInitial(ctx)
	if err != nil {
		return fmt.Errorf("failed to initialize DAGs: %w", err)
	}

	er.lock.Lock()
	er.registry = dags
	er.loads = loads
	er.lock.Unlock()
	return nil
}

// beginInit returns the context Init works under, which Stop cancels, and
// the function Init calls with its result as it returns. Stop waits for that
// call, which closes the watcher of an Init that failed or that Stop cut
// short, so a reader then holds no watch and a later Init watches afresh. An
// Init that begins once Stop has run opens no watcher and Stop does not wait
// for it.
func (er *entryReaderImpl) beginInit(ctx context.Context) (context.Context, func(error)) {
	er.lock.Lock()
	defer er.lock.Unlock()
	if er.stopped() {
		return ctx, func(error) {}
	}
	ctx, cancel := context.WithCancel(ctx)
	er.stopInit = cancel
	er.running.Add(1)
	return ctx, func(err error) {
		defer er.running.Done()
		defer cancel()
		er.lock.Lock()
		er.stopInit = nil
		var watcher filenotify.FileWatcher
		if err != nil || er.stopped() {
			watcher, er.watcher = er.watcher, nil
			clear(er.watchedDirs)
		}
		er.lock.Unlock()
		if watcher != nil {
			_ = watcher.Close()
		}
	}
}

// Start forwards watcher events into registry updates until the reader stops.
func (er *entryReaderImpl) Start(ctx context.Context) {
	er.lock.Lock()
	if er.stopped() {
		er.lock.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	er.stopStart = cancel
	er.running.Add(1)
	er.lock.Unlock()
	defer er.running.Done()
	// The watcher is closed only once nothing adds or removes a watch: on
	// Windows, a Remove that races Close waits forever. Start then owns no
	// watcher, so a Stop after it closes one that a later Init opens, as a
	// scheduler reusing the reader does.
	defer func() {
		er.lock.Lock()
		watcher := er.watcher
		er.watcher = nil
		er.stopStart = nil
		er.lock.Unlock()
		_ = watcher.Close()
		cancel()
	}()
	defer func() {
		if r := recover(); r != nil {
			logger.Error(ctx, "Entry reader watcher panicked", tag.Error(fmt.Errorf("%v", r)))
		}
	}()
	er.watch(ctx)
}

const registryRefreshDelay = 75 * time.Millisecond

func (er *entryReaderImpl) watch(ctx context.Context) {
	var refreshTimer *time.Timer
	var refresh <-chan time.Time
	scheduleRefresh := func() {
		if refreshTimer == nil {
			refreshTimer = time.NewTimer(registryRefreshDelay)
			refresh = refreshTimer.C
			return
		}
		if !refreshTimer.Stop() {
			select {
			case <-refreshTimer.C:
			default:
			}
		}
		refreshTimer.Reset(registryRefreshDelay)
		refresh = refreshTimer.C
	}
	defer func() {
		if refreshTimer != nil {
			refreshTimer.Stop()
		}
	}()

	// Watches only see writes made on this host; on a network file system the
	// rest is picked up by re-reading the directory on a timer.
	var resync <-chan time.Time
	if er.resyncInterval > 0 {
		resyncTicker := time.NewTicker(er.resyncInterval)
		defer resyncTicker.Stop()
		resync = resyncTicker.C
	}

	var symlinkPoll <-chan time.Time
	if er.symlinkPollInterval > 0 {
		symlinkTicker := time.NewTicker(er.symlinkPollInterval)
		defer symlinkTicker.Stop()
		symlinkPoll = symlinkTicker.C
	}

	var markerPoll <-chan time.Time
	if er.marker != nil && er.markerInterval > 0 {
		markerTicker := time.NewTicker(er.markerInterval)
		defer markerTicker.Stop()
		markerPoll = markerTicker.C
	}
	// A marker change that arrives within markerRefreshGap of the end of the
	// previous refresh is deferred, not dropped. The gap runs from the end so
	// that a slow re-read of a large registry cannot use it up.
	var lastRefreshEnd time.Time
	var deferredMarkerRefresh <-chan time.Time
	// A watch Init could not add is added by a refresh at once.
	if er.rewatch {
		scheduleRefresh()
	}
	refreshAfterGap := func() {
		if wait := er.markerRefreshGap - time.Since(lastRefreshEnd); wait > 0 {
			deferredMarkerRefresh = time.After(wait)
			return
		}
		scheduleRefresh()
	}

	for {
		// Select picks among ready cases at random, so a stop that comes
		// with other work ready lets at most the one picked run.
		if ctx.Err() != nil {
			return
		}
		select {
		case <-er.quit:
			return
		case <-ctx.Done():
			return
		case <-resync:
			scheduleRefresh()
		case <-symlinkPoll:
			// A pending refresh observes the inputs and links itself, and
			// rescheduling it would postpone it.
			if refresh == nil && (er.polledInputsChanged() ||
				!maps.Equal(er.observeSymlinkTargets(), er.symlinkTargets)) {
				scheduleRefresh()
			}
		case <-markerPoll:
			if !er.markerSignalsChange(ctx) || deferredMarkerRefresh != nil {
				continue
			}
			refreshAfterGap()
		case <-deferredMarkerRefresh:
			// A refresh may have ended since the timer was set.
			deferredMarkerRefresh = nil
			refreshAfterGap()
		case event, ok := <-er.watcher.Events():
			if !ok {
				return
			}
			if isHiddenTempFile(event.Name) {
				continue
			}
			if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
				// Native watches disappear with their directory, even if its name is reused.
				for dir := range er.watchedDirs {
					if pathWithin(dir, event.Name) {
						if ctx.Err() != nil {
							return
						}
						_ = er.watcher.Remove(dir)
						delete(er.watchedDirs, dir)
					}
				}
			}
			// A stopped reader reads nothing more.
			if ctx.Err() != nil {
				return
			}
			// A symlink target or its link directory can change without an event
			// named after the configured base file.
			baseState := er.describeInputState()
			if baseState != er.baseConfigState {
				er.baseConfigState = baseState
				scheduleRefresh()
				continue
			}
			switch {
			case er.isBaseConfigEvent(event), er.isInPlaceEvent(event):
				scheduleRefresh()
			case !pathWithin(event.Name, er.targetDir), pathWithin(event.Name, er.workspaceBaseConfigDir):
				continue
			case er.recursive || er.inPlace:
				if needsRecursiveRefresh(event) {
					scheduleRefresh()
				}
			case isDAGFile(event.Name):
				er.handleFSEvent(ctx, event)
			}
		case <-refresh:
			refresh = nil
			if err := er.refreshRegistry(ctx); err != nil {
				logger.Error(ctx, "Failed to refresh DAG registry", tag.Error(err))
			}
			lastRefreshEnd = time.Now()
		case err, ok := <-er.watcher.Errors():
			if !ok {
				return
			}
			logger.Error(ctx, "Watcher error", tag.Error(err))
			// Dropped events may have named DAG files, so the directory is
			// read again rather than at the next resync. They may also have
			// removed a directory that was made again since, whose watch is
			// gone, so that read watches every directory again.
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				er.rewatch = true
				scheduleRefresh()
			}
		}
	}
}

// hiddenTempNamePattern matches a hidden name that ends in .tmp.<digits>,
// such as Git sync's .dagu-sync.tmp.<digits>.
var hiddenTempNamePattern = regexp.MustCompile(`^\..*\.tmp\.[0-9]+$`)

// isHiddenTempFile reports whether path names the temporary file of a write
// that is renamed over its target. The rename raises an event under the
// target's name, so the temporary file's own events tell nothing. Discovery
// skips hidden directories, so no such name holds a DAG or a watch.
func isHiddenTempFile(path string) bool {
	return hiddenTempNamePattern.MatchString(filepath.Base(path))
}

// needsRecursiveRefresh ignores writes to files that hold no DAG, such as test
// files. A create, remove, or rename may name a directory, whatever its name.
func needsRecursiveRefresh(event fsnotify.Event) bool {
	if isDAGFile(event.Name) {
		return true
	}
	return event.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0
}

// handleFSEvent processes a filesystem event and emits a persis.DAGChangeEvent.
func (er *entryReaderImpl) handleFSEvent(ctx context.Context, event fsnotify.Event) {
	if ctx.Err() != nil {
		return
	}
	fileName := filepath.Base(event.Name)

	if event.Op&(fsnotify.Create|fsnotify.Write) != 0 {
		er.reloadDAGFile(ctx, fileName, event.Name)
		return
	}

	if event.Op&(fsnotify.Rename|fsnotify.Remove) != 0 {
		snapshot, err := er.dagSource.snapshot(ctx, fileName)
		if err != nil {
			logger.Error(ctx, "DAG load failed",
				tag.Error(err),
				tag.File(event.Name))
			return
		}
		if snapshot.exists {
			er.applyDAGFileSnapshot(ctx, fileName, snapshot)
			logger.Info(ctx, "DAG added/updated", tag.Name(fileName))
			return
		}

		er.removeDAGFile(ctx, fileName)
	}
}

// reloadDAGFile reloads a create/write event when the file still snapshots as present.
func (er *entryReaderImpl) reloadDAGFile(ctx context.Context, fileName, eventName string) {
	snapshot, err := er.dagSource.snapshot(ctx, fileName)
	if err != nil {
		logger.Error(ctx, "DAG load failed",
			tag.Error(err),
			tag.File(eventName))
		return
	}
	if snapshot.blocked {
		// A label written into a loaded file blocks it at once.
		er.removeDAGFile(ctx, fileName)
		return
	}
	if !snapshot.exists {
		return
	}

	er.applyDAGFileSnapshot(ctx, fileName, snapshot)
	logger.Info(ctx, "DAG added/updated", tag.Name(fileName))
}

// applyDAGFileSnapshot stores a loaded DAG and emits the matching add/update events.
func (er *entryReaderImpl) applyDAGFileSnapshot(ctx context.Context, fileName string, snapshot dagFileSnapshot) {
	dag := snapshot.dag
	// Determine add vs update by checking registry before updating
	er.lock.Lock()
	oldDAG, existed := er.registry[fileName]
	var oldDAGName string
	if existed && oldDAG.Name != dag.Name {
		oldDAGName = oldDAG.Name
	}
	er.registry[fileName] = dag
	if er.loads == nil {
		er.loads = make(map[string]dagFileLoad)
	}
	er.loads[fileName] = er.snapshotLoad(snapshot)
	er.lock.Unlock()

	// If the DAG name changed, emit delete for the old name first
	if oldDAGName != "" {
		er.sendEvent(ctx, persis.DAGChangeEvent{
			Type: persis.DAGChangeDeleted,
			DAGEntry: persis.DAGEntry{
				DefinitionID: definitionIDForFile(fileName),
				DAG:          oldDAG,
			},
		})
	}

	changeType := persis.DAGChangeAdded
	if existed && oldDAGName == "" {
		changeType = persis.DAGChangeUpdated
	}
	er.sendEvent(ctx, persis.DAGChangeEvent{
		Type: changeType,
		DAGEntry: persis.DAGEntry{
			DefinitionID: definitionIDForFile(fileName),
			DAG:          dag,
		},
	})
}

// snapshotLoad records how a watcher snapshot was loaded. The watch loop keeps
// baseConfigState current before it handles a DAG file event.
func (er *entryReaderImpl) snapshotLoad(snapshot dagFileSnapshot) dagFileLoad {
	return dagFileLoad{stamp: snapshot.stamp, statAt: snapshot.statAt, baseState: er.baseConfigState}
}

// removeDAGFile drops a confirmed-absent DAG file from the registry.
func (er *entryReaderImpl) removeDAGFile(ctx context.Context, fileName string) {
	// Capture DAG name from registry before deleting
	er.lock.Lock()
	dag, existed := er.registry[fileName]
	delete(er.registry, fileName)
	delete(er.loads, fileName)
	er.lock.Unlock()

	if !existed {
		return
	}
	if dag != nil {
		er.sendEvent(ctx, persis.DAGChangeEvent{
			Type: persis.DAGChangeDeleted,
			DAGEntry: persis.DAGEntry{
				DefinitionID: definitionIDForFile(fileName),
				DAG:          dag,
			},
		})
	}
	logger.Info(ctx, "DAG removed", tag.Name(fileName))
}

// sendEvent sends a persis.DAGChangeEvent on the channel.
// Returns immediately if the entry reader is shutting down or the context is cancelled.
func (er *entryReaderImpl) sendEvent(ctx context.Context, event persis.DAGChangeEvent) {
	if er.events == nil {
		return
	}
	select {
	case er.events <- event:
	case <-er.quit:
	case <-ctx.Done():
	}
}

// Stop ends Start, or the Init in progress, cutting short the work under
// way, and prevents future event sends. It returns once that Start or Init
// has returned and closed the watcher, so a stopped reader holds no watch
// and no longer reads or writes the DAG directory. When neither is running,
// Stop closes the watcher itself.
func (er *entryReaderImpl) Stop() {
	er.lock.Lock()
	er.closeOnce.Do(func() {
		switch {
		case er.stopStart != nil:
			er.stopStart()
		case er.stopInit != nil:
			er.stopInit()
		case er.watcher != nil:
			_ = er.watcher.Close()
		}
		// Closed after the cancel, so work that sees quit closed also sees
		// its context end.
		close(er.quit)
	})
	er.lock.Unlock()
	// Init and Start take the lock as they work, so Stop waits for them
	// unlocked.
	er.running.Wait()
}

// stopped reports whether Stop has run. The caller holds lock.
func (er *entryReaderImpl) stopped() bool {
	select {
	case <-er.quit:
		return true
	default:
		return false
	}
}

// openWatcher returns the watcher Init watches through. A stopped reader
// gets one that watches nothing, since no Start would close a watcher it
// opened. The caller holds lock.
func (er *entryReaderImpl) openWatcher() filenotify.FileWatcher {
	if er.stopped() {
		return stoppedWatcher{}
	}
	return er.newWatcher()
}

// stoppedWatcher watches nothing and holds no handle.
type stoppedWatcher struct{}

func (stoppedWatcher) Events() <-chan fsnotify.Event { return nil }
func (stoppedWatcher) Errors() <-chan error          { return nil }
func (stoppedWatcher) Add(string) error              { return nil }
func (stoppedWatcher) Remove(string) error           { return nil }
func (stoppedWatcher) Close() error                  { return nil }

// Entries returns the currently loaded DAG metadata.
func (er *entryReaderImpl) Entries() []persis.DAGEntry {
	er.lock.Lock()
	defer er.lock.Unlock()

	entries := make([]persis.DAGEntry, 0, len(er.registry))
	for fileName, dag := range er.registry {
		entries = append(entries, persis.DAGEntry{DefinitionID: definitionIDForFile(fileName), DAG: dag})
	}
	return entries
}

func (er *entryReaderImpl) Events() <-chan persis.DAGChangeEvent {
	return er.events
}

func definitionIDForFile(fileName string) string {
	base := filepath.Base(filepath.FromSlash(fileName))
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// initListed loads the registry from the DAG repository's listing, as each
// full refresh does.
func (er *entryReaderImpl) initListed(ctx context.Context) error {
	// Stop reads the watcher under lock, so it never closes the watcher
	// while the watches are being added.
	er.lock.Lock()
	er.watcher = er.openWatcher()

	scannedAt := time.Now()
	scan, err := er.discover()
	if err != nil {
		er.lock.Unlock()
		return fmt.Errorf("failed to initialize DAGs: %w", err)
	}
	if err := er.addInitialWatches(ctx, scan.Dirs); err != nil {
		er.lock.Unlock()
		return err
	}
	er.symlinkTargets = er.observeSymlinkTargets()
	er.lock.Unlock()

	state, err := er.loadRegistry(ctx, scan, scannedAt, er.baseConfigState)
	if err != nil {
		return fmt.Errorf("failed to initialize DAGs: %w", err)
	}
	er.reportIssues(ctx, state.issues)

	er.lock.Lock()
	defer er.lock.Unlock()
	er.registry = state.dags
	er.loads = state.loads
	er.inPlaceDirs = state.inPlaceDirs
	return er.addInitialWatches(ctx, state.inPlaceDirs)
}

// discover lists the DAG files of the DAG directory. A reader of the files
// that run in place finds none while the directory does not exist.
func (er *entryReaderImpl) discover() (DiscoveryResult, error) {
	scan, err := Discover(er.targetDir, DiscoveryOptions{Recursive: er.recursive, SkipDirs: er.skipDirs, SkipRoots: er.skipRoots})
	if er.inPlace && errors.Is(err, fs.ErrNotExist) {
		return DiscoveryResult{}, nil
	}
	return scan, err
}

// isInPlaceEvent reports whether event names a DAG file in a directory that
// holds a file that runs in place as the reader's namespace's. Any such file
// may be one that returns to its recorded path.
func (er *entryReaderImpl) isInPlaceEvent(event fsnotify.Event) bool {
	if len(er.inPlaceDirs) == 0 || !isDAGFile(event.Name) || pathWithin(event.Name, er.targetDir) {
		return false
	}
	_, found := slices.BinarySearch(er.inPlaceDirs, filepath.Dir(event.Name))
	return found
}

func (er *entryReaderImpl) refreshRegistry(ctx context.Context) error {
	// A canceled refresh, as when the reader stops, reads nothing more. The
	// scans and the watches do not check ctx, so the refresh checks it
	// before each step.
	if err := ctx.Err(); err != nil {
		return err
	}
	scannedAt := time.Now()
	// Observed before the scan, so an input or link changed during the refresh
	// no longer matches, and kept only once the refresh succeeds, so a failed
	// one is retried by the next symlink poll.
	baseState := er.describeInputState()
	symlinkTargets := er.observeSymlinkTargets()
	if err := ctx.Err(); err != nil {
		return err
	}
	scan, err := er.discover()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	er.syncWatches(ctx, slices.Concat(scan.Dirs, er.inPlaceDirs))
	if err := ctx.Err(); err != nil {
		return err
	}

	state, err := er.loadRegistry(ctx, scan, scannedAt, baseState)
	if err != nil {
		return err
	}
	er.reportIssues(ctx, state.issues)
	dirs := slices.Compact(slices.Sorted(slices.Values(slices.Concat(er.inPlaceDirs, state.inPlaceDirs))))
	if !slices.Equal(dirs, er.inPlaceDirs) {
		er.inPlaceDirs = dirs
		er.syncWatches(ctx, slices.Concat(scan.Dirs, er.inPlaceDirs))
	}

	events := er.replaceRegistry(state)
	er.baseConfigState = baseState
	er.symlinkTargets = symlinkTargets
	for i, event := range events {
		// The events of one refresh form one change.
		event.More = i < len(events)-1
		er.sendEvent(ctx, event)
	}
	return nil
}

// reportIssues logs the DAGs a full refresh excluded. An issue is logged as an
// error when it first appears and at debug level while it persists, so the
// periodic refresh does not repeat the same errors.
func (er *entryReaderImpl) reportIssues(ctx context.Context, issues []string) {
	reported := make(map[string]struct{}, len(issues))
	for _, issue := range issues {
		reported[issue] = struct{}{}
		if _, seen := er.reportedIssues[issue]; seen {
			logger.Debug(ctx, "DAG excluded from scheduler", tag.Error(errors.New(issue)))
			continue
		}
		logger.Error(ctx, "DAG excluded from scheduler", tag.Error(errors.New(issue)))
	}
	er.reportedIssues = reported
}

// resolveDirs returns, by directory, the path each of dirs resolves to,
// or the directory itself when it cannot be resolved. A directory that is
// not a symlink, below one of dirs, resolves below what that one resolves
// to, which costs one lstat rather than one per path element.
func resolveDirs(dirs []string) map[string]string {
	sorted := slices.Clone(dirs)
	slices.Sort(sorted) // a parent sorts before what is below it
	resolved := make(map[string]string, len(sorted))
	for _, dir := range sorted {
		if parent, ok := resolved[filepath.Dir(dir)]; ok {
			if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink == 0 {
				resolved[dir] = filepath.Join(parent, filepath.Base(dir))
				continue
			}
		}
		resolved[dir] = dir
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			resolved[dir] = real
		}
	}
	return resolved
}

func (er *entryReaderImpl) syncWatches(ctx context.Context, dirs []string) {
	dirs, err := er.withBaseWatchDirs(dirs)
	if err != nil {
		logger.Error(ctx, "Failed to discover base config watches", tag.Error(err))
		return
	}
	next := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		next[dir] = struct{}{}
	}
	rewatch := er.rewatch
	er.rewatch = false
	// A canceled refresh, as when the reader stops, changes no more
	// watches, and the next refresh adds them all again.
	canceled := func() bool {
		if ctx.Err() == nil {
			return false
		}
		er.rewatch = true
		return true
	}
	if canceled() {
		return
	}
	resolved := resolveDirs(dirs)
	for _, dir := range dirs {
		if was, exists := er.watchedDirs[dir]; exists && !rewatch {
			if was == resolved[dir] {
				continue
			}
			if canceled() {
				return
			}
			// The path resolves elsewhere now, through a symlink on it,
			// and a watch stays on the directory it resolved to, so it is
			// watched afresh.
			_ = er.watcher.Remove(dir)
			delete(er.watchedDirs, dir)
		}
		if canceled() {
			return
		}
		started := time.Now()
		if err := er.watcher.Add(dir); err != nil {
			logger.Error(ctx, "Failed to watch DAG directory", tag.Dir(dir), tag.Error(err))
			// The next refresh adds every watch again; a watch held from
			// before is kept meanwhile. An Add that waited long, as on a
			// watcher busy with a stalled file system, ends this pass, so
			// one refresh waits at most that long.
			er.rewatch = true
			if time.Since(started) >= watchStallTime {
				break
			}
			continue
		}
		er.watchedDirs[dir] = resolved[dir]
	}

	for dir := range er.watchedDirs {
		if _, exists := next[dir]; exists {
			continue
		}
		if canceled() {
			return
		}
		_ = er.watcher.Remove(dir)
		delete(er.watchedDirs, dir)
	}
}

// loadRegistry loads every listed DAG, keeping registry entries that loading
// again would not change. scan is the target directory as seen at scannedAt,
// before the listing. baseState describes the base configs as seen before the
// load, so a change to them during the load makes the next refresh load again.
func (er *entryReaderImpl) loadRegistry(ctx context.Context, scan DiscoveryResult, scannedAt time.Time, baseState string) (registryState, error) {
	scanned := make(map[string]DiscoveredFile, len(scan.Files))
	for _, file := range scan.Files {
		scanned[file.RelPath] = file
	}

	// The listing scans the DAG directory again, which does not check ctx.
	if err := ctx.Err(); err != nil {
		return registryState{}, err
	}
	paginator := pagination.NewPaginator(1, math.MaxInt)
	result, issues, err := er.dagRepository.List(ctx, persis.DAGListOptions{Paginator: &paginator})
	if err != nil {
		return registryState{}, err
	}

	dags := make(map[string]*ir.DAG, len(result.Items))
	loads := make(map[string]dagFileLoad, len(result.Items))
	inPlaceDirs := make(map[string]struct{})
	for _, listedDAG := range result.Items {
		// A canceled load, as when the reader stops, reads no more DAGs.
		if err := ctx.Err(); err != nil {
			return registryState{}, err
		}
		if er.isBaseConfigEvent(fsnotify.Event{Name: listedDAG.Location}) {
			continue
		}
		relPath, err := filepath.Rel(er.targetDir, listedDAG.Location)
		outside := err != nil || relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator))
		if outside && er.inPlace {
			// The repository lists no file outside the DAG directory but
			// one that runs in place. Its directory is watched also while
			// it fails to load, so a fix to it is seen.
			inPlaceDirs[filepath.Dir(listedDAG.Location)] = struct{}{}
		}
		if len(listedDAG.BuildErrors) > 0 {
			issues = append(issues,
				fmt.Sprintf("reading %s failed: %s", listedDAG.FileName(), errors.Join(listedDAG.BuildErrors...)))
			continue
		}
		if outside && !er.inPlace {
			issues = append(issues,
				fmt.Sprintf("DAG path is outside the discovery directory: %s", listedDAG.Location))
			continue
		}
		key := filepath.ToSlash(relPath)
		locator := key
		if !strings.Contains(locator, "/") {
			locator = "./" + locator
		}
		if outside {
			// A file that runs in place is read by its path.
			key, locator = filepath.ToSlash(listedDAG.Location), listedDAG.Location
		}
		// The stamp is always taken before loading: a write that lands in
		// between must still look like a change to the next refresh.
		load := dagFileLoad{baseState: baseState}
		if file, ok := scanned[key]; ok {
			load.stamp = dagFileStamp{size: file.Size, modTime: file.ModTime}
			load.statAt = scannedAt.UnixNano()
			if dag, prev, ok := er.reusableDAG(key, file.ResolvedPath, load); ok {
				dags[key] = dag
				loads[key] = prev
				continue
			}
		} else {
			// Missing from the scan, such as a file created after it or a
			// symlink the scan skips.
			load.statAt = time.Now().UnixNano()
			info, err := os.Stat(listedDAG.Location)
			if err != nil {
				issues = append(issues, fmt.Sprintf("reading %s failed: %s", key, err))
				continue
			}
			load.stamp = dagFileStamp{size: info.Size(), modTime: info.ModTime().UnixNano()}
			// A file that runs in place lies where its record names it,
			// with its links resolved.
			if outside {
				if dag, prev, ok := er.reusableDAG(key, listedDAG.Location, load); ok {
					dags[key] = dag
					loads[key] = prev
					continue
				}
			}
		}
		dag, err := er.dagRepository.GetMetadata(ctx, locator)
		if err != nil {
			// A load that the end of ctx cut short says nothing of the DAG.
			if ctx.Err() != nil {
				return registryState{}, ctx.Err()
			}
			issues = append(issues, fmt.Sprintf("reading %s failed: %s", key, err))
			continue
		}

		dags[key] = dag
		loads[key] = load
	}
	sort.Strings(issues)
	return registryState{
		dags:        dags,
		loads:       loads,
		issues:      issues,
		inPlaceDirs: slices.Sorted(maps.Keys(inPlaceDirs)),
	}, nil
}

// describeInputState describes the base configs and calendar files the
// loaded DAGs depend on.
func (er *entryReaderImpl) describeInputState() string {
	return describeDefinitionInputState(er.baseConfigPath, er.workspaceBaseConfigDir, er.calendarsDir) +
		describeBaseConfigFallbackState(er.baseConfigPath, er.baseConfigFallback)
}

// polledInputsChanged reports whether the inputs no longer match
// baseConfigState. Their content is read only once their stamps change, so
// an idle poll does not read every calendar file each time.
func (er *entryReaderImpl) polledInputsChanged() bool {
	// Taken first, so a change made during the check alters the next stamps.
	stamps := er.describeInputStamps()
	if stamps == er.polledInputStamps && er.baseConfigState == er.polledInputState {
		return false
	}
	if er.describeInputState() != er.baseConfigState {
		return true
	}
	er.polledInputStamps, er.polledInputState = stamps, er.baseConfigState
	return false
}

// describeInputStamps describes the inputs by size and modification time.
func (er *entryReaderImpl) describeInputStamps() string {
	return describeBaseConfigStateSet(er.baseConfigPath, er.workspaceBaseConfigDir) +
		"|calendars=" + describeCalendarsStamps(er.calendarsDir) +
		describeBaseConfigFallbackState(er.baseConfigPath, er.baseConfigFallback)
}

// scheduleCalendarDigests identifies the calendars bound to a DAG's start
// schedules, so a calendar edit counts as a change to the DAGs using it.
func scheduleCalendarDigests(dag *ir.DAG) []string {
	var digests []string
	for _, sched := range dag.Schedule {
		if cal, ok := sched.BoundCalendar(); ok {
			digests = append(digests, cal.Digest)
		}
	}
	return digests
}

// reusableDAG returns the registry entry for key, and how it was loaded, when
// loading the file again would give the same DAG: the file still has the
// resolved target, stamp and base configs of the earlier load, and had not
// been modified for minStampAge before that load.
func (er *entryReaderImpl) reusableDAG(key, resolvedPath string, current dagFileLoad) (*ir.DAG, dagFileLoad, bool) {
	er.lock.Lock()
	defer er.lock.Unlock()

	dag, ok := er.registry[key]
	prev := er.loads[key]
	if !ok || dag == nil || dag.SourceFile != resolvedPath ||
		prev.stamp != current.stamp || prev.baseState != current.baseState ||
		prev.stamp.modTime > prev.statAt-int64(minStampAge) {
		return nil, dagFileLoad{}, false
	}
	return dag, prev, true
}

func (er *entryReaderImpl) replaceRegistry(state registryState) []persis.DAGChangeEvent {
	er.lock.Lock()
	defer er.lock.Unlock()

	oldKeys := sortedRegistryKeys(er.registry)
	newKeys := sortedRegistryKeys(state.dags)
	events := make([]persis.DAGChangeEvent, 0)
	for _, key := range oldKeys {
		if _, exists := state.dags[key]; exists {
			continue
		}
		if oldDAG := er.registry[key]; oldDAG != nil {
			events = append(events, persis.DAGChangeEvent{
				Type: persis.DAGChangeDeleted,
				DAGEntry: persis.DAGEntry{
					DefinitionID: definitionIDForFile(key),
					DAG:          oldDAG,
				},
			})
		}
	}
	for _, key := range newKeys {
		dag := state.dags[key]
		oldDAG, existed := er.registry[key]
		if !existed {
			events = append(events, persis.DAGChangeEvent{
				Type: persis.DAGChangeAdded,
				DAGEntry: persis.DAGEntry{
					DefinitionID: definitionIDForFile(key),
					DAG:          dag,
				},
			})
			continue
		}
		if oldDAG.Name != dag.Name {
			events = append(events,
				persis.DAGChangeEvent{Type: persis.DAGChangeDeleted, DAGEntry: persis.DAGEntry{DefinitionID: definitionIDForFile(key), DAG: oldDAG}},
				persis.DAGChangeEvent{Type: persis.DAGChangeAdded, DAGEntry: persis.DAGEntry{DefinitionID: definitionIDForFile(key), DAG: dag}},
			)
			continue
		}
		// A reload can change the DAG without changing the stamp, such as a
		// symlink retargeted to a file of the same size and time.
		if er.loads[key].stamp != state.loads[key].stamp || oldDAG.SourceFile != dag.SourceFile ||
			!bytes.Equal(oldDAG.YamlData, dag.YamlData) || !bytes.Equal(oldDAG.BaseConfigData, dag.BaseConfigData) ||
			!slices.Equal(scheduleCalendarDigests(oldDAG), scheduleCalendarDigests(dag)) {
			events = append(events, persis.DAGChangeEvent{
				Type: persis.DAGChangeUpdated,
				DAGEntry: persis.DAGEntry{
					DefinitionID: definitionIDForFile(key),
					DAG:          dag,
				},
			})
		}
	}

	er.registry = state.dags
	er.loads = state.loads
	return events
}

// observeSymlinkTargets returns, by link path, what each symlinked DAG file in
// the watched DAG directories resolves to.
func (er *entryReaderImpl) observeSymlinkTargets() map[string]symlinkTarget {
	targets := make(map[string]symlinkTarget)
	for dir := range er.watchedDirs {
		if !pathWithin(dir, er.targetDir) {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink == 0 || !isDAGFile(entry.Name()) {
				continue
			}
			link := filepath.Join(dir, entry.Name())
			var target symlinkTarget
			if resolved, err := filepath.EvalSymlinks(link); err == nil {
				if info, err := os.Stat(resolved); err == nil {
					target = symlinkTarget{
						path:  resolved,
						stamp: dagFileStamp{size: info.Size(), modTime: info.ModTime().UnixNano()},
					}
				}
			}
			targets[link] = target
		}
	}
	return targets
}

func sortedRegistryKeys(registry map[string]*ir.DAG) []string {
	keys := make([]string, 0, len(registry))
	for key := range registry {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// loadInitial loads the DAG files of the target directory through the same
// stable snapshot path as watcher events. A load that the end of ctx cuts
// short returns the error of ctx.
func (er *entryReaderImpl) loadInitial(ctx context.Context) (map[string]*ir.DAG, map[string]dagFileLoad, error) {
	logger.Info(ctx, "Loading DAGs", tag.Dir(er.targetDir))
	fis, err := os.ReadDir(er.targetDir)
	if err != nil {
		logger.Error(ctx, "Failed to read DAG directory",
			tag.Dir(er.targetDir),
			tag.Error(err),
		)
		return nil, nil, err
	}

	registry := make(map[string]*ir.DAG)
	loads := make(map[string]dagFileLoad)
	var dags []string
	for _, fi := range fis {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if isDAGFile(fi.Name()) && !er.isBaseConfigEvent(fsnotify.Event{Name: filepath.Join(er.targetDir, fi.Name())}) {
			snapshot, err := er.dagSource.snapshot(ctx, fi.Name())
			if err != nil {
				// A load that the end of ctx cut short says nothing of the DAG.
				if ctx.Err() != nil {
					return nil, nil, ctx.Err()
				}
				logger.Error(ctx, "DAG load failed",
					tag.Error(err),
					tag.Name(fi.Name()))
				continue
			}
			if !snapshot.exists {
				continue
			}
			registry[fi.Name()] = snapshot.dag
			loads[fi.Name()] = er.snapshotLoad(snapshot)
			dags = append(dags, fi.Name())
		}
	}

	logger.Debug(ctx, "DAGs loaded", slog.String("dags", strings.Join(dags, ",")))
	return registry, loads, nil
}
