// Copyright (C) 2026 Yota Hamada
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
	"github.com/dagucloud/dagu/v2/internal/project"
)

// RestoreProject registers again the project called name that unattached
// state directories record, under the ID they record, as CreateProject
// registers a project. Its display name is its name. Besides the errors of
// CreateProject, it returns an error wrapping project.ErrNotFound when no
// unattached state directory records a project called name, one wrapping
// project.ErrNameTaken that names the project with the name, and one
// wrapping project.ErrStateDirTaken when the directories record different
// projects.
func RestoreProject(ctx context.Context, cfg *config.Config, registry project.Registry, name string) (project.Project, error) {
	var restored project.Project
	err := withLifecycleLock(ctx, cfg, func(held func() error) error {
		dirs, err := unattachedOf(ctx, cfg, registry, name)
		if err != nil {
			return err
		}
		if ids := recordedIDs(dirs); len(ids) > 1 {
			return fmt.Errorf("%w: the state directories of %s record different projects (%s); delete them instead",
				project.ErrStateDirTaken, name, strings.Join(ids, ", "))
		}
		existing, err := registry.Get(ctx, name)
		switch {
		case err == nil:
			return fmt.Errorf("%w: project %s has it; delete that project to restore %s, or delete the state directories of %s instead",
				project.ErrNameTaken, existing.Name, name, name)
		case !errors.Is(err, project.ErrNotFound):
			return err
		}
		restored, err = createProject(ctx, cfg, registry, project.CreateInput{ID: dirs[0].ID, Name: name}, held)
		return err
	})
	return restored, err
}

// DeleteUnattached removes the unattached state directories that record a
// project called name, and the state that links migration made in them
// lead to. It returns an error wrapping project.ErrNotFound when no
// unattached state directory records a project called name, one wrapping
// project.ErrDeleteRefused when one of them is or holds a protected path or
// a registered project has the name, and project.ErrLifecycleBusy while
// another create or delete runs.
func DeleteUnattached(ctx context.Context, cfg *config.Config, registry project.Registry, name string) error {
	return withLifecycleLock(ctx, cfg, func(held func() error) error {
		dirs, err := unattachedOf(ctx, cfg, registry, name)
		if err != nil {
			return err
		}
		if err := refuseRegisteredName(ctx, registry, name); err != nil {
			return err
		}
		paths, err := cfg.ProjectPaths(name)
		if err != nil {
			return err
		}
		var linked []string
		for _, id := range recordedIDs(dirs) {
			targets, err := migrationLinks(cfg, paths, project.Project{ID: id, Name: name})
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
			if err := cfg.CheckProjectDAGsDir(dir); err != nil {
				return fmt.Errorf("%w: %w", project.ErrDeleteRefused, err)
			}
		}
		// The links lie in the state directories, so what they lead to
		// goes first.
		for _, target := range linked {
			if err := held(); err != nil {
				return err
			}
			if err := fileutil.RemoveAll(target); err != nil {
				return fmt.Errorf("remove the state %s that a link of project %s leads to: %w", target, name, err)
			}
		}
		for _, dir := range dirs {
			if err := held(); err != nil {
				return err
			}
			if err := removeStateDir(dir.Path, project.Project{ID: dir.ID}); err != nil {
				return err
			}
		}
		return nil
	})
}

// unattachedOf returns the unattached state directories that record a
// project called name, or an error wrapping project.ErrNotFound when there
// is none.
func unattachedOf(ctx context.Context, cfg *config.Config, registry project.Registry, name string) ([]UnattachedStateDir, error) {
	all, err := unattachedStateDirs(ctx, cfg, registry)
	if err != nil {
		return nil, err
	}
	dirs := slices.DeleteFunc(all, func(dir UnattachedStateDir) bool { return dir.Name != name })
	if len(dirs) == 0 {
		return nil, fmt.Errorf("%w: no unattached state directory records a project called %s", project.ErrNotFound, name)
	}
	return dirs, nil
}

// refuseRegisteredName refuses the delete while a registered project has
// the name, as after a registry restored from a backup older than the
// records: that project uses the state directories of the name and the
// state their links lead to.
func refuseRegisteredName(ctx context.Context, registry project.Registry, name string) error {
	existing, err := registry.Get(ctx, name)
	switch {
	case err == nil:
		return fmt.Errorf("%w: project %s has the name and uses its state directories; delete that project to remove them",
			project.ErrDeleteRefused, existing.Name)
	case errors.Is(err, project.ErrNotFound):
		return nil
	default:
		return err
	}
}

// recordedIDs returns the project IDs that dirs record, each once.
func recordedIDs(dirs []UnattachedStateDir) []string {
	var ids []string
	for _, dir := range dirs {
		if !slices.Contains(ids, dir.ID) {
			ids = append(ids, dir.ID)
		}
	}
	return ids
}
