// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package providers

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

// A program of a sandbox can link a secret file in a shared working directory
// to another file of the host. For a DAG with a sandboxed step, the file
// provider neither reads nor accepts a file through that link. It still reads
// a regular file, and the file of a Kubernetes secret volume, whose links lie
// in no shared folder. Without the folders, it follows the link as before.
func TestFileResolver_SandboxFolders(t *testing.T) {
	t.Parallel()

	folders := sandbox.NewFolders(linkFreeTempDir(t))
	workDir := linkFreeTempDir(t)
	shared, err := folders.Share(workDir)
	require.NoError(t, err)
	require.NoError(t, shared.Close())
	hostKey := filepath.Join(linkFreeTempDir(t), "id_ed25519")
	require.NoError(t, os.WriteFile(hostKey, []byte("host secret"), 0o600))
	link := filepath.Join(workDir, "token")
	require.NoError(t, os.Symlink(hostKey, link))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "plain"), []byte("plain secret"), 0o600))

	// The layout of a Kubernetes secret volume.
	volume := linkFreeTempDir(t)
	version := filepath.Join(volume, "..2026_12_24_00_00_00.000000001")
	require.NoError(t, os.Mkdir(version, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(version, "api-key"), []byte("volume secret"), 0o600))
	require.NoError(t, os.Symlink(filepath.Base(version), filepath.Join(volume, "..data")))
	require.NoError(t, os.Symlink("..data/api-key", filepath.Join(volume, "api-key")))

	resolver := NewRegistry(workDir).Get("file")
	sandboxed := WithSandboxFolders(context.Background(), folders)

	linked := secretref.Ref{Name: "TOKEN", Provider: "file", Key: "token"}
	refused := (&sandbox.LinkError{Link: link, Folder: workDir, Shared: true}).Error()
	_, err = resolver.Resolve(sandboxed, linked)
	require.ErrorContains(t, err, refused)
	require.ErrorContains(t, resolver.CheckAccessibility(sandboxed, linked), refused)
	value, err := resolver.Resolve(context.Background(), linked)
	require.NoError(t, err)
	assert.Equal(t, "host secret", value)

	for key, want := range map[string]string{
		"plain":                          "plain secret",
		filepath.Join(volume, "api-key"): "volume secret",
	} {
		ref := secretref.Ref{Name: "KEY", Provider: "file", Key: key}
		value, err = resolver.Resolve(sandboxed, ref)
		require.NoError(t, err)
		assert.Equal(t, want, value)
		require.NoError(t, resolver.CheckAccessibility(sandboxed, ref))
	}
}

// linkFreeTempDir returns a new folder with no symbolic link in its path, as
// /tmp is one on macOS.
func linkFreeTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}
