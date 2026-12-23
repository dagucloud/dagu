// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cloudreport"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	frontendfile "github.com/dagucloud/dagu/v2/internal/service/frontend/file"
	"github.com/dagucloud/dagu/v2/internal/service/resource"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/spf13/cobra"
)

// coordinatorPortInUseHint explains a coordinator listen failure caused by a
// taken port. It names the opt-out because start-all enables the coordinator
// by default.
const coordinatorPortInUseHint = "another Dagu may be running; stop it, choose a free port with --coordinator.port or DAGU_COORDINATOR_PORT, or set DAGU_COORDINATOR_ENABLED=false"

func StartAll() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "start-all [flags]",
			Short: "Launch web UI server, scheduler, and optionally coordinator in a single process",
			Long: `Simultaneously start the web UI server, scheduler, and optionally coordinator in a single command.

This convenience command combines the functionality of 'dagu server', 'dagu scheduler',
and optionally 'dagu coordinator' into a single process. The web UI provides the management
interface, the scheduler handles automated DAG-run execution based on defined schedules,
and the coordinator (when enabled) manages distributed task execution across workers.

The coordinator is enabled by default and can be disabled by setting coordinator.enabled=false
in the config file or DAGU_COORDINATOR_ENABLED=false as an environment variable.

Flags:
  --host string                     Host address to bind the web server to (default: 127.0.0.1)
  --port int                        Port number for the web server to listen on (default: 8080)
  --dags string                     Path to the directory containing DAG definition files
  --coordinator.host string         Host address to bind the coordinator gRPC server to (default: 127.0.0.1)
  --coordinator.advertise string    Address to advertise in service registry (default: auto-detected hostname)
  --coordinator.port int            Port number for the coordinator gRPC server (default: 50055)
  --peer.cert-file string           Path to TLS certificate file for peer connections
  --peer.key-file string            Path to TLS key file for peer connections
  --peer.client-ca-file string      Path to CA certificate file for client verification (mTLS)
  --peer.insecure                   Calls to a coordinator: true h2c; false TLS only; unset built-in TLS when its CA is known, else h2c
  --peer.skip-tls-verify            Skip TLS certificate verification (insecure)
  --peer.ca-cert-file string        Path to the peer CA certificate
  --peer.ca-key-file string         Path to the private key of --peer.ca-cert-file

Example:
  # Default mode (coordinator enabled)
  dagu start-all

  # Disable coordinator
  DAGU_COORDINATOR_ENABLED=false dagu start-all

  # Distributed mode with coordinator on all interfaces
  dagu start-all --coordinator.host=0.0.0.0 --coordinator.port=50055

  # Production with both web and coordinator on all interfaces
  dagu start-all --host=0.0.0.0 --port=8080 --coordinator.host=0.0.0.0

This process runs continuously in the foreground until terminated.
`,
		}, startAllFlags, runStartAll,
	)
}

var startAllFlags = []commandLineFlag{
	dagsFlag,
	namespacesDirFlag,
	legacyNamespacesDirFlag,
	hostFlag,
	portFlag,
	coordinatorHostFlag,
	coordinatorPortFlag,
	coordinatorAdvertiseFlag,
	// Peer configuration flags for TLS
	peerInsecureFlag,
	peerCertFileFlag,
	peerKeyFileFlag,
	peerClientCAFileFlag,
	peerSkipTLSVerifyFlag,
	peerCACertFileFlag,
	peerCAKeyFileFlag,
	lifelineFlag,
	launchIDFlag,
	reportPipeFlag,
}

