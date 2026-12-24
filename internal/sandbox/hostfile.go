// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"fmt"
	"os"
	"syscall"
)

// OpenRegularFile opens the file at path to read, as OpenFile does, and fails
// at a file that is not a regular file, such as a folder.
func OpenRegularFile(path string) (*os.File, error) {
	// O_NONBLOCK lets the open of a named pipe return without a writer, so
	// that the check below refuses it rather than waits.
	file, err := OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}
