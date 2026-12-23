// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package file creates file-backed dependencies for the frontend service.
package file

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/audit"
	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/generic"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/google"
	"github.com/dagucloud/dagu/v2/internal/connection/connect/mcpauth"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/mailauth"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/connection/modelcatalog"
	"github.com/dagucloud/dagu/v2/internal/connection/statusevent"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
	filebaseconfig "github.com/dagucloud/dagu/v2/internal/persis/file/baseconfig"
	filecalendar "github.com/dagucloud/dagu/v2/internal/persis/file/calendar"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	filewiki "github.com/dagucloud/dagu/v2/internal/persis/file/wiki"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// NewStores creates the file-backed stores used by the frontend service from
// the stores every namespace shares and the stores of the namespace it serves.
func NewStores(
	ctx context.Context,
	cfg *config.Config,
	server *persisfile.ServerStores,
	namespace *persisfile.NamespaceSettings,
) (frontend.Stores, error) {
	stores := frontend.Stores{}

	if cfg.EventStore.Enabled {
		store, err := fileeventstore.New(namespace.Paths.EventStoreDir)
		if err != nil {
			return frontend.Stores{}, fmt.Errorf("failed to initialize event store: %w", err)
		}
		stores.Event = eventstore.New(store)
	}

	dagSettingsStore, err := namespace.DAGSettingsStore()
	if err != nil {
		logger.Warn(ctx, "Failed to create DAG settings store", tag.Error(err))
	} else {
		stores.DAGSettings = dagSettingsStore
	}
	stores.Profile = namespace.ProfileStore(ctx)

	if err := initStores(ctx, cfg, server, namespace, &stores); err != nil {
		return frontend.Stores{}, err
	}
	initEncryptedStores(ctx, cfg, server, namespace, &stores)
	return stores, nil
}

