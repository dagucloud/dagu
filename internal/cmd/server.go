// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/agentsession"
	"github.com/dagucloud/dagu/v2/internal/cloudaccess"
	"github.com/dagucloud/dagu/v2/internal/cloudrelay"
	"github.com/dagucloud/dagu/v2/internal/cloudreport"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/netutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/secret"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	frontendfile "github.com/dagucloud/dagu/v2/internal/service/frontend/file"
	"github.com/dagucloud/dagu/v2/internal/service/resource"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/tunnel"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

func Server(serverOpts ...frontend.ServerOption) *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "server [flags]",
			Short: "Start the web UI server for DAG management",
			Long: `Launch the Dagu web server that provides a graphical interface for monitoring and managing DAGs.

The web UI allows you to:
- View and manage DAG definitions
- Monitor active and historical DAG-runs
- Inspect DAG-run details including step status and logs
- Start, stop, and retry DAG-runs 
- View execution history and statistics

Flags:
  --host string    Host address to bind the server to (default: 127.0.0.1)
  --port int       Port number to listen on (default: 8080)
  --dags string    Path to the directory containing DAG definition files

Example:
  dagu server --host=0.0.0.0 --port=8080 --dags=/path/to/dags
`,
		}, serverFlags, func(ctx *Context, args []string) error {
			return runServer(ctx, args, serverOpts...)
		},
	)
}

var serverFlags = []commandLineFlag{dagsFlag, namespacesDirFlag, legacyNamespacesDirFlag, hostFlag, portFlag, tunnelFlag, tunnelTokenFlag, tunnelFunnelFlag, tunnelHTTPSFlag}

const localAgentSessionShutdownTimeout = 10 * time.Second

// webPortInUseHint explains a web UI listen failure caused by a taken port.
const webPortInUseHint = "another Dagu may be running; stop it, or choose a free port with --port or DAGU_PORT"

// newServer returns the server of every command that serves the web UI and the
// API. It also starts what keeps Dagu Cloud's copy of the server's identity
// keys current, until ctx is done or stopUpload returns.
func newServer(
	ctx *Context,
	rs *resource.Service,
	stores frontend.Stores,
	namespaces *persisfile.NamespaceStoreCache,
	opts ...frontend.ServerOption,
) (server *frontend.Server, stopUpload func(), err error) {
	coordinatorClient, err := ctx.NewCoordinatorClient()
	if err != nil {
		return nil, nil, err
	}
	uploader, err := newIdentityUploader(ctx, stores.Audit)
	if err != nil {
		return nil, nil, err
	}
	server, err = frontend.NewServer(frontend.ServerConfig{
		Context:              ctx.Context,
		Config:               ctx.Config,
		DAGRepository:        ctx.Persistence.DAGRepository,
		DAGRunRepository:     ctx.Persistence.DAGRunRepository,
		ArtifactRepository:   ctx.Persistence.ArtifactRepository,
		ProcRepository:       ctx.Persistence.ProcRepository,
		QueueStore:           ctx.Persistence.QueueStore,
		DAGRunManager:        ctx.DAGRunMgr,
		CoordinatorClient:    coordinatorClient,
		ServiceRegistry:      ctx.Persistence.ServiceRegistry,
		DAGRunLeaseStore:     ctx.Persistence.DAGRunLeaseStore,
		WorkerHeartbeatStore: ctx.Persistence.WorkerHeartbeatStore,
		SchedulerStateStore:  ctx.Persistence.SchedulerStateStore,
		BackfillStore:        ctx.Persistence.BackfillStore,
		SchedulerPauseStore:  ctx.Persistence.SchedulerPauseStore,
		RestartBackoffStore:  ctx.Persistence.RestartBackoffStore,
		PeriodStore:          ctx.Persistence.PeriodStore,
		Caches:               ctx.Caches,
		LicenseManager:       ctx.LicenseManager,
		ResourceService:      rs,
		Stores:               stores,
		NamespaceStores:      namespaces,
	}, append(opts,
		frontend.WithSandboxHost(sandboxHost{host: sandboxstep.HostOf(ctx.Config), sources: ctx.Config.Sources}),
		frontend.WithAPIOption(apiv1.WithCloudIdentity(uploader)),
		frontend.WithAPIOption(apiv1.WithWorkerCertificateStore(ctx.workerCertificateStore())),
	)...)
	if err != nil {
		return nil, nil, err
	}
	return server, startIdentityUploader(ctx, uploader), nil
}

