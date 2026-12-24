// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

// A program of a sandbox can link a secret file in the working directory to
// another file of the host. For a DAG with a sandboxed step, the file provider
// neither reads nor accepts a file through that link, and still reads a
// regular file. Without the sandboxed DAG, it follows the link as before.
// Sandboxes run on Linux only.
func TestFileResolver_SandboxedDAG(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	hostKey := filepath.Join(t.TempDir(), "id_ed25519")
	require.NoError(t, os.WriteFile(hostKey, []byte("host secret"), 0o600))
	link := filepath.Join(workDir, "token")
	require.NoError(t, os.Symlink(hostKey, link))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "plain"), []byte("plain secret"), 0o600))
	resolver := NewRegistry(workDir).Get("file")
	sandboxed := WithSandboxedDAG(context.Background())

	linked := secretref.Ref{Name: "TOKEN", Provider: "file", Key: "token"}
	_, err := resolver.Resolve(sandboxed, linked)
	require.ErrorContains(t, err, link+" is a symbolic link")
	require.ErrorContains(t, resolver.CheckAccessibility(sandboxed, linked), link+" is a symbolic link")
	value, err := resolver.Resolve(context.Background(), linked)
	require.NoError(t, err)
	assert.Equal(t, "host secret", value)

	plain := secretref.Ref{Name: "PLAIN", Provider: "file", Key: "plain"}
	value, err = resolver.Resolve(sandboxed, plain)
	require.NoError(t, err)
	assert.Equal(t, "plain secret", value)
	require.NoError(t, resolver.CheckAccessibility(sandboxed, plain))
}
