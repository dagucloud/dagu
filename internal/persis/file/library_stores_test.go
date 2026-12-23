// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// libraryConfig is namespaceStoresConfig with a library holding etl.yaml.
func libraryConfig(t *testing.T, namespacesOn bool) (*config.Config, string) {
	t.Helper()
	cfg := namespaceStoresConfig(t, namespacesOn)
	cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
	return cfg, writeDAGFile(t, filepath.Join(cfg.Paths.AltDAGsDir, sampleDAG+".yaml"))
}

// With namespaces on, a namespace records the runs, queue items, and DAG state
// of the library DAG etl in its library, so its own DAG etl reads none of
// them. Each namespace's library is in its state directory.
func TestLibraryStoresKeepRunsApart(t *testing.T) {
	ctx := context.Background()
	cfg, libraryDAG := libraryConfig(t, true)
	server := persisfile.NewServerStores(cfg)

	for _, name := range []string{namespace.DefaultName, "weather"} {
		t.Run(name, func(t *testing.T) {
			stores := openNamespace(t, cfg, server, name)
			library, err := stores.RunStores(ctx, libraryDAG)
			require.NoError(t, err)
			require.True(t, library.InLibrary())
			runs, procs := stores.LibraryRuns()
			require.Same(t, library.DAGRunRepository, runs)
			require.Same(t, library.ProcRepository, procs)
			ownDAG := filepath.Join(stores.Paths.DAGsDir, sampleDAG+".yaml")
			own, err := stores.RunStores(ctx, ownDAG)
			require.NoError(t, err)
			require.Same(t, stores, own)
			// A library run that enqueues a namespace DAG records it in the
			// namespace.
			own, err = library.RunStores(ctx, ownDAG)
			require.NoError(t, err)
			require.Same(t, stores, own)
			assert.True(t, library.InLibrary())
			assert.False(t, stores.InLibrary())

			writeRunState(t, library, "library")
			writeRunState(t, stores, "namespace")
			assertRunState(t, readersOf(ctx, library), "library")
			assertRunState(t, readersOf(ctx, stores), "namespace")

			state := filepath.Join(cfg.Paths.DataDir, "namespaces", name, "library")
			assert.Equal(t, state, library.Paths.StateDir)
			assert.Equal(t, filepath.Join(state, "logs"), library.Paths.LogDir)
			for _, dir := range []string{"runs", "state/dag-state", "state/queue"} {
				assert.DirExists(t, filepath.Join(state, filepath.FromSlash(dir)))
			}
		})
	}
}

// With a path set apart, a namespace's library keeps its runs and logs under
// that path in .namespaces/<name>.library/.
func TestLibraryStoresSetApart(t *testing.T) {
	ctx := context.Background()
	cfg, libraryDAG := libraryConfig(t, true)
	cfg.Paths.Explicit = config.ExplicitPaths{LogDir: true, DAGRunsDir: true}
	stores := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
	library, err := stores.RunStores(ctx, libraryDAG)
	require.NoError(t, err)

	writeRun(t, library.DAGRunRepository, ir.DAGRunStatus{Params: "library"})
	assert.DirExists(t, filepath.Join(cfg.Paths.DAGRunsDir, ".namespaces", "weather.library", sampleDAG))
	assert.Equal(t, filepath.Join(cfg.Paths.LogDir, ".namespaces", "weather.library"), library.Paths.LogDir)
}

// A step's DAG state with scope dag is the library's when the step's DAG is
// a library DAG, and with scope root_dag when the root run's DAG is. Global
// state is the namespace's whichever DAG writes it.
func TestLibraryStoresStateFor(t *testing.T) {
	ctx := context.Background()
	cfg, libraryDAG := libraryConfig(t, true)
	stores := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
	namespaceDAG := writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, sampleDAG+".yaml"))
	library, err := stores.RunStores(ctx, libraryDAG)
	require.NoError(t, err)

	for _, tc := range []struct {
		name         string
		root         *persisfile.NamespaceStores
		path         string
		dagInLib     bool
		rootDAGInLib bool
	}{
		{name: "NamespaceCallsLibrary", root: stores, path: libraryDAG, dagInLib: true},
		{name: "LibraryCallsNamespace", root: library, path: namespaceDAG, rootDAGInLib: true},
		{name: "LibraryRoot", root: library, path: libraryDAG, dagInLib: true, rootDAGInLib: true},
		{name: "NamespaceRoot", root: stores, path: namespaceDAG},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, err := tc.root.StateStoreFor(ctx, tc.path)
			require.NoError(t, err)
			for scope, inLibrary := range map[dagrun.StateScope]bool{
				dagrun.StateScopeDAG:     tc.dagInLib,
				dagrun.StateScopeRootDAG: tc.rootDAGInLib,
				dagrun.StateScopeGlobal:  false,
			} {
				ref := dagrun.StateRef{Scope: scope, Store: sampleDAG, Key: tc.name}
				_, err := state.Put(ctx, ref, json.RawMessage(`1`), dagrun.StatePutOptions{})
				require.NoError(t, err)

				_, err = stores.StateStore.Get(ctx, ref)
				if inLibrary {
					assert.ErrorIs(t, err, dagrun.ErrStateNotFound, "scope %s", scope)
				} else {
					assert.NoError(t, err, "scope %s", scope)
				}
			}
		})
	}
}

