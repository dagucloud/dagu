// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"

	// Registers the chat executor that the test workflow uses.
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin"
)

func TestDAGRepositoryPreservesLegacyFlags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, "data")
	flagsDir := filepath.Join(dataDir, "suspend")
	legacyDir := filepath.Join(homeDir, "suspend")

	require.NoError(t, os.MkdirAll(legacyDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "alpha.suspend"), []byte{}, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "beta.suspend"), []byte{}, 0o600))

	repo, err := persisfile.NewDAGRepository(
		suspendFlagsTestConfig(homeDir, dataDir, flagsDir, legacyDir),
		persisfile.WithDAGSkipExamples(true),
	)
	require.NoError(t, err)

	for _, id := range []string{"alpha", "beta"} {
		suspended, err := repo.IsSuspended(ctx, id)
		require.NoError(t, err)
		assert.True(t, suspended, "expected %q to stay suspended before scheduler startup", id)
	}
	assert.FileExists(t, filepath.Join(legacyDir, "alpha.suspend"))
	assert.NoFileExists(t, filepath.Join(flagsDir, "alpha.suspend"))

	// A flag written after construction must be visible without restarting.
	require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "gamma.suspend"), nil, 0o600))
	suspended, err := repo.IsSuspended(ctx, "gamma")
	require.NoError(t, err)
	assert.True(t, suspended)
	require.NoError(t, repo.SetSuspended(ctx, "gamma", false))
	assert.NoFileExists(t, filepath.Join(legacyDir, "gamma.suspend"))
}

func TestDAGRepositoryCopiesLegacyFlags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, "data")
	flagsDir := filepath.Join(dataDir, "suspend")
	legacyDir := filepath.Join(homeDir, "suspend")

	require.NoError(t, os.MkdirAll(legacyDir, 0o750))
	require.NoError(t, os.MkdirAll(flagsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "alpha.suspend"), []byte{}, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(flagsDir, "alpha.suspend"), []byte("existing"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "beta.suspend"), []byte{}, 0o600))

	repo, err := persisfile.NewDAGRepository(
		suspendFlagsTestConfig(homeDir, dataDir, flagsDir, legacyDir),
		persisfile.WithDAGSkipExamples(true),
	)
	require.NoError(t, err)

	for _, id := range []string{"alpha", "beta"} {
		suspended, err := repo.IsSuspended(ctx, id)
		require.NoError(t, err)
		assert.True(t, suspended)
	}
	require.NoError(t, repo.MigrateSuspensionState(ctx))
	require.NoError(t, repo.MigrateSuspensionState(ctx))
	for _, id := range []string{"alpha", "beta"} {
		assert.FileExists(t, filepath.Join(legacyDir, id+".suspend"))
		assert.FileExists(t, filepath.Join(flagsDir, id+".suspend"))
	}
	contents, err := os.ReadFile(filepath.Join(flagsDir, "alpha.suspend"))
	require.NoError(t, err)
	assert.Equal(t, "existing", string(contents))

	require.NoError(t, repo.SetSuspended(ctx, "alpha", false))
	require.NoError(t, repo.SetSuspended(ctx, "beta", true))
	assert.NoFileExists(t, filepath.Join(legacyDir, "alpha.suspend"))
	assert.NoFileExists(t, filepath.Join(legacyDir, "beta.suspend"))
	require.NoError(t, repo.MigrateSuspensionState(ctx))
	suspended, err := repo.IsSuspended(ctx, "alpha")
	require.NoError(t, err)
	assert.False(t, suspended)
	suspended, err = repo.IsSuspended(ctx, "beta")
	require.NoError(t, err)
	assert.True(t, suspended)
}

func TestNewDAGRepositoryWithoutLegacySuspendFlags(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, "data")
	flagsDir := filepath.Join(dataDir, "suspend")

	repo, err := persisfile.NewDAGRepository(
		suspendFlagsTestConfig(homeDir, dataDir, flagsDir, filepath.Join(homeDir, "suspend")),
		persisfile.WithDAGSkipExamples(true),
	)
	require.NoError(t, err)

	require.NoError(t, repo.MigrateSuspensionState(context.Background()))
	suspended, err := repo.IsSuspended(context.Background(), "alpha")
	require.NoError(t, err)
	assert.False(t, suspended)
}

