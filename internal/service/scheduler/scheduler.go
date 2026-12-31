// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v3/internal/backfill"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/signalctx"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/connection/broker"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dagsettings"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/eventstore"
	"github.com/dagucloud/dagu/v3/internal/incident"
	"github.com/dagucloud/dagu/v3/internal/intake"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/launcher"
	"github.com/dagucloud/dagu/v3/internal/license"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/notification"
	"github.com/dagucloud/dagu/v3/internal/opencodehost"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/migration"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/proc"
	"github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/publicwebhook"
	queuedomain "github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/samples"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
	"github.com/dagucloud/dagu/v3/internal/service/chatbridge"
	notificationservice "github.com/dagucloud/dagu/v3/internal/service/notification"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
)

// State is what a scheduler does about the scheduler lock.
type State string

const (
	// StateStarting is the state of a scheduler from its start until it
	// fires schedules, except while it is on standby.
	StateStarting State = "starting"
	// StateStandby is the state of a scheduler that waits for the
	// scheduler lock that another scheduler holds.
	StateStandby State = "standby"
	// StateActive is the state of a scheduler that holds the scheduler
	// lock and fires schedules.
	StateActive State = "active"
)

// Clock is a function that returns the current time.
// It can be replaced for testing purposes.
type Clock func() time.Time

type processRepository interface {
	queueProcessRepository
	zombieProcessRepository
	queuedomain.RunProcesses
	CountAliveByDAGName(ctx context.Context, groupName, dagName string) (int, error)
}

type queueProcessRepository interface {
	CountAlive(ctx context.Context, groupName string) (int, error)
	IsRunAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef) (bool, error)
}

type zombieProcessRepository interface {
	ListAllEntries(ctx context.Context) ([]proc.ProcEntry, error)
	RemoveIfStale(ctx context.Context, entry proc.ProcEntry) error
}

// libraryRuns are the stores of the library DAG runs whose dead runs the
// scheduler fails.
type libraryRuns struct {
	dagRunRepository *persis.DAGRunRepository
	procRepository   *persis.ProcRepository
}

type Scheduler struct {
	entryReader         EntryReader
	quit                chan any
	running             atomic.Bool
	dagRepository       *persis.DAGRepository
	dagRunRepository    *persis.DAGRunRepository
	queueStore          queuedomain.QueueStore
	procRepository      processRepository
	workerCertificates  persis.WorkerCertificateStore
	config              *config.Config
	lease               atomic.Pointer[lockLease] // Renews dirLock while this instance is active
	lockLost            atomic.Pointer[error]
	lockOwnerLost       func() error // Loss of the lock a unit runs under, which the scheduler it runs in holds
	fenceExit           func(error)
	fenceExitAfter      time.Duration
	drainTimeout        time.Duration // Wait for started runs before stopping them
	fenceMu             sync.Mutex
	fenceWatchdog       *time.Timer
	startReturned       bool
	dirLock             dirlock.DirLock // File-based lock to prevent multiple scheduler instances
	dagExecutor         *DAGExecutor
	healthServer        *HealthServer // Health check server for monitoring
	serviceRegistry     serviceregistry.ServiceRegistry
	disableHealthServer bool            // Disable health server when running from start-all
	disableSignals      bool            // Leave OS signals to start-all
	zombieDetector      *ZombieDetector // Zombie DAG run detector
	libraryRuns         libraryRuns
	instanceID          string          // Unique instance identifier for service registry
	queueProcessor      *QueueProcessor // Processor for queued DAG runs
	leaseReleases       dispatch.LeaseReleaseWatcher
	queueWatcher        queuedomain.QueueWatcher
	retryScanner        *RetryScanner // DAG-level retry scanner
	planner             *TickPlanner  // Unified scheduling decision module
	restartScanner      *RestartScanner
	pauseStore          schedulerstate.PauseStore
	backfills           *backfill.Dispatcher
	// backfillWakes advances backfills before the next dispatch interval.
	backfillWakes       *backfillWakes
	stopOnce            sync.Once
	lock                sync.Mutex
	lifecycleMu         sync.Mutex
	startupCancel       context.CancelFunc
	lockHeld            atomic.Bool
	clock               Clock    // Clock function for getting current time
	wakeHold            wakeHold // The hold on the ticks after the host wakes (wake_hold.go)
	eventCollector      func(context.Context)
	notificationMonitor *chatbridge.NotificationMonitor
	// backfillNotifier sends the summary of each backfill that ends.
	backfillNotifier backfillNotifier
	// backfillSummaries queues the ended backfills whose summary is sent.
	backfillSummaries chan *backfill.Record
	incidentMonitor   *chatbridge.NotificationMonitor
	publicWebhooks    *publicwebhook.Service
	// webhooks are the webhooks of the scheduler's namespace, nil when it
	// keeps none. A unit's are relayed by the scheduler it runs in, which
	// queues a delivery's run under relayMu while relayDone is unset.
	webhooks publicwebhook.Webhooks
	// libraryDAG reports whether a DAG file is a library DAG.
	libraryDAG func(ctx context.Context, path string) (bool, error)
	relayMu    sync.RWMutex
	relayDone  bool
	// stopRelay ends the relay connection the scheduler holds, and
	// relayStopped waits for it; once relayEnded is set none starts.
	// s.lock guards stopRelay and relayEnded.
	stopRelay     context.CancelFunc
	relayStopped  sync.WaitGroup
	relayEnded    bool
	folderWatcher *folderWatcher // Starts runs for files arriving in watched folders
	// admission, while closed, holds every tick and every queued run; nil
	// admits them.
	admission *intake.Gate
	// scope is the namespace the scheduler schedules.
	scope scope
	// events records the run events of the scheduler's namespace; nil when
	// the event store is off.
	events *eventstore.Service
	// units runs the other namespaces' units; nil in a unit and without
	// Dependencies.Namespaces.
	units *namespaceUnits
	// serverQueues admits the runs of every namespace to the queues defined
	// in config.yaml; nil in a unit and without Dependencies.ServerQueues.
	serverQueues *serverQueues
	// sharedQueues holds the queues defined in config.yaml, which every
	// namespace shares; nil without Dependencies.ServerQueues.
	sharedQueues *store.ServerQueueStore
	// stopRetries, in a unit, closes when the units stop, which ends the
	// retries of a unit that is still starting.
	stopRetries <-chan struct{}
	// dirless reports a unit built for a namespace found with no DAG
	// directory, which reads only the files that run in place as its.
	dirless bool
	// standby is set while the scheduler waits for the scheduler lock that
	// another scheduler holds.
	standby *atomic.Bool
}

type schedulerHooks struct {
	onLockWait func()
}

