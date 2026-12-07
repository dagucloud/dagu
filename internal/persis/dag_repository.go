// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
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
	if len(r.options.BaseConfigFallback) > 0 {
		loadOpts = append(loadOpts, spec.WithBaseConfigFallback(r.options.BaseConfigFallback...))
	}
	if r.options.WorkspaceBaseConfigDir != "" {
		loadOpts = append(loadOpts, spec.WithWorkspaceBaseConfigDir(r.options.WorkspaceBaseConfigDir))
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
	if opts.AllowBuildErrors {
		return []spec.LoadOption{spec.WithAllowBuildErrors()}
	}
	return nil
}

func (r *DAGRepository) Create(ctx context.Context, id string, source []byte) error {
	return r.store.Create(ctx, id, source)
}

func (r *DAGRepository) Delete(ctx context.Context, id string) error {
	return r.store.Delete(ctx, id)
}

func (r *DAGRepository) Rename(ctx context.Context, oldID, newID string) error {
	return r.store.Rename(ctx, oldID, newID)
}

// WithWriteLock runs fn while holding the underlying store's per-file write
// lock for nameOrPath when the store supports per-file spec locking.
func (r *DAGRepository) WithWriteLock(ctx context.Context, nameOrPath string, fn func() error) error {
	if fn == nil {
		return nil
	}
	if r == nil || r.store == nil {
		return fn()
	}
	locker, ok := r.store.(DAGSpecLocker)
	if !ok {
		return fn()
	}
	return locker.WithWriteLock(ctx, nameOrPath, fn)
}

// WithWriteLocks runs fn while holding the underlying store's per-file write
// locks for all targets in sorted canonical order when supported.
func (r *DAGRepository) WithWriteLocks(ctx context.Context, namesOrPaths []string, fn func() error) error {
	if fn == nil {
		return nil
	}
	if r == nil || r.store == nil || len(namesOrPaths) == 0 {
		return fn()
	}
	if multi, ok := r.store.(DAGSpecMultiLocker); ok {
		return multi.WithWriteLocks(ctx, namesOrPaths, fn)
	}
	locker, ok := r.store.(DAGSpecLocker)
	if !ok {
		return fn()
	}
	var chain func(int) error
	chain = func(idx int) error {
		if idx >= len(namesOrPaths) {
			return fn()
		}
		return locker.WithWriteLock(ctx, namesOrPaths[idx], func() error {
			return chain(idx + 1)
		})
	}
	return chain(0)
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

	loadOpts := r.loadOptions(repositoryLoadOptions(opts)...)
	loadOpts = append(loadOpts, spec.WithoutEval())
	var dag *ir.DAG
	if definition.SourcePath != "" {
		loadOpts = append(loadOpts, spec.WithDefaultName(definition.ID))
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
		return err
	}
	return dag.Validate()
}

func (r *DAGRepository) SetSuspended(ctx context.Context, id string, suspended bool) error {
	return r.store.SetSuspended(ctx, id, suspended)
}

func (r *DAGRepository) IsSuspended(ctx context.Context, id string) (bool, error) {
	return r.store.IsSuspended(ctx, id)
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
