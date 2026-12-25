// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package license

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

func TestGetOrCreateServerID(t *testing.T) {
	t.Parallel()

	t.Run("creates new UUID when directory does not exist", func(t *testing.T) {
		t.Parallel()

		dir := filepath.Join(t.TempDir(), "new-license-dir")
		id, err := GetOrCreateServerID(dir)
		require.NoError(t, err)
		assert.NotEmpty(t, id)
		_, parseErr := uuid.Parse(id)
		assert.NoError(t, parseErr, "returned ID should be a valid UUID")
	})

	t.Run("returns same ID on subsequent calls", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		first, err := GetOrCreateServerID(dir)
		require.NoError(t, err)

		second, err := GetOrCreateServerID(dir)
		require.NoError(t, err)

		assert.Equal(t, first, second)
	})

	t.Run("reads pre-existing server ID file", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		known := "01900000-0000-7000-8000-000000000042"
		idPath := filepath.Join(dir, "server_id")
		require.NoError(t, os.WriteFile(idPath, []byte(known), 0600))

		id, err := GetOrCreateServerID(dir)
		require.NoError(t, err)
		assert.Equal(t, known, id)
	})

	t.Run("trims whitespace and returns valid UUID from file", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		known := "01900000-0000-7000-8000-000000000042"
		raw := " " + known + " \n"
		idPath := filepath.Join(dir, "server_id")
		require.NoError(t, os.WriteFile(idPath, []byte(raw), 0600))

		id, err := GetOrCreateServerID(dir)
		require.NoError(t, err)
		assert.Equal(t, known, id)
	})

	// Dagu Cloud knows the server by the ID as it is written. Another spelling
	// is another server, which needs an activation of its own.
	t.Run("returns the ID as it is written", func(t *testing.T) {
		t.Parallel()

		for _, known := range []string{"01900000-ABCD-7000-8000-000000000042", "01900000abcd70008000000000000042"} {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "server_id"), []byte(known), 0600))

			id, err := GetOrCreateServerID(dir)
			require.NoError(t, err)
			assert.Equal(t, known, id)
		}
	})

	t.Run("regenerates when server_id file contains non-UUID data", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		idPath := filepath.Join(dir, "server_id")
		require.NoError(t, os.WriteFile(idPath, []byte("corrupted-not-a-uuid"), 0600))

		id, err := GetOrCreateServerID(dir)
		require.NoError(t, err)
		assert.NotEqual(t, "corrupted-not-a-uuid", id)
		_, parseErr := uuid.Parse(id)
		assert.NoError(t, parseErr, "regenerated ID should be a valid UUID")
	})

	t.Run("generates new UUID when server_id file is empty", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		idPath := filepath.Join(dir, "server_id")
		require.NoError(t, os.WriteFile(idPath, []byte(""), 0600))

		id, err := GetOrCreateServerID(dir)
		require.NoError(t, err)
		assert.NotEmpty(t, id)
		_, parseErr := uuid.Parse(id)
		assert.NoError(t, parseErr, "generated ID should be a valid UUID")
	})

	t.Run("creates nested directories", func(t *testing.T) {
		t.Parallel()

		dir := filepath.Join(t.TempDir(), "a", "b", "c", "d")
		id, err := GetOrCreateServerID(dir)
		require.NoError(t, err)
		assert.NotEmpty(t, id)

		info, statErr := os.Stat(dir)
		require.NoError(t, statErr)
		assert.True(t, info.IsDir())
	})

	t.Run("returns error for invalid path", func(t *testing.T) {
		t.Parallel()

		dir := "/dev/null/impossible"
		if runtime.GOOS == "windows" {
			dir = `C:\Windows\System32\drivers\etc\hosts\impossible`
		}
		_, err := GetOrCreateServerID(dir)
		assert.Error(t, err)
	})

	t.Run("returned string is a valid UUID", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		id, err := GetOrCreateServerID(dir)
		require.NoError(t, err)

		parsed, parseErr := uuid.Parse(id)
		require.NoError(t, parseErr, "ID must be parseable as a UUID")
		assert.Equal(t, id, parsed.String(), "round-trip through uuid.Parse should be stable")
	})

	t.Run("created server_id file has 0600 permissions", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		_, err := GetOrCreateServerID(dir)
		require.NoError(t, err)

		idPath := filepath.Join(dir, "server_id")
		info, statErr := os.Stat(idPath)
		require.NoError(t, statErr)
		if runtime.GOOS == "windows" {
			assert.NotZero(t, info.Mode().Perm())
			return
		}
		assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	})
}

// A new server ID survives a power loss, and so does the directory made for
// it. Not parallel: it replaces how the process syncs directories.
func TestGetOrCreateServerIDDurable(t *testing.T) {
	dataDir := t.TempDir()
	var synced []string
	fileutil.OnSyncDirForTest(t, func(path string) error {
		synced = append(synced, path)
		return nil
	})

	licenseDir := filepath.Join(dataDir, "license")
	_, err := GetOrCreateServerID(licenseDir)
	require.NoError(t, err)
	assert.Contains(t, synced, dataDir)
	assert.Contains(t, synced, licenseDir)
}

// Processes that share a new data directory and create its server ID at once
// agree on one ID.
func TestGetOrCreateServerIDConcurrent(t *testing.T) {
	t.Parallel()
	for range 50 {
		dir := t.TempDir()
		ids, errs := make([]string, 8), make([]error, 8)
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() { ids[i], errs[i] = GetOrCreateServerID(dir) })
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))

		stored, err := GetOrCreateServerID(dir)
		require.NoError(t, err)
		for _, id := range ids {
			require.Equal(t, stored, id)
		}
	}
}