// Flags written under earlier normalization rules are renamed on migration
// so DAGs whose file stem starts with a reserved device name followed by two
// or more dots stay suspended across upgrades.
func TestMigrationRenamesStaleSuspendFlags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, "data")
	flagsDir := filepath.Join(dataDir, "suspend")

	require.NoError(t, os.MkdirAll(flagsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(flagsDir, "con.foo.txt.suspend"), []byte{}, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(flagsDir, "aux.tar.gz.suspend"), []byte{}, 0o600))

	repo, err := persisfile.NewDAGRepository(
		suspendFlagsTestConfig(homeDir, dataDir, flagsDir, ""),
		persisfile.WithDAGSkipExamples(true),
	)
	require.NoError(t, err)

	for range 2 {
		require.NoError(t, repo.MigrateSuspensionState(ctx))
		assert.FileExists(t, filepath.Join(flagsDir, "-.foo.txt.suspend"))
		assert.FileExists(t, filepath.Join(flagsDir, "-.tar.gz.suspend"))
		assert.NoFileExists(t, filepath.Join(flagsDir, "con.foo.txt.suspend"))
		assert.NoFileExists(t, filepath.Join(flagsDir, "aux.tar.gz.suspend"))
	}
	for _, id := range []string{"con.foo.txt", "aux.tar.gz"} {
		suspended, err := repo.IsSuspended(ctx, id)
		require.NoError(t, err)
		assert.True(t, suspended, "expected %q to stay suspended after migration", id)
	}
}

func TestMigrationMergesStaleAndCurrentSuspendFlags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, "data")
	flagsDir := filepath.Join(dataDir, "suspend")

	require.NoError(t, os.MkdirAll(flagsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(flagsDir, "con.foo.txt.suspend"), []byte{}, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(flagsDir, "-.foo.txt.suspend"), []byte("existing"), 0o600))

	repo, err := persisfile.NewDAGRepository(
		suspendFlagsTestConfig(homeDir, dataDir, flagsDir, ""),
		persisfile.WithDAGSkipExamples(true),
	)
	require.NoError(t, err)

	require.NoError(t, repo.MigrateSuspensionState(ctx))
	assert.NoFileExists(t, filepath.Join(flagsDir, "con.foo.txt.suspend"))
	contents, err := os.ReadFile(filepath.Join(flagsDir, "-.foo.txt.suspend"))
	require.NoError(t, err)
	assert.Equal(t, "existing", string(contents))
}

// A stale-named legacy flag is renamed in place so resuming the DAG removes
// it and a later scheduler start does not suspend the DAG again.
func TestMigrationRenamesLegacyFlagAndKeepsResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, "data")
	flagsDir := filepath.Join(dataDir, "suspend")
	legacyDir := filepath.Join(homeDir, "suspend")

	require.NoError(t, os.MkdirAll(legacyDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "con.foo.txt.suspend"), []byte{}, 0o600))

	repo, err := persisfile.NewDAGRepository(
		suspendFlagsTestConfig(homeDir, dataDir, flagsDir, legacyDir),
		persisfile.WithDAGSkipExamples(true),
	)
	require.NoError(t, err)

	require.NoError(t, repo.MigrateSuspensionState(ctx))
	assert.FileExists(t, filepath.Join(flagsDir, "-.foo.txt.suspend"))
	assert.FileExists(t, filepath.Join(legacyDir, "-.foo.txt.suspend"))
	assert.NoFileExists(t, filepath.Join(legacyDir, "con.foo.txt.suspend"))
	suspended, err := repo.IsSuspended(ctx, "con.foo.txt")
	require.NoError(t, err)
	assert.True(t, suspended)

	require.NoError(t, repo.SetSuspended(ctx, "con.foo.txt", false))
	assert.NoFileExists(t, filepath.Join(flagsDir, "-.foo.txt.suspend"))
	assert.NoFileExists(t, filepath.Join(legacyDir, "-.foo.txt.suspend"))

	require.NoError(t, repo.MigrateSuspensionState(ctx))
	suspended, err = repo.IsSuspended(ctx, "con.foo.txt")
	require.NoError(t, err)
	assert.False(t, suspended, "resumed DAG must stay resumed across scheduler restarts")
}

