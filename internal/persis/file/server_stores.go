// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
	filecalendar "github.com/dagucloud/dagu/v2/internal/persis/file/calendar"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	fileserviceregistry "github.com/dagucloud/dagu/v2/internal/persis/file/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/upgrade"
)

// ServerStores holds the stores that every namespace shares, kept in
// paths.data_dir whether or not namespaces are on. A store that writes when
// it opens, such as one that needs the encryption key, opens on each call.
type ServerStores struct {
	ServiceRegistry serviceregistry.ServiceRegistry
	// NamespaceReleases records in this process's service registry entries
	// the namespaces whose stores it has released.
	NamespaceReleases         serviceregistry.NamespaceReleaseRecorder
	DispatchTaskStore         dispatch.DispatchTaskStore
	WorkerHeartbeatStore      dispatch.WorkerHeartbeatStore
	DAGRunLeaseStore          dispatch.DAGRunLeaseStore
	LeaseReleases             dispatch.LeaseReleaseWatcher
	ActiveDistributedRunStore dispatch.ActiveDistributedRunStore
	SchedulerPauseStore       schedulerstate.PauseStore
	// RestartBackoffStore holds the default namespace's restart backoff and
	// gives every other namespace's.
	RestartBackoffStore *store.RestartBackoffStore
	// Calendars is the one source of business calendars for every
	// namespace's DAGs.
	Calendars *spec.CalendarSource
	// QueueStore holds the queues defined in config.yaml, which every
	// namespace shares. It is nil while namespaces are off.
	QueueStore *store.ServerQueueStore

	cfg     *config.Config
	backend *Backend
	pauses  *store.SchedulerPauseStore
	owners  *filedag.Owners
	// inPlace reads the registry's records of the files that run in place.
	inPlace namespace.InPlaceRecords

	encryptorMu sync.Mutex
	encryptor   *crypto.Encryptor
}

// NewServerStores opens the stores every namespace shares. It does not
// access the filesystem.
func NewServerStores(cfg *config.Config) *ServerStores {
	backend := newServerBackend(cfg.Paths)
	registry := fileserviceregistry.New(cfg.Paths.ServiceRegistryDir)
	leases := store.NewDAGRunLeaseStore(backend.Collection(persis.CollectionDAGRunLeases))
	activeRuns := store.NewActiveDistributedRunStore(backend.Collection(persis.CollectionActiveDistributedRuns))
	bundles := workspacebundle.NewStore(
		workspacebundle.StoreDir(cfg.Paths.DataDir),
		workspacebundle.DefaultLimits(),
	)
	pauses := store.NewSchedulerPauseStore(backend.Collection(persis.CollectionSchedulerProcess))
	namespaces := namespaceregistry.New(cfg.Paths.DataDir)
	inPlace := namespaces.InPlace(cfg.Paths.NamespacesDir)
	var queues *store.ServerQueueStore
	if cfg.NamespacesEnabled {
		queues = store.NewServerQueueStore(backend.Collection(persis.CollectionQueue))
	}
	return &ServerStores{
		QueueStore:        queues,
		ServiceRegistry:   registry,
		NamespaceReleases: registry,
		DispatchTaskStore: store.NewDispatchTaskStore(
			backend.Collection(persis.CollectionDispatchTasks),
			store.WithDispatchAdmissionLiveness(leases, activeRuns),
			store.WithDispatchTransitionLock(bundles.WithLock),
		),
		WorkerHeartbeatStore:      store.NewWorkerHeartbeatStore(backend.Collection(persis.CollectionWorkerHeartbeats)),
		DAGRunLeaseStore:          leases,
		LeaseReleases:             leaseReleaseWatcher{dir: backend.specs[persis.CollectionDAGRunLeases].dir},
		ActiveDistributedRunStore: activeRuns,
		SchedulerPauseStore:       pauses,
		RestartBackoffStore:       store.NewRestartBackoffStore(backend.Collection(persis.CollectionSchedulerProcess)),
		Calendars:                 spec.NewCalendarSource(cfg.Paths.CalendarsDir),
		cfg:                       cfg,
		backend:                   backend,
		pauses:                    pauses,
		inPlace:                   inPlace,
		owners: filedag.NewOwners(filedag.OwnerDirs{
			DAGsDir:       cfg.Paths.DAGsDir,
			NamespacesDir: cfg.Paths.NamespacesDir,
			Library:       cfg.Paths.AltDAGsDir,
		}, namespaces, inPlace),
	}
}

