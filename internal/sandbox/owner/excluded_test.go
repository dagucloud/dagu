// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// TestIsGone checks which removed folders count as gone: not those whose
// volume may only be unmounted, as macOS and Linux show that.
func TestIsGone(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"folder", "empty", "mount"} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, p), 0o700))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))
	require.NoError(t, os.Symlink(filepath.Join(dir, "mount", "volume"), filepath.Join(dir, "link")))
	darwin := runtime.GOOS == "darwin"

	for path, want := range map[string]bool{
		"folder":       false,
		"removed":      true,
		"file":         true,
		"file/folder":  true,
		"empty/folder": darwin,
		"link/folder":  darwin,
	} {
		assert.Equal(t, want, isGone(filepath.Join(dir, path)), path)
	}
	if darwin {
		assert.False(t, isGone(filepath.Join(volumesDir, uuid.NewString(), "project")), "a volume that is not mounted")
	}
}

// TestExcludedRecord checks that a folder whose record failed is recorded by
// the next command, and that each write keeps the folders recorded before.
func TestExcludedRecord(t *testing.T) {
	box := storage.Box{Dir: t.TempDir()}
	file := filepath.Join(box.Dir, "excluded")
	o := &owner{box: box, excluded: map[string]bool{}, log: log.New(io.Discard, "", 0)}
	require.NoError(t, o.recordExcluded([]string{"/work/a/node_modules", "/work/b/node_modules", "/work/b/.venv"}))
	assert.Equal(t, map[string]bool{"/work/a": true, "/work/b": true}, excludedIn(t, box))

	// A folder at the path of the record fails its write.
	require.NoError(t, os.Remove(file))
	require.NoError(t, os.Mkdir(file, 0o700))
	require.NoError(t, o.recordExcluded([]string{"/work/c/node_modules"}))
	require.NoError(t, os.Remove(file))
	require.NoError(t, o.recordExcluded([]string{"/work/c/node_modules"}))
	assert.Equal(t, map[string]bool{"/work/a": true, "/work/b": true, "/work/c": true}, excludedIn(t, box))
}

// excludedIn returns the folders that the record of excluded folders in box
// holds.
func excludedIn(t *testing.T, box storage.Box) map[string]bool {
	t.Helper()
	excluded, err := box.Excluded()
	require.NoError(t, err)
	return excluded
}