// The index is kept under the data directory so a read-only DAGs directory
// still gets a persisted index. An index left in the DAGs directory by an
// earlier version is removed.
func TestDAGIndexUnderDataDir(t *testing.T) {
	t.Parallel()
	cfg, legacyIndex := newDAGIndexTestConfig(t)

	repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
	require.NoError(t, err)
	assert.NoFileExists(t, legacyIndex)
	assertListUsesDataDirIndex(t, repo, cfg.Paths.DataDir)
	assert.NoFileExists(t, legacyIndex)
}

// A read-only DAGs directory keeps its legacy index, which is neither an error
// nor read back; listing still persists the index under the data directory.
func TestDAGIndexReadOnlyDAGsDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not prevent file removal on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	t.Parallel()
	cfg, legacyIndex := newDAGIndexTestConfig(t)
	require.NoError(t, os.Chmod(cfg.Paths.DAGsDir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(cfg.Paths.DAGsDir, 0o750) })

	repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
	require.NoError(t, err)
	assert.FileExists(t, legacyIndex)
	assertListUsesDataDirIndex(t, repo, cfg.Paths.DataDir)
}

// newDAGIndexTestConfig returns a config whose DAGs directory holds one DAG
// and a corrupt index left by an earlier version at the returned path.
func newDAGIndexTestConfig(t *testing.T) (*config.Config, string) {
	t.Helper()
	home := t.TempDir()
	data := filepath.Join(home, "data")
	cfg := suspendFlagsTestConfig(home, data, filepath.Join(data, "suspend"), "")
	legacyIndex := filepath.Join(cfg.Paths.DAGsDir, ".dag.index")
	require.NoError(t, os.MkdirAll(cfg.Paths.DAGsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.DAGsDir, "alpha.yaml"), []byte("steps: []\n"), 0o600))
	require.NoError(t, os.WriteFile(legacyIndex, []byte("stale"), 0o600))
	return cfg, legacyIndex
}

func assertListUsesDataDirIndex(t *testing.T, repo *persis.DAGRepository, dataDir string) {
	t.Helper()
	result, _, err := repo.List(context.Background(), persis.DAGListOptions{})
	require.NoError(t, err)
	assert.Equal(t, 1, result.TotalCount)
	indexes, err := filepath.Glob(filepath.Join(dataDir, "cache", "dag-index", "*.index"))
	require.NoError(t, err)
	assert.Len(t, indexes, 1)
}

// With namespaces on, the default namespace's repository neither lists nor
// finds by path a DAG in paths.namespaces_dir or paths.alt_dags_dir nested in
// paths.dags_dir. With namespaces off, it reaches them as v2 does.
func TestDAGRepositorySkipsNestedRoots(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		namespaces bool
		want       []string
	}{
		{name: "Off", namespaces: false, want: []string{"alpha", "beta", "gamma"}},
		{name: "On", namespaces: true, want: []string{"alpha"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			data := filepath.Join(home, "data")
			cfg := suspendFlagsTestConfig(home, data, filepath.Join(data, "suspend"), "")
			cfg.NamespacesEnabled = tc.namespaces
			cfg.DAGDiscovery.Recursive = true
			cfg.Paths.NamespacesDir = filepath.Join(cfg.Paths.DAGsDir, "namespaces")
			cfg.Paths.AltDAGsDir = filepath.Join(cfg.Paths.DAGsDir, "library")
			for _, file := range []string{
				filepath.Join(cfg.Paths.DAGsDir, "alpha.yaml"),
				filepath.Join(cfg.Paths.NamespacesDir, "weather", "beta.yaml"),
				filepath.Join(cfg.Paths.AltDAGsDir, "gamma.yaml"),
			} {
				require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o750))
				require.NoError(t, os.WriteFile(file, []byte("steps: []\n"), 0o600))
			}

			repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
			require.NoError(t, err)
			result, _, err := repo.List(context.Background(), persis.DAGListOptions{})
			require.NoError(t, err)
			var names []string
			for _, dag := range result.Items {
				names = append(names, dag.Name)
			}
			assert.ElementsMatch(t, tc.want, names)

			nestedFile := filepath.Join(cfg.Paths.NamespacesDir, "weather", "beta.yaml")
			for _, path := range []string{"namespaces/weather/beta", nestedFile} {
				_, err := repo.GetMetadata(context.Background(), path)
				if tc.namespaces {
					assert.ErrorIs(t, err, os.ErrNotExist, "path %s", path)
				} else {
					assert.NoError(t, err, "path %s", path)
				}
			}
			_, err = repo.GetMetadata(context.Background(), "alpha")
			assert.NoError(t, err)

			t.Run("SymlinkIntoNestedRoot", func(t *testing.T) {
				alias := filepath.Join(cfg.Paths.DAGsDir, "alias.yaml")
				if err := os.Symlink(nestedFile, alias); err != nil {
					t.Skipf("symlinks are unavailable: %v", err)
				}
				_, err := repo.GetMetadata(context.Background(), "./alias.yaml")
				if tc.namespaces {
					assert.ErrorIs(t, err, os.ErrNotExist)
				} else {
					assert.NoError(t, err)
				}
			})
		})
	}
}

