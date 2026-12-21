// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespacerecord"
)

// TestRestoreNamespace proves Spec 102 "Changed on Disk": a namespace that the
// registry lost, as after a registry restored from an older backup, comes
// back under the ID its state directories record, with its DAGs. A namespace
// that has the name since refuses the restore.
func TestRestoreNamespace(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	require.NoError(t, f.registry.Delete(ctx, f.weather.ID))

	restored, err := persisfile.RestoreNamespace(ctx, f.cfg, f.registry, "weather")
	require.NoError(t, err)
	assert.Equal(t, f.weather.ID, restored.ID)
	assert.Equal(t, "weather", restored.Name)
	registered, err := f.registry.Get(ctx, "weather")
	require.NoError(t, err)
	assert.Equal(t, f.weather.ID, registered.ID)
	assert.FileExists(t, filepath.Join(f.cfg.Paths.NamespacesDir, "weather", "forecast.yaml"))
	dirs, err := f.server.UnattachedStateDirs(ctx, f.registry)
	require.NoError(t, err)
	assert.Empty(t, dirs)
	_, err = persisfile.RestoreNamespace(ctx, f.cfg, f.registry, "weather")
	require.ErrorIs(t, err, namespace.ErrNotFound)

	require.NoError(t, f.registry.Delete(ctx, f.weather.ID))
	_, err = f.registry.Create(ctx, namespace.CreateInput{Name: "Weather"})
	require.NoError(t, err)
	_, err = persisfile.RestoreNamespace(ctx, f.cfg, f.registry, "weather")
	require.ErrorIs(t, err, namespace.ErrNameTaken)
	assert.ErrorContains(t, err, "namespace Weather has it")
}

// TestDeleteUnattached proves Spec 102 "Changed on Disk": deleting the
// unattached state directories of a name removes each of them, the one in a
// path set apart included, and the state that a migration link in them
// leads to, and leaves a registered namespace's alone.
func TestDeleteUnattached(t *testing.T) {
	ctx := context.Background()
	f := newDeleteFixture(t)
	record := namespacerecord.Record{ID: "an-older-id", Name: "intraday"}
	f.cfg.Paths.Explicit.LogDir = true
	inData := filepath.Join(f.cfg.Paths.DataDir, "namespaces", "intraday")
	setApart := filepath.Join(f.cfg.Paths.LogDir, ".namespaces", "intraday")
	for _, dir := range []string{inData, setApart} {
		require.NoError(t, namespacerecord.Write(dir, record))
		writeFile(t, filepath.Join(dir, "run.log"))
	}

	require.NoError(t, persisfile.DeleteUnattached(ctx, f.cfg, f.registry, "intraday"))
	assert.NoDirExists(t, inData)
	assert.NoDirExists(t, setApart)
	assert.DirExists(t, filepath.Join(f.cfg.Paths.DataDir, "namespaces", "weather"))
	require.ErrorIs(t, persisfile.DeleteUnattached(ctx, f.cfg, f.registry, "intraday"), namespace.ErrNotFound)
	require.ErrorIs(t, persisfile.DeleteUnattached(ctx, f.cfg, f.registry, "weather"), namespace.ErrNotFound)

	// A registry restored from an older backup can lose the ID that a
	// registered namespace's state directory records; the namespace keeps it.
	weatherDir := filepath.Join(f.cfg.Paths.DataDir, "namespaces", "weather")
	require.NoError(t, os.Remove(filepath.Join(weatherDir, "namespace.json")))
	require.NoError(t, namespacerecord.Write(weatherDir, namespacerecord.Record{ID: "a-lost-id", Name: "weather"}))
	require.ErrorIs(t, persisfile.DeleteUnattached(ctx, f.cfg, f.registry, "weather"), namespace.ErrDeleteRefused)
	assert.FileExists(t, filepath.Join(weatherDir, "namespace.json"))
	require.NoError(t, os.Remove(filepath.Join(weatherDir, "namespace.json")))
	require.NoError(t, namespacerecord.Write(weatherDir, namespacerecord.Record{ID: f.weather.ID, Name: "weather"}))

	f.cfg.Paths.Explicit.LogDir = false
	defaults, err := f.cfg.NamespacePaths(namespace.DefaultName)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(defaults.LogDir, 0o750))
	defaultLogs, err := filepath.EvalSymlinks(defaults.LogDir)
	require.NoError(t, err)
	linked := filepath.Join(defaultLogs, ".namespaces", "weather")
	writeFile(t, filepath.Join(linked, "run.log"))
	weather, err := f.cfg.NamespacePaths("weather")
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
