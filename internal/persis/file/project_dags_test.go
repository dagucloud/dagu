// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
)

const libraryTestDAG = "steps:\n  - run: echo ok\n"

func writeDAGFile(t *testing.T, path string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(libraryTestDAG), 0o600))
	return path
}

// openProject registers the project called name, unless it is the default
// project, and opens its stores.
func openProject(t *testing.T, cfg *config.Config, server *persisfile.ServerStores, name string) *persisfile.ProjectStores {
	t.Helper()
	ctx := context.Background()
	if name != project.DefaultName {
		_, err := projectregistry.New(cfg.Paths.DataDir).Create(ctx, project.CreateInput{Name: name})
		require.NoError(t, err)
	}
	stores, err := persisfile.NewProjectStores(ctx, cfg, server, project.Project{Name: name}, persisfile.ProjectStoreOptions{})
	require.NoError(t, err)
	return stores
}

// With projects on, each project's DAG repository finds the library DAGs
// it lacks, and an explicit start of a library DAG is refused only in a
// project that has a DAG of the same name.
func TestProjectStoresLibraryDAGs(t *testing.T) {
	cfg := projectStoresConfig(t, true)
	cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
	server := persisfile.NewServerStores(cfg)
	shared := writeDAGFile(t, filepath.Join(cfg.Paths.AltDAGsDir, "ABC.yaml"))
	cleanup := writeDAGFile(t, filepath.Join(cfg.Paths.AltDAGsDir, "cleanup.yaml"))
	weather := openProject(t, cfg, server, "weather")
	writeDAGFile(t, filepath.Join(weather.Paths.DAGsDir, "ABC.yaml"))
	defaultProject := openProject(t, cfg, server, project.DefaultName)

	dag, err := weather.DAGRepository.GetMetadata(context.Background(), "cleanup")
	require.NoError(t, err)
	want, err := filepath.EvalSymlinks(cleanup)
	require.NoError(t, err)
	assert.Equal(t, want, dag.Location)

	err = weather.CheckStart(context.Background(), shared)
	assert.EqualError(t, err, `library DAG `+shared+` cannot start in project "weather", which has a DAG named ABC`)
	assert.NoError(t, weather.CheckStart(context.Background(), cleanup))
	assert.NoError(t, defaultProject.CheckStart(context.Background(), shared))

	// A shadowing DAG that does not load still refuses the start, and the
	// error says why.
	require.NoError(t, os.WriteFile(filepath.Join(weather.Paths.DAGsDir, "cleanup.yaml"), []byte("steps: [\n"), 0o600))
	err = weather.CheckStart(context.Background(), cleanup)
	assert.ErrorContains(t, err, `library DAG `+cleanup+` cannot start in project "weather": read its DAG named cleanup in `+weather.Paths.DAGsDir)
}

