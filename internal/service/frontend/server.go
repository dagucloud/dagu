// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/httplog/v2"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/dagucloud/dagu/v2/internal/audit"
	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/backfill"
	"github.com/dagucloud/dagu/v2/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	cmnschema "github.com/dagucloud/dagu/v2/internal/cmn/schema"
	"github.com/dagucloud/dagu/v2/internal/cmn/signalctx"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/incident"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/license"
	_ "github.com/dagucloud/dagu/v2/internal/llm/allproviders" // Register LLM providers
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/remotenode"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	"github.com/dagucloud/dagu/v2/internal/service/authmapping"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/api/pathutil"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/metrics"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/sse"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/terminal"
	incidentservice "github.com/dagucloud/dagu/v2/internal/service/incident"
	dagumcp "github.com/dagucloud/dagu/v2/internal/service/mcp"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
	notificationservice "github.com/dagucloud/dagu/v2/internal/service/notification"
	"github.com/dagucloud/dagu/v2/internal/service/oidcprovision"
	"github.com/dagucloud/dagu/v2/internal/service/resource"
	"github.com/dagucloud/dagu/v2/internal/service/trustedproxyprovision"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/telemetry"
	"github.com/dagucloud/dagu/v2/internal/tunnel"
	"github.com/dagucloud/dagu/v2/internal/upgrade"
	workspacepkg "github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/dagucloud/dagu/v2/internal/workspace/deprecation"
)

const (
	serverShutdownTimeout = 10 * time.Second
	httpShutdownBudget    = 5 * time.Second
	httpWriteTimeout      = 60 * time.Second
	// dagRunActivityMinInterval is the shortest gap between two refetches
	// of one live activity topic.
	dagRunActivityMinInterval = 5 * time.Second
	// dagRunActivityMaxInterval bounds how stale a live activity topic gets
	// when no run event wakes it, such as when a queued run records why it
	// cannot start or the data disk fills.
	dagRunActivityMaxInterval = 30 * time.Second
	// dagRunChangesMinInterval is the shortest gap between two refetches of
	// the change feed, so that a DAG list reads activity at most once a
	// minute. The strip of a list may lag behind the list.
	dagRunChangesMinInterval = time.Minute
	// dagRunChangesMaxInterval bounds how long a list goes without the feed
	// when no run changes: each read moves the readAt of the feed, so a list
	// learns that its rows are still current.
	dagRunChangesMaxInterval = time.Minute
	// dagRunNoticesMinInterval merges a burst of run changes into one
	// refetch of the notices.
	dagRunNoticesMinInterval = time.Second
	// connectionAttentionMinInterval merges the wakes of a burst of
	// connection status changes into one read of the connections.
	connectionAttentionMinInterval = 5 * time.Second
	// connectionAttentionMaxInterval bounds how long a badge goes stale
	// after a change that no wake reported, such as a removal through
	// another server on shared storage: this interval plus the age of the
	// API's shared read, 15 minutes in all.
	connectionAttentionMaxInterval = 10 * time.Minute
	// dagRunsMaxInterval bounds how stale a live run list gets when no run
	// event wakes it, such as when a DAG gains or loses a restart policy and
	// its runs move in or out of the lists that leave service DAG runs out.
	dagRunsMaxInterval = 30 * time.Second
	// dagDetailsMaxInterval bounds how stale a DAG details topic gets when no
	// wake reaches it, such as when its next run time passes or a DAG file
	// outside the watched directories changes.
	dagDetailsMaxInterval = 30 * time.Second
	// serviceDAGsMinInterval is the shortest gap between two refetches of the
	// service DAG list.
	serviceDAGsMinInterval = 2 * time.Second
	// serviceDAGsMaxInterval bounds how stale the list gets when nothing wakes
	// it, such as an operator stop that no run event reports yet.
	serviceDAGsMaxInterval = 30 * time.Second
	// backfillMinInterval is the shortest gap between two refetches of one
	// backfill, which read its record and progress.
	backfillMinInterval = 2 * time.Second
	// backfillMaxInterval bounds how stale a backfill gets when no run event
	// wakes it, such as when the scheduler ends it or queues no run yet.
	backfillMaxInterval = 30 * time.Second
	// queuesMaxInterval bounds how stale a queue list gets while namespaces are
	// on. A queue defined in config.yaml lists the runs of other namespaces,
	// whose run events, such as a worker starting a run that holds a slot,
	// wake only their own namespace's topics.
	queuesMaxInterval = 30 * time.Second
	// dagRunMaxInterval bounds how stale a run in progress gets when no run
	// event wakes it: its steps change without an event, and a run event can
	// come before the topic of a run that was just started exists. A run
	// that ended is read again only when an event wakes its topic.
	dagRunMaxInterval = 5 * time.Second
)

var wikiSSETopicTypes = [...]sse.TopicType{
	sse.TopicTypeWikiPage,
	sse.TopicTypeWikiTree,
	sse.TopicTypeLegacyDoc,
	sse.TopicTypeLegacyDocTree,
}

type shutdownActions struct {
	stopSync               func() error
	shutdownSSEMultiplexer func()
	beforeHTTPShutdown     func()
	disableHTTPKeepAlives  func()
	shutdownHTTP           func(context.Context) error
	shutdownTerminal       func(context.Context) error
	closeAudit             func() error
}

// RouteRegistrar registers additional HTTP routes on the frontend server.
type RouteRegistrar func(context.Context, chi.Router, string)

// Server represents the HTTP server for the frontend application.
type Server struct {
	apiV1                *apiv1.API
	config               *config.Config
	httpServer           *http.Server
	funcsConfig          funcsConfig
	builtinOIDCCfg       *auth.BuiltinOIDCConfig
	trustedProxyCfg      *auth.TrustedProxyLoginConfig
	connectEngine        *connect.Engine
	connectEvents        *ConnectEvents
	oauthCallbacks       *callbackListeners
	publicURL            func() string // The configured or tunnel URL, or empty
	authService          *authservice.Service
	auditService         *audit.Service
	auditStore           io.Closer
	eventService         *eventstore.Service
	incidentService      *incidentservice.Service
	notificationService  *notificationservice.Service
	incidentState        chatbridge.StateStore
	newIncidentLease     func() chatbridge.Lease
	notificationState    chatbridge.StateStore
	newNotificationLease func() chatbridge.Lease
	syncService          gitsync.Service
	// namespaceSyncs runs the namespaces' git syncs while namespaces are on.
	namespaceSyncs       *namespaceSyncs
	listener             net.Listener
	onReady              func(url string)
	onStopped            func()
	appStream            *sse.AppStreamService
	sseMultiplexer       *sse.Multiplexer
	terminalManager      *terminal.Manager
	metricsRegistry      *prometheus.Registry
	tunnelAPIOpts        []apiv1.APIOption
	tunnel               tunnelEndpoint // nil without a tunnel
	dagRepository        *persis.DAGRepository
	dagRunRepository     *persis.DAGRunRepository
	ephemeralCleanup     ephemeralCleanupConfig
	licenseManager       *license.Manager
	remoteNodeResolver   *remotenode.Resolver
	upgradeStore         upgrade.CacheStore
	restartRequested     <-chan struct{} // Closes once an upgrade needs a restart
	routeRegistrars      []RouteRegistrar
	workspaceDeprecation deprecation.Sources
	sandboxHost          SandboxHost // nil when the server serves no sandboxes
	coordinatorClient    coordinator.Client

	// notificationMonitorsDisabled leaves DAG-run notification and incident
	// delivery to another service in the same process.
	notificationMonitorsDisabled bool

	// listenLocalSocket opens the local socket, when the server serves one.
	listenLocalSocket func(context.Context) (net.Listener, error)
	// socketUser gives the user that a request on the local socket without a
	// credential acts as, or is nil.
	socketUser auth.SocketUser

	// namespaceAPIs serves the APIs of the namespaces other than the default
	// one, and namespaceStreams their live updates, while namespaces are on.
	namespaceAPIs    *namespaceAPIs
	namespaceStreams *namespaceStreams
	// socketServer serves the local socket while it listens, and
	// socketServed closes once it stops serving.
	socketServer *http.Server
	socketServed chan struct{}
	// tunnelServer serves the requests that come through the tunnel while it
	// is connected.
	tunnelServer *http.Server

	// tcpOptional keeps the server running when TCP does not listen;
	// tcpErr and socketErr say why TCP and the local socket do not listen.
	tcpOptional bool
	tcpErr      error
	socketErr   error
}

// ServerOption is a functional option for configuring the Server.
type ServerOption func(*Server)

// WithListener sets a pre-bound listener for the server (useful for tests).
func WithListener(l net.Listener) ServerOption {
	return func(s *Server) {
		s.listener = l
	}
}

// WithOnReady sets a function called once the server accepts connections,
// with the URL that opens the web UI from this host, or empty when TCP does
// not listen.
func WithOnReady(fn func(url string)) ServerOption {
	return func(s *Server) {
		s.onReady = fn
	}
}

// WithTCPOptional keeps the server running when its TCP listener cannot
// listen, serving its local socket alone, if it has one, until its context
// ends.
func WithTCPOptional() ServerOption {
	return func(s *Server) {
		s.tcpOptional = true
	}
}

// WithOnStopped sets a function called once a graceful shutdown has stopped
// taking requests and the requests in progress have ended, or its budget ran
// out, before it waits for DAG runs.
func WithOnStopped(fn func()) ServerOption {
	return func(s *Server) {
		s.onStopped = fn
	}
}

// WithoutNotificationMonitors keeps Serve from delivering DAG-run
// notifications and incidents; their APIs stay available.
func WithoutNotificationMonitors() ServerOption {
	return func(s *Server) {
		s.notificationMonitorsDisabled = true
	}
}

// WithLicenseManager sets the license manager for feature gating.
func WithLicenseManager(m *license.Manager) ServerOption {
	return func(s *Server) {
		if m != nil {
			s.licenseManager = m
		}
	}
}

// WithTunnelService serves the requests that come through the tunnel once
// it is connected, and enables real-time tunnel status via the API.
func WithTunnelService(ts *tunnel.Service) ServerOption {
	return func(s *Server) {
		if ts != nil {
			s.tunnel = ts
			s.tunnelAPIOpts = append(s.tunnelAPIOpts, apiv1.WithTunnelService(ts))
		}
	}
}

// WithAPIOption appends an API option that will be applied when the server
// constructs the v1 API handler.
func WithAPIOption(opt apiv1.APIOption) ServerOption {
	return func(s *Server) {
		if opt != nil {
			s.tunnelAPIOpts = append(s.tunnelAPIOpts, opt)
		}
	}
}

func toOIDCWorkspaceMappings(mappings map[string][]config.OIDCWorkspaceGrant) map[string][]oidcprovision.WorkspaceGrantConfig {
	if len(mappings) == 0 {
		return nil
	}
	result := make(map[string][]oidcprovision.WorkspaceGrantConfig, len(mappings))
	for group, grants := range mappings {
		converted := make([]oidcprovision.WorkspaceGrantConfig, len(grants))
		for i, grant := range grants {
			converted[i] = oidcprovision.WorkspaceGrantConfig{
				Workspace: grant.Workspace,
				Role:      grant.Role,
			}
		}
		result[group] = converted
	}
	return result
}

// toOIDCPolicy converts policy. namespaces is the namespace registry, which is
// nil while namespaces are off.
func toOIDCPolicy(policy config.OIDCPolicy, namespaces namespace.Registry) oidcprovision.Policy {
	roleMapping := oidcprovision.RoleMapperConfig{
		GroupsClaim:            policy.RoleMapping.GroupsClaim,
		GroupMappings:          policy.RoleMapping.GroupMappings,
		WorkspaceMappings:      toOIDCWorkspaceMappings(policy.RoleMapping.WorkspaceMappings),
		DefaultWorkspaceAccess: policy.RoleMapping.DefaultWorkspaceAccess,
		RoleAttributePath:      policy.RoleMapping.RoleAttributePath,
		RoleAttributeStrict:    policy.RoleMapping.RoleAttributeStrict,
		SkipOrgRoleSync:        policy.RoleMapping.SkipOrgRoleSync,
		DefaultRole:            authmodel.Role(policy.RoleMapping.DefaultRole),
	}
	if namespaces != nil {
		roleMapping.Namespaces = namespaces
		roleMapping.NamespaceMappings = toNamespaceGrantConfigs(policy.RoleMapping.NamespaceMappings)
		roleMapping.DefaultNamespaceAccess = policy.RoleMapping.DefaultNamespaceAccess
		roleMapping.DefaultAccessFromWorkspaceKey = policy.RoleMapping.DefaultAccessFromWorkspaceKey
	}
	return oidcprovision.Policy{
		AutoSignup:     policy.AutoSignup,
		AllowedDomains: policy.AllowedDomains,
		Whitelist:      policy.Whitelist,
		RoleMapping:    roleMapping,
	}
}

func toNamespaceGrantConfigs(mappings map[string][]config.NamespaceMappingGrant) map[string][]authmapping.NamespaceGrantConfig {
	if len(mappings) == 0 {
		return nil
	}
	result := make(map[string][]authmapping.NamespaceGrantConfig, len(mappings))
	for group, grants := range mappings {
		converted := make([]authmapping.NamespaceGrantConfig, len(grants))
		for i, grant := range grants {
			converted[i] = authmapping.NamespaceGrantConfig{Namespace: grant.Namespace, Role: authmodel.Role(grant.Role)}
		}
		result[group] = converted
	}
	return result
}

