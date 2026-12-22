// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// A namespace that is not registered is not found, while a registered one
// whose stores the cache has not opened yet reports another error, so a
// webhook request for it can be retried.
func TestWebhookNamespacesGet(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Paths.DataDir = filepath.Join(root, "data")
	cfg.Paths.NamespacesDir = filepath.Join(root, "namespaces")
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	_, err := registry.Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	server := persisfile.NewServerStores(cfg)
	// The cache never runs, so it opens no namespace.
	cache := persisfile.NewNamespaceStoreCache(registry, nil, nil, server.NamespaceReleases)
	namespaces := NewWebhookNamespaces(cfg, server, registry, cache)

	_, err = namespaces.Get(ctx, "nowhere")
	assert.ErrorIs(t, err, namespace.ErrNotFound)

	_, err = namespaces.Get(ctx, "Weather")
	require.Error(t, err)
	assert.NotErrorIs(t, err, namespace.ErrNotFound)
}