func initStores(
	ctx context.Context,
	cfg *config.Config,
	server *persisfile.ServerStores,
	namespace *persisfile.NamespaceSettings,
	stores *frontend.Stores,
) error {
	// Base config edits change every DAG definition, so they signal the
	// scheduler on other hosts the same way DAG edits do.
	changeMarker := filedag.NewChangeMarker(namespace.DAGChangeMarkerPath())
	stores.WorkspaceBaseConfig = func(workspaceName string) (dagsettings.BaseConfigStore, error) {
		return filebaseconfig.New(
			workspace.BaseConfigPath(namespace.Paths.DAGsDir, workspaceName),
			filebaseconfig.WithSkipDefault(true),
			filebaseconfig.WithOnChange(changeMarker.Bump),
		)
	}
	// Calendar edits change the business days of the DAGs that use them.
	if cfg.Paths.CalendarsDir != "" {
		calendarStore, err := server.CalendarStore(filecalendar.WithOnChange(changeMarker.Bump))
		if err != nil {
			return fmt.Errorf("failed to create calendar store: %w", err)
		}
		stores.Calendar = calendarStore
	}
	if cfg.Paths.BaseConfig != "" {
		baseConfigStore, err := filebaseconfig.New(cfg.Paths.BaseConfig, filebaseconfig.WithOnChange(changeMarker.Bump))
		if err != nil {
			logger.Warn(ctx, "Failed to create base config store", tag.Error(err))
		} else {
			stores.BaseConfig = baseConfigStore
		}
	}

	stores.DefaultGitSync = namespace.GitSyncStore
	if cfg.NamespacesEnabled {
		stores.Namespaces = namespaceregistry.New(cfg.Paths.DataDir)
	}

	var apiKeyStore authmodel.APIKeyStore
	if cfg.Server.Auth.Mode == config.AuthModeBuiltin {
		builtinAuth, err := newBuiltinAuth(ctx, cfg, server, namespace)
		if err != nil {
			return fmt.Errorf("failed to initialize builtin auth service: %w", err)
		}
		stores.AuthService = builtinAuth.service
		stores.UserStore = builtinAuth.userStore
		apiKeyStore = builtinAuth.apiKeyStore
		stores.AuthSetupRequired = builtinAuth.setupRequired
		stores.BoundUser = builtinAuth.boundUser
		stores.PublicWebhooks = server.PublicWebhookStore()
	}

	stores.Secret = namespace.SecretStore(ctx)

	wikiStore, err := newWikiStore(cfg)
	if err != nil {
		return fmt.Errorf("failed to create Wiki store: %w", err)
	}
	stores.Wiki = wikiStore
	var wikis *namespaceWikis
	if cfg.NamespacesEnabled && wikiStore != nil {
		// The API addresses the default namespace's wiki.
		wikis = newNamespaceWikis(cfg, stores.Namespaces, wikiStore)
		stores.Wiki = wikis.defaults
		stores.NamespaceWiki = wikis.namespaceStore
		stores.NamespaceWikiDir = wikis.dirOf
	}
	if cfg.NamespacesEnabled {
		// A delete edits the grants through the stores the API serves, so
		// their indexes stay current.
		stores.NamespaceLifecycle = newNamespaceLifecycle(cfg, server, stores.Namespaces, wikis, stores.UserStore, apiKeyStore)
	}

	workspaceStore, err := newWorkspaceStore(cfg, server)
	if err != nil {
		logger.Warn(ctx, "Failed to create workspace store", tag.Error(err))
	} else {
		stores.Workspace = workspaceStore
	}

	if cfg.Server.Audit.Enabled {
		// Without a secret store, no entry is marked masked, so none is sent.
		auditStore, err := server.AuditStore(cfg.Server.Audit.RetentionDays,
			fileaudit.WithMasker(audit.NewMasker(stores.Secret)))
		if err != nil {
			return fmt.Errorf("failed to initialize audit service: failed to create audit store: %w", err)
		}
		stores.Audit = auditStore
	}

	if cfg.WorkloadIdentityEnabled {
		publisher, err := newIdentityPublisher(ctx, server)
		if err != nil {
			return fmt.Errorf("failed to initialize workload identity: %w", err)
		}
		stores.Identity = publisher
		if stores.IdentityProber, err = server.IdentityProber(); err != nil {
			return fmt.Errorf("failed to initialize workload identity: %w", err)
		}
	}

	stores.View = namespace.ViewStore()

	hostKeyStore, err := namespace.HostKeyStore()
	if err != nil {
		return fmt.Errorf("failed to create host key store: %w", err)
	}
	stores.HostKeys = hostKeyStore
	inventoryStore, err := namespace.CachedInventoryStore()
	if err != nil {
		return fmt.Errorf("failed to create inventory store: %w", err)
	}
	stores.Inventory = inventoryStore
	workerNodeStore, err := server.WorkerNodeStore()
	if err != nil {
		return fmt.Errorf("failed to create worker node store: %w", err)
	}
	stores.WorkerNodes = workerNodeStore

	dagPinStore, err := namespace.DAGPinStore()
	if err != nil {
		return fmt.Errorf("failed to create DAG pin store: %w", err)
	}
	stores.DAGPins = dagPinStore

	if cfg.Server.CheckUpdates {
		upgradeStore, err := server.UpgradeCheckStore()
		if err != nil {
			logger.Warn(ctx, "Failed to create upgrade check store", tag.Error(err))
		} else {
			stores.Upgrade = upgradeStore
		}
	}

	return nil
}

// newIdentityPublisher returns the publisher of the server's identity keys. It
// logs a configured issuer that contradicts the pinned one, since every step
// with an identity then fails.
func newIdentityPublisher(ctx context.Context, server *persisfile.ServerStores) (*identity.Publisher, error) {
	minter, err := server.IdentityMinter()
	if err != nil {
		return nil, err
	}
	if _, err := minter.Issuer(ctx); errors.Is(err, identity.ErrIssuerMismatch) {
		logger.Error(ctx, "Steps with an identity cannot run", tag.Error(err))
	}
	return identity.NewPublisher(minter), nil
}

func newWikiStore(cfg *config.Config) (*filewiki.Store, error) {
	if cfg.Paths.WikiDir == "" {
		return nil, nil
	}
	opts := []filewiki.Option{filewiki.WithLegacyLayout(cfg.Paths.WikiDirLegacy)}
	dataDir, err := wikiDataDir(cfg)
	if err != nil {
		return nil, fmt.Errorf("wiki store: %w", err)
	}
	if dataDir != "" {
		opts = append(opts, filewiki.WithDataDir(dataDir))
	}
	wikiStore, err := filewiki.New(cfg.Paths.WikiDir, opts...)
	if err != nil {
		return nil, fmt.Errorf("wiki store: %w", err)
	}
	return wikiStore, nil
}