func toConfigOIDCWorkspaceMappings(mappings map[string][]oidcprovision.WorkspaceGrantConfig) map[string][]config.OIDCWorkspaceGrant {
	if len(mappings) == 0 {
		return nil
	}
	result := make(map[string][]config.OIDCWorkspaceGrant, len(mappings))
	for group, grants := range mappings {
		converted := make([]config.OIDCWorkspaceGrant, len(grants))
		for i, grant := range grants {
			converted[i] = config.OIDCWorkspaceGrant{
				Workspace: grant.Workspace,
				Role:      grant.Role,
			}
		}
		result[group] = converted
	}
	return result
}

func toConfigOIDCMapping(mapping oidcprovision.RoleMapperConfig) config.OIDCRoleMapping {
	return config.OIDCRoleMapping{
		GroupsClaim:            mapping.GroupsClaim,
		GroupMappings:          mapping.GroupMappings,
		WorkspaceMappings:      toConfigOIDCWorkspaceMappings(mapping.WorkspaceMappings),
		DefaultWorkspaceAccess: mapping.DefaultWorkspaceAccess,
		RoleAttributePath:      mapping.RoleAttributePath,
		RoleAttributeStrict:    mapping.RoleAttributeStrict,
		SkipOrgRoleSync:        mapping.SkipOrgRoleSync,
		DefaultRole:            string(mapping.DefaultRole),
		NamespaceMappings:      toConfigNamespaceMappings(mapping.NamespaceMappings),
		DefaultNamespaceAccess: mapping.DefaultNamespaceAccess,

		DefaultAccessFromWorkspaceKey: mapping.DefaultAccessFromWorkspaceKey,
	}
}

func toConfigNamespaceMappings(mappings map[string][]authmapping.NamespaceGrantConfig) map[string][]config.NamespaceMappingGrant {
	if len(mappings) == 0 {
		return nil
	}
	result := make(map[string][]config.NamespaceMappingGrant, len(mappings))
	for group, grants := range mappings {
		converted := make([]config.NamespaceMappingGrant, len(grants))
		for i, grant := range grants {
			converted[i] = config.NamespaceMappingGrant{Namespace: grant.Namespace, Role: string(grant.Role)}
		}
		result[group] = converted
	}
	return result
}

func toTrustedProxyGroupMappings(mappings map[string]string) map[string]authmodel.Role {
	if len(mappings) == 0 {
		return nil
	}
	result := make(map[string]authmodel.Role, len(mappings))
	for group, role := range mappings {
		result[group] = authmodel.Role(role)
	}
	return result
}

func toTrustedProxyWorkspaceMappings(mappings map[string][]config.TrustedProxyWorkspaceGrant) map[string][]authmapping.WorkspaceGrantConfig {
	if len(mappings) == 0 {
		return nil
	}
	result := make(map[string][]authmapping.WorkspaceGrantConfig, len(mappings))
	for group, grants := range mappings {
		converted := make([]authmapping.WorkspaceGrantConfig, len(grants))
		for i, grant := range grants {
			converted[i] = authmapping.WorkspaceGrantConfig{
				Workspace: grant.Workspace,
				Role:      authmodel.Role(grant.Role),
			}
		}
		result[group] = converted
	}
	return result
}

// RegisterRoutes appends a route registrar that is applied before API routes
// are mounted.
func (srv *Server) RegisterRoutes(fn RouteRegistrar) {
	if fn != nil {
		srv.routeRegistrars = append(srv.routeRegistrars, fn)
	}
}

// ServerConfig contains the dependencies used by the frontend server.
type ServerConfig struct {
	Context              context.Context
	Config               *config.Config
	DAGRepository        *persis.DAGRepository
	DAGRunRepository     *persis.DAGRunRepository
	ArtifactRepository   *persis.ArtifactRepository
	ProcRepository       *persis.ProcRepository
	QueueStore           queue.QueueStore
	DAGRunManager        runtime.Manager
	CoordinatorClient    coordinator.Client
	ServiceRegistry      serviceregistry.ServiceRegistry
	DAGRunLeaseStore     dispatch.DAGRunLeaseStore
	WorkerHeartbeatStore dispatch.WorkerHeartbeatStore
	SchedulerStateStore  schedulerstate.Store
	BackfillStore        backfill.Store
	SchedulerPauseStore  schedulerstate.PauseStore
	RestartBackoffStore  schedulerstate.RestartBackoffStore
	PeriodStore          schedulerstate.PeriodStore
	Caches               []fileutil.CacheMetrics
	LicenseManager       *license.Manager
	ResourceService      *resource.Service
	Stores               Stores
	// NamespaceStores holds the stores of every namespace while namespaces are
	// on. It is nil while they are off.
	NamespaceStores *persisfile.NamespaceStoreCache
}