// Dependencies contains the stores and services used by Scheduler.
type Dependencies struct {
	EntryReader         EntryReader
	DAGRunManager       runtime.Manager
	DAGRepository       *persis.DAGRepository
	DAGRunRepository    *persis.DAGRunRepository
	QueueStore          queuedomain.QueueStore
	ProcRepository      *persis.ProcRepository
	ServiceRegistry     serviceregistry.ServiceRegistry
	CoordinatorClient   dispatch.Dispatcher
	SchedulerStateStore schedulerstate.Store
	SchedulerPauseStore schedulerstate.PauseStore
	RestartBackoffStore schedulerstate.RestartBackoffStore
	// PeriodStore records the time no scheduler ran, and the slots that waits
	// held back. Nil records none.
	PeriodStore schedulerstate.PeriodStore
	// LeaseReleases wakes the queues when a run on a worker ends. Nil
	// leaves them to the periodic queue passes.
	LeaseReleases dispatch.LeaseReleaseWatcher
	// BackfillStore holds the backfills the scheduler runs. Nil runs none.
	BackfillStore        backfill.Store
	DAGRunLeaseStore     dispatch.DAGRunLeaseStore
	DispatchTaskStore    dispatch.DispatchTaskStore
	WorkerHeartbeatStore dispatch.WorkerHeartbeatStore
	// WorkerCertificates tells the workers in removal. It may be nil.
	WorkerCertificates persis.WorkerCertificateStore
	WorkerStaleAfter   time.Duration
	// LeaseStaleAfter overrides how long a distributed run lease counts toward
	// queue concurrency after its last heartbeat. Zero keeps the default.
	LeaseStaleAfter   time.Duration
	DAGSettingsStore  dagsettings.Store
	ProfileStore      profile.Store
	EventService      *eventstore.Service
	EventCollector    func(context.Context)
	NotificationStore notification.Store
	// NotificationConnections hands out the notification connection and
	// its tokens, or nil while connections are off.
	NotificationConnections broker.Connections
	NotificationState       chatbridge.StateStore
	NewNotificationLease    func() chatbridge.Lease
	IncidentStore           incident.Store
	IncidentState           chatbridge.StateStore
	NewIncidentLease        func() chatbridge.Lease
	LicenseManager          *license.Manager
	// Webhooks, PublicWebhookStore, and CloudCredentials enable public
	// webhook URLs; the feature is off unless all are set. A unit's
	// Webhooks alone puts its namespace's public URLs in the relay of the
	// scheduler it runs in.
	Webhooks           publicwebhook.Webhooks
	PublicWebhookStore publicwebhook.Store
	CloudCredentials   func() (license.CloudCredentials, bool)
	// WatchStore remembers the files watched folders held across restarts;
	// nil remembers them for the process only.
	WatchStore schedulerstate.WatchStore
	// LibraryDAGRunRepository and LibraryProcRepository record the runs of
	// the library DAGs that run in the namespace. The scheduler fails their
	// dead runs too. Nil checks none.
	LibraryDAGRunRepository *persis.DAGRunRepository
	LibraryProcRepository   *persis.ProcRepository
	// Nodes reads the node a queued run is bound to, so a run bound to a
	// worker node goes to that worker. Nil binds no queued run to a worker.
	Nodes runtime.NodeSelector
	// Namespaces holds the stores of every registered namespace. The other
	// dependencies are the default namespace's; the scheduler also schedules
	// each other namespace, from the dependencies OpenNamespace returns for it.
	// Nil schedules the default namespace alone.
	Namespaces    *persisfile.NamespaceStoreCache
	OpenNamespace func(ctx context.Context, p namespace.Namespace, stores *persisfile.NamespaceStores) (Dependencies, error)
	// LibraryDAG reports whether a DAG file is a library DAG, which no
	// public webhook URL reaches. Nil reports none.
	LibraryDAG func(ctx context.Context, path string) (bool, error)
	// InPlace records the files that run in place as each namespace's. A
	// namespace with no DAG directory is scheduled while such a file exists.
	// Nil records none.
	InPlace namespace.InPlaceRecords
	// ServerQueues holds the queues defined in config.yaml, whose runs the
	// scheduler admits for every namespace.
	ServerQueues *store.ServerQueueStore
}

type startupState struct {
	serviceRegistered      bool
	lockAcquired           bool
	healthServerStarted    bool
	queueWatcherStarted    bool
	queueProcessorStarted  bool
	entryReaderInitialized bool
	plannerStarted         bool
}

// New constructs a Scheduler from its configuration and dependencies.
func New(cfg *config.Config, deps Dependencies) (*Scheduler, error) {
	sc := configScope(cfg)
	// The units, made below, hear the registry for every namespace.
	var units *namespaceUnits
	if deps.Namespaces != nil {
		sc.displayName = func() string { return units.displayNameOf(namespace.DefaultName)() }
	}
	scheduler, err := newWithScope(cfg, deps, sc)
	if err != nil {
		return nil, err
	}
	if deps.Namespaces != nil && deps.OpenNamespace != nil {
		units = newNamespaceUnits(scheduler, deps.Namespaces, deps.InPlace,
			func(ctx context.Context, p namespace.Namespace, stores *persisfile.NamespaceStores, dirless bool) (*Scheduler, error) {
				unitDeps, err := deps.OpenNamespace(ctx, p, stores)
				if err != nil {
					return nil, err
				}
				return scheduler.newUnit(cfg, p, stores, unitDeps, dirless)
			})
		scheduler.units = units
		if scheduler.publicWebhooks != nil {
			every := newNamespaceWebhooks(scheduler)
			scheduler.publicWebhooks = newPublicWebhooks(cfg, deps, every, every)
		}
		if deps.ServerQueues != nil {
			scheduler.sharedQueues = deps.ServerQueues
			scheduler.serverQueues = scheduler.newServerQueues(deps.ServerQueues, deps)
			scheduler.queueProcessor.sharedElsewhere = true
		}
	}
	return scheduler, nil
}

// newWithScope constructs a Scheduler of the namespace sc names.
func newWithScope(cfg *config.Config, deps Dependencies, sc scope) (*Scheduler, error) {
	var profileResolver DAGProfileResolver
	if deps.DAGSettingsStore != nil {
		profileResolver = NewDAGProfileResolver(deps.DAGSettingsStore, deps.ProfileStore)
	}
	scheduler, err := newScheduler(
		cfg,
		deps.EntryReader,
		deps.DAGRunManager,
		deps.DAGRepository,
		deps.DAGRunRepository,
		deps.QueueStore,
		deps.ProcRepository,
		deps.ServiceRegistry,
		deps.CoordinatorClient,
		deps.SchedulerStateStore,
		deps.SchedulerPauseStore,
		schedulerHooks{},
		profileResolver,
		sc,
	)
	if err != nil {
		return nil, err
	}
	scheduler.eventCollector = deps.EventCollector
	scheduler.restartScanner.cfg.BackoffStore = deps.RestartBackoffStore
	scheduler.planner.cfg.Periods = deps.PeriodStore
	scheduler.backfills = scheduler.newBackfillDispatcher(deps.BackfillStore)
	if scheduler.backfills != nil {
		scheduler.planner.cfg.BackfillGuard = scheduler.guardCatchupSlot
		if deps.NotificationStore != nil {
			scheduler.backfillNotifier = newNotificationService(cfg, deps.NotificationStore, deps.DAGRepository, deps.DAGRunRepository,
				notificationservice.WithConnections(deps.NotificationConnections),
				notificationservice.WithNamespace(scheduler.namespaceName()),
				notificationservice.WithNamespaceDisplayName(sc.displayName))
			scheduler.backfillSummaries = make(chan *backfill.Record, backfillSummaryQueueSize)
			scheduler.backfills.Ended = scheduler.notifyBackfillEnded
		}
	}
	scheduler.events = deps.EventService
	if deps.EventService != nil {
		scheduler.notificationMonitor = newNotificationMonitor(cfg, deps, scheduler.namespaceName(), sc.displayName)
		scheduler.incidentMonitor = newIncidentMonitor(cfg, deps, sc.namespaceID, scheduler.namespaceName())
		scheduler.restartScanner.events = deps.EventService
		scheduler.retryScanner.events = deps.EventService
		if scheduler.backfills != nil {
			scheduler.restartScanner.onRunEnd = scheduler.wakeBackfills
			scheduler.restartScanner.followed = scheduler.backfills.OpenDAGs
		}
	}
	scheduler.webhooks = deps.Webhooks
	scheduler.libraryDAG = deps.LibraryDAG
	scheduler.publicWebhooks = newPublicWebhooks(cfg, deps, deps.Webhooks, scheduler.webhookRuns())
	scheduler.folderWatcher.cfg.Store = deps.WatchStore
	scheduler.libraryRuns = libraryRuns{dagRunRepository: deps.LibraryDAGRunRepository, procRepository: deps.LibraryProcRepository}
	scheduler.dagExecutor.nodes = deps.Nodes
	scheduler.queueProcessor.dagRunLeaseStore = deps.DAGRunLeaseStore
	scheduler.leaseReleases = deps.LeaseReleases
	scheduler.queueProcessor.dispatchTaskStore = deps.DispatchTaskStore
	scheduler.queueProcessor.dispatchAdmissionStore = dispatchAdmissionStoreFromTaskStore(deps.DispatchTaskStore)
	scheduler.queueProcessor.dispatchScope = dispatch.NamespaceScope{ID: sc.namespaceID}
	scheduler.queueProcessor.workerHeartbeatStore = deps.WorkerHeartbeatStore
	scheduler.workerCertificates = deps.WorkerCertificates
	if deps.WorkerStaleAfter != 0 {
		scheduler.queueProcessor.workerStaleAfter = deps.WorkerStaleAfter
	}
	if deps.LeaseStaleAfter != 0 {
		scheduler.queueProcessor.leaseStaleThreshold = deps.LeaseStaleAfter
	}
	if deps.DAGRunLeaseStore != nil {
		scheduler.restartScanner.cfg.HasDistributedRun = hasFreshLease(deps.DAGRunLeaseStore, scheduler.queueProcessor.leaseStaleThresholdOrDefault())
	}
	if deps.DispatchTaskStore != nil {
		scheduler.restartScanner.cfg.IsDispatchPending = hasPendingDispatch(deps.DispatchTaskStore, scheduler.queueProcessor.leaseStaleThresholdOrDefault())
	}
	return scheduler, nil
}

