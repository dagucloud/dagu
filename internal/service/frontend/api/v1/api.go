// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sync/singleflight"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/a2apub"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/backfill"
	"github.com/dagucloud/dagu/v2/internal/cloudaccess"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/cloudreport"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/connection/modelcatalog"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/dagpin"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dagsettings"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	incidentmodel "github.com/dagucloud/dagu/v2/internal/incident"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	profilepkg "github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/remotenode"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/samples"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/api/pathutil"
	frontendauth "github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
	incidentservice "github.com/dagucloud/dagu/v2/internal/service/incident"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
	notificationservice "github.com/dagucloud/dagu/v2/internal/service/notification"
	"github.com/dagucloud/dagu/v2/internal/service/resource"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/tunnel"
	"github.com/dagucloud/dagu/v2/internal/view"
	"github.com/dagucloud/dagu/v2/internal/wiki"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/dagucloud/dagu/v2/internal/workspace/deprecation"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	oapimiddleware "github.com/oapi-codegen/nethttp-middleware"
	"github.com/prometheus/client_golang/prometheus"
)

var _ api.StrictServerInterface = (*API)(nil)

var loadBaseOpenAPISpec = sync.OnceValues(api.GetSpec)

type API struct {
	dagRepository        *persis.DAGRepository
	dagRunRepository     *persis.DAGRunRepository
	artifactRepository   *persis.ArtifactRepository
	dagRunMgr            runtime.Manager
	queueStore           queue.QueueStore
	sharedQueues         queue.SharedQueues // Queues defined in config.yaml, while namespaces are on
	procRepository       processRepository
	dagRunLeaseStore     dispatch.DAGRunLeaseStore
	workerHeartbeatStore dispatch.WorkerHeartbeatStore
	workerCertificates   persis.WorkerCertificateStore
	remoteNodeResolver   *remotenode.Resolver
	remoteNodeStore      remotenode.Store
	logEncodingCharset   string
	config               *config.Config
	metricsRegistry      *prometheus.Registry
	coordinatorCli       coordinator.Client
	serviceRegistry      serviceregistry.ServiceRegistry
	subCmdBuilder        *launcher.SubCmdBuilder
	resourceService      resourceMonitor
	authService          AuthService
	externalAuthz        *extauthz.Authorizer
	auditService         *audit.Service
	eventService         *eventstore.Service
	incidentService      IncidentService
	notificationService  NotificationService
	syncService          SyncService
	tunnelService        *tunnel.Service
	defaultExecMode      config.ExecutionMode
	dagWritesDisabled    atomic.Bool // True when git sync read-only mode is active
	baseConfigStore      dagsettings.BaseConfigStore
	// samplesReader opens a samples store; nil means samples.OpenReader.
	samplesReader        func(dir string) samples.Reader
	calendarStore        persis.CalendarStore
	dagSettingsStore     dagsettings.Store
	dagPinStore          dagpin.Store
	wikiStore            wiki.PageStore
	workspaceWikiMu      sync.RWMutex
	secretStore          secretpkg.Store
	connectionStore      connection.Store
	cloud                *cloudconn.Client
	identity             *identity.Publisher
	identityUploader     *cloudidentity.Uploader
	identityProber       *probe.Prober
	sandboxes            SandboxHost // nil while the server serves no sandboxes
	storedConnections    func() (connection.Store, error)
	connectEngine        *connect.Engine
	toolCatalog          *toolcatalog.Reader
	staticMCP            *toolcatalog.StaticMCPLister // opens Try it calls of static mcp connections
	modelCatalog         *modelcatalog.Reader
	toolCalls            toolCalls // Try it calls in flight
	connectionStatus     func(context.Context, broker.StatusChange)
	attention            attentionCounts
	publicURL            func() string // The server's usable public URL, or empty
	profileStore         profilepkg.Store
	viewStore            view.Store
	inventoryStore       inventory.Store
	hostKeyStore         inventory.HostKeyStore
	workerNodeStore      inventory.WorkerNodeStore
	licenseManager       *license.Manager
	publicWebhookStore   publicwebhook.Store
	webhookNamespaces    WebhookNamespaces
	cloudReport          CloudReportService
	cloudAccess          CloudAccessService
	apiKeyWriteMu        sync.Mutex // Serializes API key writes, so each checks the state it changes
	workspaceStore       workspace.Store
	namespaceAccess      *namespaceaccess.Checker
	namespaceLifecycle   NamespaceLifecycle
	runLogDir            string                   // Logs of the runs that the API queues
	runArtifactDir       string                   // Artifacts of the runs that the API queues
	baseConfigFallback   []string                 // The base config while paths.base_config does not exist
	namespaceRequests    *namespaceaccess.Checker // Decides the namespaces a request may name
	namespaceAPIs        func(namespace.Namespace) (*API, bool)
	libraryAPIs          func(namespace.Namespace) (*API, bool)
	namespaceDAGs        func(namespace.Namespace) (*persis.DAGRepository, bool)
	routesOnce           sync.Once // Builds routes, which serve the API while namespaces are on
	routes               http.Handler
	a2aOnce              sync.Once        // Builds a2aAgents on first use
	a2aAgents            *a2apub.Registry // The A2A publishing files of the API's namespace
	a2aErr               error            // Why a2aAgents could not be built
	leaseStaleThreshold  time.Duration
	runSortDAGLimit      int
	activityPageLimit    int       // Runs on an activity page; zero is activityPageSize
	activityLiveReads    int       // Status reads for live runs; zero is activityLiveRunReads
	activityQueueBounds  queueScan // Activity queue reads; zero is activityQueueScan
	queueItemsScanLimit  int       // Records one queue item list scans; zero is queueItemsScanCap
	queuesPageBounds     queueScan // Queues page reads; zero is queuesPageScan's caps
	schedulerStateStore  schedulerstate.Store
	backfillStore        backfill.Store
	schedulerPauseStore  schedulerstate.PauseStore
	selfUpgrader         SelfUpgrader
	dagMutationNotifier  func(fileName string)
	wikiMutationNotifier func()
	baseConfigProvider   dagsettings.BaseConfigProvider
	oidcRoleMapping      func() config.OIDCRoleMapping
	openCodeHost         *opencodehost.Host
	// admission refuses the requests that would admit a run while it is
	// closed; nil admits them.
	admission            *intake.Gate
	workspaceDeprecation deprecation.Sources
	serviceDAGFailures   failureStreaks
	serviceDAGReads      serviceDAGDirectoryReads
	activities           activityCache
	activityReads        singleflight.Group
	runChanges           runChanges
	runNotices           runNotices
	runListings          runListings
	restartBackoffStore  schedulerstate.RestartBackoffStore
	periodStore          schedulerstate.PeriodStore
	process              serverProcess // What health reports of the server process
	// socketUser gives the user that a request on the local socket without
	// a credential acts as, or is nil.
	socketUser frontendauth.SocketUser
	// desktopUser is the desktop user of the desktop service, or nil.
	desktopUser DesktopUser
}

type processRepository interface {
	WithLock(ctx context.Context, groupName string, fn func() error) error
	CountAliveByDAGName(ctx context.Context, groupName, dagName string) (int, error)
	IsAttemptAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef, attemptID string) (bool, error)
	ListAllAlive(ctx context.Context) (map[string][]ir.DAGRunRef, error)
}

// resourceMonitor serves the system resource samples the server collects.
type resourceMonitor interface {
	GetHistory(duration time.Duration) *resource.ResourceHistory
	DiskUsedPercent() (float64, bool)
}