// DAGOwners tells which namespace or library a DAG file belongs to, by the
// paths and the namespace registry in effect.
func (s *ServerStores) DAGOwners() *filedag.Owners {
	return s.owners
}

// Encryptor returns the encryptor of the server's key, which every namespace
// encrypts its secrets with. It creates the key in paths.data_dir when
// neither DAGU_ENCRYPTION_KEY nor that file holds one.
func (s *ServerStores) Encryptor() (*crypto.Encryptor, error) {
	s.encryptorMu.Lock()
	defer s.encryptorMu.Unlock()
	if s.encryptor != nil {
		return s.encryptor, nil
	}
	key, err := crypto.ResolveKey(s.cfg.Paths.DataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve encryption key: %w", err)
	}
	enc, err := crypto.NewEncryptor(key)
	if err != nil {
		return nil, fmt.Errorf("create encryptor: %w", err)
	}
	s.encryptor = enc
	return enc, nil
}

// LicenseStore opens the store of license activations, creating its
// directory.
func (s *ServerStores) LicenseStore(ctx context.Context) license.ActivationStore {
	return NewLicenseStore(ctx, s.backend.Collection(persis.CollectionLicense))
}

// UserStore opens the users of builtin authentication.
func (s *ServerStores) UserStore() (*store.UserStore, error) {
	return store.NewUserStore(s.backend.Collection(persis.CollectionUsers))
}

// UserLock returns the lock that serializes changes across the users of
// builtin authentication, honored by every server sharing the data
// directory.
func (s *ServerStores) UserLock() persis.Lock {
	return s.backend.Lock(persis.CollectionUsers)
}

// Users reads the users of builtin authentication once, creating nothing.
func (s *ServerStores) Users(ctx context.Context) ([]*auth.User, error) {
	return store.ListUsers(ctx, s.backend.Collection(persis.CollectionUsers))
}

// ConfiguredServiceAccountLock returns the lock under which a server applies
// the service accounts of its configuration, honored by every server sharing
// the data directory. Writes of single API keys never take it, so it can be
// held across them.
func (s *ServerStores) ConfiguredServiceAccountLock() persis.Lock {
	return s.backend.Lock(persis.CollectionAPIKeys)
}

// APIKeyStore opens the API keys.
func (s *ServerStores) APIKeyStore() (*store.APIKeyStore, error) {
	return store.NewAPIKeyStore(s.backend.Collection(persis.CollectionAPIKeys))
}

// ServiceAccountStore opens the service accounts.
func (s *ServerStores) ServiceAccountStore() *store.ServiceAccountStore {
	return store.NewServiceAccountStore(
		s.backend.Collection(persis.CollectionServiceAccounts),
		s.backend.Lock(persis.CollectionServiceAccounts),
	)
}

// PublicWebhookStore opens the relay's status and each public webhook URL's
// deliveries.
func (s *ServerStores) PublicWebhookStore() *store.PublicWebhookStore {
	return store.NewPublicWebhookStore(s.backend.Collection(persis.CollectionPublicWebhooks))
}

// WorkspaceStore opens the workspaces.
func (s *ServerStores) WorkspaceStore() (*store.WorkspaceStore, error) {
	return store.NewWorkspaceStore(s.backend.Collection(persis.CollectionWorkspaces))
}

// RemoteNodeStore opens the remote nodes, whose credentials enc encrypts.
func (s *ServerStores) RemoteNodeStore(enc *crypto.Encryptor) (*store.RemoteNodeStore, error) {
	return store.NewRemoteNodeStore(s.backend.Collection(persis.CollectionRemoteNodes), enc)
}