// servedNamespaces returns the server options that let webhook requests
// reach the namespaces whose stores cache holds, and the queue paths read the
// queues every namespace shares. It returns none on a nil cache.
func (c *Context) servedNamespaces(cache *persisfile.NamespaceStoreCache) []frontend.ServerOption {
	if cache == nil {
		return nil
	}
	namespaces := frontendfile.NewWebhookNamespaces(c.Config, c.serverStores, namespaceregistry.New(c.Config.Paths.DataDir), cache)
	opts := []frontend.ServerOption{frontend.WithAPIOption(apiv1.WithWebhookNamespaces(namespaces))}
	if c.serverStores.QueueStore != nil {
		opts = append(opts, frontend.WithAPIOption(apiv1.WithSharedQueues(c.serverStores.QueueStore)))
	}
	return opts
}

// registerServer lists the server in the service registry, where the
// namespaces that cache releases are recorded, so a namespace delete waits for
// it. The returned func removes the entry once the server stops. A server
// that is not registered would not hold off a namespace delete, so a failed
// registration is an error. It does nothing on a nil cache.
func (c *Context) registerServer(ctx context.Context, cache *persisfile.NamespaceStoreCache) (unregister func(), err error) {
	if cache == nil {
		return func() {}, nil
	}
	registry := c.serverStores.ServiceRegistry
	hostname, _ := os.Hostname()
	host := serviceregistry.HostInfo{
		ID:        serverInstanceID(hostname),
		Host:      hostname,
		Port:      c.Config.Server.Port,
		Status:    serviceregistry.ServiceStatusActive,
		StartedAt: time.Now(),
	}
	// The entry is renewed until unregister, not only until ctx ends, so it
	// stays live while shutdown waits for the namespaces' pulls.
	if err := registry.Register(context.WithoutCancel(ctx), serviceregistry.ServiceNameServer, host); err != nil {
		return nil, fmt.Errorf("failed to register with service registry: %w", err)
	}
	return func() { registry.Unregister(context.WithoutCancel(ctx)) }, nil
}

// serverInstanceID returns the service registry ID of a server on the host
// called hostname. A random part keeps apart servers that share a host name
// and process ID, as containers can, so one never overwrites another's
// entry.
func serverInstanceID(hostname string) string {
	return fmt.Sprintf("%s-%d-%s", hostname, os.Getpid(), uuid.NewString())
}

