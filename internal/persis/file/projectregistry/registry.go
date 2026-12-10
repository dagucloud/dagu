// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package projectregistry keeps the project registry in one file in the data
// directory.
//
//	<data_dir>/
//	├── projects.json    the registry
//	└── projects.lock/   the lock every writer holds
package projectregistry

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

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/google/uuid"
)

const (
	fileName    = "projects.json"
	lockDirName = "projects.lock"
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

// Registry is a [project.Registry] kept in projects.json. Every process that
// shares the data directory takes the same lock to write it.
type Registry struct {
	path    string
	lockDir string
	// dirSeed is the slot seed of the default project and each migrated one.
	dirSeed string
	// pollTicks returns the ticks on which Watch checks the file, and a
	// function that stops them.
	pollTicks func() (<-chan time.Time, func())
	now       func() time.Time
}

var _ project.Registry = (*Registry)(nil)

// registryFile is the content of projects.json.
type registryFile struct {
	SchemaVersion int             `json:"schema_version"`
	Projects      []storedProject `json:"projects"`
}

type storedProject struct {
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
	// Unsettled is kept on the default project, whose DAG directory holds
	// the files.
	Unsettled []storedUnsettled `json:"unsettled_files,omitempty"`
}

type storedUnsettled struct {
	Path     string `json:"path"`
	Label    string `json:"label"`
	HideOnly bool   `json:"hide_only,omitempty"`
}

// entry is a registered project with the records the registry keeps for
// it.
type entry struct {
	project.Project
	// inPlace holds the paths of the files that run in place as the
	// project's, ended records included.
	inPlace []string
	// unsettled holds, on the default project alone, the files migration
	// found with an unsettled workspace label.
	unsettled []unsettledFile
}

// unsettledFile is a DAG file that migration found with an unsettled
// workspace label.
type unsettledFile struct {
	// path is absolute, with its symbolic links resolved.
	path  string
	label string
	// hideOnly reports that the file loads, and is hidden only from a
	// caller whose role in the default project is a Fallback grant alone.
	// Otherwise the file does not load.
	hideOnly bool
}

type storedBinding struct {
	CloudProjectID string `json:"cloud_project_id,omitempty"`
}

// New returns the registry kept in dataDir, which is paths.data_dir spelled
// as configured. That spelling is also the slot seed it gives the default
// project and each migrated one.
func New(dataDir string) *Registry {
	return &Registry{
		path:      filepath.Join(dataDir, fileName),
		lockDir:   filepath.Join(dataDir, lockDirName),
		dirSeed:   dataDir,
		pollTicks: newPollTicker,
		now:       time.Now,
	}
}

// List returns every registered project, ordered by name.
func (r *Registry) List(_ context.Context) ([]project.Project, error) {
	entries, err := r.load()
	if err != nil {
		return nil, err
	}
	return projectsOf(entries), nil
}

// Get returns the project whose name matches name without regard to case.
func (r *Registry) Get(_ context.Context, name string) (project.Project, error) {
	entries, err := r.load()
	if err != nil {
		return project.Project{}, err
	}
	i := indexByName(entries, name)
	if i < 0 {
		return project.Project{}, fmt.Errorf("%w: %q", project.ErrNotFound, name)
	}
	return entries[i].Project, nil
}

// GetByID returns the project with the given ID.
func (r *Registry) GetByID(_ context.Context, id string) (project.Project, error) {
	entries, err := r.load()
	if err != nil {
		return project.Project{}, err
	}
	i, err := indexByID(entries, id)
	if err != nil {
		return project.Project{}, err
	}
	return entries[i].Project, nil
}

// Create registers a project under in.ID, or a new ID when it is empty.
func (r *Registry) Create(ctx context.Context, in project.CreateInput) (project.Project, error) {
	created, err := r.newEntry(in)
	if err != nil {
		return project.Project{}, err
	}
	err = r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		if i := indexByName(entries, in.Name); i >= 0 {
			return nil, false, fmt.Errorf("%w: %q", project.ErrNameTaken, entries[i].Name)
		}
		if i := slices.IndexFunc(entries, func(e entry) bool { return e.ID == created.ID }); i >= 0 {
			return nil, false, fmt.Errorf("%w: %q has ID %s", project.ErrNameTaken, entries[i].Name, created.ID)
		}
		return append(entries, created), true, nil
	})
	if err != nil {
		return project.Project{}, err
	}
	return created.Project, nil
}

