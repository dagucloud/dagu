// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package namespaceregistry keeps the namespace registry in one file in the data
// directory.
//
//	<data_dir>/
//	├── namespaces.json    the registry
//	└── namespaces.lock/   the lock every writer holds
package namespaceregistry

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/google/uuid"
)

const (
	fileName    = "namespaces.json"
	lockDirName = "namespaces.lock"
	filePerm    = 0o600

	// schemaVersion is the file format this version writes. A newer format
	// is refused on read, so the file is never written back without the
	// fields this version does not know. Version 2 adds the records that
	// migration writes.
	schemaVersion = 2

	// lockStaleThreshold frees the lock of a process that died holding it.
	lockStaleThreshold = 30 * time.Second
	lockRetryInterval  = 20 * time.Millisecond
	// writeBudget is how long after the attempt that took the lock a writer
	// may still start to replace the file. The rest of lockStaleThreshold is
	// left for the replacement itself.
	writeBudget = lockStaleThreshold * 3 / 4
)

// Registry is a [namespace.Registry] kept in namespaces.json. Every process that
// shares the data directory takes the same lock to write it.
type Registry struct {
	path    string
	lockDir string
	// dirSeed is the slot seed of the default namespace and each migrated one.
	dirSeed string
	// pollTicks returns the ticks on which Watch checks the file, and a
	// function that stops them.
	pollTicks func() (<-chan time.Time, func())
	now       func() time.Time
}

var _ namespace.Registry = (*Registry)(nil)

// registryFile is the content of namespaces.json.
type registryFile struct {
	SchemaVersion int               `json:"schema_version"`
	Namespaces    []storedNamespace `json:"namespaces"`
}