// runServer initializes and runs the web UI server and its resource monitoring service.
// It logs startup info, starts the resource service (deferring its shutdown and logging any stop errors),
// constructs the server with that resource service, and then begins serving.
// It returns an error if the resource service fails to start, the server fails to initialize, or serving fails.
func runServer(ctx *Context, _ []string, serverOpts ...frontend.ServerOption) error {
	if _, err := launchRunsInDesktopMode(ctx); err != nil {
		return err
	}
	// Create a context that will be cancelled on interrupt signal.
	// This must be created BEFORE server initialization so auth provider init can be cancelled.
	signalCtx, stop := notifyShutdownContext(ctx.Context, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// NewContext took the start lock, when the runtime folder exists, and
	// the profile lock of a socket server.
	profile, records := ctx.profile, ctx.records
	defer profile.release()

	// Create a signal-aware context for services
	serviceCtx := ctx.WithContext(ctx.withRunRegistry(signalCtx))
	// The cache is created before the local cleanup loop, which follows it;
	// it opens no store until it runs below, after the server is listed.
	namespaces := serviceCtx.newNamespaceStoreCache()
	openCodeHost := opencodehost.New(signalCtx, ctx.Config.OpenCode)
	cleanupCancel, cleanupDone := startLocalAgentSessionCleanup(signalCtx, ctx.Persistence, namespaces, openCodeHost)
	var tunnelService *tunnel.Service
	var resourceService *resource.Service
	var cloudReporter *cloudreport.Reporter
	stopCloudAccess := func() {}
	waitCloudAudit := func() {}
	defer func() {
		stop()
		stopCloudAccess()
		if cloudReporter != nil {
			cloudReporter.Stop()
		}
		waitCloudAudit()
		if resourceService != nil {
			if err := resourceService.Stop(ctx); err != nil {
				logger.Error(ctx, "Failed to stop resource service", tag.Error(err))
			}
		}
		if tunnelService != nil {
			if err := tunnelService.Stop(ctx); err != nil {
				logger.Error(ctx, "Failed to stop tunnel service", tag.Error(err))
			}
		}
		if ctx.LicenseManager != nil {
			ctx.LicenseManager.Stop()
		}
		shutdownCtx, shutdownCancel := localAgentSessionShutdownContext(ctx)
		defer shutdownCancel()
		if err := stopLocalAgentSessionCleanup(shutdownCtx, cleanupCancel, cleanupDone, openCodeHost); err != nil {
			logger.Error(ctx, "Failed to stop local agent session services", tag.Error(err))
		}
	}()
	serverOpts = append(serverOpts, frontend.WithAPIOption(apiv1.WithOpenCodeHost(openCodeHost)))

	stores, err := frontendfile.NewStores(serviceCtx, serviceCtx.Config, serviceCtx.serverStores, serviceCtx.settings)
	if err != nil {
		return err
	}
	serviceCtx = serviceCtx.withEvent(stores.Event)

	logger.Info(serviceCtx, "Server initialization",
		tag.Host(serviceCtx.Config.Server.Host),
		tag.Port(serviceCtx.Config.Server.Port),
	)
	warnTestNamedDAGs(serviceCtx)

	// Initialize tunnel service if enabled
	tunnelService, err = initTunnelService(ctx.Config)
	if err != nil {
		return fmt.Errorf("failed to initialize tunnel: %w", err)
	}

	// Initialize resource monitoring service, but don't start it yet.
	// Resource monitoring must start AFTER server init to avoid race condition
	// with auth provider initialization (gopsutil conflicts with net/http dial).
	resourceService = resource.NewService(ctx.Config)

	serverOpts = append([]frontend.ServerOption(nil), serverOpts...)
	if tunnelService != nil {
		serverOpts = append(serverOpts, frontend.WithTunnelService(tunnelService))
	}
	cloudMonitoring := newCloudReportMonitoring(serviceCtx)
	if cloudMonitoring != nil {
		serverOpts = append(serverOpts, frontend.WithAPIOption(apiv1.WithCloudReport(cloudMonitoring)))
	}
	cloudAccess := newCloudAccess(serviceCtx)
	if cloudAccess != nil {
		serverOpts = append(serverOpts, frontend.WithAPIOption(apiv1.WithCloudAccess(cloudAccess)))
	}
	serverOpts = append(serverOpts, ctx.instance.apiOption())
	printBanner := printStartupBanner(serviceCtx, stores.AuthSetupRequired)
	var server *frontend.Server
	serverOpts = append(serverOpts, frontend.WithOnReady(func(url string) {
		records.publish(serviceCtx, url, server.ServesLocalSocket(), "")
		profile.started()
		// Quiet and headless servers print no banner.
		if printBanner != nil {
			printBanner(url)
		}
	}))
	serverOpts = append(serverOpts, profile.serverOptions()...)
	webStopped, onWebStopped := closedOnce()
	serverOpts = append(serverOpts, frontend.WithOnStopped(func() {
		onWebStopped()
		// The listeners are closed; runs may drain long after. A stop on a
		// signal took the start lock before they closed; any other stop
		// takes it here, for the records.
		lockCtx, cancelLock := context.WithTimeout(context.WithoutCancel(serviceCtx), serviceStopTimeout)
		profile.stop(lockCtx)
		cancelLock()
		records.withdraw(ctx)
		profile.closed(webStopped, nil, serviceStopTimeout)
	}))
	startBrowserReaper(signalCtx, ctx.Config.Paths.DataDir, runRepositoryOf(ctx.Persistence.DAGRunRepository, namespaces))
	sweepAgentTurns(ctx, agentTurnsWait)
	serverOpts = append(serverOpts, serviceCtx.servedNamespaces(namespaces)...)
	// The server is listed before its cache opens any store, so a delete
	// never misses it.
	unregister, err := serviceCtx.registerServer(serviceCtx, namespaces)
	if err != nil {
		return err
	}
	defer unregister()
	runNamespaceStores(serviceCtx, namespaces)

	// Initialize server (includes auth setup). Use serviceCtx so auth providers can
	// respond to termination signals during potentially slow network operations.
	server, stopUpload, err := newServer(serviceCtx, resourceService, stores, namespaces, serverOpts...)
	if err != nil {
		return fmt.Errorf("failed to initialize server: %w", err)
	}
	defer stopUpload()

	// Start resource monitoring now that server initialization is complete.
	if err := resourceService.Start(serviceCtx); err != nil {
		return fmt.Errorf("failed to start resource service: %w", err)
	}

	// Start the tunnel after the server is initialized; the server serves
	// its listener once it serves.
	if tunnelService != nil {
		if err := tunnelService.Start(serviceCtx); err != nil {
			// Log warning but continue without tunnel - graceful degradation
			logger.Warn(serviceCtx, "Tunnel failed to start (server will continue without tunnel)",
				tag.Error(err),
			)
		} else {
			// Log tunnel URL prominently on success
			logTunnelStatus(serviceCtx, tunnelService)
		}
	}

	auditShipper := startCloudAudit(serviceCtx, stores.Secret)
	cloudReporter = startCloudReport(serviceCtx, cloudMonitoring, cloudAccess, resourceService,
		cloudreport.Audit{Level: ctx.Config.Cloud.Audit, Backlog: auditShipper}, namespaces)
	waitCloudAudit = watchCloudAudit(signalCtx, webStopped, auditShipper, ctx.Config.Cloud.AuditDrainTimeout)
	stopCloudAccess = startCloudAccess(serviceCtx, cloudAccess, server)

	// The listeners close under the start lock.
	err = restartExit(server.Serve(profile.webContext(serviceCtx, serviceStopTimeout)))
	stop() // Let a second SIGINT end deferred cleanup; SIGTERM stays absorbed.
	if err != nil {
		return fmt.Errorf("failed to start server: %w", withPortInUseHint(err, webPortInUseHint))
	}

	return nil
}

// withPortInUseHint appends hint to err when err reports an address already
// in use, and returns other errors unchanged.
func withPortInUseHint(err error, hint string) error {
	if !netutil.IsAddrInUse(err) {
		return err
	}
	return fmt.Errorf("%w (%s)", err, hint)
}

// localCleanupWorkerID is the worker identity the local cleanup loops claim
// their jobs under.
const localCleanupWorkerID = "local"

func startLocalAgentSessionCleanup(
	ctx context.Context,
	persistence Persistence,
	namespaces *persisfile.NamespaceStoreCache,
	host *opencodehost.Host,
) (context.CancelFunc, <-chan struct{}) {
	cleanupCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	deleteSession := func(cleanupCtx context.Context, resource ir.AgentSessionResource) error {
		if resource.Provider != "opencode" {
			return fmt.Errorf("unsupported managed agent provider %q", resource.Provider)
		}
		hostConfig, err := host.Ensure()
		if err != nil {
			return err
		}
		return opencodehost.DeleteSession(cleanupCtx, hostConfig, resource.Directory, resource.SessionID)
	}
	go func() {
		defer close(done)
		runLocalAgentSessionCleanup(cleanupCtx, persistence, namespaces, deleteSession)
	}()
	return cancel, done
}

// runLocalAgentSessionCleanup deletes the managed agent sessions of removed
// runs until ctx is cancelled. With a cache, each live namespace the cache
// holds stores for gets a loop that drains the namespace's cleanup queue and
// checks runs in its own and its library's repositories. With a nil cache,
// as while namespaces are off, it drains persistence's queue against
// persistence's run repository.
func runLocalAgentSessionCleanup(
	ctx context.Context,
	persistence Persistence,
	namespaces *persisfile.NamespaceStoreCache,
	deleteSession agentsession.SessionDeleter,
) {
	if namespaces == nil {
		agentsession.RunCleanupLoop(ctx, localCleanupWorkerID, persistence.AgentSessionCleanupQueue, persistence.DAGRunRepository, deleteSession)
		return
	}
	loops := &namespaceCleanupLoops{ctx: ctx, cache: namespaces, deleteSession: deleteSession, running: map[string]localCleanupLoop{}}
	namespaces.OnChange(loops.follow)
	<-ctx.Done()
	loops.stop()
}

// localCleanupLoop is one namespace's local cleanup loop: its cancel function
// and the channel its goroutine closes when the loop returns.
type localCleanupLoop struct {
	cancel context.CancelFunc
	done   <-chan struct{}
}

// namespaceCleanupLoops holds a local cleanup loop for each live namespace
// whose stores the cache holds, keyed by namespace ID. It is the cache's
// subscriber: a namespace the registry gains gets a loop, and the loop of a
// namespace the registry drops or marks deleting stops before follow returns.
// The cache records a namespace marked deleting as released only after its
// subscribers return, so no loop uses a namespace's stores once released.
type namespaceCleanupLoops struct {
	ctx           context.Context
	cache         *persisfile.NamespaceStoreCache
	deleteSession agentsession.SessionDeleter

	mu      sync.Mutex
	running map[string]localCleanupLoop
	stopped bool
}

// follow starts a cleanup loop for each live namespace the cache holds stores
// for and stops the loops of the namespaces the cache no longer lists,
// waiting for them to return.
func (l *namespaceCleanupLoops) follow(namespaces []namespace.Namespace) {
	live := make(map[string]bool, len(namespaces))
	for _, p := range namespaces {
		if !p.Deleting {
			live[p.ID] = true
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return
	}
	for id, loop := range l.running {
		if live[id] {
			continue
		}
		loop.cancel()
		<-loop.done
		delete(l.running, id)
	}
	for _, p := range namespaces {
		if !live[p.ID] {
			continue
		}
		if _, ok := l.running[p.ID]; ok {
			continue
		}
		stores, ok := l.cache.Get(p.ID)
		if !ok {
			continue
		}
		loopCtx, cancel := context.WithCancel(l.ctx)
		done := make(chan struct{})
		l.running[p.ID] = localCleanupLoop{cancel: cancel, done: done}
		go func() {
			defer close(done)
			agentsession.RunCleanupLoop(loopCtx, localCleanupWorkerID, stores.AgentSessionCleanupQueue, namespaceRuns{stores: stores}, l.deleteSession)
		}()
	}
}

// stop stops every loop and waits for them to return.
func (l *namespaceCleanupLoops) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
	for id, loop := range l.running {
		loop.cancel()
		<-loop.done
		delete(l.running, id)
	}
}

func stopLocalAgentSessionCleanup(
	ctx context.Context,
	cancel context.CancelFunc,
	done <-chan struct{},
	host *opencodehost.Host,
) error {
	cancel()
	var cleanupErr error
	select {
	case <-done:
	case <-ctx.Done():
		cleanupErr = fmt.Errorf("wait for agent session cleanup: %w", ctx.Err())
	}
	return errors.Join(cleanupErr, host.Close(ctx))
}

func localAgentSessionShutdownContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), localAgentSessionShutdownTimeout)
}

