// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// DAGRepository provides application-level access to DAG definitions.
type DAGRepository struct {
	store   DAGDefinitionStore
	options DAGRepositoryOptions
}

// Calendars returns the source of the calendar files that schedules name,
// or nil when the repository has none.
func (r *DAGRepository) Calendars() *spec.CalendarSource {
	return r.options.Calendars
}

// NewDAGRepository creates a repository backed by the given definition store.
func NewDAGRepository(store DAGDefinitionStore, options DAGRepositoryOptions) *DAGRepository {
	return &DAGRepository{store: store, options: options}
}

func (r *DAGRepository) loadOptions(opts ...spec.LoadOption) []spec.LoadOption {
	loadOpts := make([]spec.LoadOption, 0, len(opts)+2)
	if r.options.BaseConfigPath != "" {
		loadOpts = append(loadOpts, spec.WithBaseConfig(r.options.BaseConfigPath))
	}
	if r.options.DAGsDir != "" {
		loadOpts = append(loadOpts, spec.WithDAGsDir(r.options.DAGsDir))
	}
	if r.options.Calendars != nil {
		loadOpts = append(loadOpts, spec.WithCalendars(r.options.Calendars))
	}
	return append(loadOpts, opts...)
}

func repositoryLoadOptions(opts DAGLoadOptions) []spec.LoadOption {
	var loadOpts []spec.LoadOption
	if opts.AllowBuildErrors {
		loadOpts = append(loadOpts, spec.WithAllowBuildErrors())
	}
	if opts.WithoutSchemaFetch {
		loadOpts = append(loadOpts, spec.WithoutSchemaFetch())
	}
	return loadOpts
}

func (r *DAGRepository) Create(ctx context.Context, id string, source []byte) error {
	return r.store.Create(ctx, id, source)
}

// CreateFile runs write, which creates the file of the DAG called name at
// relPath, a slash-separated path in the DAG directory, as Create creates a
// DAG. It returns ErrDAGAlreadyExists, and does not run write, when another
// file holds a DAG of that name. write must fail when a file is at relPath.
func (r *DAGRepository) CreateFile(ctx context.Context, name, relPath string, write func() error) error {
	return r.store.CreateFile(ctx, name, relPath, write)
}

func (r *DAGRepository) Delete(ctx context.Context, id string) error {
	return r.store.Delete(ctx, id)
}

// DeleteIfMatch deletes the DAG id when its source still has the SHA-256
// expectedSHA256. Otherwise it deletes nothing and returns an error that
// wraps ErrConflict.
func (r *DAGRepository) DeleteIfMatch(ctx context.Context, id, expectedSHA256 string) error {
	return r.store.DeleteIfMatch(ctx, id, expectedSHA256)
}

// DAGAt returns the name of the DAG whose file is at relPath, a
// slash-separated path in the DAG directory, or "" when a lookup of the DAG
// by its name finds no DAG or another file. It reads no DAG file.
func (r *DAGRepository) DAGAt(ctx context.Context, relPath string) (string, error) {
	return r.store.DAGAt(ctx, relPath)
}

// CheckVisible returns nil when the caller of ctx may see the file at
// relPath, a slash-separated path in the DAG directory. A file that belongs
// to another namespace or to the library gets an error that wraps
// ErrOwnedElsewhere, and one that the DAG requests may hide from the caller
// gets one that wraps os.ErrNotExist. It reads no file.
func (r *DAGRepository) CheckVisible(ctx context.Context, relPath string) error {
	return r.store.CheckVisible(ctx, relPath)
}

// Discoverable reports whether a file at relPath, a slash-separated path
// in the DAG directory, is loaded as a DAG once it is there.
func (r *DAGRepository) Discoverable(relPath string) bool {
	return r.store.Discoverable(relPath)
}

func (r *DAGRepository) Rename(ctx context.Context, oldID, newID string) error {
	return r.store.Rename(ctx, oldID, newID)
}