// wikiDataDir returns the directory in paths.data_dir that holds the
// default wiki's revisions and attachments, or "" without a data directory.
func wikiDataDir(cfg *config.Config) (string, error) {
	if cfg.Paths.DataDir == "" {
		return "", nil
	}
	return selectWikiStoragePath(
		filepath.Join(cfg.Paths.DataDir, "wiki"),
		filepath.Join(cfg.Paths.DataDir, "docs"),
		cfg.Paths.WikiDirLegacy,
	)
}

func selectWikiStoragePath(canonical, legacy string, preferLegacy bool) (string, error) {
	canonicalExists, err := storePathExists(canonical)
	if err != nil {
		return "", err
	}
	legacyExists, err := storePathExists(legacy)
	if err != nil {
		return "", err
	}
	if canonicalExists && legacyExists {
		return "", fmt.Errorf("both %s and %s exist; reconcile them before starting Dagu", canonical, legacy)
	}
	if legacyExists || (!canonicalExists && preferLegacy) {
		return legacy, nil
	}
	return canonical, nil
}

func storePathExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	if parent, parentErr := os.Stat(filepath.Dir(path)); parentErr == nil && !parent.IsDir() {
		return false, nil
	}
	return false, fmt.Errorf("inspect %s: %w", path, err)
}

func newWorkspaceStore(cfg *config.Config, server *persisfile.ServerStores) (*store.WorkspaceStore, error) {
	dir := cfg.Paths.WorkspacesDir
	if dir == "" {
		return nil, fmt.Errorf("workspace store: WorkspacesDir cannot be empty")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("workspace store: create directory %s: %w", dir, err)
	}
	return server.WorkspaceStore()
}

func initEncryptedStores(
	ctx context.Context,
	cfg *config.Config,
	server *persisfile.ServerStores,
	namespace *persisfile.NamespaceSettings,
	stores *frontend.Stores,
) {
	encryptor, err := server.Encryptor()
	if err != nil {
		logger.Warn(ctx, "Failed to prepare encryption for encrypted stores", tag.Error(err))
		logger.Warn(ctx, "Notification settings store is disabled because encrypted storage is not available")
		logger.Warn(ctx, "Incident settings store is disabled because encrypted storage is not available")
		return
	}

	if cfg.ConnectionsEnabled {
		connectEvents := &frontend.ConnectEvents{}
		connections, connectEngine, err := newConnectEngine(ctx, cfg, server, encryptor, connectEvents, stores)
		if err != nil {
			logger.Warn(ctx, "Failed to create connect engine", tag.Error(err))
		} else {
			stores.Connections = connections
			stores.Connect = connectEngine
			stores.ConnectEvents = connectEvents
		}
	} else {
		stores.StoredConnections = server.StoredConnectionStore
	}

	remoteNodeStore, err := newRemoteNodeStore(cfg, server, encryptor)
	if err != nil {
		logger.Warn(ctx, "Failed to create remote node store", tag.Error(err))
	} else {
		stores.RemoteNode = remoteNodeStore
	}

	notificationStore, err := namespace.NotificationStore()
	if err != nil {
		logger.Warn(ctx, "Failed to create notification settings store", tag.Error(err))
	} else {
		stores.Notification = notificationStore
		stateFile := namespace.NotificationStateFile()
		stores.NotificationState = filemonitor.NewStateStore(stateFile)
		stores.NewNotificationLease = newMonitorLease(stateFile)
	}

	incidentStore, err := namespace.IncidentStore()
	if err != nil {
		logger.Warn(ctx, "Failed to create incident settings store", tag.Error(err))
	} else {
		stores.Incident = incidentStore
		stateFile := namespace.IncidentStateFile()
		stores.IncidentState = filemonitor.NewStateStore(stateFile)
		stores.NewIncidentLease = newMonitorLease(stateFile)
	}
}

// connectionEventsOf returns the service that receives the status changes
// of the connections that owner holds. While namespaces are on, those of a
// namespace other than the default one go to that namespace's store, where
// its notification monitor sends them through its routes. The rest, and
// the changes of apps and of the notification connection, go to server,
// the default namespace's.
func connectionEventsOf(cfg *config.Config, server *eventstore.Service, owner string) *eventstore.Service {
	if server == nil || !cfg.NamespacesEnabled || owner == "" || strings.EqualFold(owner, namespace.DefaultName) {
		return server
	}
	paths, err := persisfile.NamespaceStorePaths(cfg, owner)
	if err != nil {
		slog.Default().Warn("Failed to find the event store of a connection's namespace", slog.String("namespace", owner), tag.Error(err))
		return nil
	}
	store, err := fileeventstore.New(paths.EventStoreDir)
	if err != nil {
		slog.Default().Warn("Failed to open the event store of a connection's namespace", slog.String("namespace", owner), tag.Error(err))
		return nil
	}
	return eventstore.New(store)
}