// initTunnelService creates and returns a tunnel service based on configuration.
// Returns nil if tunneling is not enabled.
func initTunnelService(cfg *config.Config) (*tunnel.Service, error) {
	if !cfg.Tunnel.Enabled {
		return nil, nil
	}

	tc := cfg.Tunnel
	tunnelCfg := &tunnel.Config{
		Enabled: tc.Enabled,
		Tailscale: tunnel.TailscaleConfig{
			AuthKey:  tc.Tailscale.AuthKey,
			Hostname: tc.Tailscale.Hostname,
			Funnel:   tc.Tailscale.Funnel,
			HTTPS:    tc.Tailscale.HTTPS,
			StateDir: tc.Tailscale.StateDir,
		},
	}

	return tunnel.NewService(tunnelCfg, cfg.Paths.DataDir)
}

// newCloudReportMonitoring returns what the server reports to Dagu Console:
// the level cloud.report fixes, or else the level an administrator chooses.
// It returns nil when no license manager runs.
func newCloudReportMonitoring(ctx *Context) *cloudreport.Monitoring {
	if ctx.LicenseManager == nil {
		return nil
	}
	return cloudreport.NewMonitoring(ctx.Config.Cloud.Report, filemonitor.NewStateStore(cloudReportSettingsFile(ctx.Config)))
}

