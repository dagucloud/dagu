// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"
)

func TestNewProfileID(t *testing.T) {
	root := resolvedTempDir(t)
	paths := ProfilePaths{
		DataDir:    filepath.Join(root, "data"),
		DAGsDir:    filepath.Join(root, "dags"),
		UsersDir:   filepath.Join(root, "data", "users"),
		ConfigFile: filepath.Join(root, "config.yaml"),
	}

	id, err := NewProfileID(paths)

	require.NoError(t, err)
	sum := sha256.Sum256([]byte("dagu-profile-v1\x00" + paths.DataDir + "\x00" + paths.DAGsDir + "\x00" +
		paths.UsersDir + "\x00" + paths.ConfigFile + "\x00"))
	assert.Equal(t, ProfileID(hex.EncodeToString(sum[:])), id)
	assert.Equal(t, string(id)[:16], id.Key())

	// Servers that share a data folder and differ in another path are
	// different profiles.
	other := paths
	other.DAGsDir = filepath.Join(root, "other-dags")
	otherID, err := NewProfileID(other)
	require.NoError(t, err)
	assert.NotEqual(t, id, otherID)
}

// A path through a symbolic link, also to a file that does not exist yet,
// gives the ID of the path it reaches.
func TestNewProfileIDResolvesLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symbolic link needs a privilege on Windows")
	}
	root := resolvedTempDir(t)
	data := filepath.Join(root, "data")
	require.NoError(t, os.Mkdir(data, 0o700))
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(data, link))
	paths := ProfilePaths{
		DataDir:    data,
		DAGsDir:    filepath.Join(root, "dags"),
		UsersDir:   filepath.Join(data, "users"),
		ConfigFile: filepath.Join(root, "config.yaml"),
	}
	linked := paths
	linked.DataDir = link
	linked.UsersDir = filepath.Join(link, "users")

	requireSameProfile(t, paths, linked)

	// A config file that is a link to a file not created yet keeps its ID
	// once the file exists.
	configLink := filepath.Join(root, "config-link.yaml")
	require.NoError(t, os.Symlink("config.yaml", configLink))
	linked.ConfigFile = configLink
	requireSameProfile(t, paths, linked)
	require.NoError(t, os.WriteFile(paths.ConfigFile, nil, 0o600))
	requireSameProfile(t, paths, linked)
}

// On a case-insensitive file system, a path spelled in another letter case
// gives the ID of the path as its folder lists it.
func TestNewProfileIDFoldsCase(t *testing.T) {
	root := resolvedTempDir(t)
	data := filepath.Join(root, "Data")
	require.NoError(t, os.Mkdir(data, 0o700))
	if _, err := os.Stat(strings.ToUpper(data)); err != nil {
		t.Skip("the file system is case-sensitive")
	}
	paths := ProfilePaths{
		DataDir:    data,
		DAGsDir:    filepath.Join(root, "dags"),
		UsersDir:   filepath.Join(data, "users"),
		ConfigFile: filepath.Join(root, "config.yaml"),
	}
	upper := paths
	upper.DataDir = filepath.Join(root, "DATA")
	upper.UsersDir = filepath.Join(root, "data", "users")

	requireSameProfile(t, paths, upper)
}

// On a file system that also ignores Unicode normalization, such as APFS,
// composed and decomposed spellings of a folder give one ID.
func TestNewProfileIDFoldsNormalization(t *testing.T) {
	root := resolvedTempDir(t)
	composed := filepath.Join(root, norm.NFC.String("Café"))
	require.NoError(t, os.Mkdir(composed, 0o700))
	decomposed := filepath.Join(root, norm.NFD.String("Café"))
	if _, err := os.Stat(decomposed); err != nil {
		t.Skip("the file system tells Unicode normalizations apart")
	}
	paths := ProfilePaths{
		DataDir:    composed,
		DAGsDir:    filepath.Join(root, "dags"),
		UsersDir:   filepath.Join(composed, "users"),
		ConfigFile: filepath.Join(root, "config.yaml"),
	}
	other := paths
	other.DataDir = decomposed
	other.UsersDir = filepath.Join(decomposed, "users")

	requireSameProfile(t, paths, other)
}

func requireSameProfile(t *testing.T, a, b ProfilePaths) {
	t.Helper()
	idA, err := NewProfileID(a)
	require.NoError(t, err)
	idB, err := NewProfileID(b)
	require.NoError(t, err)
	assert.Equal(t, idA, idB)
}

// resolvedTempDir returns a new folder whose path holds no symbolic link,
// such as /var on macOS, and is spelled as the file system lists it.
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}
