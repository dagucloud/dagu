// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dag/dagindex"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	indexv1 "github.com/dagucloud/dagu/v2/proto/index/v1"
)

var (
	_ persis.DAGDefinitionStore = (*Store)(nil)
	_ persis.DAGSpecLocker      = (*Store)(nil)
	_ persis.DAGSpecMultiLocker = (*Store)(nil)
)

// The lock that orders the writes of a DAG file.
const (
	specLockDirName        = "spec-locks"
	specLockStaleThreshold = 30 * time.Second
	specLockRetryInterval  = 50 * time.Millisecond
)

// Option configures filesystem DAG definition storage.
type Option func(*Options)

// Options contains filesystem DAG definition storage settings.
type Options struct {
	FlagsBaseDir           string                   // Base directory for flag store
	FileCache              *fileutil.Cache[*ir.DAG] // Optional cache for DAG objects
	SearchPaths            []string                 // Additional search paths for DAG files
	BaseConfigPath         string                   // Optional base config file applied when loading DAGs
	BaseConfigFallback     []string                 // Base config files applied while BaseConfigPath does not exist
	WorkspaceBaseConfigDir string                   // Optional directory containing workspace base configs
	Calendars              *spec.CalendarSource     // Optional source of the calendar files schedules name
	SkipExamples           bool                     // Skip creating example DAGs
	Recursive              bool                     // Discover DAG definitions in subdirectories
	Symlinks               bool                     // Include recursive file symlinks and external targets
	SkipDirs               []string                 // Root-level directories recursive discovery omits
	SkipRoots              []string                 // Directories discovery and lookups omit wherever they lie
	SkipDirectoryCreation  bool                     // Skip creating base directory for execution-scoped stores
	legacyFlagsBaseDir        string
	indexDir                  string
	specLockDir               string
	specLockStaleThreshold    time.Duration
	specLockHeartbeatInterval time.Duration
	dagRecords                persis.Collection
	project                   *projectScope
	confineSymlinks           bool
}

// WithRecursiveDiscovery controls whether DAG files are discovered recursively.
func WithRecursiveDiscovery(recursive bool) Option {
	return func(o *Options) {
		o.Recursive = recursive
	}
}

// WithSymlinks includes file symlinks in recursive discovery and permits external targets.
func WithSymlinks(enabled bool) Option {
	return func(o *Options) {
		o.Symlinks = enabled
	}
}

// WithSkipDirs sets the root-level directories recursive discovery omits.
func WithSkipDirs(dirs []string) Option {
	return func(o *Options) {
		o.SkipDirs = dirs
	}
}

// WithSkipRoots sets the directories that discovery and lookups by path omit
// wherever they lie below a scanned directory, along with file symlinks into
// them.
func WithSkipRoots(dirs []string) Option {
	return func(o *Options) {
		o.SkipRoots = dirs
	}
}

// WithProject makes lookups resolve as the project called name does: in
// its DAG directory and the other search paths, then in its files that run
// in place, then in the library. A file that owners place in another
// project, or in no project and not in the library, is not found, and the
// error names the projects. Discovery and lookups follow no file symlink
// out of the directory that holds it, whatever WithSymlinks says. Nil
// owners leave lookups as they are.
func WithProject(name string, owners *Owners) Option {
	return func(o *Options) {
		if owners != nil {
			o.project = &projectScope{name: name, owners: owners}
		}
	}
}

// WithConfinedSymlinks makes discovery and lookups follow no file symlink
// out of the directory that holds it, whatever WithSymlinks says, as
// WithProject does. Discovery reports each link it does not follow.
func WithConfinedSymlinks() Option {
	return func(o *Options) {
		o.confineSymlinks = true
	}
}

// WithFileCache sets the file cache for DAG objects.
func WithFileCache(cache *fileutil.Cache[*ir.DAG]) Option {
	return func(o *Options) {
		o.FileCache = cache
	}
}

// WithFlagsBaseDir sets the suspension flag directory.
func WithFlagsBaseDir(dir string) Option {
	return func(o *Options) {
		o.FlagsBaseDir = dir
	}
}

// WithDAGRecords sets the scheduler state collection whose record of a DAG,
// the periods its slots could not run, moves with the DAG on a rename and
// goes with it on a delete.
func WithDAGRecords(col persis.Collection) Option {
	return func(o *Options) {
		o.dagRecords = col
	}
}

// WithLegacyFlagsBaseDir sets the fallback suspension flag directory.
func WithLegacyFlagsBaseDir(dir string) Option {
	return func(o *Options) {
		o.legacyFlagsBaseDir = dir
	}
}

// WithIndexDir sets the directory holding the DAG definition index.
// When unset, the index is kept in the DAG directory.
func WithIndexDir(dir string) Option {
	return func(o *Options) {
		o.indexDir = dir
	}
}

// WithSpecLockDir sets the directory holding per-DAG spec write locks.
// When unset, locks live beside the DAG definition index.
func WithSpecLockDir(dir string) Option {
	return func(o *Options) {
		o.specLockDir = dir
	}
}

// WithSearchPaths sets additional search paths for DAG files.
func WithSearchPaths(paths []string) Option {
	return func(o *Options) {
		o.SearchPaths = paths
	}
}

// WithBaseConfig sets the base config used when loading DAGs.
func WithBaseConfig(path string) Option {
	return func(o *Options) {
		o.BaseConfigPath = path
	}
}

// WithBaseConfigFallback sets the base config files that apply while the
// base config file does not exist; see spec.WithBaseConfigFallback.
func WithBaseConfigFallback(files ...string) Option {
	return func(o *Options) {
		o.BaseConfigFallback = files
	}
}

// WithWorkspaceBaseConfigDir sets the directory containing workspace base configs.
func WithWorkspaceBaseConfigDir(dir string) Option {
	return func(o *Options) {
		o.WorkspaceBaseConfigDir = dir
	}
}

// WithCalendars sets the source of the calendar files that schedules name.
func WithCalendars(source *spec.CalendarSource) Option {
	return func(o *Options) {
		o.Calendars = source
	}
}

// WithSkipExamples controls example DAG creation.
func WithSkipExamples(skip bool) Option {
	return func(o *Options) {
		o.SkipExamples = skip
	}
}

// WithSkipDirectoryCreation controls base directory creation.
func WithSkipDirectoryCreation(skip bool) Option {
	return func(o *Options) {
		o.SkipDirectoryCreation = skip
	}
}

