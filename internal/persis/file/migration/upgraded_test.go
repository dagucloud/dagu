// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A data directory with v2 state reads as upgraded once migration finishes,
// also when a killed attempt is resumed; a fresh one, and one whose only
// v2 trace is a user, read accordingly.
func TestUpgradedFromV2(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files []string
		dirs  []string
		// records adds a user, an API key, and a workspace through their
		// stores, as v2 kept them.
		records func(t *testing.T, cfg *config.Config)
		kill    bool
		want    bool
	}{
		{name: "Fresh", want: false},
		// An empty directory a release creates before migrating is no state.
		{name: "EmptyRunDirectory", dirs: []string{"data/dag-runs/etl"}, want: false},
		// A v2 workspace alone, which a later delete of its project
		// leaves no trace of, marks the upgrade.
		{name: "WorkspaceOnly", records: addWorkspace, want: true},
		{name: "V2State", files: []string{"data/dag-runs/etl/2026/01/02/run_1/status.jsonl"}, want: true},
		{name: "Resumed", files: []string{
			"data/dag-runs/etl/2026/01/02/run_1/status.jsonl",
			"data/dag-runs/etl/2026/01/02/run_2/status.jsonl",
			"logs/etl/run_1.log",
		}, kill: true, want: true},
		{name: "UsersOnly", records: addUser, want: true},
		{name: "APIKeysOnly", records: addAPIKey, want: true},
		// A file that is no record, such as a backup that does not decode
		// or an empty object, is no state.
		{name: "StrayRecordFiles", files: []string{"data/users/backup.json", "data/apikeys/old.json"}, want: false},
		// A file placed among the logs is no run record.
		{name: "LogsOnly", files: []string{"logs/README.md", "logs/etl/status.jsonl"}, want: false},
		// A placeholder a deployment adds is no record.
		{name: "Placeholder", files: []string{"data/users/.gitkeep", "data/users/README.md"}, want: false},
		// A directory with a record's name is no record.
		{name: "DirectoryNamedAsRecord", dirs: []string{"data/users/backup.json"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			cfg := v2Install(root)
			for _, rel := range tc.files {
				writeFile(t, filepath.Join(root, rel))
			}
			for _, rel := range tc.dirs {
				require.NoError(t, os.MkdirAll(filepath.Join(root, rel), 0o750))
			}
			if tc.records != nil {
				tc.records(t, cfg)
			}
			upgraded, err := UpgradedFromV2(cfg)
			require.NoError(t, err)
			assert.False(t, upgraded, "not before migration finishes")

			if tc.kill {
				first := newStateMigrator(t, cfg)
				first.afterMove = func(int) error { return errKilled }
				require.ErrorIs(t, first.Run(context.Background()), errKilled)
			}
			require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

			upgraded, err = UpgradedFromV2(cfg)
			require.NoError(t, err)
			assert.Equal(t, tc.want, upgraded)
		})
	}
}

func addUser(t *testing.T, cfg *config.Config) {
	t.Helper()
	users, err := persisfile.NewServerStores(cfg).UserStore()
	require.NoError(t, err)
	require.NoError(t, users.Create(context.Background(), auth.NewUser("alice", "hash", auth.RoleViewer)))
}

func addAPIKey(t *testing.T, cfg *config.Config) {
	t.Helper()
	keys, err := persisfile.NewServerStores(cfg).APIKeyStore()
	require.NoError(t, err)
	key, err := auth.NewAPIKey("ci", "", auth.RoleViewer, "hash", "dagu_ci", "admin")
	require.NoError(t, err)
	require.NoError(t, keys.Create(context.Background(), key))
}

func addWorkspace(t *testing.T, cfg *config.Config) {
	t.Helper()
	workspaces, err := persisfile.NewServerStores(cfg).WorkspaceStore()
	require.NoError(t, err)
	require.NoError(t, workspaces.Create(context.Background(), workspace.NewWorkspace("billing", "")))
}