func newScheduler(
	cfg *config.Config,
	er EntryReader,
	drm runtime.Manager,
	dagRepository *persis.DAGRepository,
	dagRunRepository *persis.DAGRunRepository,
	queueStore queuedomain.QueueStore,
	procRepository processRepository,
	reg serviceregistry.ServiceRegistry,
	coordinatorCli dispatch.Dispatcher,
	stateStore schedulerstate.Store,
	pauseStore schedulerstate.PauseStore,
	hooks schedulerHooks,
	profileResolver DAGProfileResolver,
	sc scope,
) (*Scheduler, error) {
	if dagRepository == nil {
		return nil, fmt.Errorf("DAG repository is required")
	}
	if dagRunRepository == nil {
		return nil, fmt.Errorf("DAG-run repository is required")
	}
	if er == nil {
		return nil, fmt.Errorf("DAG entry reader is required")
	}
	timeLoc := cfg.Core.Location
	if timeLoc == nil {
		timeLoc = time.Local
	}
	var tookOverStaleLock atomic.Bool
	standby := new(atomic.Bool)
	lockOpts := &dirlock.LockOptions{
		StaleThreshold: cfg.Scheduler.LockStaleThreshold,
		RetryInterval:  cfg.Scheduler.LockRetryInterval,
		OnWait: func() {
			standby.Store(true)
			if hooks.onLockWait != nil {
				hooks.onLockWait()
			}
		},
		// Shared storage such as NFS caches directory attributes for longer
		// than the stale threshold, and hosts can disagree on the time.
		ObserveHeartbeat: true,
		OnRetryError: func(err error) {
			logger.Warn(context.Background(), "Failed to check scheduler lock, will retry", tag.Error(err))
		},
		OnStaleTakeover: func() {
			tookOverStaleLock.Store(true)
			logger.Warn(context.Background(), "Took over the scheduler lock from a failed instance")
		},
	}
	lockDir := filepath.Join(persisfile.SchedulerProcessDir(cfg.Paths), "locks")
	dirLock := dirlock.New(lockDir, lockOpts)
	subCmdBuilder := launcher.NewSubCmdBuilder(cfg)
	if sc.namespace != "" {
		subCmdBuilder = subCmdBuilder.ForNamespace(sc.namespace)
	}
	dagExecutor := NewDAGExecutor(
		coordinatorCli,
		subCmdBuilder,
		cfg.DefaultExecMode,
		sc.baseConfig,
		WithDAGExecutorProfileResolver(profileResolver),
	)
	healthServer := NewHealthServer(cfg.Scheduler.Port)

	// Resolve IsSuspended once at construction time.
	eventCh := er.Events()
	isSuspended := newSuspensionChecker(pauseStore, dagRepository.IsSuspended)
	suspensionSnapshot := newSuspensionSnapshot(pauseStore, func(ctx context.Context) (IsSuspendedFunc, error) {
		return dagRepository.SuspensionSnapshot(ctx)
	})
	isDisabled := newDisabledChecker(sc.dagLoadOptions())
	processor := NewQueueProcessor(
		queueStore,
		dagRunRepository,
		procRepository,
		dagExecutor,
		cfg.Queues,
		WithIsSuspended(isSuspended),
		WithIsPaused(newPauseChecker(pauseStore)),
		WithIsDisabled(isDisabled),
	)
	defaultClock := Clock(time.Now)

	// Build catchup-enqueue callbacks when queues are enabled.
	queuesEnabled := cfg.Queues.Enabled
	var isQueued IsQueuedFunc
	var enqueueFunc EnqueueFunc
	liveRun := liveRunChecker(dagRunRepository)
	if queuesEnabled {
		isQueued = liveQueuedChecker(queueStore, liveRun)
		enqueueFunc = func(ctx context.Context, entry DAGEntry, runID string, triggerType ir.TriggerType, scheduleTime time.Time, params string) error {
			dag := entry.DAG
			profileName, err := dagExecutor.defaultProfileName(ctx, entry.DefinitionID, dag)
			if err != nil {
				return fmt.Errorf("failed to resolve DAG profile: %w", err)
			}
			return EnqueueCatchupRun(
				ctx,
				dagRunRepository,
				queueStore,
				sc.logDir,
				sc.artifactDir,
				sc.baseConfig,
				sc.dagsDir,
				entry.DefinitionID,
				dag,
				runID,
				triggerType,
				scheduleTime,
				ir.ScheduleWindowAt(dag.Schedule, profileName, timeLoc, scheduleTime),
				profileName, params,
			)
		}
	}

	isRunning := liveRunningChecker(procRepository, liveRun)
	runExists := func(ctx context.Context, dag *ir.DAG, runID string) (bool, error) {
		_, err := dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, runID))
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, dagrun.ErrDAGRunIDNotFound):
			return false, nil
		case errors.Is(err, dagrun.ErrNoStatusData):
			return true, nil
		default:
			return false, err
		}
	}

	planner := NewTickPlanner(TickPlannerConfig{
		StateStore:      stateStore,
		IsSuspended:     isSuspended,
		GetLatestStatus: drm.GetLatestStatus,
		IsRunning:       isRunning,
		Dispatch: func(ctx context.Context, entry DAGEntry, runID string, triggerType ir.TriggerType, scheduleTime time.Time, params string) error {
			return dagExecutor.HandleJob(
				ctx, entry,
				dispatch.DispatchOperationStart,
				runID, triggerType, scheduleTime, params,
			)
		},
		Stop: func(ctx context.Context, dag *ir.DAG) error {
			return drm.Stop(ctx, dag, "")
		},
		Restart: func(ctx context.Context, entry DAGEntry, scheduleTime time.Time) error {
			return dagExecutor.Restart(ctx, entry, scheduleTime)
		},
		Clock:             defaultClock,
		Location:          timeLoc,
		SlotSeed:          sc.slotSeed,
		Events:            eventCh,
		ProfileResolver:   profileResolver,
		QueuesEnabled:     queuesEnabled,
		Enqueue:           enqueueFunc,
		HasGlobalQueue:    hasGlobalQueue(cfg, sc),
		IsQueued:          isQueued,
		RunExists:         runExists,
		RecordSkippedSlot: dagRunRepository.RecordSkippedSlot,
		RecoveryWindow: func() time.Duration {
			if tookOverStaleLock.Load() {
				return cfg.Scheduler.FailoverRecoveryWindow
			}
			return 0
		},
		SuspensionSnapshot: suspensionSnapshot,
	})

	// The restart decision follows from the latest run, whatever its day. A
	// lookup limited to today finds no run for a DAG that ran yesterday, takes
	// it for a first run, and then finds the deterministic first-run ID taken:
	// the DAG would never restart.
	allHistory := drm.AllHistory()
	restartScanner := NewRestartScanner(RestartScannerConfig{
		Entries:         er.Entries,
		IsSuspended:     isSuspended,
		IsRunning:       isRunning,
		IsQueued:        isQueued,
		GetLatestStatus: allHistory.ReadLatestStatus,
		RecentRuns: func(ctx context.Context, dag *ir.DAG) ([]ir.DAGRunStatus, error) {
			return dagRunRepository.RecentStatuses(ctx, dag.Name, ir.RestartRecentRuns)
		},
		IsStopRequested: func(ctx context.Context, dag *ir.DAG, runID string) (bool, error) {
			return IsStopRequested(ctx, dagRunRepository, dag, runID)
		},
		FailStuckRun: func(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus, at time.Time) error {
			_, _, err := dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx,
				ir.NewDAGRunRef(dag.Name, status.DAGRunID), status.AttemptID, status.Status,
				func(latest *ir.DAGRunStatus) error {
					latest.Status = ir.Failed
					latest.FinishedAt = stringutil.FormatTime(at)
					latest.Error = stuckRestartRunError
					latest.WorkerID = ""
					latest.PID = 0
					latest.PIDStartedAt = 0
					latest.LeaseAt = 0
					return nil
				}, persis.DAGRunCompareAndSwapOptions{},
			)
			return err
		},
		Enqueue: enqueueFunc,
		History: NewServiceHistory(ServiceHistoryConfig{
			Dir:       dagRunRepository.RunHistoryDir,
			Open:      samples.OpenRecorder,
			NewestEnd: samples.NewestEnd,
			Clock:     defaultClock,
		}),
		Clock: defaultClock,
	})

	retryScanner, err := NewRetryScanner(
		dagRunRepository,
		queueStore,
		isSuspended,
		cfg.Scheduler.RetryFailureWindow,
		defaultClock,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize retry scanner: %w", err)
	}
	retryScanner.processes = procRepository
	retryScanner.isPaused = newPauseChecker(pauseStore)
	retryScanner.isDisabled = isDisabled

	s := &Scheduler{
		quit:             make(chan any),
		fenceExit:        exitOnLostLock,
		fenceExitAfter:   defaultFenceExitAfter,
		drainTimeout:     cfg.SignalHandling.DrainTimeout,
		entryReader:      er,
		dagRepository:    dagRepository,
		dagRunRepository: dagRunRepository,
		queueStore:       queueStore,
		procRepository:   procRepository,
		config:           cfg,
		dirLock:          dirLock,
		standby:          standby,
		dagExecutor:      dagExecutor,
		healthServer:     healthServer,
		serviceRegistry:  reg,
		queueProcessor:   processor,
		retryScanner:     retryScanner,
		restartScanner:   restartScanner,
		backfillWakes:    newBackfillWakes(),
		planner:          planner,
		clock:            defaultClock,
		wakeHold:         newWakeHold(cfg.Scheduler.WakeHold, pauseStore),
		pauseStore:       pauseStore,
		scope:            sc,
	}
	s.folderWatcher = newFolderWatcher(folderWatcherConfig{
		Entries:     er.Entries,
		IsSuspended: isSuspended,
		Enqueue:     s.enqueueFileRun,
		Clock:       func() time.Time { return s.clock() },
	})
	s.planner.cfg.BeforeFlush = s.renewLeaseBeforeFlush
	return s, nil
}

