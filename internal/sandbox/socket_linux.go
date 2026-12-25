// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"os"
	"strconv"
)

// inDir calls f with a path of the file name in dir through a descriptor of
// dir, which is short.
func inDir(dir, name string, f func(path string) error) error {
	d, err := os.Open(dir) //nolint:gosec // a folder of sandboxes
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return f("/proc/self/fd/" + strconv.Itoa(int(d.Fd())) + "/" + name)
}