// WorkerNodeStore opens the worker nodes, which it reports with their
// heartbeats.
func (s *ServerStores) WorkerNodeStore() (*store.WorkerNodeStore, error) {
	return store.NewWorkerNodeStore(s.backend.Collection(persis.CollectionWorkerNodes), s.WorkerHeartbeatStore)
}

// WorkerInviteStore opens the invites that admit worker enrollments.
func (s *ServerStores) WorkerInviteStore() (*store.WorkerInviteStore, error) {
	return store.NewWorkerInviteStore(s.backend.Collection(persis.CollectionWorkerInvites))
}

// WorkerCertificateStore opens the records of issued worker certificates.
func (s *ServerStores) WorkerCertificateStore() (*store.WorkerCertificateStore, error) {
	return store.NewWorkerCertificateStore(s.backend.Collection(persis.CollectionWorkerCertificates))
}

// UpgradeCheckStore opens the cache of upgrade checks, creating its
// directory.
func (s *ServerStores) UpgradeCheckStore() (upgrade.CacheStore, error) {
	return NewUpgradeCheckStore(s.cfg, s.backend.Collection(persis.CollectionUpgradeCheck))
}

// AuditStore opens the audit log, which drops entries older than
// retentionDays, unless it is zero.
func (s *ServerStores) AuditStore(retentionDays int, opts ...fileaudit.Option) (*fileaudit.Store, error) {
	return fileaudit.New(fileaudit.Dir(s.cfg.Paths.AdminLogsDir), retentionDays, opts...)
}

// CalendarStore opens the business calendars for editing, creating their
// directory.
func (s *ServerStores) CalendarStore(opts ...filecalendar.Option) (*filecalendar.Store, error) {
	return filecalendar.New(s.cfg.Paths.CalendarsDir, opts...)
}

// StoredConnectionStore opens the connection store when its connections
// directory exists, and returns nil, creating nothing, when it does not.
func (s *ServerStores) StoredConnectionStore() (connection.Store, error) {
	if col, ok := s.backend.Collection(persis.CollectionConnections).(*Collection); ok {
		if _, err := os.Stat(col.dir); errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
	}
	return s.ConnectionStore()
}

// ConnectionStore opens the store of OAuth apps, connections, their token
// state, and their tool catalogs, encrypted with the server's key. It
// creates the directories of the apps and the notification connection.
// While namespaces are on, each namespace's connections are in its settings
// directory, and a connection's owner is its namespace.
func (s *ServerStores) ConnectionStore() (connection.Store, error) {
	var st connection.Store
	var err error
	if s.cfg.NamespacesEnabled {
		st, err = s.namespaceConnectionStore(namespaceregistry.New(s.cfg.Paths.DataDir))
	} else {
		st, err = s.serverConnectionStore()
	}
	if err != nil {
		return nil, err
	}
	return st, nil
}

// serverConnectionStore opens the store of the connections in
// paths.data_dir.
func (s *ServerStores) serverConnectionStore() (*store.ConnectionStore, error) {
	enc, err := s.Encryptor()
	if err != nil {
		return nil, err
	}
	return NewConnectionStore(
		s.backend.Collection(persis.CollectionOAuthApps),
		s.backend.Collection(persis.CollectionConnections),
		s.backend.Collection(persis.CollectionConnectionTokens),
		s.backend.Collection(persis.CollectionConnectionCatalogs),
		s.backend.Lock(persis.CollectionConnections),
		enc,
	)
}

// namespaceConnectionStore opens the store of the connections while namespaces
// are on, with the namespaces that registry holds.
func (s *ServerStores) namespaceConnectionStore(registry namespace.Registry) (*namespaceConnections, error) {
	server, err := s.serverConnectionStore()
	if err != nil {
		return nil, err
	}
	enc, err := s.Encryptor()
	if err != nil {
		return nil, err
	}
	return &namespaceConnections{
		server:     server,
		apps:       s.backend.Collection(persis.CollectionOAuthApps),
		cfg:        s.cfg,
		registry:   registry,
		enc:        enc,
		namespaces: make(map[string]*store.ConnectionStore),
	}, nil
}
