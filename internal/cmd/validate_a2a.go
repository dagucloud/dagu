// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// publishingArg is an argument that names a publishing folder, or a file
// directly in it.
type publishingArg struct {
	path string
	// namespace is the namespace whose agents the folder publishes.
	namespace string
}

// splitA2AArgs separates the arguments that name a publishing folder, or a
// file directly in it, from the DAG arguments. It returns the publishing
// arguments first.
func splitA2AArgs(ctx *Context, args []string) (a2a []publishingArg, dags []string, err error) {
	folders, err := ctx.publishingFolders()
	if err != nil {
		return nil, nil, err
	}
	for _, arg := range args {
		if name, ok := publishingNamespaceOf(folders, arg); ok {
			a2a = append(a2a, publishingArg{path: arg, namespace: name})
			continue
		}
		dags = append(dags, arg)
	}
	return a2a, dags, nil
}

// publishingFolder is the publishing folder of a namespace.
type publishingFolder struct {
	namespace string
	info      os.FileInfo
}

// publishingFolders returns the publishing folders that exist: the default
// namespace's, paths.a2a_dir, first, then with namespaces on the a2a folder of
// each other namespace's DAG directory. A folder is known by its identity on
// disk, so a path that reaches it through a link names it too.
func (c *Context) publishingFolders() ([]publishingFolder, error) {
	var folders []publishingFolder
	if info, err := os.Stat(c.Config.Paths.A2ADir); err == nil {
		folders = append(folders, publishingFolder{namespace: namespace.DefaultName, info: info})
	}
	if !c.Config.NamespacesEnabled || c.namespaceStores == nil {
		return folders, nil
	}
	namespaces, err := namespaceregistry.New(c.Config.Paths.DataDir).List(c)
	if err != nil {
		return nil, err
	}
	for _, p := range namespaces {
		if strings.EqualFold(p.Name, namespace.DefaultName) {
			continue
		}
		dir, err := c.Config.NamespaceA2ADir(p.Name)
		if err != nil {
			return nil, err
		}
		if info, err := os.Stat(dir); err == nil {
			folders = append(folders, publishingFolder{namespace: p.Name, info: info})
		}
	}
	return folders, nil
}

// publishingNamespaceOf returns the namespace of the publishing folder that arg
// is, or that directly holds arg, and false when there is none.
func publishingNamespaceOf(folders []publishingFolder, arg string) (string, bool) {
	info, err := os.Stat(arg)
	if err != nil || !info.IsDir() {
		// A name that is no existing path stays a DAG name.
		if _, err := os.Lstat(arg); err != nil {
			return "", false
		}
		if info, err = os.Stat(filepath.Dir(arg)); err != nil {
			return "", false
		}
	}
	for _, folder := range folders {
		if os.SameFile(folder.info, info) {
			return folder.namespace, true
		}
	}
	return "", false
}

// publishingFile is a publishing file with what loading it found.
type publishingFile struct {
	file string
	err  error
}

// selectPublishing returns the publishing files that args select, checked
// against the whole publishing set of their folder so that a duplicate
// publication is found, in lexicographic order of their paths. An argument
// that is no publishing file, or a folder with none, is an error.
func selectPublishing(ctx *Context, args []publishingArg) ([]publishingFile, error) {
	byPath := func(a, b publishingFile) int { return cmp.Compare(filepath.ToSlash(a.file), filepath.ToSlash(b.file)) }
	sets := make(map[string][]publishingFile)
	var selected []publishingFile
	for _, arg := range args {
		key := strings.ToLower(arg.namespace)
		all, ok := sets[key]
		if !ok {
			var err error
			if all, err = loadPublishing(ctx, arg); err != nil {
				return nil, err
			}
			slices.SortFunc(all, byPath)
			sets[key] = all
		}
		if info, err := os.Stat(arg.path); err == nil && info.IsDir() {
			if len(all) == 0 {
				return nil, fmt.Errorf("%s has no publishing file", arg.path)
			}
			selected = append(selected, all...)
			continue
		}
		i := slices.IndexFunc(all, func(it publishingFile) bool {
			return sameFilePath(it.file, filepath.Join(filepath.Dir(it.file), filepath.Base(arg.path)))
		})
		if i < 0 {
			return nil, fmt.Errorf("%s is not a publishing file: %w", arg.path, os.ErrNotExist)
		}
		selected = append(selected, all[i])
	}
	slices.SortFunc(selected, byPath)
	return slices.CompactFunc(selected, func(a, b publishingFile) bool { return a.file == b.file }), nil
}

// loadPublishing returns every publishing file of the folder that arg
// names, checked against the DAGs of its namespace as the server checks
// them: a library DAG publishes nothing.
func loadPublishing(ctx *Context, arg publishingArg) ([]publishingFile, error) {
	p := defaultNamespace()
	if !strings.EqualFold(arg.namespace, namespace.DefaultName) {
		var err error
		if p, err = namespaceregistry.New(ctx.Config.Paths.DataDir).Get(ctx, arg.namespace); err != nil {
			return nil, err
		}
	}
	namespaceCtx, err := ctx.inNamespace(p)
	if err != nil {
		return nil, err
	}
	dir, err := ctx.Config.NamespaceA2ADir(arg.namespace)
	if err != nil {
		return nil, err
	}
	dags := namespaceCtx.Persistence.DAGRepository
	load := func(ctx context.Context, name string) (*ir.DAG, error) {
		dag, err := dags.GetDetails(ctx, name, persis.DAGLoadOptions{})
		if err != nil || dag.Location == "" {
			return dag, err
		}
		library, err := namespaceCtx.libraryDAGFile(dag.Location)
		if err != nil {
			return nil, err
		}
		if library {
			return nil, a2apub.LibraryDAGError(dag.Location)
		}
		return dag, nil
	}
	identify := func(ctx context.Context, name string) (string, string, string, error) {
		dag, err := dags.GetMetadata(ctx, name)
		if err != nil {
			return "", "", "", err
		}
		return "", dag.Location, filedagrun.DAGDirName(namespaceCtx.namespacePaths().DAGRunsDir, dag.Name), nil
	}
	result, err := a2apub.New(dir, a2apub.ValidatingResolver(load), identify).Load(ctx)
	if err != nil {
		return nil, err
	}
	all := make([]publishingFile, 0, len(result.Entries)+len(result.Problems))
	for _, entry := range result.Entries {
		all = append(all, publishingFile{file: entry.File})
	}
	for _, problem := range result.Problems {
		all = append(all, publishingFile{file: problem.File, err: problem.Err})
	}
	return all, nil
}

// reportPublishing writes the error of each invalid file to report and
// returns the errors.
func reportPublishing(report *validateReport, files []publishingFile) []error {
	var errs []error
	for _, it := range files {
		if it.err == nil {
			continue
		}
		report.writeError(it.file, it.err)
		errs = append(errs, it.err)
	}
	return errs
}
