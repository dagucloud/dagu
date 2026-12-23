// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/filenotify"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	schedulerfile "github.com/dagucloud/dagu/v2/internal/service/scheduler/file"
	"github.com/spf13/cobra"
)

func Scheduler() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "scheduler [flags]",
			Short: "Start the scheduler for automated DAG-run execution",
			Long: `Launch the scheduler process that monitors DAG definitions and automatically triggers DAG based on their defined schedules.

The scheduler continuously monitors the specified directory for DAG definitions,
evaluates their schedule expressions (cron format), and initiates DAG-run executions
when their scheduled time arrives. It also consumes DAG-runs from the queue and executes them.

Flags:
  --dags string   Path to the directory containing DAG definition files

Example:
  dagu scheduler --dags=/path/to/dags

This process runs continuously in the foreground until terminated.
`,
		}, schedulerFlags, runScheduler,
	)
}

var schedulerFlags = []commandLineFlag{dagsFlag, namespacesDirFlag, legacyNamespacesDirFlag}

// newScheduler builds the scheduler of every namespace: the default one from
// the command's stores and deps, and, while namespaces are on, each other
// namespace that namespaces holds from its own stores.
func newScheduler(ctx *Context, deps scheduler.Dependencies, namespaces *persisfile.NamespaceStoreCache) (*scheduler.Scheduler, error) {
	if deps.DAGSettingsStore == nil {
		return nil, errors.New("DAG settings store is not configured")
	}
	if deps.NotificationConnections == nil {
		deps.NotificationConnections = ctx.notificationConnections()
	}
	coordinatorClient, err := ctx.NewCoordinatorClient()
	if err != nil {
		return nil, err
	}
	deps.DAGRunManager = runtime.NewManager(
		ctx.Persistence.DAGRunRepository,
		ctx.Persistence.ProcRepository,
		ctx.Config,
		runtime.WithLatestStatusAllHistory(),
	)
	// While namespaces are on, the entry readers of every namespace share one
	// file watcher, so the number of namespaces does not count against the
	// host's limit on inotify instances.
	var watchers *filenotify.Shared
	if namespaces != nil {
		watchers = filenotify.NewShared(newFileWatcher)
	}
	if deps.EntryReader == nil {
		deps.EntryReader = newEntryReader(ctx, ctx.Config.Paths.DAGsDir, ctx.Persistence.DAGRepository,
			ctx.Config.Paths.BaseConfig, ctx.Config.WorkspaceBaseConfigDir(),
			ctx.settings.DAGChangeMarkerPath(), watchers)
	}
	deps.DAGRepository = ctx.Persistence.DAGRepository
	deps.DAGRunRepository = ctx.Persistence.DAGRunRepository
	deps.QueueStore = ctx.Persistence.QueueStore
	deps.ProcRepository = ctx.Persistence.ProcRepository
	deps.ServiceRegistry = ctx.Persistence.ServiceRegistry
	deps.CoordinatorClient = coordinatorClient
	deps.SchedulerStateStore = ctx.Persistence.SchedulerStateStore
	deps.SchedulerPauseStore = ctx.Persistence.SchedulerPauseStore
	deps.RestartBackoffStore = ctx.Persistence.RestartBackoffStore
	deps.PeriodStore = ctx.Persistence.PeriodStore
	deps.BackfillStore = ctx.Persistence.BackfillStore
	deps.WatchStore = ctx.Persistence.WatchStateStore
	deps.DAGRunLeaseStore = ownLeases(ctx.Persistence.DAGRunLeaseStore, dispatch.NamespaceScope{})
	deps.LeaseReleases = ctx.Persistence.LeaseReleases
	deps.DispatchTaskStore = ctx.Persistence.DispatchTaskStore
	deps.WorkerHeartbeatStore = ctx.Persistence.WorkerHeartbeatStore
	deps.WorkerCertificates = ctx.workerCertificateStore()
	deps.LicenseManager = ctx.LicenseManager
	deps.LibraryDAGRunRepository, deps.LibraryProcRepository = ctx.namespaceStores.LibraryRuns()
	if namespaces != nil {
		deps.LibraryDAG = libraryDAG(ctx)
	}
	if inventories := ctx.serviceInventoryStore(); inventories != nil {
		deps.Nodes = inventory.NewNamespaceNodes(inventories, ctx.runtimeWorkerNodeStore())
	}
	addPublicWebhooks(ctx, &deps)
	if namespaces != nil {
		deps.Namespaces = namespaces
		deps.ServerQueues = ctx.serverStores.QueueStore
		// Every unit shares the process's notification broker, so the
		// process keeps one cache of the notification connection's tokens.
		notificationConnections := deps.NotificationConnections
		deps.OpenNamespace = func(c context.Context, p namespace.Namespace, stores *persisfile.NamespaceStores) (scheduler.Dependencies, error) {
			unit, err := unitDependencies(ctx.WithContext(c), p, stores, watchers)
			unit.NotificationConnections = notificationConnections
			return unit, err
		}
		deps.InPlace = namespaceregistry.New(ctx.Config.Paths.DataDir).InPlace(ctx.Config.Paths.NamespacesDir)
	}
	return scheduler.New(ctx.Config, deps)
}