type NotificationService interface {
	GetByDAGName(ctx context.Context, dagName string) (*notificationmodel.Settings, error)
	Save(ctx context.Context, settings *notificationmodel.Settings, updatedBy string) (*notificationmodel.Settings, error)
	DeleteByDAGName(ctx context.Context, dagName string) error
	GetWorkspaceSettings(ctx context.Context) (*notificationmodel.WorkspaceSettings, error)
	SaveWorkspaceSettings(ctx context.Context, settings *notificationmodel.WorkspaceSettings, updatedBy string) (*notificationmodel.WorkspaceSettings, error)
	GetRouteSet(ctx context.Context, scope notificationmodel.RouteScope, workspace string) (*notificationmodel.RouteSet, error)
	ListRouteSets(ctx context.Context) ([]*notificationmodel.RouteSet, error)
	SaveRouteSet(ctx context.Context, routeSet *notificationmodel.RouteSet, updatedBy string) (*notificationmodel.RouteSet, error)
	ListChannels(ctx context.Context) ([]*notificationmodel.Channel, error)
	GetChannel(ctx context.Context, channelID string) (*notificationmodel.Channel, error)
	SaveChannel(ctx context.Context, channel *notificationmodel.Channel, updatedBy string) (*notificationmodel.Channel, error)
	DeleteChannel(ctx context.Context, channelID string) error
	// CheckChannelUnused returns an error wrapping ErrChannelInUse when the
	// service's settings or routes name the channel.
	CheckChannelUnused(ctx context.Context, channelID string) error
	SendChannelTest(ctx context.Context, channelID string, opts ...notificationservice.TestOption) ([]notificationservice.TestResult, error)
	SendTest(ctx context.Context, dagName, targetID string, eventType eventstore.EventType, opts ...notificationservice.TestOption) ([]notificationservice.TestResult, error)
	CommandChannelsEnabled() bool
}

type IncidentService interface {
	ListProviders(ctx context.Context) ([]*incidentmodel.Provider, error)
	GetProvider(ctx context.Context, providerID string) (*incidentmodel.Provider, error)
	SaveProvider(ctx context.Context, provider *incidentmodel.Provider, updatedBy string) (*incidentmodel.Provider, error)
	DeleteProvider(ctx context.Context, providerID string) error
	// CheckProviderUnused returns an error wrapping ErrProviderInUse when
	// the service's policy sets name the provider.
	CheckProviderUnused(ctx context.Context, providerID string) error
	GetPolicySet(ctx context.Context, scope incidentmodel.PolicyScope, workspaceName, dagName string) (*incidentmodel.PolicySet, error)
	ListPolicySets(ctx context.Context) ([]*incidentmodel.PolicySet, error)
	SavePolicySet(ctx context.Context, policySet *incidentmodel.PolicySet, updatedBy string) (*incidentmodel.PolicySet, error)
	DeletePolicySet(ctx context.Context, scope incidentmodel.PolicyScope, workspaceName, dagName string) error
	SendProviderTest(ctx context.Context, providerID string, opts ...incidentservice.TestOption) (*incidentservice.TestResult, error)
}

// CloudReportService lets administrators see and choose what the server
// reports to Dagu Console.
type CloudReportService interface {
	Status(ctx context.Context) (cloudreport.Status, error)
	SetLevel(ctx context.Context, level config.ReportLevel) error
	DismissNotice(ctx context.Context) error
}

// CloudAccessService lets administrators see and choose how far calls from
// Dagu Cloud may go on the server, and see whether they reach it.
type CloudAccessService interface {
	Status(ctx context.Context) (cloudaccess.Status, error)
	Set(ctx context.Context, level *config.RemoteAccessLevel, approvals *bool) error
	State() cloudaccess.State
	LastCall(ctx context.Context) (cloudaccess.LastCall, bool, error)
}

// AuthService defines the interface for authentication operations.
// This allows the API to work with or without auth service being configured.
type AuthService interface {
	Authenticate(ctx context.Context, username, password string) (*auth.User, error)
	GenerateToken(user *auth.User) (*authservice.TokenResult, error)
	GetUserFromToken(ctx context.Context, token string) (*auth.User, error)
	CreateUser(ctx context.Context, input authservice.CreateUserInput) (*auth.User, error)
	GetUser(ctx context.Context, id string) (*auth.User, error)
	ListUsers(ctx context.Context) ([]*auth.User, error)
	UpdateUser(ctx context.Context, id string, input authservice.UpdateUserInput) (*auth.User, error)
	DeleteUser(ctx context.Context, id string, currentUserID string) error
	ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error
	ResetPassword(ctx context.Context, userID, newPassword string) error
	// API Key management
	CreateAPIKey(ctx context.Context, input authservice.CreateAPIKeyInput, creatorID string) (*authservice.CreateAPIKeyResult, error)
	GetAPIKey(ctx context.Context, id string) (*auth.APIKey, error)
	ListAPIKeys(ctx context.Context) ([]*auth.APIKey, error)
	UpdateAPIKey(ctx context.Context, id string, input authservice.UpdateAPIKeyInput) (*auth.APIKey, error)
	DeleteAPIKey(ctx context.Context, id string) error
	ValidateAPIKey(ctx context.Context, keySecret string) (*auth.APIKey, error)
	HasAPIKeyStore() bool
	// Service account management
	ListServiceAccounts(ctx context.Context) ([]*authservice.ServiceAccountWithKeys, error)
	GetServiceAccount(ctx context.Context, id string) (*auth.ServiceAccount, error)
	ServiceAccountKeys(ctx context.Context, account *auth.ServiceAccount) (*authservice.ServiceAccountWithKeys, error)
	CreateServiceAccount(ctx context.Context, input authservice.CreateServiceAccountInput, creatorID string) (*auth.ServiceAccount, error)
	UpdateServiceAccount(ctx context.Context, id string, input authservice.UpdateServiceAccountInput) (*auth.ServiceAccount, error)
	DeleteServiceAccount(ctx context.Context, id string) error
	CreateServiceAccountKey(ctx context.Context, accountID string, input authservice.CreateServiceAccountKeyInput, creatorID string) (*authservice.CreateAPIKeyResult, error)
	// Webhook management
	CreateWebhook(ctx context.Context, dagName, creatorID string) (*authservice.CreateWebhookResult, error)
	GetWebhookByDAGName(ctx context.Context, dagName string) (*auth.Webhook, error)
	ListWebhooks(ctx context.Context) ([]*auth.Webhook, error)
	DeleteWebhook(ctx context.Context, dagName string) error
	RegenerateWebhookToken(ctx context.Context, dagName string) (*authservice.CreateWebhookResult, error)
	EnableWebhookHMAC(ctx context.Context, dagName string, authMode auth.WebhookAuthMode, enforcementMode auth.WebhookHMACEnforcementMode) (*authservice.WebhookHMACSecretResult, error)
	ConfigureWebhookHMAC(ctx context.Context, dagName string, authMode auth.WebhookAuthMode, enforcementMode auth.WebhookHMACEnforcementMode) (*auth.Webhook, error)
	ConfigureWebhookProfiles(ctx context.Context, dagName string, allowedProfiles []string) (*auth.Webhook, error)
	CreateWebhookProfileToken(ctx context.Context, dagName, name, profile, creatorID string) (*authservice.CreateWebhookResult, error)
	RevokeWebhookProfileToken(ctx context.Context, dagName, tokenID string) (*auth.Webhook, error)
	RegenerateWebhookHMACSecret(ctx context.Context, dagName string) (*authservice.WebhookHMACSecretResult, error)
	DisableWebhookHMAC(ctx context.Context, dagName string) (*auth.Webhook, error)
	AuthorizeWebhookRequest(ctx context.Context, input authservice.AuthorizeWebhookRequestInput) (*authservice.WebhookAuthorization, error)
	ToggleWebhook(ctx context.Context, dagName string, enabled bool) (*auth.Webhook, error)
	ValidateWebhookToken(ctx context.Context, dagName, token string) (*auth.Webhook, error)
	HasWebhookStore() bool
	EnablePublicWebhook(ctx context.Context, dagName string) (*auth.Webhook, error)
	DisablePublicWebhook(ctx context.Context, dagName string) (*auth.Webhook, error)
	RegeneratePublicWebhookToken(ctx context.Context, dagName string) (*auth.Webhook, error)
	ConfigurePublicWebhookSender(ctx context.Context, dagName string, input authservice.PublicWebhookSenderInput) (*authservice.PublicWebhookSenderResult, error)
	// Setup
	CountUsers(ctx context.Context) (int64, error)
}

