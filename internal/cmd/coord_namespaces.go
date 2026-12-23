// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	namespacepkg "github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"golang.org/x/sync/singleflight"
)

// namespaceStoreRetryDelay is how long a coordinator serves the stores of a
// namespace whose settings stores failed to open before it opens them again.
const namespaceStoreRetryDelay = 10 * time.Second

// coordinatorNamespaces serves a coordinator the stores of the registered
// namespaces that a cache holds. It opens a namespace's settings stores once per
// set of stores the cache holds for it.
type coordinatorNamespaces struct {
	cfg   *config.Config
	cache *file.NamespaceStoreCache

	mu      sync.Mutex
	opened  map[dispatch.NamespaceScope]openedNamespaceStores
	opening singleflight.Group
}

// openedNamespaceStores are the coordinator stores built from source. When
// some failed to open, retryAt is when they are opened again.
type openedNamespaceStores struct {
	source  *file.NamespaceStores
	stores  *coordinator.NamespaceStores
	retryAt time.Time
}

// coordinatorNamespaceSource returns the coordinator's source of the stores
// that cache holds, or nil while namespaces are off and there is no cache.
func coordinatorNamespaceSource(cfg *config.Config, cache *file.NamespaceStoreCache) coordinator.NamespaceSource {
	if cache == nil {
		return nil
	}
	return &coordinatorNamespaces{cfg: cfg, cache: cache, opened: make(map[dispatch.NamespaceScope]openedNamespaceStores)}
}

func (p *coordinatorNamespaces) Stores(ctx context.Context, scope dispatch.NamespaceScope) (*coordinator.NamespaceStores, error) {
	namespace := p.cache.Default()
	if scope.ID != "" {
		var ok bool
		if namespace, ok = p.cache.Get(scope.ID); !ok {
			return nil, fmt.Errorf("namespace %s is not registered, or its stores are not open yet", scope.ID)
		}
		// The default namespace is addressed by the empty ID alone, so its
		// runs have one key for locks and leases.
		if namespace == p.cache.Default() {
			return nil, fmt.Errorf("namespace %s is the default namespace, which calls address without an ID", scope.ID)
		}
	}
	runs := namespace
	if scope.Library {
		if runs = namespace.Library(); runs == nil {
			return nil, fmt.Errorf("namespace %s has no library stores", scope.ID)
		}
	}

	p.mu.Lock()
	opened, ok := p.opened[scope]
	p.mu.Unlock()
	if ok && opened.source == runs && (opened.retryAt.IsZero() || time.Now().Before(opened.retryAt)) {
		return opened.stores, nil
	}
	// Stores open without the lock, so a slow open delays no other namespace,
	// and once per scope however many calls wait for them.
	stores, _, _ := p.opening.Do(fmt.Sprintf("%s\x00%t", scope.ID, scope.Library), func() (any, error) {
		name := p.namespaceName(ctx, scope.ID)
		stores, complete := openCoordinatorStores(ctx, p.cfg, name, namespace, runs)
		complete = complete && name != ""
		opened := openedNamespaceStores{source: runs, stores: stores}
		if !complete {
			opened.retryAt = time.Now().Add(namespaceStoreRetryDelay)
		}
		p.mu.Lock()
		p.opened[scope] = opened
		p.mu.Unlock()
		return stores, nil
	})
	return stores.(*coordinator.NamespaceStores), nil
}

func (p *coordinatorNamespaces) Namespaces() []dispatch.NamespaceScope {
	defaults := p.cache.Default()
	var scopes []dispatch.NamespaceScope
	held := make(map[string]bool)
	for _, id := range p.cache.IDs() {
		held[id] = true
		if stores, ok := p.cache.Get(id); ok && stores != defaults {
			scopes = append(scopes, dispatch.NamespaceScope{ID: id})
		}
	}
	// Forget the stores of the namespaces the cache released.
	p.mu.Lock()
	for scope := range p.opened {
		if scope.ID != "" && !held[scope.ID] {
			delete(p.opened, scope)
		}
	}
	p.mu.Unlock()
	return scopes
}

// namespaceName returns the name of the registered namespace with id, the
// default namespace's for the empty ID, or "" when the registry has none.
func (p *coordinatorNamespaces) namespaceName(ctx context.Context, id string) string {
	if id == "" {
		return namespacepkg.DefaultName
	}
	listed, _ := p.cache.Namespaces()
	for _, registered := range listed {
		if registered.ID == id {
			return registered.Name
		}
	}
	// The cache serves a namespace's stores just before it lists the namespace.
	registered, err := namespaceregistry.New(p.cfg.Paths.DataDir).GetByID(ctx, id)
	if err != nil {
		return ""
	}
	return registered.Name
}

// openCoordinatorStores returns the coordinator stores of the runs that
// runs records, with the settings of namespace, called name, whose runs they
// are, and whether every store opened.
func openCoordinatorStores(ctx context.Context, cfg *config.Config, name string, namespace, runs *file.NamespaceStores) (*coordinator.NamespaceStores, bool) {
	stores := &coordinator.NamespaceStores{
		Name:                     name,
		DAGRunRepository:         runs.DAGRunRepository,
		LogDir:                   runs.Paths.LogDir,
		ArtifactDir:              runs.Paths.ArtifactDir,
		StateStore:               runs.StateStore,
		DAGRepository:            namespace.DAGRepository,
		SecretStore:              namespace.SecretStore(ctx),
		ProfileStore:             namespace.ProfileStore(ctx),
		AgentSessionCleanupQueue: runs.AgentSessionCleanupQueue,
		EventService:             newEventService(ctx, cfg, namespace.Paths.EventStoreDir),
		// A library DAG reads the skills of the namespace that runs it.
		SkillsDir: filepath.Join(namespace.Paths.DAGsDir, spec.SkillsDirName),
	}
	if cfg.WorkloadIdentityEnabled {
		stores.IdentitySigner = runs.IdentitySigner()
	}
	complete := stores.SecretStore != nil && stores.ProfileStore != nil &&
		(stores.EventService != nil || !cfg.EventStore.Enabled)
	if inventories, err := namespace.CachedInventoryStore(); err != nil {
		complete = false
		logger.Warn(ctx, "Node inventory of a namespace is unavailable", tag.Dir(namespace.Paths.StateDir), tag.Error(err))
	} else {
		stores.NodeInventory = inventories
	}
	if hostKeys, err := namespace.HostKeyStore(); err != nil {
		complete = false
		logger.Warn(ctx, "Trusted host keys of a namespace are unavailable", tag.Dir(namespace.Paths.StateDir), tag.Error(err))
	} else {
		stores.TrustedHostKeys = hostKeys
	}
	return stores, complete
}