// newConnectEngine returns the server's connection store, which reports
// each status change and removal to events, and an engine that runs
// connect sessions over it and reports to events. Providers register as
// they are added. It sets the process's one tool catalog reader, which the
// engine's probes save through, and its one model catalog reader, whose
// reads end with ctx, in stores. The status changes that the server's
// broker, engine, and API make are recorded in the event store and audit
// log of stores.
func newConnectEngine(
	ctx context.Context,
	cfg *config.Config,
	server *persisfile.ServerStores,
	encryptor *crypto.Encryptor,
	events *frontend.ConnectEvents,
	stores *frontend.Stores,
) (connection.Store, *connect.Engine, error) {
	stored, err := server.ConnectionStore()
	if err != nil {
		return nil, nil, err
	}
	// The server's brokers, engine, and API all write through this store,
	// so it sees each change that the server makes.
	connections := connection.WatchStatus(stored, events.Changed)
	serverEvents := stores.Event
	recorder := statusevent.New(statusevent.Config{
		Store: func() (connection.Store, error) { return connections, nil },
		Events: func(owner string) *eventstore.Service {
			return connectionEventsOf(cfg, serverEvents, owner)
		},
		Audit:  auditOpener(stores.Audit),
		Source: eventstore.Source{Service: eventstore.SourceServiceServer},
	})
	stores.RecordConnectionStatus = recorder.Record
	cloud, err := cloudconn.ForServer(server.LicenseStore(ctx), cfg.License.CloudURL)
	if err != nil {
		logger.Warn(ctx, "Connections that Dagu Cloud holds are unavailable", tag.Error(err))
	}
	stores.Cloud = cloud
	// The server runs long, so its broker caches no token: a reconnect or
	// a status change reaches the next request.
	tokens, err := broker.New(broker.Config{
		Store:          connections,
		Locks:          server.ConnectionLocks(),
		OnStatusChange: recorder.Record,
		Cloud:          stores.Cloud,
	})
	if err != nil {
		return nil, nil, err
	}
	stores.ConnectionTokens = tokens
	stores.NotificationConnections, err = mailauth.NewNotificationConnections(connections, server.ConnectionLocks(), recorder.Record)
	if err != nil {
		return nil, nil, err
	}
	static := toolcatalog.NewStaticMCPLister(tokens, mcpprobe.New(nil))
	catalog, err := toolcatalog.New(toolcatalog.Config{
		Store:           connections,
		Locks:           server.ConnectionCatalogLocks(),
		Lister:          toolcatalog.NewMCPLister(tokens, nil),
		Static:          static,
		ConnectionLocks: server.ConnectionLocks(),
	})
	if err != nil {
		return nil, nil, err
	}
	models, err := aigateway.NewModelsReader(tokens)
	if err != nil {
		return nil, nil, err
	}
	refreshAge, readTimeout := cfg.AI.ModelCatalog()
	stores.ModelCatalog, err = modelcatalog.New(modelcatalog.Config{
		Context:      ctx,
		Store:        connections,
		Locks:        server.ConnectionLocks(),
		CatalogLocks: server.ConnectionCatalogLocks(),
		Fetcher:      models,
		RefreshAge:   refreshAge,
		ReadTimeout:  readTimeout,
	})
	if err != nil {
		return nil, nil, err
	}
	googleProvider, err := google.New(google.Config{Catalog: catalog})
	if err != nil {
		return nil, nil, err
	}
	engine, err := connect.New(connect.Config{
		Store: connections,
		Locks: server.ConnectionLocks(),
		Providers: map[connection.Provider]connect.Provider{
			connection.ProviderGoogle: googleProvider,
			connection.ProviderOAuth2: generic.New(),
			connection.ProviderMCP:    mcpauth.New(),
		},
		Encryptor:       encryptor,
		Tokens:          tokens,
		AnyUserConfirms: cfg.Server.Auth.Mode == config.AuthModeNone,
		OnStatusChange:  recorder.Record,
		OnRevoke:        events.Revoked,
	})
	if err != nil {
		return nil, nil, err
	}
	stores.ToolCatalog = catalog
	stores.StaticMCP = static
	return connections, engine, nil
}