// The stores of every project order their writes of a DAG file with one
// lock: a save in one project waits while the default project, whose
// git_sync reaches files of other projects, holds the lock of the file.
func TestProjectStoresShareDAGFileLocks(t *testing.T) {
	ctx := context.Background()
	cfg := projectStoresConfig(t, true)
	server := persisfile.NewServerStores(cfg)
	weather := openProject(t, cfg, server, "weather")
	defaultProject := openProject(t, cfg, server, project.DefaultName)
	dagPath := writeDAGFile(t, filepath.Join(weather.Paths.DAGsDir, "etl.yaml"))

	held, released := make(chan struct{}), make(chan struct{})
	holder := make(chan error, 1)
	go func() {
		holder <- defaultProject.DAGRepository.WithFileLocks(ctx, []string{dagPath}, func() error {
			close(held)
			<-released
			return nil
		})
	}()
	<-held
	saved := make(chan error, 1)
	go func() { saved <- weather.DAGRepository.UpdateSpec(ctx, "etl", []byte(libraryTestDAG)) }()
	select {
	case err := <-saved:
		close(released)
		t.Fatalf("the save returned while the lock was held: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(released)
	require.NoError(t, <-holder)
	require.NoError(t, <-saved)
}

// An explicit start of a file that migration recorded as not loading until
// its workspace label is settled is refused, and the error names the
// label. A file recorded as hidden only starts, since a start by path is
// made with no user.
func TestProjectStoresCheckStartUnsettled(t *testing.T) {
	ctx := context.Background()
	cfg := projectStoresConfig(t, true)
	cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
	library := writeDAGFile(t, filepath.Join(cfg.Paths.AltDAGsDir, "typo.yaml"))
	server := persisfile.NewServerStores(cfg)
	defaultProject := openProject(t, cfg, server, project.DefaultName)
	labelled := "labels:\n  - workspace: nowhere\n" + libraryTestDAG
	typo := filepath.Join(cfg.Paths.DAGsDir, "typo.yaml")
	gone := filepath.Join(cfg.Paths.DAGsDir, "gone.yaml")
	for _, path := range []string{typo, gone} {
		require.NoError(t, os.WriteFile(path, []byte(labelled), 0o600))
	}
	resolved := func(path string) string {
		real, err := filepath.EvalSymlinks(path)
		require.NoError(t, err)
		return real
	}
	registry := projectregistry.New(cfg.Paths.DataDir)
	require.NoError(t, registry.RecordUnsettled(ctx, map[string]string{resolved(typo): "workspace=nowhere"}, nil))

	assert.ErrorContains(t, defaultProject.CheckStart(ctx, typo), `could not place its workspace label "workspace=nowhere"`)
	// The blocked file still shadows the library DAG of its name.
	assert.ErrorContains(t, defaultProject.CheckStart(ctx, library), `could not place its workspace label "workspace=nowhere"`)

	require.NoError(t, registry.RecordUnsettled(ctx, nil, map[string]string{resolved(gone): "workspace=nowhere"}))
	assert.NoError(t, defaultProject.CheckStart(ctx, gone))
	assert.NoError(t, defaultProject.CheckStart(ctx, typo), "a later record replaces the earlier one")

	// A label that names a project made from a v2 workspace is refused too.
	_, err := registry.RegisterMigrated(ctx, project.CreateInput{Name: "payments", MigratedFrom: "payments"})
	require.NoError(t, err)
	pay := filepath.Join(cfg.Paths.DAGsDir, "pay.yaml")
	require.NoError(t, os.WriteFile(pay, []byte("labels:\n  - workspace: payments\n"+libraryTestDAG), 0o600))
	assert.ErrorContains(t, defaultProject.CheckStart(ctx, pay), `its workspace label names project "payments"`)
}

// A file symlink out of the DAG directory loads as before while projects
// are off, and never while they are on.
func TestProjectStoresExternalSymlinks(t *testing.T) {
	for _, projectsOn := range []bool{false, true} {
		cfg := projectStoresConfig(t, projectsOn)
		cfg.DAGDiscovery.Symlinks = true
		target := writeDAGFile(t, filepath.Join(t.TempDir(), "outside.yaml"))
		require.NoError(t, os.MkdirAll(cfg.Paths.DAGsDir, 0o750))
		if err := os.Symlink(target, filepath.Join(cfg.Paths.DAGsDir, "linked.yaml")); err != nil {
			t.Skipf("symlinks are unavailable: %v", err)
		}
		stores, err := persisfile.NewProjectStores(context.Background(), cfg, persisfile.NewServerStores(cfg),
			project.Project{Name: project.DefaultName}, persisfile.ProjectStoreOptions{})
		require.NoError(t, err)

		_, err = stores.DAGRepository.GetMetadata(context.Background(), "linked")
		if projectsOn {
			assert.ErrorIs(t, err, persis.ErrDAGNotFound)
			continue
		}
		assert.NoError(t, err)
		assert.NoError(t, stores.CheckStart(context.Background(), target))
	}
}

// With projects on, a DAG's base config is its project's alone: base.yaml in
// the DAG directory of a project other than the default one, which is no
// DAG, and paths.base_config for the default project, which a workspace
// label adds no layer to. With projects off, the label's workspace base
// config layers over paths.base_config as on v2.
func TestProjectStoresBaseConfig(t *testing.T) {
	for _, projectsOn := range []bool{true, false} {
		cfg := projectStoresConfig(t, projectsOn)
		cfg.Paths.BaseConfig = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "base.yaml")
		writeBaseConfig(t, cfg.Paths.BaseConfig, "default")
		writeBaseConfig(t, filepath.Join(cfg.Paths.DAGsDir, "workspaces", "ops", "base.yaml"), "ops")
		require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.DAGsDir, "labelled.yaml"),
			[]byte("labels: [workspace=ops]\n"+libraryTestDAG), 0o600))
		server := persisfile.NewServerStores(cfg)

		labelled, err := openProject(t, cfg, server, project.DefaultName).DAGRepository.GetMetadata(context.Background(), "labelled")
		require.NoError(t, err)
		assert.Contains(t, labelled.Env, "FROM_DEFAULT=yes")
		if !projectsOn {
			assert.Contains(t, labelled.Env, "FROM_OPS=yes")
			continue
		}
		assert.NotContains(t, labelled.Env, "FROM_OPS=yes")

		weather := openProject(t, cfg, server, "weather")
		writeBaseConfig(t, filepath.Join(weather.Paths.DAGsDir, "base.yaml"), "weather")
		writeDAGFile(t, filepath.Join(weather.Paths.DAGsDir, "forecast.yaml"))
		forecast, err := weather.DAGRepository.GetMetadata(context.Background(), "forecast")
		require.NoError(t, err)
		assert.Equal(t, []string{"FROM_WEATHER=yes"}, forecast.Env)
		_, err = weather.DAGRepository.GetMetadata(context.Background(), "base")
		assert.ErrorIs(t, err, persis.ErrDAGNotFound)
		basePath := filepath.Join(weather.Paths.DAGsDir, "base.yaml")
		_, err = weather.DAGRepository.GetMetadata(context.Background(), basePath)
		assert.ErrorIs(t, err, persis.ErrDAGNotFound)
		assert.ErrorContains(t, err, basePath+` is the base config of project "weather", not a DAG`)
		listed, _, err := weather.DAGRepository.List(context.Background(), persis.DAGListOptions{})
		require.NoError(t, err)
		require.Len(t, listed.Items, 1)
		assert.Equal(t, "forecast", listed.Items[0].ID)

		// A project without base.yaml has no base config.
		dayAhead := openProject(t, cfg, server, "day-ahead")
		writeDAGFile(t, filepath.Join(dayAhead.Paths.DAGsDir, "auction.yaml"))
		auction, err := dayAhead.DAGRepository.GetMetadata(context.Background(), "auction")
		require.NoError(t, err)
		assert.Empty(t, auction.BaseConfigData)
	}
}

