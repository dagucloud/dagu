// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/spec"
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

// unsettledAccess returns how a caller reaches the file that owner places
// in the store's project. fallbackOnly reports whether the caller's role in
// the default project is a Fallback grant alone.
func (scope *projectScope) unsettledAccess(owner Owner, fallbackOnly func() (bool, error)) (unsettledAccess, error) {
	switch {
	case !owner.Is(scope.name):
		return unsettledReadable, nil
	case owner.UnsettledLabel != "":
		return unsettledBlocked, nil
	case owner.hiddenLabel == "":
		return unsettledReadable, nil
	}
	hidden, err := fallbackOnly()
	if err != nil || !hidden {
		return unsettledReadable, err
	}
	return unsettledHidden, nil
}

// unsettledOwner returns the owner of the default project's file at path,
// with the record migration made of it for an unsettled workspace label. A
// record applies while the file's first document has a workspace label,
// and also while the file is absent or does not parse. labelled reports
// that the caller read such a label, so the file is not read again.
func (o *Owners) unsettledOwner(ctx context.Context, path string, labelled bool) (Owner, error) {
	owner := Owner{Project: project.DefaultName}
	if o.inPlace == nil {
		return owner, nil
	}
	label, hideOnly, err := o.inPlace.UnsettledLabel(ctx, path)
	if err != nil || label == "" {
		return owner, err
	}
	if !labelled {
		dag, err := spec.Load(ctx, path, spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation())
		if err == nil {
			// As a listing does, a label that names the workspace a
			// project was made from is no longer the recorded one.
			name, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
			if state == workspace.WorkspaceLabelMissing {
				return owner, nil
			}
			if state == workspace.WorkspaceLabelValid {
				placed, err := o.migratedFrom(ctx)
				if err != nil || placed[name] {
					return owner, err
				}
			}
		}
	}
	if hideOnly {
		owner.hiddenLabel = label
	} else {
		owner.UnsettledLabel = label
	}
	return owner, nil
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
	access, err := scope.unsettledAccess(owner, func() (bool, error) { return scope.owners.fallbackOnly(ctx) })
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
		"DAG %s does not load: migration could not place its workspace label %q in a project; "+
			"remove the workspace label from the file's first document, or move the file into a project's DAG directory",
		target, label)}
}

// unsettledFilter leaves out of one listing of a store the files that the
// caller may not read. Migration records no file whose label names exactly
// the workspace a project was made from, so the filter reads the registry
// once and looks up the records of the other labelled files alone. It
// decides once per listing whether the caller is fallback-only.
type unsettledFilter struct {
	store *Store
	// placed holds the workspace names the registered projects were made
	// from, once read.
	placed map[string]bool
	// fallback holds the answer of Owners.fallbackOnly, once asked.
	fallback *bool
}

// check returns whether the listing for ctx leaves out dag, and the issue
// it reports when dag does not load.
func (f *unsettledFilter) check(ctx context.Context, dag *ir.DAG) (bool, string, error) {
	scope := f.store.project
	if scope == nil || dag == nil || scope.owners.inPlace == nil {
		return false, "", nil
	}
	// A file that does not build may have lost its labels in the index, so
	// its record still applies until it builds without a workspace label.
	label, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	if state == workspace.WorkspaceLabelMissing && len(dag.BuildErrors) == 0 {
		return false, "", nil
	}
	if state == workspace.WorkspaceLabelValid {
		placed, err := f.placedLabels(ctx)
		if err != nil {
			return false, "", err
		}
		if placed[label] {
			return false, "", nil
		}
	}
	owner, _, err := scope.owners.of(ctx, dag.Location, true)
	if err != nil {
		return false, "", err
	}
	access, err := scope.unsettledAccess(owner, func() (bool, error) {
		if f.fallback == nil {
			hidden, err := scope.owners.fallbackOnly(ctx)
			if err != nil {
				return false, err
			}
			f.fallback = &hidden
		}
		return *f.fallback, nil
	})
	switch {
	case err != nil:
		return false, "", err
	case access == unsettledBlocked:
		return true, unsettledLoadError(dag.FileName(), owner.UnsettledLabel).Error(), nil
	default:
		return access == unsettledHidden, "", nil
	}
}

// placedLabels returns the workspace names the registered projects were
// made from.
func (f *unsettledFilter) placedLabels(ctx context.Context) (map[string]bool, error) {
	if f.placed != nil {
		return f.placed, nil
	}
	placed, err := f.store.project.owners.migratedFrom(ctx)
	if err != nil {
		return nil, err
	}
	f.placed = placed
	return placed, nil
}

// migratedFrom returns the workspace names the registered projects were
// made from.
func (o *Owners) migratedFrom(ctx context.Context) (map[string]bool, error) {
	placed := map[string]bool{}
	if o.registry == nil {
		return placed, nil
	}
	projects, err := o.registry.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		if p.MigratedFrom != "" {
			placed[p.MigratedFrom] = true
		}
	}
	return placed, nil
}
