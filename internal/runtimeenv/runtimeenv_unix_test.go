// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package runtimeenv_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// A program of a sandbox can link .env in a shared working directory to a
// dotenv file elsewhere on the host. The variables of a DAG reach its
// sandboxed steps, so such a DAG does not load that file. A DAG without one
// does. A link that lies in no shared folder, as those of a Kubernetes
// volume, leads to the file for either DAG.
func TestResolveDotenvLinks(t *testing.T) {
	t.Parallel()

	hostData := linkFreeTempDir(t)
	ctx := config.WithConfig(context.Background(), &config.Config{Paths: config.PathsConfig{DataDir: hostData}})
	folders := sandbox.NewFolders(sandbox.HostDir(hostData))
	hostDotenv := filepath.Join(linkFreeTempDir(t), ".env")
	require.NoError(t, os.WriteFile(hostDotenv, []byte("HOST_TOKEN=secret\n"), 0o600))

	// The layout of a volume of a Kubernetes ConfigMap or Secret.
	volume := linkFreeTempDir(t)
	version := filepath.Join(volume, "..2026_12_24_00_00_00.000000001")
	require.NoError(t, os.Mkdir(version, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(version, "app.env"), []byte("APP_MODE=volume\n"), 0o600))
	require.NoError(t, os.Symlink(filepath.Base(version), filepath.Join(volume, "..data")))
	require.NoError(t, os.Symlink("..data/app.env", filepath.Join(volume, "app.env")))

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
			link := filepath.Join(workDir, ".env")
			require.NoError(t, os.Symlink(hostDotenv, link))
			dag := &ir.DAG{
				WorkingDir: workDir,
				Dotenv:     []string{".env", filepath.Join(volume, "app.env")},
				Steps:      []ir.Step{step},
			}

			resolved, err := runtimeenv.Resolve(ctx, dag)
			require.NoError(t, err)
			if !step.Sandboxed() {
				assert.Equal(t, []string{"HOST_TOKEN=secret", "APP_MODE=volume"}, resolved.Env)
				assert.Empty(t, resolved.Warnings)
				return
			}
			assert.Equal(t, []string{"APP_MODE=volume"}, resolved.Env)
			require.Len(t, resolved.Warnings, 1)
			refused := &sandbox.LinkError{Link: link, Folder: workDir, Shared: true}
			assert.Contains(t, resolved.Warnings[0], refused.Error())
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