// A renamed DAG is suspended since the same time, or active, as it was under
// its old name, whatever flag an earlier DAG left under the new one.
func TestRenameKeepsSuspension(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, "data")
	flagsDir := filepath.Join(dataDir, "suspend")
	legacyDir := filepath.Join(homeDir, "suspend")
	require.NoError(t, os.MkdirAll(legacyDir, 0o750))
	repo, err := persisfile.NewDAGRepository(
		suspendFlagsTestConfig(homeDir, dataDir, flagsDir, legacyDir),
		persisfile.WithDAGSkipExamples(true),
	)
	require.NoError(t, err)
	since := func(id string) (time.Time, bool) {
		t.Helper()
		from, suspended, err := repo.SuspendedSince(ctx, id)
		require.NoError(t, err)
		return from, suspended
	}

	require.NoError(t, repo.Create(ctx, "report", []byte("steps: []\n")))
	require.NoError(t, repo.SetSuspended(ctx, "report", true))
	began, _ := since("report")
	require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "nightly.suspend"), nil, 0o600))

	require.NoError(t, repo.Rename(ctx, "report.yaml", "nightly.yaml"))
	got, suspended := since("nightly")
	assert.True(t, suspended)
	assert.True(t, began.Equal(got), "%s is not %s", got, began)
	// Runs queued or retried under the old name stay held.
	_, suspended = since("report")
	assert.True(t, suspended)

	require.NoError(t, repo.SetSuspended(ctx, "nightly", false))
	require.NoError(t, repo.Rename(ctx, "nightly", "report"))
	_, suspended = since("report")
	assert.False(t, suspended, "an active DAG takes no flag left under its new name")
}

// A rename that fails leaves the suspensions of both names as they were.
func TestFailedRenameKeepsSuspensions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not prevent a rename on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	t.Parallel()
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, "data")
	cfg := suspendFlagsTestConfig(homeDir, dataDir, filepath.Join(dataDir, "suspend"), "")
	repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
	require.NoError(t, err)
	for _, name := range []string{"report", "active"} {
		require.NoError(t, repo.Create(ctx, name, []byte("steps: []\n")))
	}
	require.NoError(t, repo.SetSuspended(ctx, "report", true))
	require.NoError(t, repo.SetSuspended(ctx, "leftover", true))
	leftSince, _, err := repo.SuspendedSince(ctx, "leftover")
	require.NoError(t, err)
	require.NoError(t, os.Chmod(cfg.Paths.DAGsDir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(cfg.Paths.DAGsDir, 0o750) })

	require.Error(t, repo.Rename(ctx, "report", "nightly"))
	_, suspended, err := repo.SuspendedSince(ctx, "nightly")
	require.NoError(t, err)
	assert.False(t, suspended)

	require.Error(t, repo.Rename(ctx, "active", "leftover"))
	since, suspended, err := repo.SuspendedSince(ctx, "leftover")
	require.NoError(t, err)
	assert.True(t, suspended)
	assert.True(t, leftSince.Equal(since), "%s is not %s", since, leftSince)
}