// cloudReportSettingsFile is where an administrator's choice of what the
// server reports to Dagu Console is kept.
func cloudReportSettingsFile(cfg *config.Config) string {
	return filepath.Join(cfg.Paths.DataDir, "cloud", "report-settings.json")
}

// startCloudReport reports to Dagu Console at the level monitoring sets while
// the server holds an online license, with how far access lets calls from
// Dagu Cloud go and how busy the machine is, as resources samples it. When
// cloud.report is off, it only tells Dagu Console that the server no longer
// reports, if it reported before. Reports carry the audit level, and what
// waits to be sent while an audit shipper runs. While namespaces are on, the
// reports cover every namespace in namespaces. It returns nil when monitoring
// is nil.
func startCloudReport(ctx *Context, monitoring *cloudreport.Monitoring, access *cloudaccess.Service, resources *resource.Service,
	audit cloudreport.Audit, namespaces *persisfile.NamespaceStoreCache) *cloudreport.Reporter {
	if monitoring == nil {
		return nil
	}
	var remote cloudreport.RemoteAccess
	if access != nil {
		remote = access
	}
	var sampled cloudreport.Resources
	if resources != nil {
		sampled = resources
	}
	scheduler := cloudreport.Scheduler{State: ctx.Persistence.SchedulerStateStore, Pause: ctx.Persistence.SchedulerPauseStore}
	return cloudreport.Start(ctx, ctx.LicenseManager.CloudCredentials, ctx.Persistence.ServiceRegistry, cloudReportEvents(ctx),
		cloudReportNamespaces(ctx, namespaces), scheduler,
		cloudReportQueues(ctx, namespaces), cloudReportWorkers(ctx), monitoring, remote, sampled, audit, ctx.LicenseManager.Refresh)
}

// cloudAuditLeaseStaleThreshold outlasts the longest pause between the audit
// shipper's lease heartbeats: a batch sent as several requests.
const cloudAuditLeaseStaleThreshold = 2 * time.Minute

// cloudAuditDrainStart is the longest the audit drain waits for the web
// server to stop before it starts.
const cloudAuditDrainStart = 10 * time.Second

// cloudAuditGapTime is the end of the audit drain kept to report the entries
// left as a stopped gap.
const cloudAuditGapTime = 3 * time.Second

// cloudAuditShipper is the audit shipper as stopping and reports see it.
type cloudAuditShipper interface {
	Drain(sendUntil, endBy time.Time)
	Stop()
	Backlog(ctx context.Context) (unsentBytes int64, oldestUnsent time.Time, ok bool)
}

