// Copyright The Dagu Authors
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
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

const libraryTestDAG = "steps:\n  - run: echo ok\n"

func writeDAGFile(t *testing.T, path string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(libraryTestDAG), 0o600))
	return path
}

// openNamespace registers the namespace called name, unless it is the default
// namespace, and opens its stores.
func openNamespace(t *testing.T, cfg *config.Config, server *persisfile.ServerStores, name string) *persisfile.NamespaceStores {
	t.Helper()
	ctx := context.Background()
	if name != namespace.DefaultName {
		_, err := namespaceregistry.New(cfg.Paths.DataDir).Create(ctx, namespace.CreateInput{Name: name})
		require.NoError(t, err)
	}
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, namespace.Namespace{Name: name}, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	return stores
}

// With namespaces on, each namespace's DAG repository finds the library DAGs
// it lacks, and an explicit start of a library DAG is refused only in a
// namespace that has a DAG of the same name.
func TestNamespaceStoresLibraryDAGs(t *testing.T) {
	cfg := namespaceStoresConfig(t, true)
	cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
	server := persisfile.NewServerStores(cfg)
	shared := writeDAGFile(t, filepath.Join(cfg.Paths.AltDAGsDir, "ABC.yaml"))
	cleanup := writeDAGFile(t, filepath.Join(cfg.Paths.AltDAGsDir, "cleanup.yaml"))
	weather := openNamespace(t, cfg, server, "weather")
	writeDAGFile(t, filepath.Join(weather.Paths.DAGsDir, "ABC.yaml"))
	defaultNamespace := openNamespace(t, cfg, server, namespace.DefaultName)

	dag, err := weather.DAGRepository.GetMetadata(context.Background(), "cleanup")
	require.NoError(t, err)
	want, err := filepath.EvalSymlinks(cleanup)
	require.NoError(t, err)
	assert.Equal(t, want, dag.Location)

	err = weather.CheckStart(context.Background(), shared)
	assert.EqualError(t, err, `library DAG `+shared+` cannot start in namespace "weather", which has a DAG named ABC`)
	assert.NoError(t, weather.CheckStart(context.Background(), cleanup))
	assert.NoError(t, defaultNamespace.CheckStart(context.Background(), shared))

	// A shadowing DAG that does not load still refuses the start, and the
	// error says why.
	require.NoError(t, os.WriteFile(filepath.Join(weather.Paths.DAGsDir, "cleanup.yaml"), []byte("steps: [\n"), 0o600))
	err = weather.CheckStart(context.Background(), cleanup)
	assert.ErrorContains(t, err, `library DAG `+cleanup+` cannot start in namespace "weather": read its DAG named cleanup in `+weather.Paths.DAGsDir)
}

