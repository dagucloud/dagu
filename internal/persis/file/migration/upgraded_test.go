// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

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
		kill  bool
		want  bool
	}{
		{name: "Fresh", want: false},
		// An empty directory a release creates before migrating is no state.
		{name: "EmptyRunDirectory", dirs: []string{"data/dag-runs/etl"}, want: false},
		// A v2 workspace alone, which a later delete of its project
		// leaves no trace of, marks the upgrade.
		{name: "WorkspaceOnly", files: []string{"data/workspaces/billing.json"}, want: true},
		{name: "V2State", files: []string{"data/dag-runs/etl/2026/01/02/run_1/status.jsonl"}, want: true},
		{name: "Resumed", files: []string{
			"data/dag-runs/etl/2026/01/02/run_1/status.jsonl",
			"data/dag-runs/etl/2026/01/02/run_2/status.jsonl",
			"logs/etl/run_1.log",
		}, kill: true, want: true},
		{name: "UsersOnly", files: []string{"data/users/u1.json"}, want: true},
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