// NewServer constructs a Server from the provided configuration, stores, and services.
// Returns an error if initialization fails (e.g., when builtin auth fails to initialize).
func NewServer(setup ServerConfig, opts ...ServerOption) (*Server, error) {
	ctx := setup.Context
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := setup.Config
	dr := setup.DAGRepository
	dagRunRepository := setup.DAGRunRepository
	qs := setup.QueueStore
	processes := setup.ProcRepository
	drm := setup.DAGRunManager
	cc := setup.CoordinatorClient
	sr := setup.ServiceRegistry
	rs := setup.ResourceService
	stores := setup.Stores

	collector := telemetry.NewCollector(config.Version, dr, dagRunRepository, qs, sr)
	collector.SetWorkerHeartbeatStore(setup.WorkerHeartbeatStore)
	for _, cache := range setup.Caches {
		collector.RegisterCache(cache)
	}
	mr := telemetry.NewRegistry(collector)
	if setup.LicenseManager != nil {
		opts = append(opts, WithLicenseManager(setup.LicenseManager))
	}
	if setup.ArtifactRepository != nil {
		opts = append(opts, WithAPIOption(apiv1.WithArtifactRepository(setup.ArtifactRepository)))
	}
	if setup.DAGRunLeaseStore != nil {
		opts = append(opts, WithAPIOption(apiv1.WithDAGRunLeaseStore(setup.DAGRunLeaseStore)))
	}
	if setup.WorkerHeartbeatStore != nil {
		opts = append(opts, WithAPIOption(apiv1.WithWorkerHeartbeatStore(setup.WorkerHeartbeatStore)))
	}
	opts = append(opts, WithAPIOption(apiv1.WithSchedulerStateStore(setup.SchedulerStateStore)))
	opts = append(opts, WithAPIOption(apiv1.WithBackfillStore(setup.BackfillStore)))
	opts = append(opts, WithAPIOption(apiv1.WithSchedulerPauseStore(setup.SchedulerPauseStore)))
	opts = append(opts, WithAPIOption(apiv1.WithRestartBackoffStore(setup.RestartBackoffStore)))
	opts = append(opts, WithAPIOption(apiv1.WithPeriodStore(setup.PeriodStore)))

	remoteNodes := make([]string, 0, len(cfg.Server.RemoteNodes))
	for _, n := range cfg.Server.RemoteNodes {
		remoteNodes = append(remoteNodes, n.Name)
	}
	evaluatedBasePath, err := evaluateConfiguredBasePath(ctx, cfg.Server.BasePath)
	if err != nil {
		return nil, err
	}

	var (
		apiOpts         []apiv1.APIOption
		builtinOIDCCfg  *auth.BuiltinOIDCConfig
		trustedProxyCfg = &auth.TrustedProxyLoginConfig{LoginBasePath: evaluatedBasePath}
		oidcEnabled     bool
		oidcButtonLabel string
		setupRequired   bool
		socketUser      auth.SocketUser
	)
	defaultPaths, err := persisfile.NamespaceStorePaths(cfg, namespace.DefaultName)
	if err != nil {
		return nil, err
	}
	apiOpts = append(apiOpts, apiv1.WithRunDirs(defaultPaths.LogDir, defaultPaths.ArtifactDir))
	if stores.WorkspaceBaseConfig != nil {
		apiOpts = append(apiOpts, apiv1.WithWorkspaceBaseConfigProvider(stores.WorkspaceBaseConfig))
	}
	if stores.PublicWebhooks != nil {
		apiOpts = append(apiOpts, apiv1.WithPublicWebhookStore(stores.PublicWebhooks))
	}

	var auditSvc *audit.Service
	if stores.Audit != nil {
		auditSvc = audit.New(stores.Audit)
	}
	var auditStore io.Closer
	if closer, ok := stores.Audit.(io.Closer); ok {
		auditStore = closer
	}
	eventSvc := stores.Event
	// git_sync's settings are those the default namespace keeps, unless
	// config.yaml sets them. While namespaces are on, git_sync leaves out
	// what the namespaces sync, and starts once the namespaces are known.
	gitSync := gitsync.NewConfigFromGlobal(cfg.GitSync)
	if !cfg.GitSync.IsSet() && stores.DefaultGitSync != nil {
		stored, err := storedGitSync(ctx, stores.DefaultGitSync)
		if err != nil {
			return nil, err
		}
		gitSync = stored
	}
	var gitSyncOn atomic.Bool
	gitSyncOn.Store(gitSync.Enabled)
	var namespaceGitSyncs *namespaceSyncs
	var defaultGitSyncAPI *gitSyncAPI
	if setup.NamespaceStores != nil {
		running := *gitSync
		namespaceGitSyncs = newNamespaceSyncs(ctx, cfg, setup.NamespaceStores, &running, stores.DefaultGitSync)
		if stores.Connections != nil && stores.ConnectionTokens != nil {
			namespaceGitSyncs.connections, namespaceGitSyncs.tokens = stores.Connections, stores.ConnectionTokens
		}
	}
	var gitSyncTokens gitsync.TokenSource
	if stores.Connections != nil && stores.ConnectionTokens != nil {
		gitSyncTokens = gitsync.ConnectionTokens(stores.Connections, stores.ConnectionTokens, gitsync.DefaultConnectionOwner(cfg))
	}
	syncSvc := initSyncService(ctx, cfg, gitSync, stores.Inventory, namespaceGitSyncs, gitSyncTokens, dr)
	switch {
	case syncSvc != nil && namespaceGitSyncs != nil:
		// A change of git_sync's settings must not conflict with a
		// namespace's git sync.
		apiOpts = append(apiOpts, apiv1.WithSyncService(checkedGitSync{Service: syncSvc, namespaces: namespaceGitSyncs}))
		namespaceGitSyncs.gitSyncService = syncSvc
	case syncSvc != nil:
		defaultGitSyncAPI = &gitSyncAPI{Service: syncSvc, ctx: ctx, dataDir: cfg.Paths.DataDir, open: stores.DefaultGitSync}
		apiOpts = append(apiOpts, apiv1.WithSyncService(defaultGitSyncAPI))
	}

	if stores.BaseConfig != nil {
		apiOpts = append(apiOpts, apiv1.WithBaseConfigStore(stores.BaseConfig))
	}
	if stores.Calendar != nil {
		apiOpts = append(apiOpts, apiv1.WithCalendarStore(stores.Calendar))
	}

	// Initialize the workspace store before OIDC provisioning so login-time
	// mapping can report dormant grants without making workspace existence a
	// prerequisite for authentication.
	wsStore := stores.Workspace
	var workspaceExists func(context.Context, string) (bool, error)
	if wsStore != nil {
		apiOpts = append(apiOpts, apiv1.WithWorkspaceStore(wsStore))
		workspaceExists = func(ctx context.Context, name string) (bool, error) {
			_, err := wsStore.GetByName(ctx, name)
			switch {
			case err == nil:
				return true, nil
			case errors.Is(err, workspacepkg.ErrWorkspaceNotFound):
				return false, nil
			default:
				return false, err
			}
		}
	}

	if cfg.NamespacesEnabled && stores.Namespaces == nil {
		return nil, errors.New("namespace registry is not configured")
	}
	if stores.Namespaces != nil {
		apiOpts = append(apiOpts, apiv1.WithNamespaceAccess(namespaceaccess.New(stores.Namespaces)))
	}
	if stores.NamespaceLifecycle != nil {
		lifecycle := stores.NamespaceLifecycle
		if setup.NamespaceStores != nil {
			lifecycle = followingLifecycle{NamespaceLifecycle: lifecycle, stores: setup.NamespaceStores, wait: followWait}
		}
		apiOpts = append(apiOpts, apiv1.WithNamespaceLifecycle(lifecycle))
	}

	var externalAuthz *extauthz.Authorizer
	if cfg.Server.Auth.External.Enabled {
		authz, err := extauthz.New(cfg.Server.Auth.External)
		if err != nil {
			return nil, fmt.Errorf("external authorization: %w", err)
		}
		externalAuthz = authz
		apiOpts = append(apiOpts, apiv1.WithExternalAuthorizer(externalAuthz))
		logger.Info(ctx, "External authorization hook enabled",
			slog.String("tokenHeader", cfg.Server.Auth.External.Token.Header),
			slog.String("pdp", cfg.Server.Auth.External.AuthZEN.BaseURL),
			slog.Duration("cacheTTL", cfg.Server.Auth.External.AuthZEN.CacheTTL))
	}

	var authSvc *authservice.Service
	if cfg.Server.Auth.Mode == config.AuthModeBuiltin {
		if stores.AuthService == nil || stores.UserStore == nil {
			return nil, errors.New("builtin auth persistence is not configured")
		}
		authSvc = stores.AuthService
		setupRequired = stores.AuthSetupRequired
		apiOpts = append(apiOpts, apiv1.WithAuthService(stores.AuthService))
		switch username := cfg.Server.LocalSocketUser; {
		case stores.BoundUser != nil:
			socketUser = stores.BoundUser.Resolve
			apiOpts = append(apiOpts, apiv1.WithDesktopUser(stores.BoundUser))
		case cfg.Server.LocalSocket && username != "":
			socketUser = authservice.NewNamedUser(stores.UserStore, username).Resolve
			logger.Info(ctx, "Requests on the local socket without a credential act as a user", tag.User(username))
		}
		if socketUser != nil {
			apiOpts = append(apiOpts, apiv1.WithSocketUser(socketUser))
		}

		trustedProxy := cfg.Server.Auth.Proxy
		if trustedProxy.Enabled {
			roleMapping := authmapping.Config{
				DefaultRole:            authmodel.Role(trustedProxy.RoleMapping.DefaultRole),
				GroupMappings:          toTrustedProxyGroupMappings(trustedProxy.RoleMapping.GroupMappings),
				WorkspaceMappings:      toTrustedProxyWorkspaceMappings(trustedProxy.RoleMapping.WorkspaceMappings),
				DefaultWorkspaceAccess: trustedProxy.RoleMapping.DefaultWorkspaceAccess,
				Strict:                 trustedProxy.RoleMapping.RequireMapping,
			}
			if cfg.NamespacesEnabled {
				roleMapping.Namespaces = stores.Namespaces
				roleMapping.NamespaceMappings = toNamespaceGrantConfigs(trustedProxy.RoleMapping.NamespaceMappings)
				roleMapping.DefaultNamespaceAccess = trustedProxy.RoleMapping.DefaultNamespaceAccess
				roleMapping.DefaultAccessFromWorkspaceKey = trustedProxy.RoleMapping.DefaultAccessFromWorkspaceKey
			}
			trustedProvisionSvc, err := trustedproxyprovision.New(stores.UserStore, trustedproxyprovision.Config{
				UsersDir:        cfg.Paths.UsersDir,
				Source:          trustedProxy.Source,
				AutoSignup:      trustedProxy.AutoSignup,
				SkipOrgRoleSync: trustedProxy.RoleMapping.SkipOrgRoleSync,
				WorkspaceExists: workspaceExists,
				RoleMapping:     roleMapping,
			})
			if err != nil {
				return nil, fmt.Errorf("failed to create proxy authentication provisioning service: %w", err)
			}
			proxySources, err := newIPAccessPolicy(cfg.Server.IPAccess, nil)
			if err != nil {
				return nil, fmt.Errorf("configure IP access: %w", err)
			}
			groupsRequired := len(trustedProxy.RoleMapping.GroupMappings) > 0 ||
				len(trustedProxy.RoleMapping.WorkspaceMappings) > 0 ||
				len(trustedProxy.RoleMapping.NamespaceMappings) > 0
			trustedProxyCfg = &auth.TrustedProxyLoginConfig{
				Enabled:        true,
				UserHeader:     trustedProxy.Headers.User,
				GroupsHeader:   trustedProxy.Headers.Groups,
				GroupsRequired: groupsRequired,
				Provision:      trustedProvisionSvc,
				AuthService:    stores.AuthService,
				AuditService:   auditSvc,
				InitialSetupComplete: func(ctx context.Context) (bool, error) {
					count, err := stores.AuthService.CountUsers(ctx)
					return count > 0, err
				},
				TrustedSource: proxySources.fromTrustedProxy,
				LoginBasePath: evaluatedBasePath,
			}
			logger.Info(ctx, "Proxy authentication enabled",
				slog.Any("trustedProxies", cfg.Server.IPAccess.TrustedProxies),
				slog.Bool("autoSignup", trustedProxy.AutoSignup),
				slog.String("defaultRole", trustedProxy.RoleMapping.DefaultRole),
				slog.Bool("skipOrgRoleSync", trustedProxy.RoleMapping.SkipOrgRoleSync))
		}

		oidcCfg := cfg.Server.Auth.OIDC
		if oidcCfg.IsConfigured() {
			oidcEnabled = true
			oidcButtonLabel = oidcCfg.ButtonLabel
			configPolicy := oidcCfg.Policy()
			policy := toOIDCPolicy(configPolicy, stores.Namespaces)
			loader := config.NewOIDCPolicyLoader(
				cfg.Paths.ConfigFilesUsed,
				configPolicy,
				cfg.NamespacesEnabled,
			)

			provisionCfg := oidcprovision.Config{
				Issuer:         oidcCfg.Issuer,
				AutoSignup:     policy.AutoSignup,
				DefaultRole:    policy.RoleMapping.DefaultRole,
				AllowedDomains: policy.AllowedDomains,
				Whitelist:      policy.Whitelist,
				RoleMapping:    policy.RoleMapping,
				LoadPolicy: func(context.Context) (oidcprovision.Policy, error) {
					policy, err := loader.Load()
					if err != nil {
						return oidcprovision.Policy{}, err
					}
					return toOIDCPolicy(policy, stores.Namespaces), nil
				},
			}
			provisionCfg.WorkspaceExists = workspaceExists
			provisionSvc, err := oidcprovision.New(stores.UserStore, provisionCfg)
			if err != nil {
				return nil, fmt.Errorf("failed to create OIDC provisioning service: %w", err)
			}
			apiOpts = append(apiOpts, apiv1.WithOIDCRoleMapping(
				func() config.OIDCRoleMapping {
					return toConfigOIDCMapping(provisionSvc.RoleMapping())
				},
			))

			builtinOIDCCfg, err = auth.InitBuiltinOIDCConfig(
				ctx,
				oidcCfg,
				stores.AuthService,
				provisionSvc,
				evaluatedBasePath,
			)
			if err != nil {
				return nil, fmt.Errorf("failed to initialize builtin OIDC: %w", err)
			}
			builtinOIDCCfg.AuditService = auditSvc

			logger.Info(ctx, "OIDC enabled for builtin auth mode",
				slog.String("issuer", oidcCfg.Issuer),
				slog.Bool("autoSignup", oidcCfg.AutoSignup),
				slog.String("defaultRole", oidcCfg.RoleMapping.DefaultRole))
		}
	}

	var (
		remoteNodeResolver *remotenode.Resolver
		licenseChecker     license.Checker
	)
	if stores.RemoteNode != nil {
		remoteNodeResolver = remotenode.NewResolver(cfg.Server.RemoteNodes, stores.RemoteNode)
		apiOpts = append(apiOpts,
			apiv1.WithRemoteNodeResolver(remoteNodeResolver),
			apiv1.WithRemoteNodeStore(stores.RemoteNode),
		)
	}
	if remoteNodeResolver == nil {
		// Fallback: resolver with config nodes only (no store)
		remoteNodeResolver = remotenode.NewResolver(cfg.Server.RemoteNodes, nil)
		apiOpts = append(apiOpts, apiv1.WithRemoteNodeResolver(remoteNodeResolver))
	}

	// Update template remote nodes list to include store-managed nodes
	if names, err := remoteNodeResolver.ListNames(ctx); err == nil && len(names) > 0 {
		remoteNodes = names
	}

	if stores.Secret != nil {
		apiOpts = append(apiOpts, apiv1.WithSecretStore(stores.Secret))
	}
	apiOpts = append(apiOpts, apiv1.WithWorkloadIdentity(stores.Identity), apiv1.WithIdentityProber(stores.IdentityProber))
	if stores.Connections != nil && stores.Connect != nil {
		apiOpts = append(apiOpts,
			apiv1.WithConnections(stores.Connections, stores.Connect, stores.ToolCatalog, stores.StaticMCP),
			apiv1.WithCloud(stores.Cloud),
			apiv1.WithModelCatalog(stores.ModelCatalog),
			apiv1.WithConnectionStatusRecorder(stores.RecordConnectionStatus),
		)
	}
	if stores.StoredConnections != nil {
		apiOpts = append(apiOpts, apiv1.WithStoredConnections(stores.StoredConnections))
	}
	if stores.Profile != nil {
		apiOpts = append(apiOpts, apiv1.WithProfileStore(stores.Profile))
	}

	if stores.DAGSettings != nil {
		apiOpts = append(apiOpts, apiv1.WithDAGSettingsStore(stores.DAGSettings))
	}
	if stores.DAGPins != nil {
		apiOpts = append(apiOpts, apiv1.WithDAGPinStore(stores.DAGPins))
	}

	if stores.Wiki != nil {
		apiOpts = append(apiOpts, apiv1.WithWikiStore(stores.Wiki))
	}

	if stores.View != nil {
		apiOpts = append(apiOpts, apiv1.WithViewStore(stores.View))
	}

	if stores.Inventory != nil {
		apiOpts = append(apiOpts, apiv1.WithInventoryStore(stores.Inventory))
	}
	if stores.HostKeys != nil {
		apiOpts = append(apiOpts, apiv1.WithHostKeyStore(stores.HostKeys))
	}
	if stores.WorkerNodes != nil {
		apiOpts = append(apiOpts, apiv1.WithWorkerNodeStore(stores.WorkerNodes))
	}

	// Each namespace's API reads and changes the routes and policies in its
	// own store through services built the same way.
	notificationsAvailable := eventSvc != nil && stores.NotificationState != nil
	newNotificationService := func(
		store notification.Store,
		dags *persis.DAGRepository,
		runs *persis.DAGRunRepository,
		namespaceName string,
	) *notificationservice.Service {
		notificationOpts := []notificationservice.Option{
			notificationservice.WithPublicURL(cfg.Server.PublicURL),
			notificationservice.WithNamespacesEnabled(cfg.NamespacesEnabled),
			notificationservice.WithConnections(stores.NotificationConnections),
			notificationservice.WithNamespace(namespaceName),
		}
		if setup.NamespaceStores != nil && stores.Namespaces != nil {
			namespaces := namespaceSnapshot{Registry: stores.Namespaces, stores: setup.NamespaceStores}
			notificationOpts = append(notificationOpts, notificationservice.WithNamespaceDisplayName(func() string {
				p, err := namespaces.Get(ctx, namespaceName)
				if err != nil {
					return ""
				}
				return p.DisplayName
			}))
		}
		// Command channels run shell commands, so they need the same server
		// permissions as writing and running DAGs.
		if cfg.Server.Permissions[config.PermissionWriteDAGs] && cfg.Server.Permissions[config.PermissionRunDAGs] {
			notificationOpts = append(notificationOpts, notificationservice.WithCommandChannels(cfg.Core.BaseEnv.WithoutCredentials(), runs))
		}
		return notificationservice.New(store, dags, notificationOpts...)
	}
	newIncidentService := func(store incident.Store, namespaceID, namespaceName string) *incidentservice.Service {
		return incidentservice.New(
			store,
			incidentservice.WithIncidentsEnabled(func() bool {
				return license.HasActiveLicense(licenseChecker)
			}),
			incidentservice.WithPublicURL(cfg.Server.PublicURL),
			incidentservice.WithNamespacesEnabled(cfg.NamespacesEnabled),
			incidentservice.WithNamespace(namespaceID, namespaceName),
		)
	}

	var notificationSvc *notificationservice.Service
	if stores.Notification != nil && notificationsAvailable {
		notificationSvc = newNotificationService(stores.Notification, dr, dagRunRepository, namespace.DefaultName)
		apiOpts = append(apiOpts, apiv1.WithNotificationService(notificationSvc))
	} else if stores.Notification != nil {
		slog.Default().Warn("Notification delivery is unavailable because the event or state store is disabled")
	}

	var incidentSvc *incidentservice.Service
	if stores.Incident != nil {
		incidentSvc = newIncidentService(stores.Incident, "", namespace.DefaultName)
		apiOpts = append(apiOpts, apiv1.WithIncidentService(incidentSvc))
	}

	upgradeStore := stores.Upgrade
	restartRequested := make(chan struct{})
	var restartOnce sync.Once
	upgrader := newSelfUpgrader(ctx, cfg, upgradeStore, func() {
		restartOnce.Do(func() { close(restartRequested) })
	})
	apiOpts = append(apiOpts, apiv1.WithSelfUpgrader(upgrader))
	updateInfoChecker := newUpdateChecker(ctx, upgradeStore, config.Version, upgrader.available)

	workspaceDeprecation := workspaceDeprecationSources(cfg, dr, stores, authSvc)
	apiOpts = append(apiOpts, apiv1.WithWorkspaceDeprecation(workspaceDeprecation))

	// Note: SSO/OIDC gating is applied after opts are processed (see below)

	srv := &Server{
		config:               cfg,
		coordinatorClient:    cc,
		builtinOIDCCfg:       builtinOIDCCfg,
		trustedProxyCfg:      trustedProxyCfg,
		connectEngine:        stores.Connect,
		connectEvents:        stores.ConnectEvents,
		authService:          authSvc,
		socketUser:           socketUser,
		auditService:         auditSvc,
		auditStore:           auditStore,
		eventService:         eventSvc,
		incidentService:      incidentSvc,
		notificationService:  notificationSvc,
		incidentState:        stores.IncidentState,
		newIncidentLease:     stores.NewIncidentLease,
		notificationState:    stores.NotificationState,
		newNotificationLease: stores.NewNotificationLease,
		syncService:          syncSvc,
		namespaceSyncs:       namespaceGitSyncs,
		metricsRegistry:      mr,
		dagRepository:        dr,
		dagRunRepository:     dagRunRepository,
		remoteNodeResolver:   remoteNodeResolver,
		upgradeStore:         upgradeStore,
		restartRequested:     restartRequested,
		workspaceDeprecation: workspaceDeprecation,
		funcsConfig: funcsConfig{
			NavbarColor:           cfg.UI.NavbarColor,
			NavbarTitle:           cfg.UI.NavbarTitle,
			BasePath:              evaluatedBasePath,
			APIBasePath:           cfg.Server.APIBasePath,
			TZ:                    cfg.Core.TZ,
			TzOffsetInSec:         cfg.Core.TzOffsetInSec,
			MaxDashboardPageLimit: cfg.UI.MaxDashboardPageLimit,
			RemoteNodes:           remoteNodes,
			Permissions:           cfg.Server.Permissions,
			Paths:                 cfg.Paths,
			AuthMode:              cfg.Server.Auth.Mode,
			OIDCEnabled:           oidcEnabled,
			OIDCButtonLabel:       oidcButtonLabel,
			ProxyEnabled:          cfg.Server.Auth.Proxy.Enabled,
			ProxyButtonLabel:      cfg.Server.Auth.Proxy.ButtonLabel,
			TerminalEnabled:       cfg.Server.Terminal.Enabled && authSvc != nil,
			GitSyncEnabled:        gitSyncOn.Load,
			ConnectionsEnabled:    cfg.ConnectionsEnabled,
			NamespacesEnabled:     cfg.NamespacesEnabled,
			WorkspaceStore:        wsStore,
			SetupRequiredChecker:  &setupChecker{authSvc: authSvc, fallback: setupRequired},
			UpdateChecker:         updateInfoChecker,
		},
	}

	for _, opt := range opts {
		opt(srv)
	}
	resolvePublicURL := func() string {
		if srv.config.Server.PublicURL != "" {
			return srv.config.Server.PublicURL
		}
		if srv.tunnel != nil {
			return publicURLWithBasePath(srv.tunnel.PublicURL(), evaluatedBasePath)
		}
		return ""
	}
	srv.publicURL = resolvePublicURL
	if srv.notificationService != nil {
		srv.notificationService.SetPublicURLResolver(resolvePublicURL)
	}
	if srv.incidentService != nil {
		srv.incidentService.SetPublicURLResolver(resolvePublicURL)
	}
	apiOpts = append(apiOpts, apiv1.WithPublicURLResolver(resolvePublicURL))

	srv.funcsConfig.APIBasePath = srv.config.Server.APIBasePath
	if srv.sandboxesOn() {
		apiOpts = append(apiOpts, apiv1.WithSandboxHost(srv.sandboxHost))
		srv.funcsConfig.SandboxSupported = srv.sandboxHost.Unsupported() == nil
		if workers := srv.workerSandboxes(); workers != nil {
			apiOpts = append(apiOpts, apiv1.WithWorkerSandboxes(workers))
		}
	}

	// Populate license checker and manager in funcsConfig after opts
	if srv.licenseManager != nil {
		licenseChecker = srv.licenseManager.Checker()
		srv.funcsConfig.LicenseChecker = licenseChecker
		srv.funcsConfig.LicenseManager = srv.licenseManager
		if srv.builtinOIDCCfg != nil {
			srv.builtinOIDCCfg.LicenseChecker = licenseChecker
		}
		if srv.trustedProxyCfg != nil {
			srv.trustedProxyCfg.LicenseChecker = licenseChecker
		}
	}

	if srv.licenseManager != nil && srv.builtinOIDCCfg != nil && !srv.licenseManager.Checker().IsFeatureEnabled(license.FeatureSSO) {
		logger.Warn(ctx, "SSO (OIDC) is configured but currently unavailable because the active license does not enable it")
	}
	if srv.licenseManager != nil && srv.trustedProxyCfg != nil && srv.trustedProxyCfg.Enabled && !srv.licenseManager.Checker().IsFeatureEnabled(license.FeatureSSO) {
		logger.Warn(ctx, "Proxy authentication is configured but currently unavailable because the active license does not enable it")
	}
	if externalAuthz != nil {
		manager := srv.licenseManager
		externalAuthz.RequireLicense(func() bool { return externalAuthzLicensed(manager) })
		if !externalAuthzLicensed(manager) {
			logger.Warn(ctx, "External authorization is configured but denies every request because the active license does not enable SSO and RBAC")
		}
	}

	if srv.auditService != nil {
		apiOpts = append(apiOpts, apiv1.WithAuditService(srv.auditService))
	}
	if eventSvc != nil {
		apiOpts = append(apiOpts, apiv1.WithEventService(eventSvc))
	}
	apiOpts = append(apiOpts,
		apiv1.WithDAGMutationNotifier(srv.dagMutationWakes("")),
		apiv1.WithWikiMutationNotifier(srv.wikiMutationWakes("")))
	// Pass license manager to API
	if srv.licenseManager != nil {
		apiOpts = append(apiOpts, apiv1.WithLicenseManager(srv.licenseManager))
	}

	allAPIOptions := append(apiOpts, srv.tunnelAPIOpts...)
	if stores.Namespaces != nil {
		if setup.NamespaceStores == nil {
			return nil, errors.New("namespace stores are not configured")
		}
		apis := &namespaceAPIs{
			ctx:     ctx,
			stores:  setup.NamespaceStores,
			root:    func() *apiv1.API { return srv.apiV1 },
			apis:    make(map[namespaceAPIKey]namespaceAPI),
			forgets: make(map[string]int),
		}
		// A namespace's API takes the read-only mode of its git sync when
		// built, so a save of its settings builds it again.
		namespaceGitSyncs.onSave = apis.forget
		namespaceGitSyncs.onRelease = func(ctx context.Context, ns namespace.Namespace, removed []string) {
			for _, itemID := range removed {
				srv.apiV1.LogAudit(ctx, audit.CategoryGitSync, "sync_handoff_remove", map[string]any{
					"item_id": itemID,
					"from":    namespace.DefaultName,
					"to":      ns.Name,
				})
			}
		}
		srv.namespaceAPIs = apis
		srv.namespaceStreams = newNamespaceStreams(srv, setup.NamespaceStores, stores.NamespaceWikiDir)
		setup.NamespaceStores.OnChange(srv.namespaceStreams.changed)
		snapshot := namespaceSnapshot{Registry: stores.Namespaces, stores: setup.NamespaceStores}
		allAPIOptions = append(allAPIOptions, apiv1.WithNamespaceAPIs(snapshot, apis.get, apis.dags, apis.library))
		base := allAPIOptions
		settings := namespaceSettingServices{
			publicURL: resolvePublicURL,
			wiki:      stores.NamespaceWiki,
			missing:   namespaceMissing(stores.NamespaceLifecycle),
		}
		if srv.notificationService != nil {
			settings.notifications = newNotificationService
		}
		if srv.incidentService != nil {
			settings.incidents = newIncidentService
		}
		apis.build = func(p namespace.Namespace, stores *persisfile.NamespaceStores, library bool) (*apiv1.API, error) {
			pcfg := namespaceConfig(cfg, stores)
			opts, err := namespaceAPIOptions(ctx, pcfg, stores, base)
			if err != nil {
				return nil, err
			}
			opts = append(opts, settings.options(ctx, p, stores)...)
			opts = append(opts,
				apiv1.WithRestartBackoffStore(namespaceBackoff(setup.RestartBackoffStore, p)),
				apiv1.WithDAGMutationNotifier(srv.dagMutationWakes(p.ID)),
				apiv1.WithWikiMutationNotifier(srv.wikiMutationWakes(p.ID)))
			dags, runs := stores.DAGRepository, stores
			if library {
				if dags, runs, err = libraryStores(stores); err != nil {
					return nil, err
				}
				pcfg = namespaceConfig(cfg, runs)
				opts = append(opts, libraryAPIOptions(runs)...)
			} else {
				pcfg.GitSync = namespaceGitSyncMode(ctx, p, stores)
				opts = append(opts, apiv1.WithSyncService(namespaceSyncService{syncs: namespaceGitSyncs, namespace: p}))
			}
			return apiv1.New(dags, runs.DAGRunRepository, runs.QueueStore, runs.ProcRepository,
				namespaceRunManager(pcfg, p, runs, library), pcfg, namespaceCoordinator(cc, p, library), sr, mr, rs, opts...), nil
		}
	}

	srv.apiV1 = apiv1.New(dr, dagRunRepository, qs, processes, drm, cfg, cc, sr, mr, rs, allAPIOptions...)
	// git_sync's settings may be those the default namespace keeps, which
	// change with each save.
	srv.apiV1.SetGitSyncMode(gitSync.Enabled, gitSync.PushEnabled)
	onGitSyncSave := func(settings *gitsync.Config) {
		srv.apiV1.SetGitSyncMode(settings.Enabled, settings.PushEnabled)
		gitSyncOn.Store(settings.Enabled)
	}
	if namespaceGitSyncs != nil {
		namespaceGitSyncs.onGitSyncSave = onGitSyncSave
	}
	if defaultGitSyncAPI != nil {
		defaultGitSyncAPI.onSave = onGitSyncSave
	}
	if stores.ConnectEvents != nil {
		stores.ConnectEvents.HandleRevoked(srv.apiV1.AuditRevocation)
	}

	return srv, nil
}

