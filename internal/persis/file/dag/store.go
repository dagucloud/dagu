// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file/dag/dagindex"
	"github.com/dagucloud/dagu/v3/internal/spec"
	indexv1 "github.com/dagucloud/dagu/v3/proto/index/v1"
)

var _ persis.DAGDefinitionStore = (*Store)(nil)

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
	FlagsBaseDir          string                   // Base directory for flag store
	FileCache             *fileutil.Cache[*ir.DAG] // Optional cache for DAG objects
	SearchPaths           []string                 // Additional search paths for DAG files
	BaseConfigPath        string                   // Optional base config file applied when loading DAGs
	Calendars             *spec.CalendarSource     // Optional source of the calendar files schedules name
	SkipExamples          bool                     // Skip creating example DAGs
	Recursive             bool                     // Discover DAG definitions in subdirectories
	Symlinks              bool                     // Include recursive file symlinks and external targets
	SkipDirs              []string                 // Root-level directories recursive discovery omits
	SkipRoots             []string                 // Directories discovery and lookups omit wherever they lie
	SkipDirectoryCreation bool                     // Skip creating base directory for execution-scoped stores
	legacyFlagsBaseDir    string
	indexDir              string
	specLockDir           string
	dagData               persis.DAGData
	dagRecords            persis.Collection
	namespace             *namespaceScope
	confineSymlinks       bool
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

// WithNamespace makes lookups resolve as the namespace called name does: in
// its DAG directory and the other search paths, then in its files that run
// in place, then in the library. A file that owners place in another
// namespace, or in no namespace and not in the library, is not found, and the
// error names the namespaces. Discovery and lookups follow no file symlink
// out of the directory that holds it, whatever WithSymlinks says. Nil
// owners leave lookups as they are.
func WithNamespace(name string, owners *Owners) Option {
	return func(o *Options) {
		if owners != nil {
			o.namespace = &namespaceScope{name: name, owners: owners}
		}
	}
}

// WithConfinedSymlinks makes discovery and lookups follow no file symlink
// out of the directory that holds it, whatever WithSymlinks says, as
// WithNamespace does. Discovery reports each link it does not follow.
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

// WithDAGData moves the data of a DAG when the DAG is renamed.
func WithDAGData(data persis.DAGData) Option {
	return func(o *Options) {
		o.dagData = data
	}
}

// WithDAGRecords sets the scheduler state collection whose record of a DAG,
// the periods its slots could not run, goes with the DAG on a delete.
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

// SpecLockDir returns the directory of the locks that order the writes of
// DAG files, for a store with the index directory indexDir.
func SpecLockDir(indexDir string) string {
	return filepath.Join(indexDir, specLockDirName)
}

// WithSpecLockDir sets the directory of the locks that order the writes of
// DAG files, which defaults to the one of the store's index directory.
// Stores that reach the same files share it.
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

	indexPath := resolveIndexPath(baseDir, options.indexDir)
	return &Store{
		baseDir:               baseDir,
		indexPath:             indexPath,
		specLockDir:           cmp.Or(options.specLockDir, SpecLockDir(filepath.Dir(indexPath))),
		changeMarker:          NewChangeMarker(ChangeMarkerPath(options.indexDir, baseDir)),
		flagsBaseDir:          options.FlagsBaseDir,
		legacyFlagsBaseDir:    options.legacyFlagsBaseDir,
		dagData:               options.dagData,
		dagRecords:            options.dagRecords,
		fileCache:             options.FileCache,
		searchPaths:           searchPaths,
		baseConfigPath:        options.BaseConfigPath,
		calendars:             options.Calendars,
		skipExamples:          options.SkipExamples,
		recursive:             options.Recursive,
		symlinks:              options.Symlinks,
		skipDirs:              options.SkipDirs,
		skipRoots:             options.SkipRoots,
		skipDirectoryCreation: options.SkipDirectoryCreation,
		namespace:             options.namespace,
		confineSymlinks:       options.confineSymlinks || options.namespace != nil,
	}
}