// WithFileLocks runs fn while holding the write lock of each DAG file at
// paths, as DAGDefinitionStore describes.
func (r *DAGRepository) WithFileLocks(ctx context.Context, paths []string, fn func() error) error {
	return r.store.WithFileLocks(ctx, paths, fn)
}

func (r *DAGRepository) GetMetadata(ctx context.Context, id string) (*ir.DAG, error) {
	return r.store.GetMetadata(ctx, id)
}

// MetadataByIDs returns the metadata of each DAG that an id names, by id. An
// id that names no DAG, or a DAG whose metadata cannot be read, is left out.
func (r *DAGRepository) MetadataByIDs(ctx context.Context, ids []string) (map[string]*ir.DAG, error) {
	return r.store.MetadataByIDs(ctx, ids)
}

// ServiceDAGNames returns the names of the DAGs that set a restart policy.
func (r *DAGRepository) ServiceDAGNames(ctx context.Context) ([]string, error) {
	return r.store.ServiceDAGNames(ctx)
}

// SavedServiceDAGNames returns the names of the DAGs that set a restart
// policy without building a listing, or false when none is saved.
func (r *DAGRepository) SavedServiceDAGNames() ([]string, bool) {
	return r.store.SavedServiceDAGNames()
}

func (r *DAGRepository) GetDetails(ctx context.Context, id string, opts DAGLoadOptions) (*ir.DAG, error) {
	definition, err := r.store.Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to locate DAG %s: %w", id, err)
	}
	return r.loadDetails(ctx, id, definition, opts)
}

// GetSavedDetails is GetDetails that finds the DAG as the store's GetSaved
// does, so it never scans the DAG directories or writes their listing.
func (r *DAGRepository) GetSavedDetails(ctx context.Context, id string, opts DAGLoadOptions) (*ir.DAG, error) {
	definition, err := r.store.GetSaved(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to locate DAG %s: %w", id, err)
	}
	return r.loadDetails(ctx, id, definition, opts)
}

// HasSaved reports whether the store's GetSaved finds the DAG called id.
func (r *DAGRepository) HasSaved(ctx context.Context, id string) bool {
	_, err := r.store.GetSaved(ctx, id)
	return err == nil
}

// loadDetails builds the DAG of definition, the one called id.
func (r *DAGRepository) loadDetails(ctx context.Context, id string, definition DAGDefinition, opts DAGLoadOptions) (*ir.DAG, error) {
	var err error
	loadOpts := r.loadOptions(repositoryLoadOptions(opts)...)
	loadOpts = append(loadOpts, spec.WithoutEval())
	var dag *ir.DAG
	if definition.SourcePath != "" {
		loadOpts = append(loadOpts, spec.WithDefaultName(definition.ID), spec.WithEntryFile(definition.EntryPath))
		dag, err = spec.LoadYAMLAt(ctx, definition.Source, definition.SourcePath, loadOpts...)
	} else {
		loadOpts = append(loadOpts, spec.WithName(definition.ID))
		dag, err = spec.LoadYAML(ctx, definition.Source, loadOpts...)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load DAG %s: %w", id, err)
	}
	return dag, nil
}

// Locate returns the path that a lookup of id finds, before links are
// followed, or "" when the store keeps DAGs in no file.
func (r *DAGRepository) Locate(ctx context.Context, id string) (string, error) {
	definition, err := r.store.Get(ctx, id)
	if err != nil {
		return "", err
	}
	return definition.EntryPath, nil
}

func (r *DAGRepository) GetSpec(ctx context.Context, id string) (string, error) {
	definition, err := r.store.Get(ctx, id)
	if err != nil {
		return "", err
	}
	return string(definition.Source), nil
}

func (r *DAGRepository) LoadSpec(ctx context.Context, source []byte, name string, opts DAGLoadOptions) (*ir.DAG, error) {
	loadOpts := r.loadOptions(repositoryLoadOptions(opts)...)
	loadOpts = append(loadOpts, spec.WithName(name), spec.WithoutEval())
	return spec.LoadYAML(ctx, source, loadOpts...)
}

