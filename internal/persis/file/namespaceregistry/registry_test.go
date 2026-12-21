// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package namespaceregistry_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestCreate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	reg := namespaceregistry.New(dir)

	before := time.Now()
	created, err := reg.Create(ctx, namespace.CreateInput{Name: "weather", MigratedFrom: "weather"})
	require.NoError(t, err)
	require.NoError(t, uuid.Validate(created.ID))
	require.Equal(t, "weather", created.Name)
	require.Equal(t, "weather", created.DisplayName, "the display name is the name until one is set")
	require.Equal(t, "weather", created.MigratedFrom)
	require.WithinRange(t, created.CreatedAt, before, time.Now())
	require.False(t, created.Deleting)
	require.Zero(t, created.Binding)
	require.FileExists(t, filepath.Join(dir, "namespaces.json"))

	// A registry opened on the same directory, as by another process, reads
	// what this one stored.
	other := namespaceregistry.New(dir)
	got, err := other.GetByID(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, created, got)
	list, err := other.List(ctx)
	require.NoError(t, err)
	require.Equal(t, []namespace.Namespace{created}, list)

	named, err := reg.Create(ctx, namespace.CreateInput{Name: "grid", DisplayName: "Power Grid"})
	require.NoError(t, err)
	require.Equal(t, "Power Grid", named.DisplayName)
	require.NotEqual(t, created.ID, named.ID)

	// A restore registers a namespace under the ID that its state records.
	restored, err := reg.Create(ctx, namespace.CreateInput{ID: "a-recorded-id", Name: "intraday"})
	require.NoError(t, err)
	require.Equal(t, "a-recorded-id", restored.ID)
	_, err = reg.Create(ctx, namespace.CreateInput{ID: "a-recorded-id", Name: "billing"})
	require.ErrorIs(t, err, namespace.ErrNameTaken)
}

func TestCreateRefusesBrokenRules(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	reg := namespaceregistry.New(dir)

	for _, name := range []string{"", "-ops", "a.b", strings.Repeat("a", 65), "con", "LPT1", "default", "Default"} {
		_, err := reg.Create(ctx, namespace.CreateInput{Name: name})
		require.ErrorIs(t, err, namespace.ErrInvalidName, name)
	}
	_, err := reg.Create(ctx, namespace.CreateInput{Name: "weather", DisplayName: strings.Repeat("a", 201)})
	require.ErrorIs(t, err, namespace.ErrInvalidDisplayName)

	list, err := reg.List(ctx)
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestNamesAreUniqueWithoutRegardToCase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	reg := namespaceregistry.New(t.TempDir())

	created, err := reg.Create(ctx, namespace.CreateInput{Name: "Weather"})
	require.NoError(t, err)
	for _, name := range []string{"Weather", "weather", "WEATHER"} {
		_, err := reg.Create(ctx, namespace.CreateInput{Name: name})
		require.ErrorIs(t, err, namespace.ErrNameTaken, name)
	}

	got, err := reg.Get(ctx, "wEATHER")
	require.NoError(t, err)
	require.Equal(t, created, got, "a lookup in another case resolves to the stored spelling")

	list, err := reg.List(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
}

func TestNotFound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	reg := namespaceregistry.New(t.TempDir())

	_, err := reg.Get(ctx, "weather")
	require.ErrorIs(t, err, namespace.ErrNotFound)
	_, err = reg.GetByID(ctx, uuid.NewString())
	require.ErrorIs(t, err, namespace.ErrNotFound)
	_, err = reg.SetDisplayName(ctx, uuid.NewString(), "Weather")
	require.ErrorIs(t, err, namespace.ErrNotFound)
	_, err = reg.SetDeleting(ctx, uuid.NewString(), true)
	require.ErrorIs(t, err, namespace.ErrNotFound)
	require.ErrorIs(t, reg.Delete(ctx, uuid.NewString()), namespace.ErrNotFound)
}