func suspendFlagsTestConfig(homeDir, dataDir, flagsDir, legacyDir string) *config.Config {
	cfg := &config.Config{}
	cfg.Paths.DAGsDir = filepath.Join(homeDir, "dags")
	cfg.Paths.DataDir = dataDir
	cfg.Paths.SuspendFlagsDir = flagsDir
	cfg.Paths.SuspendFlagsDirLegacy = legacyDir
	return cfg
}

func TestLegacyFlagsInListings(t *testing.T) {
	t.Parallel()
	repo, cfg := newLegacyFlagsRepository(t)
	ctx := context.Background()
	require.NoError(t, repo.Create(ctx, "alpha", []byte("steps: []\n")))
	for _, suspended := range []bool{true, false, true} {
		flag := filepath.Join(cfg.Paths.SuspendFlagsDirLegacy, "alpha.suspend")
		if suspended {
			require.NoError(t, os.WriteFile(flag, nil, 0o600))
		} else {
			require.NoError(t, os.Remove(flag))
		}
		result, _, err := repo.List(ctx, persis.DAGListOptions{})
		require.NoError(t, err)
		require.Len(t, result.Items, 1)
		assert.Equal(t, suspended, result.Items[0].Suspended)
	}
}

func TestSuspendChangesSerializeWithMigration(t *testing.T) {
	t.Parallel()
	repo, cfg := newLegacyFlagsRepository(t)
	other, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.SuspendFlagsDirLegacy, "alpha.suspend"), nil, 0o600))

	// Hold the same lock from an independent handle to exercise cancellation
	// while another process owns suspension mutations.
	require.NoError(t, os.MkdirAll(cfg.Paths.SuspendFlagsDir, 0o750))
	lock := flock.New(filepath.Join(cfg.Paths.SuspendFlagsDir, ".suspend.lock"))
	require.NoError(t, lock.Lock())
	t.Cleanup(func() { _ = lock.Unlock() })
	for _, operation := range []func(context.Context) error{
		repo.MigrateSuspensionState,
		func(ctx context.Context) error { return other.SetSuspended(ctx, "alpha", false) },
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		err := operation(ctx)
		cancel()
		require.ErrorIs(t, err, context.DeadlineExceeded)
	}
	require.NoError(t, lock.Unlock())

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Go(func() { errs <- repo.MigrateSuspensionState(context.Background()) })
	wg.Go(func() { errs <- other.SetSuspended(context.Background(), "alpha", false) })
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.NoError(t, repo.MigrateSuspensionState(context.Background()))
	suspended, err := repo.IsSuspended(context.Background(), "alpha")
	require.NoError(t, err)
	assert.False(t, suspended)
}

func TestSuspendWriteFailurePreservesLegacy(t *testing.T) {
	t.Parallel()
	repo, cfg := newLegacyFlagsRepository(t)
	flag := filepath.Join(cfg.Paths.SuspendFlagsDirLegacy, "alpha.suspend")
	require.NoError(t, os.WriteFile(flag, nil, 0o600))
	require.NoError(t, os.WriteFile(cfg.Paths.SuspendFlagsDir, nil, 0o600))
	require.Error(t, repo.MigrateSuspensionState(context.Background()))
	require.Error(t, repo.SetSuspended(context.Background(), "alpha", true))
	assert.FileExists(t, flag)
}

func TestSuspendCleanupFailure(t *testing.T) {
	t.Parallel()
	repo, cfg := newLegacyFlagsRepository(t)
	flag := filepath.Join(cfg.Paths.SuspendFlagsDirLegacy, "alpha.suspend")
	// A nonempty directory cannot be deleted on any supported platform.
	require.NoError(t, os.MkdirAll(flag, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(flag, "child"), nil, 0o600))
	for _, suspended := range []bool{true, false} {
		require.Error(t, repo.SetSuspended(context.Background(), "alpha", suspended))
		actual, err := repo.IsSuspended(context.Background(), "alpha")
		require.NoError(t, err)
		assert.True(t, actual)
	}
}