// A project made from a v2 workspace reads its base config in v2's order,
// paths.base_config and then the workspace's, until base.yaml in its DAG
// directory exists. From then on that file alone applies, without opening
// the stores again.
func TestProjectStoresMigratedBaseConfig(t *testing.T) {
	ctx := context.Background()
	cfg := projectStoresConfig(t, true)
	cfg.Paths.BaseConfig = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "base.yaml")
	writeBaseConfigWith(t, cfg.Paths.BaseConfig, "default", "max_active_runs: 3\n")
	writeBaseConfigWith(t, filepath.Join(cfg.Paths.DAGsDir, "workspaces", "accounts", "base.yaml"), "accounts",
		"max_active_runs: 5\n")
	billing, err := projectregistry.New(cfg.Paths.DataDir).RegisterMigrated(ctx,
		project.CreateInput{Name: "billing", MigratedFrom: "accounts"})
	require.NoError(t, err)
	stores, err := persisfile.NewProjectStores(ctx, cfg, persisfile.NewServerStores(cfg), billing, persisfile.ProjectStoreOptions{})
	require.NoError(t, err)
	writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, "invoice.yaml"))

	loads := map[string]func() (*ir.DAG, error){
		"metadata": func() (*ir.DAG, error) { return stores.DAGRepository.GetMetadata(ctx, "invoice") },
		"details": func() (*ir.DAG, error) {
			return stores.DAGRepository.GetDetails(ctx, "invoice", persis.DAGLoadOptions{})
		},
	}
	for name, load := range loads {
		dag, err := load()
		require.NoError(t, err, name)
		assert.ElementsMatch(t, []string{"FROM_DEFAULT=yes", "FROM_ACCOUNTS=yes"}, dag.Env, name)
		assert.Equal(t, 5, dag.MaxActiveRuns, name)
	}

	writeBaseConfig(t, filepath.Join(stores.Paths.DAGsDir, "base.yaml"), "billing")
	for name, load := range loads {
		dag, err := load()
		require.NoError(t, err, name)
		assert.Equal(t, []string{"FROM_BILLING=yes"}, dag.Env, name)
		assert.NotEqual(t, 5, dag.MaxActiveRuns, name)
	}
}