// UpdateSpec writes source as the spec of the DAG called id once source loads
// and validates. When source itself does not load, the error is a
// *SpecLoadError.
func (r *DAGRepository) UpdateSpec(ctx context.Context, id string, source []byte) error {
	if err := r.validateSpec(ctx, id, source); err != nil {
		return err
	}
	return r.store.Update(ctx, id, source)
}

// UpdateSpecIfMatch is UpdateSpec for a source that was read with the SHA-256
// expectedSHA256. When the source changed since, it writes nothing and
// returns an error that wraps ErrConflict.
func (r *DAGRepository) UpdateSpecIfMatch(ctx context.Context, id, expectedSHA256 string, source []byte) error {
	if err := r.validateSpec(ctx, id, source); err != nil {
		return err
	}
	return r.store.UpdateIfMatch(ctx, id, expectedSHA256, source)
}

// SpecLoadError reports that a submitted DAG spec does not load.
type SpecLoadError struct{ Err error }

func (e *SpecLoadError) Error() string { return e.Err.Error() }
func (e *SpecLoadError) Unwrap() error { return e.Err }

// validateSpec loads source as the DAG id and validates it.
func (r *DAGRepository) validateSpec(ctx context.Context, id string, source []byte) error {
	definition, err := r.store.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("failed to locate DAG %s: %w", id, err)
	}

	loadOpts := r.loadOptions(spec.WithoutEval())
	var dag *ir.DAG
	if definition.SourcePath != "" {
		loadOpts = append(loadOpts, spec.WithDefaultName(definition.ID))
		dag, err = spec.LoadYAMLAt(ctx, source, definition.SourcePath, loadOpts...)
	} else {
		loadOpts = append(loadOpts, spec.WithName(id))
		dag, err = spec.LoadYAML(ctx, source, loadOpts...)
	}
	if err != nil {
		if errors.Is(err, spec.ErrBaseConfig) || ctx.Err() != nil {
			return err
		}
		return &SpecLoadError{Err: err}
	}
	return dag.Validate()
}

func (r *DAGRepository) SetSuspended(ctx context.Context, id string, suspended bool) error {
	return r.store.SetSuspended(ctx, id, suspended)
}

func (r *DAGRepository) IsSuspended(ctx context.Context, id string) (bool, error) {
	return r.store.IsSuspended(ctx, id)
}

// SuspensionSnapshot returns a check that answers IsSuspended from one read
// of the suspensions.
func (r *DAGRepository) SuspensionSnapshot(ctx context.Context) (func(ctx context.Context, id string) (bool, error), error) {
	return r.store.SuspensionSnapshot(ctx)
}

// CarrySuspension suspends the DAG newID since the same time when the DAG
// oldID is suspended, for a caller that renames the file itself.
func (r *DAGRepository) CarrySuspension(ctx context.Context, oldID, newID string) error {
	return r.store.CarrySuspension(ctx, oldID, newID)
}

// CarryData gives the DAG newID a copy of what is kept for the DAG oldID, for
// a caller that renames the file itself. See [DAGData].
func (r *DAGRepository) CarryData(ctx context.Context, oldID, newID string, keep, webhook bool) (drop func(context.Context) (webhookLeft bool), err error) {
	return r.store.CarryData(ctx, oldID, newID, keep, webhook)
}

// NamesInUse returns how other DAGs than the one whose file is at the path
// except use the file name of each of ids. See [DAGDefinitionStore].
func (r *DAGRepository) NamesInUse(ctx context.Context, ids []string, except string) (map[string]DAGNameUse, error) {
	return r.store.NamesInUse(ctx, ids, except)
}

// SuspendedSince reports when the suspension of a DAG began, or false when
// the DAG is not suspended.
func (r *DAGRepository) SuspendedSince(ctx context.Context, id string) (time.Time, bool, error) {
	return r.store.SuspendedSince(ctx, id)
}

// MigrateSuspensionState makes legacy suspension state available in primary storage
// without removing the legacy state.
func (r *DAGRepository) MigrateSuspensionState(ctx context.Context) error {
	return r.store.MigrateSuspensionState(ctx)
}