func TestMigrationIgnoresUnrelatedFiles(t *testing.T) {
	t.Parallel()
	repo, cfg := newLegacyFlagsRepository(t)
	legacy := cfg.Paths.SuspendFlagsDirLegacy
	require.NoError(t, os.WriteFile(filepath.Join(legacy, "notes.txt"), []byte("keep"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(legacy, "nested.suspend"), 0o750))
	require.NoError(t, repo.MigrateSuspensionState(context.Background()))
	contents, err := os.ReadFile(filepath.Join(legacy, "notes.txt"))
	require.NoError(t, err)
	assert.Equal(t, "keep", string(contents))
	assert.DirExists(t, filepath.Join(legacy, "nested.suspend"))
	assert.NoDirExists(t, filepath.Join(cfg.Paths.SuspendFlagsDir, "nested.suspend"))
}

func TestSuspendFlagsSameDirectory(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	flags := filepath.Join(home, "suspend")
	cfg := suspendFlagsTestConfig(home, home, flags, flags)
	repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
	require.NoError(t, err)
	for _, suspended := range []bool{true, false} {
		require.NoError(t, repo.SetSuspended(context.Background(), "alpha", suspended))
		require.NoError(t, repo.MigrateSuspensionState(context.Background()))
		actual, err := repo.IsSuspended(context.Background(), "alpha")
		require.NoError(t, err)
		assert.Equal(t, suspended, actual)
	}
}

func TestLegacyReadError(t *testing.T) {
	t.Parallel()
	repo, cfg := newLegacyFlagsRepository(t)
	require.NoError(t, os.Remove(cfg.Paths.SuspendFlagsDirLegacy))
	require.NoError(t, os.WriteFile(cfg.Paths.SuspendFlagsDirLegacy, nil, 0o600))
	_, err := repo.IsSuspended(context.Background(), "alpha")
	require.Error(t, err)
	_, _, err = repo.List(context.Background(), persis.DAGListOptions{})
	require.Error(t, err)
	require.Error(t, repo.MigrateSuspensionState(context.Background()))
	assert.False(t, errors.Is(err, os.ErrNotExist))
}

func TestExplicitFlagsIgnoreLegacy(t *testing.T) {
	t.Parallel()
	_, cfg := newLegacyFlagsRepository(t)
	legacyFlag := filepath.Join(cfg.Paths.SuspendFlagsDirLegacy, "alpha.suspend")
	require.NoError(t, os.WriteFile(legacyFlag, nil, 0o600))
	cfg.Paths.SuspendFlagsDirLegacy = ""
	repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
	require.NoError(t, err)
	ctx := context.Background()
	require.NoError(t, repo.MigrateSuspensionState(ctx))
	suspended, err := repo.IsSuspended(ctx, "alpha")
	require.NoError(t, err)
	assert.False(t, suspended)
	require.NoError(t, repo.SetSuspended(ctx, "alpha", true))
	require.NoError(t, repo.SetSuspended(ctx, "alpha", false))
	assert.FileExists(t, legacyFlag)
}

func newLegacyFlagsRepository(t *testing.T) (*persis.DAGRepository, *config.Config) {
	t.Helper()
	home := t.TempDir()
	data := filepath.Join(home, "data")
	cfg := suspendFlagsTestConfig(home, data, filepath.Join(data, "suspend"), filepath.Join(home, "suspend"))
	require.NoError(t, os.MkdirAll(data, 0o750))
	require.NoError(t, os.MkdirAll(cfg.Paths.SuspendFlagsDirLegacy, 0o750))
	repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
	require.NoError(t, err)
	return repo, cfg
}

// TestDAGChangeMarkerPathMatchesStore verifies the path readers poll is the
// file the DAG store bumps for the same configuration.
func TestDAGChangeMarkerPathMatchesStore(t *testing.T) {
	t.Parallel()
	cfg, _ := newDAGIndexTestConfig(t)
	repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
	require.NoError(t, err)

	markerPath := defaultDAGChangeMarkerPath(t, cfg)
	require.NotEmpty(t, markerPath)
	assert.Equal(t, filepath.Join(cfg.Paths.DataDir, "cache", "dag-index"), filepath.Dir(markerPath))
	require.NoFileExists(t, markerPath)

	require.NoError(t, repo.Create(context.Background(), "beta", []byte("steps:\n  - name: s\n    command: echo hi\n")))
	assert.FileExists(t, markerPath)

	cfg.Paths.DataDir = ""
	assert.Empty(t, defaultDAGChangeMarkerPath(t, cfg), "no data directory, no marker")
}

// defaultDAGChangeMarkerPath returns the change marker that readers of the
// default namespace's DAGs poll.
func defaultDAGChangeMarkerPath(t *testing.T, cfg *config.Config) string {
	t.Helper()
	settings, err := persisfile.NewNamespaceSettings(cfg, persisfile.NewServerStores(cfg), namespace.DefaultName)
	require.NoError(t, err)
	return settings.DAGChangeMarkerPath()
}

// A suspend flag holds when the suspension began, and suspending again keeps
// it. A flag written before flags held a time began when it was written.
func TestDAGRepositoryKeepsWhenASuspensionBegan(t *testing.T) {
	t.Parallel()
	repo, cfg := newLegacyFlagsRepository(t)
	ctx := t.Context()

	_, suspended, err := repo.SuspendedSince(ctx, "alpha")
	require.NoError(t, err)
	assert.False(t, suspended)

	before := time.Now()
	require.NoError(t, repo.SetSuspended(ctx, "alpha", true))
	since, suspended, err := repo.SuspendedSince(ctx, "alpha")
	require.NoError(t, err)
	require.True(t, suspended)
	assert.WithinDuration(t, before, since, time.Minute)

	require.NoError(t, repo.SetSuspended(ctx, "alpha", true))
	again, _, err := repo.SuspendedSince(ctx, "alpha")
	require.NoError(t, err)
	assert.True(t, since.Equal(again), "suspending again moved the start to %s", again)

	written := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	flag := filepath.Join(cfg.Paths.SuspendFlagsDir, "beta.suspend")
	require.NoError(t, os.WriteFile(flag, nil, 0o600))
	require.NoError(t, os.Chtimes(flag, written, written))
	since, suspended, err = repo.SuspendedSince(ctx, "beta")
	require.NoError(t, err)
	require.True(t, suspended)
	assert.True(t, written.Equal(since), "an empty flag began at %s", since)
}

// A suspension that began under a legacy flag keeps its start when the flag
// is copied to primary storage or promoted by suspending again, which
// removes the legacy flag.
func TestDAGRepositoryKeepsALegacySuspensionStart(t *testing.T) {
	t.Parallel()
	written := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	for name, migrate := range map[string]bool{"copied": true, "promoted": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo, cfg := newLegacyFlagsRepository(t)
			ctx := t.Context()
			flag := filepath.Join(cfg.Paths.SuspendFlagsDirLegacy, "alpha.suspend")
			require.NoError(t, os.WriteFile(flag, nil, 0o600))
			require.NoError(t, os.Chtimes(flag, written, written))
			if migrate {
				require.NoError(t, repo.MigrateSuspensionState(ctx))
			}

			require.NoError(t, repo.SetSuspended(ctx, "alpha", true))
			require.NoFileExists(t, flag)
			since, suspended, err := repo.SuspendedSince(ctx, "alpha")
			require.NoError(t, err)
			require.True(t, suspended)
			assert.True(t, written.Equal(since), "began at %s", since)
		})
	}
}