// SetClock sets a custom clock function for testing purposes.
// This must be called before Start().
func (s *Scheduler) SetClock(clock Clock) {
	s.clock = clock
	s.planner.cfg.Clock = clock
	if s.retryScanner != nil {
		s.retryScanner.clock = clock
	}
	if s.restartScanner != nil {
		s.restartScanner.cfg.Clock = clock
	}
}

// SetRestartFunc overrides the planner's restart function for testing purposes.
// This must be called before Start().
func (s *Scheduler) SetRestartFunc(fn RestartFunc) {
	s.planner.cfg.Restart = fn
}

// SetStopFunc overrides the planner's stop function for testing purposes.
// This must be called before Start().
func (s *Scheduler) SetStopFunc(fn StopFunc) {
	s.planner.cfg.Stop = fn
}

// SetGetLatestStatusFunc overrides the planner's GetLatestStatus function for testing purposes.
// This must be called before Start().
func (s *Scheduler) SetGetLatestStatusFunc(fn GetLatestStatusFunc) {
	s.planner.cfg.GetLatestStatus = fn
}

// SetDispatchFunc overrides the planner's Dispatch function for testing purposes.
// This must be called before Start().
func (s *Scheduler) SetDispatchFunc(fn DispatchFunc) {
	s.planner.cfg.Dispatch = fn
}

// DisableHealthServer disables the health check server (used when running from start-all)
func (s *Scheduler) DisableHealthServer() {
	s.disableHealthServer = true
}

// DisableSignalHandling leaves OS signals to the hosting process, which stops
// the scheduler through its context and Stop instead.
func (s *Scheduler) DisableSignalHandling() {
	s.disableSignals = true
}

// SetOpenCodeHost enables the process-owned managed OpenCode service.
func (s *Scheduler) SetOpenCodeHost(host *opencodehost.Host) {
	s.dagExecutor.openCodeHost = host
}

// SetAdmission makes the scheduler, and the units of the other namespaces,
// fire no schedule and dequeue no queued run while gate refuses admission.
// Queued runs stay queued. It is called before Start.
func (s *Scheduler) SetAdmission(gate *intake.Gate) {
	s.admission = gate
	s.queueProcessor.admission = gate
	if s.serverQueues != nil {
		s.serverQueues.processor.admission = gate
	}
}

func (s *Scheduler) registerStartupCancel(cancel context.CancelFunc) bool {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	select {
	case <-s.quit:
		return false
	default:
	}

	s.startupCancel = cancel
	return true
}

func (s *Scheduler) clearStartupCancel() {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	s.startupCancel = nil
}

func (s *Scheduler) stopping() bool {
	select {
	case <-s.quit:
		return true
	default:
		return false
	}
}

func (s *Scheduler) releaseDirLock(ctx context.Context, msg string) {
	if !s.lockHeld.CompareAndSwap(true, false) {
		return
	}
	if err := s.dirLock.Unlock(); err != nil {
		logger.Error(ctx, msg, tag.Error(err))
	}
}

func (s *Scheduler) beginStartup(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	startupCtx, cancel := context.WithCancel(ctx)
	if !s.registerStartupCancel(cancel) {
		cancel()
		return nil, nil, false
	}
	return startupCtx, cancel, true
}

