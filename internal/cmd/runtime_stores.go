// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/build"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/mailauth"
	"github.com/dagucloud/dagu/v2/internal/connection/statusevent"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/secret/providers"
)

type executionStores struct {
	SecretStore  secret.Store
	ProfileStore profile.Store
	// SecretResolver and ProfileResolver resolve a run's secrets and
	// profiles in the command's namespace alone while namespaces are on. Both
	// are nil while namespaces are off, and a run then adds the layers of the
	// workspace its DAG's label names.
	SecretResolver       providers.ReferenceResolver
	ProfileResolver      profile.RuntimeResolver
	Connections          agent.ConnectionChecker
	MaterializationStore build.MaterializationStore
	Inventory            inventory.Store
	// Nodes finds the nodes of steps with nodes: the inventory nodes and
	// the worker nodes. It is nil without inventories.
	Nodes    runtime.NodeSelector
	HostKeys inventory.HostKeyStore
	// NewIdentitySource makes the source of a run's identity tokens. It is nil
	// while workload identity is off.
	NewIdentitySource func(identity.Run) identity.Source
}

// runtimeStores creates the runtime store bundle for this command context.
func (c *Context) runtimeStores() executionStores {
	inventories := c.runtimeInventoryStore()
	stores := executionStores{
		SecretStore:          c.settings.SecretStore(c),
		ProfileStore:         c.settings.ProfileStore(c),
		MaterializationStore: c.namespaceStores.MaterializationStore,
		Inventory:            inventories,
		HostKeys:             c.runtimeHostKeyStore(),
	}
	if inventories != nil {
		stores.Nodes = inventory.NewNamespaceNodes(inventories, c.runtimeWorkerNodeStore())
	}
	switch {
	case !c.Config.ConnectionsEnabled:
		stores.Connections = agent.NewDisabledConnectionChecker()
	case c.serverStores != nil:
		recorder := c.connectionStatusRecorder(eventstore.SourceServiceCLI)
		stores.Connections = agent.NewStoreConnectionChecker(c.serverStores.ConnectionStore, c.serverStores.ConnectionLocks(),
			c.serverStores.ConnectionCatalogLocks(), recorder.Record)
	}
	if c.Config.WorkloadIdentityEnabled && c.namespaceStores != nil {
		stores.NewIdentitySource = c.namespaceStores.IdentitySigner().Source
	}
	if c.Config.NamespacesEnabled {
		if stores.SecretStore != nil {
			stores.SecretResolver = secret.NewNamespaceReferenceResolver(stores.SecretStore)
		}
		if stores.ProfileStore != nil {
			stores.ProfileResolver = profile.NewNamespaceResolver(stores.ProfileStore, stores.SecretStore)
		}
	}
	return stores
}

// connectionStatusRecorder returns the recorder of the connection status
// changes that this process makes, as service. It opens no store until a
// status changes.
func (c *Context) connectionStatusRecorder(service string) *statusevent.Recorder {
	cfg := statusevent.Config{
		Store:  c.serverStores.ConnectionStore,
		Events: c.connectionEventsOf,
		Source: eventstore.Source{Service: service, Instance: c.EventSourceInstance},
	}
	if c.Config.Server.Audit.Enabled {
		// The masker marks the entries masked, which the cloud audit
		// shipper requires, as the server's store does.
		cfg.Audit = func() (audit.Store, error) {
			store, err := c.serverStores.AuditStore(0, fileaudit.WithMasker(audit.NewMasker(c.settings.SecretStore(c))))
			if err != nil {
				return nil, err
			}
			return store, nil
		}
	}
	return statusevent.New(cfg)
}

// notificationConnections returns where the scheduler's notifications get
// the notification connection and its tokens, or nil while connections are
// off or their store cannot be opened.
func (c *Context) notificationConnections() broker.Connections {
	if !c.Config.ConnectionsEnabled || c.serverStores == nil {
		return nil
	}
	store, err := c.serverStores.ConnectionStore()
	if err == nil {
		var conns broker.Connections
		conns, err = mailauth.NewNotificationConnections(store, c.serverStores.ConnectionLocks(),
			c.connectionStatusRecorder(eventstore.SourceServiceScheduler).Record)
		if err == nil {
			return conns
		}
	}
	logger.Warn(c, "The notification connection is unavailable to the scheduler", tag.Error(err))
	return nil
}