// updateChecker implements UpdateChecker from the upgrade cache store and the
// binary the server started from.
type updateChecker struct {
	store         upgrade.CacheStore // nil when update checks are disabled
	current       string             // Version of the running Dagu
	binary        *upgrade.RunningBinary
	installMethod upgrade.InstallMethod
	webUpgrade    bool // An administrator can upgrade from the web UI
}

func newUpdateChecker(ctx context.Context, store upgrade.CacheStore, current string, webUpgrade bool) *updateChecker {
	binary, err := upgrade.CaptureRunningBinary()
	if err != nil {
		logger.Debug(ctx, "Cannot detect replacement of the running binary", tag.Error(err))
	}
	return &updateChecker{
		store:         store,
		current:       current,
		binary:        binary,
		installMethod: upgrade.DetectInstallMethod(),
		webUpgrade:    webUpgrade,
	}
}

func (u *updateChecker) UpdateStatus() UpdateStatus {
	status := UpdateStatus{
		UpgradeCommand:  u.installMethod.UpgradeCommand(),
		InstallMethod:   u.installMethod.String(),
		RestartRequired: u.binary != nil && u.binary.Replaced(),
	}
	if u.store != nil {
		if cache := upgrade.GetCachedUpdateInfo(u.store, u.current); cache != nil {
			status.UpdateAvailable = cache.UpdateAvailable
			status.LatestVersion = cache.LatestVersion
			// A new major version is installed on the host alone.
			status.WebUpgradeAvailable = u.webUpgrade && cache.UpdateAvailable && !cache.MajorUpgrade() && !status.RestartRequired
		}
	}
	// The service is read only once a restart is due or offered, so the
	// notice reflects changes made to it since, such as keeping runs.
	if status.RestartRequired || status.WebUpgradeAvailable {
		if service := upgrade.DetectService(); service != nil {
			status.RestartCommand = service.RestartCommand
			status.RestartStopsRuns = service.StopsRuns
			status.RestartCanKeepRuns = service.KeepRunsCommand != ""
		}
	}
	return status
}

// tunnelHosts returns the tunnel's host name while one is connected.
func (srv *Server) tunnelHosts() []string {
	if srv.tunnel == nil {
		return nil
	}
	tunnelURL, err := url.Parse(srv.tunnel.PublicURL())
	if err != nil || tunnelURL.Hostname() == "" {
		return nil
	}
	return []string{tunnelURL.Hostname()}
}

// setupChecker implements SetupRequiredChecker by counting users via the auth service.
// Once users exist, caches the result to avoid hitting the store on every page load.
type setupChecker struct {
	authSvc       *authservice.Service
	fallback      bool
	setupComplete atomic.Bool
}

func (s *setupChecker) IsSetupRequired(ctx context.Context) bool {
	if s.setupComplete.Load() {
		return false
	}
	if s.authSvc == nil {
		return s.fallback
	}
	count, err := s.authSvc.CountUsers(ctx)
	if err != nil {
		return s.fallback
	}
	if count > 0 {
		s.setupComplete.Store(true)
		return false
	}
	return true
}

// initSyncService returns git_sync's service, with settings syncCfg.
// inventories are the default namespace's node inventories, or nil, and
// tokens hand out the tokens of its GitHub connections, or are nil. While
// namespaces are on, namespaces is not nil: the service leaves out what they
// sync, and they start it, also once a save turns it on. The service
// writes DAG files under the write locks of dags.
func initSyncService(ctx context.Context, cfg *config.Config, syncCfg *gitsync.Config, inventories gitsync.InventoryStore, namespaces *namespaceSyncs, tokens gitsync.TokenSource, dags *persis.DAGRepository) gitsync.Service {
	opts := []gitsync.ServiceOption{
		gitsync.WithA2ADir(cfg.Paths.A2ADir),
		gitsync.WithDAGFileLocks(dags.WithFileLocks),
		gitsync.WithDAGData(dags),
	}
	if inventories != nil {
		opts = append(opts, gitsync.WithInventories(inventories))
	}
	if tokens != nil {
		opts = append(opts, gitsync.WithTokenSource(tokens))
	}
	if namespaces != nil {
		opts = append(opts, gitsync.WithExcludedPaths(namespaces.excluded))
	}
	svc := gitsync.NewService(syncCfg, cfg.Paths.DAGsDir, cfg.Paths.WikiDir, cfg.Paths.CalendarsDir, cfg.Paths.DataDir, opts...)

	if autoStarts(syncCfg) && namespaces == nil {
		// The first pull may take long, so the server listens meanwhile, as
		// while namespaces are on.
		go func() {
			if err := svc.Start(ctx); err != nil {
				logger.Error(ctx, "Failed to start git sync auto-sync", tag.Error(err))
				return
			}
			logger.Info(ctx, "Git sync auto-sync started",
				slog.String("repository", gitsync.DisplayURL(syncCfg.Repository)),
				slog.String("branch", syncCfg.Branch),
				slog.Int("interval", syncCfg.AutoSync.Interval))
		}()
	}

	if syncCfg.Enabled {
		logger.Info(ctx, "Git sync service initialized",
			slog.String("repository", gitsync.DisplayURL(syncCfg.Repository)),
			slog.String("branch", syncCfg.Branch))
	}

	return svc
}