// startCloudAudit sends the server's audit entries to Dagu Console at the
// level cloud.audit sets, while the server holds an online license that
// includes audit logs. It returns nil, and no audit file is read, while
// cloud.audit or local audit is off, or no license manager runs.
func startCloudAudit(ctx *Context, secrets secret.Store) cloudAuditShipper {
	cfg := ctx.Config
	if !cfg.Cloud.Audit.Sends() || !cfg.Server.Audit.Enabled || ctx.LicenseManager == nil {
		return nil
	}
	manager := ctx.LicenseManager
	stateFile := filepath.Join(cfg.Paths.DataDir, "cloud", "audit-state.json")
	return cloudreport.StartAudit(ctx, cloudreport.AuditOptions{
		Level:       cfg.Cloud.Audit,
		Feed:        fileaudit.NewFeed(fileaudit.Dir(cfg.Paths.AdminLogsDir)),
		State:       filemonitor.NewStateStore(stateFile),
		Lease:       filemonitor.NewLease(stateFile, &dirlock.LockOptions{StaleThreshold: cloudAuditLeaseStaleThreshold}),
		Credentials: manager.CloudCredentials,
		Licensed:    func() bool { return manager.Checker().IsFeatureEnabled(license.FeatureAudit) },
		Secrets:     secrets,
	})
}

// watchCloudAudit ends the audit shipper with the command. After a stop
// signal it drains for timeout: from when the web server has stopped, so the
// last entries are on disk, or once half the send time has passed, at most
// cloudAuditDrainStart; batches go until cloudAuditGapTime before the end.
// Otherwise, as after an upgrade restart or a failure to start, or with a
// zero timeout, it stops at once. The returned function waits for it.
func watchCloudAudit(signalCtx context.Context, webStopped <-chan struct{}, shipper cloudAuditShipper, timeout time.Duration) func() {
	if shipper == nil {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-signalCtx.Done()
		var sig os.Signal
		if timeout <= 0 || !errors.As(context.Cause(signalCtx), &sig) {
			shipper.Stop()
			return
		}
		signaled := time.Now()
		endBy := signaled.Add(timeout)
		sendUntil := endBy.Add(-cloudAuditGapTime)
		select {
		case <-webStopped:
		case <-time.After(min(cloudAuditDrainStart, sendUntil.Sub(signaled)/2)):
		}
		shipper.Drain(sendUntil, endBy)
	}()
	return func() { <-done }
}

// closedOnce returns a channel and a function that closes it, safe to call
// more than once.
func closedOnce() (<-chan struct{}, func()) {
	ch := make(chan struct{})
	var once sync.Once
	return ch, func() { once.Do(func() { close(ch) }) }
}

// cloudReportQueues reads the server's queues for reports: what waits and
// runs in each, on the server and on distributed workers, and how many may
// run at once. A queue store that cannot sum up its queues leaves them out.
// While namespaces are on, the store holds the queues config.yaml defines,
// and each namespace's own queues come with the namespace.
func cloudReportQueues(ctx *Context, namespaces *persisfile.NamespaceStoreCache) cloudreport.Queues {
	capacity := func(name string) int {
		// A DAG's own queue runs one at a time; a global queue as
		// configured.
		if q := ctx.Config.FindQueueConfig(name); q != nil {
			return q.MaxActiveRuns
		}
		return 1
	}
	if namespaces != nil {
		if ctx.serverStores == nil || ctx.serverStores.QueueStore == nil {
			return cloudreport.Queues{}
		}
		return cloudreport.Queues{
			Store:    ctx.serverStores.QueueStore,
			Leases:   ctx.Persistence.DAGRunLeaseStore,
			Capacity: capacity,
			Shared:   sharedQueueNames(ctx.Config),
		}
	}
	store, ok := ctx.Persistence.QueueStore.(cloudreport.QueueStore)
	if !ok {
		return cloudreport.Queues{}
	}
	return cloudreport.Queues{
		Store:    store,
		Procs:    ctx.Persistence.ProcRepository,
		Leases:   ctx.Persistence.DAGRunLeaseStore,
		Runs:     ctx.Persistence.DAGRunRepository,
		Capacity: capacity,
	}
}

// sharedQueueNames names the queues config.yaml defines, which every
// namespace shares while namespaces are on.
func sharedQueueNames(cfg *config.Config) []string {
	if !cfg.Queues.Enabled {
		return nil
	}
	names := make([]string, 0, len(cfg.Queues.Config))
	for _, q := range cfg.Queues.Config {
		names = append(names, q.Name)
	}
	return names
}

// cloudReportWorkers lists the distributed workers for reports from the
// heartbeats the coordinator keeps; nil leaves workers out.
func cloudReportWorkers(ctx *Context) cloudreport.Workers {
	if ctx.Persistence.WorkerHeartbeatStore == nil {
		return nil
	}
	return ctx.Persistence.WorkerHeartbeatStore
}

