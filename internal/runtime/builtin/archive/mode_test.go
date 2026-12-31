// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package archive

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/mholt/archives"
)

// A share that maps every file to one owner refuses the mode change the
// earlier archive asks for. The new archive replaces it all the same, keeping
// a mode no wider than the earlier archive's.
func TestWriteArchiveModeRefused(t *testing.T) {
	orig := copyMode
	t.Cleanup(func() { copyMode = orig })
	copyMode = func(fs.FileInfo, *os.File) error { return fs.ErrPermission }

	for _, tt := range []struct {
		name     string
		destMode os.FileMode
		wantMode os.FileMode
	}{
		{name: "GroupReadable", destMode: 0o640, wantMode: 0o600},
		{name: "OwnerReadOnly", destMode: 0o400, wantMode: 0o400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.destMode&0o200 == 0 && goruntime.GOOS == "windows" {
				t.Skip("a read-only destination behaves differently on Windows")
			}

			destination := filepath.Join(t.TempDir(), "backup.tar")
			if err := os.WriteFile(destination, []byte("earlier archive"), tt.destMode); err != nil { //nolint:gosec // the mode under test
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
			if info.Size() == int64(len("earlier archive")) {
				t.Error("the earlier archive was not replaced")
			}
			if goruntime.GOOS == "windows" {
				return
			}
			if got := info.Mode().Perm(); got != tt.wantMode {
				t.Errorf("mode = %o, want %o", got, tt.wantMode)
			}
		})
	}
}
