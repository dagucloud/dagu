// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v3/internal/namespace"
)

// Owners tells which namespace or library a DAG file belongs to. Each call
// reads the registry and the records it needs, so a namespace created or a
// file moved since counts at once. It is safe for concurrent use.
type Owners struct {
	dirs     OwnerDirs
	registry namespace.Registry
	// inPlace is nil while no file runs in place.
	inPlace namespace.InPlaceRecords

	// rootsMu guards roots, the DAG roots with their links resolved. A
	// root not yet resolved in full is resolved again on each call.
	rootsMu sync.Mutex
	roots   []ownerRoot
}

// OwnerDirs places the DAG roots: paths.dags_dir, paths.namespaces_dir, and
// paths.alt_dags_dir.
type OwnerDirs struct {
	// DAGsDir is the default namespace's DAG directory.
	DAGsDir string
	// NamespacesDir holds the DAG directory of every other namespace.
	NamespacesDir string
	// Library is the library, or "" when there is none.
	Library string
}

// Owner is what a DAG file belongs to: one namespace, the library, or
// neither.
type Owner struct {
	// Namespace is the name of the namespace as the registry stores it. It is
	// empty for a library DAG and for a file that belongs to neither.
	Namespace string
	// Library reports a library DAG.
	Library bool
	// UnsettledLabel is the workspace label for which migration recorded
	// the default namespace's file as one that does not load, or "" when it
	// did not or the file's first document no longer has a workspace label.
	UnsettledLabel string
	// hiddenLabel is the workspace label for which migration recorded the
	// default namespace's file as one that loads, hidden only from a caller
	// whose role in the default namespace is a Fallback grant alone.
	hiddenLabel string
	// migratedTo is the namespace, made from a v2 workspace, that the
	// workspace label of the default namespace's file names. Such a file
	// does not load.
	migratedTo string
}

// NewOwners returns the Owners of the DAG roots in dirs. The registry names
// the namespaces in dirs.NamespacesDir; inPlace, which may be nil, records the
// files that run in place.
func NewOwners(dirs OwnerDirs, registry namespace.Registry, inPlace namespace.InPlaceRecords) *Owners {
	return &Owners{dirs: dirs, registry: registry, inPlace: inPlace}
}

// Is reports whether the file belongs to the namespace called name, given in
// any case.
func (o Owner) Is(name string) bool {
	return o.Namespace != "" && strings.EqualFold(o.Namespace, name)
}

// ownerRoot is a DAG root whose files belong to one owner, except for the
// files of a root nested in it.
type ownerRoot struct {
	dir  string
	kind ownerKind
	// final reports that every link of dir resolved, so dir stays valid.
	final bool
}

type ownerKind int

const (
	// ownedByNone is the kind of a file that no record or DAG root places.
	ownedByNone ownerKind = iota
	ownedByDefault
	ownedByNamespaces
	ownedByLibrary
)

// Of returns what the DAG file at path belongs to, once symbolic links
// resolve. A record of a file that runs in place wins. Otherwise the
// innermost DAG root that holds the file decides, and a directory in
// paths.namespaces_dir is a namespace's only while the registry holds that
// namespace.
func (o *Owners) Of(ctx context.Context, path string) (Owner, error) {
	owner, _, err := o.of(ctx, path, nil, o.registry)
	return owner, err
}

// of is Of. It also reports whether a record or a DAG root placed the file,
// as opposed to a file outside every root. label is the workspace label the
// caller read in the file's first document, which then is not read again,
// or nil. registry names the namespaces in paths.namespaces_dir.
func (o *Owners) of(ctx context.Context, path string, label *firstLabel, registry namespace.Registry) (Owner, bool, error) {
	real, err := resolveExisting(path)
	if err != nil {
		return Owner{}, false, err
	}
	owner, kind, err := o.place(ctx, real, registry)
	if err != nil || kind != ownedByDefault {
		return owner, kind != ownedByNone, err
	}
	owner, err = o.defaultOwner(ctx, real, label)
	return owner, true, err
}

// place is of without the workspace label of a file in the default
// namespace's DAG directory, which it does not read: such a file belongs to
// the default namespace. real is the path with its links resolved. The kind
// is that of the DAG root that holds the file, or of a namespace's for a file
// that runs in place.
func (o *Owners) place(ctx context.Context, real string, registry namespace.Registry) (Owner, ownerKind, error) {
	if o.inPlace != nil {
		name, err := o.inPlace.InPlaceOwner(ctx, real)
		if err != nil {
			return Owner{}, ownedByNone, err
		}
		if name != "" {
			return Owner{Namespace: name}, ownedByNamespaces, nil
		}
	}

	roots, err := o.resolvedRoots()
	if err != nil {
		return Owner{}, ownedByNone, err
	}
	var (
		inner ownerRoot
		rel   string
	)
	for _, root := range roots {
		r, err := filepath.Rel(root.dir, real)
		if err != nil || !pathWithinRoot(real, root.dir) || len(root.dir) < len(inner.dir) {
			continue
		}
		inner, rel = root, r
	}

	switch {
	case inner.dir == "":
		return Owner{}, ownedByNone, nil
	case inner.kind == ownedByLibrary:
		return Owner{Library: true}, inner.kind, nil
	case inner.kind == ownedByDefault:
		return Owner{Namespace: namespace.DefaultName}, inner.kind, nil
	default:
		owner, err := o.namespaceIn(ctx, registry, inner.dir, rel)
		return owner, inner.kind, err
	}
}

