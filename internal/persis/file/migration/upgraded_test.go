// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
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
		kill  bool
		want  bool
	}{
		{name: "Fresh", want: false},
		{name: "V2State", files: []string{"data/dag-runs/etl/2026/01/02/run_1/status.jsonl"}, want: true},
		{name: "Resumed", files: []string{
			"data/dag-runs/etl/2026/01/02/run_1/status.jsonl",
			"data/dag-runs/etl/2026/01/02/run_2/status.jsonl",
			"logs/etl/run_1.log",
		}, kill: true, want: true},
		{name: "UsersOnly", files: []string{"data/users/u1.json"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			cfg := v2Install(root)
			for _, rel := range tc.files {
				writeFile(t, filepath.Join(root, rel))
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