// APIOption is a functional option for configuring the API.
type APIOption func(*API)

// WithAuthService returns an APIOption that sets the API's AuthService.
// When applied, the provided AuthService will be used by API methods and middleware; passing nil disables authentication.
func WithAuthService(as AuthService) APIOption {
	return func(a *API) {
		a.authService = as
	}
}

// WithSocketUser makes a request on the local socket without a credential act
// as the user that socketUser gives, under builtin authentication.
func WithSocketUser(socketUser frontendauth.SocketUser) APIOption {
	return func(a *API) {
		a.socketUser = socketUser
	}
}

// WithAuditService returns an APIOption that sets the API's AuditService.
func WithAuditService(as *audit.Service) APIOption {
	return func(a *API) {
		a.auditService = as
	}
}

// WithEventService returns an APIOption that sets the API's event service.
func WithEventService(es *eventstore.Service) APIOption {
	return func(a *API) {
		a.eventService = es
	}
}

// WithRunListingReuse lets the live run lists and activity reuse the runs
// they read while the run events are followed, until ctx ends, and while
// runsWithoutEvents reports no process that writes the runs without run
// events. It has no effect while the configuration may give the other
// processes that write the runs another event store. Only an API whose
// event service records the run events of the writes that the server makes
// to its runs may take it.
func WithRunListingReuse(ctx context.Context, runsWithoutEvents func() bool) APIOption {
	return func(a *API) {
		if paths := a.config.Paths; paths.EventStoreApart {
			logger.Info(ctx, "Live run lists read the runs at each refetch, as other processes that write them may record their run events elsewhere; "+
				"set paths.event_store_dir to the event store that every process writing these runs uses, so that the lists can reuse what they read",
				slog.String("dag_runs_dir", paths.DAGRunsDir), slog.String("event_store_dir", paths.EventStoreDir))
			return
		}
		a.runListings.reuse = true
		a.runListings.runsWithoutEvents = runsWithoutEvents
		a.runListings.logUnreported = func() {
			logger.Warn(ctx, "A run changed without a run event that this server reads; live run lists read the runs at each refetch for a while",
				slog.Duration("for", runListingUnreportedOff))
		}
		context.AfterFunc(ctx, a.runListings.close)
	}
}

func WithNotificationService(ns NotificationService) APIOption {
	return func(a *API) {
		a.notificationService = ns
	}
}

func WithIncidentService(is IncidentService) APIOption {
	return func(a *API) {
		a.incidentService = is
	}
}

// WithSyncService returns an APIOption that sets the API's SyncService.
func WithSyncService(ss SyncService) APIOption {
	return func(a *API) {
		a.syncService = ss
	}
}

// WithTunnelService returns an APIOption that sets the API's TunnelService.
func WithTunnelService(ts *tunnel.Service) APIOption {
	return func(a *API) {
		a.tunnelService = ts
	}
}

// WithBaseConfigStore returns an APIOption that sets the API's base config store.
func WithBaseConfigStore(store dagsettings.BaseConfigStore) APIOption {
	return func(a *API) {
		a.baseConfigStore = store
	}
}

// WithCalendarStore returns an APIOption that sets the store of calendar
// files.
func WithCalendarStore(store persis.CalendarStore) APIOption {
	return func(a *API) {
		a.calendarStore = store
	}
}

func WithWorkspaceBaseConfigProvider(provider dagsettings.BaseConfigProvider) APIOption {
	return func(a *API) {
		a.baseConfigProvider = provider
	}
}

// WithSecretStore returns an APIOption that sets the secret registry store.
func WithSecretStore(store secretpkg.Store) APIOption {
	return func(a *API) {
		a.secretStore = store
	}
}

// WithConnections returns an APIOption that sets the store of OAuth apps
// and connections, the engine that connects and removes them, the reader
// of their tool catalogs, and the opener of Try it calls through static
// mcp connections.
func WithConnections(store connection.Store, engine *connect.Engine, catalog *toolcatalog.Reader, static *toolcatalog.StaticMCPLister) APIOption {
	return func(a *API) {
		a.connectionStore = store
		a.connectEngine = engine
		a.toolCatalog = catalog
		a.staticMCP = static
	}
}

// WithModelCatalog returns an APIOption that sets the reader of the model
// catalogs of model connections.
func WithModelCatalog(catalog *modelcatalog.Reader) APIOption {
	return func(a *API) {
		a.modelCatalog = catalog
	}
}

// WithStoredConnections returns an APIOption that sets what opens the
// connections stored by an earlier run while the API has no connection
// store. Workspace deletes and renames check them. open returns nil when
// none are stored.
func WithStoredConnections(open func() (connection.Store, error)) APIOption {
	return func(a *API) {
		a.storedConnections = open
	}
}

// WithConnectionStatusRecorder returns an APIOption that sets where the
// API records the status changes it makes to OAuth apps.
func WithConnectionStatusRecorder(record func(context.Context, broker.StatusChange)) APIOption {
	return func(a *API) {
		a.connectionStatus = record
	}
}

// WithPublicURLResolver returns an APIOption that sets how the API finds
// the server's usable public URL, which is empty when it has none.
func WithPublicURLResolver(resolve func() string) APIOption {
	return func(a *API) {
		a.publicURL = resolve
	}
}

// WithProfileStore returns an APIOption that sets the runtime profile store.
func WithProfileStore(store profilepkg.Store) APIOption {
	return func(a *API) {
		a.profileStore = store
	}
}

// WithViewStore returns an APIOption that sets the saved view store.
func WithViewStore(store view.Store) APIOption {
	return func(a *API) {
		a.viewStore = store
	}
}

// WithInventoryStore returns an APIOption that sets the node inventory store.
func WithInventoryStore(store inventory.Store) APIOption {
	return func(a *API) {
		a.inventoryStore = store
	}
}

// WithHostKeyStore returns an APIOption that sets the store of trusted node
// host keys.
func WithHostKeyStore(store inventory.HostKeyStore) APIOption {
	return func(a *API) {
		a.hostKeyStore = store
	}
}

// WithWorkerNodeStore returns an APIOption that sets the store of the
// workers that are nodes.
func WithWorkerNodeStore(store inventory.WorkerNodeStore) APIOption {
	return func(a *API) {
		a.workerNodeStore = store
	}
}

// WithDAGSettingsStore returns an APIOption that sets the DAG settings store.
func WithDAGSettingsStore(store dagsettings.Store) APIOption {
	return func(a *API) {
		a.dagSettingsStore = store
	}
}

// WithDAGPinStore returns an APIOption that sets the store of pinned DAGs.
func WithDAGPinStore(store dagpin.Store) APIOption {
	return func(a *API) {
		a.dagPinStore = store
	}
}

// WithWikiStore returns an APIOption that sets the API's Wiki page store.
func WithWikiStore(store wiki.PageStore) APIOption {
	return func(a *API) {
		a.wikiStore = store
	}
}

// WithPublicWebhookStore returns an APIOption that sets the store of public
// webhook URL status and deliveries.
func WithPublicWebhookStore(store publicwebhook.Store) APIOption {
	return func(a *API) {
		a.publicWebhookStore = store
	}
}

// WithLicenseManager returns an APIOption that sets the API's license manager.
func WithLicenseManager(m *license.Manager) APIOption {
	return func(a *API) {
		a.licenseManager = m
	}
}

// WithCloudAccess sets how far calls from Dagu Cloud may go on the server.
func WithCloudAccess(s CloudAccessService) APIOption {
	return func(a *API) {
		a.cloudAccess = s
	}
}

// WithCloudReport sets what the server reports to Dagu Console.
func WithCloudReport(s CloudReportService) APIOption {
	return func(a *API) {
		a.cloudReport = s
	}
}