// NewStore creates a filesystem-backed DAG definition store.
func NewStore(baseDir string, opts ...Option) *Store {
	options := &Options{}
	for _, opt := range opts {
		opt(options)
	}
	if options.FlagsBaseDir == "" {
		options.FlagsBaseDir = filepath.Join(baseDir, "flags")
	}
	// Build search paths in deterministic order: baseDir first, then additional paths.
	seen := make(map[string]struct{})
	var searchPaths []string
	for _, p := range append([]string{baseDir}, options.SearchPaths...) {
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		searchPaths = append(searchPaths, p)
	}

	return &Store{
		baseDir:                   baseDir,
		indexPath:                 resolveIndexPath(baseDir, options.indexDir),
		specLockDir:               options.specLockDir,
		specLockStaleThreshold:    options.specLockStaleThreshold,
		specLockHeartbeatInterval: options.specLockHeartbeatInterval,
		changeMarker:              NewChangeMarker(ChangeMarkerPath(options.indexDir, baseDir)),
		flagsBaseDir:           options.FlagsBaseDir,
		legacyFlagsBaseDir:     options.legacyFlagsBaseDir,
		dagRecords:             options.dagRecords,
		fileCache:              options.FileCache,
		searchPaths:            searchPaths,
		baseConfigPath:         options.BaseConfigPath,
		baseConfigFallback:     options.BaseConfigFallback,
		workspaceBaseConfigDir: options.WorkspaceBaseConfigDir,
		calendars:              options.Calendars,
		skipExamples:           options.SkipExamples,
		recursive:              options.Recursive,
		symlinks:               options.Symlinks,
		skipDirs:               options.SkipDirs,
		skipRoots:              options.SkipRoots,
		skipDirectoryCreation:  options.SkipDirectoryCreation,
		project:                options.project,
		confineSymlinks:        options.confineSymlinks || options.project != nil,
	}
}

// Store persists DAG definitions in local files.
type Store struct {
	baseDir                   string        // Base directory for DAG storage
	indexPath                 string        // DAG definition index file
	specLockDir               string        // Optional shared directory for spec write locks
	specLockStaleThreshold    time.Duration // Optional test override for spec lock stale timeout
	specLockHeartbeatInterval time.Duration // Optional test override for spec lock heartbeat interval
	changeMarker              *ChangeMarker // Signals DAG definition changes to other hosts
	flagsBaseDir           string        // Base directory for flag store
	legacyFlagsBaseDir     string
	dagRecords             persis.Collection        // Optional records that move and go with a DAG
	fileCache              *fileutil.Cache[*ir.DAG] // Optional cache for DAG objects
	searchPaths            []string                 // Additional search paths for DAG files
	baseConfigPath         string                   // Optional base config file applied when loading DAGs
	baseConfigFallback     []string                 // Base config files applied while baseConfigPath does not exist
	workspaceBaseConfigDir string                   // Optional directory containing workspace base configs
	calendars              *spec.CalendarSource     // Optional source of the calendar files schedules name
	baseConfigState        string                   // Base configs as of the last metadata cache check
	indexBaseConfigState   string                   // Empty until first index check so indexes from previous processes are invalidated
	calendarsState         string                   // Calendar files as of the last index check
	skipExamples           bool                     // Skip creating example DAGs
	recursive              bool                     // Discover DAG definitions in subdirectories
	symlinks               bool                     // Include recursive file symlinks and external targets
	skipDirs               []string                 // Root-level directories recursive discovery omits
	skipRoots              []string                 // Directories discovery and lookups omit wherever they lie
	skipDirectoryCreation  bool                     // Skip creating base directory for execution-scoped stores
	project                *projectScope            // Project whose lookups the store resolves, or nil
	confineSymlinks        bool                     // Follow no file symlink out of the directory that holds it
	baseConfigMu           sync.Mutex               // Protects base config state refresh and invalidation
	indexMu                sync.Mutex               // Protects index load/rebuild/invalidate and indexCopy
	indexCopy              []byte                   // Index loaded last, to rebuild a removed index from
	savedIndex             savedIndexCache          // Catalog of the last saved index read
}

func (store *Store) Get(ctx context.Context, id string) (persis.DAGDefinition, error) {
	resolved, err := store.locateDAG(ctx, id)
	if err != nil {
		if store.project != nil && errors.Is(err, persis.ErrDAGNotFound) {
			return persis.DAGDefinition{}, err
		}
		if errors.Is(err, os.ErrNotExist) {
			return persis.DAGDefinition{}, persis.ErrDAGNotFound
		}
		return persis.DAGDefinition{}, err
	}
	source, err := fileutil.ReadFile(resolved.ResolvedPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return persis.DAGDefinition{}, persis.ErrDAGNotFound
		}
		return persis.DAGDefinition{}, err
	}
	entryName := fileutil.TrimYAMLFileExtension(filepath.Base(resolved.EntryPath))
	return persis.DAGDefinition{ID: entryName, Source: source, SourcePath: resolved.ResolvedPath}, nil
}

func (store *Store) Catalog(ctx context.Context) (persis.DAGCatalog, error) {
	return store.catalog(ctx, false)
}

// CatalogIncludingSearchPaths is like Catalog but also includes DAG definitions
// found under the store's additional search paths (for example alt_dags_dir).
// Entries are deduplicated and conflict-checked together with the primary
// directory's entries.
func (store *Store) CatalogIncludingSearchPaths(ctx context.Context) (persis.DAGCatalog, error) {
	return store.catalog(ctx, true)
}

// ServiceDAGNames returns the names of the DAGs that set a restart policy, as
// the saved index records them. It does not check the index against the DAG
// files, so a file changed outside the store counts after the next listing.
func (store *Store) ServiceDAGNames(ctx context.Context) ([]string, error) {
	if names, ok := store.SavedServiceDAGNames(); ok {
		return names, nil
	}
	current, err := store.loadCatalog(ctx, false)
	if err != nil {
		return nil, err
	}
	return serviceDAGNamesOf(current), nil
}

// SavedServiceDAGNames is ServiceDAGNames without building an index: it
// reports false when no saved index can be read.
func (store *Store) SavedServiceDAGNames() ([]string, bool) {
	current, ok := store.savedCatalog()
	if !ok {
		return nil, false
	}
	return serviceDAGNamesOf(current), true
}

// SavedServiceDAGs is SavedServiceDAGNames with the listing item of each DAG.
// It builds the items of the service DAGs alone, so its cost does not grow
// with the other DAGs. It reports false when the unsettled-label records
// cannot be read, so the caller builds a full listing.
func (store *Store) SavedServiceDAGs(ctx context.Context) ([]persis.DAGListItem, bool) {
	current, ok := store.savedCatalog()
	if !ok {
		return nil, false
	}
	items := make([]persis.DAGListItem, 0)
	unsettled := unsettledFilter{store: store}
	for _, entry := range current.entries {
		if entry.RestartPolicy == "" {
			continue
		}
		item := store.listItem(entry)
		if !item.RestartPolicy.Enabled() {
			continue
		}
		leftOut, _, err := unsettled.check(ctx, item.DAG)
		if err != nil {
			return nil, false
		}
		if !leftOut {
			items = append(items, item)
		}
	}
	return items, true
}

// savedCatalog returns the catalog of the saved index, read again only after
// the index file changes. It reports false when no saved index can be read.
func (store *Store) savedCatalog() (*catalog, bool) {
	info, err := os.Stat(store.indexPath)
	if err != nil {
		return nil, false
	}
	if current, ok := store.savedIndex.get(info); ok {
		return current, true
	}
	entries, ok := dagindex.ReadEntries(store.indexPath)
	if !ok {
		return nil, false
	}
	current := newCatalog(entries, nil, store.recursive)
	store.savedIndex.put(info, current)
	return current, true
}

