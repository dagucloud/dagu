// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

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
)

// TestIsGone checks which removed folders count as gone: not those whose
// volume may only be unmounted, as macOS and Linux show that.
func TestIsGone(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"folder", "empty", "mount"} {
		require.NoError(t, os.Mkdir(filepath.Join(dir, p), dirMode))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, fileMode))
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

// TestExcludedRecord checks that the record of the folders that hold
// excluded folders survives an entry that a crash cut short, and that a
// folder whose record failed is recorded by the next command.
func TestExcludedRecord(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, excludedFile)
	require.NoError(t, os.WriteFile(file, []byte("/work/a\x00/work/cu"), fileMode))
	o := &owner{cfg: ownerConfig{Dir: dir}, log: log.New(io.Discard, "", 0)}
	require.NoError(t, o.readExcluded())
	require.NoError(t, o.recordExcluded([]string{"/work/b/node_modules"}))
	assert.Equal(t, map[string]bool{"/work/a": true, "/work/b": true}, excludedIn(t, dir))

	// A folder at the path of the record fails its write.
	require.NoError(t, os.Remove(file))
	require.NoError(t, os.Mkdir(file, dirMode))
	require.NoError(t, o.recordExcluded([]string{"/work/c/node_modules"}))
	require.NoError(t, os.Remove(file))
	require.NoError(t, o.recordExcluded([]string{"/work/c/node_modules", "/work/c/.venv"}))
	assert.Equal(t, map[string]bool{"/work/c": true}, excludedIn(t, dir))
}

// excludedIn returns the folders that the record of excluded folders in dir
// holds.
func excludedIn(t *testing.T, dir string) map[string]bool {
	t.Helper()
	o := &owner{cfg: ownerConfig{Dir: dir}}
	require.NoError(t, o.readExcluded())
	return o.excluded
}