// With namespaces off, a library DAG's run is the default namespace's, as on
// v2, and nothing is written for a library.
func TestLibraryStoresOff(t *testing.T) {
	ctx := context.Background()
	cfg, libraryDAG := libraryConfig(t, false)
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, persisfile.NewServerStores(cfg),
		namespace.Namespace{Name: namespace.DefaultName}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	libraryRuns, libraryProcs := stores.LibraryRuns()
	require.Nil(t, libraryRuns)
	require.Nil(t, libraryProcs)

	runs, err := stores.RunStores(ctx, libraryDAG)
	require.NoError(t, err)
	assert.Same(t, stores, runs)
	state, err := stores.StateStoreFor(ctx, libraryDAG)
	require.NoError(t, err)
	assert.Equal(t, stores.StateStore, state)
	writeRunState(t, runs, "v2")
	assertRunState(t, readersOf(ctx, stores), "v2")
	assert.NoDirExists(t, filepath.Join(cfg.Paths.DataDir, "namespaces"))
}

// writeRunState writes a run, a queue item, and a DAG state entry with
// scope dag of the DAG etl, each carrying value.
func writeRunState(t *testing.T, stores *persisfile.NamespaceStores, value string) {
	t.Helper()
	ctx := context.Background()
	writeRun(t, stores.DAGRunRepository, ir.DAGRunStatus{Params: value})
	require.NoError(t, stores.QueueStore.Enqueue(ctx, sampleDAG, queue.QueuePriorityLow, ir.NewDAGRunRef(sampleDAG, value)))
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	_, err = stores.StateStore.Put(ctx, dagScopeState, raw, dagrun.StatePutOptions{})
	require.NoError(t, err)
}

var dagScopeState = dagrun.StateRef{Scope: dagrun.StateScopeDAG, Store: sampleDAG, Key: "cursor"}

// assertRunState fails unless what writeRunState wrote with value is all
// that readers read.
func assertRunState(t *testing.T, readers sampleReaders, value string) {
	t.Helper()
	ctx := context.Background()
	assert.Equal(t, value, readRun(t, readers.runs).Params)
	items, err := readers.queue.List(ctx, sampleDAG)
	require.NoError(t, err)
	require.Len(t, items, 1)
	ref, err := items[0].Data()
	require.NoError(t, err)
	assert.Equal(t, value, ref.ID)
	entry, err := readers.state.Get(ctx, dagScopeState)
	require.NoError(t, err)
	assert.JSONEq(t, `"`+value+`"`, string(entry.Value))
}