func serviceDAGNamesOf(current *catalog) []string {
	names := make([]string, 0)
	for _, entry := range current.entries {
		if entry.RestartPolicy != "" {
			names = append(names, entry.Name)
		}
	}
	return names
}

// savedIndexCache holds the catalog of the last saved index read. Readers
// share the catalog and do not change it.
type savedIndexCache struct {
	mu      sync.Mutex
	index   os.FileInfo
	catalog *catalog
}

func (c *savedIndexCache) get(info os.FileInfo) (*catalog, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.index == nil || !sameIndexFile(c.index, info) {
		return nil, false
	}
	return c.catalog, true
}

func (c *savedIndexCache) put(info os.FileInfo, current *catalog) {
	// Windows reads the identity of a file at its first comparison, so read it
	// now, while the path still names the file the catalog came from.
	_ = os.SameFile(info, info)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.index, c.catalog = info, current
}

// sameIndexFile reports whether two stats describe one unchanged index file.
// The store replaces the file at each write, so its identity changes even
// where timestamps are too coarse to tell two writes apart.
func sameIndexFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (store *Store) catalog(ctx context.Context, includeSearchPaths bool) (persis.DAGCatalog, error) {
	catalog, err := store.loadCatalog(ctx, includeSearchPaths)
	if err != nil {
		return persis.DAGCatalog{}, fmt.Errorf("failed to read DAGs directory %s: %w", store.baseDir, err)
	}
	result := persis.DAGCatalog{
		Items:  make([]persis.DAGListItem, 0, len(catalog.entries)),
		Issues: append([]string(nil), catalog.errors...),
	}
	unsettled := unsettledFilter{store: store}
	for _, entry := range catalog.entries {
		item := store.listItem(entry)
		leftOut, issue, err := unsettled.check(ctx, item.DAG)
		if err != nil {
			return persis.DAGCatalog{}, err
		}
		if issue != "" {
			result.Issues = append(result.Issues, issue)
		}
		if !leftOut {
			result.Items = append(result.Items, item)
		}
	}
	return result, nil
}

// listItem is the listing item of an index entry.
func (store *Store) listItem(entry *indexv1.DAGIndexEntry) persis.DAGListItem {
	dag := dagindex.DAGFromEntry(entry, store.baseDir)
	spec.BindScheduleCalendars(dag.Schedule, store.calendars)
	return persis.DAGListItem{
		ID:        entryStem(entry),
		DAG:       dag,
		Suspended: entry.Suspended,
	}
}

func (store *Store) defaultLoadOptions(opts ...spec.LoadOption) []spec.LoadOption {
	loadOpts := make([]spec.LoadOption, 0, len(opts)+1)
	if store.baseConfigPath != "" {
		loadOpts = append(loadOpts, spec.WithBaseConfig(store.baseConfigPath))
	}
	if len(store.baseConfigFallback) > 0 {
		loadOpts = append(loadOpts, spec.WithBaseConfigFallback(store.baseConfigFallback...))
	}
	if store.workspaceBaseConfigDir != "" {
		loadOpts = append(loadOpts, spec.WithWorkspaceBaseConfigDir(store.workspaceBaseConfigDir))
	}
	if store.calendars != nil {
		loadOpts = append(loadOpts, spec.WithCalendars(store.calendars))
	}
	loadOpts = append(loadOpts, opts...)
	return loadOpts
}

func (store *Store) refreshBaseConfigState() string {
	store.baseConfigMu.Lock()
	defer store.baseConfigMu.Unlock()

	if store.baseConfigPath == "" && store.workspaceBaseConfigDir == "" {
		return store.baseConfigState
	}
	state := describeBaseConfigStateSet(store.baseConfigPath, store.workspaceBaseConfigDir) +
		describeBaseConfigFallbackState(store.baseConfigPath, store.baseConfigFallback)
	if state != store.baseConfigState {
		if store.fileCache != nil {
			store.fileCache.InvalidateAll()
		}
		store.baseConfigState = state
	}
	return store.baseConfigState
}

// refreshIndexBaseConfigState removes the saved index when the base configs
// changed since the last index check, the first check in a process included:
// the index records no base configs, and another process may have saved it
// under others. A metadata read does not use the index, so it leaves the
// index alone.
func (store *Store) refreshIndexBaseConfigState() {
	state := store.refreshBaseConfigState()
	store.baseConfigMu.Lock()
	defer store.baseConfigMu.Unlock()
	if state != store.indexBaseConfigState {
		store.resetIndex()
		store.indexBaseConfigState = state
	}
}

// refreshCalendarsState rebuilds the index after the calendar files change,
// so load errors naming a calendar follow its file. Metadata is not reset:
// calendarsCurrent checks each cached DAG against its own calendars.
func (store *Store) refreshCalendarsState() {
	dir := store.calendarsDir()
	if dir == "" {
		return
	}
	state := describeCalendarsState(dir)
	store.baseConfigMu.Lock()
	defer store.baseConfigMu.Unlock()
	if state != store.calendarsState {
		store.resetIndex()
		store.calendarsState = state
		// The state follows content, which a cached calendar misses when a
		// rewrite keeps the file's identity, size and modification time.
		store.calendars.Invalidate()
	}
}

// calendarsCurrent reports whether the calendars bound to a cached DAG's
// schedules are still current, so a calendar edit reloads only the DAGs
// that name the calendar.
func (store *Store) calendarsCurrent(dag *ir.DAG) bool {
	if store.calendars == nil || dag == nil {
		return true
	}
	for _, sched := range dag.Schedule {
		if !sched.HasCalendar() {
			continue
		}
		cal, err := store.calendars.Calendar(sched.Calendar)
		bound, ok := sched.BoundCalendar()
		if ok != (err == nil) || ok && bound.Digest != cal.Digest {
			return false
		}
	}
	return true
}

// calendarsDir returns the directory of the calendar files, or "" without a
// calendar source.
func (store *Store) calendarsDir() string {
	if store.calendars == nil {
		return ""
	}
	return store.calendars.Dir()
}

// describeDefinitionInputState describes the files besides a DAG's own that
// its loaded definition depends on: base configs and calendar files.
func describeDefinitionInputState(basePath, workspaceDir, calendarsDir string) string {
	state := describeBaseConfigStateSet(basePath, workspaceDir)
	if calendarsDir == "" {
		return state
	}
	return state + "|calendars=" + describeCalendarsState(calendarsDir)
}

func describeCalendarsState(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "missing"
		}
		return "error:" + err.Error()
	}

	states := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		// The content is the state: a replacement can keep the size and
		// modification time, as symlink swaps and time-preserving copies do.
		// Calendar files are few and small, so reading them stays cheap.
		data, err := os.ReadFile(filepath.Join(dir, entry.Name())) //nolint:gosec // entry names come from listing the calendars directory.
		if err != nil {
			states = append(states, entry.Name()+":error:"+err.Error())
			continue
		}
		sum := sha256.Sum256(data)
		states = append(states, entry.Name()+":"+hex.EncodeToString(sum[:]))
	}
	sort.Strings(states)
	return strings.Join(states, ",")
}