func (s *Scheduler) cleanupFailedStartup(state startupState) {
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cleanupCancel()

	if state.queueWatcherStarted {
		s.stopQueueWatcher(cleanupCtx)
	}
	s.serverQueues.stop(cleanupCtx)
	if state.queueProcessorStarted {
		s.queueProcessor.Stop()
	}
	if state.entryReaderInitialized {
		// As in Stop, the lock release does not wait for the reader's I/O.
		go s.entryReader.Stop()
	}
	if state.plannerStarted {
		s.planner.Stop(cleanupCtx)
	}
	if state.healthServerStarted {
		s.stopHealthServer(cleanupCtx, "Failed to stop health check server during startup cleanup")
	}
	s.closeDAGExecutor(cleanupCtx)
	if state.serviceRegistered {
		s.unregisterService(cleanupCtx)
	}
	if state.lockAcquired {
		s.releaseDirLock(cleanupCtx, "Failed to release scheduler lock during startup cleanup")
	}
}

func (s *Scheduler) updateServiceStatus(ctx context.Context, status serviceregistry.ServiceStatus, failureMsg, successMsg string) {
	if s.serviceRegistry == nil {
		return
	}
	if err := s.serviceRegistry.UpdateStatus(ctx, serviceregistry.ServiceNameScheduler, status); err != nil {
		logger.Error(ctx, failureMsg, tag.Error(err))
		return
	}
	if successMsg != "" {
		logger.Info(ctx, successMsg)
	}
}

func (s *Scheduler) healthRole() string {
	if s.lockHeld.Load() {
		return healthRoleActive
	}
	return healthRoleStandby
}

func (s *Scheduler) stopHealthServer(ctx context.Context, failureMsg string) {
	if s.healthServer == nil || s.disableHealthServer {
		return
	}
	if err := s.healthServer.Stop(ctx); err != nil {
		logger.Error(ctx, failureMsg, tag.Error(err))
	}
}

func (s *Scheduler) closeDAGExecutor(ctx context.Context) {
	if s.dagExecutor != nil {
		s.dagExecutor.Close(ctx)
	}
}

func (s *Scheduler) setQueueWatcher(w queuedomain.QueueWatcher) {
	s.lock.Lock()
	defer s.lock.Unlock()

	s.queueWatcher = w
}

func (s *Scheduler) stopQueueWatcher(ctx context.Context) {
	s.lock.Lock()
	queueWatcher := s.queueWatcher
	s.queueWatcher = nil
	s.lock.Unlock()

	if queueWatcher != nil {
		queueWatcher.Stop(ctx)
	}
}

func (s *Scheduler) unregisterService(ctx context.Context) {
	if s.serviceRegistry != nil {
		s.serviceRegistry.Unregister(ctx)
	}
}