// auditOpener returns a Config.Audit over store, or nil while audit
// logging is off.
func auditOpener(store audit.Store) func() (audit.Store, error) {
	if store == nil {
		return nil
	}
	return func() (audit.Store, error) { return store, nil }
}

func newRemoteNodeStore(
	cfg *config.Config,
	server *persisfile.ServerStores,
	encryptor *crypto.Encryptor,
) (*store.RemoteNodeStore, error) {
	dir := cfg.Paths.RemoteNodesDir
	if dir == "" {
		return nil, fmt.Errorf("remote-node store: RemoteNodesDir cannot be empty")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("remote-node store: create directory %s: %w", dir, err)
	}
	return server.RemoteNodeStore(encryptor)
}

func newMonitorLease(stateFile string) func() chatbridge.Lease {
	lockDir := filepath.Clean(stateFile) + ".lock"
	return func() chatbridge.Lease {
		return filemonitor.NewLease(stateFile, &dirlock.LockOptions{
			StaleThreshold: chatbridge.DefaultNotificationLockStaleThreshold,
			RetryInterval:  chatbridge.DefaultNotificationLockStandbyRetryInterval,
			OnWait: func() {
				slog.Info("Notification lock is held by another process; DAG run notifications are on standby",
					slog.String("lock_dir", lockDir),
				)
			},
		})
	}
}

type builtinAuth struct {
	service       *authservice.Service
	userStore     authmodel.UserStore
	apiKeyStore   authmodel.APIKeyStore
	setupRequired bool
	boundUser     *authservice.BoundUser
}

func newBuiltinAuth(
	ctx context.Context,
	cfg *config.Config,
	server *persisfile.ServerStores,
	namespace *persisfile.NamespaceSettings,
) (builtinAuth, error) {
	tokenSecret, err := resolveTokenSecret(ctx, cfg)
	if err != nil {
		return builtinAuth{}, fmt.Errorf("failed to resolve token secret: %w", err)
	}

	userStore, err := server.UserStore()
	if err != nil {
		return builtinAuth{}, fmt.Errorf("failed to create user store: %w", err)
	}

	apiKeyStore, err := server.APIKeyStore()
	if err != nil {
		return builtinAuth{}, fmt.Errorf("failed to create API key store: %w", err)
	}

	webhookEncryptor, encErr := server.Encryptor()
	if encErr != nil {
		logger.Warn(ctx, "Failed to prepare encryption for webhook store", tag.Error(encErr))
	}
	webhookStore, err := namespace.WebhookStore(webhookEncryptor)
	if err != nil {
		return builtinAuth{}, fmt.Errorf("failed to create webhook store: %w", err)
	}

	authSvc := authservice.New(userStore, authservice.Config{
		TokenSecret: tokenSecret,
		TokenTTL:    cfg.Server.Auth.Builtin.Token.TTL,
	},
		authservice.WithAPIKeyStore(apiKeyStore, server.ServiceAccountStore()),
		authservice.WithWebhookStore(webhookStore),
		authservice.WithUserLock(server.UserLock()),
	)
	if err := authSvc.SyncServiceAccounts(ctx); err != nil {
		return builtinAuth{}, fmt.Errorf("failed to sync the service accounts of API keys: %w", err)
	}

	if err := applyConfiguredServiceAccounts(ctx, authSvc, apiKeyStore, server, cfg.Server.Auth.Builtin.ServiceAccounts); err != nil {
		return builtinAuth{}, err
	}

	count, err := authSvc.CountUsers(ctx)
	if err != nil {
		return builtinAuth{}, fmt.Errorf("failed to count users: %w", err)
	}
	setupRequired := count == 0

	if setupRequired && cfg.Server.Auth.Builtin.InitialAdmin.IsConfigured() {
		ia := cfg.Server.Auth.Builtin.InitialAdmin

		lock := dirlock.New(cfg.Paths.UsersDir, &dirlock.LockOptions{
			StaleThreshold: 30 * time.Second,
			RetryInterval:  50 * time.Millisecond,
		})
		if err := lock.Lock(ctx); err != nil {
			return builtinAuth{}, fmt.Errorf("failed to acquire lock for initial admin provisioning: %w", err)
		}
		defer func() { _ = lock.Unlock() }()

		count, err = authSvc.CountUsers(ctx)
		if err != nil {
			return builtinAuth{}, fmt.Errorf("failed to re-check user count: %w", err)
		}

		if count == 0 {
			if _, err := authSvc.CreateUser(ctx, authservice.CreateUserInput{
				Username: ia.Username,
				Password: ia.Password,
				Role:     authmodel.RoleAdmin,
			}); err != nil {
				return builtinAuth{}, fmt.Errorf("failed to auto-provision initial admin user: %w", err)
			}
			logger.Info(ctx, "Auto-provisioned initial admin user")
		}
		setupRequired = false
	}

	boundUser, err := newBoundUser(cfg, server, userStore)
	if err != nil {
		return builtinAuth{}, fmt.Errorf("failed to read the desktop user: %w", err)
	}

	logger.Info(ctx, "Builtin auth initialized", slog.Bool("setupRequired", setupRequired))
	return builtinAuth{service: authSvc, userStore: userStore, apiKeyStore: apiKeyStore, setupRequired: setupRequired, boundUser: boundUser}, nil
}