func TestListOrdersByName(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	reg := namespaceregistry.New(t.TempDir())

	for _, name := range []string{"b", "C", "a"} {
		_, err := reg.Create(ctx, namespace.CreateInput{Name: name})
		require.NoError(t, err)
	}
	list, err := reg.List(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b", "C"}, names(list))
}

func TestSetDisplayName(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	reg := namespaceregistry.New(dir)
	created, err := reg.Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)

	displayName := strings.Repeat("天", 200)
	changed, err := reg.SetDisplayName(ctx, created.ID, displayName)
	require.NoError(t, err)
	want := created
	want.DisplayName = displayName
	require.Equal(t, want, changed, "only the display name changes")
	got, err := namespaceregistry.New(dir).GetByID(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, want, got)

	_, err = reg.SetDisplayName(ctx, created.ID, strings.Repeat("a", 201))
	require.ErrorIs(t, err, namespace.ErrInvalidDisplayName)

	restored, err := reg.SetDisplayName(ctx, created.ID, "")
	require.NoError(t, err)
	require.Equal(t, "weather", restored.DisplayName)
}

func TestSetDeleting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	reg := namespaceregistry.New(dir)
	other := namespaceregistry.New(dir)
	created, err := reg.Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)

	marked, err := reg.SetDeleting(ctx, created.ID, true)
	require.NoError(t, err)
	require.True(t, marked.Deleting)
	require.NotEmpty(t, marked.DeleteMark)
	got, err := other.Get(ctx, "weather")
	require.NoError(t, err)
	require.True(t, got.Deleting)
	require.Equal(t, marked.DeleteMark, got.DeleteMark)

	// A release recorded for one mark must not count for the next.
	again, err := other.SetDeleting(ctx, created.ID, true)
	require.NoError(t, err)
	require.NotEqual(t, marked.DeleteMark, again.DeleteMark)

	unmarked, err := other.SetDeleting(ctx, created.ID, false)
	require.NoError(t, err)
	require.False(t, unmarked.Deleting)
	require.Empty(t, unmarked.DeleteMark)
	got, err = reg.Get(ctx, "weather")
	require.NoError(t, err)
	require.False(t, got.Deleting)
}

func TestDelete(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	reg := namespaceregistry.New(t.TempDir())
	created, err := reg.Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)

	require.NoError(t, reg.Delete(ctx, created.ID))
	_, err = reg.GetByID(ctx, created.ID)
	require.ErrorIs(t, err, namespace.ErrNotFound)

	again, err := reg.Create(ctx, namespace.CreateInput{Name: "Weather"})
	require.NoError(t, err)
	require.NotEqual(t, created.ID, again.ID, "a namespace created again under a deleted one's name gets a new ID")
}

func TestDefaultNamespace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	reg := namespaceregistry.New(dir)

	def, err := reg.EnsureDefault(ctx)
	require.NoError(t, err)
	require.NoError(t, uuid.Validate(def.ID))
	require.Equal(t, namespace.DefaultName, def.Name)
	require.Equal(t, namespace.DefaultName, def.DisplayName)

	again, err := namespaceregistry.New(dir).EnsureDefault(ctx)
	require.NoError(t, err)
	require.Equal(t, def, again, "the default namespace is registered once")

	_, err = reg.Create(ctx, namespace.CreateInput{Name: "DEFAULT"})
	require.ErrorIs(t, err, namespace.ErrInvalidName)
	_, err = reg.SetDeleting(ctx, def.ID, true)
	require.ErrorIs(t, err, namespace.ErrDefaultNamespace)
	require.ErrorIs(t, reg.Delete(ctx, def.ID), namespace.ErrDefaultNamespace)

	renamed, err := reg.SetDisplayName(ctx, def.ID, "Main")
	require.NoError(t, err)
	require.Equal(t, "Main", renamed.DisplayName)
}

// A namespace's slot seed is fixed when it is registered, so a restart or a
// host that mounts the data directory under another path reads the same one.
func TestSlotSeed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dataDir := t.TempDir()
	reg := namespaceregistry.New(dataDir)

	def, err := reg.EnsureDefault(ctx)
	require.NoError(t, err)
	require.Equal(t, dataDir, def.SlotSeed)
	migrated, err := reg.Create(ctx, namespace.CreateInput{Name: "billing", MigratedFrom: "billing"})
	require.NoError(t, err)
	require.Equal(t, dataDir, migrated.SlotSeed)
	created, err := reg.Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	require.Equal(t, created.ID, created.SlotSeed)

	elsewhere := namespaceregistry.New(dataDir + string(filepath.Separator))
	again, err := elsewhere.EnsureDefault(ctx)
	require.NoError(t, err)
	require.Equal(t, def, again)
	list, err := elsewhere.List(ctx)
	require.NoError(t, err)
	require.Equal(t, []namespace.Namespace{migrated, def, created}, list)
}