func describeBaseConfigStateSet(basePath, workspaceDir string) string {
	parts := make([]string, 0, 2)
	if basePath != "" {
		parts = append(parts, "global="+describeBaseConfigState(basePath))
	}
	if workspaceDir != "" {
		parts = append(parts, "workspaces="+describeWorkspaceBaseConfigState(workspaceDir))
	}
	return strings.Join(parts, "|")
}

// describeBaseConfigFallbackState describes the base config files that
// apply while the file at basePath does not exist. It is empty while that
// file exists, since the files do not apply then, and without any files.
func describeBaseConfigFallbackState(basePath string, files []string) string {
	if len(files) == 0 || describeBaseConfigState(basePath) != "missing" {
		return ""
	}
	var state strings.Builder
	for _, file := range files {
		state.WriteString("|fallback=" + describeBaseConfigState(file))
	}
	return state.String()
}

func describeBaseConfigState(path string) string {
	if path == "" {
		return ""
	}

	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "missing"
		}
		return "error:" + err.Error()
	}

	return fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())
}

func describeWorkspaceBaseConfigState(dir string) string {
	if dir == "" {
		return ""
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "missing"
		}
		return "error:" + err.Error()
	}

	states := make([]string, 0, len(entries))
	for _, entry := range entries {
		// Workspace base configs are also read through symlinked directories.
		if !entry.IsDir() && (!fileutil.IsSymlinkDirEntry(entry) || !fileutil.IsDir(filepath.Join(dir, entry.Name()))) {
			continue
		}

		configPath := filepath.Join(dir, entry.Name(), workspace.BaseConfigFileName)
		fi, err := os.Stat(configPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			states = append(states, entry.Name()+":error:"+err.Error())
			continue
		}
		states = append(states, fmt.Sprintf("%s:%d:%d", entry.Name(), fi.Size(), fi.ModTime().UnixNano()))
	}
	sort.Strings(states)
	return strings.Join(states, ",")
}

// Initialize ensures the storage is ready and creates example DAGs if needed
func (store *Store) Initialize() error {
	// An index left in the DAG directory by an earlier version is a stale
	// cache; removal fails harmlessly when the directory is read-only. It is
	// not retried, since Windows retries on access denied would stall startup.
	if legacyIndex := filepath.Join(store.baseDir, dagindex.IndexFileName); legacyIndex != store.indexPath {
		_ = os.Remove(legacyIndex)
	}
	return store.ensureDirExist()
}

// MetadataByIDs returns the metadata of each DAG that an id names, by id. A
// flat store reads the named files only, so the cost follows the count of
// ids, not of DAGs; a recursive store finds them in one catalog read.
func (store *Store) MetadataByIDs(ctx context.Context, ids []string) (map[string]*ir.DAG, error) {
	dags := make(map[string]*ir.DAG, len(ids))
	if store.recursive {
		catalog, err := store.loadCatalog(ctx, false)
		if err != nil {
			return nil, fmt.Errorf("failed to read DAGs directory %s: %w", store.baseDir, err)
		}
		unsettled := unsettledFilter{store: store}
		for _, id := range ids {
			if entry, ok := catalog.byStem[id]; ok {
				dag := dagindex.DAGFromEntry(entry, store.baseDir)
				if leftOut, _, err := unsettled.check(ctx, dag); err != nil || leftOut {
					continue
				}
				spec.BindScheduleCalendars(dag.Schedule, store.calendars)
				dags[id] = dag
			}
		}
		return dags, nil
	}
	// The base configs apply to every DAG, so they are checked once.
	baseState := store.refreshBaseConfigState()
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dag, err := store.metadata(ctx, id, baseState)
		if err != nil {
			continue
		}
		dags[id] = dag
	}
	return dags, nil
}

// GetMetadata retrieves the metadata of a DAG by its name.
func (store *Store) GetMetadata(ctx context.Context, name string) (*ir.DAG, error) {
	return store.metadata(ctx, name, store.refreshBaseConfigState())
}

// metadata reads the metadata of a DAG by its name, with the base configs in
// baseState.
func (store *Store) metadata(ctx context.Context, name, baseState string) (*ir.DAG, error) {
	resolved, err := store.locateDAG(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("failed to locate DAG %s in search paths (%v): %w", name, store.searchPaths, err)
	}
	loadOpts := store.defaultLoadOptions(
		spec.WithDefaultName(fileutil.TrimYAMLFileExtension(filepath.Base(resolved.EntryPath))),
		spec.OnlyMetadata(),
		spec.WithoutEval(),
		spec.SkipSchemaValidation(),
	)
	if store.fileCache == nil {
		return spec.Load(ctx, resolved.ResolvedPath, loadOpts...)
	}
	key := store.metadataCacheKey(resolved, baseState)
	load := func() (*ir.DAG, error) {
		return spec.Load(ctx, resolved.ResolvedPath, loadOpts...)
	}
	dag, err := store.fileCache.LoadLatestByKey(key, resolved.ResolvedPath, load)
	if err != nil || store.calendarsCurrent(dag) {
		return dag, err
	}
	store.fileCache.Invalidate(key)
	return store.fileCache.LoadLatestByKey(key, resolved.ResolvedPath, load)
}

// Cache keys include base state so an older in-flight load cannot replace current metadata.
func (store *Store) metadataCacheKey(resolved ResolvedFile, baseState string) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s", store.baseConfigPath,
		store.workspaceBaseConfigDir, resolved.EntryPath, resolved.ResolvedPath, baseState)
}

// FileMode used for newly created DAG files
const defaultPerm os.FileMode = 0600

const maxLocateLockRetries = 8

func (store *Store) locateAndLockForWrite(ctx context.Context, name string, allowUnlockedFallback bool) (ResolvedFile, func(), error) {
	for range maxLocateLockRetries {
		resolved, err := store.locateDAG(ctx, name)
		if err != nil {
			return ResolvedFile{}, nil, fmt.Errorf("failed to locate DAG %s: %w", name, err)
		}
		if resolved.ExternalSymlink {
			return ResolvedFile{}, nil, fmt.Errorf("%w: external DAG file symlink", persis.ErrDAGReadOnly)
		}
		unlock, err := store.lockSpec(ctx, name, resolved)
		if err != nil {
			if ctx.Err() != nil || !allowUnlockedFallback || !isUnavailableSpecLockError(err) {
				return ResolvedFile{}, nil, err
			}
			// A lock directory that cannot hold the lock fails every conditional
			// write as well, so no write can race with this one.
			logger.Warn(ctx, "Writing DAG file without the spec lock", tag.Name(name), tag.Error(err))
			return resolved, nil, nil
		}

		current, err := store.locateDAG(ctx, name)
		if err != nil {
			unlock()
			return ResolvedFile{}, nil, fmt.Errorf("failed to locate DAG %s: %w", name, err)
		}
		if current.ExternalSymlink {
			unlock()
			return ResolvedFile{}, nil, fmt.Errorf("%w: external DAG file symlink", persis.ErrDAGReadOnly)
		}
		if current.ResolvedPath == resolved.ResolvedPath {
			return current, unlock, nil
		}
		unlock()
	}
	return ResolvedFile{}, nil, fmt.Errorf("%w: DAG %s moved while acquiring write lock", persis.ErrConflict, name)
}