// sanitizedRequestLogger wraps httplog's RequestLogger with URL sanitization
// to redact tokens in query strings.
func sanitizedRequestLogger(httpLogger *httplog.Logger) func(next http.Handler) http.Handler {
	loggerMiddleware := httplog.RequestLogger(httpLogger)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			logReq := redactSecretsFromRequest(r)

			// Pass original request to next handler, but redacted request to logger
			passthrough := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				next.ServeHTTP(w, r)
			})

			loggerMiddleware(passthrough).ServeHTTP(w, logReq)
		})
	}
}

// secretQueryParams carry secrets in a URL: an API token, and an OAuth
// callback's authorization code and state.
var secretQueryParams = []string{"token", "code", "state"}

// redactSecretsFromRequest returns a request with the secretQueryParams
// redacted, every worker invite in its path, query names, or query values
// redacted, and
// without the query pairs a parser drops, which may hide one. If none of
// these is present, the original request is returned unchanged.
func redactSecretsFromRequest(r *http.Request) *http.Request {
	path := coordinator.RedactInvites(r.URL.Path)
	rawPath := coordinator.RedactInvites(r.URL.RawPath)
	found := path != r.URL.Path || rawPath != r.URL.RawPath

	rawQuery := r.URL.RawQuery
	if rawQuery != "" {
		q, err := url.ParseQuery(rawQuery)
		queryFound := err != nil
		for _, name := range secretQueryParams {
			if q.Has(name) {
				q.Set(name, "[REDACTED]")
				queryFound = true
			}
		}
		for name, values := range q {
			for i, value := range values {
				if redacted := coordinator.RedactInvites(value); redacted != value {
					values[i] = redacted
					queryFound = true
				}
			}
			// A bare query component, such as "?<invite>", parses as a name.
			if redacted := coordinator.RedactInvites(name); redacted != name {
				delete(q, name)
				q[redacted] = append(q[redacted], values...)
				queryFound = true
			}
		}
		if queryFound {
			rawQuery = q.Encode()
			found = true
		}
	}
	if !found {
		return r
	}

	redacted := r.Clone(r.Context())
	redacted.URL.Path = path
	redacted.URL.RawPath = rawPath
	redacted.URL.RawQuery = rawQuery
	redacted.RequestURI = redacted.URL.RequestURI()

	return redacted
}

// buildPublicPaths returns the set of public endpoint paths that should be
// excluded from access logging in "non-public" mode.
func buildPublicPaths(basePath, apiBasePath string, metrics config.MetricsAccess) map[string]struct{} {
	paths := []string{
		pathutil.BuildMountedAPIEndpointPath(basePath, apiBasePath, "health"),
		pathutil.BuildMountedAPIEndpointPath(basePath, apiBasePath, "auth/login"),
		pathutil.BuildMountedAPIEndpointPath(basePath, apiBasePath, "auth/setup"),
	}
	if metrics == config.MetricsAccessPublic {
		paths = append(paths, pathutil.BuildMountedAPIEndpointPath(basePath, apiBasePath, "metrics"))
	}
	set := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		set[p] = struct{}{}
	}
	return set
}

// skipPathsMiddleware wraps a middleware to skip it for requests matching any of the given paths.
func skipPathsMiddleware(mw func(http.Handler) http.Handler, skip map[string]struct{}) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		wrapped := mw(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := skip[r.URL.Path]; ok {
				next.ServeHTTP(w, r)
				return
			}
			wrapped.ServeHTTP(w, r)
		})
	}
}

// Serve configures routes and serves HTTP until ctx ends or a shutdown signal
// arrives. It returns an error when it cannot listen or stops serving
// unexpectedly.
func (srv *Server) Serve(ctx context.Context) error {
	r := chi.NewMux()
	apiV1BasePath := srv.configureAPIPath(ctx)
	ipAccessPolicy, err := newIPAccessPolicy(srv.config.Server.IPAccess, srv.config.Tunnel.AllowedIPs)
	if err != nil {
		return fmt.Errorf("configure IP access: %w", err)
	}
	r.Use(ipAccessPolicy.identifyClient)
	r.Use(middleware.Compress(5))
	if srv.config.Server.AccessLog != config.AccessLogNone {
		logLevel := slog.LevelInfo
		if srv.config.Core.Debug {
			logLevel = slog.LevelDebug
		}
		requestLogger := httplog.NewLogger("http", httplog.Options{
			LogLevel:       logLevel,
			JSON:           srv.config.Core.LogFormat == "json",
			Concise:        true,
			RequestHeaders: srv.config.Core.Debug,
			HideRequestHeaders: trustedProxyRequestHeaders(
				srv.config.Server.Auth.Proxy,
			),
			MessageFieldName: "msg",
			ResponseHeaders:  false,
			QuietDownRoutes: []string{
				path.Join(apiV1BasePath, "events"),
				pathutil.BuildPublicEndpointPath(srv.funcsConfig.BasePath, "mcp"),
			},
			QuietDownPeriod: 10 * time.Second,
		})
		logMiddleware := sanitizedRequestLogger(requestLogger)
		if srv.config.Server.AccessLog == config.AccessLogNonPublic {
			skipPaths := buildPublicPaths(srv.funcsConfig.BasePath, srv.config.Server.APIBasePath, srv.config.Server.Metrics)
			logMiddleware = skipPathsMiddleware(logMiddleware, skipPaths)
		}
		r.Use(logMiddleware)
	}
	r.Use(middleware.Recoverer)
	r.Use(securityHeadersMiddleware(srv.config.Server.TLS != nil))
	r.Use(tcpOnly(ipAccessPolicy.middleware))
	setupPath := path.Join(apiV1BasePath, "auth/setup")
	machineHostname, _ := os.Hostname()
	hostNamePolicy := newHostPolicy(srv.config, setupPath, machineHostname, srv.tunnelHosts)
	r.Use(tcpOnly(hostNamePolicy.middleware))
	crossOriginPolicy := corsPolicy{
		allowedOrigins: srv.config.Server.CORSAllowedOrigins,
		publicURL:      srv.config.Server.PublicURL,
		setupPath:      setupPath,
	}
	for _, warning := range crossOriginPolicy.originWarnings() {
		logger.Warn(ctx, warning)
	}
	r.Use(tcpOnly(crossOriginPolicy.middleware))
	r.Use(middleware.RedirectSlashes)
	if srv.config.NamespacesEnabled {
		r.Use(namespaceAliases(apiV1BasePath))
	}

	if err := srv.setupRoutes(ctx, r); err != nil {
		return err
	}

	srv.setupRegisteredRoutes(ctx, r, apiV1BasePath)

	if err := srv.setupAPIRoutes(ctx, r, apiV1BasePath); err != nil {
		return err
	}

	// The terminal needs built-in authentication, which tells apart and
	// names the people who use it.
	if srv.authService != nil && (srv.config.Server.Terminal.Enabled || srv.sandboxesOn()) {
		srv.setupTerminalRoute(ctx, r, apiV1BasePath)
	}

	srv.setupSSERoute(ctx, r, apiV1BasePath)
	srv.setupMCPRoute(ctx, r)
	srv.setupA2ARoute(r)

	addr := net.JoinHostPort(srv.config.Server.Host, strconv.Itoa(srv.config.Server.Port))
	handler := http.Handler(r)
	if srv.oauthCallbacks != nil {
		handler = srv.oauthCallbacks.onMain(r)
	}
	srv.httpServer = &http.Server{
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
		Handler:           handler,
		Addr:              addr,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		WriteTimeout:      httpWriteTimeout,
	}

	if err := srv.listen(addr); err != nil {
		if !srv.tcpOptional {
			return err
		}
		srv.tcpErr = err
		logger.Warn(ctx, "Serving without TCP", tag.Error(err))
	}
	if srv.oauthCallbacks != nil && srv.listener != nil {
		srv.oauthCallbacks.useMain(srv.listener.Addr(), srv.config.Server.TLS != nil)
	}
	if !srv.notificationMonitorsDisabled {
		if err := srv.startMonitors(ctx); err != nil {
			if srv.listener != nil {
				_ = srv.listener.Close()
			}
			return err
		}
	}

	if srv.namespaceSyncs != nil {
		// The syncs start once the server listens, so a server that fails
		// to start leaves no pull running after it unregisters.
		srv.namespaceSyncs.follow(srv.syncService)
	}

	srv.startLocalSocket(ctx)
	srv.startTunnel(ctx, r)
	var webURL string
	if srv.listener != nil {
		webURL = LocalURL(srv.listener.Addr(), srv.config.Server.TLS != nil, srv.funcsConfig.BasePath)
	}
	metrics.StartUptime(ctx)
	if srv.listener != nil {
		logger.Info(ctx, "Server is starting", tag.Addr(srv.listener.Addr().String()), tag.URL(webURL))
	}
	srv.startPeriodicUpdateCheck(ctx)
	srv.startEphemeralRunCleanup(ctx)

	serveErr := make(chan error, 1)
	if srv.listener != nil {
		go srv.startServer(ctx, serveErr)
	}
	if srv.onReady != nil {
		srv.onReady(webURL)
	}
	srv.warnWorkspaceDeprecation(ctx)
	return srv.setupGracefulShutdown(ctx, serveErr)
}

// listen loads the TLS certificate when TLS is configured and binds addr
// unless a listener was supplied.
func (srv *Server) listen(addr string) error {
	if tlsCfg := srv.config.Server.TLS; tlsCfg != nil {
		cert, err := tls.LoadX509KeyPair(tlsCfg.CertFile, tlsCfg.KeyFile)
		if err != nil {
			return fmt.Errorf("load TLS certificate: %w", err)
		}
		srv.httpServer.TLSConfig = &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		}
	}
	if srv.listener != nil {
		return nil
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv.listener = listener
	return nil
}

// LocalURL returns the URL that opens the web UI from this host for a server
// listening on addr. An unspecified address is reached through localhost.
func LocalURL(addr net.Addr, useTLS bool, basePath string) string {
	hostPort := addr.String()
	if tcpAddr, ok := addr.(*net.TCPAddr); ok && tcpAddr.IP.IsUnspecified() {
		hostPort = net.JoinHostPort("localhost", strconv.Itoa(tcpAddr.Port))
	}
	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	return scheme + "://" + hostPort + basePath
}

func trustedProxyRequestHeaders(cfg config.AuthTrustedProxy) []string {
	if !cfg.Enabled {
		return nil
	}
	headers := make([]string, 0, 2)
	if cfg.Headers.User != "" {
		headers = append(headers, cfg.Headers.User)
	}
	if cfg.Headers.Groups != "" {
		headers = append(headers, cfg.Headers.Groups)
	}
	return headers
}

func (srv *Server) startMonitors(ctx context.Context) error {
	notificationMonitor := srv.newNotificationMonitor()
	incidentMonitor := srv.newIncidentMonitor()

	if notificationMonitor != nil {
		if err := notificationMonitor.Bootstrap(ctx); err != nil {
			return fmt.Errorf("bootstrap notification monitor: %w", err)
		}
	}

	if incidentMonitor != nil {
		if err := incidentMonitor.Bootstrap(ctx); err != nil {
			return fmt.Errorf("bootstrap incident monitor: %w", err)
		}
	}

	if notificationMonitor != nil {
		go notificationMonitor.Run(ctx)
	}

	if incidentMonitor != nil {
		go incidentMonitor.Run(ctx)
	}
	return nil
}

func (srv *Server) newNotificationMonitor() *chatbridge.NotificationMonitor {
	if srv.notificationService == nil || srv.eventService == nil {
		return nil
	}
	if srv.notificationState == nil {
		return nil
	}
	var lease chatbridge.Lease
	if srv.newNotificationLease != nil {
		lease = srv.newNotificationLease()
	}
	return chatbridge.NewNotificationMonitor(
		srv.eventService,
		srv.notificationState,
		lease,
		srv.notificationService,
		slog.Default(),
		chatbridge.DefaultNotificationMonitorConfig(),
	)
}

func (srv *Server) newIncidentMonitor() *chatbridge.NotificationMonitor {
	if srv.incidentService == nil || srv.eventService == nil {
		return nil
	}
	if srv.incidentState == nil {
		return nil
	}
	var lease chatbridge.Lease
	if srv.newIncidentLease != nil {
		lease = srv.newIncidentLease()
	}
	return chatbridge.NewNotificationMonitor(
		srv.eventService,
		srv.incidentState,
		lease,
		srv.incidentService,
		slog.Default(),
		incidentMonitorConfig(),
	)
}

func incidentMonitorConfig() chatbridge.NotificationMonitorConfig {
	cfg := chatbridge.DefaultNotificationMonitorConfig()
	cfg.UrgentWindow = time.Second
	cfg.SuccessWindow = time.Second
	cfg.InterestedEventTypes = []eventstore.EventType{
		eventstore.TypeDAGRunFailed,
		eventstore.TypeDAGRunSucceeded,
		eventstore.TypeDAGRunPartiallySucceeded,
	}
	return cfg
}

// startPeriodicUpdateCheck runs an initial update check and then repeats
// every CacheTTL interval so that long-running servers pick up new releases.
func (srv *Server) startPeriodicUpdateCheck(ctx context.Context) {
	if srv.upgradeStore == nil {
		return
	}
	go func() {
		srv.runAutomaticUpdateCheck(ctx)

		ticker := time.NewTicker(upgrade.CacheTTL)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				srv.runAutomaticUpdateCheck(ctx)
			}
		}
	}()
}

func (srv *Server) runAutomaticUpdateCheck(ctx context.Context) {
	retryCtx := backoff.WithRetryFailureLogLevel(ctx, slog.LevelDebug)
	result, err := upgrade.CheckAndUpdateCache(retryCtx, srv.upgradeStore, config.Version)
	if err != nil {
		logger.Debug(ctx, "Automatic update check failed", tag.Error(err))
		return
	}
	if result == nil || !result.UpdateAvailable {
		return
	}
	attrs := []slog.Attr{
		tag.Version(config.Version),
		slog.String("latest-version", result.LatestVersion),
	}
	if command := upgrade.DetectInstallMethod().UpgradeCommand(); command != "" {
		attrs = append(attrs, tag.Command(command))
	}
	logger.Info(ctx, "Update available", attrs...)
}