// unitDependencies returns the dependencies of the scheduler unit of
// namespace p, from its stores and the stores every namespace shares. The
// unit's webhooks go into the relay the scheduler holds. Its runs on
// workers go to the coordinator as p's, and it sees the leases of p's runs
// alone.
func unitDependencies(ctx *Context, p namespace.Namespace, stores *persisfile.NamespaceStores, watchers *filenotify.Shared) (scheduler.Dependencies, error) {
	deps, err := schedulerfile.NewDependencies(ctx, ctx.Config, ctx.serverStores, stores.NamespaceSettings,
		unitEventDedupeBytes(ctx))
	if err != nil {
		return scheduler.Dependencies{}, err
	}
	// Each unit cleans up its own coordinator client when it stops.
	coordinatorClient, err := ctx.NewCoordinatorClient()
	if err != nil {
		return scheduler.Dependencies{}, err
	}
	baseConfig, workspaceDir := stores.BaseConfig()
	server := ctx.serverStores
	readerOpts := []filedag.EntryReaderOption{filedag.CheckBaseConfigFallback(stores.BaseConfigFallback()...)}
	// Only migration records files that run in place.
	if p.MigratedFrom != "" {
		readerOpts = append(readerOpts, filedag.IncludeFilesInPlace())
	}
	deps.EntryReader = newEntryReader(ctx, stores.Paths.DAGsDir, stores.DAGRepository,
		baseConfig, workspaceDir, stores.DAGChangeMarkerPath(), watchers, readerOpts...)
	managerOpts, err := namespaceManagerOptions(ctx.Config, p)
	if err != nil {
		return scheduler.Dependencies{}, err
	}
	deps.DAGRunManager = runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, ctx.Config,
		append(managerOpts, runtime.WithLatestStatusAllHistory())...)
	deps.DAGRepository = stores.DAGRepository
	deps.DAGRunRepository = stores.DAGRunRepository
	deps.QueueStore = stores.QueueStore
	deps.ProcRepository = stores.ProcRepository
	scope := dispatch.NamespaceScope{ID: p.ID}
	deps.CoordinatorClient = coordinator.InNamespace(coordinatorClient, scope)
	deps.SchedulerStateStore = stores.SchedulerStateStore
	deps.SchedulerPauseStore = server.SchedulerPauseStore
	deps.RestartBackoffStore = server.RestartBackoffStore.ForNamespace(p.ID)
	deps.PeriodStore = stores.PeriodStore
	deps.BackfillStore = stores.BackfillStore
	deps.WatchStore = stores.WatchStateStore
	deps.LicenseManager = ctx.LicenseManager
	deps.LibraryDAGRunRepository, deps.LibraryProcRepository = stores.LibraryRuns()
	deps.LibraryDAG = libraryDAG(ctx)
	deps.DAGRunLeaseStore = ownLeases(server.DAGRunLeaseStore, scope)
	deps.DispatchTaskStore = server.DispatchTaskStore
	deps.WorkerHeartbeatStore = server.WorkerHeartbeatStore
	deps.WorkerCertificates = ctx.workerCertificateStore()
	// A queued run bound to a worker node is checked against the namespace's
	// nodes when it is dispatched (Spec 089).
	if inventories, err := stores.CachedInventoryStore(); err != nil {
		logger.Warn(ctx, "Node inventory is unavailable", tag.Error(err))
	} else {
		deps.Nodes = inventory.NewNamespaceNodes(inventories, ctx.runtimeWorkerNodeStore())
	}
	if ctx.Config.Server.Auth.Mode == config.AuthModeBuiltin {
		deps.Webhooks = &openingWebhooks{open: func() (publicwebhook.Webhooks, error) {
			webhooks, _, err := schedulerfile.NewPublicWebhookStores(server, stores.NamespaceSettings)
			return webhooks, err
		}}
	}
	return deps, nil
}

