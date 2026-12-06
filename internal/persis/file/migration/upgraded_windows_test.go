// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package migration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A run directory that is a junction counts as what it leads to: an empty
// volume is no v2 state, and one with v2 runs is.
func TestUpgradedFromV2ThroughJunction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		runs bool
		want bool
	}{
		{name: "EmptyVolume", runs: false, want: false},
		{name: "V2Runs", runs: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			cfg := v2Install(root)
			disk := filepath.Join(root, "disk", "dag-runs")
			require.NoError(t, os.MkdirAll(disk, 0o750))
			if tc.runs {
				writeFile(t, filepath.Join(disk, "etl", "status.jsonl"))
			}
			require.NoError(t, os.MkdirAll(cfg.Paths.DataDir, 0o750))
			out, err := exec.Command("cmd", "/c", "mklink", "/J", cfg.Paths.DAGRunsDir, disk).CombinedOutput()
			require.NoError(t, err, "%s", out)

			require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))

			upgraded, err := UpgradedFromV2(cfg)
			require.NoError(t, err)
			assert.Equal(t, tc.want, upgraded)
		})
	}
}
