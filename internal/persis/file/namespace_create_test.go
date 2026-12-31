// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespacerecord"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
)

// TestCreateNamespace proves Spec 102 "Create": a namespace gets its DAG
// directory and a record of its ID in its state directory, and each refusal
// leaves the registry as it was.
func TestCreateNamespace(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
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

func createNamespaceConfig(t *testing.T) (*config.Config, namespace.Registry, config.NamespacePaths) {
	t.Helper()
	cfg := namespaceStoresConfig(t)
	cfg.Paths.Explicit.LogDir = true
	paths, err := cfg.NamespacePaths("weather")
	require.NoError(t, err)
	return cfg, namespaceregistry.New(cfg.Paths.DataDir), paths
}

// A CLI command can still write files after a delete removes the state
// directories. A namespace created again gets none of those files, also not
// when a server may first open it.
func TestCreateNamespaceReusedName(t *testing.T) {
	ctx := t.Context()
	cfg, registry, paths := createNamespaceConfig(t)
	cfg.Paths.UsersDir = filepath.Join(cfg.Paths.DataDir, "users")
	cfg.Paths.APIKeysDir = filepath.Join(cfg.Paths.DataDir, "apikeys")
	in := namespace.CreateInput{Name: "weather"}
	old, err := persisfile.CreateNamespace(ctx, cfg, registry, in)
	require.NoError(t, err)
	_, err = persisfile.DeleteNamespace(ctx, cfg, persisfile.NewServerStores(cfg), registry, in.Name, persisfile.DeleteNamespaceOptions{})
	require.NoError(t, err)

	dag := filepath.Join(paths.DAGsDir, "forecast.yaml")
	writeFile(t, dag)
	leftovers := []string{
		filepath.Join(paths.OtherStateDir, "browser", "recording.json"),
		filepath.Join(paths.OtherStateDir, "browser", "profiles", "shop", "Cookies"),
		filepath.Join(paths.LogDir, "run.log"),
		filepath.Join(cfg.Paths.LogDir, "namespaces", "weather.library", "library.log"),
	}
	for _, file := range leftovers {
		writeFile(t, file)
	}
	for _, dir := range paths.RecordDirs {
		_, err := namespacerecord.Read(dir)
		require.ErrorIs(t, err, fs.ErrNotExist)
	}

	watched := persisfile.WatchedRegistry{Registry: registry, OnCreate: func() {
		for _, file := range leftovers {
			assert.NoFileExists(t, file)
		}
	}}
	created, err := persisfile.CreateNamespace(ctx, cfg, watched, in)
	require.NoError(t, err)
	assert.NotEqual(t, old.ID, created.ID)
	assert.FileExists(t, dag)
	for _, dir := range paths.RecordDirs {
		record, err := namespacerecord.Read(dir)
		require.NoError(t, err)
		assert.Equal(t, namespacerecord.Record{ID: created.ID, Name: in.Name}, record)
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		for _, entry := range entries {
			if entry.Name() != "namespace.json" {
				t.Errorf("new namespace inherited %s", filepath.Join(dir, entry.Name()))
			}
		}
	}
}

func TestCreateNamespaceBrowserSession(t *testing.T) {
	ctx := t.Context()
	cfg, registry, paths := createNamespaceConfig(t)
	profile := browserhost.ProfileDir(paths.OtherStateDir, "shop")
	cookies := filepath.Join(profile, "Cookies")
	writeFile(t, cookies)
	sessions := browserhost.NewInteractiveStore(filepath.Join(cfg.Paths.DataDir, browserhost.DataDirName))
	session := browserhost.Record{ID: "ab2cd3ef4g", State: browserhost.StateInteractive, Profile: "shop", UserDataDir: profile}
	require.NoError(t, sessions.Save(session))

	in := namespace.CreateInput{Name: "weather"}
	_, err := persisfile.CreateNamespace(ctx, cfg, registry, in)
	require.ErrorIs(t, err, namespace.ErrStateDirInUse)
	assert.ErrorContains(t, err, `browser profile "shop" is held by browser session ab2cd3ef4g; close it with "dagu browser session close ab2cd3ef4g"`)
	assert.FileExists(t, cookies)
	assert.NoFileExists(t, filepath.Join(paths.StateDir, "namespace.json"))
	_, err = registry.Get(ctx, in.Name)
	require.ErrorIs(t, err, namespace.ErrNotFound)

	session.State = browserhost.StateEnded
	require.NoError(t, sessions.Save(session))
	_, err = persisfile.CreateNamespace(ctx, cfg, registry, in)
	require.NoError(t, err)
	assert.NoDirExists(t, profile)
}

// A refusal on the last directory must leave even the first one alone.
func TestCreateNamespaceProtectedState(t *testing.T) {
	ctx := t.Context()
	cfg, registry, paths := createNamespaceConfig(t)
	first := filepath.Join(paths.StateDir, "leftover")
	writeFile(t, first)
	cfg.Paths.CalendarsDir = filepath.Join(cfg.Paths.LogDir, "namespaces", "weather.library", "calendars")
	calendar := filepath.Join(cfg.Paths.CalendarsDir, "holidays.yaml")
	writeFile(t, calendar)

	_, err := persisfile.CreateNamespace(ctx, cfg, registry, namespace.CreateInput{Name: "weather"})
	require.ErrorIs(t, err, namespace.ErrProtectedPath)
	assert.ErrorContains(t, err, "paths.calendars_dir")
	assert.FileExists(t, first)
	assert.FileExists(t, calendar)
	_, err = registry.Get(ctx, "weather")
	require.ErrorIs(t, err, namespace.ErrNotFound)
}

func TestCreateNamespaceRecords(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record string
	}{
		{"OtherID", `{"id":"old-id","name":"weather"}`},
		{"Corrupt", "{"},
		{"Unreadable", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			cfg, registry, paths := createNamespaceConfig(t)
			first := filepath.Join(paths.StateDir, "leftover")
			log := filepath.Join(paths.LogDir, "run.log")
			writeFile(t, first)
			writeFile(t, log)
			record := filepath.Join(paths.LogDir, "namespace.json")
			if tc.record == "" {
				require.NoError(t, os.Mkdir(record, 0o750))
			} else {
				require.NoError(t, os.WriteFile(record, []byte(tc.record), 0o600))
			}

			_, err := persisfile.CreateNamespace(ctx, cfg, registry, namespace.CreateInput{Name: "weather"})
			if tc.name == "OtherID" {
				require.ErrorIs(t, err, namespace.ErrStateDirTaken)
			} else {
				require.ErrorContains(t, err, "read namespace record")
			}
			assert.FileExists(t, first)
			assert.FileExists(t, log)
			if tc.record == "" {
				assert.DirExists(t, record)
			} else {
				data, err := os.ReadFile(record)
				require.NoError(t, err)
				assert.Equal(t, tc.record, string(data))
			}
			_, err = registry.Get(ctx, "weather")
			require.ErrorIs(t, err, namespace.ErrNotFound)
		})
	}
}

