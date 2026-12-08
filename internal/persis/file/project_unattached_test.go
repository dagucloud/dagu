// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectrecord"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// TestRestoreProject proves Spec 102 "Changed on Disk": a project that the
// registry lost, as after a registry restored from an older backup, comes
// back under the ID its state directories record, with its DAGs. A project
// that has the name since refuses the restore.
func TestRestoreProject(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	require.NoError(t, f.registry.Delete(ctx, f.weather.ID))

	restored, err := persisfile.RestoreProject(ctx, f.cfg, f.registry, "weather")
	require.NoError(t, err)
	assert.Equal(t, f.weather.ID, restored.ID)
	assert.Equal(t, "weather", restored.Name)
	registered, err := f.registry.Get(ctx, "weather")
	require.NoError(t, err)
	assert.Equal(t, f.weather.ID, registered.ID)
	assert.FileExists(t, filepath.Join(f.cfg.Paths.ProjectsDir, "weather", "forecast.yaml"))
	dirs, err := f.server.UnattachedStateDirs(ctx, f.registry)
	require.NoError(t, err)
	assert.Empty(t, dirs)
	_, err = persisfile.RestoreProject(ctx, f.cfg, f.registry, "weather")
	require.ErrorIs(t, err, project.ErrNotFound)

	require.NoError(t, f.registry.Delete(ctx, f.weather.ID))
	_, err = f.registry.Create(ctx, project.CreateInput{Name: "Weather"})
	require.NoError(t, err)
	_, err = persisfile.RestoreProject(ctx, f.cfg, f.registry, "weather")
	require.ErrorIs(t, err, project.ErrNameTaken)
	assert.ErrorContains(t, err, "project Weather has it")
}

// TestDeleteUnattached proves Spec 102 "Changed on Disk": deleting the
// unattached state directories of a name removes each of them, the one in a
// path set apart included, and the state that a migration link in them
// leads to, and leaves a registered project's alone.
func TestDeleteUnattached(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	record := projectrecord.Record{ID: "an-older-id", Name: "intraday"}
	f.cfg.Paths.Explicit.LogDir = true
	inData := filepath.Join(f.cfg.Paths.DataDir, "projects", "intraday")
	setApart := filepath.Join(f.cfg.Paths.LogDir, ".projects", "intraday")
	for _, dir := range []string{inData, setApart} {
		require.NoError(t, projectrecord.Write(dir, record))
		writeFile(t, filepath.Join(dir, "run.log"))
	}

	require.NoError(t, persisfile.DeleteUnattached(ctx, f.cfg, f.registry, "intraday"))
	assert.NoDirExists(t, inData)
	assert.NoDirExists(t, setApart)
	assert.DirExists(t, filepath.Join(f.cfg.Paths.DataDir, "projects", "weather"))
	require.ErrorIs(t, persisfile.DeleteUnattached(ctx, f.cfg, f.registry, "intraday"), project.ErrNotFound)
	require.ErrorIs(t, persisfile.DeleteUnattached(ctx, f.cfg, f.registry, "weather"), project.ErrNotFound)

	// A registry restored from an older backup can lose the ID that a
	// registered project's state directory records; the project keeps it.
	weatherDir := filepath.Join(f.cfg.Paths.DataDir, "projects", "weather")
	require.NoError(t, os.Remove(filepath.Join(weatherDir, "project.json")))
	require.NoError(t, projectrecord.Write(weatherDir, projectrecord.Record{ID: "a-lost-id", Name: "weather"}))
	require.ErrorIs(t, persisfile.DeleteUnattached(ctx, f.cfg, f.registry, "weather"), project.ErrDeleteRefused)
	assert.FileExists(t, filepath.Join(weatherDir, "project.json"))
	require.NoError(t, os.Remove(filepath.Join(weatherDir, "project.json")))
	require.NoError(t, projectrecord.Write(weatherDir, projectrecord.Record{ID: f.weather.ID, Name: "weather"}))

	f.cfg.Paths.Explicit.LogDir = false
	defaults, err := f.cfg.ProjectPaths(project.DefaultName)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(defaults.LogDir, 0o750))
	defaultLogs, err := filepath.EvalSymlinks(defaults.LogDir)
	require.NoError(t, err)
	linked := filepath.Join(defaultLogs, ".projects", "weather")
	writeFile(t, filepath.Join(linked, "run.log"))
	weather, err := f.cfg.ProjectPaths("weather")
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(weather.LogDir))
	if err := os.Symlink(linked, weather.LogDir); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}
	require.NoError(t, f.registry.Delete(ctx, f.weather.ID))

	require.NoError(t, persisfile.DeleteUnattached(ctx, f.cfg, f.registry, "weather"))
	assert.NoDirExists(t, linked)
	assert.NoDirExists(t, weather.StateDir)
}