// A definition that has no file still finds the skills directory of the DAGs
// directory. The loaded step keeps the skill.
func TestDAGRepositoryLoadSpecFindsSkills(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, "data")
	flagsDir := filepath.Join(dataDir, "suspend")
	legacyDir := filepath.Join(homeDir, "suspend")
	cfg := suspendFlagsTestConfig(homeDir, dataDir, flagsDir, legacyDir)

	skill := filepath.Join(cfg.Paths.DAGsDir, "skills", "support")
	require.NoError(t, os.MkdirAll(skill, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(skill, "SKILL.md"),
		[]byte("---\nname: support\ndescription: Support rules\n---\nBe kind.\n"), 0o600))

	repo, err := persisfile.NewDAGRepository(cfg, persisfile.WithDAGSkipExamples(true))
	require.NoError(t, err)

	source := []byte(`
steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      skills: [support]
      prompt: hi
`)
	dag, err := repo.LoadSpec(ctx, source, "flow", persis.DAGLoadOptions{})
	require.NoError(t, err)
	require.Len(t, dag.Steps[0].LLM.Skills, 1)
	assert.Equal(t, "support", dag.Steps[0].LLM.Skills[0].Name)
	assert.Equal(t, "Support rules", dag.Steps[0].LLM.Skills[0].Description)
}