// libraryDAG reports whether a DAG file is a library DAG, by the owner
// the server records for it.
func libraryDAG(ctx *Context) func(context.Context, string) (bool, error) {
	owners := ctx.serverStores.DAGOwners()
	return func(c context.Context, path string) (bool, error) {
		owner, err := owners.Of(c, path)
		return owner.Library, err
	}
}

// openingWebhooks opens a namespace's webhook store when first read, and
// again at each read until it opens, so a store that fails to open for a
// while reads as unreadable rather than as a namespace with no webhooks.
type openingWebhooks struct {
	open func() (publicwebhook.Webhooks, error)

	mu     sync.Mutex
	opened publicwebhook.Webhooks
}

func (w *openingWebhooks) store() (publicwebhook.Webhooks, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.opened == nil {
		opened, err := w.open()
		if err != nil {
			return nil, fmt.Errorf("open the webhook store: %w", err)
		}
		w.opened = opened
	}
	return w.opened, nil
}

func (w *openingWebhooks) ListComplete(ctx context.Context) ([]*auth.Webhook, error) {
	store, err := w.store()
	if err != nil {
		return nil, err
	}
	return store.ListComplete(ctx)
}

func (w *openingWebhooks) GetByID(ctx context.Context, id string) (*auth.Webhook, error) {
	store, err := w.store()
	if err != nil {
		return nil, err
	}
	return store.GetByID(ctx, id)
}

// namespaceLeases shows a scheduler the leases of its own namespace's runs
// alone. Every namespace's runs on workers share the lease store, and a DAG
// of one namespace may share its name and queue with another namespace's, so a
// live run of another namespace must not hold back a restart or fill a queue.
type namespaceLeases struct {
	dispatch.DAGRunLeaseStore
	scope dispatch.NamespaceScope
}

// ownLeases returns leases showing only the leases of scope's runs, or nil
// when there is no lease store.
func ownLeases(leases dispatch.DAGRunLeaseStore, scope dispatch.NamespaceScope) dispatch.DAGRunLeaseStore {
	if leases == nil {
		return nil
	}
	return namespaceLeases{DAGRunLeaseStore: leases, scope: scope}
}

func (l namespaceLeases) ListAll(ctx context.Context) ([]dispatch.DAGRunLease, error) {
	return l.own(l.DAGRunLeaseStore.ListAll(ctx))
}

func (l namespaceLeases) ListByQueue(ctx context.Context, queueName string) ([]dispatch.DAGRunLease, error) {
	return l.own(l.DAGRunLeaseStore.ListByQueue(ctx, queueName))
}

func (l namespaceLeases) own(leases []dispatch.DAGRunLease, err error) ([]dispatch.DAGRunLease, error) {
	if err != nil {
		return nil, err
	}
	own := make([]dispatch.DAGRunLease, 0, len(leases))
	for _, lease := range leases {
		if lease.Namespace == l.scope {
			own = append(own, lease)
		}
	}
	return own, nil
}

// unitEventDedupeShare is the part of a namespace's event dedupe budget that
// the event collector of each unit keeps: a unit's namespace holds a share of
// the server's events, and the size does not depend on how many namespaces
// there are or the order they arrive in.
const unitEventDedupeShare = 64

// unitEventDedupeBytes returns what a unit's event collector keeps for the
// IDs of the events it stored.
func unitEventDedupeBytes(ctx *Context) int {
	return ctx.Config.Cache.Limits().EventStoreBytes / unitEventDedupeShare
}