func (store *Store) Update(ctx context.Context, name string, yamlSpec []byte) error {
	resolved, unlock, err := store.locateAndLockForWrite(ctx, name, true)
	if err != nil {
		return err
	}
	if unlock != nil {
		defer unlock()
	}
	return store.write(ctx, resolved, yamlSpec)
}

// UpdateIfMatch replaces the DAG file when it still has the SHA-256
// expectedSHA256. The check and the write hold the lock of the file that
// Update takes too, so no other write lands between them.
func (store *Store) UpdateIfMatch(ctx context.Context, name, expectedSHA256 string, yamlSpec []byte) error {
	resolved, unlock, err := store.locateAndLockForWrite(ctx, name, false)
	if err != nil {
		return err
	}
	defer unlock()

	current, err := fileutil.ReadFile(resolved.ResolvedPath)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(current)
	if actual := hex.EncodeToString(sum[:]); actual != expectedSHA256 {
		return fmt.Errorf("%w: DAG %s has sha256 %s", persis.ErrConflict, name, actual)
	}
	return store.write(ctx, resolved, yamlSpec)
}

func (store *Store) effectiveSpecLockTiming() (stale, hbInterval time.Duration) {
	stale = store.specLockStaleThreshold
	if stale <= 0 {
		stale = specLockStaleThreshold
	}
	hbInterval = store.specLockHeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = stale / 3
	}
	return stale, hbInterval
}

func isUnavailableSpecLockError(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.ENOTDIR)
}

func (store *Store) specLockBaseDir() string {
	if store.specLockDir != "" {
		return store.specLockDir
	}
	return filepath.Join(filepath.Dir(store.indexPath), specLockDirName)
}

// lockSpecHandle takes the lock that orders the writes of a located DAG file.
func (store *Store) lockSpecHandle(ctx context.Context, name string, resolved ResolvedFile) (dirlock.DirLock, error) {
	stale, _ := store.effectiveSpecLockTiming()
	key := sha256.Sum256([]byte(resolved.ResolvedPath))
	lock := dirlock.New(filepath.Join(store.specLockBaseDir(), hex.EncodeToString(key[:8])), &dirlock.LockOptions{
		StaleThreshold: stale,
		RetryInterval:  specLockRetryInterval,
	})
	if err := lock.Lock(ctx); err != nil {
		return nil, fmt.Errorf("failed to lock DAG %s: %w", name, err)
	}
	return lock, nil
}

// lockSpec takes the lock that orders the writes of a located DAG file.
// The returned function releases it.
func (store *Store) lockSpec(ctx context.Context, name string, resolved ResolvedFile) (func(), error) {
	lock, err := store.lockSpecHandle(ctx, name, resolved)
	if err != nil {
		return nil, err
	}
	return func() { _ = lock.Unlock() }, nil
}

func (store *Store) runWithLockHeartbeat(ctx context.Context, locks []dirlock.DirLock, fn func() error) error {
	_, hbInterval := store.effectiveSpecLockTiming()
	if len(locks) == 0 || hbInterval <= 0 {
		return fn()
	}

	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	var hbMu sync.Mutex
	var hbErr error

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(hbInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				for _, l := range locks {
					if err := l.Heartbeat(ctx); err != nil {
						if errors.Is(err, dirlock.ErrLockNotHeld) {
							hbMu.Lock()
							if hbErr == nil {
								hbErr = err
							}
							hbMu.Unlock()
							return
						}
					}
				}
			}
		}
	}()

	fnErr := fn()
	close(stopCh)
	<-doneCh

	if fnErr != nil {
		return fnErr
	}
	hbMu.Lock()
	lost := hbErr
	hbMu.Unlock()
	if lost != nil {
		return lost
	}
	return nil
}

// WithWriteLock runs fn while holding the write lock of the DAG file named or
// addressed by nameOrPath, resolving both existing DAGs and new target paths.
func (store *Store) WithWriteLock(ctx context.Context, nameOrPath string, fn func() error) error {
	if fn == nil {
		return nil
	}
	return store.WithWriteLocks(ctx, []string{nameOrPath}, fn)
}

// WithWriteLocks resolves all namesOrPaths, acquires their per-file locks in
// sorted canonical order without duplicates, renews the locks via Heartbeat
// while fn runs, and releases them in reverse order.
func (store *Store) WithWriteLocks(ctx context.Context, namesOrPaths []string, fn func() error) error {
	if fn == nil {
		return nil
	}
	resolvedPaths := make([]string, 0, len(namesOrPaths))
	for _, target := range namesOrPaths {
		if target == "" {
			continue
		}
		resolved, err := store.resolveLockTarget(ctx, target)
		if err != nil {
			return err
		}
		resolvedPaths = append(resolvedPaths, resolved.ResolvedPath)
	}
	locks, unlock, err := store.lockResolvedPathHandles(ctx, strings.Join(namesOrPaths, ","), resolvedPaths)
	if err != nil {
		return err
	}
	defer unlock()
	return store.runWithLockHeartbeat(ctx, locks, fn)
}

func (store *Store) resolveLockTarget(ctx context.Context, nameOrPath string) (ResolvedFile, error) {
	resolved, err := store.locateDAG(ctx, nameOrPath)
	if err == nil {
		return resolved, nil
	}
	if ctx.Err() != nil {
		return ResolvedFile{}, ctx.Err()
	}
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, persis.ErrDAGBlocked) {
		return ResolvedFile{}, err
	}
	candidate := filepath.FromSlash(nameOrPath)
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(store.baseDir, candidate)
	}
	if !fileutil.IsYAMLFile(candidate) {
		candidate = fileutil.EnsureYAMLExtension(candidate)
	}
	resolvedPath, err := canonicalPathForLock(candidate)
	if err != nil {
		return ResolvedFile{}, err
	}
	return ResolvedFile{
		EntryPath:    filepath.Clean(candidate),
		ResolvedPath: resolvedPath,
	}, nil
}

func canonicalPathForLock(filePath string) (string, error) {
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absPath); err == nil {
		return filepath.Abs(resolved)
	}
	var missing []string
	cur := filepath.Dir(absPath)
	base := filepath.Base(absPath)
	for {
		if realCur, err := filepath.EvalSymlinks(cur); err == nil {
			realCur, err = filepath.Abs(realCur)
			if err != nil {
				return "", err
			}
			parts := make([]string, 0, len(missing)+2)
			parts = append(parts, realCur)
			for i := len(missing) - 1; i >= 0; i-- {
				parts = append(parts, missing[i])
			}
			parts = append(parts, base)
			return filepath.Join(parts...), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(absPath), nil
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}
}

// write replaces a located DAG file and announces the change.
func (store *Store) write(ctx context.Context, resolved ResolvedFile, yamlSpec []byte) error {
	if err := fileutil.WriteFileAtomic(resolved.ResolvedPath, yamlSpec, defaultPerm); err != nil {
		return err
	}
	if store.fileCache != nil {
		store.fileCache.Invalidate(store.metadataCacheKey(resolved, store.refreshBaseConfigState()))
	}
	store.invalidateIndex()
	store.changeMarker.Bump(ctx)
	return nil
}

