// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

// A program of a sandbox can link a file secret in a shared working directory
// to another file of the host, whose content the next run would pass into the
// sandbox. A DAG with a sandboxed step fails on that link; a DAG without one
// reads the file.
func TestLinkedFileSecret(t *testing.T) {
	t.Parallel()

	hostData := linkFreeTempDir(t)
	ctx := config.WithConfig(context.Background(), &config.Config{Paths: config.PathsConfig{DataDir: hostData}})
	folders := sandbox.NewFolders(sandbox.HostDir(hostData))
	hostKey := filepath.Join(linkFreeTempDir(t), "id_ed25519")
	require.NoError(t, os.WriteFile(hostKey, []byte("host secret"), 0o600))
	for name, step := range map[string]ir.Step{
		"sandboxed": {Name: "build", InheritsSandbox: true},
		"host":      {Name: "build"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workDir := linkFreeTempDir(t)
			shared, err := folders.Share(workDir)
			require.NoError(t, err)
			require.NoError(t, shared.Close())
			link := filepath.Join(workDir, "token")
			require.NoError(t, os.Symlink(hostKey, link))
			a := &Agent{dag: &ir.DAG{
				WorkingDir: workDir,
				Secrets:    []secretref.Ref{{Name: "TOKEN", Provider: "file", Key: "token"}},
				Steps:      []ir.Step{step},
			}}

			resolved, _, err := a.resolveSecrets(ctx, resolvedProfileValues{})
			if step.Sandboxed() {
				refused := &sandbox.LinkError{Link: link, Folder: workDir, Shared: true}
				require.ErrorContains(t, err, refused.Error())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{"TOKEN=host secret"}, resolved)
		})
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
