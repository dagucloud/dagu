// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespacerecord"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// TestCreateNamespace proves Spec 102 "Create": a namespace gets its DAG
// directory and a record of its ID in its state directory, and each refusal
// leaves the registry as it was.
func TestCreateNamespace(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t, true)
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	create := func(name string) (namespace.Namespace, error) {
		return persisfile.CreateNamespace(ctx, cfg, registry, namespace.CreateInput{Name: name})
	}

	created, err := create("weather")
	require.NoError(t, err)
	assert.DirExists(t, filepath.Join(cfg.Paths.NamespacesDir, "weather"))
	record, err := namespacerecord.Read(filepath.Join(cfg.Paths.DataDir, "namespaces", "weather"))
	require.NoError(t, err)
	assert.Equal(t, namespacerecord.Record{ID: created.ID, Name: "weather"}, record)

	_, err = create("Weather")
	require.ErrorIs(t, err, namespace.ErrNameTaken)
	_, err = create("default")
	require.ErrorIs(t, err, namespace.ErrInvalidName)

	require.NoError(t, namespacerecord.Write(filepath.Join(cfg.Paths.DataDir, "namespaces", "intraday"),
		namespacerecord.Record{ID: "an-older-id", Name: "intraday"}))
	_, err = create("intraday")
	require.ErrorIs(t, err, namespace.ErrStateDirTaken)
	assert.NoDirExists(t, filepath.Join(cfg.Paths.NamespacesDir, "intraday"))

	cfg.Paths.CalendarsDir = filepath.Join(cfg.Paths.NamespacesDir, "calendars")
	_, err = create("calendars")
	require.ErrorContains(t, err, "paths.calendars_dir")

	namespaces, err := registry.List(ctx)
	require.NoError(t, err)
	require.Len(t, namespaces, 1, "only the first create registered a namespace")
}

// A create that cannot record the namespace in a later state directory removes
// the records it wrote, so a retry succeeds once the cause is gone.
func TestCreateNamespaceRollsBackRecords(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t, true)
	cfg.Paths.Explicit.LogDir = true
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	blocker := filepath.Join(cfg.Paths.LogDir, ".namespaces")
	require.NoError(t, os.MkdirAll(cfg.Paths.LogDir, 0o750))
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))

	_, err := persisfile.CreateNamespace(ctx, cfg, registry, namespace.CreateInput{Name: "ops"})
	require.Error(t, err)
	_, err = namespacerecord.Read(filepath.Join(cfg.Paths.DataDir, "namespaces", "ops"))
	require.ErrorIs(t, err, fs.ErrNotExist)
	namespaces, err := registry.List(ctx)
	require.NoError(t, err)
	require.Empty(t, namespaces)

	require.NoError(t, os.Remove(blocker))
	_, err = persisfile.CreateNamespace(ctx, cfg, registry, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
}