// WithRemoteNodeResolver returns an APIOption that sets the remote node resolver.
func WithRemoteNodeResolver(r *remotenode.Resolver) APIOption {
	return func(a *API) {
		a.remoteNodeResolver = r
	}
}

// WithRemoteNodeStore returns an APIOption that sets the remote node store.
func WithRemoteNodeStore(s remotenode.Store) APIOption {
	return func(a *API) {
		a.remoteNodeStore = s
	}
}

// WithArtifactRepository returns an APIOption that sets the artifact repository.
func WithArtifactRepository(ar *persis.ArtifactRepository) APIOption {
	return func(a *API) {
		a.artifactRepository = ar
	}
}

// WithWorkspaceStore returns an APIOption that sets the workspace store.
func WithWorkspaceStore(s workspace.Store) APIOption {
	return func(a *API) {
		a.workspaceStore = s
	}
}

// WithWorkspaceDeprecation sets where the workspace settings that v3.0 stops
// applying are read from.
func WithWorkspaceDeprecation(src deprecation.Sources) APIOption {
	return func(a *API) {
		a.workspaceDeprecation = src
	}
}

// WithBaseConfigFallback sets the base config files that apply while the
// file at paths.base_config does not exist; see spec.WithBaseConfigFallback.
func WithBaseConfigFallback(files ...string) APIOption {
	return func(a *API) {
		a.baseConfigFallback = files
	}
}

// WithRunDirs sets the directories of the logs and artifacts of the runs
// that the API queues, which are the default namespace's. Without it, they
// are paths.log_dir and paths.artifact_dir.
func WithRunDirs(logDir, artifactDir string) APIOption {
	return func(a *API) {
		a.runLogDir, a.runArtifactDir = logDir, artifactDir
	}
}

// WithNamespaceAccess sets the namespace access checker. Setting it turns on the
// API surface of namespaces, which stays off while namespaces are off.
func WithNamespaceAccess(c *namespaceaccess.Checker) APIOption {
	return func(a *API) {
		a.namespaceAccess = c
	}
}

// WithOIDCRoleMapping sets the source used for current OIDC policy metadata.
func WithOIDCRoleMapping(load func() config.OIDCRoleMapping) APIOption {
	return func(a *API) {
		a.oidcRoleMapping = load
	}
}

// WithSchedulerStateStore sets the scheduler state store used for next-run projections.
// WithBackfillStore sets the store of backfill records.
func WithBackfillStore(store backfill.Store) APIOption {
	return func(a *API) {
		a.backfillStore = store
	}
}

func WithSchedulerStateStore(store schedulerstate.Store) APIOption {
	return func(a *API) {
		a.schedulerStateStore = store
	}
}

// WithSchedulerPauseStore sets the store holding the cluster-wide scheduler
// pause flag.
func WithSchedulerPauseStore(store schedulerstate.PauseStore) APIOption {
	return func(a *API) {
		a.schedulerPauseStore = store
	}
}

// WithRestartBackoffStore sets the store through which the scheduler shares its
// restart backoff.
func WithRestartBackoffStore(store schedulerstate.RestartBackoffStore) APIOption {
	return func(a *API) {
		a.restartBackoffStore = store
	}
}

// WithPeriodStore sets the store of the periods in which slots could not run.
func WithPeriodStore(store schedulerstate.PeriodStore) APIOption {
	return func(a *API) {
		a.periodStore = store
	}
}

// WithDAGMutationNotifier returns an APIOption that is called after successful
// DAG definition mutations that should invalidate live DAG views.
func WithDAGMutationNotifier(fn func(fileName string)) APIOption {
	return func(a *API) {
		a.dagMutationNotifier = fn
	}
}

// WithWikiMutationNotifier returns an APIOption that is called after successful
// Wiki page mutations that should invalidate live Wiki views.
func WithWikiMutationNotifier(fn func()) APIOption {
	return func(a *API) {
		a.wikiMutationNotifier = fn
	}
}

// WithDAGRunLeaseStore sets the shared distributed run lease store.
func WithDAGRunLeaseStore(store dispatch.DAGRunLeaseStore) APIOption {
	return func(a *API) {
		a.dagRunLeaseStore = store
	}
}

// WithSharedQueues sets the store of the queues defined in config.yaml,
// which every namespace shares while namespaces are on. The queue paths read
// those queues' runs of every namespace the caller can see from it.
func WithSharedQueues(store queue.SharedQueues) APIOption {
	return func(a *API) {
		a.sharedQueues = store
	}
}

// WithWorkerCertificateStore sets the records that tell which workers are in
// removal, and so take no more runs.
func WithWorkerCertificateStore(store persis.WorkerCertificateStore) APIOption {
	return func(a *API) {
		a.workerCertificates = store
	}
}

// WithWorkerHeartbeatStore sets the shared worker heartbeat store used for
// conservative distributed run auto-repair on single-run reads.
func WithWorkerHeartbeatStore(store dispatch.WorkerHeartbeatStore) APIOption {
	return func(a *API) {
		a.workerHeartbeatStore = store
	}
}

// WithOpenCodeHost enables the process-owned managed OpenCode service for local launches.
func WithOpenCodeHost(host *opencodehost.Host) APIOption {
	return func(a *API) {
		a.openCodeHost = host
	}
}

// WithLeaseStaleThreshold overrides the distributed lease stale threshold used
// by queue endpoints when listing running distributed DAG runs.
func WithLeaseStaleThreshold(threshold time.Duration) APIOption {
	return func(a *API) {
		a.leaseStaleThreshold = threshold
	}
}

// New constructs an API configured with the provided stores, runtime manager,
// configuration, coordinator client, service registry, Prometheus registry,
// and resource service. It builds the remote node map and base path, then
// applies any supplied APIOption functions to customize the instance.
func New(
	dr *persis.DAGRepository,
	dagRunRepository *persis.DAGRunRepository,
	qs queue.QueueStore,
	processes *persis.ProcRepository,
	drm runtime.Manager,
	cfg *config.Config,
	cc coordinator.Client,
	sr serviceregistry.ServiceRegistry,
	mr *prometheus.Registry,
	rs *resource.Service,
	opts ...APIOption,
) *API {
	a := &API{
		dagRepository:       dr,
		dagRunRepository:    dagRunRepository,
		queueStore:          qs,
		procRepository:      processes,
		dagRunMgr:           drm,
		logEncodingCharset:  cfg.UI.LogEncodingCharset,
		subCmdBuilder:       launcher.NewSubCmdBuilder(cfg),
		config:              cfg,
		coordinatorCli:      cc,
		serviceRegistry:     sr,
		metricsRegistry:     mr,
		defaultExecMode:     cfg.DefaultExecMode,
		leaseStaleThreshold: dagrun.DefaultStaleLeaseThreshold,
		runSortDAGLimit:     maxRunSortDAGs,
	}
	// Child commands address the namespace whose runs drm handles.
	if name := drm.Namespace(); name != "" {
		a.subCmdBuilder = a.subCmdBuilder.ForNamespace(name)
	}
	// A nil service must leave the field nil, not a typed nil.
	if rs != nil {
		a.resourceService = rs
	}

	for _, opt := range opts {
		opt(a)
	}
	a.requireValidBaseConfigWiring()

	a.SetGitSyncMode(cfg.GitSync.Enabled, cfg.GitSync.PushEnabled)

	return a
}

// SetGitSyncMode sets the mode that git sync gives the DAGs the API
// serves: their files are read-only while git sync is on with push off.
func (a *API) SetGitSyncMode(enabled, pushEnabled bool) {
	a.dagWritesDisabled.Store(enabled && !pushEnabled)
}

func (a *API) requireValidBaseConfigWiring() {
	if a.baseConfigStore != nil && a.baseConfigProvider == nil {
		panic("api: workspace base config provider must be configured when base config store is configured")
	}
}