// RegisterMigrated registers the project that the v2 workspace
// in.MigratedFrom becomes, as Create does. When a project of that workspace
// is registered, it keeps that project's ID and name, replaces its
// MigratedDAGs and files that run in place with in's, and returns it.
func (r *Registry) RegisterMigrated(ctx context.Context, in project.CreateInput) (project.Project, error) {
	if in.MigratedFrom == "" {
		return project.Project{}, errors.New("project registry: a migrated project names its workspace")
	}
	created, err := r.newEntry(in)
	if err != nil {
		return project.Project{}, err
	}
	var result project.Project
	err = r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i := slices.IndexFunc(entries, func(e entry) bool { return e.MigratedFrom == in.MigratedFrom })
		if i >= 0 {
			entries[i].MigratedDAGs = created.MigratedDAGs
			entries[i].inPlace = created.inPlace
			result = entries[i].Project
			return entries, true, nil
		}
		if j := indexByName(entries, in.Name); j >= 0 {
			return nil, false, fmt.Errorf("%w: %q", project.ErrNameTaken, entries[j].Name)
		}
		result = created.Project
		return append(entries, created), true, nil
	})
	return result, err
}

// newEntry returns the entry of a project to register from in, under in.ID
// or a new ID. It returns an error when in breaks the name rules.
func (r *Registry) newEntry(in project.CreateInput) (entry, error) {
	if err := project.ValidateName(in.Name); err != nil {
		return entry{}, err
	}
	id := cmp.Or(in.ID, uuid.NewString())
	created := project.Project{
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
	if err := project.ValidateDisplayName(created.DisplayName); err != nil {
		return entry{}, err
	}
	return entry{Project: created, inPlace: slices.Clone(in.InPlaceFiles)}, nil
}

// endInPlace removes the records of ended, files that ran in place as the
// project with the given ID, unless the registry no longer holds them.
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
		i := indexByName(entries, project.DefaultName)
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
// their symbolic links resolved, with their labels. A file of blocked does
// not load. A file of hidden loads, and is hidden only from a caller whose
// role in the default project is a Fallback grant alone; a file in both is
// blocked. Only migration records such files.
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
		if len(records) == 0 && indexByName(entries, project.DefaultName) < 0 {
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

// EnsureDefault returns the default project, registering it first when the
// registry lacks it.
func (r *Registry) EnsureDefault(ctx context.Context) (project.Project, error) {
	var result project.Project
	err := r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		next, i := r.withDefault(entries)
		result = next[i].Project
		return next, len(next) > len(entries), nil
	})
	return result, err
}

// withDefault returns entries with the default project, added when they
// lack it, and its index.
func (r *Registry) withDefault(entries []entry) ([]entry, int) {
	if i := indexByName(entries, project.DefaultName); i >= 0 {
		return entries, i
	}
	created := project.Project{
		ID:          uuid.NewString(),
		Name:        project.DefaultName,
		DisplayName: project.DefaultName,
		CreatedAt:   r.now().UTC(),
		SlotSeed:    r.dirSeed,
	}
	return append(entries, entry{Project: created}), len(entries)
}

// SetDisplayName changes a project's display name.
func (r *Registry) SetDisplayName(ctx context.Context, id, displayName string) (project.Project, error) {
	var result project.Project
	err := r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i, err := indexByID(entries, id)
		if err != nil {
			return nil, false, err
		}
		next := cmp.Or(displayName, entries[i].Name)
		if err := project.ValidateDisplayName(next); err != nil {
			return nil, false, err
		}
		changed := entries[i].DisplayName != next
		entries[i].DisplayName = next
		result = entries[i].Project
		return entries, changed, nil
	})
	return result, err
}

