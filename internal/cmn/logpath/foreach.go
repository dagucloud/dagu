// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package logpath

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	// ForeachLogDirName is the directory, next to a foreach step's own log
	// files, that holds the log files of its item bodies.
	ForeachLogDirName = "foreach"

	// ForeachItemsFile lists the expanded items of a foreach step. It lives
	// in the step's foreach directory.
	ForeachItemsFile = "items.json"

	// ForeachItemStatusFile records an item's body run. It lives in the
	// item's directory.
	ForeachItemStatusFile = "status.json"

	// ForeachKeysFile marks a foreach directory whose step directories are
	// named by fileutil.SafeKey. A run of this version writes it.
	ForeachKeysFile = ".safekey"

	// ForeachExecutionsFile lists the executions of a versioned foreach step.
	ForeachExecutionsFile  = "executions.json"
	foreachExecutionsDir   = "executions"
	foreachExecutionPrefix = "@"

	// foreachItemPathSeparator joins the segments of an item path. SafeKey
	// never produces it, so a path splits unambiguously.
	foreachItemPathSeparator = "."

	// foreachPathEscape stands for "%" in the body step segments of an item
	// path. Item paths travel in URLs, where "%" starts an escape; neither
	// SafeKey nor SafeName writes "~".
	foreachPathEscape = "~"
)

var foreachSafeNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_~-]+$`)
var foreachExecutionIDPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// ForeachStepDir returns the directory holding the item bodies of a foreach
// step whose log files are in logDir. With siblings empty, it returns the
// directory a step of this version writes to, and the step marks its parent
// with ForeachKeysFile. A reader passes in siblings the names of all steps
// whose log files share logDir. A directory under an unmarked parent was
// named by an earlier version with SafeName, which other steps could share;
// it is returned only when no other step did, and otherwise the result is
// empty.
func ForeachStepDir(logDir, stepName string, siblings []string) string {
	dir := filepath.Join(logDir, ForeachLogDirName)
	if _, err := os.Lstat(filepath.Join(dir, ForeachKeysFile)); len(siblings) == 0 || err == nil {
		return filepath.Join(dir, fileutil.SafeKey(stepName))
	}
	legacy, ok := fileutil.LegacySafeName(stepName, siblings)
	if !ok {
		return ""
	}
	rel, ok := fileutil.LegacyEntry(dir, legacy)
	if !ok {
		return ""
	}
	return filepath.Join(dir, rel)
}

// ForeachItemPath builds the item path of an item nested under parent. An
// empty parent addresses a top-level item.
func ForeachItemPath(parent string, index int) string {
	if parent == "" {
		return strconv.Itoa(index)
	}
	return parent + foreachItemPathSeparator + strconv.Itoa(index)
}

// ForeachNestedParent builds the parent path for the items of a foreach body
// step running inside item itemPath, whose directory is itemDir. siblings are
// the item's body steps. The path names the step's directory as it is
// stored, with "~" for each "%", and is empty when ForeachStepDir finds no
// directory to read.
func ForeachNestedParent(itemDir, itemPath, bodyStepName string, siblings []string) string {
	dir := ForeachStepDir(itemDir, bodyStepName, siblings)
	if dir == "" {
		return ""
	}
	return itemPath + foreachItemPathSeparator + strings.ReplaceAll(filepath.Base(dir), "%", foreachPathEscape)
}

// ForeachItemDir resolves an item path to its directory under stepDir.
func ForeachItemDir(stepDir, itemPath string) (string, error) {
	dir, _, err := ResolveForeachItem(stepDir, itemPath)
	return dir, err
}

// ForeachParentDir resolves a parent path to the directory of a foreach
// expansion. An empty parent selects the top-level step's latest expansion.
func ForeachParentDir(stepDir, parent string) (string, error) {
	location, err := ResolveForeachParent(stepDir, parent)
	return location.Dir, err
}

// ForeachExecutionDir returns the directory of an expansion whose ID was
// assigned by the runner or validated by the path resolver.
func ForeachExecutionDir(stepDir, id string) string {
	return filepath.Join(stepDir, foreachExecutionsDir, id)
}

// ForeachExecutionPath addresses an expansion of the foreach at parent.
func ForeachExecutionPath(parent, id string) string {
	return joinForeachPath(parent, foreachExecutionPrefix+id)
}

// ForeachLocation is the directory of a selected expansion, its canonical
// path, and the parent path that identifies its foreach step.
type ForeachLocation struct {
	Dir     string
	Path    string
	Parent  string
	StepDir string
	Latest  string
}

// ResolveForeachParent resolves a foreach collection. Each level can use an
// explicit execution segment or implicitly select its latest execution.
func ResolveForeachParent(stepDir, parent string) (ForeachLocation, error) {
	return resolveForeachPath(stepDir, parent, true)
}

// ResolveForeachItem resolves an item and returns its canonical path, with
// the owner execution selected at each level of a nested foreach.
func ResolveForeachItem(stepDir, item string) (string, string, error) {
	loc, err := resolveForeachPath(stepDir, item, false)
	return loc.Dir, loc.Path, err
}

func joinForeachPath(path, part string) string {
	if path == "" {
		return part
	}
	return path + foreachItemPathSeparator + part
}

func resolveForeachPath(dir, raw string, collection bool) (ForeachLocation, error) {
	var parts []string
	if raw != "" {
		parts = strings.Split(raw, foreachItemPathSeparator)
	}
	path := ""
	for {
		var id string
		if len(parts) > 0 && strings.HasPrefix(parts[0], foreachExecutionPrefix) {
			id = strings.TrimPrefix(parts[0], foreachExecutionPrefix)
			if !foreachExecutionIDPattern.MatchString(id) {
				return ForeachLocation{}, fmt.Errorf("invalid foreach execution in %q", raw)
			}
			parts = parts[1:]
		}
		parent, stepDir := path, dir
		var latest string
		if id == "" || collection && len(parts) == 0 {
			var err error
			latest, err = latestForeachExecution(dir)
			if err != nil {
				return ForeachLocation{}, err
			}
			if id == "" {
				id = latest
			}
		}
		if id != "" {
			dir = ForeachExecutionDir(dir, id)
			path = ForeachExecutionPath(path, id)
		}
		if len(parts) == 0 && collection {
			return ForeachLocation{Dir: dir, Path: path, Parent: parent, StepDir: stepDir, Latest: latest}, nil
		}
		if len(parts) == 0 {
			return ForeachLocation{}, fmt.Errorf("invalid foreach item path %q: missing item index", raw)
		}
		index, err := strconv.Atoi(parts[0])
		if err != nil || index < 0 || strconv.Itoa(index) != parts[0] {
			return ForeachLocation{}, fmt.Errorf("invalid foreach item path %q: %q is not an item index", raw, parts[0])
		}
		dir = filepath.Join(dir, parts[0])
		path = joinForeachPath(path, parts[0])
		if len(parts) == 1 {
			if collection {
				return ForeachLocation{}, fmt.Errorf("invalid foreach parent %q: ends with an item index", raw)
			}
			return ForeachLocation{Dir: dir, Path: path}, nil
		}
		if !foreachSafeNamePattern.MatchString(parts[1]) {
			return ForeachLocation{}, fmt.Errorf("invalid foreach item path %q: %q is not a body step name", raw, parts[1])
		}
		dir = filepath.Join(dir, ForeachLogDirName, strings.ReplaceAll(parts[1], foreachPathEscape, "%"))
		path = joinForeachPath(path, parts[1])
		parts = parts[2:]
	}
}