// runDirs returns the log and artifact directories of the runs that the API
// queues: those WithRunDirs set, else paths.log_dir and paths.artifact_dir.
func (a *API) runDirs() (logDir, artifactDir string) {
	if a.runLogDir == "" {
		return a.config.Paths.LogDir, a.config.Paths.ArtifactDir
	}
	return a.runLogDir, a.runArtifactDir
}

func (a *API) notifyDAGMutation(fileName string) {
	if a.dagMutationNotifier != nil {
		a.dagMutationNotifier(fileName)
	}
}

func (a *API) notifyWikiMutation() {
	if a.wikiMutationNotifier != nil {
		a.wikiMutationNotifier()
	}
}

func (a *API) webhookMaxPayloadSize() int {
	if a.config == nil || a.config.Webhooks.MaxPayloadSize <= 0 {
		return config.DefaultWebhookMaxPayloadSize
	}
	return a.config.Webhooks.MaxPayloadSize
}

func (a *API) ConfigureRoutes(ctx context.Context, r chi.Router, writeTimeout time.Duration) error {
	swagger, err := a.loadOpenAPISpec(ctx)
	if err != nil {
		return err
	}
	mountedAPIPath := a.evaluateMountedAPIPath(ctx)

	authOptions, err := a.buildAuthOptions(mountedAPIPath)
	if err != nil {
		return err
	}

	loginPath := pathutil.BuildPublicEndpointPath(mountedAPIPath, "auth/login")

	remoteNodeAuthorization, err := a.remoteNodeAuthorization(swagger, mountedAPIPath)
	if err != nil {
		return err
	}
	workerAccessAuthorization, err := a.workerAccessAuthorization(swagger)
	if err != nil {
		return err
	}

	r.Group(func(r chi.Router) {
		r.Use(a.restAuditSeedMiddleware())
		r.Use(frontendauth.ClientIPMiddleware())
		r.Use(frontendauth.LoginRateLimitMiddleware(loginPath))
		r.Use(stepLogDownloadFormAuth(mountedAPIPath))
		r.Use(frontendauth.Middleware(authOptions))
		r.Use(a.externalIdentityMiddleware(frontendauth.PublicPathMatcher(authOptions)))
		r.Use(a.restAuditSubjectMiddleware())
		r.Use(a.namespacesOffMiddleware(mountedAPIPath))
		r.Use(a.hideDesktopRoutes(mountedAPIPath))
		r.Use(remoteNodeAuthorization)
		r.Use(workerAccessAuthorization)
		if !a.config.ConnectionsEnabled {
			r.Use(hideConnectionRoutes(mountedAPIPath))
		}
		if !a.sandboxesOn() {
			r.Use(hideSandboxRoutes(mountedAPIPath))
		}
		r.Use(humanTaskInputMiddleware(mountedAPIPath))
		r.Use(inventoryBodyMiddleware(mountedAPIPath))
		if a.config.Server.StrictValidation {
			// The limit of a skills body applies before the validator reads it.
			r.Use(closedBodyLimitMiddleware(swagger, mountedAPIPath))
			r.Use(a.createValidatorMiddleware(swagger))
		}
		r.Use(logDownloadDeadline(mountedAPIPath))
		if a.namespaceAPIs != nil {
			r.Use(refuseRemoteLibrary)
		}
		r.Use(withRemoteNode(a.remoteNodeResolver, mountedAPIPath, a.redactRemoteResponse))
		// A remote node checks the body of a request that it serves.
		r.Use(closedBodyMiddleware(swagger, mountedAPIPath))
		r.Use(WebhookRequestContextMiddleware(a.webhookMaxPayloadSize()))

		// The last middleware runs first, so the external check runs before
		// name validation and the handler, and after the namespace scope that
		// dispatchNamespaces adds, so it sees the request's namespace.
		middlewares := []api.StrictMiddlewareFunc{
			validateDAGFileNameMiddleware,
			resetSyncWriteDeadline(writeTimeout),
			localhostOrigin(a.evaluateBasePath(ctx)),
			a.externalAuthorizationMiddleware(newNamespaceOperations(swagger).takes, derivedExternalChecks(swagger)),
		}
		options := api.StrictHTTPServerOptions{
			RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, _ error) {
				a.handleError(w, r, ErrInvalidRequestBody)
			},
			ResponseErrorHandlerFunc: a.handleError,
		}
		if a.namespaceAPIs != nil {
			r.Mount("/", a.dispatchNamespaces(swagger, middlewares, options))
			return
		}
		handler := api.NewStrictHandlerWithOptions(a, middlewares, options)
		r.Mount("/", api.Handler(handler))
	})

	return nil
}

// syncOperations wait for work that can pass the server's write deadline:
// ExecuteDAGSync, the reads of a model catalog, which ai.models_timeout_sec may
// let run up to 300 seconds, and the login of an identity's test.
// TODO: Remove ExecuteDAGSync with the deprecated API.
var syncOperations = []string{"ExecuteDAGSync", "ReloadConnectionModels", "TestConnection", "TestIdentity"}

// resetSyncWriteDeadline lifts the write deadline of each operation of
// syncOperations while its handler runs, since over HTTP/2 a passed deadline
// resets the stream, and gives its answer a deadline that starts when the
// handler returns.
func resetSyncWriteDeadline(timeout time.Duration) api.StrictMiddlewareFunc {
	return func(next api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
		if !slices.Contains(syncOperations, operationID) {
			return next
		}

		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			rc := http.NewResponseController(w)
			_ = rc.SetWriteDeadline(time.Time{})
			response, err := next(ctx, w, r, request)
			_ = rc.SetWriteDeadline(time.Now().Add(timeout))
			return response, err
		}
	}
}

func (a *API) restAuditSeedMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			source := &audit.SourceContext{
				Source:        "rest",
				Surface:       string(auth.APIKeySurfaceREST),
				RequestID:     uuid.NewString(),
				CorrelationID: uuid.NewString(),
				Transport:     "http",
			}
			next.ServeHTTP(w, r.WithContext(audit.WithSourceContext(r.Context(), source)))
		})
	}
}

func (a *API) restAuditSubjectMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auditCtx := withRESTAuditCredentialContext(r.Context(), nil, restCredentialTypeFromRequest(r))
			if apiKey, ok := auth.APIKeyFromContext(auditCtx); ok {
				if user, ok := auth.UserForAPIKeyAttribution(apiKey); ok {
					auditCtx = auth.WithUser(auditCtx, user)
				}
			}
			next.ServeHTTP(w, r.WithContext(auditCtx))
		})
	}
}

func withRESTAuditCredentialContext(ctx context.Context, deniedAPIKey *auth.APIKey, credentialType string) context.Context {
	source, ok := audit.SourceContextFromContext(ctx)
	if !ok || source == nil {
		source = &audit.SourceContext{
			Source:        "rest",
			Surface:       string(auth.APIKeySurfaceREST),
			RequestID:     uuid.NewString(),
			CorrelationID: uuid.NewString(),
			Transport:     "http",
		}
	}
	if user, ok := auth.UserFromContext(ctx); ok && user != nil {
		source.SubjectID = user.ID
		source.SubjectName = user.Username
		source.SubjectType = "user"
	}
	apiKey := deniedAPIKey
	if apiKey == nil {
		apiKey, _ = auth.APIKeyFromContext(ctx)
	}
	if apiKey != nil {
		audit.ApplyAPIKeyCredential(source, apiKey)
	} else if source.CredentialType == "" {
		if credentialType == "" {
			credentialType = "none"
		}
		source.CredentialType = credentialType
	}
	return audit.WithSourceContext(ctx, source)
}

