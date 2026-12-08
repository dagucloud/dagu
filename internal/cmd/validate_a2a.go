// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/a2apub"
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

// validatePublishing validates the publishing files that args select,
// against the whole publishing set so that a duplicate publication is
// found. It writes the error of each invalid file to report and returns the
// number of files it checked and the errors.
func validatePublishing(ctx *Context, report *validateReport, args []string) (int, []error, error) {
	registry := a2apub.New(ctx.Config.Paths.A2ADir, a2apub.RepositoryResolver(ctx.Persistence.DAGRepository))
	result, err := registry.Load(ctx)
	if err != nil {
		return 0, nil, err
	}
	type item struct {
		file string
		err  error
	}
	var all []item
	for _, entry := range result.Entries {
		all = append(all, item{file: entry.File})
	}
	for _, problem := range result.Problems {
		all = append(all, item{file: problem.File, err: problem.Err})
	}
	slices.SortFunc(all, func(a, b item) int { return cmp.Compare(filepath.ToSlash(a.file), filepath.ToSlash(b.file)) })

	var selected []item
	for _, arg := range args {
		if info, err := os.Stat(arg); err == nil && info.IsDir() {
			if len(all) == 0 {
				return 0, nil, fmt.Errorf("%s has no publishing file", arg)
			}
			selected = append(selected, all...)
			continue
		}
		i := slices.IndexFunc(all, func(it item) bool {
			return sameFilePath(it.file, filepath.Join(filepath.Dir(it.file), filepath.Base(arg)))
		})
		if i < 0 {
			return 0, nil, fmt.Errorf("%s is not a publishing file: %w", arg, os.ErrNotExist)
		}
		selected = append(selected, all[i])
	}
	slices.SortFunc(selected, func(a, b item) int { return cmp.Compare(filepath.ToSlash(a.file), filepath.ToSlash(b.file)) })
	selected = slices.CompactFunc(selected, func(a, b item) bool { return a.file == b.file })

	var errs []error
	for _, it := range selected {
		if it.err == nil {
			continue
		}
		report.writeError(it.file, it.err)
		errs = append(errs, it.err)
	}
	return len(selected), errs, nil
}