// connectionsFor returns the checker of the connections of a run that
// workerID executes. A run on a worker is not checked against this host's
// connection store, as a worker's in-process runs are not.
func (s executionStores) connectionsFor(workerID string) agent.ConnectionChecker {
	if workerID != "local" {
		return nil
	}
	return s.Connections
}

// subDAGConnections returns the checker of the connections of the sub-DAGs
// that a run of workerID runs in process, which check as their parent does.
func (s executionStores) subDAGConnections(workerID string) func(*ir.DAG) agent.ConnectionChecker {
	checker := s.connectionsFor(workerID)
	if checker == nil {
		return nil
	}
	return func(*ir.DAG) agent.ConnectionChecker { return checker }
}

// newIdentitySourceFor returns what makes the source of the identity tokens of
// a run that workerID executes, or nil for a run on a worker, which signs no
// token.
func (s executionStores) newIdentitySourceFor(workerID string) func(identity.Run) identity.Source {
	if workerID != "local" {
		return nil
	}
	return s.NewIdentitySource
}

// identitySource returns the source of the identity tokens of run, which
// workerID executes, or nil when it has none.
func (s executionStores) identitySource(workerID string, run identity.Run) identity.Source {
	newSource := s.newIdentitySourceFor(workerID)
	if newSource == nil {
		return nil
	}
	return newSource(run)
}

// subDAGSecretResolver returns the resolver a sub-DAG run uses for its
// secrets, or nil when the run builds its own.
func (s executionStores) subDAGSecretResolver() func(*ir.DAG) providers.ReferenceResolver {
	if s.SecretResolver == nil {
		return nil
	}
	return func(*ir.DAG) providers.ReferenceResolver { return s.SecretResolver }
}

// subDAGProfileResolver returns the resolver a sub-DAG run uses for its
// profiles, or nil when the run builds its own.
func (s executionStores) subDAGProfileResolver() func(*ir.DAG) profile.RuntimeResolver {
	if s.ProfileResolver == nil {
		return nil
	}
	return func(*ir.DAG) profile.RuntimeResolver { return s.ProfileResolver }
}

// inventoryStore opens the node inventories of this installation.
func (c *Context) inventoryStore() (inventory.Store, error) {
	return c.settings.InventoryStore()
}

// runtimeInventoryStore returns the node inventories for runs, or nil when
// the backend cannot hold them.
func (c *Context) runtimeInventoryStore() inventory.Store {
	inventories, err := c.inventoryStore()
	if err != nil {
		logger.Warn(c, "Node inventory is unavailable", tag.Error(err))
		return nil
	}
	return inventories
}

// serviceInventoryStore returns the node inventories for a long-running
// service, which keeps them in memory, or nil when the backend cannot hold
// them.
func (c *Context) serviceInventoryStore() inventory.Store {
	s, err := c.settings.CachedInventoryStore()
	if err != nil {
		logger.Warn(c, "Node inventory is unavailable", tag.Error(err))
		return nil
	}
	return s
}

// hostKeyStore opens the host keys trusted for the nodes of this
// installation.
func (c *Context) hostKeyStore() (*store.HostKeyStore, error) {
	return c.settings.HostKeyStore()
}

// workerNodeStore opens the worker nodes of this installation.
func (c *Context) workerNodeStore() (*store.WorkerNodeStore, error) {
	return c.serverStores.WorkerNodeStore()
}

// workerCertificateStore returns the records of worker certificates, or nil
// when the backend cannot hold them.
func (c *Context) workerCertificateStore() persis.WorkerCertificateStore {
	certificates, err := c.serverStores.WorkerCertificateStore()
	if err != nil {
		logger.Warn(c, "Worker certificates are unavailable", tag.Error(err))
		return nil
	}
	return certificates
}

// runtimeWorkerNodeStore returns the worker nodes for runs, or nil when the
// backend cannot hold them.
func (c *Context) runtimeWorkerNodeStore() inventory.WorkerNodeStore {
	workers, err := c.workerNodeStore()
	if err != nil {
		logger.Warn(c, "Worker nodes are unavailable", tag.Error(err))
		return nil
	}
	return workers
}

// runtimeHostKeyStore returns the host keys trusted for nodes, or nil when
// the backend cannot hold them.
func (c *Context) runtimeHostKeyStore() inventory.HostKeyStore {
	keys, err := c.hostKeyStore()
	if err != nil {
		logger.Warn(c, "Trusted host keys are unavailable", tag.Error(err))
		return nil
	}
	return keys
}