func (srv *Server) configureAPIPath(_ context.Context) string {
	return pathutil.BuildMountedAPIPath(srv.funcsConfig.BasePath, srv.config.Server.APIBasePath)
}

// ensureLeadingSlash ensures the path starts with a forward slash.
func ensureLeadingSlash(p string) string {
	if strings.HasPrefix(p, "/") {
		return p
	}
	return "/" + p
}

func (srv *Server) setupRoutes(ctx context.Context, r *chi.Mux) error {
	basePath := srv.funcsConfig.BasePath
	srv.setupTrustedProxyRoute(r, basePath)
	// Connecting runs through the API, which a headless server keeps.
	srv.setupOAuthCallbackRoute(r, basePath)
	if srv.config.Server.Headless {
		logger.Info(ctx, "Headless mode enabled: UI is disabled, but API remains active")
		return nil
	}

	srv.setupAssetRoutes(r, basePath)
	srv.setupOIDCRoutes(r, basePath)

	indexHandler := srv.useTemplate(ctx, "index.gohtml", "index", &srv.funcsConfig)
	tunnelIndexHandler := srv.useTemplate(ctx, "index.gohtml", "index", srv.tunnelPageConfig())
	r.Route("/", func(r chi.Router) {
		r.Get("/*", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
			if _, ok := auth.TunnelClient(r.Context()); ok {
				tunnelIndexHandler(w, nil)
				return
			}
			indexHandler(w, nil)
		})
	})

	return nil
}

// tunnelPageConfig returns what a page shows to a client of the tunnel: the
// shell of the host stays closed there unless tunnel.allow_terminal.
func (srv *Server) tunnelPageConfig() *funcsConfig {
	cfg := srv.funcsConfig
	if cfg.TerminalEnabled && !srv.config.Tunnel.AllowTerminal {
		cfg.TerminalEnabled = false
		cfg.TunnelBlocksTerminal = true
	}
	return &cfg
}

// HealthPath returns the path of the health endpoint that a server with cfg
// serves.
func HealthPath(ctx context.Context, cfg *config.Config) (string, error) {
	basePath, err := evaluateConfiguredBasePath(ctx, cfg.Server.BasePath)
	if err != nil {
		return "", err
	}
	return pathutil.BuildMountedAPIEndpointPath(basePath, cfg.Server.APIBasePath, "health"), nil
}

// BasePath returns the path under which a server with cfg serves the web UI,
// empty for the root.
func BasePath(ctx context.Context, cfg *config.Config) (string, error) {
	return evaluateConfiguredBasePath(ctx, cfg.Server.BasePath)
}

// APIPath returns the path under which a server with cfg serves its REST
// API.
func APIPath(ctx context.Context, cfg *config.Config) (string, error) {
	basePath, err := evaluateConfiguredBasePath(ctx, cfg.Server.BasePath)
	if err != nil {
		return "", err
	}
	return pathutil.BuildMountedAPIPath(basePath, cfg.Server.APIBasePath), nil
}

func evaluateConfiguredBasePath(ctx context.Context, basePath string) (string, error) {
	resolver := cmnvalue.NewResolver(cmnvalue.StaticScope{}, cmnvalue.RuntimeScope{})
	evaluated, err := resolver.String(ctx, basePath, cmnvalue.ServerBasePathField("server.base_path"))
	if err != nil {
		return "", fmt.Errorf("evaluate server base path: %w", err)
	}
	if strings.ContainsAny(evaluated, "?#\\") || strings.IndexFunc(evaluated, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("evaluate server base path: result must be a local URL path")
	}

	cleaned := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(evaluated), "/"))
	if cleaned == "/" {
		return "", nil
	}
	return cleaned, nil
}

func publicURLWithBasePath(publicURL, basePath string) string {
	publicURL = strings.TrimRight(strings.TrimSpace(publicURL), "/")
	if publicURL == "" {
		return ""
	}
	basePath = strings.Trim(strings.TrimSpace(basePath), "/")
	if basePath == "" {
		return publicURL
	}
	return publicURL + "/" + basePath
}

func (srv *Server) setupAssetRoutes(r *chi.Mux, basePath string) {
	srv.setupAssetRoutesWithFS(r, basePath, assetsFS)
}

func (srv *Server) setupAssetRoutesWithFS(r *chi.Mux, basePath string, assetFS fs.FS) {
	assetsPath := ensureLeadingSlash(path.Join(strings.TrimRight(basePath, "/"), "assets/*"))

	fileServer := http.FileServer(http.FS(assetFS))
	if basePath != "" && basePath != "/" {
		fileServer = http.StripPrefix(strings.TrimRight(basePath, "/"), fileServer)
	}

	r.Get(assetsPath, func(w http.ResponseWriter, r *http.Request) {
		isCurrentVersion := r.URL.Query().Get("v") == currentAssetVersion()
		w.Header().Set("Cache-Control", cacheControlForAsset(r.URL.Path, isCurrentVersion))

		// Serve schemas from shared package instead of embedded assets
		if strings.HasSuffix(r.URL.Path, "dag.schema.json") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cmnschema.DAGSchemaJSON)
			return
		}
		if strings.HasSuffix(r.URL.Path, "config.schema.json") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cmnschema.ConfigSchemaJSON)
			return
		}
		if strings.HasSuffix(r.URL.Path, "calendar.schema.json") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cmnschema.CalendarSchemaJSON)
			return
		}
		if strings.HasSuffix(r.URL.Path, "workflow-test.schema.json") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cmnschema.WorkflowTestSchemaJSON)
			return
		}
		if strings.HasSuffix(r.URL.Path, "inventory.schema.json") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cmnschema.InventorySchemaJSON)
			return
		}

		if ctype := mime.TypeByExtension(strings.ToLower(path.Ext(r.URL.Path))); ctype != "" {
			w.Header().Set("Content-Type", ctype)
		}
		fileServer.ServeHTTP(w, r)
	})
}

func cacheControlForAsset(assetPath string, isCurrentVersion bool) string {
	base := path.Base(assetPath)
	lowerBase := strings.ToLower(base)
	if lowerBase == "bundle.js" && isCurrentVersion {
		return "max-age=31536000, immutable"
	}
	if hasContentHashSuffix(lowerBase, ".worker.js") {
		return "max-age=31536000, immutable"
	}
	if strings.HasSuffix(lowerBase, ".bundle.js") && lowerBase != "bundle.js" {
		return "max-age=31536000, immutable"
	}
	if strings.HasSuffix(lowerBase, ".js") {
		return "no-cache, no-store, must-revalidate"
	}
	return "max-age=86400"
}