// applyConfiguredServiceAccounts makes the service accounts that the
// configuration manages match it. With entries, it then reloads the keys,
// since another server may have stored theirs while this one waited for the
// lock.
func applyConfiguredServiceAccounts(
	ctx context.Context,
	authSvc *authservice.Service,
	keys *store.APIKeyStore,
	server *persisfile.ServerStores,
	configured []config.ServiceAccount,
) error {
	accounts := make([]authservice.ConfiguredServiceAccount, len(configured))
	for i, account := range configured {
		accounts[i] = authservice.ConfiguredServiceAccount{
			Name:            account.Name,
			Description:     account.Description,
			Role:            account.Role,
			AllowedSurfaces: account.AllowedSurfaces,
			Key:             account.APIKey,
		}
	}
	if err := authSvc.ApplyConfiguredServiceAccounts(ctx, server.ConfiguredServiceAccountLock(), accounts); err != nil {
		return fmt.Errorf("failed to apply auth.builtin.service_accounts: %w", err)
	}
	if len(accounts) == 0 {
		return nil
	}
	if err := keys.Reindex(ctx); err != nil {
		return fmt.Errorf("failed to reload the API keys: %w", err)
	}
	return nil
}

// newBoundUser returns the desktop user of the desktop service, bound as
// the Dagu Desktop settings record, and nil for any other server.
func newBoundUser(cfg *config.Config, server *persisfile.ServerStores, users authmodel.UserStore) (*authservice.BoundUser, error) {
	if cfg.Desktop == nil || !cfg.Desktop.Service {
		return nil, nil
	}
	var binding *authservice.Binding
	if recorded := cfg.Desktop.User; recorded != nil {
		binding = &authservice.Binding{StoreID: recorded.StoreID, UserID: recorded.UserID}
	}
	return authservice.NewBoundUser(users, server.UserStoreIdentity(), binding)
}

func resolveTokenSecret(ctx context.Context, cfg *config.Config) (authmodel.TokenSecret, error) {
	authDir := filepath.Join(cfg.Paths.DataDir, "auth")

	if cfg.Server.Auth.Builtin.Token.Secret != "" {
		secret, err := authmodel.NewTokenSecretFromString(cfg.Server.Auth.Builtin.Token.Secret)
		if err != nil {
			logger.Warn(ctx, "Invalid token secret from config, falling back to file-based secret", tag.Error(err))
		} else {
			secretPath := filepath.Join(authDir, "token_secret")
			if data, readErr := os.ReadFile(secretPath); readErr == nil { //nolint:gosec // path is constructed from trusted config dir + constant filename
				fileSecret := strings.TrimSpace(string(data))
				if fileSecret != "" && fileSecret != cfg.Server.Auth.Builtin.Token.Secret {
					logger.Warn(ctx, "Token secret in config differs from file-based secret - config value takes priority; "+
						"removing it from config will switch to the file-based secret and invalidate existing sessions",
						slog.String("file", secretPath))
				}
			}
			return secret, nil
		}
	}

	return resolvePersistedTokenSecret(authDir)
}
