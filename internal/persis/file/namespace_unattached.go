// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// RestoreNamespace registers again the namespace called name that unattached
// state directories record, under the ID they record, as CreateNamespace
// registers a namespace. Its display name is its name. Besides the errors of
// CreateNamespace, it returns an error wrapping namespace.ErrNotFound when no
// unattached state directory records a namespace called name, one wrapping
// namespace.ErrNameTaken that names the namespace with the name, and one
// wrapping namespace.ErrStateDirTaken when the directories record different
// namespaces.
func RestoreNamespace(ctx context.Context, cfg *config.Config, registry namespace.Registry, name string) (namespace.Namespace, error) {
	var restored namespace.Namespace
	err := withLifecycleLock(ctx, cfg, func(held func() error) error {
		dirs, err := unattachedOf(ctx, cfg, registry, name)
		if err != nil {
			return err
		}
		if ids := recordedIDs(dirs); len(ids) > 1 {
			return fmt.Errorf("%w: the state directories of %s record different namespaces (%s); delete them instead",
				namespace.ErrStateDirTaken, name, strings.Join(ids, ", "))
		}
		existing, err := registry.Get(ctx, name)
		switch {
		case err == nil:
			return fmt.Errorf("%w: namespace %s has it; delete that namespace to restore %s, or delete the state directories of %s instead",
				namespace.ErrNameTaken, existing.Name, name, name)
		case !errors.Is(err, namespace.ErrNotFound):
			return err
		}
		restored, err = createNamespace(ctx, cfg, registry, namespace.CreateInput{ID: dirs[0].ID, Name: name}, held)
		return err
	})
	return restored, err
}

// DeleteUnattached removes the unattached state directories that record a
// namespace called name, and the state that links migration made in them
// lead to. It returns an error wrapping namespace.ErrNotFound when no
// unattached state directory records a namespace called name, one wrapping
// namespace.ErrDeleteRefused when one of them is or holds a protected path or
// a registered namespace has the name, and namespace.ErrLifecycleBusy while
// another create or delete runs.
func DeleteUnattached(ctx context.Context, cfg *config.Config, registry namespace.Registry, name string) error {
	return withLifecycleLock(ctx, cfg, func(held func() error) error {
		dirs, err := unattachedOf(ctx, cfg, registry, name)
		if err != nil {
			return err
		}
		if err := refuseRegisteredName(ctx, registry, name); err != nil {
			return err
		}
		paths, err := cfg.NamespacePaths(name)
		if err != nil {
			return err
		}
		var linked []string
		for _, id := range recordedIDs(dirs) {
			targets, err := migrationLinks(cfg, paths, namespace.Namespace{ID: id, Name: name})
			if err != nil {
				return err
			}
			linked = append(linked, targets...)
		}
		removed := slices.Clone(linked)
		for _, dir := range dirs {
			removed = append(removed, dir.Path)
		}
		for _, dir := range removed {
			if err := cfg.CheckNamespaceDAGsDir(dir); err != nil {
				return fmt.Errorf("%w: %w", namespace.ErrDeleteRefused, err)
			}
		}
		// The links lie in the state directories, so what they lead to
		// goes first.
		for _, target := range linked {
			if err := held(); err != nil {
				return err
			}
			if err := fileutil.RemoveAll(target); err != nil {
				return fmt.Errorf("remove the state %s that a link of namespace %s leads to: %w", target, name, err)
			}
		}
		for _, dir := range dirs {
			if err := held(); err != nil {
				return err
			}
			if err := removeStateDir(dir.Path, namespace.Namespace{ID: dir.ID}); err != nil {
				return err
			}
		}
		return nil
	})
}

// unattachedOf returns the unattached state directories that record a
// namespace called name, or an error wrapping namespace.ErrNotFound when there
// is none.
func unattachedOf(ctx context.Context, cfg *config.Config, registry namespace.Registry, name string) ([]UnattachedStateDir, error) {
	all, err := unattachedStateDirs(ctx, cfg, registry)
	if err != nil {
		return nil, err
	}
	dirs := slices.DeleteFunc(all, func(dir UnattachedStateDir) bool { return dir.Name != name })
	if len(dirs) == 0 {
		return nil, fmt.Errorf("%w: no unattached state directory records a namespace called %s", namespace.ErrNotFound, name)
	}
	return dirs, nil
}

// refuseRegisteredName refuses the delete while a registered namespace has
// the name, as after a registry restored from a backup older than the
// records: that namespace uses the state directories of the name and the
// state their links lead to.
func refuseRegisteredName(ctx context.Context, registry namespace.Registry, name string) error {
	existing, err := registry.Get(ctx, name)
	switch {
	case err == nil:
		return fmt.Errorf("%w: namespace %s has the name and uses its state directories; delete that namespace to remove them",
			namespace.ErrDeleteRefused, existing.Name)
	case errors.Is(err, namespace.ErrNotFound):
		return nil
	default:
		return err
	}
}

// recordedIDs returns the namespace IDs that dirs record, each once.
func recordedIDs(dirs []UnattachedStateDir) []string {
	var ids []string
	for _, dir := range dirs {
		if !slices.Contains(ids, dir.ID) {
			ids = append(ids, dir.ID)
		}
	}
	return ids
}