func hasContentHashSuffix(base, suffix string) bool {
	if !strings.HasSuffix(base, suffix) {
		return false
	}
	stem := strings.TrimSuffix(base, suffix)
	hashStart := strings.LastIndex(stem, ".")
	if hashStart < 0 {
		return false
	}
	hash := stem[hashStart+1:]
	if len(hash) != 16 {
		return false
	}
	for _, char := range hash {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func (srv *Server) setupTrustedProxyRoute(r *chi.Mux, basePath string) {
	r.Handle(
		pathutil.BuildPublicEndpointPath(basePath, "proxy-login"),
		auth.TrustedProxyLoginHandler(srv.trustedProxyCfg),
	)
}

// setupOAuthCallbackRoute serves the public callback of connect sessions
// and the Client ID Metadata Document that authorization servers fetch,
// which need no Dagu login. The callback is also served at apps' recorded
// localhost callbacks that the main listener does not take.
func (srv *Server) setupOAuthCallbackRoute(r *chi.Mux, basePath string) {
	if srv.connectEngine == nil {
		return
	}
	callbackPath := pathutil.BuildPublicEndpointPath(basePath, connect.CallbackPath)
	callback := oauthCallbackHandler(srv.connectEngine)
	r.Get(callbackPath, callback)
	// A callback-only listener checks requests as the main listener does,
	// such as against the IP allowlist.
	srv.oauthCallbacks = newCallbackListeners(r.Middlewares().Handler(callback))
	srv.connectEngine.ServeCallbacks(srv.oauthCallbacks)
	if srv.publicURL != nil {
		r.Get(pathutil.BuildPublicEndpointPath(basePath, connect.ClientMetadataPath), clientMetadataHandler(srv.publicURL))
	}
}

func (srv *Server) setupOIDCRoutes(r *chi.Mux, basePath string) {
	if srv.builtinOIDCCfg == nil {
		return
	}
	r.Get(pathutil.BuildPublicEndpointPath(basePath, "oidc-login"), auth.BuiltinOIDCLoginHandler(srv.builtinOIDCCfg))
	r.Get(pathutil.BuildPublicEndpointPath(basePath, "oidc-callback"), auth.BuiltinOIDCCallbackHandler(srv.builtinOIDCCfg))
}

func (srv *Server) setupAPIRoutes(ctx context.Context, r *chi.Mux, apiV1BasePath string) error {
	var setupErr error
	r.Route(apiV1BasePath, func(r chi.Router) {
		if err := srv.apiV1.ConfigureRoutes(ctx, r, httpWriteTimeout); err != nil {
			logger.Error(ctx, "Failed to configure API routes", tag.Error(err))
			setupErr = err
		}
	})
	return setupErr
}

func (srv *Server) setupRegisteredRoutes(ctx context.Context, r chi.Router, apiV1BasePath string) {
	for _, register := range srv.routeRegistrars {
		register(ctx, r, apiV1BasePath)
	}
}

// setupTerminalRoute serves the web terminal: shells in the sandboxes that
// the server serves, and a shell on its host only while terminal.enabled is
// on.
func (srv *Server) setupTerminalRoute(ctx context.Context, r *chi.Mux, apiV1BasePath string) {
	var shell string
	if srv.config.Server.Terminal.Enabled {
		shell = srv.config.Core.DefaultShell
		if shell == "" {
			shell = terminal.GetDefaultShell()
		}
	}
	srv.terminalManager = terminal.NewManager(ctx, srv.config.Server.Terminal.MaxSessions)
	var auditChecker license.Checker
	if srv.licenseManager != nil {
		auditChecker = srv.licenseManager.Checker()
	}
	termHandler := terminal.NewHandler(srv.authService, srv.auditService, auditChecker, srv.terminalManager, shell, srv.config.Tunnel.AllowTerminal, srv.sandboxShells())
	wsPath := path.Join(apiV1BasePath, "terminal/ws")
	r.With(auth.SocketUserMiddleware(srv.socketUser)).Get(wsPath, termHandler.ServeHTTP)
	logger.Info(ctx, "Terminal WebSocket route configured", slog.String("path", wsPath), slog.Bool("hostShell", shell != ""))
}

// newAppStream watches the default namespace's state where its stores keep it,
// and, while namespaces are on, the queues that every namespace shares.
func newAppStream(cfg *config.Config) (*sse.AppStreamService, error) {
	paths, err := persisfile.NamespaceStorePaths(cfg, namespace.DefaultName)
	if err != nil {
		return nil, err
	}
	streamCfg := sse.AppStreamConfig{Paths: cfg.Paths, Namespace: paths}
	if cfg.NamespacesEnabled {
		streamCfg.SharedQueueDir = persisfile.SharedQueueDir(cfg.Paths)
	}
	return sse.NewAppStreamService(streamCfg)
}

func (srv *Server) setupSSERoute(ctx context.Context, r *chi.Mux, apiV1BasePath string) {
	appStream, err := newAppStream(srv.config)
	if err != nil {
		logger.Warn(ctx, "Failed to start SSE invalidation stream", tag.Error(err))
	} else {
		srv.appStream = appStream
	}

	var sseMetrics *sse.Metrics
	if srv.metricsRegistry != nil {
		sseMetrics = sse.NewMetrics(srv.metricsRegistry)
	}

	streamConfig := sse.StreamConfig{
		MaxTopicsPerConnection: srv.config.Server.SSE.MaxTopicsPerConnection,
		MaxClients:             srv.config.Server.SSE.MaxClients,
		HeartbeatInterval:      srv.config.Server.SSE.HeartbeatInterval,
		WriteBufferSize:        srv.config.Server.SSE.WriteBufferSize,
		SlowClientTimeout:      srv.config.Server.SSE.SlowClientTimeout,
		RedactRemoteDAG:        srv.redactRemoteStreamDAG,
	}
	var resolveNamespace func(context.Context, url.Values) (string, context.Context, error)
	if srv.namespaceStreams != nil {
		streamConfig.WatchScope = srv.namespaceStreams.watch
		resolveNamespace = srv.resolveStreamNamespace
	}
	streamConfig.RecheckStream = srv.streamRecheck()
	srv.sseMultiplexer = sse.NewMultiplexer(streamConfig, sseMetrics)
	srv.registerDedicatedSSEFetchers(srv.sseMultiplexer)
	// The connection store reports the changes that this process makes, and
	// the events below those of other processes. The handler is set once
	// the topic exists; no count is read before the routes serve.
	if srv.connectEvents != nil {
		srv.connectEvents.HandleChanged(srv.wakeConnectionAttention)
	}
	srv.startAppStreamInvalidationBridge(ctx)
	if srv.eventService != nil {
		var serviceDAGs sse.ServiceDAGNames
		if srv.dagRepository != nil {
			serviceDAGs = srv.dagRepository.SavedServiceDAGNames
		}
		sse.StartDAGRunEventInvalidation(srv.sseMultiplexer.Context(), "", srv.eventService, srv.sseMultiplexer, serviceDAGs, srv.apiV1.DAGRunsChanged, srv.connectionsChanged, slog.Default(), time.Second)
	}

	multiplexHandler := sse.NewMultiplexHandler(srv.sseMultiplexer, srv.remoteNodeResolver, resolveNamespace)

	authOpts := srv.buildStreamAuthOptions("restricted")

	admission := []func(http.Handler) http.Handler{
		auth.QueryTokenMiddleware(),
		auth.Middleware(authOpts),
		srv.injectDefaultStreamUserMiddleware(),
		srv.apiV1.RemoteNodeStreamAuthorization,
	}
	r.Route(path.Join(apiV1BasePath, "events"), func(r chi.Router) {
		// A stream admits its caller again at each heartbeat, and a topic as
		// it fetches, so a revoked credential or remote-node access closes
		// the stream, a changed role applies to its topics, and a revoked
		// namespace grant ends them.
		r.Use(streamCallerMiddleware(admission...))
		r.Use(admission...)
		// The external check stays out of admission: a stream outlives its
		// short identity token, so its heartbeats ask the PDP again with
		// the subject the token named instead of verifying it again.
		r.Use(srv.apiV1.ExternalStreamAuthorization)

		r.Get("/stream", multiplexHandler.HandleStream)
		r.Post("/stream/topics", multiplexHandler.HandleTopicMutation)
	})

	logger.Info(ctx, "SSE routes configured", slog.String("basePath", apiV1BasePath))
}

func (srv *Server) startAppStreamInvalidationBridge(ctx context.Context) {
	if srv.appStream == nil || srv.sseMultiplexer == nil {
		return
	}

	srv.bridgeAppEvents(srv.sseMultiplexer.Context(), srv.appStream.Subscribe)
	logger.Info(ctx, "SSE invalidation stream configured for multiplexed topics")
}

// bridgeAppEvents wakes, until ctx ends, the topics that the file changes
// of the default namespace's directories reach: the default namespace's, and
// those of the watched namespaces that a migration made from a v2 workspace,
// whose files may stay there. A change of the queues every namespace shares
// reaches the queue topics of every namespace. subscribe subscribes to the
// changes; after a burst that drops the subscription, every file-backed
// topic reads again.
func (srv *Server) bridgeAppEvents(ctx context.Context, subscribe func(context.Context) (<-chan sse.AppEvent, func())) {
	events, unsubscribe := subscribe(ctx)
	go followAppEvents(ctx, subscribe, events, unsubscribe, func(event sse.AppEvent) {
		if event.Type == sse.AppEventTypeSharedQueue {
			srv.wakeSharedQueueTopics()
			return
		}
		if event.Type == sse.AppEventTypeReset && srv.namespaceStreams != nil {
			// The changes a reset stands for may include the shared queues'.
			srv.wakeSharedQueueTopics()
		}
		srv.wakeMultiplexedTopicsForAppEvent("", event)
		if srv.namespaceStreams != nil && wakesInPlaceNamespaces(event.Type) {
			for _, scope := range srv.namespaceStreams.inPlaceScopes() {
				srv.wakeMultiplexedTopicsForAppEvent(scope, event)
			}
		}
	})
}

// wakeSharedQueueTopics wakes the queue topics of every namespace for a change
// of a queue that every namespace shares, since each namespace's queue pages
// show it.
func (srv *Server) wakeSharedQueueTopics() {
	if srv.sseMultiplexer == nil {
		return
	}
	srv.sseMultiplexer.WakeTopicTypeInEveryScope(sse.TopicTypeQueues)
	srv.sseMultiplexer.WakeTopicTypeInEveryScope(sse.TopicTypeQueueItems)
}

// wakeMultiplexedTopicsForAppEvent wakes the topics of scope that a file
// change of its namespace reaches.
func (srv *Server) wakeMultiplexedTopicsForAppEvent(scope string, event sse.AppEvent) {
	if srv.sseMultiplexer == nil {
		return
	}

	mux := srv.sseMultiplexer
	switch event.Type {
	case sse.AppEventTypeDAGChanged:
		mux.WakeTopicType(scope, sse.TopicTypeDAGsList)
		mux.WakeTopicType(scope, sse.TopicTypeServiceDAGs)
		mux.WakeTopicType(scope, sse.TopicTypeDAG)
		mux.WakeTopicType(scope, sse.TopicTypeDAGHistory)
	case sse.AppEventTypeScheduler:
		mux.WakeTopicType(scope, sse.TopicTypeDAGsList)
		mux.WakeTopicType(scope, sse.TopicTypeDAG)
		mux.WakeTopicType(scope, sse.TopicTypeServiceDAGs)
	case sse.AppEventTypeQueue, sse.AppEventTypeSharedQueue:
		mux.WakeTopicType(scope, sse.TopicTypeQueues)
		if event.QueueName != "" {
			mux.WakeTopic(scope, sse.TopicTypeQueueItems, event.QueueName)
		} else {
			mux.WakeTopicType(scope, sse.TopicTypeQueueItems)
		}
	case sse.AppEventTypeWiki:
		srv.wakeWikiTopics(scope)
	case sse.AppEventTypeReset:
		srv.wakeAllMultiplexedFileBackedTopics(scope)
	}
}

func (srv *Server) wakeAllMultiplexedFileBackedTopics(scope string) {
	for _, topicType := range []sse.TopicType{
		sse.TopicTypeDAGRun,
		sse.TopicTypeSubDAGRun,
		sse.TopicTypeDAG,
		sse.TopicTypeDAGHistory,
		sse.TopicTypeDAGRuns,
		sse.TopicTypeQueueItems,
		sse.TopicTypeQueues,
		sse.TopicTypeDAGsList,
		sse.TopicTypeServiceDAGs,
	} {
		srv.sseMultiplexer.WakeTopicType(scope, topicType)
	}
	srv.wakeWikiTopics(scope)
}

// dagMutationWakes returns what wakes the topics of scope that a DAG change
// through the API reaches.
func (srv *Server) dagMutationWakes(scope string) func(fileName string) {
	return func(fileName string) {
		if srv.sseMultiplexer == nil {
			return
		}
		srv.sseMultiplexer.WakeTopicType(scope, sse.TopicTypeDAGsList)
		srv.sseMultiplexer.WakeTopicType(scope, sse.TopicTypeServiceDAGs)
		srv.sseMultiplexer.WakeTopic(scope, sse.TopicTypeDAG, fileName)
	}
}

// wikiMutationWakes returns what wakes the wiki topics of scope after a
// wiki change through the API.
func (srv *Server) wikiMutationWakes(scope string) func() {
	return func() {
		if srv.sseMultiplexer == nil {
			return
		}
		srv.wakeWikiTopics(scope)
	}
}

// connectionsChanged tells the API of each namespace that a connection's
// status may have changed.
func (srv *Server) connectionsChanged() {
	if srv.namespaceAPIs != nil {
		srv.namespaceAPIs.connectionsChanged()
		return
	}
	srv.apiV1.ConnectionsChanged()
}

// wakeConnectionAttention refreshes the attention topic after this process
// changes a connection's status or refresh token expiry, or removes one.
// Each namespace counts again, since every count includes the server-wide
// notification connection.
func (srv *Server) wakeConnectionAttention() {
	srv.connectionsChanged()
	if srv.sseMultiplexer == nil {
		return
	}
	srv.sseMultiplexer.WakeTopicTypeInEveryScope(sse.TopicTypeConnectionAttention)
}

func (srv *Server) wakeWikiTopics(scope string) {
	for _, topicType := range wikiSSETopicTypes {
		srv.sseMultiplexer.WakeTopicType(scope, topicType)
	}
}

func (srv *Server) setupMCPRoute(ctx context.Context, r *chi.Mux) {
	mcpPath := pathutil.BuildPublicEndpointPath(srv.funcsConfig.BasePath, "mcp")
	mcpHandler := dagumcp.NewHTTPHandler(srv.apiV1, srv.watchMCPTopic)
	authOpts := srv.buildStreamAuthOptions("Dagu MCP")
	authOpts.RequiredAPIKeySurface = authmodel.APIKeySurfaceMCP
	authOpts.OnDenied = srv.logMCPAuthDenied

	r.Group(func(r chi.Router) {
		r.Use(srv.mcpAuditSeedMiddleware())
		r.Use(auth.QueryTokenMiddleware())
		r.Use(auth.Middleware(authOpts))
		r.Use(srv.apiV1.ExternalMCPAuthorization)
		r.Use(srv.injectDefaultStreamUserMiddleware())
		r.Use(srv.mcpAuditSubjectMiddleware())
		r.Use(clearWriteDeadlineMiddleware)
		r.Handle(mcpPath, mcpHandler)
	})

	logger.Info(ctx, "MCP route configured", slog.String("path", mcpPath))
}

// CloudMCPHandler returns the MCP handler for the calls Dagu Cloud carries to
// this server. approvals reports whether those calls may decide steps waiting
// for a person.
func (srv *Server) CloudMCPHandler(approvals func(context.Context) bool) http.Handler {
	return dagumcp.NewCloudHandler(srv.apiV1, approvals, srv.watchMCPTopic)
}

func clearWriteDeadlineMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
			logger.Warn(r.Context(), "Failed to clear write deadline for MCP response",
				tag.Error(err),
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
			)
		}
		next.ServeHTTP(w, r)
	})
}

func (srv *Server) registerDedicatedSSEFetchers(registrar *sse.Multiplexer) {
	// Each namespace topic reads with the API of its stream's namespace.
	registrar.RegisterFetcher(sse.TopicTypeDAGRun, srv.streamFetch((*apiv1.API).GetDAGRunDetailsData))
	registrar.RegisterFetcher(sse.TopicTypeSubDAGRun, srv.streamFetch((*apiv1.API).GetSubDAGRunDetailsData))
	registrar.RegisterFetcher(sse.TopicTypeDAG, srv.streamFetch((*apiv1.API).GetDAGDetailsData))
	registrar.RegisterFetcher(sse.TopicTypeDAGHistory, srv.streamFetch((*apiv1.API).GetDAGHistoryData))
	registrar.RegisterFetcher(sse.TopicTypeDAGRunLogs, srv.streamFetch((*apiv1.API).GetDAGRunLogsData))
	registrar.RegisterFetcher(sse.TopicTypeStepLog, srv.streamFetch((*apiv1.API).GetStepLogData))
	registrar.RegisterFetcher(sse.TopicTypeStepErrorLog, srv.streamFetch((*apiv1.API).GetStepErrorLogData))
	registrar.RegisterFetcher(sse.TopicTypeDAGRuns, srv.streamFetch((*apiv1.API).GetDAGRunsListData))
	registrar.RegisterValidator(sse.TopicTypeDAGRuns, srv.streamValidate((*apiv1.API).ValidateDAGRunsListQuery))
	registrar.RegisterFetcher(sse.TopicTypeDAGRunActivity, srv.streamFetch((*apiv1.API).GetDAGRunActivityData))
	registrar.RegisterValidator(sse.TopicTypeDAGRunActivity, srv.streamValidate((*apiv1.API).ValidateDAGRunActivityQuery))
	// Each activity refetch scans the whole window, so bursts of run events
	// are merged into at most one refetch per interval.
	registrar.SetMinInterval(sse.TopicTypeDAGRunActivity, dagRunActivityMinInterval)
	registrar.SetMaxInterval(sse.TopicTypeDAGRunActivity, dagRunActivityMaxInterval)
	registrar.SetMaxInterval(sse.TopicTypeDAGRuns, dagRunsMaxInterval)
	registrar.RegisterFetcher(sse.TopicTypeQueues, srv.streamFetch((*apiv1.API).GetQueuesListData))
	registrar.RegisterFetcher(sse.TopicTypeDAGsList, srv.streamFetch((*apiv1.API).GetDAGsListData))
	registrar.RegisterFetcher(sse.TopicTypeServiceDAGs, srv.streamFetch((*apiv1.API).GetServiceDAGsData))
	// A service DAG restarts all the time, and a refetch reads the latest run
	// of every service DAG, so bursts of run events are merged into one refetch.
	registrar.SetMinInterval(sse.TopicTypeServiceDAGs, serviceDAGsMinInterval)
	registrar.SetMaxInterval(sse.TopicTypeServiceDAGs, serviceDAGsMaxInterval)
	registrar.RegisterFetcher(sse.TopicTypeBackfill, srv.streamFetch((*apiv1.API).GetBackfillData))
	registrar.SetMinInterval(sse.TopicTypeBackfill, backfillMinInterval)
	for _, topicType := range []sse.TopicType{sse.TopicTypeWikiPage, sse.TopicTypeLegacyDoc} {
		registrar.RegisterFetcher(topicType, srv.streamFetch((*apiv1.API).GetWikiPageContentData))
	}
	for _, topicType := range []sse.TopicType{sse.TopicTypeWikiTree, sse.TopicTypeLegacyDocTree} {
		registrar.RegisterFetcher(topicType, srv.streamFetch((*apiv1.API).GetWikiPageTreeData))
	}

	appStreamAvailable := srv.appStream != nil
	if appStreamAvailable {
		for _, topicType := range wikiSSETopicTypes {
			registrar.SetRefreshMode(topicType, sse.TopicRefreshModeOnDemand)
		}
		registrar.SetPublishOnWake(sse.TopicTypeWikiTree, true)
		registrar.SetPublishOnWake(sse.TopicTypeLegacyDocTree, true)
	}

	// Run-driven topics have an event-store invalidation path. Keeping them on
	// demand avoids repeated history and run-list reads while browsers are
	// connected; DAG-run event collection wakes the exact and aggregate topics.
	if srv.eventService != nil {
		for _, topicType := range []sse.TopicType{
			sse.TopicTypeDAGRun,
			sse.TopicTypeSubDAGRun,
			sse.TopicTypeDAGHistory,
			sse.TopicTypeDAGRuns,
			sse.TopicTypeDAGRunActivity,
			sse.TopicTypeQueues,
			sse.TopicTypeBackfill,
		} {
			registrar.SetRefreshMode(topicType, sse.TopicRefreshModeOnDemand)
		}
		registrar.SetMaxInterval(sse.TopicTypeBackfill, backfillMaxInterval)
		for _, topicType := range []sse.TopicType{sse.TopicTypeDAGRun, sse.TopicTypeSubDAGRun} {
			registrar.SetMaxInterval(topicType, dagRunMaxInterval)
			registrar.SetSettledCheck(topicType, apiv1.DAGRunDetailsEnded)
		}
		// Only the run events feed the change feed, so without them the
		// topic is unsupported and a list polls the activity instead.
		registrar.RegisterFetcher(sse.TopicTypeDAGRunChanges, srv.streamFetch((*apiv1.API).GetDAGRunChangesData))
		registrar.SetRefreshMode(sse.TopicTypeDAGRunChanges, sse.TopicRefreshModeOnDemand)
		registrar.SetMinInterval(sse.TopicTypeDAGRunChanges, dagRunChangesMinInterval)
		registrar.SetMaxInterval(sse.TopicTypeDAGRunChanges, dagRunChangesMaxInterval)
		// The run events alone fill the notices, so only a change of a run
		// wakes the topic, and a refetch reads no runs.
		registrar.RegisterFetcher(sse.TopicTypeDAGRunNotices, srv.streamFetch((*apiv1.API).GetDAGRunNoticesData))
		registrar.SetRefreshMode(sse.TopicTypeDAGRunNotices, sse.TopicRefreshModeOnDemand)
		registrar.SetMinInterval(sse.TopicTypeDAGRunNotices, dagRunNoticesMinInterval)
		// The connection store's reports of this process's changes and the
		// connection events of other processes wake the attention topic.
		// Without the event store it is unsupported, and the badge polls
		// instead.
		// While connections are off, the topic does not exist.
		if srv.config != nil && srv.config.ConnectionsEnabled {
			registrar.RegisterFetcher(sse.TopicTypeConnectionAttention, srv.streamFetch((*apiv1.API).GetConnectionAttentionData))
			registrar.SetRefreshMode(sse.TopicTypeConnectionAttention, sse.TopicRefreshModeOnDemand)
			registrar.SetMinInterval(sse.TopicTypeConnectionAttention, connectionAttentionMinInterval)
			registrar.SetMaxInterval(sse.TopicTypeConnectionAttention, connectionAttentionMaxInterval)
		}
		if appStreamAvailable {
			registrar.SetRefreshMode(sse.TopicTypeDAGsList, sse.TopicRefreshModeOnDemand)
			registrar.SetPublishOnWake(sse.TopicTypeDAGsList, true)
			// DAG details also need file wakes: definition, base config,
			// suspension, and scheduler state changes.
			registrar.SetRefreshMode(sse.TopicTypeDAG, sse.TopicRefreshModeOnDemand)
			registrar.SetMaxInterval(sse.TopicTypeDAG, dagDetailsMaxInterval)
			// DAG changes, such as a suspension, reach this topic through the
			// app stream. A wake that leaves the list unchanged sends nothing.
			registrar.SetRefreshMode(sse.TopicTypeServiceDAGs, sse.TopicRefreshModeOnDemand)
		}
		registrar.SetPublishOnWake(sse.TopicTypeDAGRuns, true)
		registrar.SetPublishOnWake(sse.TopicTypeQueues, true)
		if srv.config != nil && srv.config.NamespacesEnabled {
			registrar.SetMaxInterval(sse.TopicTypeQueues, queuesMaxInterval)
		}
	}
}