// newCloudAccess returns what takes calls from Dagu Cloud while remote access
// is on: as cloud.remote_access and cloud.remote_approvals fix it, or else as
// an administrator chooses. It returns nil when no license manager runs.
func newCloudAccess(ctx *Context) *cloudaccess.Service {
	if ctx.LicenseManager == nil {
		return nil
	}
	key, err := license.PublicKey()
	if err != nil {
		logger.Warn(ctx, "Remote access is unavailable: the license public key could not be loaded", tag.Error(err))
		return nil
	}
	name := ctx.Config.License.ServerName
	if name == "" {
		name, _ = os.Hostname()
	}
	return cloudaccess.New(cloudaccess.Config{
		Credentials: ctx.LicenseManager.CloudCredentials,
		Settings:    newCloudAccessSettings(ctx.Config),
		Key:         key,
		Hello:       cloudrelay.Hello{Name: name, Version: config.Version},
		LastCall:    filemonitor.NewStateStore(filepath.Join(ctx.Config.Paths.DataDir, "cloud", "access-last-call.json")),
	})
}

// newCloudAccessSettings returns how far calls from Dagu Cloud may go: as
// cloud.remote_access and cloud.remote_approvals fix it, or else as an
// administrator chose.
func newCloudAccessSettings(cfg *config.Config) *cloudaccess.Settings {
	settingsFile := filepath.Join(cfg.Paths.DataDir, "cloud", "access-settings.json")
	return cloudaccess.NewSettings(cfg.Cloud, filemonitor.NewStateStore(settingsFile))
}

// startCloudAccess takes calls from Dagu Cloud through server's MCP tools
// until the returned function stops it. It does nothing when access is nil.
func startCloudAccess(ctx *Context, access *cloudaccess.Service, server *frontend.Server) (stop func()) {
	if access == nil {
		return func() {}
	}
	approvals := func(ctx context.Context) bool {
		status, err := access.Status(ctx)
		return err == nil && status.Approvals
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		access.Run(runCtx, server.CloudMCPHandler(approvals))
	}()
	return func() {
		cancel()
		<-done
	}
}

// cloudReportLeaseStaleThreshold outlasts the longest pause between the
// reporter's lease heartbeats: an event check followed by a report request.
const cloudReportLeaseStaleThreshold = time.Minute

// cloudReportStateFile records where reports to Dagu Console stopped reading
// the data directory's DAG-run events.
func cloudReportStateFile(cfg *config.Config) string {
	return filepath.Join(cfg.Paths.DataDir, "cloud", "report-state.json")
}

// cloudReportLease is held while a process reports the data directory's DAG
// runs to Dagu Console.
func cloudReportLease(cfg *config.Config) *filemonitor.Lease {
	return filemonitor.NewLease(cloudReportStateFile(cfg), &dirlock.LockOptions{StaleThreshold: cloudReportLeaseStaleThreshold})
}

// cloudReportLeaseFresh is how recently the lease must have been renewed for
// a run to leave its reports to the server, which renews it about every 5
// seconds. Taking a live server for stopped only sends a report Dagu Console
// keeps once; taking a stopped one for live loses the run, so the window is
// far shorter than the lease's own.
const cloudReportLeaseFresh = 15 * time.Second

// serverReportsRuns returns whether a server reports the data directory's DAG
// runs to Dagu Console at the time it is called.
func serverReportsRuns(cfg *config.Config) func() bool {
	return filemonitor.NewLease(cloudReportStateFile(cfg), &dirlock.LockOptions{StaleThreshold: cloudReportLeaseFresh}).IsLocked
}

// cloudReportEvents configures the DAG runs that reports to Dagu Console carry
// at the runs level: finished runs from the event store, runs in progress
// followed through it, and the service DAGs, listed as services. A reporter below runs uses them only to discard where
// they stopped being reported. It configures none while the event store is
// disabled.
func cloudReportEvents(ctx *Context) cloudreport.Events {
	if ctx.event == nil {
		return cloudreport.Events{}
	}
	stateFile := cloudReportStateFile(ctx.Config)
	return cloudreport.Events{
		Reader:        ctx.event,
		RetentionDays: ctx.Config.EventStore.RetentionDays,
		State:         filemonitor.NewStateStore(stateFile),
		Stale:         filemonitor.NewStateStore(stateFile + ".stale"),
		Lease:         cloudReportLease(ctx.Config),
		Statuses:      ctx.Persistence.DAGRunRepository,
		Runs:          ctx.Persistence.DAGRunRepository,
		Services: &cloudReportServices{
			dags: ctx.Persistence.DAGRepository, runs: ctx.Persistence.DAGRunRepository, history: ctx.DAGRunMgr,
			backoff: ctx.Persistence.RestartBackoffStore, pause: ctx.Persistence.SchedulerPauseStore,
		},
		RunKeySet: ctx.Config.Cloud.RunKey != "",
	}
}