// UnmarshalJSON also reads the key projects that older versions wrote.
// When both keys are present, namespaces wins.
func (f *registryFile) UnmarshalJSON(data []byte) error {
	type plain registryFile
	var decoded struct {
		plain
		LegacyNamespaces []storedNamespace `json:"projects"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*f = registryFile(decoded.plain)
	if f.Namespaces == nil {
		f.Namespaces = decoded.LegacyNamespaces
	}
	return nil
}

type storedNamespace struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	DisplayName  string        `json:"display_name"`
	CreatedAt    time.Time     `json:"created_at"`
	MigratedFrom string        `json:"migrated_from,omitempty"`
	MigratedDAGs []string      `json:"migrated_dags,omitempty"`
	InPlaceFiles []string      `json:"in_place_files,omitempty"`
	SlotSeed     string        `json:"slot_seed"`
	Binding      storedBinding `json:"binding,omitzero"`
	Deleting     bool          `json:"deleting,omitempty"`
	DeleteMark   string        `json:"delete_mark,omitempty"`
	// Unsettled is kept on the default namespace, whose DAG directory holds
	// the files.
	Unsettled []storedUnsettled `json:"unsettled_files,omitempty"`
}

type storedUnsettled struct {
	Path     string `json:"path"`
	Label    string `json:"label"`
	HideOnly bool   `json:"hide_only,omitempty"`
}

// entry is a registered namespace with the records the registry keeps for
// it.
type entry struct {
	namespace.Namespace
	// inPlace holds the paths of the files that run in place as the
	// namespace's, ended records included.
	inPlace []string
	// unsettled holds, on the default namespace alone, the files migration
	// found with an unsettled workspace label.
	unsettled []unsettledFile
}

// unsettledFile is a DAG file that migration found with an unsettled
// workspace label.
type unsettledFile struct {
	// path is absolute, with its symbolic links resolved.
	path string
	// label is "" for a file that migration could not read.
	label string
	// hideOnly reports that the file loads, and is hidden only from a
	// caller whose role in the default namespace is a Fallback grant alone.
	// Otherwise the file does not load.
	hideOnly bool
}

type storedBinding struct {
	CloudProjectID string `json:"cloud_project_id,omitempty"`
}

// New returns the registry kept in dataDir, which is paths.data_dir spelled
// as configured. That spelling is also the slot seed it gives the default
// namespace and each migrated one.
func New(dataDir string) *Registry {
	return &Registry{
		path:      filepath.Join(dataDir, fileName),
		lockDir:   filepath.Join(dataDir, lockDirName),
		dirSeed:   dataDir,
		pollTicks: newPollTicker,
		now:       time.Now,
	}
}

// List returns every registered namespace, ordered by name.
func (r *Registry) List(_ context.Context) ([]namespace.Namespace, error) {
	entries, err := r.load()
	if err != nil {
		return nil, err
	}
	return namespacesOf(entries), nil
}

// Get returns the namespace whose name matches name without regard to case.
func (r *Registry) Get(_ context.Context, name string) (namespace.Namespace, error) {
	entries, err := r.load()
	if err != nil {
		return namespace.Namespace{}, err
	}
	i := indexByName(entries, name)
	if i < 0 {
		return namespace.Namespace{}, fmt.Errorf("%w: %q", namespace.ErrNotFound, name)
	}
	return entries[i].Namespace, nil
}

// GetByID returns the namespace with the given ID.
func (r *Registry) GetByID(_ context.Context, id string) (namespace.Namespace, error) {
	entries, err := r.load()
	if err != nil {
		return namespace.Namespace{}, err
	}
	i, err := indexByID(entries, id)
	if err != nil {
		return namespace.Namespace{}, err
	}
	return entries[i].Namespace, nil
}

// Create registers a namespace under in.ID, or a new ID when it is empty.
func (r *Registry) Create(ctx context.Context, in namespace.CreateInput) (namespace.Namespace, error) {
	created, err := r.newEntry(in)
	if err != nil {
		return namespace.Namespace{}, err
	}
	err = r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		if i := indexByName(entries, in.Name); i >= 0 {
			return nil, false, fmt.Errorf("%w: %q", namespace.ErrNameTaken, entries[i].Name)
		}
		if i := slices.IndexFunc(entries, func(e entry) bool { return e.ID == created.ID }); i >= 0 {
			return nil, false, fmt.Errorf("%w: %q has ID %s", namespace.ErrNameTaken, entries[i].Name, created.ID)
		}
		return append(entries, created), true, nil
	})
	if err != nil {
		return namespace.Namespace{}, err
	}
	return created.Namespace, nil
}

// RegisterMigrated registers the namespace that the v2 workspace
// in.MigratedFrom becomes, as Create does. When a namespace of that workspace
// is registered, it keeps that namespace's ID and name, replaces its
// MigratedDAGs and files that run in place with in's, and returns it.
func (r *Registry) RegisterMigrated(ctx context.Context, in namespace.CreateInput) (namespace.Namespace, error) {
	if in.MigratedFrom == "" {
		return namespace.Namespace{}, errors.New("namespace registry: a migrated namespace names its workspace")
	}
	created, err := r.newEntry(in)
	if err != nil {
		return namespace.Namespace{}, err
	}
	var result namespace.Namespace
	err = r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i := slices.IndexFunc(entries, func(e entry) bool { return e.MigratedFrom == in.MigratedFrom })
		if i >= 0 {
			entries[i].MigratedDAGs = created.MigratedDAGs
			entries[i].inPlace = created.inPlace
			result = entries[i].Namespace
			return entries, true, nil
		}
		if j := indexByName(entries, in.Name); j >= 0 {
			return nil, false, fmt.Errorf("%w: %q", namespace.ErrNameTaken, entries[j].Name)
		}
		result = created.Namespace
		return append(entries, created), true, nil
	})
	return result, err
}

// newEntry returns the entry of a namespace to register from in, under in.ID
// or a new ID. It returns an error when in breaks the name rules.
func (r *Registry) newEntry(in namespace.CreateInput) (entry, error) {
	if err := namespace.ValidateName(in.Name); err != nil {
		return entry{}, err
	}
	id := cmp.Or(in.ID, uuid.NewString())
	created := namespace.Namespace{
		ID:           id,
		Name:         in.Name,
		DisplayName:  cmp.Or(in.DisplayName, in.Name),
		CreatedAt:    r.now().UTC(),
		MigratedFrom: in.MigratedFrom,
		MigratedDAGs: slices.Clone(in.MigratedDAGs),
		SlotSeed:     id,
	}
	if in.MigratedFrom != "" {
		created.SlotSeed = r.dirSeed
	}
	if err := namespace.ValidateDisplayName(created.DisplayName); err != nil {
		return entry{}, err
	}
	return entry{Namespace: created, inPlace: slices.Clone(in.InPlaceFiles)}, nil
}

// endInPlace removes the records of ended, files that ran in place as the
// namespace with the given ID, unless the registry no longer holds them.
func (r *Registry) endInPlace(ctx context.Context, id string, ended []string) error {
	return r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i := slices.IndexFunc(entries, func(e entry) bool { return e.ID == id })
		if i < 0 {
			return nil, false, nil
		}
		kept := slices.DeleteFunc(slices.Clone(entries[i].inPlace), func(file string) bool {
			return slices.Contains(ended, file)
		})
		if len(kept) == len(entries[i].inPlace) {
			return nil, false, nil
		}
		entries[i].inPlace = kept
		return entries, true, nil
	})
}

// endUnsettled ends the unsettled-label record of the file at path, as the
// record stores it.
func (r *Registry) endUnsettled(ctx context.Context, path string) error {
	return r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i := indexByName(entries, namespace.DefaultName)
		if i < 0 {
			return nil, false, nil
		}
		kept := slices.DeleteFunc(slices.Clone(entries[i].unsettled), func(file unsettledFile) bool {
			return file.path == path
		})
		if len(kept) == len(entries[i].unsettled) {
			return nil, false, nil
		}
		entries[i].unsettled = kept
		return entries, true, nil
	})
}

// RecordUnsettled replaces the records of the DAG files that migration found
// with an unsettled workspace label. Each map holds files, absolute with
// their symbolic links resolved, with their labels, "" for a file that
// migration could not read. A file of blocked does not load. A file of
// hidden loads, and is hidden only from a caller whose role in the default
// namespace is a Fallback grant alone; a file in both is blocked. Only
// migration records such files.
func (r *Registry) RecordUnsettled(ctx context.Context, blocked, hidden map[string]string) error {
	records := make([]unsettledFile, 0, len(blocked)+len(hidden))
	for _, path := range slices.Sorted(maps.Keys(blocked)) {
		records = append(records, unsettledFile{path: path, label: blocked[path]})
	}
	for _, path := range slices.Sorted(maps.Keys(hidden)) {
		if _, ok := blocked[path]; !ok {
			records = append(records, unsettledFile{path: path, label: hidden[path], hideOnly: true})
		}
	}
	return r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		if len(records) == 0 && indexByName(entries, namespace.DefaultName) < 0 {
			return nil, false, nil
		}
		entries, i := r.withDefault(entries)
		if slices.Equal(entries[i].unsettled, records) {
			return nil, false, nil
		}
		entries[i].unsettled = records
		return entries, true, nil
	})
}

// EnsureDefault returns the default namespace, registering it first when the
// registry lacks it.
func (r *Registry) EnsureDefault(ctx context.Context) (namespace.Namespace, error) {
	var result namespace.Namespace
	err := r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		next, i := r.withDefault(entries)
		result = next[i].Namespace
		return next, len(next) > len(entries), nil
	})
	return result, err
}

// withDefault returns entries with the default namespace, added when they
// lack it, and its index.
func (r *Registry) withDefault(entries []entry) ([]entry, int) {
	if i := indexByName(entries, namespace.DefaultName); i >= 0 {
		return entries, i
	}
	created := namespace.Namespace{
		ID:          uuid.NewString(),
		Name:        namespace.DefaultName,
		DisplayName: namespace.DefaultName,
		CreatedAt:   r.now().UTC(),
		SlotSeed:    r.dirSeed,
	}
	return append(entries, entry{Namespace: created}), len(entries)
}

// SetDisplayName changes a namespace's display name.
func (r *Registry) SetDisplayName(ctx context.Context, id, displayName string) (namespace.Namespace, error) {
	var result namespace.Namespace
	err := r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i, err := indexByID(entries, id)
		if err != nil {
			return nil, false, err
		}
		next := cmp.Or(displayName, entries[i].Name)
		if err := namespace.ValidateDisplayName(next); err != nil {
			return nil, false, err
		}
		changed := entries[i].DisplayName != next
		entries[i].DisplayName = next
		result = entries[i].Namespace
		return entries, changed, nil
	})
	return result, err
}

// SetDeleting marks or unmarks a namespace as being deleted.
func (r *Registry) SetDeleting(ctx context.Context, id string, deleting bool) (namespace.Namespace, error) {
	var result namespace.Namespace
	err := r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i, err := indexByID(entries, id)
		if err != nil {
			return nil, false, err
		}
		if deleting && entries[i].Name == namespace.DefaultName {
			return nil, false, namespace.ErrDefaultNamespace
		}
		changed := deleting || entries[i].Deleting
		entries[i].Deleting, entries[i].DeleteMark = deleting, ""
		if deleting {
			entries[i].DeleteMark = uuid.NewString()
		}
		result = entries[i].Namespace
		return entries, changed, nil
	})
	return result, err
}

// Delete removes a namespace from the registry.
func (r *Registry) Delete(ctx context.Context, id string) error {
	return r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i, err := indexByID(entries, id)
		if err != nil {
			return nil, false, err
		}
		if entries[i].Name == namespace.DefaultName {
			return nil, false, namespace.ErrDefaultNamespace
		}
		return slices.Delete(entries, i, i+1), true, nil
	})
}

// update runs change on the registry's entries while holding the registry
// lock, and stores the entries it returns when it reports a change.
func (r *Registry) update(ctx context.Context, change func([]entry) ([]entry, bool, error)) error {
	lock := dirlock.New(r.lockDir, &dirlock.LockOptions{
		StaleThreshold: lockStaleThreshold,
		// Hosts that share the data directory can disagree on the time.
		ObserveHeartbeat: true,
	})
	lockedAt, err := r.acquire(ctx, lock)
	if err != nil {
		return fmt.Errorf("namespace registry: lock %s: %w", r.lockDir, err)
	}
	defer func() { _ = lock.Unlock() }()

	entries, err := r.load()
	if err != nil {
		return err
	}
	next, changed, err := change(entries)
	if err != nil || !changed {
		return err
	}
	if !lock.IsHeldByMe() {
		return fmt.Errorf("namespace registry: lock lost before the write: %w", dirlock.ErrLockNotHeld)
	}
	// Shared storage offers no compare-and-swap for a rename, so a writer
	// that lost the lock would replace a newer registry. A contender takes
	// the lock over only after watching it unchanged for lockStaleThreshold
	// from when it saw it first, which is after lockedAt. From this check,
	// the replacement thus has the rest of that time to finish; one that
	// stalls longer can still overwrite a newer registry.
	if r.now().Sub(lockedAt) > writeBudget {
		return fmt.Errorf("namespace registry: lock held too long before the write: %w", dirlock.ErrLockNotHeld)
	}
	return r.store(next)
}

// acquire takes lock and returns the time at which the attempt that took it
// started, before the lock existed.
func (r *Registry) acquire(ctx context.Context, lock dirlock.DirLock) (time.Time, error) {
	ticker := time.NewTicker(lockRetryInterval)
	defer ticker.Stop()
	for {
		attempt := r.now()
		err := lock.TryLock()
		if err == nil {
			return attempt, nil
		}
		if !errors.Is(err, dirlock.ErrLockConflict) {
			return time.Time{}, err
		}
		select {
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

// load reads the registry's entries, ordered by name. A missing file holds
// no namespaces.
func (r *Registry) load() ([]entry, error) {
	data, err := r.readFile()
	if err != nil {
		return nil, err
	}
	return decode(data)
}

// readFile returns the content of the file, or nil when it is missing.
func (r *Registry) readFile() ([]byte, error) {
	data, err := fileutil.ReadFile(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("namespace registry: read %s: %w", r.path, err)
	}
	return data, nil
}

func (r *Registry) store(entries []entry) error {
	content := registryFile{
		SchemaVersion: schemaVersion,
		Namespaces:    make([]storedNamespace, len(entries)),
	}
	for i, e := range entries {
		content.Namespaces[i] = toStored(e)
	}
	data, err := json.MarshalIndent(content, "", "  ")
	if err != nil {
		return fmt.Errorf("namespace registry: encode: %w", err)
	}
	if err := fileutil.WriteFileAtomic(r.path, data, filePerm); err != nil {
		return fmt.Errorf("namespace registry: write %s: %w", r.path, err)
	}
	return nil
}

func decode(data []byte) ([]entry, error) {
	if data == nil {
		return nil, nil
	}
	var content registryFile
	if err := json.Unmarshal(data, &content); err != nil {
		return nil, fmt.Errorf("namespace registry: decode %s: %w", fileName, err)
	}
	if content.SchemaVersion > schemaVersion {
		return nil, fmt.Errorf("namespace registry: %s has schema version %d, newer than %d, which this version of Dagu reads",
			fileName, content.SchemaVersion, schemaVersion)
	}
	entries := make([]entry, len(content.Namespaces))
	for i, p := range content.Namespaces {
		entries[i] = p.toEntry()
	}
	slices.SortFunc(entries, func(a, b entry) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return entries, nil
}

func namespacesOf(entries []entry) []namespace.Namespace {
	namespaces := make([]namespace.Namespace, len(entries))
	for i, e := range entries {
		namespaces[i] = e.Namespace
	}
	return namespaces
}

func indexByName(entries []entry, name string) int {
	return slices.IndexFunc(entries, func(e entry) bool {
		return strings.EqualFold(e.Name, name)
	})
}

func indexByID(entries []entry, id string) (int, error) {
	i := slices.IndexFunc(entries, func(e entry) bool { return e.ID == id })
	if i < 0 {
		return -1, fmt.Errorf("%w: ID %q", namespace.ErrNotFound, id)
	}
	return i, nil
}

func toStored(e entry) storedNamespace {
	p := e.Namespace
	return storedNamespace{
		ID:           p.ID,
		Name:         p.Name,
		DisplayName:  p.DisplayName,
		CreatedAt:    p.CreatedAt,
		MigratedFrom: p.MigratedFrom,
		MigratedDAGs: p.MigratedDAGs,
		InPlaceFiles: e.inPlace,
		SlotSeed:     p.SlotSeed,
		Binding:      storedBinding{CloudProjectID: p.Binding.CloudProjectID},
		Deleting:     p.Deleting,
		DeleteMark:   p.DeleteMark,
		Unsettled:    toStoredUnsettled(e.unsettled),
	}
}

func toStoredUnsettled(files []unsettledFile) []storedUnsettled {
	if len(files) == 0 {
		return nil
	}
	stored := make([]storedUnsettled, len(files))
	for i, f := range files {
		stored[i] = storedUnsettled{Path: f.path, Label: f.label, HideOnly: f.hideOnly}
	}
	return stored
}

func (s storedNamespace) toEntry() entry {
	return entry{
		Namespace: namespace.Namespace{
			ID:           s.ID,
			Name:         s.Name,
			DisplayName:  s.DisplayName,
			CreatedAt:    s.CreatedAt,
			MigratedFrom: s.MigratedFrom,
			MigratedDAGs: s.MigratedDAGs,
			SlotSeed:     s.SlotSeed,
			Binding:      namespace.Binding{CloudProjectID: s.Binding.CloudProjectID},
			Deleting:     s.Deleting,
			DeleteMark:   s.DeleteMark,
		},
		inPlace:   s.InPlaceFiles,
		unsettled: fromStoredUnsettled(s.Unsettled),
	}
}

func fromStoredUnsettled(stored []storedUnsettled) []unsettledFile {
	if len(stored) == 0 {
		return nil
	}
	files := make([]unsettledFile, len(stored))
	for i, s := range stored {
		files[i] = unsettledFile{path: s.Path, label: s.Label, hideOnly: s.HideOnly}
	}
	return files
}