// A project made from a v2 workspace whose name broke v2's workspace name
// rules, as default does, reads paths.base_config alone, as v2 did.
func TestProjectStoresMigratedReservedName(t *testing.T) {
	ctx := context.Background()
	cfg := projectStoresConfig(t, true)
	cfg.Paths.BaseConfig = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "base.yaml")
	writeBaseConfig(t, cfg.Paths.BaseConfig, "default")
	legacy, err := projectregistry.New(cfg.Paths.DataDir).RegisterMigrated(ctx,
		project.CreateInput{Name: "legacy", MigratedFrom: "default"})
	require.NoError(t, err)
	stores, err := persisfile.NewProjectStores(ctx, cfg, persisfile.NewServerStores(cfg), legacy, persisfile.ProjectStoreOptions{})
	require.NoError(t, err)
	writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, "cleanup.yaml"))

	dag, err := stores.DAGRepository.GetMetadata(ctx, "cleanup")
	require.NoError(t, err)
	assert.Equal(t, []string{"FROM_DEFAULT=yes"}, dag.Env)
}

// Where the file system ignores case, a project's base config is no DAG by
// any spelling of its name or path.
func TestProjectStoresBaseConfigIgnoresCase(t *testing.T) {
	cfg := projectStoresConfig(t, true)
	weather := openProject(t, cfg, persisfile.NewServerStores(cfg), "weather")
	writeBaseConfig(t, filepath.Join(weather.Paths.DAGsDir, "base.yaml"), "weather")
	// On a case-sensitive file system BASE.yaml is another file, which no
	// lookup finds, so the test proves nothing there.
	if _, err := os.Stat(filepath.Join(weather.Paths.DAGsDir, "BASE.yaml")); err != nil {
		t.Skip("the file system is case-sensitive")
	}

	for _, target := range []string{"BASE", filepath.Join(weather.Paths.DAGsDir, "BASE.yaml")} {
		_, err := weather.DAGRepository.GetMetadata(context.Background(), target)
		assert.ErrorIs(t, err, persis.ErrDAGNotFound, target)
	}
}

// writeBaseConfig writes a base config that sets FROM_<SOURCE> to yes.
func writeBaseConfig(t *testing.T, path, source string) {
	t.Helper()
	writeBaseConfigWith(t, path, source, "")
}

// writeBaseConfigWith is writeBaseConfig with extra appended to the file.
func writeBaseConfigWith(t *testing.T, path, source, extra string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("env:\n  - FROM_"+strings.ToUpper(source)+": \"yes\"\n"+extra), 0o600))
}
