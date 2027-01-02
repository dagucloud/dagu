// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/workspace"
)

// A default-namespace file that migration recorded for an unsettled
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
// in the store's namespace. fallbackOnly reports whether the caller's role in
// the default namespace is a Fallback grant alone.
func (scope *namespaceScope) unsettledAccess(owner Owner, fallbackOnly func() (bool, error)) (unsettledAccess, error) {
	switch {
	case !owner.Is(scope.name) || owner.unsettled == nil:
		return unsettledReadable, nil
	case !owner.unsettled.HideOnly:
		return unsettledBlocked, nil
	}
	hidden, err := fallbackOnly()
	if err != nil || !hidden {
		return unsettledReadable, err
	}
	return unsettledHidden, nil
}

// firstLabel is the workspace label of a file's first document, as a
// caller read it.
type firstLabel struct {
	value string
	state workspace.WorkspaceLabelState
}

// defaultOwner returns the owner of the default namespace's file at path. A
// record that migration made of the file for an unsettled workspace label
// applies while the file's first document has a workspace label, and also
// while the file is absent or does not parse; a read that finds no label
// ends it. Without a record, a label that names a namespace made from a v2
// workspace keeps the file from loading. label is the label the caller
// read, or nil to read it from the file.
func (o *Owners) defaultOwner(ctx context.Context, path string, label *firstLabel) (Owner, error) {
	owner := Owner{Namespace: namespace.DefaultName}
	if o.inPlace == nil {
		return owner, nil
	}
	record, recorded, err := o.inPlace.Unsettled(ctx, path)
	if err != nil {
		return owner, err
	}
	if label == nil {
		label = readFirstLabel(ctx, path)
	}
	switch {
	case label != nil && label.state == workspace.WorkspaceLabelMissing:
		if recorded {
			// The read stays served as unlabelled; the next read that finds
			// the record tries again.
			if err := o.inPlace.EndUnsettled(ctx, path); err != nil {
				logger.Warn(ctx, "Failed to end the record of a DAG file without a workspace label",
					tag.File(path), tag.Error(err))
			}
		}
	case recorded:
		owner.unsettled = &record
	case label != nil && label.state == workspace.WorkspaceLabelValid:
		owner.migratedTo, err = o.inPlace.MigratedNamespace(ctx, label.value)
	}
	return owner, err
}

// readFirstLabel returns the workspace label of the first document of the
// file at path, or nil when the file is absent or does not parse.
func readFirstLabel(ctx context.Context, path string) *firstLabel {
	dag, err := spec.Load(ctx, path, spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation())
	if err != nil {
		return nil
	}
	value, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	return &firstLabel{value: value, state: state}
}

// fallbackOnly reports whether the role of the caller of ctx in the default
// namespace comes only from a Fallback grant. A context without a user, as
// of the scheduler or a request to which roles do not apply, has no such
// role.
func (o *Owners) fallbackOnly(ctx context.Context) (bool, error) {
	user, ok := auth.UserFromContext(ctx)
	if !ok || o.registry == nil ||
		!slices.ContainsFunc(user.NamespaceGrants, func(g auth.NamespaceGrant) bool { return g.Fallback }) {
		return false, nil
	}
	def, err := o.registry.Get(ctx, namespace.DefaultName)
	if err != nil {
		return false, err
	}
	return auth.FallbackOnlyIn(auth.ServerRole(user.Role, user.WorkspaceAccess), user.NamespaceGrants, def.ID), nil
}

// refuseUnsettled returns the error of a lookup of target that reaches the
// file owner places, when the caller of ctx may not read that file: the
// load error of a blocking record, or not found for a hidden file. It
// returns nil otherwise.
func (scope *namespaceScope) refuseUnsettled(ctx context.Context, target string, owner Owner) error {
	if owner.migratedTo != "" {
		return scope.owners.migratedLabelError(target, owner.migratedTo)
	}
	access, err := scope.unsettledAccess(owner, func() (bool, error) { return scope.owners.fallbackOnly(ctx) })
	switch {
	case err != nil:
		return err
	case access == unsettledBlocked:
		return unsettledLoadError(target, owner.unsettled.Label)
	case access == unsettledHidden:
		return scope.lookupError(target, Owner{}, false)
	default:
		return nil
	}
}

// unsettledError reports a file that does not load until its workspace
// label is settled: removed, or its file moved into a namespace. Callers
// treat it as a DAG they cannot find, as persis.ErrDAGNotFound and
// os.ErrNotExist, but one that must tell it apart from a missing file
// matches persis.ErrDAGBlocked: the file exists and stays refused.
type unsettledError struct {
	msg string
}

func (e *unsettledError) Error() string { return e.msg }

