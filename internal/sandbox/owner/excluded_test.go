// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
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
