// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// A default-project file that migration recorded for an unsettled
// workspace label is, for the caller of a lookup or listing:
//
//	record      caller                                 file
//	blocking    anyone                                 does not load
//	hide-only   role in default is a Fallback grant    not found
//	hide-only   any other                              loads
type unsettledAccess int

const (
	unsettledReadable unsettledAccess = iota
	unsettledHidden
	unsettledBlocked
)

// unsettledAccess returns how the caller of ctx reaches the file that owner
// places in the store's project.
func (scope *projectScope) unsettledAccess(ctx context.Context, owner Owner) (unsettledAccess, error) {
	if owner.UnsettledLabel == "" || !owner.Is(scope.name) {
		return unsettledReadable, nil
	}
	if !owner.hideOnly {
		return unsettledBlocked, nil
	}
	hidden, err := scope.owners.fallbackOnly(ctx)
	if err != nil || !hidden {
		return unsettledReadable, err
	}
	return unsettledHidden, nil
}

// fallbackOnly reports whether the role of the caller of ctx in the default
// project comes only from a Fallback grant. A context without a user, as
// of the scheduler or a request to which roles do not apply, has no such
// role.
func (o *Owners) fallbackOnly(ctx context.Context) (bool, error) {
	user, ok := auth.UserFromContext(ctx)
	if !ok || o.registry == nil ||
		!slices.ContainsFunc(user.ProjectGrants, func(g auth.ProjectGrant) bool { return g.Fallback }) {
		return false, nil
	}
	def, err := o.registry.Get(ctx, project.DefaultName)
	if err != nil {
		return false, err
	}
	return auth.FallbackOnlyIn(auth.ServerRole(user.Role, user.WorkspaceAccess), user.ProjectGrants, def.ID), nil
}

// refuseUnsettled returns the error of a lookup of target that reaches the
// file owner places, when the caller of ctx may not read that file: the
// load error of a blocking record, or not found for a hidden file. It
// returns nil otherwise.
func (scope *projectScope) refuseUnsettled(ctx context.Context, target string, owner Owner) error {
	access, err := scope.unsettledAccess(ctx, owner)
	switch {
	case err != nil:
		return err
	case access == unsettledBlocked:
		return unsettledLoadError(target, owner.UnsettledLabel)
	case access == unsettledHidden:
		return scope.lookupError(target, Owner{}, false)
	default:
		return nil
	}
}

// unsettledLoadError is the error of a file that does not load until its
// workspace label is settled.
func unsettledLoadError(target, label string) error {
	return &projectLookupError{msg: fmt.Sprintf(
		"DAG %s does not load: migration found its workspace label %q, which names no workspace that became a project; "+
			"remove the workspace label from the file's first document, or move the file into a project's DAG directory",
		target, label)}
}

// unsettledFilter leaves out of one listing of a store the files that the
// caller may not read. Migration records no file whose label names a
// project it made, so the filter reads the registry once and looks up the
// records of the other labelled files alone.
type unsettledFilter struct {
	store *Store
	// placed holds the workspace names and the folded names of the
	// registered projects, once read.
	placed map[string]bool
}

// check returns whether the listing for ctx leaves out dag, and the issue
// it reports when dag does not load.
func (f *unsettledFilter) check(ctx context.Context, dag *ir.DAG) (bool, string, error) {
	scope := f.store.project
	if scope == nil || dag == nil || scope.owners.inPlace == nil {
		return false, "", nil
	}
	label, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	if state == workspace.WorkspaceLabelMissing {
		return false, "", nil
	}
	if state == workspace.WorkspaceLabelValid {
		placed, err := f.placedLabels(ctx)
		if err != nil {
			return false, "", err
		}
		if placed[label] || placed[strings.ToLower(label)] {
			return false, "", nil
		}
	}
	owner, err := scope.owners.Of(ctx, dag.Location)
	if err != nil {
		return false, "", err
	}
	access, err := scope.unsettledAccess(ctx, owner)
	switch {
	case err != nil:
		return false, "", err
	case access == unsettledBlocked:
		return true, unsettledLoadError(dag.FileName(), owner.UnsettledLabel).Error(), nil
	default:
		return access == unsettledHidden, "", nil
	}
}

// placedLabels returns the labels that name a project migration made: the
// workspace name it was made from, and its name in lower case.
func (f *unsettledFilter) placedLabels(ctx context.Context) (map[string]bool, error) {
	if f.placed != nil {
		return f.placed, nil
	}
	placed := map[string]bool{}
	if registry := f.store.project.owners.registry; registry != nil {
		projects, err := registry.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range projects {
			if p.MigratedFrom != "" {
				placed[p.MigratedFrom] = true
				placed[strings.ToLower(p.Name)] = true
			}
		}
	}
	f.placed = placed
	return placed, nil
}