func (s *Scheduler) Start(ctx context.Context) (err error) {
	defer func() {
		s.disarmFenceWatchdog()
		if err == nil {
			err = s.lockLostError()
		}
	}()

	ctx, cancel, ok := s.beginStartup(ctx)
	if !ok {
		return nil
	}
	state := startupState{}
	cleanupOnFailure := true
	defer func() {
		if !cleanupOnFailure {
			return
		}
		s.cleanupFailedStartup(state)
	}()
	defer func() {
		s.clearStartupCancel()
		cancel()
	}()

	if s.instanceID == "" {
		hostname, _ := os.Hostname()
		s.instanceID = fmt.Sprintf("%s-%d-%d", hostname, os.Getpid(), time.Now().Unix())
	}

	if s.serviceRegistry != nil {
		hostname, _ := os.Hostname()
		hostInfo := serviceregistry.HostInfo{
			ID:        s.instanceID,
			Host:      hostname,
			Port:      s.config.Scheduler.Port, // Health check port (0 if disabled)
			Status:    serviceregistry.ServiceStatusInactive,
			StartedAt: time.Now(),
		}
		if err := s.serviceRegistry.Register(ctx, serviceregistry.ServiceNameScheduler, hostInfo); err != nil {
			if s.units != nil {
				// A namespace delete waits only for the processes it finds
				// registered, so an unlisted one could still run its DAGs.
				return fmt.Errorf("failed to register with service registry: %w", err)
			}
			logger.Error(ctx, "Failed to register with service registry", tag.Error(err))
			// Continue anyway - service registry is not critical
		} else {
			state.serviceRegistered = true
			logger.Info(ctx, "Registered with service registry as inactive",
				tag.ServiceID(s.instanceID),
				tag.Host(hostname),
				tag.Port(s.config.Scheduler.Port),
			)
		}
	}

	// Every scheduler process should expose /health, even while it is waiting
	// on the HA lock. Active/inactive role is tracked separately via the
	// service registry status.
	if !s.disableHealthServer {
		s.healthServer.SetRoleFunc(s.healthRole)
		if err := s.healthServer.Start(ctx); err != nil {
			return fmt.Errorf("failed to start health check server: %w", err)
		}
		state.healthServerStarted = true
	}

	logger.Info(ctx, "Waiting to acquire scheduler lock")
	err = s.dirLock.Lock(ctx)
	s.standby.Store(false)
	if err != nil {
		if errors.Is(err, context.Canceled) && s.stopping() {
			return nil
		}
		return fmt.Errorf("failed to acquire scheduler lock: %w", err)
	}

	// Catch signals as soon as the lock is acquired. A signal during the rest
	// of startup waits here for the cron loop, which stops cleanly and releases
	// the lock; without this it would kill the process and leave the lock to go
	// stale.
	sig := make(chan os.Signal, 1)
	if !s.disableSignals {
		signal.Notify(sig, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
		defer signal.Stop(sig)
	}

	// A standby may have taken the lock over while acquiring it stalled, so
	// renew it before acting as active.
	lease, err := startLockLease(ctx, s.dirLock, s.config.Scheduler.LockStaleThreshold)
	if err != nil {
		if errors.Is(err, context.Canceled) && s.stopping() {
			return nil
		}
		return fmt.Errorf("%w: %v", ErrLockLost, err)
	}

	s.lockHeld.Store(true)
	state.lockAcquired = true

	logger.Info(ctx, "Acquired scheduler lock")

	if ctx.Err() != nil && s.stopping() {
		return nil
	}

	s.lease.Store(lease)

	var wg sync.WaitGroup
	wg.Go(func() {
		s.startHeartbeat(ctx)
	})

	if err := s.dagRepository.MigrateSuspensionState(ctx); err != nil {
		if errors.Is(err, context.Canceled) && s.stopping() {
			return nil
		}
		return fmt.Errorf("migrate suspension state: %w", err)
	}
	if err := ctx.Err(); err != nil {
		if s.stopping() {
			return nil
		}
		return err
	}

	s.updateServiceStatus(ctx, serviceregistry.ServiceStatusActive, "Failed to update status to active", "Updated scheduler status to active")
	if s.leaseReleases != nil && s.queueProcessor.dagExecutor.coordinatorCli != nil {
		stop, err := s.leaseReleases.WatchReleases(ctx, s.leaseReleased)
		if err != nil {
			logger.Warn(ctx, "Cannot watch run leases, relying on periodic queue passes", tag.Error(err))
		} else {
			defer stop()
		}
	}
	if err := s.startUnit(ctx, &wg, &state); err != nil {
		if errors.Is(err, context.Canceled) && s.stopping() {
			return nil
		}
		return err
	}
	if err := s.units.start(ctx, &wg); err != nil {
		return fmt.Errorf("start the namespace units: %w", err)
	}
	if s.units != nil {
		s.serverQueues.start(ctx, s.units.ready)
	}

	// A hold a previous process left behind would pause this one for nobody.
	s.wakeHold.clearStale(ctx)

	logger.Info(ctx, "Scheduler started")
	cleanupOnFailure = false

	wg.Add(1)
	go func(ctx context.Context) {
		defer wg.Done()
		s.cronLoop(ctx, sig)
	}(ctx)
	wg.Wait()

	return nil
}

// The lease directory is shared across namespaces. Once the file is gone,
// only processors with queued work need to recheck their capacity.
func (s *Scheduler) leaseReleased() {
	// All namespaces share the dispatch store. Invalidate cached reservations
	// before waking any processor, including the shared queues.
	if tasks := s.queueProcessor.dispatchTaskStore; tasks != nil {
		tasks.NotifyLeaseRelease()
	}
	wake := func(p *QueueProcessor) {
		if p.hasQueuedWork.Load() {
			p.leaseReleased()
		}
	}
	wake(s.queueProcessor)
	if s.serverQueues != nil {
		wake(s.serverQueues.processor)
	}
	if s.units != nil {
		for _, u := range s.units.current() {
			wake(u.scheduler.queueProcessor)
		}
	}
}

// startUnit starts what schedules the scheduler's namespace, after the
// suspension state is migrated: the queues, the DAG entries, the planner,
// and the background loops. It records in state what needs stopping when
// a later step fails.
func (s *Scheduler) startUnit(ctx context.Context, wg *sync.WaitGroup, state *startupState) error {
	if err := s.BootstrapMonitors(ctx); err != nil {
		return err
	}

	s.settleQueues(ctx)
	queueWatcher := s.queueStore.QueueWatcher(ctx)
	notifyCh, err := queueWatcher.Start(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to start queue watcher", tag.Error(err))
		return err
	}
	s.setQueueWatcher(queueWatcher)
	state.queueWatcherStarted = true
	s.queueProcessor.Start(ctx, notifyCh)
	state.queueProcessorStarted = true

	if err := s.entryReader.Init(ctx); err != nil {
		logger.Error(ctx, "Failed to initialize entry reader", tag.Error(err))
		return err
	}
	state.entryReaderInitialized = true
	// Stop can release the lock while Init runs or Entries waits for the
	// reader's lock, and neither ends when ctx does. A stopped startup
	// initializes no planner, whose state would overwrite what the next lock
	// holder saved.
	entries := s.entryReader.Entries()
	if err := ctx.Err(); err != nil {
		return err
	}

	// planner.Init is best-effort: if watermark loading fails, Init falls back
	// to an empty state internally, so catch-up windows replay from scratch.
	if err := s.planner.Init(ctx, entries); err != nil {
		logger.Error(ctx, "Failed to initialize tick planner", tag.Error(err))
	}
	// Init saves no state once the lock is lost, and the planner must not
	// start then: its periodic saves would overwrite the state of the
	// instance that holds the lock.
	if lost := s.lockOwnerLostError(); lost != nil {
		return lost
	}

	s.planner.Start(ctx)
	state.plannerStarted = true

	// Start background loops only after the last startup failure point.
	// Heartbeat starts earlier to keep the scheduler lock alive during init.
	wg.Go(func() {
		s.startZombieDetector(ctx)
	})

	wg.Go(func() {
		s.startRetryScanner(ctx)
	})

	wg.Go(func() {
		s.startRestartScanner(ctx)
	})

	wg.Go(func() {
		s.startResumeWatcher(ctx)
	})

	wg.Go(func() {
		s.startRetentionSweeper(ctx)
	})

	wg.Go(func() {
		s.startBackfillDispatcher(ctx)
	})

	wg.Go(func() {
		s.sendBackfillSummaries(ctx)
	})

	wg.Go(func() {
		s.startEventCollector(ctx)
	})

	wg.Go(func() {
		s.startNotificationMonitor(ctx)
	})

	wg.Go(func() {
		s.startIncidentMonitor(ctx)
	})

	wg.Go(func() {
		s.startPublicWebhooks(ctx)
	})

	wg.Go(func() {
		s.folderWatcher.Start(ctx)
	})

	wg.Go(func() {
		s.entryReader.Start(ctx)
	})
	return nil
}

func (s *Scheduler) startZombieDetector(ctx context.Context) {
	if s.config.Scheduler.ZombieDetectionInterval <= 0 {
		return
	}

	// Create zombie detector while holding lock. Check s.quit first to
	// avoid starting after Stop() has already run. Both this check and
	// Stop()'s close(s.quit) + zombieDetector.Stop() happen under s.lock,
	// so there is no race.
	s.lock.Lock()
	select {
	case <-s.quit:
		s.lock.Unlock()
		return
	case <-ctx.Done():
		s.lock.Unlock()
		return
	default:
	}
	s.zombieDetector = NewZombieDetector(
		s.dagRunRepository,
		s.procRepository,
		s.config.Scheduler.ZombieDetectionInterval,
		s.config.Scheduler.FailureThreshold,
	)
	if s.libraryRuns.dagRunRepository != nil && s.libraryRuns.procRepository != nil {
		s.zombieDetector.alsoCheck(s.libraryRuns.dagRunRepository, s.libraryRuns.procRepository)
	}
	zd := s.zombieDetector
	s.lock.Unlock()

	logger.Info(ctx, "Started zombie detector",
		tag.Interval(s.config.Scheduler.ZombieDetectionInterval),
	)

	// Start blocks, so call it after releasing the lock
	zd.Start(ctx)
}

func (s *Scheduler) startEventCollector(ctx context.Context) {
	if s.eventCollector == nil {
		return
	}
	s.eventCollector(ctx)
}

// BootstrapMonitors persists the shared event boundary before producers start.
func (s *Scheduler) BootstrapMonitors(ctx context.Context) error {
	if s.notificationMonitor != nil {
		if err := s.notificationMonitor.Bootstrap(ctx); err != nil {
			return fmt.Errorf("bootstrap notification monitor: %w", err)
		}
	}

	if s.incidentMonitor != nil {
		if err := s.incidentMonitor.Bootstrap(ctx); err != nil {
			return fmt.Errorf("bootstrap incident monitor: %w", err)
		}
	}
	return nil
}

func (s *Scheduler) startNotificationMonitor(ctx context.Context) {
	if s.notificationMonitor == nil {
		return
	}
	s.notificationMonitor.Run(ctx)
}

func (s *Scheduler) startIncidentMonitor(ctx context.Context) {
	if s.incidentMonitor == nil {
		return
	}
	s.incidentMonitor.Run(ctx)
}

func (s *Scheduler) startPublicWebhooks(ctx context.Context) {
	if s.publicWebhooks == nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !s.holdRelay(cancel) {
		return
	}
	defer s.relayStopped.Done()
	// The relay drops what waits for a URL its first set leaves out, so the
	// set waits for the units that start with the scheduler.
	if s.units != nil {
		select {
		case <-s.units.ready:
		case <-ctx.Done():
			return
		case <-s.quit:
			return
		}
	}
	s.publicWebhooks.Run(ctx)
}

// holdRelay records how to stop the relay, unless it was ended, and
// reports whether the relay may run.
func (s *Scheduler) holdRelay(cancel context.CancelFunc) bool {
	s.lock.Lock()
	defer s.lock.Unlock()
	if s.relayEnded {
		return false
	}
	s.stopRelay = cancel
	s.relayStopped.Add(1)
	return true
}

// endRelayConnection stops the relay and waits until it has, so no set it
// sends leaves out a unit being stopped.
func (s *Scheduler) endRelayConnection() {
	s.lock.Lock()
	s.relayEnded = true
	stop := s.stopRelay
	s.lock.Unlock()
	if stop != nil {
		stop()
	}
	s.relayStopped.Wait()
}

func (s *Scheduler) startHeartbeat(ctx context.Context) {
	if err := s.lease.Load().run(ctx, s.quit); err != nil {
		s.selfFence(ctx, err)
	}
}

// startRetentionSweeper removes, until the scheduler stops, the DAG runs
// past the server's retention, while one is set, and the copy for dagu
// migrate undo once it expires.
func (s *Scheduler) startRetentionSweeper(ctx context.Context) {
	sweeper := newRetentionSweeper(s.dagRunRepository, s.entryReader.Entries)
	sweeper.expire = func(ctx context.Context) error {
		return migration.RemoveExpiredRestorePoint(ctx, s.config, time.Now())
	}
	if retentionDays := s.config.DAGRuns.RetentionDays; retentionDays > 0 {
		logger.Info(ctx, "Started DAG run retention sweeper",
			tag.Interval(retentionSweepInterval),
			slog.Duration("delay", retentionSweepDelay),
			slog.Int("retention_days", retentionDays),
		)
	} else {
		sweeper.sweep = nil
	}
	sweepCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		select {
		case <-s.quit:
			cancel()
		case <-sweepCtx.Done():
		}
	}()

	sweeper.run(sweepCtx)
}