// SetDeleting marks or unmarks a project as being deleted.
func (r *Registry) SetDeleting(ctx context.Context, id string, deleting bool) (project.Project, error) {
	var result project.Project
	err := r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i, err := indexByID(entries, id)
		if err != nil {
			return nil, false, err
		}
		if deleting && entries[i].Name == project.DefaultName {
			return nil, false, project.ErrDefaultProject
		}
		changed := deleting || entries[i].Deleting
		entries[i].Deleting, entries[i].DeleteMark = deleting, ""
		if deleting {
			entries[i].DeleteMark = uuid.NewString()
		}
		result = entries[i].Project
		return entries, changed, nil
	})
	return result, err
}

// Delete removes a project from the registry.
func (r *Registry) Delete(ctx context.Context, id string) error {
	return r.update(ctx, func(entries []entry) ([]entry, bool, error) {
		i, err := indexByID(entries, id)
		if err != nil {
			return nil, false, err
		}
		if entries[i].Name == project.DefaultName {
			return nil, false, project.ErrDefaultProject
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
		return fmt.Errorf("project registry: lock %s: %w", r.lockDir, err)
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
		return fmt.Errorf("project registry: lock lost before the write: %w", dirlock.ErrLockNotHeld)
	}
	// Shared storage offers no compare-and-swap for a rename, so a writer
	// that lost the lock would replace a newer registry. A contender takes
	// the lock over only after watching it unchanged for lockStaleThreshold
	// from when it saw it first, which is after lockedAt. From this check,
	// the replacement thus has the rest of that time to finish; one that
	// stalls longer can still overwrite a newer registry.
	if r.now().Sub(lockedAt) > writeBudget {
		return fmt.Errorf("project registry: lock held too long before the write: %w", dirlock.ErrLockNotHeld)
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
// no projects.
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
		return nil, fmt.Errorf("project registry: read %s: %w", r.path, err)
	}
	return data, nil
}

func (r *Registry) store(entries []entry) error {
	content := registryFile{
		SchemaVersion: schemaVersion,
		Projects:      make([]storedProject, len(entries)),
	}
	for i, e := range entries {
		content.Projects[i] = toStored(e)
	}
	data, err := json.MarshalIndent(content, "", "  ")
	if err != nil {
		return fmt.Errorf("project registry: encode: %w", err)
	}
	if err := fileutil.WriteFileAtomic(r.path, data, filePerm); err != nil {
		return fmt.Errorf("project registry: write %s: %w", r.path, err)
	}
	return nil
}

func decode(data []byte) ([]entry, error) {
	if data == nil {
		return nil, nil
	}
	var content registryFile
	if err := json.Unmarshal(data, &content); err != nil {
		return nil, fmt.Errorf("project registry: decode %s: %w", fileName, err)
	}
	if content.SchemaVersion > schemaVersion {
		return nil, fmt.Errorf("project registry: %s has schema version %d, newer than %d, which this version of Dagu reads",
			fileName, content.SchemaVersion, schemaVersion)
	}
	entries := make([]entry, len(content.Projects))
	for i, p := range content.Projects {
		entries[i] = p.toEntry()
	}
	slices.SortFunc(entries, func(a, b entry) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return entries, nil
}

func projectsOf(entries []entry) []project.Project {
	projects := make([]project.Project, len(entries))
	for i, e := range entries {
		projects[i] = e.Project
	}
	return projects
}

func indexByName(entries []entry, name string) int {
	return slices.IndexFunc(entries, func(e entry) bool {
		return strings.EqualFold(e.Name, name)
	})
}

func indexByID(entries []entry, id string) (int, error) {
	i := slices.IndexFunc(entries, func(e entry) bool { return e.ID == id })
	if i < 0 {
		return -1, fmt.Errorf("%w: ID %q", project.ErrNotFound, id)
	}
	return i, nil
}

func toStored(e entry) storedProject {
	p := e.Project
	return storedProject{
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

func (s storedProject) toEntry() entry {
	return entry{
		Project: project.Project{
			ID:           s.ID,
			Name:         s.Name,
			DisplayName:  s.DisplayName,
			CreatedAt:    s.CreatedAt,
			MigratedFrom: s.MigratedFrom,
			MigratedDAGs: s.MigratedDAGs,
			SlotSeed:     s.SlotSeed,
			Binding:      project.Binding{CloudProjectID: s.Binding.CloudProjectID},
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