// Store persists DAG definitions in local files.
type Store struct {
	baseDir               string        // Base directory for DAG storage
	indexPath             string        // DAG definition index file
	specLockDir           string        // Directory of the locks that order the writes of DAG files
	changeMarker          *ChangeMarker // Signals DAG definition changes to other hosts
	flagsBaseDir          string        // Base directory for flag store
	legacyFlagsBaseDir    string
	dagData               persis.DAGData           // Optional data that moves with a DAG
	dagRecords            persis.Collection        // Optional records that go with a DAG
	fileCache             *fileutil.Cache[*ir.DAG] // Optional cache for DAG objects
	searchPaths           []string                 // Additional search paths for DAG files
	baseConfigPath        string                   // Optional base config file applied when loading DAGs
	calendars             *spec.CalendarSource     // Optional source of the calendar files schedules name
	baseConfigState       string                   // Base configs as of the last metadata cache check
	indexBaseConfigState  string                   // Empty until first index check so indexes from previous processes are invalidated
	calendarsState        string                   // Calendar files as of the last index check
	skipExamples          bool                     // Skip creating example DAGs
	recursive             bool                     // Discover DAG definitions in subdirectories
	symlinks              bool                     // Include recursive file symlinks and external targets
	skipDirs              []string                 // Root-level directories recursive discovery omits
	skipRoots             []string                 // Directories discovery and lookups omit wherever they lie
	skipDirectoryCreation bool                     // Skip creating base directory for execution-scoped stores
	namespace             *namespaceScope          // Namespace whose lookups the store resolves, or nil
	confineSymlinks       bool                     // Follow no file symlink out of the directory that holds it
	baseConfigMu          sync.Mutex               // Protects base config state refresh and invalidation
	indexMu               sync.Mutex               // Protects index load/rebuild/invalidate and indexCopy
	indexCopy             []byte                   // Index loaded last, to rebuild a removed index from
	savedIndex            savedIndexCache          // Catalog of the last saved index read
	recent                recentCatalogCache       // Catalog that lookups allowing a recent one share
}