// OfIn is Of for a lookup by the namespace called caller. A file that lies
// in no DAG root and has no record is the caller's when it lies in the
// caller's DAG directory once that directory's links resolve, as when the
// directory is a symbolic link to a checkout.
func (o *Owners) OfIn(ctx context.Context, caller, path string) (Owner, error) {
	owner, placed, err := o.of(ctx, path, nil, o.registry)
	if err != nil || placed {
		return owner, err
	}
	dir := o.dirs.DAGsDir
	if !strings.EqualFold(caller, namespace.DefaultName) {
		if o.dirs.NamespacesDir == "" {
			return Owner{}, nil
		}
		dir = filepath.Join(o.dirs.NamespacesDir, caller)
	}
	if dir == "" {
		return Owner{}, nil
	}
	realDir, err := resolveExisting(dir)
	if err != nil {
		return Owner{}, err
	}
	real, err := resolveExisting(path)
	if err != nil {
		return Owner{}, err
	}
	if pathWithinRoot(real, realDir) {
		return Owner{Namespace: caller}, nil
	}
	return Owner{}, nil
}

// resolvedRoots returns the configured DAG roots with their links resolved.
// A root whose links all resolve is kept, since the paths in effect do not
// change while a process runs. One that does not yet exist in full, such as
// a link to a directory not yet made, is resolved again on the next call.
func (o *Owners) resolvedRoots() ([]ownerRoot, error) {
	o.rootsMu.Lock()
	defer o.rootsMu.Unlock()
	if o.roots == nil {
		for _, root := range []ownerRoot{
			{dir: o.dirs.DAGsDir, kind: ownedByDefault},
			{dir: o.dirs.NamespacesDir, kind: ownedByNamespaces},
			{dir: o.dirs.Library, kind: ownedByLibrary},
		} {
			if root.dir != "" {
				o.roots = append(o.roots, root)
			}
		}
	}
	resolved := make([]ownerRoot, len(o.roots))
	for i, root := range o.roots {
		if !root.final {
			dir, err := resolveExisting(o.configuredDir(root.kind))
			if err != nil {
				return nil, err
			}
			_, statErr := os.Stat(dir)
			o.roots[i] = ownerRoot{dir: dir, kind: root.kind, final: statErr == nil}
		}
		resolved[i] = o.roots[i]
	}
	return resolved, nil
}

// configuredDir returns the configured directory of the root of kind.
func (o *Owners) configuredDir(kind ownerKind) string {
	switch kind {
	case ownedByLibrary:
		return o.dirs.Library
	case ownedByNamespaces:
		return o.dirs.NamespacesDir
	case ownedByDefault:
		return o.dirs.DAGsDir
	case ownedByNone:
	}
	return ""
}

// namespaceIn returns the namespace in registry whose DAG directory, in
// namespacesDir, holds the file at rel below namespacesDir.
func (o *Owners) namespaceIn(ctx context.Context, registry namespace.Registry, namespacesDir, rel string) (Owner, error) {
	dirName, rest, found := strings.Cut(rel, string(filepath.Separator))
	// The default namespace's DAG directory is paths.dags_dir, so no namespace
	// owns a directory of its name in paths.namespaces_dir.
	if !found || rest == "" || registry == nil || strings.EqualFold(dirName, namespace.DefaultName) {
		return Owner{}, nil
	}
	p, err := registry.Get(ctx, dirName)
	switch {
	case errors.Is(err, namespace.ErrNotFound):
		return Owner{}, nil
	case err != nil:
		return Owner{}, err
	}
	// A name that matches only without regard to case is the namespace's
	// directory only where the file system ignores case.
	if p.Name != dirName && !sameFile(filepath.Join(namespacesDir, dirName), filepath.Join(namespacesDir, p.Name)) {
		return Owner{}, nil
	}
	return Owner{Namespace: p.Name}, nil
}

// resolveExisting returns path, absolute, with the symbolic links of its
// longest existing prefix resolved, so a file not yet written still compares
// against directories that exist.
func resolveExisting(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	missing := ""
	for current := abs; ; {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			return filepath.Join(resolved, missing), nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return abs, nil
		}
		missing = filepath.Join(filepath.Base(current), missing)
		current = parent
	}
}

// sameEntry reports whether the paths a and b are one entry of a directory,
// which may not exist.
func sameEntry(a, b string) bool {
	return filepath.Base(a) == filepath.Base(b) && sameFile(filepath.Dir(a), filepath.Dir(b))
}

func sameFile(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

// sameFileNoFollow reports whether the paths a and b name one file, a
// symbolic link at either being a file of its own, not the one it leads to.
func sameFileNoFollow(a, b string) bool {
	ai, err := os.Lstat(a)
	if err != nil {
		return false
	}
	bi, err := os.Lstat(b)
	return err == nil && os.SameFile(ai, bi)
}