func (s *Scheduler) startRetryScanner(ctx context.Context) {
	if s.retryScanner == nil || s.config.Scheduler.RetryFailureWindow <= 0 {
		logger.Info(ctx, "Retry scanner disabled",
			tag.Interval(s.config.Scheduler.RetryFailureWindow),
		)
		return
	}

	logger.Info(ctx, "Started retry scanner",
		tag.Interval(retryScanInterval),
		slog.Duration("retry_failure_window", s.config.Scheduler.RetryFailureWindow),
	)
	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		select {
		case <-s.quit:
			cancel()
		case <-ctx.Done():
			cancel()
		}
	}()

	s.retryScanner.Start(scanCtx)
}

// hasFreshLease reports whether a DAG has a run whose distributed lease is
// fresh, which is how a run on a worker shows it is alive.
func hasFreshLease(leases dispatch.DAGRunLeaseStore, staleAfter time.Duration) IsRunningFunc {
	return func(ctx context.Context, dag *ir.DAG) (bool, error) {
		all, err := leases.ListAll(ctx)
		if err != nil {
			return false, err
		}
		now := time.Now().UTC()
		for _, lease := range all {
			if lease.DAGRun.Name == dag.Name && lease.IsFresh(now, staleAfter) {
				return true, nil
			}
		}
		return false, nil
	}
}

// hasGlobalQueue reports whether the queue a scheduled run is admitted to is
// configured. A queue that reads values names that queue only once the run's
// params resolve.
func hasGlobalQueue(cfg *config.Config, sc scope) HasGlobalQueueFunc {
	return func(ctx context.Context, dag *ir.DAG, params string) (bool, error) {
		if !dag.QueuePerRun() {
			return cfg.FindQueueConfig(dag.ProcGroup()) != nil, nil
		}
		// Without a configured queue, no run is admitted to one.
		if !cfg.Queues.Enabled || len(cfg.Queues.Config) == 0 {
			return false, nil
		}
		resolved, err := rehydrateExecutionDAG(ctx, dag, params, sc.baseConfig, sc.dagsDir)
		if err != nil {
			return false, fmt.Errorf("resolve the queue of the run: %w", err)
		}
		return cfg.FindQueueConfig(resolved.ProcGroup()) != nil, nil
	}
}

// hasPendingDispatch reports whether the attempt of a run has a pending or
// claimed dispatch task, which is how a run waiting in the coordinator shows it
// will still start.
func hasPendingDispatch(tasks dispatch.DispatchTaskStore, claimTimeout time.Duration) func(context.Context, *ir.DAGRunStatus) (bool, error) {
	return func(ctx context.Context, status *ir.DAGRunStatus) (bool, error) {
		attemptKey := dispatch.AttemptKeyForStatus(status, status.AttemptID)
		if attemptKey == "" {
			return false, nil
		}
		return tasks.HasOutstandingAttempt(ctx, attemptKey, claimTimeout)
	}
}

func (s *Scheduler) startRestartScanner(ctx context.Context) {
	if s.restartScanner == nil {
		return
	}

	logger.Info(ctx, "Started restart scanner", tag.Interval(restartScanInterval))
	scanCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		select {
		case <-s.quit:
			cancel()
		case <-ctx.Done():
			cancel()
		}
	}()

	s.restartScanner.Start(scanCtx)
}

// cronLoop runs the main scheduler loop to invoke jobs at scheduled times.
func (s *Scheduler) cronLoop(ctx context.Context, sig chan os.Signal) {
	tickTime := s.clock().Truncate(time.Minute)
	timer := time.NewTimer(0)
	defer timer.Stop()

	s.running.Store(true)
	defer s.running.Store(false)

	for s.waitForTick(ctx, sig, timer) {
		now := s.clock()
		if now.Before(tickTime) {
			// A clock adjustment must not dispatch a future scheduled slot.
			timer.Reset(tickTime.Sub(now))
			continue
		}
		switch outcome, wait, since := s.wakeHold.check(ctx, tickTime, now); outcome {
		case tickLater:
			timer.Reset(wait)
			continue
		case tickHeld:
			tickTime = s.runHeldTicks(ctx, since)
		case tickNow:
			tickTime = s.runTickSafely(ctx, tickTime)
		}
		tickTime = s.NextTick(tickTime)
		timer.Reset(tickTime.Sub(s.clock()))
	}
}

func (s *Scheduler) waitForTick(ctx context.Context, sig chan os.Signal, timer *time.Timer) bool {
	select {
	case <-ctx.Done():
		signal.Stop(sig)
		var received os.Signal
		_ = errors.As(context.Cause(ctx), &received)
		<-launcher.StopRuns(ctx, received, s.drainTimeout)
		return false
	case received := <-sig:
		signalctx.AbsorbRepeatedTerminate(ctx)
		signal.Stop(sig)
		// Stop releases the lock, so a standby schedules while runs drain.
		runsDone := launcher.StopRuns(ctx, received, s.drainTimeout)
		s.Stop(ctx)
		<-runsDone
		return false
	case <-s.quit:
		return false
	case <-timer.C:
		_ = timer.Stop()
		return true
	}
}

func (s *Scheduler) runTickSafely(ctx context.Context, tickTime time.Time) time.Time {
	if s.leaseExpired(ctx) || s.admissionClosed() {
		return tickTime
	}
	processed := s.tickUnit(ctx, tickTime)
	s.units.tick(tickTime, func(ctx context.Context, unit *Scheduler, _ time.Time) time.Time {
		return unit.tickUnit(ctx, tickTime)
	})
	return processed
}

// tickUnit runs the tick due at tickTime for the scheduler's namespace,
// recovering first the slots a late tick missed, and returns the tick run.
func (s *Scheduler) tickUnit(ctx context.Context, tickTime time.Time) (processed time.Time) {
	processed = tickTime
	defer func() {
		if r := recover(); r != nil {
			logger.Error(ctx, "Scheduler tick panicked",
				slog.Time("tick_time", tickTime),
				tag.Error(panicToError(r)),
			)
		}
	}()
	if current := s.clock().Truncate(time.Minute); current.After(tickTime) {
		// Recover missed slots before the next tick advances the checkpoint.
		s.planner.resume(ctx, current)
		processed = current
	}
	s.runTick(ctx, processed)
	return processed
}