func (e *unsettledError) Is(target error) bool {
	return target == persis.ErrDAGBlocked || target == persis.ErrDAGNotFound || target == os.ErrNotExist
}

// unsettledLoadError is the error of a file that does not load until its
// workspace label is settled. label is the label that migration recorded,
// or "" when it could not read the file.
func unsettledLoadError(target, label string) error {
	if label == "" {
		return &unsettledError{msg: fmt.Sprintf(
			"DAG %s does not load: migration could not read the file to find its workspace label; once the file "+
				"parses, remove the workspace label from its first document, or move it into a namespace's DAG directory",
			target)}
	}
	return &unsettledError{msg: fmt.Sprintf(
		"DAG %s does not load: migration could not place its workspace label %q in a namespace; "+
			"remove the workspace label from the file's first document, or move the file into a namespace's DAG directory",
		target, label)}
}

// migratedLabelError is the error of a default-namespace file whose
// workspace label names the namespace called name, made from a v2 workspace.
func (o *Owners) migratedLabelError(target, name string) error {
	return &unsettledError{msg: fmt.Sprintf(
		"DAG %s does not load: its workspace label names namespace %q; "+
			"move the file to %s or remove the workspace label from its first document",
		target, name, filepath.Join(o.dirs.NamespacesDir, name)+string(filepath.Separator))}
}

// unsettledFilter leaves out of one listing of a store the files that the
// caller may not read. It looks up the record of each labelled file by its
// path alone, and finds the file's owner only for a recorded file or one
// whose label names a namespace made from a v2 workspace. It
// decides once per listing whether the caller is fallback-only, and reads
// the namespace registry at most once per listing.
type unsettledFilter struct {
	store *Store
	// fallback holds the answer of Owners.fallbackOnly, once asked.
	fallback *bool
	// namespaces holds the registry as the listing read it, once read.
	namespaces *registrySnapshot
}

// check returns whether the listing for ctx leaves out dag, and the issue
// it reports when dag does not load.
func (f *unsettledFilter) check(ctx context.Context, dag *ir.DAG) (bool, string, error) {
	scope := f.store.namespace
	if scope == nil || dag == nil || scope.owners.inPlace == nil {
		return false, "", nil
	}
	value, state := workspace.WorkspaceLabelFromLabels(dag.Labels)
	if state == workspace.WorkspaceLabelMissing {
		if len(dag.BuildErrors) == 0 {
			return false, "", nil
		}
		// A file that does not build may have lost its labels in the index,
		// so its record still applies until it builds without one.
		state = workspace.WorkspaceLabelInvalid
	}
	real, err := resolveExisting(dag.Location)
	if err != nil {
		return false, "", err
	}
	_, recorded, err := scope.owners.inPlace.Unsettled(ctx, real)
	if err != nil {
		return false, "", err
	}
	if !recorded {
		if state != workspace.WorkspaceLabelValid {
			return false, "", nil
		}
		if migrated, err := scope.owners.inPlace.MigratedNamespace(ctx, value); err != nil || migrated == "" {
			return false, "", err
		}
	}
	owner, _, err := scope.owners.of(ctx, real, &firstLabel{value: value, state: state}, f.registry())
	if err != nil {
		return false, "", err
	}
	if owner.migratedTo != "" {
		return true, scope.owners.migratedLabelError(dag.FileName(), owner.migratedTo).Error(), nil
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
		return true, unsettledLoadError(dag.FileName(), owner.unsettled.Label).Error(), nil
	default:
		return access == unsettledHidden, "", nil
	}
}

// registry returns the namespace registry that the owner lookups of the
// listing read, or nil when the store's owners have none.
func (f *unsettledFilter) registry() namespace.Registry {
	registry := f.store.namespace.owners.registry
	if registry == nil {
		return nil
	}
	if f.namespaces == nil {
		f.namespaces = &registrySnapshot{Registry: registry}
	}
	return f.namespaces
}

// registrySnapshot answers Get from one read of the registry, made on the
// first call.
type registrySnapshot struct {
	namespace.Registry
	namespaces []namespace.Namespace
	err        error
	read       bool
}

// Get returns the namespace whose name matches name without regard to case,
// as the read found it, or an error wrapping namespace.ErrNotFound when none
// does.
func (s *registrySnapshot) Get(ctx context.Context, name string) (namespace.Namespace, error) {
	if !s.read {
		s.namespaces, s.err = s.List(ctx)
		s.read = true
	}
	if s.err != nil {
		return namespace.Namespace{}, s.err
	}
	for _, p := range s.namespaces {
		if strings.EqualFold(p.Name, name) {
			return p, nil
		}
	}
	return namespace.Namespace{}, fmt.Errorf("%w: %q", namespace.ErrNotFound, name)
}
