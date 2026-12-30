// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
)

// createdLifecycle creates every namespace it is asked to.
type createdLifecycle struct{ apiv1.NamespaceLifecycle }

func (createdLifecycle) Create(_ context.Context, in namespace.CreateInput) (namespace.Namespace, error) {
	return namespace.Namespace{Name: in.Name}, nil
}

// A change answers once its wait ends while the stores are busy following
// an earlier change, as while a namespace's git sync stops for a delete.
func TestFollowingLifecycleWait(t *testing.T) {
	cache := persisfile.NewNamespaceStoreCache(namespaceregistry.New(t.TempDir()), &persisfile.NamespaceStores{}, nil, nil)
	busy, held := make(chan struct{}), make(chan struct{})
	var once sync.Once
	cache.OnChange(func([]namespace.Namespace) {
		once.Do(func() { close(held) })
		<-busy
	})
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		_ = cache.Refresh(context.Background())
	}()
	<-held
	t.Cleanup(func() {
		close(busy)
		<-refreshed
	})

	lifecycle := followingLifecycle{NamespaceLifecycle: createdLifecycle{}, stores: cache, wait: 50 * time.Millisecond}
	start := time.Now()
	created, err := lifecycle.Create(context.Background(), namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	assert.Equal(t, "ops", created.Name)
	assert.Less(t, time.Since(start), 5*time.Second)
}

// A save of a namespace's base config waits for the lock that git sync holds
// while it checks and replaces the file, so neither overwrites the other.
func TestNamespaceBaseConfigSaveTakesFileLock(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	root := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.NamespacesDir = filepath.Join(root, "namespaces")
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err := registry.EnsureDefault(ctx)
	require.NoError(t, err)
	ops, err := registry.Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, persisfile.NewServerStores(cfg), ops, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(stores.Paths.DAGsDir, 0o750))
	baseConfig := namespaceBaseConfigStore(ops, stores, namespaceMissing(nil), config.GitSyncConfig{})
	require.NoError(t, baseConfig.UpdateSpec(ctx, []byte("env: [A: 1]\n")))

	err = stores.DAGRepository.WithFileLocks(ctx, []string{stores.BaseConfig()}, func() error {
		waiting, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		return baseConfig.UpdateSpec(waiting, []byte("env: [A: 2]\n"))
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	spec, err := baseConfig.GetSpec(ctx)
	require.NoError(t, err)
	assert.Equal(t, "env: [A: 1]\n", spec)
	require.NoError(t, baseConfig.UpdateSpec(ctx, []byte("env: [A: 3]\n")))
}
