// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/mholt/archives"
)

// A share that maps every file to one owner refuses the mode change the
// earlier archive asks for. The new archive replaces it all the same, and
// keeps the restricted mode its temporary file was opened with.
func TestWriteArchiveModeRefused(t *testing.T) {
	orig := copyMode
	t.Cleanup(func() { copyMode = orig })
	copyMode = func(fs.FileInfo, *os.File) error { return fs.ErrPermission }

	destination := filepath.Join(t.TempDir(), "backup.tar")
	if err := os.WriteFile(destination, []byte("earlier archive"), 0o640); err != nil { //nolint:gosec // the mode under test
		t.Fatalf("write destination: %v", err)
	}

	e := &executorImpl{destPath: destination}
	if err := e.writeArchive(context.Background(), archives.Tar{}, nil); err != nil {
		t.Fatalf("writeArchive: %v", err)
	}

	info, err := os.Stat(destination)
	if err != nil {
		t.Fatalf("stat destination: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode = %o, want 600", got)
	}
	if info.Size() == int64(len("earlier archive")) {
		t.Error("the earlier archive was not replaced")
	}
}