func (a *API) logRESTAuthDenied(r *http.Request, reason string, apiKey *auth.APIKey) {
	if a == nil || r == nil {
		return
	}
	credentialType := restCredentialTypeFromRequest(r)
	ctx := withRESTAuditCredentialContext(r.Context(), apiKey, credentialType)
	if user, ok := auth.UserForAPIKeyAttribution(apiKey); ok {
		ctx = auth.WithUser(ctx, user)
	}
	category := audit.CategorySystem
	action := "auth_request_denied"
	if apiKey != nil || credentialType == "api_key" || reason == frontendauth.DenialReasonAPIKeySurfaceDenied {
		category = audit.CategoryAPIKey
		action = "api_key_request_denied"
	}
	a.LogAudit(ctx, category, action, map[string]any{
		"result":        "denied",
		"denial_reason": reason,
		"resource_type": "rest_request",
		"resource_id":   coordinator.RedactInvites(r.URL.Path),
		"http_method":   r.Method,
	})
}

func restCredentialTypeFromRequest(r *http.Request) string {
	if r == nil {
		return "none"
	}
	if _, _, ok := r.BasicAuth(); ok {
		return "basic"
	}
	authHeader := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(authHeader, prefix) {
		return "none"
	}
	token := strings.TrimPrefix(authHeader, prefix)
	if strings.HasPrefix(token, "dagu_") {
		return "api_key"
	}
	if token != "" {
		return "jwt"
	}
	return "none"
}

func validateDAGFileNameMiddleware(
	next api.StrictHandlerFunc,
	_ string,
) api.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		if err := validateDAGFileNameFromRequest(request); err != nil {
			return nil, err
		}
		return next(ctx, w, r, request)
	}
}

func validateDAGFileNameFromRequest(request any) error {
	v := reflect.ValueOf(request)
	if !v.IsValid() {
		return nil
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil
	}

	fileName := v.FieldByName("FileName")
	if !fileName.IsValid() || fileName.Kind() != reflect.String {
		return nil
	}

	if err := ir.ValidateDAGName(fileName.String()); err != nil {
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    err.Error(),
		}
	}
	return nil
}

func (a *API) evaluateBasePath(ctx context.Context) string {
	basePath := a.config.Server.BasePath
	resolver := cmnvalue.NewResolver(cmnvalue.StaticScope{}, cmnvalue.RuntimeScope{})
	if evaluated, err := resolver.String(ctx, basePath, cmnvalue.ServerBasePathField("server.base_path")); err != nil {
		logger.Warn(ctx, "Failed to evaluate server base path",
			tag.Path(basePath),
			tag.Error(err))
	} else {
		basePath = evaluated
	}
	return basePath
}

func (a *API) evaluateMountedAPIPath(ctx context.Context) string {
	return pathutil.BuildMountedAPIPath(a.evaluateBasePath(ctx), a.config.Server.APIBasePath)
}

func (a *API) loadOpenAPISpec(ctx context.Context) (*openapi3.T, error) {
	base, err := loadBaseOpenAPISpec()
	if err != nil {
		return nil, fmt.Errorf("failed to get swagger: %w", err)
	}

	// The parsed schema is shared; each API owns its mounted server definition.
	swagger := *base
	swagger.Servers = openapi3.Servers{
		&openapi3.Server{URL: a.evaluateMountedAPIPath(ctx)},
	}
	return &swagger, nil
}

// credentialWriteOperations are the operations whose body can hold a
// connection's credential. The loaded document spells an operation ID
// with its first letter in upper case, so they are compared without case.
var credentialWriteOperations = []string{"createConnection", "updateConnection"}

func isCredentialWrite(op *openapi3.Operation) bool {
	return slices.ContainsFunc(credentialWriteOperations, func(id string) bool { return strings.EqualFold(id, op.OperationID) })
}

// writeValidationError answers a request that strict validation refused,
// from the one route match the validator made. For an operation whose body
// can hold a credential, the answer holds no substring of the request body
// or of a path parameter, as valueFreeValidationMessage builds it. Every
// other request gets the status and text that the validator writes without
// an error handler.
func writeValidationError(_ context.Context, err error, w http.ResponseWriter, _ *http.Request, opts oapimiddleware.ErrorHandlerOpts) {
	if opts.MatchedRoute != nil && isCredentialWrite(opts.MatchedRoute.Route.Operation) {
		http.Error(w, valueFreeValidationMessage(err, opts.MatchedRoute.Route.Operation), opts.StatusCode)
		return
	}
	status, message := stockValidationAnswer(err, opts)
	http.Error(w, message, status)
}

// stockValidationAnswer returns the status and text that the validator
// writes for err without an error handler, which the handler's options
// map differently: a missing method gets 405, a request error its first
// line, and a list of errors 400.
func stockValidationAnswer(err error, opts oapimiddleware.ErrorHandlerOpts) (int, string) {
	if opts.MatchedRoute == nil {
		if errors.Is(err, routers.ErrMethodNotAllowed) {
			return http.StatusMethodNotAllowed, err.Error()
		}
		return http.StatusNotFound, err.Error()
	}
	if multi, ok := errors.AsType[openapi3.MultiError](err); ok {
		return http.StatusBadRequest, multi.Error()
	}
	switch e := err.(type) {
	case *openapi3filter.RequestError:
		// The validator formats the first line as a format string with no
		// argument; an empty argument list keeps its text byte for byte.
		first, _, _ := strings.Cut(e.Error(), "\n")
		return http.StatusBadRequest, fmt.Errorf(first, []any{}...).Error()
	case *openapi3filter.SecurityRequirementsError:
		return http.StatusUnauthorized, e.Error()
	}
	// The handler's options already wrap this error as the validator does.
	return http.StatusInternalServerError, err.Error()
}

// valueFreeValidationMessage describes a failed validation of a request to
// op by a field that op's request schema declares and the schema keyword
// it broke. The validator's own text can quote a value, and its JSON
// pointer can name a key that the caller chose, so neither is used.
func valueFreeValidationMessage(err error, op *openapi3.Operation) string {
	if schemaErr, ok := errors.AsType[*openapi3.SchemaError](err); ok {
		field := declaredField(requestSchema(op), schemaErr.JSONPointer())
		rule := schemaErr.SchemaField
		if !schemaKeyword.MatchString(rule) {
			rule = "schema"
		}
		// The validator reports a property that the schema does not allow
		// under either keyword, and its text names the property.
		if rule == "additionalProperties" || rule == "properties" {
			return fmt.Sprintf("request body has an error: an unknown field was sent in %q", field)
		}
		return fmt.Sprintf("request body has an error: field %q breaks the schema rule %q", field, rule)
	}
	if reqErr, ok := errors.AsType[*openapi3filter.RequestError](err); ok && reqErr.Parameter != nil {
		return fmt.Sprintf("parameter %q is invalid", reqErr.Parameter.Name)
	}
	return "the request does not match the schema of the operation"
}

// schemaKeyword is the form of a JSON Schema keyword.
var schemaKeyword = regexp.MustCompile(`^[A-Za-z]+$`)

// requestSchema returns the JSON request body schema of op, or nil.
func requestSchema(op *openapi3.Operation) *openapi3.Schema {
	if op == nil || op.RequestBody == nil || op.RequestBody.Value == nil {
		return nil
	}
	media := op.RequestBody.Value.Content.Get("application/json")
	if media == nil || media.Schema == nil {
		return nil
	}
	return media.Schema.Value
}

// declaredField returns the longest prefix of pointer whose segments are
// properties that schema declares, as a JSON pointer. It stops at the first
// segment that is not, such as a key of a map or an index of an array,
// which the caller chose, so the result names the field that holds it.
func declaredField(schema *openapi3.Schema, pointer []string) string {
	var declared []string
	for _, segment := range pointer {
		if schema == nil {
			break
		}
		prop, ok := schema.Properties[segment]
		if !ok || prop == nil {
			break
		}
		declared = append(declared, segment)
		schema = prop.Value
	}
	return "/" + strings.Join(declared, "/")
}

func (a *API) createValidatorMiddleware(swagger *openapi3.T) func(http.Handler) http.Handler {
	return oapimiddleware.OapiRequestValidatorWithOptions(
		swagger, &oapimiddleware.Options{
			SilenceServersWarning: true,
			Options: openapi3filter.Options{
				AuthenticationFunc: func(_ context.Context, _ *openapi3filter.AuthenticationInput) error {
					return nil
				},
			},
			ErrorHandlerWithOpts: writeValidationError,
		},
	)
}

