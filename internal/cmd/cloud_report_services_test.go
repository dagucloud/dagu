// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Between reads of the DAG directory, reports take the service DAGs from the
// listing that the DAG store saved. A DAG file written outside Dagu shows once
// the interval has passed; a DAG saved through Dagu shows in the next report.
func TestCloudReportServicesReadDirectoryOncePerInterval(t *testing.T) {
	t.Parallel()

	helper := test.Setup(t, test.WithStatusPersistence())
	dir := helper.Config.Paths.DAGsDir
	spec := []byte("restart_policy: always\nsteps:\n  - run: echo ok\n")
	helper.CreateDAGFile(t, dir, "svc-a", spec)
	now := time.Now()
	source := cloudReportServices{
		dags: helper.DAGRepository, runs: helper.DAGRunRepository, history: helper.DAGRunMgr,
		now: func() time.Time { return now },
	}
	list := func() []string {
		t.Helper()
		dags, err := source.List(t.Context())
		require.NoError(t, err)
		names := make([]string, 0, len(dags))
		for _, dag := range dags {
			names = append(names, dag.Name)
		}
		return names
	}
	assert.Equal(t, []string{"svc-a"}, list())

	helper.CreateDAGFile(t, dir, "svc-b", spec)
	now = now.Add(cloudReportServicesDirectoryReadInterval - time.Second)
	assert.Equal(t, []string{"svc-a"}, list())

	now = now.Add(time.Second)
	assert.Equal(t, []string{"svc-a", "svc-b"}, list())

	require.NoError(t, helper.DAGRepository.Create(t.Context(), "svc-c", spec))
	now = now.Add(time.Second)
	assert.Equal(t, []string{"svc-a", "svc-b", "svc-c"}, list())
}

// With namespaces on, reports read each namespace's service DAGs from its
// own stores, so one DAG name in two namespaces is two services with two run
// histories. A DAG named after its namespace shows which DAG store each
// namespace reads.
func TestCloudReportNamespacesListTheirServiceDAGs(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	root := t.TempDir()
	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Core.SkipExamples = true
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.NamespacesDir = filepath.Join(root, "namespaces")
	server := file.NewServerStores(cfg)
	open := func(ctx context.Context, p namespace.Namespace) (*file.NamespaceStores, error) {
		return file.NewNamespaceStores(ctx, cfg, server, p, file.NamespaceStoreOptions{})
	}
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	defaultNamespace, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	_, err = registry.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	defaults, err := open(ctx, defaultNamespace)
	require.NoError(t, err)
	cache := file.NewNamespaceStoreCache(registry, defaults, open, server.NamespaceReleases)
	require.NoError(t, cache.Refresh(ctx))
	command := &Context{
		Context: ctx, Config: cfg, serverStores: server, Persistence: newPersistence(server, defaults),
		DAGRunMgr: runtime.NewManager(defaults.DAGRunRepository, defaults.ProcRepository, cfg),
	}

	namespaces, ok := cloudReportNamespaces(command, cache)()
	require.True(t, ok)
	listed, dirs := map[string][]string{}, map[string]string{}
	for _, ns := range namespaces {
		stores, ok := cache.Get(ns.ID)
		require.True(t, ok, ns.Name)
		require.NoError(t, os.MkdirAll(stores.Paths.DAGsDir, 0o750))
		for _, name := range []string{"web", ns.Name + "-web"} {
			require.NoError(t, stores.DAGRepository.Create(ctx, name, []byte("restart_policy: always\nsteps:\n  - run: echo ok\n")))
		}
		require.NotNil(t, ns.Services, ns.Name)
		dags, err := ns.Services.List(ctx)
		require.NoError(t, err)
		for _, dag := range dags {
			listed[ns.Name] = append(listed[ns.Name], dag.Name)
		}
		dir, ok := ns.Services.HistoryDir("web")
		require.True(t, ok, ns.Name)
		require.NotEmpty(t, dir, ns.Name)
		dirs[ns.Name] = dir
	}

	assert.Equal(t, map[string][]string{namespace.DefaultName: {"default-web", "web"}, "ops": {"ops-web", "web"}}, listed)
	assert.NotEqual(t, dirs[namespace.DefaultName], dirs["ops"])
}