// externalAuthzLicensed reports whether the license of manager enables the
// external authorization hook, which stands in for SSO and RBAC.
func externalAuthzLicensed(manager *license.Manager) bool {
	if manager == nil {
		return false
	}
	checker := manager.Checker()
	return checker.IsFeatureEnabled(license.FeatureSSO) && checker.IsFeatureEnabled(license.FeatureRBAC)
}

// streamRecheck returns the check that an event stream runs at each
// heartbeat: that of its caller, and the external check while the external
// authorization hook is on.
// A stream that the external policy no longer allows is closed rather than
// emptied: its session then takes no new topics, and reopening it asks the
// PDP again.
func (srv *Server) streamRecheck() func(context.Context) error {
	if !srv.config.Server.Auth.External.Enabled {
		return srv.recheckStream
	}
	return func(ctx context.Context) error {
		if err := srv.recheckStream(ctx); err != nil {
			return err
		}
		if err := srv.apiV1.RecheckExternalStream(ctx); err != nil {
			return fmt.Errorf("%w: %w", sse.ErrUnauthenticated, err)
		}
		return nil
	}
}

func (srv *Server) injectDefaultStreamUserMiddleware() func(http.Handler) http.Handler {
	if srv.config.Server.Auth.Mode != config.AuthModeNone {
		return func(next http.Handler) http.Handler {
			return next
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if user, ok := authmodel.UserFromContext(r.Context()); ok && user != nil {
				next.ServeHTTP(w, r)
				return
			}

			ctx := authmodel.WithUser(r.Context(), &authmodel.User{
				ID:       "admin",
				Username: "admin",
				Role:     authmodel.RoleAdmin,
			})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// buildStreamAuthOptions builds auth options for streaming endpoints.
// In basic auth mode, auth is disabled because EventSource/WebSocket cannot send
// Basic auth headers. This matches the pre-existing behavior.
func (srv *Server) buildStreamAuthOptions(realm string) auth.Options {
	authCfg := srv.config.Server.Auth

	// When auth mode is "none", disable all authentication entirely.
	if authCfg.Mode == config.AuthModeNone {
		return auth.Options{Realm: realm}
	}

	// Basic auth mode: require credentials for SSE endpoints just like REST.
	// Browsers handle 401 + WWW-Authenticate: Basic challenges natively,
	// caching credentials per origin/realm, so EventSource requests will
	// include Basic auth automatically after the user authenticates once.
	if authCfg.Mode == config.AuthModeBasic {
		return auth.Options{
			Realm:                 realm,
			BasicAuthEnabled:      true,
			AuthRequired:          true,
			RequiredAPIKeySurface: authmodel.APIKeySurfaceREST,
			Creds:                 map[string]string{authCfg.Basic.Username: authCfg.Basic.Password},
		}
	}

	opts := auth.Options{
		Realm:                 realm,
		AuthRequired:          true,
		RequiredAPIKeySurface: authmodel.APIKeySurfaceREST,
	}

	if authCfg.Mode == config.AuthModeBuiltin && srv.authService != nil {
		opts.JWTValidator = srv.authService
		if srv.authService.HasAPIKeyStore() {
			opts.APIKeyValidator = srv.authService
		}
		opts.SocketUser = srv.socketUser
	}

	return opts
}

// startServer serves on the bound listener and reports any failure other than
// a requested shutdown to serveErr.
func (srv *Server) startServer(ctx context.Context, serveErr chan<- error) {
	var err error
	if tlsCfg := srv.config.Server.TLS; tlsCfg != nil {
		logger.Info(ctx, "Starting TLS server", tag.Cert(tlsCfg.CertFile), slog.String("key", tlsCfg.KeyFile))
		err = srv.httpServer.ServeTLS(srv.listener, "", "")
	} else {
		err = srv.httpServer.Serve(srv.listener)
	}
	if !errors.Is(err, http.ErrServerClosed) {
		serveErr <- err
	}
}

// Shutdown gracefully shuts down the server.
func (srv *Server) Shutdown(ctx context.Context) error {
	shutdownCtx, cancel := newServerShutdownContext(ctx)
	defer cancel()

	return runShutdownSequence(shutdownCtx, srv.shutdownActions(shutdownCtx))
}

func newServerShutdownContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), serverShutdownTimeout)
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, serverShutdownTimeout)
}

func newGracefulShutdownContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), serverShutdownTimeout)
	}
	return context.WithTimeout(context.WithoutCancel(ctx), serverShutdownTimeout)
}

func newShutdownPhaseContext(parent context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if budget <= 0 {
		return context.WithCancel(parent)
	}
	if deadline, ok := parent.Deadline(); ok {
		candidate := time.Now().Add(budget)
		if candidate.Before(deadline) {
			return context.WithDeadline(parent, candidate)
		}
		return context.WithDeadline(parent, deadline)
	}
	return context.WithTimeout(parent, budget)
}

func (srv *Server) shutdownActions(ctx context.Context) shutdownActions {
	actions := shutdownActions{}

	if srv.syncService != nil || srv.namespaceSyncs != nil {
		actions.stopSync = func() error {
			// The namespaces' syncs start and stop git_sync.
			if srv.namespaceSyncs != nil {
				srv.namespaceSyncs.stop()
				return nil
			}
			if err := srv.syncService.Stop(); err != nil {
				logger.Warn(ctx, "Failed to stop git sync service", tag.Error(err))
				return err
			}
			return nil
		}
	}
	if srv.appStream != nil && srv.sseMultiplexer == nil {
		actions.shutdownSSEMultiplexer = func() {
			srv.appStream.Shutdown()
			logger.Info(ctx, "App SSE stream shut down")
		}
	}
	if srv.sseMultiplexer != nil {
		actions.shutdownSSEMultiplexer = func() {
			if srv.appStream != nil {
				srv.appStream.Shutdown()
				logger.Info(ctx, "App SSE stream shut down")
			}
			srv.sseMultiplexer.Shutdown()
			logger.Info(ctx, "SSE multiplexer shut down")
		}
	}
	if srv.httpServer != nil {
		actions.beforeHTTPShutdown = func() {
			logger.Info(ctx, "Server is shutting down", tag.Addr(srv.httpServer.Addr))
			// A held Try it call would keep its request open past the
			// shutdown budget.
			if srv.apiV1 != nil {
				srv.apiV1.CancelToolCalls()
			}
			if srv.oauthCallbacks != nil {
				srv.oauthCallbacks.close()
			}
		}
		actions.disableHTTPKeepAlives = func() {
			for _, server := range srv.httpServers() {
				server.SetKeepAlivesEnabled(false)
			}
		}
		actions.shutdownHTTP = func(shutdownCtx context.Context) error {
			err := shutdownHTTPServers(shutdownCtx, srv.httpServers())
			srv.awaitLocalSocket(shutdownCtx)
			return err
		}
	}
	if srv.terminalManager != nil {
		actions.shutdownTerminal = func(shutdownCtx context.Context) error {
			if err := srv.terminalManager.Shutdown(shutdownCtx); err != nil {
				logger.Warn(ctx, "Terminal manager did not shut down cleanly", tag.Error(err))
				return err
			}
			logger.Info(ctx, "Terminal manager shut down")
			return nil
		}
	}
	if srv.auditStore != nil {
		actions.closeAudit = func() error {
			if err := srv.auditStore.Close(); err != nil {
				logger.Warn(ctx, "Failed to close audit store", tag.Error(err))
				return err
			}
			return nil
		}
	}

	return actions
}

func runShutdownSequence(shutdownCtx context.Context, actions shutdownActions) error {
	var shutdownErr error

	if actions.stopSync != nil {
		_ = actions.stopSync()
	}
	if actions.shutdownSSEMultiplexer != nil {
		actions.shutdownSSEMultiplexer()
	}
	if actions.shutdownHTTP != nil {
		if actions.beforeHTTPShutdown != nil {
			actions.beforeHTTPShutdown()
		}
		if actions.disableHTTPKeepAlives != nil {
			actions.disableHTTPKeepAlives()
		}
		httpCtx, cancelHTTP := newShutdownPhaseContext(shutdownCtx, httpShutdownBudget)
		if err := actions.shutdownHTTP(httpCtx); err != nil {
			shutdownErr = errors.Join(shutdownErr, err)
		}
		cancelHTTP()
	}
	if actions.shutdownTerminal != nil {
		terminalCtx, cancelTerminal := newShutdownPhaseContext(shutdownCtx, 0)
		if err := actions.shutdownTerminal(terminalCtx); err != nil {
			shutdownErr = errors.Join(shutdownErr, err)
		}
		cancelTerminal()
	}
	if actions.closeAudit != nil {
		_ = actions.closeAudit()
	}

	return shutdownErr
}

// setupGracefulShutdown waits until ctx ends, a shutdown signal arrives, or
// serving fails, then shuts the server down. It returns the serving failure.
func (srv *Server) setupGracefulShutdown(ctx context.Context, serveErr <-chan error) error {
	var (
		received os.Signal
		failure  error
	)
	if signalctx.OSSignalsDisabled(ctx) {
		select {
		case <-ctx.Done():
			logger.Info(ctx, "Context done, shutting down server")
		case failure = <-serveErr:
		case <-srv.restartRequested:
			failure = ErrRestartRequested
		}
	} else {
		quit := make(chan os.Signal, 1)
		signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

		select {
		case <-ctx.Done():
			logger.Info(ctx, "Context done, shutting down server")
		case sig := <-quit:
			received = sig
			logger.Info(ctx, "Received shutdown signal", slog.String("signal", sig.String()))
		case failure = <-serveErr:
		case <-srv.restartRequested:
			failure = ErrRestartRequested
		}
		signal.Stop(quit)
	}

	if received == nil {
		_ = errors.As(context.Cause(ctx), &received)
	}
	runsDone := launcher.StopRuns(ctx, received, srv.config.SignalHandling.DrainTimeout)

	shutdownCtx, cancel := newGracefulShutdownContext(ctx)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error(ctx, "Failed to shutdown server gracefully", tag.Error(err))
	}
	if srv.onStopped != nil {
		srv.onStopped()
	}
	// Runner cleanup has its own DAG budget, independent of HTTP shutdown.
	<-runsDone
	return failure
}
