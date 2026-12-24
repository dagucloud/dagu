// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// hostDirName is the folder of the sandboxes of a host in its data
// directory.
const hostDirName = "sandboxes"

// HostDir returns the folder of the sandboxes, their images, and the list
// of Folders of the host whose data directory is dataDir. Every data
// directory of a host shares it.
func HostDir(dataDir string) string {
	return filepath.Join(dataDir, hostDirName)
}

// Folders is the list of the folders of a host that Dagu shared with a
// sandbox, in any run (Spec 117, "Files"). A program of a sandbox can put a
// symbolic link in a shared folder that leads to any other folder of the
// host. So a path that Dagu opens on the host for a sandboxed step can pass
// through the symbolic links of the host, but not through one that lies in
// a folder of the list. The processes of a host share the list.
type Folders struct {
	// dir is the folder of the sandboxes of the host, which holds the list.
	dir string
}

// NewFolders returns the list of the host whose folder of sandboxes is
// hostDir.
func NewFolders(hostDir string) Folders {
	return Folders{dir: hostDir}
}

// OpenRegularFile opens the file at path to read, as OpenFile does, and fails
// at a file that is not a regular file, such as a folder.
func (f Folders) OpenRegularFile(path string) (*os.File, error) {
	// O_NONBLOCK lets the open of a named pipe return without a writer, so
	// that the check below refuses it rather than waits.
	file, err := f.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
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