// Create creates a new DAG with the given name and specification.
func (store *Store) Create(ctx context.Context, name string, spec []byte) error {
	if err := persis.ValidateNewDAGName(name); err != nil {
		return err
	}
	if err := store.ensureDirExist(); err != nil {
		return fmt.Errorf("failed to create DAGs directory %s: %w", store.baseDir, err)
	}
	filePath := store.generateFilePath(name)
	resolvedPath, err := canonicalPathForLock(filePath)
	if err != nil {
		return fmt.Errorf("failed to resolve lock target for DAG %s: %w", name, err)
	}
	switch unlock, lockErr := store.lockSpec(ctx, name, ResolvedFile{EntryPath: filePath, ResolvedPath: resolvedPath}); {
	case lockErr == nil:
		defer unlock()
	case ctx.Err() != nil || !isUnavailableSpecLockError(lockErr):
		return lockErr
	default:
		logger.Warn(ctx, "Creating DAG file without the spec lock", tag.Name(name), tag.Error(lockErr))
	}
	if fileExists(filePath) || store.recursive && store.stemExists(name, "") {
		return persis.ErrDAGAlreadyExists
	}
	if err := fileutil.WriteFileAtomic(filePath, spec, defaultPerm); err != nil {
		return fmt.Errorf("failed to write DAG %s: %w", name, err)
	}
	store.invalidateIndex()
	store.changeMarker.Bump(ctx)
	return nil
}