func (s *Scheduler) runTick(ctx context.Context, tickTime time.Time) {
	for _, run := range s.planner.Plan(ctx, tickTime) {
		s.dispatchRun(ctx, run)
	}
	s.planner.Advance(tickTime)
	s.planner.Flush(ctx)
}

// runHeldTicks runs the ticks a wake hold kept back, from the minute the
// host woke in through the minute under way, each run dispatched before the
// next tick so that tick sees it. What the host slept through is recovered
// first, as a late tick recovers it. A unit that started during the hold
// runs them from the minute it started in. It returns the last tick run.
func (s *Scheduler) runHeldTicks(ctx context.Context, since time.Time) time.Time {
	if s.leaseExpired(ctx) || s.admissionClosed() {
		return since.Truncate(time.Minute)
	}
	processed := s.heldTicksUnit(ctx, since)
	s.units.tick(since, func(ctx context.Context, unit *Scheduler, started time.Time) time.Time {
		from := since
		if started.After(from) {
			from = started
		}
		return unit.heldTicksUnit(ctx, from)
	})
	return processed
}

// heldTicksUnit runs the held ticks for the scheduler's namespace and
// returns the last tick run.
func (s *Scheduler) heldTicksUnit(ctx context.Context, since time.Time) (processed time.Time) {
	processed = since.Truncate(time.Minute)
	defer func() {
		if r := recover(); r != nil {
			logger.Error(ctx, "Scheduler tick panicked",
				slog.Time("tick_time", processed),
				tag.Error(panicToError(r)),
			)
		}
	}()
	s.planner.resume(ctx, processed)
	last := s.clock().Truncate(time.Minute)
	for tick := processed; !tick.After(last); tick = tick.Add(time.Minute) {
		processed = tick
		for _, run := range s.planner.Plan(ctx, tick) {
			s.dispatchPlannedRun(ctx, run)
		}
		s.planner.Advance(tick)
		s.planner.Flush(ctx)
	}
	return processed
}

// leaseExpired reports whether the scheduler must not dispatch, because another
// instance may already be active. It catches a process that was paused long
// enough to lose its lease and has not yet noticed, and one that abandoned
// its lock and has not yet stopped.
func (s *Scheduler) leaseExpired(ctx context.Context) bool {
	if s.lockLostError() != nil {
		return true
	}
	if lease := s.lease.Load(); lease == nil || !lease.expired() {
		return false
	}
	logger.Warn(ctx, "Skipping scheduler tick: scheduler lock lease expired")
	return true
}

// admissionClosed reports whether the service admits no run, so that no
// tick runs, as when the scheduler has stopped.
func (s *Scheduler) admissionClosed() bool {
	_, closed := s.admission.Closed()
	return closed
}

// wakeHeld reports whether the scheduler holds its ticks after a wake.
func (s *Scheduler) wakeHeld(ctx context.Context) bool {
	if s.pauseStore == nil {
		return false
	}
	pause, err := s.pauseStore.Get(ctx)
	return err == nil && pause.WakeHold()
}

// NextTick returns the next tick time for the scheduler.
func (*Scheduler) NextTick(now time.Time) time.Time {
	return now.Truncate(time.Minute).Add(time.Minute)
}

// IsRunning returns whether the scheduler is currently running.
func (s *Scheduler) IsRunning() bool {
	return s.running.Load()
}

// State reports what the scheduler does about the scheduler lock.
func (s *Scheduler) State() State {
	switch {
	// A scheduler that lost its lock stops; its loop may still run a moment.
	case s.running.Load() && s.lockHeld.Load():
		return StateActive
	case s.standby.Load():
		return StateStandby
	default:
		return StateStarting
	}
}

// Stop stops the scheduler.
func (s *Scheduler) Stop(ctx context.Context) {
	s.stopOnce.Do(func() {
		// Units dispatch runs only while the lock is held, so they stop
		// first, while the lock is still renewed. The relay stops before
		// them, so it sends no set that leaves their URLs out.
		if s.units != nil {
			s.endRelayConnection()
		}
		// The supervisor hands runs to the units, so it stops before them.
		s.serverQueues.stop(ctx)
		s.units.stop()

		var wg sync.WaitGroup
		wg.Add(3)

		var startupCancel context.CancelFunc
		var zd *ZombieDetector
		s.lifecycleMu.Lock()
		startupCancel = s.startupCancel
		s.lock.Lock()
		close(s.quit)
		zd = s.zombieDetector
		s.lock.Unlock()
		s.lifecycleMu.Unlock()

		if startupCancel != nil {
			startupCancel()
		}

		go func() {
			defer wg.Done()
			s.stopQueueWatcher(ctx)
		}()

		go func() {
			defer wg.Done()
			s.queueProcessor.Stop()
		}()

		go func(ctx context.Context) {
			defer wg.Done()
			s.stopCron(ctx)
		}(ctx)

		// The entry reader's Stop waits for its file I/O under way, which a
		// stalled DAG directory can hold up, so neither the lock release nor
		// start-all's shutdown waits for it. Start returns only once the
		// reader's Start has. The Stop also ends any event send that the
		// stopped planner no longer drains.
		go s.entryReader.Stop()

		if zd != nil {
			zd.Stop(ctx)
		}

		s.planner.Stop(ctx)

		s.releaseDirLock(ctx, "Failed to release scheduler lock in Stop")

		wg.Wait()
	})
}

func (s *Scheduler) stopCron(ctx context.Context) {
	s.updateServiceStatus(ctx, serviceregistry.ServiceStatusInactive, "Failed to update status to inactive", "")
	s.stopHealthServer(ctx, "Failed to stop health check server")
	s.closeDAGExecutor(ctx)
	s.unregisterService(ctx)

	logger.Info(ctx, "Scheduler stopped")
}

// dispatchRun dispatches a planned run.
// Catchup runs are dispatched synchronously (enqueue is fast file I/O and
// we need the result to decide whether to advance the watermark).
// Non-catchup runs are dispatched in a goroutine (process spawn can be slow).
// enqueueFileRun queues the run of a file that arrived in a watched folder.
func (s *Scheduler) enqueueFileRun(ctx context.Context, entry DAGEntry, runID, params string) error {
	profileName, err := s.dagExecutor.defaultProfileName(ctx, entry.DefinitionID, entry.DAG)
	if err != nil {
		return fmt.Errorf("failed to resolve DAG profile: %w", err)
	}
	return enqueueTriggeredRun(
		ctx,
		s.dagRunRepository,
		s.queueStore,
		s.scope.logDir,
		s.scope.artifactDir,
		s.scope.baseConfig,
		s.scope.dagsDir,
		entry.DefinitionID,
		entry.DAG,
		runID,
		params,
		profileName,
		s.clock(),
		ir.TriggerTypeFile,
		errInvalidFileRun,
	)
}

// errInvalidFileRun says a watched DAG, or the file's params, cannot start a
// run.
var errInvalidFileRun = errors.New("the file cannot start a run")

func (s *Scheduler) dispatchRun(ctx context.Context, run PlannedRun) {
	if run.TriggerType == ir.TriggerTypeCatchUp {
		s.dispatchPlannedRun(ctx, run)
		return
	}
	go s.dispatchPlannedRun(ctx, run)
}

func (s *Scheduler) dispatchPlannedRun(ctx context.Context, run PlannedRun) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error(ctx, "Run dispatch panicked",
				tag.DAG(run.DAG.Name),
				tag.Error(panicToError(r)),
			)
		}
	}()
	s.planner.DispatchRun(ctx, run)
}
