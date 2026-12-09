// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run directory that is a link to an empty directory, as a mounted volume
// leaves on a fresh install, is no v2 state.
func TestUpgradedFromV2EmptyLinkedDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := v2Install(root)
	volume := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.Paths.DAGRunsDir), 0o750))
	require.NoError(t, os.Symlink(volume, cfg.Paths.DAGRunsDir))

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	upgraded, err := UpgradedFromV2(cfg)
	require.NoError(t, err)
	assert.False(t, upgraded)
}

// A directory of v2 logs that cannot be read does not stop the migration,
// which moves it by rename.
func TestRunMovesUnreadableV2Directory(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory without permissions")
	}
	root := t.TempDir()
	cfg := v2Install(root)
	locked := filepath.Join(cfg.Paths.LogDir, "etl", "locked")
	writeFile(t, filepath.Join(locked, "run.log"))
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(cfg.Paths.DataDir, "projects", "default", "logs", "etl", "locked"), 0o750)
	})

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	assert.NoDirExists(t, filepath.Join(cfg.Paths.LogDir, "etl"))
}

// A data directory whose path holds characters a pattern reads specially
// migrates, and its users mark the upgrade.
func TestUpgradedFromV2PathWithPatternCharacters(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), `dagu\[prod]`)
	cfg := v2Install(root)
	addUser(t, cfg)

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	upgraded, err := UpgradedFromV2(cfg)
	require.NoError(t, err)
	assert.True(t, upgraded)
}

// A workspaces directory that is a link to a directory that cannot be read
// does not stop the migration.
func TestRunWithUnreadableLinkedWorkspaces(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory without permissions")
	}
	root := t.TempDir()
	cfg := v2Install(root)
	locked := filepath.Join(t.TempDir(), "workspaces")
	require.NoError(t, os.MkdirAll(locked, 0o750))
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o750) })
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.Paths.WorkspacesDir), 0o750))
	require.NoError(t, os.Symlink(locked, cfg.Paths.WorkspacesDir))

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))
}

// A run beside a DAG directory that cannot be read still marks the upgrade.
func TestUpgradedFromV2BesideUnreadableDirectory(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory without permissions")
	}
	root := t.TempDir()
	cfg := v2Install(root)
	writeV2Run(t, cfg.Paths.DAGRunsDir)
	locked := filepath.Join(cfg.Paths.DAGRunsDir, "aaa-locked")
	require.NoError(t, os.MkdirAll(locked, 0o750))
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(cfg.Paths.DataDir, "projects", "default", "runs", "aaa-locked"), 0o750)
		_ = os.Chmod(locked, 0o750)
	})

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	upgraded, err := UpgradedFromV2(cfg)
	require.NoError(t, err)
	assert.True(t, upgraded)
}

// A run whose newer attempt cannot be read still marks the upgrade by the
// attempt that reads.
func TestUpgradedFromV2BesideUnreadableAttempt(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without permissions")
	}
	root := t.TempDir()
	cfg := v2Install(root)
	writeV2Run(t, cfg.Paths.DAGRunsDir)
	attempts, err := filepath.Glob(filepath.Join(cfg.Paths.DAGRunsDir, "etl", "dag-runs", "*", "*", "*", "dag-run_*", "*"))
	require.NoError(t, err)
	require.Len(t, attempts, 1)
	locked := filepath.Join(filepath.Dir(attempts[0]), "a_20990101_000000_000Z_zz")
	writeFile(t, filepath.Join(locked, "status.jsonl"))
	require.NoError(t, os.Chmod(filepath.Join(locked, "status.jsonl"), 0))

	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

	upgraded, err := UpgradedFromV2(cfg)
	require.NoError(t, err)
	assert.True(t, upgraded)
}
