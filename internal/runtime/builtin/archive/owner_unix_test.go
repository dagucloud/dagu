// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package archive

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/mholt/archives"
)

// Replacing an archive keeps its owner, group and mode when the process may
// set them.
func TestWriteArchiveKeepsOwner(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("only root can give a file to another user")
	}
	destination := filepath.Join(t.TempDir(), "backup.tar")
	if err := os.WriteFile(destination, []byte("earlier archive"), 0o640); err != nil { //nolint:gosec // the mode under test
		t.Fatalf("write destination: %v", err)
	}
	if err := os.Chown(destination, 1234, 2345); err != nil {
		t.Skipf("chown: %v", err)
	}

	e := &executorImpl{destPath: destination}
	if err := e.writeArchive(context.Background(), archives.Tar{}, nil); err != nil {
		t.Fatalf("writeArchive: %v", err)
	}

	info, err := os.Stat(destination)
	if err != nil {
		t.Fatalf("stat destination: %v", err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	if stat.Uid != 1234 || stat.Gid != 2345 || info.Mode().Perm() != 0o640 {
		t.Errorf("owner %d:%d, mode %o, want 1234:2345, 640", stat.Uid, stat.Gid, info.Mode().Perm())
	}
}

// The temporary file does not lengthen a name the file system just accepts.
func TestWriteArchiveLongName(t *testing.T) {
	t.Parallel()

	destination := filepath.Join(t.TempDir(), strings.Repeat("a", 251)+".tar")
	e := &executorImpl{destPath: destination}
	if err := e.writeArchive(context.Background(), archives.Tar{}, nil); err != nil {
		t.Fatalf("writeArchive: %v", err)
	}
	if _, err := os.Stat(destination); err != nil {
		t.Fatalf("stat destination: %v", err)
	}
}
