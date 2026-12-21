// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// webhookNamespaces lets webhook requests reach the registered namespaces other
// than the default one. It keeps a namespace's webhooks in memory while the
// cache holds the namespace's stores.
type webhookNamespaces struct {
	cfg      *config.Config
	server   *persisfile.ServerStores
	registry namespace.Registry
	cache    *persisfile.NamespaceStoreCache

	mu sync.Mutex
	// open holds each namespace's target by namespace ID, with the stores it
	// was built from.
	open map[string]webhookNamespace
}

type webhookNamespace struct {
	stores *persisfile.NamespaceStores
	target *apiv1.WebhookNamespace
}

// NewWebhookNamespaces returns the namespaces that webhook requests reach: those
// in registry whose stores cache holds.
func NewWebhookNamespaces(
	cfg *config.Config,
	server *persisfile.ServerStores,
	registry namespace.Registry,
	cache *persisfile.NamespaceStoreCache,
) apiv1.WebhookNamespaces {
	return &webhookNamespaces{
		cfg:      cfg,
		server:   server,
		registry: registry,
		cache:    cache,
		open:     make(map[string]webhookNamespace),
	}
}

func (w *webhookNamespaces) Get(ctx context.Context, name string) (*apiv1.WebhookNamespace, error) {
	p, err := w.registry.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	return w.target(ctx, p)
}

func (w *webhookNamespaces) Migrated(ctx context.Context, dagName string) (*apiv1.WebhookNamespace, error) {
	namespaces, err := w.registry.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range namespaces {
		if !slices.Contains(p.MigratedDAGs, dagName) {
			continue
		}
		target, err := w.target(ctx, p)
		if err != nil {
			return nil, err
		}
		// A DAG that fails to load still exists; the trigger reports why.
		_, err = target.DAGRepository.GetMetadata(ctx, dagName)
		if !errors.Is(err, persis.ErrDAGNotFound) && !errors.Is(err, os.ErrNotExist) {
			return target, nil
		}
	}
	return nil, nil
}

func (w *webhookNamespaces) Library(ctx context.Context, path string) (bool, error) {
	owner, err := w.server.DAGOwners().Of(ctx, path)
	return owner.Library, err
}

// target returns the webhook target of p, built once for each opening of
// p's stores.
func (w *webhookNamespaces) target(ctx context.Context, p namespace.Namespace) (*apiv1.WebhookNamespace, error) {
	stores, ok := w.cache.Get(p.ID)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.forgetClosed()
	if !ok {
		return nil, fmt.Errorf("the stores of namespace %s are not open", p.Name)
	}
	if open, ok := w.open[p.ID]; ok && open.stores == stores {
		return open.target, nil
	}

	enc, encErr := w.server.Encryptor()
	if encErr != nil {
		logger.Warn(ctx, "Failed to prepare encryption for a namespace's webhooks", tag.Name(p.Name), tag.Error(encErr))
	}
	webhooks, err := stores.WebhookStore(enc)
	if err != nil {
		return nil, fmt.Errorf("open the webhooks of namespace %s: %w", p.Name, err)
	}
	settings, err := stores.DAGSettingsStore()
	if err != nil {
		return nil, fmt.Errorf("open the DAG settings of namespace %s: %w", p.Name, err)
	}
	baseConfig, _ := stores.BaseConfig()
	target := &apiv1.WebhookNamespace{
		Name:             p.Name,
		Webhooks:         webhooks,
		DAGRepository:    stores.DAGRepository,
		DAGRunRepository: stores.DAGRunRepository,
		DAGRunManager: runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, w.cfg,
			runtime.WithManagerNamespace(p.Name)),
		QueueStore:       stores.QueueStore,
		ProfileStore:     stores.ProfileStore(ctx),
		DAGSettingsStore: settings,
		LogDir:           stores.Paths.LogDir,
		ArtifactDir:      stores.Paths.ArtifactDir,
		BaseConfig:       baseConfig,
		DAGsDir:          stores.Paths.DAGsDir,
	}
	// Without the encryptor, the next request opens the webhooks again, so
	// they become readable once the key is.
	if encErr == nil {
		w.open[p.ID] = webhookNamespace{stores: stores, target: target}
	}
	return target, nil
}

// forgetClosed drops the targets of namespaces whose stores the cache no
// longer holds. The caller holds mu.
func (w *webhookNamespaces) forgetClosed() {
	for id, open := range w.open {
		if stores, ok := w.cache.Get(id); !ok || stores != open.stores {
			delete(w.open, id)
		}
	}
}