func (store *Store) Get(ctx context.Context, id string) (persis.DAGDefinition, error) {
	resolved, err := store.locateDAG(ctx, id)
	if err != nil {
		if store.namespace != nil && errors.Is(err, persis.ErrDAGNotFound) {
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
	return persis.DAGDefinition{ID: entryName, Source: source, SourcePath: resolved.ResolvedPath, EntryPath: resolved.EntryPath}, nil
}

// GetSaved is Get that never scans the DAG directories or writes the index:
// a store that discovers DAGs recursively finds a name in its saved index,
// and looks for one that the index lacks as a file of its directories.
func (store *Store) GetSaved(ctx context.Context, id string) (persis.DAGDefinition, error) {
	return store.Get(context.WithValue(ctx, savedIndexLookupKey{}, true), id)
}

// savedIndexLookupKey marks the context of a lookup of GetSaved.
type savedIndexLookupKey struct{}

// lookupCatalog returns the catalog to look stem up in: the saved index's (empty without one), a recent one if ctx allows it, or a current one.
func (store *Store) lookupCatalog(ctx context.Context, stem string, saved bool) (*catalog, error) {
	if !saved {
		if maxAge := persis.RecentDAGLookups(ctx); maxAge > 0 {
			return store.recentCatalog(ctx, stem, maxAge)
		}
		return store.loadCatalog(ctx, false)
	}
	if current, ok := store.savedCatalog(); ok {
		return current, nil
	}
	return newCatalog(nil, nil, store.recursive), nil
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
	return store.savedItems(ctx, func(entry *indexv1.DAGIndexEntry) bool {
		return entry.RestartPolicy != ""
	}, func(item persis.DAGListItem) bool {
		return item.RestartPolicy.Enabled()
	})
}

// SavedActiveDAGs returns the listing items of the unsuspended scheduled or
// service DAGs from the saved index, without scanning the DAG directory.
// It builds listing items only for active entries, avoiding item construction
// and unsettled-label checks for unscheduled or suspended DAGs. It reports
// false when no saved index can be read, when the base config changed since
// the last index check, or when the unsettled-label records cannot be read.
func (store *Store) SavedActiveDAGs(ctx context.Context) ([]persis.DAGListItem, bool) {
	if store.refreshIndexBaseConfigState() {
		return nil, false
	}
	return store.savedItems(ctx, func(entry *indexv1.DAGIndexEntry) bool {
		return !entry.Suspended && (entry.Schedule != "" || entry.RestartPolicy != "")
	}, func(item persis.DAGListItem) bool {
		return len(item.Schedule) > 0 || item.RestartPolicy.Enabled()
	})
}

// savedItems returns the listing items of the saved index that matchEntry and
// matchItem accept, leaving out the DAGs the caller of ctx may not read.
// matchEntry sees the index entry, so a DAG it rejects costs no item. It
// reports false when the saved index or the unsettled-label records cannot be
// read.
func (store *Store) savedItems(
	ctx context.Context,
	matchEntry func(*indexv1.DAGIndexEntry) bool,
	matchItem func(persis.DAGListItem) bool,
) ([]persis.DAGListItem, bool) {
	current, ok := store.savedCatalog()
	if !ok {
		return nil, false
	}
	items := make([]persis.DAGListItem, 0)
	unsettled := unsettledFilter{store: store}
	for _, entry := range current.entries {
		if !matchEntry(entry) {
			continue
		}
		item := store.listItem(entry)
		if !matchItem(item) {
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
	if store.calendars != nil {
		loadOpts = append(loadOpts, spec.WithCalendars(store.calendars))
	}
	loadOpts = append(loadOpts, opts...)
	return loadOpts
}

func (store *Store) refreshBaseConfigState() string {
	store.baseConfigMu.Lock()
	defer store.baseConfigMu.Unlock()

	if store.baseConfigPath == "" {
		return store.baseConfigState
	}
	state := describeBaseConfigStateSet(store.baseConfigPath)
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
// index alone. It reports whether the base configs changed. A removal that
// fails leaves the change pending, so the next check tries again.
func (store *Store) refreshIndexBaseConfigState() bool {
	state := store.refreshBaseConfigState()
	store.baseConfigMu.Lock()
	defer store.baseConfigMu.Unlock()
	if state != store.indexBaseConfigState {
		if store.resetIndex() == nil {
			store.indexBaseConfigState = state
		}
		return true
	}
	return false
}

// refreshCalendarsState rebuilds the index after the calendar files change,
// so load errors naming a calendar follow its file. Metadata is not reset:
// calendarsCurrent checks each cached DAG against its own calendars. A removal
// of the index that fails leaves the change pending, so the next check tries
// again.
func (store *Store) refreshCalendarsState() {
	dir := store.calendarsDir()
	if dir == "" {
		return
	}
	state := describeCalendarsState(dir)
	store.baseConfigMu.Lock()
	defer store.baseConfigMu.Unlock()
	if state != store.calendarsState {
		if store.resetIndex() == nil {
			store.calendarsState = state
		}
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
func describeDefinitionInputState(basePath, calendarsDir string) string {
	state := describeBaseConfigStateSet(basePath)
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

// describeCalendarsStamps describes the calendar files in dir by size and
// modification time, without reading them.
func describeCalendarsStamps(dir string) string {
	if dir == "" {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "error:" + err.Error()
	}
	states := make([]string, 0, len(entries))
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".yaml") {
			states = append(states, entry.Name()+":"+describeBaseConfigState(filepath.Join(dir, entry.Name())))
		}
	}
	return strings.Join(states, ",")
}

func describeBaseConfigStateSet(basePath string) string {
	if basePath == "" {
		return ""
	}
	return "global=" + describeBaseConfigState(basePath)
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
		spec.WithEntryFile(resolved.EntryPath),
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
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s", store.baseConfigPath,
		resolved.EntryPath, resolved.ResolvedPath, baseState)
}

// FileMode used for newly created DAG files
const defaultPerm os.FileMode = 0600

func (store *Store) Update(ctx context.Context, name string, yamlSpec []byte) error {
	resolved, unlock, err := store.locateLocked(ctx, name, store.lockSpecsIfAvailable, nil)
	if err != nil {
		return err
	}
	defer unlock()
	return store.write(ctx, resolved, yamlSpec)
}

// UpdateIfMatch replaces the DAG file when it still has the SHA-256
// expectedSHA256. The check and the write hold the lock of the file that
// every other write of it takes too, so none lands between them.
func (store *Store) UpdateIfMatch(ctx context.Context, name, expectedSHA256 string, yamlSpec []byte) error {
	resolved, unlock, err := store.locateLocked(ctx, name, store.lockSpecs, nil)
	if err != nil {
		return err
	}
	defer unlock()
	if err := store.checkSHA256(name, resolved, expectedSHA256); err != nil {
		return err
	}
	return store.write(ctx, resolved, yamlSpec)
}

// checkSHA256 returns an error that wraps persis.ErrConflict unless the
// located file of the DAG called name has the SHA-256 expectedSHA256.
func (store *Store) checkSHA256(name string, resolved ResolvedFile, expectedSHA256 string) error {
	current, err := fileutil.ReadFile(resolved.ResolvedPath)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(current)
	if actual := hex.EncodeToString(sum[:]); actual != expectedSHA256 {
		return fmt.Errorf("%w: DAG %s has sha256 %s", persis.ErrConflict, name, actual)
	}
	return nil
}

// WithFileLocks runs fn while holding the lock of each DAG file at paths,
// which a file that does not exist yet has too. Create, Update,
// UpdateIfMatch, Delete and Rename hold the lock of each file they write, so
// none of them lands between a check and a write that fn makes of the files
// itself. fn returns soon: a lock held too long is taken over, as one left
// by a process that died is.
func (store *Store) WithFileLocks(ctx context.Context, paths []string, fn func() error) error {
	lockPaths := make([]string, 0, len(paths))
	for _, path := range paths {
		lockPath, err := specLockPath(path)
		if err != nil {
			return fmt.Errorf("failed to resolve DAG file %s: %w", path, err)
		}
		lockPaths = append(lockPaths, lockPath)
	}
	unlock, err := store.lockSpecs(ctx, lockPaths...)
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

// specLockFunc takes the locks of the DAG files at paths, each as
// specLockPath returns it, and returns the function that releases them.
type specLockFunc func(ctx context.Context, paths ...string) (func(), error)

// relocateAttempts bounds how often a write locates its DAG file again
// because the file moved while the write waited for the lock.
const relocateAttempts = 3

// locateLocked locates the file of the DAG called name for a write and takes
// its lock with lock. When target is not nil, it names a second file that the
// write makes, whose lock is taken too. A rename or a Git sync pull may move
// the file while the write waits for the lock, so the file is located again
// under the lock, and the write starts over when it is elsewhere. The
// returned function releases the locks.
func (store *Store) locateLocked(
	ctx context.Context,
	name string,
	lock specLockFunc,
	target func(ResolvedFile) (string, error),
) (ResolvedFile, func(), error) {
	for range relocateAttempts {
		resolved, err := store.locateWritable(ctx, name)
		if err != nil {
			return ResolvedFile{}, nil, err
		}
		paths := []string{resolved.ResolvedPath}
		if target != nil {
			targetPath, err := target(resolved)
			if err != nil {
				return ResolvedFile{}, nil, err
			}
			paths = append(paths, targetPath)
		}
		unlock, err := lock(ctx, paths...)
		if err != nil {
			return ResolvedFile{}, nil, err
		}
		current, err := store.locateWritable(ctx, name)
		if err != nil {
			unlock()
			return ResolvedFile{}, nil, err
		}
		if current.EntryPath == resolved.EntryPath && current.ResolvedPath == resolved.ResolvedPath {
			return current, unlock, nil
		}
		unlock()
	}
	return ResolvedFile{}, nil, fmt.Errorf("%w: DAG %s moved while a write waited for its lock", persis.ErrConflict, name)
}

// locateWritable locates the file of the DAG called name, which a write
// replaces or removes.
func (store *Store) locateWritable(ctx context.Context, name string) (ResolvedFile, error) {
	resolved, err := store.locateDAG(ctx, name)
	if err != nil {
		return ResolvedFile{}, fmt.Errorf("failed to locate DAG %s: %w", name, err)
	}
	if resolved.ExternalSymlink {
		return ResolvedFile{}, fmt.Errorf("%w: external DAG file symlink", persis.ErrDAGReadOnly)
	}
	return resolved, nil
}

// specLockPath returns the path that keys the lock of the DAG file at path:
// the one locateDAG resolves the file to, or will once the file exists.
func specLockPath(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return fileutil.ResolveExistingAncestor(absPath)
}

// lockSpecs takes the locks that order the writes of the DAG files at paths,
// each as specLockPath returns it. It takes them in one order, so two writers
// of the same files never wait for each other. The locks live in one
// directory, which every process and store that reaches the files uses. The
// returned function releases them.
func (store *Store) lockSpecs(ctx context.Context, paths ...string) (func(), error) {
	// keys maps the key of each lock to a path that it locks.
	keys := make(map[string]string, len(paths))
	for _, path := range paths {
		keys[specLockKey(path)] = path
	}
	locks := make([]dirlock.DirLock, 0, len(keys))
	unlock := func() {
		for _, lock := range slices.Backward(locks) {
			_ = lock.Unlock()
		}
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		sum := sha256.Sum256([]byte(key))
		lock := dirlock.New(filepath.Join(store.specLockDir, hex.EncodeToString(sum[:8])), &dirlock.LockOptions{
			StaleThreshold: specLockStaleThreshold,
			RetryInterval:  specLockRetryInterval,
		})
		if err := lock.Lock(ctx); err != nil {
			unlock()
			return nil, fmt.Errorf("failed to lock DAG file %s: %w", keys[key], err)
		}
		locks = append(locks, lock)
	}
	return unlock, nil
}

// specLockKey returns the key of the lock of the file at path, the same for
// each spelling of the file where the file system ignores case.
func specLockKey(path string) string {
	if fileutil.IsCaseInsensitiveFS(path) {
		return strings.ToLower(path)
	}
	return path
}

// lockSpecsIfAvailable is lockSpecs for a write that checks nothing first. It
// goes on without the locks when they cannot be taken: a lock directory that
// cannot hold a lock fails every write that checks a file first, so no such
// write can race with this one.
func (store *Store) lockSpecsIfAvailable(ctx context.Context, paths ...string) (func(), error) {
	unlock, err := store.lockSpecs(ctx, paths...)
	switch {
	case err == nil:
		return unlock, nil
	case ctx.Err() != nil:
		return nil, err
	default:
		logger.Warn(ctx, "Writing DAG file without the spec lock", tag.Error(err))
		return func() {}, nil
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
	lockPath, err := specLockPath(filePath)
	if err != nil {
		return fmt.Errorf("failed to resolve DAG file %s: %w", filePath, err)
	}
	unlock, err := store.lockSpecsIfAvailable(ctx, lockPath)
	if err != nil {
		return err
	}
	defer unlock()
	if fileExists(filePath) || store.recursive && store.stemExists(name) {
		return persis.ErrDAGAlreadyExists
	}
	if err := fileutil.WriteFileAtomic(filePath, spec, defaultPerm); err != nil {
		return fmt.Errorf("failed to write DAG %s: %w", name, err)
	}
	store.invalidateIndex()
	store.changeMarker.Bump(ctx)
	return nil
}

// CreateFile runs write, which creates the file of the DAG called name at
// relPath, a slash-separated path in the DAG directory, as Create creates a
// DAG: under the locks of that file and of the creations of DAGs of that
// name, and announcing the new DAG. It returns persis.ErrDAGAlreadyExists,
// and does not run write, when another file holds a DAG of that name. write
// must fail when a file is at relPath.
func (store *Store) CreateFile(ctx context.Context, name, relPath string, write func() error) error {
	filePath := store.generateFilePath(name)
	target := filepath.Join(store.baseDir, filepath.FromSlash(relPath))
	lockPaths := make([]string, 0, 2)
	for _, path := range []string{filePath, target} {
		lockPath, err := specLockPath(path)
		if err != nil {
			return fmt.Errorf("failed to resolve DAG file %s: %w", path, err)
		}
		lockPaths = append(lockPaths, lockPath)
	}
	unlock, err := store.lockSpecs(ctx, lockPaths...)
	if err != nil {
		return err
	}
	defer unlock()
	if !fileExists(target) {
		_, err := store.locateInDirs(ctx, name, []string{store.baseDir})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil || fileExists(filePath) || store.recursive && store.stemExists(name) {
			return persis.ErrDAGAlreadyExists
		}
	}
	if err := write(); err != nil {
		return err
	}
	store.invalidateIndex()
	store.changeMarker.Bump(ctx)
	return nil
}

// Delete deletes a DAG by its name.
func (store *Store) Delete(ctx context.Context, name string) error {
	resolved, unlock, err := store.locateLocked(ctx, name, store.lockSpecsIfAvailable, nil)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer unlock()
	return store.remove(ctx, name, resolved)
}

// DeleteIfMatch deletes the DAG file when it still has the SHA-256
// expectedSHA256. The check and the removal hold the lock of the file that
// every other write of it takes too, so none lands between them.
func (store *Store) DeleteIfMatch(ctx context.Context, name, expectedSHA256 string) error {
	resolved, unlock, err := store.locateLocked(ctx, name, store.lockSpecs, nil)
	if err != nil {
		return err
	}
	defer unlock()
	if err := store.checkSHA256(name, resolved, expectedSHA256); err != nil {
		return err
	}
	return store.remove(ctx, name, resolved)
}

// remove removes a located DAG file and announces the change.
func (store *Store) remove(ctx context.Context, name string, resolved ResolvedFile) error {
	if err := fileutil.Remove(resolved.EntryPath); err != nil {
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
	store.recent.writes.Add(1)
	store.indexMu.Lock()
	defer store.indexMu.Unlock()
	_ = fileutil.Remove(store.indexPath)
}

// resetIndex removes the index file and the copy of it that the store keeps,
// so that the next load loads every DAG file. A change to a file that every
// DAG depends on, such as the base config, needs it. It returns an error when
// an index file exists and cannot be removed.
func (store *Store) resetIndex() error {
	store.recent.writes.Add(1)
	store.indexMu.Lock()
	defer store.indexMu.Unlock()
	store.indexCopy = nil
	err := fileutil.Remove(store.indexPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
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

// Rename renames a DAG from oldID to newID.
func (store *Store) Rename(ctx context.Context, oldID, newID string) error {
	if err := persis.ValidateNewDAGName(newID); err != nil {
		return err
	}
	resolved, unlock, err := store.locateLocked(ctx, oldID, store.lockSpecsIfAvailable, func(located ResolvedFile) (string, error) {
		return specLockPath(store.renameTarget(located, newID))
	})
	if err != nil {
		return err
	}
	defer unlock()
	newFilePath := store.renameTarget(resolved, newID)
	oldName := fileutil.TrimYAMLFileExtension(filepath.Base(resolved.EntryPath))
	newName := fileutil.TrimYAMLFileExtension(filepath.Base(newFilePath))
	uses, err := store.NamesInUse(ctx, []string{newName}, resolved.EntryPath)
	if err != nil {
		return err
	}
	if uses[newName] != persis.DAGNameFree || fileExists(newFilePath) {
		return persis.ErrDAGAlreadyExists
	}
	rename := func() error {
		// The flag comes first, so that a suspended DAG is never seen active
		// under its new name.
		return store.withSuspensionOf(ctx, oldName, newName, func() error {
			return fileutil.Rename(resolved.EntryPath, newFilePath)
		})
	}
	if store.dagData != nil && oldName != newName {
		err = store.dagData.Rename(ctx, oldName, newName, rename)
	} else {
		err = rename()
	}
	if err != nil {
		return err
	}
	store.invalidateIndex()
	store.changeMarker.Bump(ctx)
	return nil
}

// renameTarget returns the path that a rename to newID moves the located
// file to.
func (store *Store) renameTarget(located ResolvedFile, newID string) string {
	if store.recursive {
		if _, ok := relativeToBase(store.baseDir, located.EntryPath); ok {
			return fileutil.EnsureYAMLExtension(filepath.Join(filepath.Dir(located.EntryPath), filepath.Base(newID)))
		}
	}
	return store.generateFilePath(newID)
}

// CarryData gives the DAG newID a copy of the data of the DAG oldID, as the
// store's DAGData does.
func (store *Store) CarryData(ctx context.Context, oldID, newID string, keep, webhook bool) (drop func(context.Context) (webhookLeft bool), err error) {
	if store.dagData == nil {
		return func(context.Context) bool { return false }, nil
	}
	return store.dagData.Carry(ctx, oldID, newID, keep, webhook)
}

// NamesInUse implements [persis.DAGDefinitionStore].
func (store *Store) NamesInUse(ctx context.Context, ids []string, except string) (map[string]persis.DAGNameUse, error) {
	// The saved index may lack a file that was made since.
	scan, err := Discover(store.baseDir, store.discoveryOptions(store.recursive))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to discover DAGs: %w", err)
	}
	recorded, err := store.recordedInPlace(ctx)
	if err != nil {
		return nil, err
	}
	inPlace, _ := store.filesInPlace(recorded)
	here := make(map[string]bool, len(scan.Files))
	for _, file := range slices.Concat(scan.Files, inPlace) {
		entryPath := filepath.Join(store.baseDir, filepath.FromSlash(file.RelPath))
		if !sameEntry(entryPath, except) {
			here[fileutil.TrimYAMLFileExtension(filepath.Base(entryPath))] = true
		}
	}
	uses := make(map[string]persis.DAGNameUse, len(ids))
	for _, id := range ids {
		name := path.Base(id)
		if here[name] {
			uses[id] = persis.DAGNameTaken
			continue
		}
		// A search path or the library can have the name. A file at id hides
		// that DAG, unless DAGs are not read from the folder of id.
		found, err := store.locateDAG(context.WithValue(ctx, savedIndexLookupKey{}, true), name)
		switch {
		case err == nil && sameEntry(found.EntryPath, except):
			uses[id] = persis.DAGNameFree
		case err == nil && (store.recursive || name == id):
			uses[id] = persis.DAGNameHiding
		case err == nil || errors.Is(err, persis.ErrDAGBlocked):
			uses[id] = persis.DAGNameTaken
		case !errors.Is(err, os.ErrNotExist) && !errors.Is(err, persis.ErrDAGNotFound):
			return nil, fmt.Errorf("failed to look up DAG %s: %w", name, err)
		}
	}
	return uses, nil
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
	if store.namespace != nil {
		return store.locateInNamespace(ctx, nameOrPath)
	}
	return store.locateInDirs(ctx, nameOrPath, store.searchPaths)
}

// locateInDirs resolves nameOrPath in the first of dirs that holds it. When
// discovery is recursive and dirs starts with the base directory, a name is
// looked up there in the catalog.
func (store *Store) locateInDirs(ctx context.Context, nameOrPath string, dirs []string) (ResolvedFile, error) {
	if store.recursive && !isExplicitPath(nameOrPath) && len(dirs) > 0 && dirs[0] == store.baseDir {
		saved, _ := ctx.Value(savedIndexLookupKey{}).(bool)
		fileName := fileutil.TrimYAMLFileExtension(filepath.Base(filepath.FromSlash(nameOrPath)))
		current, err := store.lookupCatalog(ctx, fileName, saved)
		if err != nil {
			return ResolvedFile{}, fmt.Errorf("failed to discover DAGs: %w", err)
		}
		if entry, ok := current.byStem[fileName]; ok {
			resolved, err := ResolveFile(
				store.baseDir,
				filepath.FromSlash(entry.FilePath),
			)
			if err == nil && (!resolved.ExternalSymlink || store.followsExternalSymlinks()) {
				return resolved, nil
			}
		}
		// A saved index may predate the DAG, so a lookup of GetSaved looks
		// for a name the index lacks as a file at the top of each directory.
		_, indexed := current.byStem[fileName]
		if saved && !indexed && !current.conflicted(fileName) {
			return locateDAGInDirectories(nameOrPath, dirs, store.symlinks, store.confineSymlinks, store.skipRoots)
		}
		dirs = dirs[1:]
		if len(dirs) == 0 {
			if _, skipped := current.skippedLinks[fileName]; skipped && store.confineSymlinks {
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

// CheckVisible returns nil when the caller of ctx may see the file at
// relPath, a slash-separated path in the DAG directory. A file that belongs
// to another namespace or to the library, lying in their directory or
// running in place as another namespace's DAG, gets an error that wraps
// persis.ErrOwnedElsewhere. One that migration recorded for its unsettled
// workspace label is hidden from a caller whose role in the default
// namespace is a Fallback grant alone, as if absent: its error wraps
// os.ErrNotExist. It reads no file. A store of no namespace shows every
// file.
func (store *Store) CheckVisible(ctx context.Context, relPath string) error {
	scope := store.namespace
	if scope == nil {
		return nil
	}
	real, err := resolveExisting(filepath.Join(store.baseDir, filepath.FromSlash(relPath)))
	if err != nil {
		return err
	}
	owner, kind, err := scope.owners.place(ctx, real, scope.owners.registry)
	switch {
	case err != nil || kind == ownedByNone:
		return err
	case !owner.Is(scope.name):
		return fmt.Errorf("%s %w", relPath, persis.ErrOwnedElsewhere)
	case kind != ownedByDefault || scope.owners.inPlace == nil:
		return nil
	}
	_, recorded, err := scope.owners.inPlace.Unsettled(ctx, real)
	if err != nil || !recorded {
		return err
	}
	hidden, err := scope.owners.fallbackOnly(ctx)
	if err != nil || !hidden {
		return err
	}
	return fmt.Errorf("%s: %w", relPath, os.ErrNotExist)
}

// DAGAt returns the name of the DAG whose file is at relPath, a
// slash-separated path in the DAG directory, or "" when a lookup of the DAG
// by its name finds no DAG or another file. It reads no DAG file: a file
// that migration recorded as one that does not load counts as none, but a
// file whose workspace label names a namespace made from a v2 workspace
// counts as a DAG, though the requests of DAGs refuse it.
func (store *Store) DAGAt(ctx context.Context, relPath string) (string, error) {
	if !store.Discoverable(relPath) {
		return "", nil
	}
	name := fileutil.TrimYAMLFileExtension(path.Base(relPath))
	resolved, err := store.locateInDirs(ctx, name, []string{store.baseDir})
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	file := filepath.Join(store.baseDir, filepath.FromSlash(relPath))
	if !sameFileNoFollow(resolved.EntryPath, file) || store.isBaseConfig(resolved) {
		return "", nil
	}
	scope := store.namespace
	if scope == nil {
		return name, nil
	}
	owner, kind, err := scope.owners.place(ctx, resolved.ResolvedPath, scope.owners.registry)
	if err != nil || kind != ownedByNone && !owner.Is(scope.name) {
		return "", err
	}
	if kind == ownedByDefault && scope.owners.inPlace != nil {
		record, recorded, err := scope.owners.inPlace.Unsettled(ctx, resolved.ResolvedPath)
		if err != nil || recorded && !record.HideOnly {
			return "", err
		}
	}
	return name, nil
}

// Discoverable reports whether discovery lists a DAG file at relPath, a
// slash-separated path in the DAG directory, once a file is there.
func (store *Store) Discoverable(relPath string) bool {
	return Discoverable(store.baseDir, relPath, store.discoveryOptions(store.recursive))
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
		hint = "a namespace never follows a symbolic link out of its DAG directory"
	}
	return fmt.Errorf(
		"DAG %s uses an external file symlink; %s: %w",
		nameOrPath,
		hint,
		errors.Join(ErrExternalSymlinkDisabled, os.ErrNotExist),
	)
}

func (store *Store) stemExists(name string) bool {
	scan, err := Discover(store.baseDir, store.discoveryOptions(true))
	if err != nil {
		return false
	}
	base := filepath.Base(filepath.FromSlash(name))
	target := fileutil.TrimYAMLFileExtension(base)
	for _, file := range scan.Files {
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