// The stores of every namespace order their writes of a DAG file with one
// lock: a save in one namespace waits while the default namespace, whose
// git_sync reaches files of other namespaces, holds the lock of the file.
func TestNamespaceStoresShareDAGFileLocks(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t, true)
	server := persisfile.NewServerStores(cfg)
	weather := openNamespace(t, cfg, server, "weather")
	defaultNamespace := openNamespace(t, cfg, server, namespace.DefaultName)
	dagPath := writeDAGFile(t, filepath.Join(weather.Paths.DAGsDir, "etl.yaml"))

	held, released := make(chan struct{}), make(chan struct{})
	holder := make(chan error, 1)
	go func() {
		holder <- defaultNamespace.DAGRepository.WithFileLocks(ctx, []string{dagPath}, func() error {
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
func TestNamespaceStoresCheckStartUnsettled(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t, true)
	cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
	library := writeDAGFile(t, filepath.Join(cfg.Paths.AltDAGsDir, "typo.yaml"))
	server := persisfile.NewServerStores(cfg)
	defaultNamespace := openNamespace(t, cfg, server, namespace.DefaultName)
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
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	require.NoError(t, registry.RecordUnsettled(ctx, map[string]string{resolved(typo): "workspace=nowhere"}, nil))

	assert.ErrorContains(t, defaultNamespace.CheckStart(ctx, typo), `could not place its workspace label "workspace=nowhere"`)
	// The blocked file still shadows the library DAG of its name.
	assert.ErrorContains(t, defaultNamespace.CheckStart(ctx, library), `could not place its workspace label "workspace=nowhere"`)

	require.NoError(t, registry.RecordUnsettled(ctx, nil, map[string]string{resolved(gone): "workspace=nowhere"}))
	assert.NoError(t, defaultNamespace.CheckStart(ctx, gone))
	assert.NoError(t, defaultNamespace.CheckStart(ctx, typo), "a later record replaces the earlier one")

	// A label that names a namespace made from a v2 workspace is refused too.
	_, err := registry.RegisterMigrated(ctx, namespace.CreateInput{Name: "payments", MigratedFrom: "payments"})
	require.NoError(t, err)
	pay := filepath.Join(cfg.Paths.DAGsDir, "pay.yaml")
	require.NoError(t, os.WriteFile(pay, []byte("labels:\n  - workspace: payments\n"+libraryTestDAG), 0o600))
	assert.ErrorContains(t, defaultNamespace.CheckStart(ctx, pay), `its workspace label names namespace "payments"`)
}

// A file symlink out of the DAG directory loads as before while namespaces
// are off, and never while they are on.
func TestNamespaceStoresExternalSymlinks(t *testing.T) {
	for _, namespacesOn := range []bool{false, true} {
		cfg := namespaceStoresConfig(t, namespacesOn)
		cfg.DAGDiscovery.Symlinks = true
		target := writeDAGFile(t, filepath.Join(t.TempDir(), "outside.yaml"))
		require.NoError(t, os.MkdirAll(cfg.Paths.DAGsDir, 0o750))
		if err := os.Symlink(target, filepath.Join(cfg.Paths.DAGsDir, "linked.yaml")); err != nil {
			t.Skipf("symlinks are unavailable: %v", err)
		}
		stores, err := persisfile.NewNamespaceStores(context.Background(), cfg, persisfile.NewServerStores(cfg),
			namespace.Namespace{Name: namespace.DefaultName}, persisfile.NamespaceStoreOptions{})
		require.NoError(t, err)

		_, err = stores.DAGRepository.GetMetadata(context.Background(), "linked")
		if namespacesOn {
			assert.ErrorIs(t, err, persis.ErrDAGNotFound)
			continue
		}
		assert.NoError(t, err)
		assert.NoError(t, stores.CheckStart(context.Background(), target))
	}
}

// With namespaces on, a DAG's base config is its namespace's alone: base.yaml in
// the DAG directory of a namespace other than the default one, which is no
// DAG, and paths.base_config for the default namespace, which a workspace
// label adds no layer to. With namespaces off, the label's workspace base
// config layers over paths.base_config as on v2.
func TestNamespaceStoresBaseConfig(t *testing.T) {
	for _, namespacesOn := range []bool{true, false} {
		cfg := namespaceStoresConfig(t, namespacesOn)
		cfg.Paths.BaseConfig = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "base.yaml")
		writeBaseConfig(t, cfg.Paths.BaseConfig, "default")
		writeBaseConfig(t, filepath.Join(cfg.Paths.DAGsDir, "workspaces", "ops", "base.yaml"), "ops")
		require.NoError(t, os.WriteFile(filepath.Join(cfg.Paths.DAGsDir, "labelled.yaml"),
			[]byte("labels: [workspace=ops]\n"+libraryTestDAG), 0o600))
		server := persisfile.NewServerStores(cfg)

		labelled, err := openNamespace(t, cfg, server, namespace.DefaultName).DAGRepository.GetMetadata(context.Background(), "labelled")
		require.NoError(t, err)
		assert.Contains(t, labelled.Env, "FROM_DEFAULT=yes")
		if !namespacesOn {
			assert.Contains(t, labelled.Env, "FROM_OPS=yes")
			continue
		}
		assert.NotContains(t, labelled.Env, "FROM_OPS=yes")

		weather := openNamespace(t, cfg, server, "weather")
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
		assert.ErrorContains(t, err, basePath+` is the base config of namespace "weather", not a DAG`)
		listed, _, err := weather.DAGRepository.List(context.Background(), persis.DAGListOptions{})
		require.NoError(t, err)
		require.Len(t, listed.Items, 1)
		assert.Equal(t, "forecast", listed.Items[0].ID)

		// A namespace without base.yaml has no base config.
		dayAhead := openNamespace(t, cfg, server, "day-ahead")
		writeDAGFile(t, filepath.Join(dayAhead.Paths.DAGsDir, "auction.yaml"))
		auction, err := dayAhead.DAGRepository.GetMetadata(context.Background(), "auction")
		require.NoError(t, err)
		assert.Empty(t, auction.BaseConfigData)
	}
}

// A namespace made from a v2 workspace reads its base config in v2's order,
// paths.base_config and then the workspace's, until base.yaml in its DAG
// directory exists. From then on that file alone applies, without opening
// the stores again.
func TestNamespaceStoresMigratedBaseConfig(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t, true)
	cfg.Paths.BaseConfig = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "base.yaml")
	writeBaseConfigWith(t, cfg.Paths.BaseConfig, "default", "max_active_runs: 3\n")
	writeBaseConfigWith(t, filepath.Join(cfg.Paths.DAGsDir, "workspaces", "accounts", "base.yaml"), "accounts",
		"max_active_runs: 5\n")
	billing, err := namespaceregistry.New(cfg.Paths.DataDir).RegisterMigrated(ctx,
		namespace.CreateInput{Name: "billing", MigratedFrom: "accounts"})
	require.NoError(t, err)
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, persisfile.NewServerStores(cfg), billing, persisfile.NamespaceStoreOptions{})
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

// A namespace made from a v2 workspace whose name broke v2's workspace name
// rules, as default does, reads paths.base_config alone, as v2 did.
func TestNamespaceStoresMigratedReservedName(t *testing.T) {
	ctx := context.Background()
	cfg := namespaceStoresConfig(t, true)
	cfg.Paths.BaseConfig = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "base.yaml")
	writeBaseConfig(t, cfg.Paths.BaseConfig, "default")
	legacy, err := namespaceregistry.New(cfg.Paths.DataDir).RegisterMigrated(ctx,
		namespace.CreateInput{Name: "legacy", MigratedFrom: "default"})
	require.NoError(t, err)
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, persisfile.NewServerStores(cfg), legacy, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	writeDAGFile(t, filepath.Join(stores.Paths.DAGsDir, "cleanup.yaml"))

	dag, err := stores.DAGRepository.GetMetadata(ctx, "cleanup")
	require.NoError(t, err)
	assert.Equal(t, []string{"FROM_DEFAULT=yes"}, dag.Env)
}

// Where the file system ignores case, a namespace's base config is no DAG by
// any spelling of its name or path.
func TestNamespaceStoresBaseConfigIgnoresCase(t *testing.T) {
	cfg := namespaceStoresConfig(t, true)
	weather := openNamespace(t, cfg, persisfile.NewServerStores(cfg), "weather")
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
