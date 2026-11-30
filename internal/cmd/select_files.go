// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// foundFile is a file that a command argument selects.
type foundFile struct {
	// path names the file as the argument, or the walk of a directory
	// argument, gives it.
	path string
	// abs is path made absolute.
	abs string
	// resolved is abs with symbolic links resolved, which identifies the
	// file across arguments.
	resolved string
}

// fileAt returns the file that the argument path names. A path that does
// not resolve, such as a DAG name, is its own identity.
func fileAt(path string) (foundFile, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return foundFile{}, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		resolved = abs
	}
	return foundFile{path: path, abs: abs, resolved: resolved}, nil
}

// selectedFiles records files by their resolved paths, so that a file is
// recorded once, whether a symbolic link or a case-only alias names it.
type selectedFiles map[string][]string

// add records the file at resolved, a resolved path, and reports whether
// it was not recorded before.
func (s selectedFiles) add(resolved string) bool {
	if s.has(resolved) {
		return false
	}
	// A case-only alias of a recorded file shares its lower case form.
	key := strings.ToLower(resolved)
	s[key] = append(s[key], resolved)
	return true
}

// has reports whether the file at resolved, a resolved path, is recorded.
func (s selectedFiles) has(resolved string) bool {
	return slices.ContainsFunc(s[strings.ToLower(resolved)], func(f string) bool {
		return sameFilePath(f, resolved)
	})
}

// sameFilePath handles case-only aliases while keeping distinct files on
// case-sensitive filesystems separate.
func sameFilePath(a, b string) bool {
	if a == b {
		return true
	}
	if !strings.EqualFold(a, b) {
		return false
	}
	first, err := os.Lstat(a)
	if err != nil {
		return false
	}
	second, err := os.Lstat(b)
	return err == nil && os.SameFile(first, second)
}

// walkFiles calls add, in lexical order, for each regular file below dir
// whose slash path relative to dir selects accepts. dir may be a symbolic
// link to a directory. Below dir, directories whose names start with . are
// skipped, and symbolic links are not followed, so each file's resolved
// path is its path below the resolved dir.
func walkFiles(dir string, selects func(name string) bool, add func(foundFile) error) error {
	root, err := fileAt(dir)
	if err != nil {
		return err
	}
	return fs.WalkDir(os.DirFS(dir), ".", func(name string, entry fs.DirEntry, err error) error {
		rel := filepath.FromSlash(name)
		path := filepath.Join(dir, rel)
		switch {
		case err != nil:
			// The error names the path under dir, not the name below it.
			if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
				return &fs.PathError{Op: pathErr.Op, Path: path, Err: pathErr.Err}
			}
			return err
		case entry.IsDir() && name != "." && strings.HasPrefix(entry.Name(), "."):
			return fs.SkipDir
		case entry.Type().IsRegular() && selects(name):
			return add(foundFile{path: path, abs: filepath.Join(root.abs, rel), resolved: filepath.Join(root.resolved, rel)})
		default:
			return nil
		}
	})
}

// reservedDirs are the directories at the top of a DAGs directory that
// hold files other than DAGs, which DAG discovery skips: the skills
// directory (Spec 096) and the workspace base configs.
var reservedDirs = []string{spec.SkillsDirName, workspace.BaseConfigDirName}

// isDAGFile reports whether path names a file that can hold a DAG: a YAML
// file that is not a test file.
func isDAGFile(path string) bool {
	return fileutil.IsYAMLFile(path) && !spec.IsTestFile(path)
}

// isDAGFileBelow reports whether name, a slash path below a directory
// argument, names a file that can hold a DAG. A directory argument is read
// as a DAGs directory, so its reserved directories hold none.
func isDAGFileBelow(name string) bool {
	if top, _, nested := strings.Cut(name, "/"); nested && slices.Contains(reservedDirs, top) {
		return false
	}
	return isDAGFile(name)
}
