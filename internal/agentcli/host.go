// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// firstHostConfig returns the first file of paths that exists, or "".
// A path with "*" is a pattern of filepath.Glob; any other path is literal.
// A file whose presence cannot be read counts as present.
func firstHostConfig(paths []string) (string, error) {
	for _, path := range paths {
		if strings.Contains(path, "*") {
			matches, err := filepath.Glob(path)
			if err != nil {
				return "", err
			}
			if len(matches) > 0 {
				return matches[0], nil
			}
			continue
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return path, nil
		}
	}
	return "", nil
}
