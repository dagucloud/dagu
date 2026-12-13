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

	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
)

// splitA2AArgs separates the arguments that name the publishing directory
// (paths.a2a_dir) or a file directly in it from the DAG arguments. It
// returns the publishing arguments first.
func splitA2AArgs(ctx *Context, args []string) (a2a, dags []string) {
	dir, err := os.Stat(ctx.Config.Paths.A2ADir)
	if err != nil {
		return nil, args
	}
	for _, arg := range args {
		if inA2ADir(dir, arg) {
			a2a = append(a2a, arg)
			continue
		}
		dags = append(dags, arg)
	}
	return a2a, dags
}

// inA2ADir reports whether arg is the publishing directory or a path
// directly in it.
func inA2ADir(a2aDir os.FileInfo, arg string) bool {
	if info, err := os.Stat(arg); err == nil && info.IsDir() {
		return os.SameFile(a2aDir, info)
	}
	// A name that is no existing path stays a DAG name.
	if _, err := os.Lstat(arg); err != nil {
		return false
	}
	parent, err := os.Stat(filepath.Dir(arg))
	return err == nil && os.SameFile(a2aDir, parent)
}

// publishingFile is a publishing file with what loading it found.
type publishingFile struct {
	file string
	err  error
}

// selectPublishing returns the publishing files that args select, checked
// against the whole publishing set so that a duplicate publication is found,
// in lexicographic order of their paths. An argument that is no publishing
// file, or a directory with none, is an error.
func selectPublishing(ctx *Context, args []string) ([]publishingFile, error) {
	// Publishing files name DAGs of the default project, whatever project
	// the command addresses.
	defaultCtx, err := ctx.inProject(defaultProject())
	if err != nil {
		return nil, err
	}
	dags := defaultCtx.Persistence.DAGRepository
	load := func(ctx context.Context, name string) (*ir.DAG, error) {
		return dags.GetDetails(ctx, name, persis.DAGLoadOptions{})
	}
	identify := func(ctx context.Context, name string) (string, string, string, error) {
		dag, err := dags.GetMetadata(ctx, name)
		if err != nil {
			return "", "", "", err
		}
		return "", dag.Location, filedagrun.DAGDirName(defaultCtx.Config.Paths.DAGRunsDir, dag.Name), nil
	}
	registry := a2apub.New(ctx.Config.Paths.A2ADir, a2apub.ValidatingResolver(load), identify)
	result, err := registry.Load(ctx)
	if err != nil {
		return nil, err
	}
	var all []publishingFile
	for _, entry := range result.Entries {
		all = append(all, publishingFile{file: entry.File})
	}
	for _, problem := range result.Problems {
		all = append(all, publishingFile{file: problem.File, err: problem.Err})
	}
	byPath := func(a, b publishingFile) int { return cmp.Compare(filepath.ToSlash(a.file), filepath.ToSlash(b.file)) }
	slices.SortFunc(all, byPath)

	var selected []publishingFile
	for _, arg := range args {
		if info, err := os.Stat(arg); err == nil && info.IsDir() {
			if len(all) == 0 {
				return nil, fmt.Errorf("%s has no publishing file", arg)
			}
			selected = append(selected, all...)
			continue
		}
		i := slices.IndexFunc(all, func(it publishingFile) bool {
			return sameFilePath(it.file, filepath.Join(filepath.Dir(it.file), filepath.Base(arg)))
		})
		if i < 0 {
			return nil, fmt.Errorf("%s is not a publishing file: %w", arg, os.ErrNotExist)
		}
		selected = append(selected, all[i])
	}
	slices.SortFunc(selected, byPath)
	return slices.CompactFunc(selected, func(a, b publishingFile) bool { return a.file == b.file }), nil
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
