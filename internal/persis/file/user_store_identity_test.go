// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
)

// TestUserStoreIdentity shows the identity that the first Ensure gives a
// users folder, kept by later reads and leaving the users unchanged, and a
// recreated folder without one.
func TestUserStoreIdentity(t *testing.T) {
	t.Parallel()
	usersDir := filepath.Join(t.TempDir(), "users")
	stores := persisfile.NewServerStores(&config.Config{Paths: config.PathsConfig{
		DataDir:  t.TempDir(),
		UsersDir: usersDir,
	}})
	identity := stores.UserStoreIdentity()

	id, err := identity.Read()
	require.NoError(t, err)
	assert.Empty(t, id)

	id, err = identity.Ensure()
	require.NoError(t, err)
	assert.Len(t, id, 16)
	again, err := identity.Ensure()
	require.NoError(t, err)
	assert.Equal(t, id, again)
	read, err := identity.Read()
	require.NoError(t, err)
	assert.Equal(t, id, read)
	users, err := stores.Users(t.Context())
	require.NoError(t, err)
	assert.Empty(t, users)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(usersDir, "store-id"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	require.NoError(t, os.RemoveAll(usersDir))
	id, err = identity.Read()
	require.NoError(t, err)
	assert.Empty(t, id)
}