// startupBanner tells the person who started Dagu where to open it.
type startupBanner struct {
	version       string
	url           string
	dagsDir       string
	setupRequired bool
	// license is nil when no license manager runs.
	license *license.Status
}

// printStartupBanner returns a frontend.WithOnReady hook that prints the
// startup banner to stdout. When stdout is not a terminal, as in a container,
// the hook logs the free monitoring offer instead. It returns nil in quiet
// mode or when the server has no web UI.
func printStartupBanner(ctx *Context, setupRequired bool) func(url string) {
	if ctx.Quiet || ctx.Config.Server.Headless {
		return nil
	}
	if !isTerminal(os.Stdout) {
		return func(url string) {
			if ctx.LicenseManager == nil {
				return
			}
			status := ctx.LicenseManager.Status()
			if link, ok := monitoringOffer(url, &status); ok {
				logger.Info(ctx, "Free monitoring: Dagu Console emails you when a workflow fails or this server stops", tag.URL(link))
			}
		}
	}
	return func(url string) {
		banner := startupBanner{
			version:       config.Version,
			url:           url,
			dagsDir:       ctx.Config.Paths.DAGsDir,
			setupRequired: setupRequired,
		}
		if ctx.LicenseManager != nil {
			status := ctx.LicenseManager.Status()
			banner.license = &status
		}
		banner.write(os.Stdout)
	}
}

// monitoringOffer returns the page that connects the server at url to Dagu
// Console for free monitoring, and whether to offer it: only on a Community
// server whose license is not managed by the environment. A nil status
// offers nothing.
func monitoringOffer(url string, status *license.Status) (string, bool) {
	if status == nil || !status.Community || status.Source.IsEnv() {
		return "", false
	}
	return url + "/license#monitoring", true
}

// write prints the banner in plain ASCII. It offers free monitoring only on
// Community servers whose license is not managed by the environment.
func (b startupBanner) write(w io.Writer) {
	var out strings.Builder
	fmt.Fprintf(&out, "\nDagu %s is ready\n", b.version)
	fmt.Fprintf(&out, "  Web UI:  %s\n", b.url)
	if b.setupRequired {
		fmt.Fprintf(&out, "  Setup:   create the admin account at %s/setup\n", b.url)
	}
	fmt.Fprintf(&out, "  DAGs:    %s\n", b.dagsDir)
	if link, ok := monitoringOffer(b.url, b.license); ok {
		fmt.Fprintf(&out, "  Alerts:  get an email if a workflow fails or this server stops, free: %s\n", link)
	}
	out.WriteString("\n")
	_, _ = io.WriteString(w, out.String())
}

// logTunnelStatus logs the tunnel status prominently to the console.
func logTunnelStatus(ctx *Context, svc *tunnel.Service) {
	info := svc.Info()

	accessType := "Private (tailnet only)"
	if info.IsPublic {
		accessType = "Public"
	}

	var authStatus string
	switch ctx.Config.Server.Auth.Mode {
	case config.AuthModeBuiltin:
		authStatus = "Builtin (enabled)"
	case config.AuthModeBasic:
		authStatus = "Basic (enabled)"
	case config.AuthModeNone:
		authStatus = "Disabled"
	default:
		authStatus = fmt.Sprintf("Unknown (%s)", ctx.Config.Server.Auth.Mode)
	}

	// Print a prominent banner for tunnel status
	fmt.Printf("\n"+
		"━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n"+
		"  TUNNEL ACTIVE - Server is %s accessible\n"+
		"━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n"+
		"  Provider: %s (%s)\n"+
		"  URL:      %s\n"+
		"  Auth:     %s\n"+
		"  Terminal: %s\n"+
		"━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n\n",
		accessType,
		info.Provider, info.Mode,
		info.PublicURL,
		authStatus,
		tunnelTerminal(ctx.Config),
	)
}

// tunnelTerminal says which shells an admin opens in the web terminal through
// the tunnel. The terminal needs built-in authentication; a shell in a
// sandbox needs no other setting, and the shell of the host needs both
// terminal.enabled and tunnel.allow_terminal.
func tunnelTerminal(cfg *config.Config) string {
	switch {
	case cfg.Server.Auth.Mode != config.AuthModeBuiltin:
		return "Disabled"
	case cfg.Server.Terminal.Enabled && cfg.Tunnel.AllowTerminal:
		return "Host shell and sandboxes"
	default:
		return "Sandboxes only"
	}
}