// A namespace's library DAG store finds the library's DAGs alone, also where
// the namespace has a DAG of the same name, and loads them with the
// namespace's skills, as a library run in the namespace does.
func TestLibraryDAGRepository(t *testing.T) {
	ctx := context.Background()
	cfg, _ := libraryConfig(t, true)
	stores := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
	writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, sampleDAG+".yaml"))
	writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, "own.yaml"))
	skillDir := filepath.Join(stores.Paths.DAGsDir, spec.SkillsDirName, "tone")
	require.NoError(t, os.MkdirAll(skillDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, skill.FileName),
		[]byte("---\nname: tone\ndescription: Voice\n---\nBe brief.\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.AltDAGsDir, "ask.yaml"), []byte(`steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: m
      base_url: http://localhost:1
      prompt: hi
      skills: [tone]
`), 0o600))

	repo, err := stores.LibraryDAGRepository()
	require.NoError(t, err)
	etl, err := repo.GetMetadata(ctx, sampleDAG)
	require.NoError(t, err)
	library, err := filepath.EvalSymlinks(cfg.Paths.AltDAGsDir)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(library, sampleDAG+".yaml"), etl.Location)
	_, err = repo.GetMetadata(ctx, "own")
	require.Error(t, err)
	ask, err := repo.GetDetails(ctx, "ask", persis.DAGLoadOptions{})
	require.NoError(t, err)
	require.Len(t, ask.Steps, 1)
	require.NotNil(t, ask.Steps[0].LLM)
	assert.Len(t, ask.Steps[0].LLM.Skills, 1)
}

// A renamed library DAG keeps the settings that the namespace has for it,
// while those of the namespace's own DAG of the name stay with that DAG.
func TestLibraryDAGRepositoryRename(t *testing.T) {
	ctx := context.Background()
	cfg, _ := libraryConfig(t, true)
	stores := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
	writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, sampleDAG+".yaml"))
	writeDAGFile(t, filepath.Join(cfg.Paths.AltDAGsDir, "cleanup.yaml"))
	settings, err := stores.DAGSettingsStore()
	require.NoError(t, err)
	for _, name := range []string{sampleDAG, "cleanup"} {
		require.NoError(t, settings.Upsert(ctx, &dagsettings.Settings{DAGName: name, Profile: name}))
	}
	repo, err := stores.LibraryDAGRepository()
	require.NoError(t, err)

	// Neither file has to load.
	for _, path := range []string{filepath.Join(stores.Paths.DAGsDir, sampleDAG+".yaml"), filepath.Join(cfg.Paths.AltDAGsDir, "cleanup.yaml")} {
		require.NoError(t, os.WriteFile(path, []byte("steps: ["), 0o600))
	}

	require.NoError(t, repo.Rename(ctx, sampleDAG, "renamed"))
	require.NoError(t, repo.Rename(ctx, "cleanup", "sweep"))

	for name, profile := range map[string]string{sampleDAG: sampleDAG, "sweep": "cleanup"} {
		got, err := settings.Get(ctx, name)
		require.NoError(t, err, name)
		assert.Equal(t, profile, got.Profile)
	}
	for _, name := range []string{"renamed", "cleanup"} {
		_, err := settings.Get(ctx, name)
		assert.ErrorIs(t, err, dagsettings.ErrNotFound, name)
	}
}

// A rename to the name of another DAG is refused, wherever that DAG lies, and
// both keep their settings.
func TestRenameToNameInUse(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		path func(stores *persisfile.NamespaceStores, cfg *config.Config) string
	}{
		{name: "OtherExtension", path: func(stores *persisfile.NamespaceStores, _ *config.Config) string {
			return filepath.Join(stores.Paths.DAGsDir, "report.yml")
		}},
		{name: "Library", path: func(_ *persisfile.NamespaceStores, cfg *config.Config) string {
			return filepath.Join(cfg.Paths.AltDAGsDir, "report.yaml")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := libraryConfig(t, true)
			stores := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
			etl := filepath.Join(stores.Paths.DAGsDir, "etl.yaml")
			writeDAGFile(t, etl)
			writeDAGFile(t, tc.path(stores, cfg))
			settings, err := stores.DAGSettingsStore()
			require.NoError(t, err)
			for _, name := range []string{"etl", "report"} {
				require.NoError(t, settings.Upsert(ctx, &dagsettings.Settings{DAGName: name, Profile: name}))
			}

			require.ErrorIs(t, stores.DAGRepository.Rename(ctx, "etl", "report"), persis.ErrDAGAlreadyExists)

			assert.FileExists(t, etl)
			for _, name := range []string{"etl", "report"} {
				got, err := settings.Get(ctx, name)
				require.NoError(t, err, name)
				assert.Equal(t, name, got.Profile)
			}
		})
	}
}

// A DAG does not stand in the way of its own rename.
func TestRenameKeepsOwnName(t *testing.T) {
	ctx := context.Background()
	cfg, _ := libraryConfig(t, true)
	stores := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
	dir := stores.Paths.DAGsDir
	writeDAGFile(t, filepath.Join(dir, "report.yml"))
	settings, err := stores.DAGSettingsStore()
	require.NoError(t, err)
	require.NoError(t, settings.Upsert(ctx, &dagsettings.Settings{DAGName: "report", Profile: "prod"}))

	require.NoError(t, stores.DAGRepository.Rename(ctx, "report", "report"))
	assert.FileExists(t, filepath.Join(dir, "report.yaml"))

	if _, err := os.Stat(filepath.Join(dir, "REPORT.yaml")); err == nil {
		t.Skip("the file system ignores case")
	}
	require.NoError(t, stores.DAGRepository.Rename(ctx, "report", "Report"))
	assert.FileExists(t, filepath.Join(dir, "Report.yaml"))
	got, err := settings.Get(ctx, "Report")
	require.NoError(t, err)
	assert.Equal(t, "prod", got.Profile)
}

// A name is taken when a DAG file has it that a lookup reads: also a new one,
// and one that does not load. One in a folder counts only where folders are
// read. A file hides the library's DAG of its name, but only where it is read.
func TestNamesInUse(t *testing.T) {
	ctx := context.Background()
	for _, recursive := range []bool{false, true} {
		cfg, _ := libraryConfig(t, true)
		cfg.DAGDiscovery.Recursive = recursive
		stores := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
		writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, "top.yaml"))
		_, _, err := stores.DAGRepository.List(ctx, persis.DAGListOptions{})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(stores.Paths.DAGsDir, "broken.yaml"), []byte("steps: ["), 0o600))
		writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, "team", "report.yaml"))

		inUse, err := stores.DAGRepository.NamesInUse(ctx, []string{"top", "broken", "report", "team/broken", sampleDAG, "team/" + sampleDAG, "free"}, "")

		require.NoError(t, err)
		want := map[string]persis.DAGNameUse{
			"top": persis.DAGNameTaken, "broken": persis.DAGNameTaken, "team/broken": persis.DAGNameTaken,
			sampleDAG: persis.DAGNameHiding, "team/" + sampleDAG: persis.DAGNameTaken,
		}
		if recursive {
			want["report"] = persis.DAGNameTaken
			want["team/"+sampleDAG] = persis.DAGNameHiding
		}
		assert.Equal(t, want, inUse, "recursive: %t", recursive)
	}
}

// With dag_discovery.symlinks on, the library store lists and finds a DAG
// whose file links within the library, and follows no link out of it: the
// listing reports that link instead.
func TestLibraryDAGRepositorySymlinks(t *testing.T) {
	ctx := context.Background()
	cfg, _ := libraryConfig(t, true)
	cfg.DAGDiscovery.Symlinks = true
	stores := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
	if err := os.Symlink(filepath.Join(cfg.Paths.AltDAGsDir, sampleDAG+".yaml"),
		filepath.Join(cfg.Paths.AltDAGsDir, "alias.yaml")); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	outside := writeDAGFile(t, filepath.Join(t.TempDir(), "outside.yaml"))
	require.NoError(t, os.Symlink(outside, filepath.Join(cfg.Paths.AltDAGsDir, "escape.yaml")))

	repo, err := stores.LibraryDAGRepository()
	require.NoError(t, err)
	_, err = repo.GetMetadata(ctx, "alias")
	require.NoError(t, err)
	_, err = repo.GetMetadata(ctx, "escape")
	require.Error(t, err)

	listed, issues, err := repo.List(ctx, persis.DAGListOptions{})
	require.NoError(t, err)
	var names []string
	for _, item := range listed.Items {
		names = append(names, item.ID)
	}
	assert.ElementsMatch(t, []string{"alias", sampleDAG}, names)
	require.Len(t, issues, 1)
	assert.Contains(t, issues[0], "escape")
}

// The a2a folder of a namespace's DAG directory holds publishing files that
// the namespace's Git sync writes, so it is not a DAG folder there; in the
// library it is an ordinary folder.
func TestA2AFolderSkippedOnlyInNamespaces(t *testing.T) {
	ctx := context.Background()
	cfg, _ := libraryConfig(t, true)
	cfg.DAGDiscovery.Recursive = true
	stores := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
	writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, "a2a", "agent.yaml"))
	writeDAGFile(t, filepath.Join(cfg.Paths.AltDAGsDir, "a2a", "shared.yaml"))

	ids := func(repo *persis.DAGRepository) []string {
		result, _, err := repo.List(ctx, persis.DAGListOptions{})
		require.NoError(t, err)
		var out []string
		for _, item := range result.Items {
			out = append(out, item.ID)
		}
		return out
	}
	assert.NotContains(t, ids(stores.DAGRepository), "agent")

	repo, err := stores.LibraryDAGRepository()
	require.NoError(t, err)
	assert.Contains(t, ids(repo), "shared")
}