func (a *API) buildAuthOptions(mountedAPIPath string) (frontendauth.Options, error) {
	authConfig := a.config.Server.Auth

	// Setup endpoint is intentionally public — the handler enforces a one-time
	// guard (returns 403 once an admin user exists).
	publicPaths := []string{
		pathutil.BuildPublicEndpointPath(mountedAPIPath, "health"),
		pathutil.BuildPublicEndpointPath(mountedAPIPath, "auth/login"),
		pathutil.BuildPublicEndpointPath(mountedAPIPath, "auth/setup"),
		// Served on the local socket of the desktop service only, whatever
		// the state of the desktop user.
		pathutil.BuildPublicEndpointPath(mountedAPIPath, "desktop/setup"),
		pathutil.BuildPublicEndpointPath(mountedAPIPath, "desktop/bind"),
		pathutil.BuildPublicEndpointPath(mountedAPIPath, "desktop/administrators"),
	}
	if a.config.Server.Metrics == config.MetricsAccessPublic {
		publicPaths = append(publicPaths, pathutil.BuildPublicEndpointPath(mountedAPIPath, "metrics"))
	}

	// When auth mode is "none", disable all authentication entirely.
	// Any leftover token, basic auth, or OIDC settings in the config are ignored.
	if authConfig.Mode == config.AuthModeNone {
		return frontendauth.Options{
			Realm:       "restricted",
			PublicPaths: publicPaths,
			PublicPathPrefixes: []string{
				pathutil.BuildPublicEndpointPath(mountedAPIPath, "webhooks") + "/",
			},
		}, nil
	}

	authOptions := frontendauth.Options{
		Realm:                 "restricted",
		AuthRequired:          true,
		RequiredAPIKeySurface: auth.APIKeySurfaceREST,
		OnDenied:              a.logRESTAuthDenied,
		PublicPaths:           publicPaths,
		PublicPathPrefixes: []string{
			pathutil.BuildPublicEndpointPath(mountedAPIPath, "webhooks") + "/",
		},
	}

	if authConfig.Mode == config.AuthModeBasic {
		authOptions.BasicAuthEnabled = true
		authOptions.Creds = map[string]string{authConfig.Basic.Username: authConfig.Basic.Password}
	}

	if err := a.configureBuiltinAuth(authConfig, &authOptions); err != nil {
		return frontendauth.Options{}, err
	}

	return authOptions, nil
}

func (a *API) configureBuiltinAuth(authConfig config.Auth, opts *frontendauth.Options) error {
	if authConfig.Mode != config.AuthModeBuiltin {
		return nil
	}

	if a.authService == nil {
		return fmt.Errorf("builtin auth mode configured but auth service not initialized")
	}

	opts.JWTValidator = a.authService
	if a.authService.HasAPIKeyStore() {
		opts.APIKeyValidator = a.authService
	}
	opts.SocketUser = a.socketUser
	return nil
}

func (a *API) handleError(w http.ResponseWriter, r *http.Request, err error) {
	code, message, httpStatusCode := a.resolveError(err)

	if httpStatusCode == http.StatusInternalServerError {
		logger.Errorf(r.Context(), "Internal server error: %v", err)
	}

	resp := api.Error{
		Code:    code,
		Message: message,
	}
	if apiErr, ok := errors.AsType[*Error](err); ok && apiErr.Details != nil {
		resp.Details = &apiErr.Details
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatusCode)
	_ = json.NewEncoder(w).Encode(resp)
}

func (a *API) resolveError(err error) (api.ErrorCode, string, int) {
	if apiErr, ok := errors.AsType[*Error](err); ok {
		return apiErr.Code, apiErr.Message, apiErr.HTTPStatus
	}

	if errors.Is(err, persis.ErrDAGNotFound) {
		return api.ErrorCodeNotFound, "DAG not found", http.StatusNotFound
	}
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return api.ErrorCodeNotFound, "dag-run ID not found", http.StatusNotFound
	}
	if errors.Is(err, persis.ErrDAGAlreadyExists) {
		return api.ErrorCodeAlreadyExists, "DAG already exists", http.StatusConflict
	}
	if errors.Is(err, persis.ErrDAGReadOnly) {
		return api.ErrorCodeForbidden, "DAG definition is read-only because it is managed through an external file symlink", http.StatusForbidden
	}

	return api.ErrorCodeInternalError, "An unexpected error occurred", http.StatusInternalServerError
}

func (a *API) isAllowed(perm config.Permission) error {
	if !a.config.Server.Permissions[perm] {
		return errPermissionDenied
	}
	return nil
}

// rolesApply reports whether the caller's role limits the request: on a
// server with users of its own, and always for a user Dagu Cloud vouches for.
func (a *API) rolesApply(ctx context.Context) bool {
	if a.authService != nil {
		return true
	}
	user, ok := auth.UserFromContext(ctx)
	return ok && user.AuthProvider == auth.AuthProviderCloud
}

// requireAdmin checks if the current user has admin role.
// Returns nil when roles do not apply to the caller (see rolesApply).
func (a *API) requireAdmin(ctx context.Context) error {
	if !a.rolesApply(ctx) {
		return nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return errAuthRequired
	}
	if !user.Role.IsAdmin() {
		return errInsufficientPermissions
	}
	return nil
}

// requireManagerOrAbove checks if the current user has manager or admin role.
// Returns nil when roles do not apply to the caller (see rolesApply).
func (a *API) requireManagerOrAbove(ctx context.Context) error {
	if !a.rolesApply(ctx) {
		return nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return errAuthRequired
	}
	if !user.Role.CanManageAudit() {
		return errInsufficientPermissions
	}
	return nil
}

// requireDeveloperOrAbove checks if the current user has developer, manager, or admin role.
// Returns nil when roles do not apply to the caller (see rolesApply).
func (a *API) requireDeveloperOrAbove(ctx context.Context) error {
	if !a.rolesApply(ctx) {
		return nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return errAuthRequired
	}
	if !user.Role.CanWrite() {
		return errInsufficientPermissions
	}
	return nil
}

// requireOperatorOrAbove checks if the current user has operator role or above.
// Returns nil when roles do not apply to the caller (see rolesApply).
func (a *API) requireOperatorOrAbove(ctx context.Context) error {
	if !a.rolesApply(ctx) {
		return nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return errAuthRequired
	}
	if !user.Role.CanExecute() {
		return errInsufficientPermissions
	}
	return nil
}

// Predefined errors for common authorization failures.
var (
	errDAGWritesDisabled = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "DAG modifications disabled: Git sync is in read-only mode (pushEnabled: false)",
	}
	errCalendarWritesDisabled = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Calendar changes disabled: Git sync is in read-only mode (pushEnabled: false)",
	}
	errAuthRequired = &Error{
		HTTPStatus: http.StatusUnauthorized,
		Code:       api.ErrorCodeUnauthorized,
		Message:    "Authentication required",
	}
	errPermissionDenied = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Permission denied",
	}
	errInsufficientPermissions = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Insufficient permissions",
	}
	errUserManagementDisabled = &Error{
		HTTPStatus: http.StatusUnauthorized,
		Code:       api.ErrorCodeUnauthorized,
		Message:    "User management is not enabled",
	}
	errRBACNotLicensed = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Roles and access other than admin require an active Dagu license or trial",
	}
	errAuditNotLicensed = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Audit logs require an active Dagu license or trial",
	}
	errIncidentManagementNotLicensed = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Incident providers and policies require an active Dagu license or trial",
	}
)

