// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux && !darwin

package sandbox

import "path/filepath"

func inDir(dir, name string, f func(path string) error) error {
	return f(filepath.Join(dir, name))
}
