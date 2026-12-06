// Copyright (C) 2026 Yota Hamada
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
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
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

var schedulerFlags = []commandLineFlag{dagsFlag, projectsDirFlag}

// newScheduler builds the scheduler of every project: the default one from
// the command's stores and deps, and, while projects are on, each other
// project that projects holds from its own stores.
func newScheduler(ctx *Context, deps scheduler.Dependencies, projects *persisfile.ProjectStoreCache) (*scheduler.Scheduler, error) {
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
	// While projects are on, the entry readers of every project share one
	// file watcher, so the number of projects does not count against the
	// host's limit on inotify instances.
	var watchers *filenotify.Shared
	if projects != nil {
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
	deps.DAGRunLeaseStore = ownLeases(ctx.Persistence.DAGRunLeaseStore, dispatch.ProjectScope{})
	deps.DispatchTaskStore = ctx.Persistence.DispatchTaskStore
	deps.WorkerHeartbeatStore = ctx.Persistence.WorkerHeartbeatStore
	deps.LicenseManager = ctx.LicenseManager
	deps.LibraryDAGRunRepository, deps.LibraryProcRepository = ctx.projectStores.LibraryRuns()
	if projects != nil {
		deps.LibraryDAG = libraryDAG(ctx)
	}
	if inventories := ctx.serviceInventoryStore(); inventories != nil {
		deps.Nodes = inventory.NewProjectNodes(inventories, ctx.runtimeWorkerNodeStore())
	}
	addPublicWebhooks(ctx, &deps)
	if projects != nil {
		deps.Projects = projects
		// Every unit shares the process's notification broker, so the
		// process keeps one cache of the notification connection's tokens.
		notificationConnections := deps.NotificationConnections
		deps.OpenProject = func(c context.Context, p project.Project, stores *persisfile.ProjectStores) (scheduler.Dependencies, error) {
			unit, err := unitDependencies(ctx.WithContext(c), p, stores, watchers)
			unit.NotificationConnections = notificationConnections
			return unit, err
		}
		deps.InPlace = projectregistry.New(ctx.Config.Paths.DataDir).InPlace(ctx.Config.Paths.ProjectsDir)
	}
	return scheduler.New(ctx.Config, deps)
}

// unitDependencies returns the dependencies of the scheduler unit of
// project p, from its stores and the stores every project shares. The
// unit's webhooks go into the relay the scheduler holds. Its runs on
// workers go to the coordinator as p's, and it sees the leases of p's runs
// alone, and the workers that run every project's tasks.
func unitDependencies(ctx *Context, p project.Project, stores *persisfile.ProjectStores, watchers *filenotify.Shared) (scheduler.Dependencies, error) {
	deps, err := schedulerfile.NewDependencies(ctx, ctx.Config, ctx.serverStores, stores.ProjectSettings,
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
	deps.EntryReader = newEntryReader(ctx, stores.Paths.DAGsDir, stores.DAGRepository,
		baseConfig, workspaceDir, stores.DAGChangeMarkerPath(), watchers)
	deps.DAGRunManager = runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, ctx.Config,
		append(projectManagerOptions(ctx.Config, p), runtime.WithLatestStatusAllHistory())...)
	deps.DAGRepository = stores.DAGRepository
	deps.DAGRunRepository = stores.DAGRunRepository
	deps.QueueStore = stores.QueueStore
	deps.ProcRepository = stores.ProcRepository
	scope := dispatch.ProjectScope{ID: p.ID}
	deps.CoordinatorClient = coordinator.InProject(coordinatorClient, scope)
	deps.SchedulerStateStore = stores.SchedulerStateStore
	deps.SchedulerPauseStore = server.SchedulerPauseStore
	deps.RestartBackoffStore = server.RestartBackoffStore.ForProject(p.ID)
	deps.PeriodStore = stores.PeriodStore
	deps.BackfillStore = stores.BackfillStore
	deps.WatchStore = stores.WatchStateStore
	deps.LicenseManager = ctx.LicenseManager
	deps.LibraryDAGRunRepository, deps.LibraryProcRepository = stores.LibraryRuns()
	deps.LibraryDAG = libraryDAG(ctx)
	deps.DAGRunLeaseStore = ownLeases(server.DAGRunLeaseStore, scope)
	deps.DispatchTaskStore = server.DispatchTaskStore
	deps.WorkerHeartbeatStore = projectWorkers(server.WorkerHeartbeatStore)
	// A queued run bound to a worker node is checked against the project's
	// nodes when it is dispatched (Spec 089).
	if inventories, err := stores.CachedInventoryStore(); err != nil {
		logger.Warn(ctx, "Node inventory is unavailable", tag.Error(err))
	} else {
		deps.Nodes = inventory.NewProjectNodes(inventories, ctx.runtimeWorkerNodeStore())
	}
	if ctx.Config.Server.Auth.Mode == config.AuthModeBuiltin {
		deps.Webhooks = &openingWebhooks{open: func() (publicwebhook.Webhooks, error) {
			webhooks, _, err := schedulerfile.NewPublicWebhookStores(server, stores.ProjectSettings)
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

// openingWebhooks opens a project's webhook store when first read, and
// again at each read until it opens, so a store that fails to open for a
// while reads as unreadable rather than as a project with no webhooks.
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

// projectHeartbeats shows a unit the workers that run the tasks of every
// project alone: an older worker matching a run's selector never takes it.
type projectHeartbeats struct {
	dispatch.WorkerHeartbeatStore
}

// projectWorkers returns heartbeats listing only the workers that run every
// project's tasks, or nil when there is no heartbeat store.
func projectWorkers(heartbeats dispatch.WorkerHeartbeatStore) dispatch.WorkerHeartbeatStore {
	if heartbeats == nil {
		return nil
	}
	return projectHeartbeats{WorkerHeartbeatStore: heartbeats}
}

func (h projectHeartbeats) List(ctx context.Context) ([]dispatch.WorkerHeartbeatRecord, error) {
	records, err := h.WorkerHeartbeatStore.List(ctx)
	if err != nil {
		return nil, err
	}
	projects := make([]dispatch.WorkerHeartbeatRecord, 0, len(records))
	for _, record := range records {
		if record.Projects {
			projects = append(projects, record)
		}
	}
	return projects, nil
}

// projectLeases shows a scheduler the leases of its own project's runs
// alone. Every project's runs on workers share the lease store, and a DAG
// of one project may share its name and queue with another project's, so a
// live run of another project must not hold back a restart or fill a queue.
type projectLeases struct {
	dispatch.DAGRunLeaseStore
	scope dispatch.ProjectScope
}

// ownLeases returns leases showing only the leases of scope's runs, or nil
// when there is no lease store.
func ownLeases(leases dispatch.DAGRunLeaseStore, scope dispatch.ProjectScope) dispatch.DAGRunLeaseStore {
	if leases == nil {
		return nil
	}
	return projectLeases{DAGRunLeaseStore: leases, scope: scope}
}

func (l projectLeases) ListAll(ctx context.Context) ([]dispatch.DAGRunLease, error) {
	return l.own(l.DAGRunLeaseStore.ListAll(ctx))
}

func (l projectLeases) ListByQueue(ctx context.Context, queueName string) ([]dispatch.DAGRunLease, error) {
	return l.own(l.DAGRunLeaseStore.ListByQueue(ctx, queueName))
}

func (l projectLeases) own(leases []dispatch.DAGRunLease, err error) ([]dispatch.DAGRunLease, error) {
	if err != nil {
		return nil, err
	}
	own := make([]dispatch.DAGRunLease, 0, len(leases))
	for _, lease := range leases {
		if lease.Project == l.scope {
			own = append(own, lease)
		}
	}
	return own, nil
}

// unitEventDedupeShare is the part of a project's event dedupe budget that
// the event collector of each unit keeps: a unit's project holds a share of
// the server's events, and the size does not depend on how many projects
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
func newEntryReader(ctx *Context, dagsDir string, dags *persis.DAGRepository, baseConfig, workspaceDir, changeMarker string, watchers *filenotify.Shared) scheduler.EntryReader {
	opts := []filedag.EntryReaderOption{
		filedag.WithChangeMarker(changeMarker, 0),
		filedag.WatchCalendars(ctx.Config.Paths.CalendarsDir),
		filedag.SkipDirectories(ctx.Config.DAGDiscovery.SkipDirs),
		filedag.SkipRoots(ctx.Config.DiscoverySkipRoots()),
	}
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
	startBrowserReaper(schedulerCtx, ctx.Config.Paths.DataDir, ctx.Persistence.DAGRunRepository)
	projects := ctx.newProjectStoreCache()
	scheduler, err := newScheduler(schedulerCtx, deps, projects)
	if err != nil {
		return fmt.Errorf("failed to initialize scheduler: %w", err)
	}

	defer scheduler.Stop(schedulerCtx)

	followCtx, stopFollowing := context.WithCancel(schedulerCtx)
	defer stopFollowing()
	runProjectStores(followCtx, projects)

	if err := scheduler.Start(schedulerCtx); err != nil {
		return fmt.Errorf("failed to start scheduler in directory %s: %w",
			ctx.Config.Paths.DAGsDir, err)
	}

	return nil
}