// v2 hashed paths.data_dir as configured, so the seed keeps that spelling:
// it is neither cleaned nor resolved through a link.
func TestSlotSeedKeepsSpelling(t *testing.T) {
	t.Parallel()

	for name, spell := range map[string]func(t *testing.T, dataDir string) string{
		"TrailingSeparator": func(_ *testing.T, dataDir string) string {
			return dataDir + string(filepath.Separator)
		},
		"Link": func(t *testing.T, dataDir string) string {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(dataDir, link); err != nil {
				t.Skipf("symlinks are unavailable: %v", err)
			}
			return link
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spelled := spell(t, t.TempDir())
			reg := namespaceregistry.New(spelled)

			def, err := reg.EnsureDefault(t.Context())
			require.NoError(t, err)
			require.Equal(t, spelled, def.SlotSeed)
			migrated, err := reg.Create(t.Context(), namespace.CreateInput{Name: "billing", MigratedFrom: "billing"})
			require.NoError(t, err)
			require.Equal(t, spelled, migrated.SlotSeed)
		})
	}
}

// Writers in separate registries stand for separate processes, which only the
// file lock serializes.
func TestConcurrentWriters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	const writers = 16

	t.Run("NoWriteIsLost", func(t *testing.T) {
		var wg sync.WaitGroup
		errs := make([]error, writers)
		for i := range writers {
			wg.Go(func() {
				_, errs[i] = namespaceregistry.New(dir).Create(ctx, namespace.CreateInput{Name: fmt.Sprintf("p%02d", i)})
			})
		}
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err)
		}
		list, err := namespaceregistry.New(dir).List(ctx)
		require.NoError(t, err)
		require.Len(t, list, writers)
	})

	t.Run("OneNameWinsAcrossCases", func(t *testing.T) {
		var wg sync.WaitGroup
		errs := make([]error, writers)
		for i := range writers {
			// Alternate the case of each letter, so every writer spells it
			// differently.
			name := []byte("shared")
			for j := range name {
				if i>>j&1 == 1 {
					name[j] -= 'a' - 'A'
				}
			}
			wg.Go(func() {
				_, errs[i] = namespaceregistry.New(dir).Create(ctx, namespace.CreateInput{Name: string(name)})
			})
		}
		wg.Wait()
		created := 0
		for _, err := range errs {
			if err == nil {
				created++
				continue
			}
			require.ErrorIs(t, err, namespace.ErrNameTaken)
		}
		require.Equal(t, 1, created)
	})
}

// A file this version cannot read is reported and never written over.
func TestUnreadableFileIsKept(t *testing.T) {
	t.Parallel()

	for name, content := range map[string]string{
		"NewerSchema": `{"schema_version": 3, "namespaces": []}`,
		"Corrupt":     `{"schema_version": 1, "namespaces": [`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dir := t.TempDir()
			path := filepath.Join(dir, "namespaces.json")
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			reg := namespaceregistry.New(dir)

			_, err := reg.List(ctx)
			require.Error(t, err)
			_, err = reg.Create(ctx, namespace.CreateInput{Name: "weather"})
			require.Error(t, err)
			_, err = reg.EnsureDefault(ctx)
			require.Error(t, err)

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, content, string(data))
		})
	}
}

func names(namespaces []namespace.Namespace) []string {
	out := make([]string, len(namespaces))
	for i, p := range namespaces {
		out[i] = p.Name
	}
	return out
}

// A registry that a release with projects wrote, under the key projects,
// keeps its namespaces.
func TestLegacyRegistryKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	content := `{"schema_version":2,"projects":[{"id":"` + uuid.NewString() +
		`","name":"weather","display_name":"Weather","created_at":"2026-01-02T03:04:05Z","slot_seed":"s"}]}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "namespaces.json"), []byte(content), 0o600))

	namespaces, err := namespaceregistry.New(dir).List(t.Context())
	require.NoError(t, err)
	require.Len(t, namespaces, 1)
	require.Equal(t, "weather", namespaces[0].Name)
	require.Equal(t, "Weather", namespaces[0].DisplayName)
}