func TestCreateNamespaceRestore(t *testing.T) {
	cfg, registry, paths := createNamespaceConfig(t)
	record := namespacerecord.Record{ID: "old-id", Name: "weather"}
	require.NoError(t, namespacerecord.Write(paths.StateDir, record))
	for _, dir := range paths.RecordDirs {
		writeFile(t, filepath.Join(dir, "keep"))
	}

	restored, err := persisfile.RestoreNamespace(t.Context(), cfg, registry, record.Name)
	require.NoError(t, err)
	assert.Equal(t, record.ID, restored.ID)
	for _, dir := range paths.RecordDirs {
		assert.FileExists(t, filepath.Join(dir, "keep"))
		got, err := namespacerecord.Read(dir)
		require.NoError(t, err)
		assert.Equal(t, record, got)
	}
}

func TestCreateNamespaceStateSymlink(t *testing.T) {
	cfg, registry, paths := createNamespaceConfig(t)
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "keep"))
	require.NoError(t, os.MkdirAll(filepath.Dir(paths.StateDir), 0o750))
	if err := os.Symlink(outside, paths.StateDir); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}

	created, err := persisfile.CreateNamespace(t.Context(), cfg, registry, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(outside, "keep"))
	info, err := os.Lstat(paths.StateDir)
	require.NoError(t, err)
	require.True(t, info.IsDir(), "the state directory is still a symlink")
	assert.NoFileExists(t, filepath.Join(outside, "namespace.json"))
	assert.NoFileExists(t, filepath.Join(paths.StateDir, "keep"))
	record, err := namespacerecord.Read(paths.StateDir)
	require.NoError(t, err)
	assert.Equal(t, created.ID, record.ID)
}

