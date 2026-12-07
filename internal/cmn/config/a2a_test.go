// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad_A2A(t *testing.T) {
	t.Run("Defaults", func(t *testing.T) {
		cfg := testLoad(t)
		assert.False(t, cfg.Server.A2A.Enabled)
		assert.Equal(t, 30*time.Second, cfg.Server.A2A.MaxWait)
		assert.Equal(t, filepath.Join(cfg.Paths.DAGsDir, "a2a"), cfg.Paths.A2ADir)
		assert.Contains(t, cfg.DiscoverySkipRoots(), cfg.Paths.A2ADir)
	})

	t.Run("YAML", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "agents")
		cfg := loadFromYAML(t, "public_url: https://dagu.example.com\na2a:\n  enabled: true\n  max_wait: 5s\npaths:\n  a2a_dir: "+dir+"\n")
		assert.True(t, cfg.Server.A2A.Enabled)
		assert.Equal(t, 5*time.Second, cfg.Server.A2A.MaxWait)
		assert.Equal(t, resolvedTestPath(t, dir), cfg.Paths.A2ADir)
	})

	t.Run("Environment", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "agents")
		t.Setenv("DAGU_PUBLIC_URL", "https://dagu.example.com")
		t.Setenv("DAGU_A2A_ENABLED", "true")
		t.Setenv("DAGU_A2A_MAX_WAIT", "2m")
		t.Setenv("DAGU_A2A_DIR", dir)
		cfg := testLoad(t)
		assert.True(t, cfg.Server.A2A.Enabled)
		assert.Equal(t, 2*time.Minute, cfg.Server.A2A.MaxWait)
		assert.Equal(t, resolvedTestPath(t, dir), cfg.Paths.A2ADir)
	})

	t.Run("EnabledWithoutPublicURL", func(t *testing.T) {
		err := loadWithErrorFromYAML(t, "a2a:\n  enabled: true\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "a2a.enabled requires public_url")
	})

	t.Run("InvalidMaxWait", func(t *testing.T) {
		require.Error(t, loadWithErrorFromYAML(t, "a2a:\n  max_wait: -1s\n"))
		cfg := loadFromYAML(t, "a2a:\n  max_wait: soon\n")
		assert.Equal(t, 30*time.Second, cfg.Server.A2A.MaxWait)
		assert.Contains(t, cfg.Warnings, "Invalid a2a.max_wait value: soon")
	})
}
