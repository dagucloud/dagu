// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package fileutil

import (
	"io/fs"
	"os"
	"path/filepath"
)

// GlobIn returns the paths under dir that match pattern, a slash-separated
// pattern of path.Match. Unlike filepath.Glob on a joined path, it takes dir
// literally, even when dir holds characters that are special in a pattern.
// A pattern that fs.ValidPath rejects, such as one with a ".." element, is
// an error.
func GlobIn(dir, pattern string) ([]string, error) {
	if !fs.ValidPath(pattern) {
		return nil, &fs.PathError{Op: "glob", Path: pattern, Err: fs.ErrInvalid}
	}
	matches, err := fs.Glob(os.DirFS(dir), pattern)
	if err != nil {
		return nil, err
	}
	for i, match := range matches {
		matches[i] = filepath.Join(dir, filepath.FromSlash(match))
	}
	return matches, nil
}
