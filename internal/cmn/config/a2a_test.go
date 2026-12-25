// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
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

	t.Run("ZeroMaxWaitFromEnvironment", func(t *testing.T) {
		t.Setenv("DAGU_A2A_MAX_WAIT", "0s")
		require.Error(t, testLoadWithError(t))
	})

	t.Run("InvalidMaxWait", func(t *testing.T) {
		require.Error(t, loadWithErrorFromYAML(t, "a2a:\n  max_wait: -1s\n"))
		err := loadWithErrorFromYAML(t, "a2a:\n  max_wait: 0s\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "a2a.max_wait must be > 0")
		cfg := loadFromYAML(t, "a2a:\n  max_wait: soon\n")
		assert.Equal(t, 30*time.Second, cfg.Server.A2A.MaxWait)
		assert.Contains(t, cfg.Warnings, "Invalid a2a.max_wait value: soon")
	})
}

func TestLoad_A2ADirEqualToDAGsDir(t *testing.T) {
	dir := t.TempDir()
	err := loadWithErrorFromYAML(t, "paths:\n  dags_dir: "+dir+"\n  a2a_dir: "+dir+"\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "paths.a2a_dir must not be paths.dags_dir")
}

func TestDiscoverySkipRootsForNamespace(t *testing.T) {
	cfg := &Config{Paths: PathsConfig{DAGsDir: "/srv/dags", A2ADir: "/srv/agents"}}
	assert.Equal(t, []string{"/srv/dags", "/srv/agents"}, cfg.DiscoverySkipRootsFor("/srv/dags"))
	assert.Equal(t, []string{"/srv/dags", "/srv/agents", filepath.Join("/srv/namespaces/x", "a2a")}, cfg.DiscoverySkipRootsFor("/srv/namespaces/x"))
}

func TestLoad_A2ADirAliasOfDAGsDir(t *testing.T) {
	root := t.TempDir()
	dags := filepath.Join(root, "dags")
	require.NoError(t, os.Mkdir(dags, 0o750))
	alias := filepath.Join(root, "agents")
	if err := os.Symlink(dags, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	err := loadWithErrorFromYAML(t, "paths:\n  dags_dir: "+dags+"\n  a2a_dir: "+alias+"\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "paths.a2a_dir must not be paths.dags_dir")
}

func TestLoad_A2ADirAliasThroughLinkedParent(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	require.NoError(t, os.Mkdir(real, 0o750))
	linked := filepath.Join(root, "linked")
	if err := os.Symlink(real, linked); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// Neither final directory exists, but both lie in the same place.
	err := loadWithErrorFromYAML(t, "paths:\n  dags_dir: "+filepath.Join(real, "dags")+"\n  a2a_dir: "+filepath.Join(linked, "dags")+"\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "paths.a2a_dir must not be paths.dags_dir")

	cfg := loadFromYAML(t, "paths:\n  dags_dir: "+filepath.Join(real, "dags")+"\n  a2a_dir: "+filepath.Join(linked, "agents")+"\n")
	assert.NotEmpty(t, cfg.Paths.A2ADir)
}

func TestLoad_A2ADirEqualToAltDAGsDir(t *testing.T) {
	dir := t.TempDir()
	err := loadWithErrorFromYAML(t, "paths:\n  alt_dags_dir: "+dir+"\n  a2a_dir: "+dir+"\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "paths.a2a_dir must not be paths.alt_dags_dir")
}

func TestLoad_A2ADirDanglingLinkToDAGsDir(t *testing.T) {
	root := t.TempDir()
	dags := filepath.Join(root, "dags")
	alias := filepath.Join(root, "agents")
	if err := os.Symlink(dags, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// dags does not exist yet, so the link dangles.
	err := loadWithErrorFromYAML(t, "paths:\n  dags_dir: "+dags+"\n  a2a_dir: "+alias+"\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "paths.a2a_dir must not be paths.dags_dir")
}