// Delete deletes a DAG by its name.
func (store *Store) Delete(ctx context.Context, name string) error {
	resolved, unlock, err := store.locateAndLockForWrite(ctx, name, true)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if unlock != nil {
		defer unlock()
	}
	if err := fileutil.Remove(resolved.EntryPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	store.removeDAGRecord(ctx, name)
	if store.fileCache != nil {
		store.fileCache.Invalidate(store.metadataCacheKey(resolved, store.refreshBaseConfigState()))
	}
	store.invalidateIndex()
	store.changeMarker.Bump(ctx)
	return nil
}

// ensureDirExist ensures that the base directory exists.
func (store *Store) ensureDirExist() error {
	if store.skipDirectoryCreation {
		return nil
	}
	if !fileExists(store.baseDir) {
		if err := os.MkdirAll(store.baseDir, 0750); err != nil {
			return err
		}
		// Create example DAGs for first-time users
		_ = store.createExampleDAGs() // Errors are logged internally
	} else {
		// Check if directory is empty and create examples if needed
		if shouldCreateExamples(store.baseDir, store.recursive, store.symlinks) {
			_ = store.createExampleDAGs() // Errors are logged internally
		}
	}
	return nil
}

// loadIndex returns the index entries of the DAG files, which a scan begun at
// scannedAt found, and saves them when they differ from the saved index.
func (store *Store) loadIndex(ctx context.Context, files []DiscoveredFile, scannedAt time.Time) ([]*indexv1.DAGIndexEntry, error) {
	store.refreshIndexBaseConfigState()
	store.refreshCalendarsState()

	store.indexMu.Lock()
	defer store.indexMu.Unlock()

	yamlFiles := make([]dagindex.YAMLFileMeta, 0, len(files))
	for _, file := range files {
		yamlFiles = append(yamlFiles, dagindex.YAMLFileMeta{
			Name:     file.RelPath,
			LoadPath: file.ResolvedPath,
			Size:     file.Size,
			ModTime:  file.ModTime,
		})
	}

	// Build suspend flags set.
	flags, err := store.readSuspendFlags(ctx)
	if err != nil {
		return nil, err
	}

	data := store.readIndex()
	saved, checkedAt, ok := dagindex.Decode(data)
	if !ok {
		// A write to a DAG removes the index. The copy spares loading again
		// the DAG files that did not change.
		data = nil
		saved, checkedAt, _ = dagindex.Decode(store.indexCopy)
		if len(saved) == 0 && len(yamlFiles) > 0 {
			logger.Info(ctx, "Rebuilding DAG definition index", tag.Dir(store.baseDir))
		}
	}
	// A file modified close to the scan that checked its entry can be written
	// again without a change to its size or modification time, so it is
	// loaded again. A cached load error is checked again against the current
	// parser, so upgrading Dagu clears errors that only an older build produced.
	trustBefore := checkedAt.Add(-minStampAge)
	entries, changed, err := dagindex.Refresh(ctx, store.baseDir, saved, trustBefore, yamlFiles, flags, store.defaultLoadOptions()...)
	if err != nil {
		// A cancel stops the load part way, and a partial index would hide DAGs.
		return nil, err
	}
	// Saving the entries with this scan lets later loads trust the files that
	// it checked long enough after their last modification. The index records
	// the scan to the second.
	trustedNow := time.Unix(scannedAt.Unix(), 0).Add(-minStampAge)
	settled := slices.ContainsFunc(entries, func(entry *indexv1.DAGIndexEntry) bool {
		modTime := time.Unix(0, entry.ModTime)
		return modTime.After(trustBefore) && !modTime.After(trustedNow)
	})
	if data == nil || changed || settled {
		if data, err = dagindex.Encode(entries, scannedAt); err != nil {
			logger.Warn(ctx, "Failed to write DAG definition index", tag.Error(err))
			store.indexCopy = nil
			return entries, nil
		}
		if err := dagindex.Write(store.indexPath, data); err != nil {
			logger.Warn(ctx, "Failed to write DAG definition index", tag.Error(err))
		}
	}
	store.indexCopy = data
	return entries, nil
}

// readIndex returns the saved index, or nil when it cannot be read.
func (store *Store) readIndex() []byte {
	data, err := fileutil.ReadFile(store.indexPath)
	if err != nil {
		return nil
	}
	return data
}

// invalidateIndex removes the index file after a write to a DAG file or a
// suspend flag, so that no reader trusts it. The next load reloads only the
// DAG files that changed since this store loaded the index.
func (store *Store) invalidateIndex() {
	store.indexMu.Lock()
	defer store.indexMu.Unlock()
	_ = fileutil.Remove(store.indexPath)
}

// resetIndex removes the index file and the copy of it that the store keeps,
// so that the next load loads every DAG file. A change to a file that every
// DAG depends on, such as the base config, needs it.
func (store *Store) resetIndex() {
	store.indexMu.Lock()
	defer store.indexMu.Unlock()
	store.indexCopy = nil
	_ = fileutil.Remove(store.indexPath)
}

// resolveIndexPath names the index file inside indexDir after a hash of
// baseDir, so DAG directories sharing one indexDir keep separate indexes.
func resolveIndexPath(baseDir, indexDir string) string {
	if indexDir == "" {
		return filepath.Join(baseDir, dagindex.IndexFileName)
	}
	sum := sha256.Sum256([]byte(filepath.Clean(baseDir)))
	return filepath.Join(indexDir, hex.EncodeToString(sum[:8])+".index")
}

func fileName(id string) string {
	return dagindex.SuspendFlagName(id)
}

func (store *Store) lockResolvedPaths(ctx context.Context, name string, paths []string) (func(), error) {
	_, unlock, err := store.lockResolvedPathHandles(ctx, name, paths)
	return unlock, err
}

func (store *Store) lockResolvedPathHandles(ctx context.Context, name string, paths []string) ([]dirlock.DirLock, func(), error) {
	clean := make([]string, 0, len(paths))
	for _, p := range paths {
		if p != "" {
			clean = append(clean, p)
		}
	}
	slices.Sort(clean)
	clean = slices.Compact(clean)
	locks := make([]dirlock.DirLock, 0, len(clean))
	for _, p := range clean {
		lock, err := store.lockSpecHandle(ctx, name, ResolvedFile{ResolvedPath: p})
		if err != nil {
			for i := len(locks) - 1; i >= 0; i-- {
				_ = locks[i].Unlock()
			}
			return nil, nil, err
		}
		locks = append(locks, lock)
	}
	unlock := func() {
		for i := len(locks) - 1; i >= 0; i-- {
			_ = locks[i].Unlock()
		}
	}
	return locks, unlock, nil
}

// Rename renames a DAG from oldID to newID.
func (store *Store) Rename(ctx context.Context, oldID, newID string) error {
	if err := persis.ValidateNewDAGName(newID); err != nil {
		return err
	}
	var resolved ResolvedFile
	var oldFilePath, newFilePath, exceptPath string
	var unlock func()
	for attempt := range maxLocateLockRetries {
		var err error
		resolved, err = store.locateDAG(ctx, oldID)
		if err != nil {
			return fmt.Errorf("failed to locate DAG %s: %w", oldID, err)
		}
		if resolved.ExternalSymlink {
			return fmt.Errorf("%w: external DAG file symlink", persis.ErrDAGReadOnly)
		}
		oldFilePath = resolved.EntryPath
		newFilePath = store.generateFilePath(newID)
		exceptPath = ""
		if store.recursive {
			if relPath, ok := relativeToBase(store.baseDir, oldFilePath); ok {
				newFilePath = fileutil.EnsureYAMLExtension(filepath.Join(filepath.Dir(oldFilePath), filepath.Base(newID)))
				exceptPath = relPath
			}
		}
		newResolvedPath, err := canonicalPathForLock(newFilePath)
		if err != nil {
			return fmt.Errorf("failed to resolve lock target for DAG %s: %w", newID, err)
		}
		switch fn, lockErr := store.lockResolvedPaths(ctx, oldID, []string{resolved.ResolvedPath, newResolvedPath}); {
		case lockErr == nil:
			current, relErr := store.locateDAG(ctx, oldID)
			if relErr != nil {
				fn()
				return fmt.Errorf("failed to locate DAG %s: %w", oldID, relErr)
			}
			if current.ExternalSymlink {
				fn()
				return fmt.Errorf("%w: external DAG file symlink", persis.ErrDAGReadOnly)
			}
			if current.ResolvedPath == resolved.ResolvedPath {
				unlock = fn
			} else {
				fn()
				if attempt == maxLocateLockRetries-1 {
					return fmt.Errorf("%w: DAG %s moved while acquiring rename lock", persis.ErrConflict, oldID)
				}
				continue
			}
		case ctx.Err() != nil || !isUnavailableSpecLockError(lockErr):
			return lockErr
		default:
			logger.Warn(ctx, "Renaming DAG file without the spec lock", tag.Name(oldID), tag.Error(lockErr))
		}
		break
	}
	if unlock != nil {
		defer unlock()
	}
	if fileExists(newFilePath) || store.recursive && store.stemExists(newID, exceptPath) {
		return persis.ErrDAGAlreadyExists
	}
	if err := fileutil.Rename(oldFilePath, newFilePath); err != nil {
		return err
	}
	store.moveDAGRecord(ctx, oldID, newID)
	store.invalidateIndex()
	store.changeMarker.Bump(ctx)
	return nil
}

// moveDAGRecord moves a renamed DAG's record to its new name, replacing one
// a deleted DAG of that name left. A write to the old record while it moves
// is moved too. A failure is logged and leaves the rename made.
func (store *Store) moveDAGRecord(ctx context.Context, oldID, newID string) {
	from, to := persis.SchedulerDAGRecordID(oldID), persis.SchedulerDAGRecordID(newID)
	if store.dagRecords == nil || from == to {
		return
	}
	err := func() error {
		for {
			rec, err := store.dagRecords.Get(ctx, from)
			if errors.Is(err, persis.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := store.dagRecords.Put(ctx, &persis.Record{ID: to, Data: rec.Data, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt}); err != nil {
				return err
			}
			// The old record is removed only as it was read; one changed
			// since is read and moved again.
			err = store.dagRecords.CompareAndDelete(ctx, rec)
			if errors.Is(err, persis.ErrNotFound) {
				return nil
			}
			if !errors.Is(err, persis.ErrConflict) {
				return err
			}
		}
	}()
	if err != nil {
		logger.Warn(ctx, "Failed to move the record of a renamed DAG", tag.Error(err), tag.Name(oldID))
	}
}

// removeDAGRecord removes a deleted DAG's record. A failure is logged and
// leaves the delete made.
func (store *Store) removeDAGRecord(ctx context.Context, id string) {
	if store.dagRecords == nil {
		return
	}
	if err := store.dagRecords.Delete(ctx, persis.SchedulerDAGRecordID(id)); err != nil && !errors.Is(err, persis.ErrNotFound) {
		logger.Warn(ctx, "Failed to remove the record of a deleted DAG", tag.Error(err), tag.Name(id))
	}
}

// generateFilePath generates the file path for a DAG by its name.
// It uses filepath.Base to strip directory components and verifies
// the result stays inside baseDir to prevent path traversal.
func (store *Store) generateFilePath(name string) string {
	safeName := filepath.Base(name)
	filePath := fileutil.EnsureYAMLExtension(path.Join(store.baseDir, safeName))
	filePath = filepath.Clean(filePath)
	// Verify the resolved path is inside baseDir.
	basePrefix := filepath.Clean(store.baseDir) + string(filepath.Separator)
	if !strings.HasPrefix(filePath, basePrefix) {
		return filepath.Join(store.baseDir, "_invalid.yaml")
	}
	return filePath
}

// locateDAG resolves a DAG beneath the configured DAG directories.
func (store *Store) locateDAG(ctx context.Context, nameOrPath string) (ResolvedFile, error) {
	if store.project != nil {
		return store.locateInProject(ctx, nameOrPath)
	}
	return store.locateInDirs(ctx, nameOrPath, store.searchPaths)
}

// locateInDirs resolves nameOrPath in the first of dirs that holds it. When
// discovery is recursive and dirs starts with the base directory, a name is
// looked up there in the catalog.
func (store *Store) locateInDirs(ctx context.Context, nameOrPath string, dirs []string) (ResolvedFile, error) {
	if store.recursive && !isExplicitPath(nameOrPath) && len(dirs) > 0 && dirs[0] == store.baseDir {
		catalog, err := store.loadCatalog(ctx, false)
		if err != nil {
			return ResolvedFile{}, fmt.Errorf("failed to discover DAGs: %w", err)
		}
		fileName := fileutil.TrimYAMLFileExtension(filepath.Base(filepath.FromSlash(nameOrPath)))
		if entry, ok := catalog.byStem[fileName]; ok {
			resolved, err := ResolveFile(
				store.baseDir,
				filepath.FromSlash(entry.FilePath),
			)
			if err == nil && (!resolved.ExternalSymlink || store.followsExternalSymlinks()) {
				return resolved, nil
			}
		}
		dirs = dirs[1:]
		if len(dirs) == 0 {
			if _, skipped := catalog.skippedLinks[fileName]; skipped && store.confineSymlinks {
				return ResolvedFile{}, externalSymlinkLookupError(nameOrPath, true)
			}
			return ResolvedFile{}, fmt.Errorf("DAG %s not found: %w", nameOrPath, os.ErrNotExist)
		}
	}

	return locateDAGInDirectories(nameOrPath, dirs, store.symlinks, store.confineSymlinks, store.skipRoots)
}

// followsExternalSymlinks reports whether a lookup follows a file symlink
// out of the directory that holds it.
func (store *Store) followsExternalSymlinks() bool {
	return store.symlinks && !store.confineSymlinks
}

// discoveryOptions returns the options of a discovery that lists what the
// store's lookups find.
func (store *Store) discoveryOptions(recursive bool) DiscoveryOptions {
	return DiscoveryOptions{
		Recursive:       recursive,
		Symlinks:        store.symlinks,
		SkipDirs:        store.skipDirs,
		SkipRoots:       store.skipRoots,
		ConfineSymlinks: store.confineSymlinks,
	}
}

// isExplicitPath reports whether a lookup names a file by path rather than
// a DAG by name.
func isExplicitPath(nameOrPath string) bool {
	return filepath.IsAbs(filepath.FromSlash(nameOrPath)) || strings.ContainsAny(nameOrPath, `/\`)
}

// locateDAGInDirectories resolves nameOrPath in the first of directories
// that holds it. A file below one of skipRootDirs, or a file symlink into
// one, is not found there, as discovery does not list it. A confined lookup
// follows no file symlink out of its directory, whatever symlinks says.
func locateDAGInDirectories(
	nameOrPath string,
	directories []string,
	symlinks bool,
	confined bool,
	skipRootDirs []string,
) (ResolvedFile, error) {
	// A skip root that cannot be looked up is not applied, so a lookup finds
	// what discovery lists. Discovery reports the error.
	skipRoots, _ := statSkipRoots(skipRootDirs)
	var externalSymlinkDisabled bool
	for _, dir := range directories {
		absDir, err := filepath.Abs(dir)
		if err != nil {
			continue
		}

		relativePath := filepath.FromSlash(nameOrPath)
		if filepath.IsAbs(relativePath) {
			relativePath, err = filepath.Rel(absDir, relativePath)
			if err != nil {
				continue
			}
		}

		for _, candidatePath := range dagFileCandidates(relativePath) {
			resolved, err := ResolveFile(absDir, candidatePath)
			if err != nil || inSkipRoot(skipRoots, absDir, resolved) {
				continue
			}
			if resolved.ExternalSymlink && (!symlinks || confined) {
				externalSymlinkDisabled = true
				continue
			}
			// As discovery does, leave out a link into a skip root outside
			// the directory, such as the publishing directory.
			if resolved.Symlink && resolved.ExternalSymlink && underAnySkipRoot(skipRoots, resolved.ResolvedPath) {
				continue
			}
			return resolved, nil
		}
	}

	if externalSymlinkDisabled {
		return ResolvedFile{}, externalSymlinkLookupError(nameOrPath, confined)
	}

	// DAG not found
	return ResolvedFile{}, fmt.Errorf("DAG %s not found: %w", nameOrPath, os.ErrNotExist)
}

// externalSymlinkLookupError reports a lookup whose only match is a file
// symlink out of its DAG directory. It is os.ErrNotExist.
func externalSymlinkLookupError(nameOrPath string, confined bool) error {
	hint := "enable dag_discovery.symlinks"
	if confined {
		hint = "a project never follows a symbolic link out of its DAG directory"
	}
	return fmt.Errorf(
		"DAG %s uses an external file symlink; %s: %w",
		nameOrPath,
		hint,
		errors.Join(ErrExternalSymlinkDisabled, os.ErrNotExist),
	)
}

func (store *Store) stemExists(name, exceptPath string) bool {
	scan, err := Discover(store.baseDir, store.discoveryOptions(true))
	if err != nil {
		return false
	}
	base := filepath.Base(filepath.FromSlash(name))
	target := fileutil.TrimYAMLFileExtension(base)
	for _, file := range scan.Files {
		if exceptPath != "" && file.RelPath == exceptPath {
			continue
		}
		fileBase := filepath.Base(filepath.FromSlash(file.RelPath))
		if fileutil.TrimYAMLFileExtension(fileBase) == target {
			return true
		}
	}
	return false
}

func relativeToBase(baseDir, path string) (string, bool) {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", false
	}
	absBase, err = filepath.EvalSymlinks(absBase)
	if err != nil {
		return "", false
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	absPath, err = filepath.EvalSymlinks(absPath)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(absBase, absPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func dagFileCandidates(name string) []string {
	candidates := []string{name + ".yaml", name + ".yml"}
	if fileutil.IsYAMLFile(name) {
		candidates = []string{name}
	}
	// Lookup skips test files, as discovery does.
	return slices.DeleteFunc(candidates, spec.IsTestFile)
}

// fileExists checks if a file exists.
func fileExists(file string) bool {
	_, err := os.Stat(file)
	return !os.IsNotExist(err)
}

// shouldCreateExamples checks if we should create example DAGs
func shouldCreateExamples(dir string, recursive, symlinks bool) bool {
	// Check for marker file that indicates examples were already created
	markerFile := filepath.Join(dir, ".examples-created")
	if fileExists(markerFile) {
		return false
	}

	scan, err := Discover(dir, DiscoveryOptions{
		Recursive: recursive,
		Symlinks:  symlinks,
	})
	if err != nil {
		return false
	}
	return len(scan.Files) == 0
}

// createExampleDAGs creates example DAG files for first-time users
func (store *Store) createExampleDAGs() error {
	// Check if we should skip example creation
	if store.skipExamples {
		return nil
	}

	logger.Info(context.Background(), "Creating example DAGs for first-time users",
		tag.Dir(store.baseDir))

	// Create each example DAG
	for filename, content := range exampleDAGs {
		filePath := filepath.Join(store.baseDir, filename)
		if err := fileutil.WriteFileAtomic(filePath, []byte(content), defaultPerm); err != nil {
			logger.Error(context.Background(), "Failed to create example DAG",
				tag.File(filename),
				tag.Error(err))
			// Continue creating other examples even if one fails
		}
	}

	store.changeMarker.Bump(context.Background())

	// Create marker file to indicate examples were created
	markerFile := filepath.Join(store.baseDir, ".examples-created")
	markerContent := []byte("# This file indicates that example DAGs have been created.\n# Delete this file to re-create examples on next startup.\n")
	if err := fileutil.WriteFileAtomic(markerFile, markerContent, defaultPerm); err != nil {
		logger.Error(context.Background(), "Failed to create examples marker file",
			tag.Error(err))
	}

	logger.Info(context.Background(), "Example DAGs created successfully. Check the web UI to explore them!")
	return nil
}
