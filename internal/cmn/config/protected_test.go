// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckProjectDAGsDir(t *testing.T) {
	t.Parallel()

	projects := filepath.Join(t.TempDir(), "projects")
	cfg := &config.Config{Paths: config.PathsConfig{
		ProjectsDir:    projects,
		DAGsDir:        filepath.Join(projects, "dags"),
		AltDAGsDir:     filepath.Join(projects, "shared", "library"),
		ConfigFileUsed: filepath.Join(projects, "etc", "config.yaml"),
	}}

	require.NoError(t, cfg.CheckProjectDAGsDir(filepath.Join(projects, "weather")))
	for dir, protected := range map[string]string{
		"dags":   "paths.dags_dir",
		"shared": "paths.alt_dags_dir",
		"etc":    "config.yaml",
	} {
		err := cfg.CheckProjectDAGsDir(filepath.Join(projects, dir))
		require.Error(t, err, dir)
		assert.Contains(t, err.Error(), protected, dir)
	}

	// A protected path that is a link inside the directory, to a directory
	// outside it, goes with the directory too.
	t.Run("LinkInside", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "calendars")
		require.NoError(t, os.MkdirAll(outside, 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(projects, "ops"), 0o750))
		link := filepath.Join(projects, "ops", "calendars")
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("symbolic links are not available: %v", err)
		}
		cfg.Paths.CalendarsDir = link
		err := cfg.CheckProjectDAGsDir(filepath.Join(projects, "ops"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "paths.calendars_dir")

		// A link on the way to it counts too, also one that another link
		// outside the directory leads to.
		entry := filepath.Join(t.TempDir(), "calendars")
		require.NoError(t, os.Symlink(link, entry))
		// A ".." after the link climbs from where the link leads.
		climbs := link + string(filepath.Separator) + ".." + string(filepath.Separator) + ".." +
			string(filepath.Separator) + "elsewhere"
		for _, path := range []string{filepath.Join(link, "nested"), entry, climbs} {
			cfg.Paths.CalendarsDir = path
			err = cfg.CheckProjectDAGsDir(filepath.Join(projects, "ops"))
			require.Error(t, err, path)
			assert.Contains(t, err.Error(), "paths.calendars_dir", path)
		}
	})
}