// requireDAGWrite checks all permissions for DAG write operations:
// 1. Server-level permission (PermissionWriteDAGs)
// 2. User role permission (CanWrite)
// 3. Git sync read-only mode (dagWritesDisabled)
func (a *API) requireDAGWrite(ctx context.Context) error {
	if !a.config.Server.Permissions[config.PermissionWriteDAGs] {
		return errPermissionDenied
	}
	if a.rolesApply(ctx) {
		user, ok := auth.UserFromContext(ctx)
		if !ok {
			return errAuthRequired
		}
		if !user.Role.CanWrite() {
			return errInsufficientPermissions
		}
	}
	if a.dagWritesDisabled.Load() {
		return errDAGWritesDisabled
	}
	return nil
}

// RequireDAGAuthoring returns an error unless the caller may author DAGs on
// this server.
func (a *API) RequireDAGAuthoring(ctx context.Context) error {
	if err := a.isAllowed(config.PermissionWriteDAGs); err != nil {
		return err
	}
	return a.requireDeveloperOrAbove(ctx)
}

// requireUserManagement checks if user management is enabled.
func (a *API) requireUserManagement() error {
	if a.authService == nil {
		return errUserManagementDisabled
	}
	return nil
}

// requireLicensedAudit checks if the audit feature is licensed.
func (a *API) requireLicensedAudit() error {
	if a.licenseManager == nil {
		return errAuditNotLicensed
	}
	if !a.licenseManager.Checker().IsFeatureEnabled(license.FeatureAudit) {
		return errAuditNotLicensed
	}
	return nil
}

func (a *API) requireLicensedIncidentManagement() error {
	if a.licenseManager == nil {
		return errIncidentManagementNotLicensed
	}
	if !license.HasActiveLicense(a.licenseManager.Checker()) {
		return errIncidentManagementNotLicensed
	}
	return nil
}

func (a *API) isAuditLicensed() bool {
	if a.auditService == nil {
		return false
	}
	if a.licenseManager == nil {
		return true
	}
	return a.licenseManager.Checker().IsFeatureEnabled(license.FeatureAudit)
}

// logAudit logs an audit entry with the specified category, action, and details.
// It silently returns if the audit service is not configured.
// User and IP are extracted from context; missing user is allowed (recorded as empty).
func (a *API) logAudit(ctx context.Context, category audit.Category, action string, details any) {
	a.LogAudit(ctx, category, action, details)
}

func triggerActorFromContext(ctx context.Context) string {
	user, ok := auth.UserFromContext(ctx)
	if !ok || user == nil {
		return ""
	}
	return user.Username
}

// LogAudit logs an audit entry with source/correlation context when present.
func (a *API) LogAudit(ctx context.Context, category audit.Category, action string, details any) {
	if !a.isAuditLicensed() {
		return
	}

	var userID, username string
	if user, ok := auth.UserFromContext(ctx); ok && user != nil {
		userID = user.ID
		username = user.Username
	}

	clientIP, _ := auth.ClientIPFromContext(ctx)

	detailsMap := normalizeAuditDetails(details)
	if sourceCtx, ok := audit.SourceContextFromContext(ctx); ok {
		mergeAuditSourceDetails(detailsMap, sourceCtx)
	}

	var detailsStr string
	if len(detailsMap) > 0 {
		detailsJSON, err := json.Marshal(detailsMap)
		if err != nil {
			logger.Warn(ctx, "Failed to marshal audit details", tag.Error(err))
			detailsStr = "{}"
		} else {
			detailsStr = string(detailsJSON)
		}
	}

	entry := audit.NewEntry(category, action, userID, username).
		WithDetails(detailsStr).
		WithIPAddress(clientIP)
	if sourceCtx, ok := audit.SourceContextFromContext(ctx); ok {
		audit.ApplySourceContext(entry, sourceCtx)
	}
	applyAuditDetailsToEntry(entry, detailsMap)

	if err := a.auditService.Log(ctx, entry); err != nil {
		logger.Warn(ctx, "Failed to write audit log",
			tag.Error(err),
			slog.String("action", action),
			slog.String("category", string(category)),
		)
	}
}

func normalizeAuditDetails(details any) map[string]any {
	if details == nil {
		return map[string]any{}
	}
	data, err := json.Marshal(details)
	if err != nil {
		return map[string]any{"details": details}
	}
	out := map[string]any{}
	if err := json.Unmarshal(data, &out); err != nil {
		return map[string]any{"details": details}
	}
	return out
}

func mergeAuditSourceDetails(details map[string]any, source *audit.SourceContext) {
	if details == nil || source == nil {
		return
	}
	put := func(key, value string) {
		if value != "" {
			details[key] = value
		}
	}
	put("source", source.Source)
	put("surface", source.Surface)
	put("request_id", source.RequestID)
	put("correlation_id", source.CorrelationID)
	put("session_id", source.SessionID)
	put("client_name", source.ClientName)
	put("client_version", source.ClientVersion)
	put("transport", source.Transport)
	put("credential_id", source.CredentialID)
	put("credential_name", source.CredentialName)
	put("credential_type", source.CredentialType)
	put("attribution_class", source.AttributionClass)
	put("credential_owner_id", source.CredentialOwnerID)
	// An entry about a service account names it; the caller's account stays
	// in subject_id.
	if _, named := details["service_account_id"]; !named {
		put("service_account_id", source.ServiceAccountID)
	}
	put("requested_workspace", source.RequestedWorkspace)
	put("resolved_workspace", source.ResolvedWorkspace)
	put("subject_type", source.SubjectType)
	put("subject_id", source.SubjectID)
	put("subject_name", source.SubjectName)
	put("cloud_workspace", source.CloudWorkspace)
	put("mcp_tool", source.MCPTool)
	put("mcp_action", source.MCPAction)
	if len(source.CredentialAllowedSurfaces) > 0 {
		details["credential_allowed_surfaces"] = append([]string(nil), source.CredentialAllowedSurfaces...)
	}
}

func applyAuditDetailsToEntry(entry *audit.Entry, details map[string]any) {
	if entry == nil || len(details) == 0 {
		return
	}
	get := func(key string) string {
		value, _ := details[key].(string)
		return value
	}
	if value := get("source"); value != "" {
		entry.Source = value
	}
	if value := get("surface"); value != "" {
		entry.Surface = value
	}
	if value := get("result"); value != "" {
		entry.Result = value
	}
	if value := get("correlation_id"); value != "" {
		entry.CorrelationID = value
	}
	if value := get("resource_type"); value != "" {
		entry.ResourceType = value
	}
	if value := get("resource_id"); value != "" {
		entry.ResourceID = value
	}
	if value := get("workspace"); value != "" {
		entry.Workspace = value
	}
	if value := get("resolved_workspace"); value != "" && entry.Workspace == "" {
		entry.Workspace = value
	}
	if value := get("credential_id"); value != "" {
		entry.CredentialID = value
	}
	if value := get("credential_type"); value != "" {
		entry.CredentialType = value
	}
	if value := get("mcp_tool"); value != "" {
		entry.MCPTool = value
	}
}

func (a *API) withEventContext(ctx context.Context) context.Context {
	if a == nil || a.eventService == nil {
		return ctx
	}
	return eventstore.WithContext(ctx, a.eventService, eventstore.Source{
		Service: eventstore.SourceServiceServer,
	})
}

// ptrOf returns a pointer to v, or nil if v is the zero value for its type.
func ptrOf[T any](v T) *T {
	if reflect.ValueOf(v).IsZero() {
		return nil
	}
	return &v
}

func valueOf[T any](ptr *T) T {
	if ptr == nil {
		var zero T
		return zero
	}
	return *ptr
}

// toPagination converts a paginated result to an API pagination object.
func toPagination[T any](paginatedResult pagination.PaginatedResult[T]) api.Pagination {
	return api.Pagination{
		CurrentPage:  paginatedResult.CurrentPage,
		HasNextPage:  paginatedResult.HasNextPage,
		NextPage:     paginatedResult.NextPage,
		PrevPage:     paginatedResult.PrevPage,
		TotalPages:   paginatedResult.TotalPages,
		TotalRecords: paginatedResult.TotalCount,
	}
}