// newEntryReader returns the reader of the DAG files in dagsDir that the
// scheduler schedules. A non-nil watchers gives it a share of that file
// watcher rather than one of its own.
func newEntryReader(ctx *Context, dagsDir string, dags *persis.DAGRepository, baseConfig, workspaceDir, changeMarker string, watchers *filenotify.Shared, extra ...filedag.EntryReaderOption) scheduler.EntryReader {
	opts := append([]filedag.EntryReaderOption{
		filedag.WithChangeMarker(changeMarker, 0),
		filedag.WatchCalendars(ctx.Config.Paths.CalendarsDir),
		filedag.SkipDirectories(ctx.Config.DAGDiscovery.SkipDirs),
		filedag.SkipRoots(ctx.Config.DiscoverySkipRootsFor(dagsDir)),
	}, extra...)
	if watchers != nil {
		opts = append(opts, filedag.WithWatcher(watchers.Watcher))
	}
	return filedag.NewFileEntryReader(dagsDir, dags, ctx.Config.DAGDiscovery.Recursive, baseConfig, workspaceDir, opts...)
}

// newFileWatcher opens a file watcher, polling every minute where the
// system offers no file events.
func newFileWatcher() filenotify.FileWatcher {
	return filenotify.New(time.Minute)
}

// addPublicWebhooks gives the scheduler what holding public webhook URLs
// needs. Webhooks exist only under builtin auth.
func addPublicWebhooks(ctx *Context, deps *scheduler.Dependencies) {
	if ctx.Config.Server.Auth.Mode != config.AuthModeBuiltin {
		return
	}
	webhooks, status, err := schedulerfile.NewPublicWebhookStores(ctx.serverStores, ctx.settings)
	if err != nil {
		logger.Warn(ctx, "Public webhook URLs are disabled because the webhook store is unavailable", tag.Error(err))
		return
	}
	credentials := cloudCredentials(ctx)
	if credentials == nil {
		return
	}
	deps.Webhooks = webhooks
	deps.PublicWebhookStore = status
	deps.CloudCredentials = credentials
}

// cloudCredentials returns the server's Dagu Cloud credentials from the
// license manager, or from the stored license in a scheduler started on its
// own, which runs no license manager.
func cloudCredentials(ctx *Context) func() (license.CloudCredentials, bool) {
	if ctx.LicenseManager != nil {
		return ctx.LicenseManager.CloudCredentials
	}
	pubKey, err := license.PublicKey()
	if err != nil {
		logger.Warn(ctx, "Public webhook URLs are disabled because the license public key is unavailable", tag.Error(err))
		return nil
	}
	activations := ctx.serverStores.LicenseStore(ctx)
	return license.StoredCloudCredentials(activations, pubKey, ctx.Config.License.CloudURL)
}

// runScheduler reads the "dags" flag (if present) to override the configured DAGs directory, initializes a scheduler, and starts it in the foreground.
//
// The context `ctx` supplies command flags, configuration, and creation of the scheduler. If scheduler initialization or startup fails, an error wrapping the underlying cause is returned.
func runScheduler(ctx *Context, _ []string) error {
	if dagsDir, _ := ctx.Command.Flags().GetString("dags"); dagsDir != "" {
		ctx.Config.Paths.DAGsDir = dagsDir
	}
	if _, err := launchRunsInDesktopMode(ctx); err != nil {
		return err
	}
	deps, err := schedulerfile.NewDependencies(ctx, ctx.Config, ctx.serverStores, ctx.settings, 0)
	if err != nil {
		return err
	}
	ctx = ctx.withEvent(deps.EventService)

	logger.Info(ctx, "Scheduler initialization",
		tag.Dir(ctx.Config.Paths.DAGsDir),
		slog.String("log-format", ctx.Config.Core.LogFormat),
	)
	warnTestNamedDAGs(ctx)

	ctx.Context = ctx.withRunRegistry(ctx.Context)
	schedulerCtx := ctx.WithEventSource(eventstore.SourceServiceScheduler)
	namespaces := ctx.newNamespaceStoreCache()
	startBrowserReaper(schedulerCtx, ctx.Config.Paths.DataDir, runRepositoryOf(ctx.Persistence.DAGRunRepository, namespaces))
	sweepAgentTurns(ctx, agentTurnsWait)
	scheduler, err := newScheduler(schedulerCtx, deps, namespaces)
	if err != nil {
		return fmt.Errorf("failed to initialize scheduler: %w", err)
	}

	defer scheduler.Stop(schedulerCtx)

	followCtx, stopFollowing := context.WithCancel(schedulerCtx)
	defer stopFollowing()
	runNamespaceStores(followCtx, namespaces)

	if err := scheduler.Start(schedulerCtx); err != nil {
		return fmt.Errorf("failed to start scheduler in directory %s: %w",
			ctx.Config.Paths.DAGsDir, err)
	}

	return nil
}
