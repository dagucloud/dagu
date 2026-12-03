// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// maxSideDirSearchDepth bounds the search for a side directory, such as the
// skills directory, above the directory of a DAG file.
const maxSideDirSearchDepth = 8

// sideDirs searches the directory dirName next to the DAG being built. The
// search starts in the directory of the DAG file and goes up. It stops at the
// DAGs directory when the file is inside it. The directory of the DAGs
// directory is the fallback, which serves a DAG that has no file. It returns
// the candidates that it looked at, in order, and the first one that exists.
// found is empty when none exists.
func sideDirs(ctx buildContext, dirName string) (searched []string, found string) {
	dagsDir := filepath.Clean(ctx.opts.DAGsDir)
	if ctx.opts.DAGsDir == "" {
		dagsDir = ""
	}
	file := ctx.opts.SourceFile
	if file == "" {
		file = ctx.file
	}
	if file != "" {
		if abs, err := filepath.Abs(file); err == nil {
			dir := filepath.Dir(abs)
			for range maxSideDirSearchDepth {
				candidate := filepath.Join(dir, dirName)
				searched = append(searched, candidate)
				if isDir(candidate) {
					return searched, candidate
				}
				parent := filepath.Dir(dir)
				if dir == dagsDir || parent == dir {
					break
				}
				dir = parent
			}
		}
	}
	if dagsDir != "" {
		candidate := filepath.Join(dagsDir, dirName)
		if !slices.Contains(searched, candidate) {
			searched = append(searched, candidate)
		}
		if isDir(candidate) {
			return searched, candidate
		}
	}
	return searched, ""
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// sideFileCollector records the warnings of the skills that the build of one
// file reads. It is shared by every document of the file.
type sideFileCollector struct {
	skills   []string
	warnings []string
}

// addSkill records the warnings of a skill once.
func (c *sideFileCollector) addSkill(name string, warnings []string) {
	if c == nil || slices.Contains(c.skills, name) {
		return
	}
	c.skills = append(c.skills, name)
	c.warnings = append(c.warnings, warnings...)
}

// warningList returns the recorded warnings.
func (c *sideFileCollector) warningList() []string {
	if c == nil {
		return nil
	}
	return slices.Clone(c.warnings)
}

// searchedList formats the directories that a search looked at, for an error.
func searchedList(dirs []string) string {
	if len(dirs) == 0 {
		return "no directory (the DAG has no file and no DAGs directory)"
	}
	return strings.Join(dirs, ", ")
}