// runStartAll starts the scheduler, web server, resource monitoring service, and optionally
// the coordinator in-process, then manages their lifecycles and graceful shutdown.
// It creates a signal-aware context, decides whether to enable the coordinator based on
// coordinator host binding, waits for an error or termination signal, shuts down services
// in order, and returns the first service error encountered (if any).
func runStartAll(ctx *Context, _ []string) (err error) {
	if dagsDir, _ := ctx.Command.Flags().GetString("dags"); dagsDir != "" {
		ctx.Config.Paths.DAGsDir = dagsDir
	}

	// Stop license manager on shutdown
	if ctx.LicenseManager != nil {
		defer ctx.LicenseManager.Stop()
	}

	// NewContext took the start lock, and the profile lock in desktop mode
	// or of a socket server. Releasing the hold also removes the launch
	// record, so it comes before anything that can fail.
	profile, records := ctx.profile, ctx.records
	defer profile.release()

	// The desktop service closes admission before it stops, and leaves runs
	// running, whatever signal_handling says (Spec 110).
	desktopService := isDesktopService(ctx.Config)
	// A service that stops before it reports leaves its report pipe empty.
	defer ctx.report.close()
	var admission *intake.Gate
	if desktopService {
		admission = new(intake.Gate)
		if handling := ctx.Config.SignalHandling; handling.EnablePropagation || handling.DrainTimeout > 0 {
			logger.Info(ctx, "signal_handling is ignored: the Dagu Desktop service leaves runs running when it stops")
		}
		ctx.Config.SignalHandling = config.SignalHandlingConfig{}
		isolateRuns(ctx, admission)
	}

	// The services read the executable they launch runs with when they are
	// built, so this comes first.
	desktopMode, err := launchRunsInDesktopMode(ctx)
	if err != nil {
		return err
	}
	if !desktopMode {
		if err := launchRunsOutsideService(ctx); err != nil {
			logger.Warn(ctx, "Runs will stop with the Windows service", tag.Error(err))
		}
	}

	// Create a context that will be cancelled on interrupt signal.
	// This must be created BEFORE server initialization so auth provider init can be cancelled.
	// SIGHUP and SIGQUIT end start-all as they end a standalone scheduler, so
	// a closed terminal never leaves the server running without its scheduler.
	var (
		signalCtx context.Context
		stop      context.CancelFunc
	)
	if desktopService {
		// The desktop service has watched for its lifeline and the signals
		// since it started; either stops it.
		signalCtx, stop = closeAdmissionFirst(ctx.Context, ctx.stopping, admission), ctx.unwatchStop
		// It stops cleanly also while its services start, whatever error
		// the end of their context makes them return.
		defer func() {
			if stopRequested(signalCtx) {
				err = nil
			}
		}()
	} else {
		signalCtx, stop = notifyShutdownContext(ctx.Context, shutdownSignals...)
	}
	defer stop()

	// Create a signal-aware context for services (used for auth init and all service operations)
	serviceCtx := ctx.WithContext(ctx.withRunRegistry(signalCtx))
	if _, err := serviceCtx.settings.DAGSettingsStore(); err != nil {
		return fmt.Errorf("failed to initialize DAG settings store: %w", err)
	}
	stores, err := frontendfile.NewStores(serviceCtx, serviceCtx.Config, serviceCtx.serverStores, serviceCtx.settings)
	if err != nil {
		return err
	}
	serviceCtx = serviceCtx.withEvent(stores.Event)

	var collector func(context.Context)
	if stores.Event != nil {
		eventCollector, err := fileeventstore.NewCollector(
			serviceCtx.settings.Paths.EventStoreDir,
			serviceCtx.Config.EventStore.RetentionDays,
			fileeventstore.WithDedupeCacheBytes(serviceCtx.Config.Cache.Limits().EventStoreBytes),
		)
		if err != nil {
			logger.Warn(serviceCtx, "Failed to initialize event collector; continuing without collection", tag.Error(err))
		} else {
			collector = eventCollector.Start
		}
	}
	schedulerDeps := scheduler.Dependencies{
		DAGSettingsStore:  stores.DAGSettings,
		ProfileStore:      stores.Profile,
		EventService:      stores.Event,
		EventCollector:    collector,
		NotificationStore: stores.Notification,
		NotificationState: stores.NotificationState,
		// The scheduler shares the server's notification broker, so the
		// process keeps one cache of the notification connection's tokens.
		NotificationConnections: stores.NotificationConnections,
		NewNotificationLease:    stores.NewNotificationLease,
		IncidentStore:           stores.Incident,
		IncidentState:           stores.IncidentState,
		NewIncidentLease:        stores.NewIncidentLease,
	}

	// The namespace cache is created before the local cleanup loop, which
	// follows it; it opens no store until it runs below, after the server is
	// listed.
	namespaces := serviceCtx.newNamespaceStoreCache()
	if namespaces != nil {
		serviceCtx.Persistence.ServiceRegistry = sharedRegistration{serviceCtx.Persistence.ServiceRegistry}
	}
	openCodeHost := opencodehost.New(signalCtx, ctx.Config.OpenCode)
	cleanupCancel, cleanupDone := startLocalAgentSessionCleanup(signalCtx, ctx.Persistence, namespaces, openCodeHost)
	defer func() {
		stop()
		shutdownCtx, shutdownCancel := localAgentSessionShutdownContext(ctx)
		defer shutdownCancel()
		if err := stopLocalAgentSessionCleanup(shutdownCtx, cleanupCancel, cleanupDone, openCodeHost); err != nil {
			logger.Error(ctx, "Failed to stop local agent session services", tag.Error(err))
		}
	}()

	warnTestNamedDAGs(serviceCtx)

	// The coordinator publishes its CA certificate before the scheduler and
	// the server build their clients, so their start transport is built-in
	// TLS. They dial it only once it registers, which it does with built-in
	// TLS.
	var peerCA preparedPeerCA
	if ctx.Config.Coordinator.Enabled {
		if peerCA, err = prepareCoordinatorPeerCA(serviceCtx, ctx.Config); err != nil {
			return fmt.Errorf("failed to initialize coordinator: %w", err)
		}
		// The clients of the desktop coordinator verify it against the
		// published certificate alone.
		if ctx.desktopCoordinator != nil && peerCA.failed != nil {
			return fmt.Errorf("failed to initialize coordinator: cannot publish the peer CA certificate to %s", ctx.Config.Core.Peer.PublishedCAFile)
		}
	}
	servicesStarting := false
	defer func() {
		if !servicesStarting {
			peerCA.unpublish()
		}
	}()

	// Initialize all services using the signal-aware context
	startBrowserReaper(signalCtx, ctx.Config.Paths.DataDir, runRepositoryOf(ctx.Persistence.DAGRunRepository, namespaces))
	sweepAgentTurns(ctx, agentTurnsWait)
	scheduler, err := newScheduler(serviceCtx, schedulerDeps, namespaces)
	if err != nil {
		return fmt.Errorf("failed to initialize scheduler: %w", err)
	}
	// Disable health server when running from start-all
	scheduler.DisableHealthServer()
	scheduler.DisableSignalHandling()
	scheduler.SetOpenCodeHost(openCodeHost)
	scheduler.SetAdmission(admission)

	// Initialize resource monitoring service
	resourceService := resource.NewService(ctx.Config)

	serverOpts := []frontend.ServerOption{
		frontend.WithAPIOption(apiv1.WithOpenCodeHost(openCodeHost)),
		frontend.WithAPIOption(apiv1.WithAdmission(admission)),
		// The scheduler delivers DAG-run notifications and incidents.
		frontend.WithoutNotificationMonitors(),
		ctx.instance.apiOption(),
		frontend.WithAPIOption(apiv1.WithSchedulerState(scheduler.State)),
	}
	cloudMonitoring := newCloudReportMonitoring(serviceCtx)
	if cloudMonitoring != nil {
		serverOpts = append(serverOpts, frontend.WithAPIOption(apiv1.WithCloudReport(cloudMonitoring)))
	}
	cloudAccess := newCloudAccess(serviceCtx)
	if cloudAccess != nil {
		serverOpts = append(serverOpts, frontend.WithAPIOption(apiv1.WithCloudAccess(cloudAccess)))
	}
	printBanner := printStartupBanner(serviceCtx, stores.AuthSetupRequired)
	// server and coordinatorAddr are set before the web server starts, once
	// the coordinator listens.
	var (
		server          *frontend.Server
		coordinatorAddr string
	)
	serverOpts = append(serverOpts, frontend.WithOnReady(func(url string) {
		records.publish(serviceCtx, url, server.ServesLocalSocket(), coordinatorAddr)
		profile.started()
		tcpErr, socketErr := server.ListenErrors()
		ctx.report.send(serviceCtx, newLaunchReport(serviceCtx, ctx.instance.id, url, tcpErr, socketErr, ctx.Config.Paths.DataDir))
		// Quiet and headless servers print no banner, nor one that does not
		// listen on TCP.
		if printBanner != nil && url != "" {
			printBanner(url)
		}
	}))
	if desktopService {
		// The desktop service runs on when TCP does not listen.
		serverOpts = append(serverOpts, frontend.WithTCPOptional())
	}
	webStopped, onWebStopped := closedOnce()
	serverOpts = append(serverOpts, frontend.WithOnStopped(onWebStopped))
	serverOpts = append(serverOpts, profile.serverOptions()...)
	serverOpts = append(serverOpts, serviceCtx.servedNamespaces(namespaces)...)
	// The server is listed before its cache opens any store, so a delete
	// never misses it.
	unregister, err := serviceCtx.registerServer(serviceCtx, namespaces)
	if err != nil {
		return err
	}
	// A server still serving when start-all gives up waiting may still be
	// draining namespace git pulls, so it stays listed; its entry goes stale
	// once the process ends, and no delete overlaps the pulls.
	var serving atomic.Bool
	defer func() {
		if !serving.Load() {
			unregister()
		}
	}()
	runNamespaceStores(serviceCtx, namespaces)

	// Use serviceCtx so auth initialization can respond to termination signals
	server, stopUpload, err := newServer(serviceCtx, resourceService, stores, namespaces, serverOpts...)
	if err != nil {
		return fmt.Errorf("failed to initialize server: %w", err)
	}
	defer stopUpload()

	// Initialize coordinator if enabled
	var coord *coordinator.Service
	if ctx.Config.Coordinator.Enabled {
		var err error
		// The coordinator shares the server's inventory, so a change through
		// the server reaches it at once.
		var handler *coordinator.Handler
		coord, handler, err = newCoordinator(serviceCtx, peerCA, stores.Secret, stores.Profile, stores.Inventory, stores.HostKeys, namespaces)
		if err != nil {
			return fmt.Errorf("failed to initialize coordinator: %w", withPortInUseHint(err, coordinatorPortInUseHint))
		}
		handler.SetAdmission(admission)
		coord.DisableHealthServer()
		coordinatorAddr = coord.Addr()
		// The coordinator of the desktop service has its own path to clients.
		if ctx.desktopCoordinator == nil {
			launcher.PassLocalCoordinator(coord.AdvertisedAddr(), coordinatorAddr)
		}
		// The server and the scheduler dial this coordinator with the same
		// peer settings.
		warnPeerClientAuth(serviceCtx, ctx.Config.Core.Peer)
	} else {
		logger.Info(serviceCtx, "Coordinator disabled via configuration")
	}
	logPeerTransport(serviceCtx, "start-all", ctx.desktopCoordinator.clientConfig(ctx.Config))

	// Persist monitor boundaries before any bundled service can emit DAG-run events.
	if err := scheduler.BootstrapMonitors(serviceCtx); err != nil {
		return fmt.Errorf("failed to bootstrap monitors: %w", err)
	}

	// Start resource monitoring service (starts its own goroutine internally)
	if err := resourceService.Start(serviceCtx); err != nil {
		return fmt.Errorf("failed to start resource service: %w", err)
	}
	servicesStarting = true

	auditShipper := startCloudAudit(serviceCtx, stores.Secret)
	if cloudReporter := startCloudReport(serviceCtx, cloudMonitoring, cloudAccess, resourceService,
		cloudreport.Audit{Level: ctx.Config.Cloud.Audit, Backlog: auditShipper}, namespaces); cloudReporter != nil {
		defer cloudReporter.Stop()
	}
	// The drain runs alongside the scheduler's and coordinator's shutdown.
	defer watchCloudAudit(signalCtx, webStopped, auditShipper, ctx.Config.Cloud.AuditDrainTimeout)()
	defer startCloudAccess(serviceCtx, cloudAccess, server)()

	// WaitGroup to track all services
	var wg sync.WaitGroup
	serviceCount := 2 // scheduler + server
	if coord != nil {
		serviceCount++
	}
	errCh := make(chan error, serviceCount)

	// Start scheduler
	wg.Go(func() {
		logger.Info(serviceCtx, "Scheduler initialization",
			tag.Dir(serviceCtx.Config.Paths.DAGsDir),
		)
		if err := scheduler.Start(serviceCtx.WithEventSource(eventstore.SourceServiceScheduler)); err != nil {
			select {
			case errCh <- fmt.Errorf("scheduler failed: %w", err):
			default:
			}
		}
	})

	if coord != nil {
		wg.Go(func() {
			if err := coord.Start(serviceCtx.WithEventSource(eventstore.SourceServiceCoordinator)); err != nil {
				peerCA.unpublish()
				select {
				case errCh <- fmt.Errorf("coordinator failed: %w", err):
				default:
				}
			}
		})
	}

	// Start server
	webCtx := profile.webContext(serviceCtx, serviceStopTimeout)
	webReturned := make(chan struct{})
	wg.Go(func() {
		defer close(webReturned)
		// Give scheduler and coordinator a moment to start
		time.Sleep(100 * time.Millisecond)
		logger.Info(serviceCtx, "Server initialization",
			tag.Host(serviceCtx.Config.Server.Host),
			tag.Port(serviceCtx.Config.Server.Port),
		)
		serving.Store(true)
		err := server.Serve(webCtx)
		serving.Store(false)
		if err != nil {
			select {
			case errCh <- fmt.Errorf("server failed: %w", withPortInUseHint(err, webPortInUseHint)):
			default:
			}
		}
	})

	// Wait for signal or error
	var firstErr error
	select {
	case <-signalCtx.Done():
		if errors.Is(context.Cause(signalCtx), errLifelineClosed) {
			logger.Info(ctx, "Standard input closed; stopping and admitting no new runs")
		} else {
			logger.Info(ctx, "Received shutdown signal", slog.Any("signal", signalCtx.Err()))
		}
	case err := <-errCh:
		// If the context was already canceled (e.g. by a signal), services returning
		// context.Canceled is expected shutdown behavior, not a failure.
		if signalCtx.Err() != nil && errors.Is(err, context.Canceled) {
			logger.Info(ctx, "Received shutdown signal", slog.Any("signal", signalCtx.Err()))
		} else {
			firstErr = err
			logger.Error(ctx, "Service failed, shutting down", tag.Error(err))
		}
	}
	// The listeners close under the start lock, which lasts until closed.
	lockCtx, cancelLock := context.WithTimeout(ctx, serviceStopTimeout)
	profile.stop(lockCtx)
	cancelLock()
	var received os.Signal
	_ = errors.As(context.Cause(signalCtx), &received)
	// Capture the signal before scheduler.Stop cancels its service context.
	runsDone := launcher.StopRuns(serviceCtx, received, serviceCtx.Config.SignalHandling.DrainTimeout)
	stop() // Let a second SIGINT end graceful shutdown; SIGTERM stays absorbed.

	// Stop all services gracefully
	logger.Info(ctx, "Stopping all services")

	// Stop coordinator first to unregister from service registry, which,
	// while namespaces are on, the process leaves with the server instead
	if coord != nil {
		if err := coord.Stop(ctx); err != nil {
			logger.Error(ctx, "Failed to stop coordinator",
				tag.Error(err),
			)
		}
	}

	// Stop scheduler to release lock, flush planner, clean up
	scheduler.Stop(ctx)

	// Stop resource service
	if err := resourceService.Stop(ctx); err != nil {
		logger.Error(ctx, "Failed to stop resource service", tag.Error(err))
	}
	records.withdraw(ctx)
	profile.closed(webStopped, webReturned, serviceStopTimeout)

	if awaitStop(runsDone, &wg, serviceStopTimeout) {
		logger.Info(ctx, "All services stopped gracefully")
	} else {
		logger.Error(ctx, "Timeout waiting for services to stop")
	}

	return restartExit(firstErr)
}

// serviceStopTimeout bounds how long start-all waits for its services to
// stop once the runs it stopped have ended.
const serviceStopTimeout = 30 * time.Second

// awaitStop waits for runsDone, however long the runs' cleanup takes, as it
// follows each DAG's timeout, and then up to timeout for services to stop.
// It reports whether they stopped in time.
func awaitStop(runsDone <-chan struct{}, services *sync.WaitGroup, timeout time.Duration) bool {
	<-runsDone
	done := make(chan struct{})
	go func() {
		services.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// sharedRegistration is the service registry of the services that run with
// the server in one process. Their Unregister does nothing: the process
// leaves the registry once the server stops, so a namespace delete waits for
// a process whose server still serves, as when another service failed.
type sharedRegistration struct {
	serviceregistry.ServiceRegistry
}

func (sharedRegistration) Unregister(context.Context) {}

// OnRefresh passes fn on when the registry runs hooks after a heartbeat.
func (r sharedRegistration) OnRefresh(name serviceregistry.ServiceName, fn func(context.Context)) {
	if observer, ok := r.ServiceRegistry.(serviceregistry.RefreshObserver); ok {
		observer.OnRefresh(name, fn)
	}
}
