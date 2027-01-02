// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A DAG directory that is a link, as to a checkout, still has its labelled
// files that discovery leaves out recorded.
func TestRunRecordsUnlistedFilesBehindLinkedDAGsDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := &workspaceInstall{root: t.TempDir()}
	in.cfg = v2Install(in.root)
	checkout := t.TempDir()
	require.NoError(t, os.Symlink(checkout, in.cfg.Paths.DAGsDir))
	nested := filepath.Join(checkout, "sub", "nested.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(nested), 0o750))
	require.NoError(t, os.WriteFile(nested, []byte("labels:\n  - workspace: gone\nsteps:\n  - run: echo\n"), 0o600))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=gone", HideOnly: true},
		unsettledRecord(t, in.cfg, filepath.Join("sub", "nested")))
}

// A link that discovery leaves out leads a lookup by path to its target, so
// the target is recorded even when its name is no DAG file's.
func TestRunRecordsUnlistedLinks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := &workspaceInstall{root: t.TempDir()}
	in.cfg = v2Install(in.root)
	target := filepath.Join(in.cfg.Paths.DAGsDir, "notes", "plan.txt")
	link := filepath.Join(in.cfg.Paths.DAGsDir, "sub", "plan.yaml")
	for _, dir := range []string{filepath.Dir(target), filepath.Dir(link)} {
		require.NoError(t, os.MkdirAll(dir, 0o750))
	}
	require.NoError(t, os.WriteFile(target, []byte("labels:\n  - workspace: gone\nsteps:\n  - run: echo\n"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("..", "notes", "plan.txt"), link))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(ctx))

	assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=gone", HideOnly: true},
		unsettledRecord(t, in.cfg, filepath.Join("sub", "plan")))
}

// A link that leads to a listed file by another spelling, where the file
// system ignores case, records no second, hide-only label for that file,
// so the file stays blocked by the path the link resolves to.
func TestRunRecordsLinkToListedFileOnce(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.writeFile(t, "dags/typo.yaml", "labels:\n  - workspace: nowhere\nsteps:\n  - run: echo\n")
	if _, err := os.Stat(filepath.Join(in.cfg.Paths.DAGsDir, "TYPO.yaml")); err != nil {
		t.Skip("the file system tells case apart")
	}
	link := filepath.Join(in.cfg.Paths.DAGsDir, "sub", "alias.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(link), 0o750))
	require.NoError(t, os.Symlink(filepath.Join("..", "TYPO.yaml"), link))

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	assert.Equal(t, &namespace.UnsettledFile{Label: "workspace=nowhere"},
		unsettledRecord(t, in.cfg, filepath.Join("sub", "alias")))
}

// A DAG file that migration cannot open may be a workspace's, so it is
// recorded as one that could not be read.
func TestRunRecordsFileItCannotOpen(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	in.writeFile(t, "dags/secret.yaml", "labels:\n  - workspace: billing\nsteps:\n  - run: echo\n")
	path := filepath.Join(in.cfg.Paths.DAGsDir, "secret.yaml")
	require.NoError(t, os.Chmod(path, 0))
	if _, err := os.ReadFile(path); err == nil {
		t.Skip("a file without read permission is readable, as for root")
	}

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	assert.Equal(t, &namespace.UnsettledFile{}, unsettledRecord(t, in.cfg, "secret"))
}

// Without a base config to write there, a namespaces directory that migration
// cannot write to does not stop the upgrade: each workspace's files still run
// in place as its namespace's.
func TestRunKeepsFilesInPlaceWithReadOnlyNamespacesDir(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	require.NoError(t, os.MkdirAll(in.cfg.Paths.NamespacesDir, 0o550))
	t.Cleanup(func() { _ = os.Chmod(in.cfg.Paths.NamespacesDir, 0o750) })
	if f, err := os.CreateTemp(in.cfg.Paths.NamespacesDir, "probe"); err == nil {
		_ = f.Close()
		t.Skip("the read-only directory is writable, as for root")
	}

	require.NoError(t, newStateMigrator(t, in.cfg).Run(context.Background()))

	files, err := namespaceregistry.New(in.cfg.Paths.DataDir).InPlace(in.cfg.Paths.NamespacesDir).
		InPlaceFiles(context.Background(), "billing")
	require.NoError(t, err)
	require.Len(t, files, 1)
	assert.NoDirExists(t, filepath.Join(in.cfg.Paths.NamespacesDir, "billing"))
}