// A file where a state directory goes refuses the create before it clears
// any other state directory.
func TestCreateNamespaceStateFile(t *testing.T) {
	cfg, registry, paths := createNamespaceConfig(t)
	leftover := filepath.Join(paths.StateDir, "leftover")
	writeFile(t, leftover)
	writeFile(t, paths.LogDir)
	_, err := persisfile.CreateNamespace(t.Context(), cfg, registry, namespace.CreateInput{Name: "weather"})
	require.Error(t, err)
	assert.FileExists(t, leftover)
	assert.FileExists(t, paths.LogDir)
	_, err = registry.Get(t.Context(), "weather")
	require.ErrorIs(t, err, namespace.ErrNotFound)
}

func TestCreateNamespaceInvalidDisplayName(t *testing.T) {
	cfg, registry, paths := createNamespaceConfig(t)
	file := filepath.Join(paths.StateDir, "leftover")
	writeFile(t, file)
	in := namespace.CreateInput{Name: "weather", DisplayName: strings.Repeat("x", 201)}
	_, err := persisfile.CreateNamespace(t.Context(), cfg, registry, in)
	require.ErrorIs(t, err, namespace.ErrInvalidDisplayName)
	assert.FileExists(t, file)
	_, err = registry.Get(t.Context(), in.Name)
	require.ErrorIs(t, err, namespace.ErrNotFound)
}

// A create that loses the lifecycle lock removes no more leftover state and
// registers nothing.
func TestCreateNamespaceLockLost(t *testing.T) {
	for _, tc := range []struct {
		name string
		// removed is how many state directories are gone when the lock is lost.
		removed int
	}{{"BeforeRemoval", 0}, {"DuringRemoval", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, registry, paths := createNamespaceConfig(t)
			for _, dir := range paths.RecordDirs {
				writeFile(t, filepath.Join(dir, "leftover"))
			}
			gone := func() int {
				n := 0
				for _, dir := range paths.RecordDirs {
					if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
						n++
					}
				}
				return n
			}
			held := func() error {
				if gone() >= tc.removed {
					return namespace.ErrLifecycleBusy
				}
				return nil
			}
			in := namespace.CreateInput{Name: "weather"}
			_, err := persisfile.CreateNamespaceWithLock(t.Context(), cfg, registry, in, held)
			require.ErrorIs(t, err, namespace.ErrLifecycleBusy)
			assert.Equal(t, tc.removed, gone())
			_, err = registry.Get(t.Context(), in.Name)
			require.ErrorIs(t, err, namespace.ErrNotFound)
		})
	}
}

// A record can appear between the initial check and removal.
func TestCreateNamespaceLateRecord(t *testing.T) {
	cfg, registry, paths := createNamespaceConfig(t)
	file := filepath.Join(paths.StateDir, "keep")
	writeFile(t, file)
	record := namespacerecord.Record{ID: "old-id", Name: "weather"}
	held := func() error { return namespacerecord.Write(paths.StateDir, record) }
	in := namespace.CreateInput{Name: record.Name}
	_, err := persisfile.CreateNamespaceWithLock(t.Context(), cfg, registry, in, held)
	require.ErrorIs(t, err, namespace.ErrStateDirTaken)
	assert.FileExists(t, file)
	got, err := namespacerecord.Read(paths.StateDir)
	require.NoError(t, err)
	assert.Equal(t, record, got)
	_, err = registry.Get(t.Context(), in.Name)
	require.ErrorIs(t, err, namespace.ErrNotFound)
}

// A create that cannot record the namespace in a later state directory removes
// the records it wrote, so a retry succeeds once the cause is gone.
func TestCreateNamespaceRollsBackRecords(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t)
	cfg.Paths.Explicit.LogDir = true
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	blocker := filepath.Join(cfg.Paths.LogDir, "namespaces")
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
