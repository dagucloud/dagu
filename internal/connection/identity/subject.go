// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package identity

import (
	"cmp"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// googleSubjectLimit is the most bytes that Google Cloud takes in
// google.subject.
const googleSubjectLimit = 127

var (
	// namespacePattern holds the names of namespaces and workspaces.
	namespacePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	// dagPathPattern holds DAG names and the paths of DAG files.
	dagPathPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
)

// Subject returns the sub of a token of scope for dag in a namespace, which
// is the default one when empty. A scope that leaves out the namespace or the
// DAG ignores it. Subject fails when a segment holds a character that could end
// it, such as ":", or that a trust policy reads as a wildcard, such as "*".
func (s Server) Subject(scope ir.IdentityScope, namespaceName string, dag DAGRef) (string, error) {
	if err := s.validateID(); err != nil {
		return "", err
	}
	subject := "server:" + s.ID
	if scope == ir.IdentityScopeServer {
		return subject, nil
	}
	namespaceName = cmp.Or(namespaceName, namespace.DefaultName)
	if !namespacePattern.MatchString(namespaceName) {
		return "", fmt.Errorf("the namespace name %q gets no identity token: it may hold only letters, digits, \"-\", and \"_\"", namespaceName)
	}
	subject += ":namespace:" + namespaceName
	if scope == ir.IdentityScopeNamespace {
		return subject, nil
	}
	if scope != ir.IdentityScopeDAG {
		return "", fmt.Errorf("the identity scope %q must be \"dag\", \"namespace\", or \"server\"", scope)
	}
	if err := dag.validate(); err != nil {
		return "", err
	}
	return subject + ":" + dag.String(), nil
}

// CheckGoogleSubject fails when subject is longer than Google Cloud accepts.
func CheckGoogleSubject(subject string) error {
	if len(subject) > googleSubjectLimit {
		return fmt.Errorf("the identity subject %s has %d bytes, more than the %d that Google Cloud accepts; "+
			"use a shorter DAG path or a wider scope", subject, len(subject), googleSubjectLimit)
	}
	return nil
}

// DAGSource says where the code of a DAG comes from.
type DAGSource string

const (
	// DAGSourceFile is a file in the namespace's DAG directory.
	DAGSourceFile DAGSource = "dag"
	// DAGSourceLibrary is a file in the library.
	DAGSourceLibrary DAGSource = "library"
	// DAGSourceInline is an inline spec, a draft, or a file outside both
	// directories.
	DAGSourceInline DAGSource = "inline"
	// DAGSourceTest is no DAG but a test of an identity.
	DAGSourceTest DAGSource = "test"
)

// DAGRef names a DAG by where its code comes from. The zero value names none.
type DAGRef struct {
	Source DAGSource
	// Path is the file's path in its directory, as DAGFile.Ref writes it,
	// for DAGSourceFile and DAGSourceLibrary, the DAG's name for
	// DAGSourceInline, and the identity's name for DAGSourceTest.
	Path string
}

// String returns the last two segments of the DAG's subject, or "" for the
// zero DAGRef.
func (r DAGRef) String() string {
	if r == (DAGRef{}) {
		return ""
	}
	return string(r.Source) + ":" + r.Path
}

func (r DAGRef) validate() error {
	switch r.Source {
	case DAGSourceFile, DAGSourceLibrary, DAGSourceInline, DAGSourceTest:
	default:
		return fmt.Errorf("unknown DAG source %q of an identity token", r.Source)
	}
	if !dagPathPattern.MatchString(r.Path) {
		return fmt.Errorf("the DAG %q gets no identity token: its path may hold only letters, digits, \"-\", \"_\", \".\", and \"/\"", r.Path)
	}
	return nil
}

// DAGFile is what decides how a subject names a DAG. Paths are absolute.
type DAGFile struct {
	// Path is the file that holds the DAG's code: for a DAG defined inside
	// another DAG's file, that file. It is empty for an inline spec.
	Path string
	// Name is the DAG's name.
	Name string
	// DAGsDir is the DAG directory of the run's namespace.
	DAGsDir string
	// LibraryDir is the library, or empty when there is none.
	LibraryDir string
}

// Resolved returns f with the symbolic links of its paths followed, so that Ref
// compares the files themselves. The part of a path that does not exist stays
// as it is written.
func (f DAGFile) Resolved() (DAGFile, error) {
	for _, path := range []*string{&f.Path, &f.DAGsDir, &f.LibraryDir} {
		if *path == "" {
			continue
		}
		resolved, err := fileutil.ResolveExistingAncestor(*path)
		if err != nil {
			return DAGFile{}, fmt.Errorf("find the file of the DAG %q: %w", f.Name, err)
		}
		*path = resolved
	}
	return f, nil
}

// Ref names the DAG by the file's slash-separated path in the directory that
// holds it, the inner one when one directory holds the other. A file outside
// both, or whose name does not end in .yaml or .yml, counts as an inline spec,
// so no trust policy on a file's path matches it.
//
// Dagu records a file that it finds by name with its symbolic links resolved,
// and a file given by its path as that path. So each directory counts both as
// written and with its links resolved. Links of the file itself are not
// followed: by now they may lead to another file than the one whose code runs.
//
// Two files never get the same path, since each could otherwise use what a
// trust policy allows the other. So only .yaml is left out: etl/daily is
// etl/daily.yaml, and etl/daily.yml keeps its extension.
func (f DAGFile) Ref() DAGRef {
	ref := DAGRef{Source: DAGSourceInline, Path: f.Name}
	holder := ""
	for _, root := range []struct {
		dir    string
		source DAGSource
	}{
		{f.DAGsDir, DAGSourceFile},
		{resolveLinks(f.DAGsDir), DAGSourceFile},
		{f.LibraryDir, DAGSourceLibrary},
		{resolveLinks(f.LibraryDir), DAGSourceLibrary},
	} {
		if root.dir == "" || !fileutil.IsYAMLFile(f.Path) {
			continue
		}
		dir := filepath.Clean(root.dir)
		rel, err := filepath.Rel(dir, f.Path)
		if err != nil || rel == "." || !filepath.IsLocal(rel) || len(dir) < len(holder) {
			continue
		}
		holder = dir
		ref = DAGRef{Source: root.source, Path: dagFilePath(filepath.ToSlash(rel))}
	}
	return ref
}

// resolveLinks returns dir with its symbolic links resolved, or "" when it has
// no directory to name.
func resolveLinks(dir string) string {
	if dir == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return ""
	}
	return resolved
}

// dagFilePath returns rel, the path of a DAG file, without .yaml. It keeps
// .yaml where the rest would read as another file: daily.yml.yaml is not
// daily.yml.
func dagFilePath(rel string) string {
	if trimmed, ok := strings.CutSuffix(rel, ".yaml"); ok && !fileutil.IsYAMLFile(trimmed) {
		return trimmed
	}
	return rel
}
