// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/service/worker"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/intgharness"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fixtureConfig struct {
	workerCount             int
	workerMaxActiveRuns     int
	workerLabels            map[string]string
	logPersistence          bool
	artifactPersistence     bool
	configMutators          []func(*config.Config)
	dagsDir                 string
	baseConfigPath          string
	workerBaseConfigPath    string // Override worker's base config path (for testing embedded base config)
	isolatedWorker          bool
	procConfig              *procConfig
	staleHeartbeatThreshold time.Duration
	staleLeaseThreshold     time.Duration
	dispatchReservationTTL  time.Duration
	zombieDetectionInterval time.Duration
	workerWaitTimeout       time.Duration
	schedulerLog            bool
}

type procConfig struct {
	heartbeatInterval time.Duration
	staleThreshold    time.Duration
}

type fixtureOption func(*fixtureConfig)

// parallelUnlessWindows marks t parallel except on Windows, where the test
// runs alone: its heartbeat and lease thresholds stay short there, and
// Windows starts step processes slowly.
func parallelUnlessWindows(t *testing.T) {
	t.Helper()

	if goruntime.GOOS != "windows" {
		t.Parallel()
	}
}

func distrTestTimeout(timeout time.Duration) time.Duration {
	switch {
	case goruntime.GOOS == "windows" && raceEnabled():
		return timeout * 5
	case goruntime.GOOS == "windows":
		return timeout * 5
	case raceEnabled():
		return timeout * 2
	default:
		return timeout
	}
}

func withWorkerCount(n int) fixtureOption {
	return func(c *fixtureConfig) { c.workerCount = n }
}

func withWorkerMaxActiveRuns(n int) fixtureOption {
	return func(c *fixtureConfig) { c.workerMaxActiveRuns = n }
}

func withLabels(labels map[string]string) fixtureOption {
	return func(c *fixtureConfig) { c.workerLabels = labels }
}

func withLogPersistence() fixtureOption {
	return func(c *fixtureConfig) { c.logPersistence = true }
}

func withArtifactPersistence() fixtureOption {
	return func(c *fixtureConfig) { c.artifactPersistence = true }
}

func withConfigMutator(mutator func(*config.Config)) fixtureOption {
	return func(c *fixtureConfig) {
		c.configMutators = append(c.configMutators, mutator)
	}
}

// withConnections turns experimental_connections on for the coordinator
// and its workers.
func withConnections() fixtureOption {
	return withConfigMutator(func(c *config.Config) { c.ConnectionsEnabled = true })
}

func withDAGsDir(dir string) fixtureOption {
	return func(c *fixtureConfig) { c.dagsDir = dir }
}

func withBaseConfigPath(path string) fixtureOption {
	return func(c *fixtureConfig) { c.baseConfigPath = path }
}

func withWorkerBaseConfigPath(path string) fixtureOption {
	return func(c *fixtureConfig) { c.workerBaseConfigPath = path }
}

func withIsolatedWorker() fixtureOption {
	return func(c *fixtureConfig) { c.isolatedWorker = true }
}

func withProcConfig(heartbeatInterval, staleThreshold time.Duration) fixtureOption {
	return func(c *fixtureConfig) {
		c.procConfig = &procConfig{
			heartbeatInterval: heartbeatInterval,
			staleThreshold:    staleThreshold,
		}
	}
}

func withStaleThresholds(heartbeat, lease time.Duration) fixtureOption {
	return func(c *fixtureConfig) {
		c.staleHeartbeatThreshold = heartbeat
		c.staleLeaseThreshold = lease
	}
}

// withDispatchReservationTTL sets the dispatch store's reservation TTL. An
// unacknowledged task claim older than it returns to pending, and the
// coordinator's bind check releases a queue admission older than it. The
// scheduler's admission cleanup still uses the lease threshold from
// withStaleThresholds, so a later reservation can drop an older admission;
// the queue rescan dispatches that run again.
func withDispatchReservationTTL(ttl time.Duration) fixtureOption {
	return func(c *fixtureConfig) { c.dispatchReservationTTL = ttl }
}

func withZombieDetectionInterval(interval time.Duration) fixtureOption {
	return func(c *fixtureConfig) {
		c.zombieDetectionInterval = interval
	}
}

func withWorkerWaitTimeout(timeout time.Duration) fixtureOption {
	return func(c *fixtureConfig) {
		c.workerWaitTimeout = timeout
	}
}

// withSchedulerLog keeps what the fixture's schedulers log, for a test that
// waits for a decision a scheduler only logs.
func withSchedulerLog() fixtureOption {
	return func(c *fixtureConfig) { c.schedulerLog = true }
}

// logBuffer collects log output written from several goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type testFixture struct {
	t                   *testing.T
	coord               *test.Coordinator
	h                   intgharness.Harness
	dagWrapper          *test.DAG
	coordinatorClient   coordinator.Client
	workerMaxActiveRuns int
	workers             []*worker.Worker
	scheduler           *scheduler.Scheduler
	schedulerCancel     context.CancelFunc
	schedulerCtx        context.Context
	schedulerErrCh      chan error
	schedulerErr        error
	schedulerErrSet     bool
	// schedulerLog holds what the schedulers log, with withSchedulerLog.
	schedulerLog *logBuffer
}

func newTestFixture(t *testing.T, yaml string, opts ...fixtureOption) *testFixture {
	t.Helper()

	cfg := &fixtureConfig{
		workerCount:         1,
		workerMaxActiveRuns: 10,
		workerLabels:        map[string]string{"test": "true"},
	}
	for _, opt := range opts {
		opt(cfg)
	}

	var coordOpts []test.HelperOption
	coordOpts = append(coordOpts, test.WithStatusPersistence())
	coordOpts = append(coordOpts, test.WithConfigMutator(func(c *config.Config) {
		c.Queues.Enabled = true
		c.Scheduler.Port = 0
		if cfg.procConfig != nil {
			c.Proc.HeartbeatInterval = cfg.procConfig.heartbeatInterval
			c.Proc.StaleThreshold = cfg.procConfig.staleThreshold
		}
		if cfg.zombieDetectionInterval > 0 {
			c.Scheduler.ZombieDetectionInterval = cfg.zombieDetectionInterval
		}
	}))
	if cfg.logPersistence {
		coordOpts = append(coordOpts, test.WithLogPersistence())
	}
	if cfg.artifactPersistence {
		coordOpts = append(coordOpts, test.WithArtifactPersistence())
	}
	if cfg.dagsDir != "" {
		coordOpts = append(coordOpts, test.WithDAGsDir(cfg.dagsDir))
	}
	if cfg.baseConfigPath != "" {
		coordOpts = append(coordOpts, test.WithConfigMutator(func(c *config.Config) {
			c.Paths.BaseConfig = cfg.baseConfigPath
		}))
	}
	if cfg.staleHeartbeatThreshold > 0 || cfg.staleLeaseThreshold > 0 {
		coordOpts = append(coordOpts, test.WithStaleThresholds(cfg.staleHeartbeatThreshold, cfg.staleLeaseThreshold))
	}
	if cfg.dispatchReservationTTL > 0 {
		coordOpts = append(coordOpts, test.WithDispatchReservationTTL(cfg.dispatchReservationTTL))
	}
	if cfg.workerWaitTimeout > 0 {
		coordOpts = append(coordOpts, test.WithWorkerWaitTimeout(cfg.workerWaitTimeout))
	}
	for _, mutate := range cfg.configMutators {
		coordOpts = append(coordOpts, test.WithConfigMutator(mutate))
	}

	coord := test.SetupCoordinator(t, coordOpts...)
	coord.Config.Queues.Enabled = true

	f := &testFixture{
		t:                   t,
		coord:               coord,
		h:                   intgharness.New(t, coord.Helper),
		coordinatorClient:   coord.GetCoordinatorClient(t),
		workerMaxActiveRuns: cfg.workerMaxActiveRuns,
	}

	if cfg.schedulerLog {
		f.schedulerLog = &logBuffer{}
	}

	for i := range cfg.workerCount {
		workerID := fmt.Sprintf("worker-%d", i+1)
		w := f.setupWorkerMode(workerID, cfg.workerLabels, cfg.workerBaseConfigPath, cfg.isolatedWorker, nil)
		f.workers = append(f.workers, w)
	}

	f.dagWrapper = new(coord.DAG(t, yaml))

	return f
}

func (f *testFixture) setupWorker(workerID string, labels map[string]string, workerBaseConfigPath string) *worker.Worker {
	return f.setupWorkerMode(workerID, labels, workerBaseConfigPath, false, nil)
}

func (f *testFixture) setupWorkerWithAfterAckHook(
	workerID string,
	labels map[string]string,
	workerBaseConfigPath string,
	afterAckHook func(context.Context, *coordinatorv1.Task) bool,
) *worker.Worker {
	return f.setupWorkerMode(workerID, labels, workerBaseConfigPath, false, afterAckHook)
}

func (f *testFixture) setupWorkerMode(
	workerID string,
	labels map[string]string,
	workerBaseConfigPath string,
	isolated bool,
	afterAckHook func(context.Context, *coordinatorv1.Task) bool,
) *worker.Worker {
	f.t.Helper()

	workerConfig := f.coord.Config
	if workerBaseConfigPath != "" {
		// Create a copy of the config with a different base config path for the worker.
		// This simulates workers that don't have local access to the base config file.
		cfgCopy := *workerConfig
		pathsCopy := cfgCopy.Paths
		pathsCopy.BaseConfig = workerBaseConfigPath
		cfgCopy.Paths = pathsCopy
		workerConfig = &cfgCopy
	}
	if isolated {
		cfgCopy := *workerConfig
		pathsCopy := cfgCopy.Paths
		workerDataDir := filepath.Join(f.t.TempDir(), workerID)
		pathsCopy.DataDir = workerDataDir
		pathsCopy.LogDir = filepath.Join(workerDataDir, "logs")
		pathsCopy.ArtifactDir = filepath.Join(workerDataDir, "artifacts")
		pathsCopy.ToolsDir = filepath.Join(workerDataDir, "tools")
		pathsCopy.DAGRunWorkDir = filepath.Join(workerDataDir, "work")
		for _, dir := range []string{
			pathsCopy.DataDir, pathsCopy.LogDir, pathsCopy.ArtifactDir,
			pathsCopy.ToolsDir, pathsCopy.DAGRunWorkDir,
		} {
			require.NoError(f.t, os.MkdirAll(dir, 0755))
		}
		cfgCopy.Paths = pathsCopy
		workerConfig = &cfgCopy
	}
	return f.runWorker(f.coord.Context, workerID, labels, workerConfig, isolated, afterAckHook)
}

// setupSandboxWorker starts a worker whose configuration sets sandbox.mode.
// Its runs read that configuration from their context, as in a worker
// process.
func (f *testFixture) setupSandboxWorker(workerID string, labels map[string]string, mode config.SandboxMode) *worker.Worker {
	f.t.Helper()

	cfgCopy := *f.coord.Config
	cfgCopy.Sandbox = config.SandboxConfig{Mode: mode}
	return f.runWorker(config.WithConfig(f.coord.Context, &cfgCopy), workerID, labels, &cfgCopy, false, nil)
}

// runWorker starts a worker with workerConfig on ctx. An isolated worker
// shares no store with the coordinator.
func (f *testFixture) runWorker(
	ctx context.Context,
	workerID string,
	labels map[string]string,
	workerConfig *config.Config,
	isolated bool,
	afterAckHook func(context.Context, *coordinatorv1.Task) bool,
) *worker.Worker {
	f.t.Helper()

	handlerCfg := worker.RemoteTaskHandlerConfig{
		WorkerID:          workerID,
		CoordinatorClient: f.coordinatorClient,
		PeerConfig:        f.coord.Config.Core.Peer,
		Config:            workerConfig,
	}
	if !isolated {
		handlerCfg.DAGRepository = f.coord.DAGRepository
		handlerCfg.DAGRunMgr = f.coord.DAGRunMgr
		handlerCfg.ServiceRegistry = f.coord.ServiceRegistry
	}

	w := worker.NewWorker(workerID, f.workerMaxActiveRuns, f.coordinatorClient, labels, workerConfig, nil)
	w.SetHandler(worker.NewRemoteTaskHandler(handlerCfg))
	if afterAckHook != nil {
		w.SetAfterTaskAckHook(afterAckHook)
	}

	return f.startWorker(ctx, w, workerID)
}

func (f *testFixture) startWorker(ctx context.Context, w *worker.Worker, workerID string) *worker.Worker {
	f.t.Helper()

	go func() {
		if err := w.Start(ctx); err != nil {
			f.t.Logf("Worker stopped: %v", err)
		}
	}()

	f.waitForWorkerRegistration(workerID, 5*time.Second)

	f.t.Cleanup(func() {
		if err := w.Stop(f.coord.Context); err != nil {
			f.t.Logf("Error stopping worker: %v", err)
		}
	})

	return w
}

func (f *testFixture) waitForWorkerRegistration(workerID string, timeout time.Duration) {
	f.t.Helper()
	f.h.Wait.EventuallyEveryWithin(fmt.Sprintf("worker %s should register with coordinator", workerID), distrTestTimeout(timeout), 50*time.Millisecond, func() bool {
		workers, err := f.coordinatorClient.GetWorkers(f.coord.Context)
		if err != nil {
			return false
		}
		for _, w := range workers {
			if w.WorkerId == workerID {
				return true
			}
		}
		return false
	})
}

func (f *testFixture) startScheduler(timeout time.Duration) {
	f.startSchedulerWithClock(timeout, nil)
}

func (f *testFixture) startSchedulerWithClock(timeout time.Duration, clock scheduler.Clock) {
	f.startSchedulerWithOptions(
		timeout,
		clock,
		func() schedulerstate.Store {
			return persiststore.NewSchedulerStateStore(
				file.NewCollection(filepath.Join(f.coord.Config.Paths.DataDir, "scheduler")),
			)
		}(),
	)
}

func (f *testFixture) startSchedulerWithOptions(
	timeout time.Duration,
	clock scheduler.Clock,
	stateStore schedulerstate.Store,
) {
	f.t.Helper()

	server := file.NewServerStores(f.coord.Config)
	em := filedag.NewFileEntryReader(
		f.coord.Config.Paths.DAGsDir,
		f.coord.DAGRepository,
		f.coord.Config.DAGDiscovery.Recursive,
		f.coord.Config.Paths.BaseConfig,
		workspace.BaseConfigDir(f.coord.Config.Paths.DAGsDir),
	)

	schedulerInst, err := scheduler.New(f.coord.Config, scheduler.Dependencies{
		EntryReader:          em,
		DAGRunManager:        f.coord.DAGRunMgr,
		DAGRepository:        f.coord.DAGRepository,
		DAGRunRepository:     f.coord.DAGRunRepository,
		QueueStore:           f.coord.QueueStore,
		ProcRepository:       f.coord.ProcRepository,
		ServiceRegistry:      f.coord.ServiceRegistry,
		CoordinatorClient:    f.coordinatorClient,
		SchedulerStateStore:  stateStore,
		DAGRunLeaseStore:     f.coord.DAGRunLeaseStore,
		DispatchTaskStore:    f.coord.DispatchTaskStore,
		WorkerHeartbeatStore: f.coord.WorkerHeartbeatStore,
		WorkerStaleAfter:     f.coord.StaleHeartbeatThreshold,
		LeaseStaleAfter:      f.coord.StaleLeaseThreshold,
		Nodes:                f.projectNodes(),
		// As dagu scheduler does, the scheduler admits the runs of the
		// queues config.yaml defines, which every project shares.
		Projects:     f.projectStores(server),
		OpenProject:  openNoOtherProject,
		ServerQueues: server.QueueStore,
	})
	require.NoError(f.t, err)
	if clock != nil {
		schedulerInst.SetClock(clock)
	}

	startupTimeout := timeout
	if startupTimeout <= 0 {
		startupTimeout = 5 * time.Second
	}
	startupTimeout = distrTestTimeout(startupTimeout)

	schedulerCtx, schedulerCancel := f.schedulerCtx, f.schedulerCancel
	ownsSchedulerCtx := false
	if schedulerCtx == nil || schedulerCancel == nil {
		parent := f.coord.Context
		if f.schedulerLog != nil {
			parent = logger.WithLogger(parent, logger.NewLogger(
				logger.WithDebug(),
				logger.WithFormat("text"),
				logger.WithWriter(f.schedulerLog),
			))
		}
		schedulerCtx, schedulerCancel = context.WithCancel(parent)
		ownsSchedulerCtx = true
	}
	schedulerErrCh := make(chan error, 1)

	f.scheduler = schedulerInst
	f.schedulerCtx = schedulerCtx
	f.schedulerCancel = schedulerCancel
	f.schedulerErrCh = schedulerErrCh
	f.schedulerErr = nil
	f.schedulerErrSet = false
	go func(s *scheduler.Scheduler, ctx context.Context, errCh chan<- error) {
		errCh <- s.Start(ctx)
	}(schedulerInst, schedulerCtx, schedulerErrCh)

	var startErr error
	startTicker := time.NewTicker(50 * time.Millisecond)
	defer startTicker.Stop()

	startTimer := time.NewTimer(startupTimeout)
	defer startTimer.Stop()

	for !f.scheduler.IsRunning() {

		startErr = f.pollSchedulerErr()
		if startErr != nil {
			break
		}

		select {
		case <-startTicker.C:
		case <-startTimer.C:
			if ownsSchedulerCtx && schedulerCancel != nil {
				schedulerCancel()
				f.h.Wait.EventuallyEveryWithin("scheduler startup did not stop after cancellation", distrTestTimeout(time.Second), 25*time.Millisecond, func() bool {
					startErr = f.pollSchedulerErr()
					return startErr != nil
				})
			}

			if startErr != nil {
				require.FailNow(f.t, fmt.Sprintf("scheduler did not start in time: %v", startErr))
			}
			require.FailNow(f.t, "scheduler did not start in time")
		}
	}
	require.NoError(f.t, startErr)
}

// projectStores follows the projects of the registry, which holds the
// default project alone, until the test ends.
func (f *testFixture) projectStores(server *file.ServerStores) *file.ProjectStoreCache {
	f.t.Helper()
	open := func(ctx context.Context, p project.Project) (*file.ProjectStores, error) {
		return file.NewProjectStores(ctx, f.coord.Config, server, p, file.ProjectStoreOptions{})
	}
	defaults, err := open(f.coord.Context, project.Project{Name: project.DefaultName})
	require.NoError(f.t, err)
	cache := file.NewProjectStoreCache(projectregistry.New(f.coord.Config.Paths.DataDir), defaults, open, server.ProjectReleases)
	ctx, cancel := context.WithCancel(f.coord.Context)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cache.Run(ctx)
	}()
	f.t.Cleanup(func() {
		cancel()
		<-done
	})
	return cache
}

// openNoOtherProject refuses to schedule a project other than the default
// one, which no test registers.
func openNoOtherProject(context.Context, project.Project, *file.ProjectStores) (scheduler.Dependencies, error) {
	return scheduler.Dependencies{}, errors.New("no project other than the default one is registered")
}

// projectNodes returns the nodes of the installation: those of its
// inventories and its worker nodes.
func (f *testFixture) projectNodes() inventory.ProjectNodes {
	f.t.Helper()
	workers, err := persiststore.NewWorkerNodeStore(f.coord.Backend.Collection(persis.CollectionWorkerNodes), f.coord.WorkerHeartbeatStore)
	require.NoError(f.t, err)
	return inventory.NewProjectNodes(f.inventories(), workers)
}

// inventories returns the node inventories of the default project, where
// the test's dagu commands read them.
func (f *testFixture) inventories() inventory.Store {
	f.t.Helper()
	settings, err := file.NewProjectSettings(f.coord.Config, file.NewServerStores(f.coord.Config), project.DefaultName)
	require.NoError(f.t, err)
	inventories, err := settings.InventoryStore()
	require.NoError(f.t, err)
	return inventories
}

func (f *testFixture) enqueue() error {
	f.t.Helper()
	return f.enqueueWithParams("")
}

func (f *testFixture) enqueueWithParams(params string) error {
	f.t.Helper()
	subCmdBuilder := launcher.NewSubCmdBuilder(f.coord.Config)
	enqueueSpec := subCmdBuilder.Enqueue(f.dagWrapper.DAG, launcher.EnqueueOptions{
		Quiet:  true,
		Params: params,
	})
	return launcher.Run(f.coord.Context, enqueueSpec)
}

func (f *testFixture) enqueueWithProfile(name string) error {
	f.t.Helper()
	subCmdBuilder := launcher.NewSubCmdBuilder(f.coord.Config)
	enqueueSpec := subCmdBuilder.Enqueue(f.dagWrapper.DAG, launcher.EnqueueOptions{
		Quiet:       true,
		ProfileName: name,
	})
	return launcher.Run(f.coord.Context, enqueueSpec)
}

func (f *testFixture) enqueueDirect() error {
	f.t.Helper()

	runID, err := ir.NewDAGRunID()
	if err != nil {
		return err
	}

	dagCopy := f.dagWrapper.Clone()
	dagCopy.Location = ""

	att, err := f.coord.DAGRunRepository.CreateAttempt(f.coord.Context, dagCopy, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	if err != nil {
		return err
	}

	logFile := filepath.Join(f.logDir(), dagCopy.Name, runID+".log")
	if err := os.MkdirAll(filepath.Dir(logFile), 0755); err != nil {
		return err
	}

	status := ir.NewStatusBuilder(dagCopy).Create(
		runID,
		ir.Queued,
		0,
		time.Time{},
		ir.WithLogFilePath(logFile),
		ir.WithAttemptID(att.ID()),
		ir.WithHierarchyRefs(ir.NewDAGRunRef(dagCopy.Name, runID), ir.DAGRunRef{}),
		ir.WithTriggerType(ir.TriggerTypeManual),
	)

	if err := att.Open(f.coord.Context); err != nil {
		return err
	}
	if err := att.Write(f.coord.Context, status); err != nil {
		_ = att.Close(f.coord.Context)
		return err
	}
	if err := att.Close(f.coord.Context); err != nil {
		return err
	}

	return f.coord.QueueStore.Enqueue(
		f.coord.Context,
		dagCopy.ProcGroup(),
		queue.QueuePriorityLow,
		ir.NewDAGRunRef(dagCopy.Name, runID),
	)
}

func (f *testFixture) enqueueCatchup(scheduleTime time.Time) (string, error) {
	f.t.Helper()

	runID, err := ir.NewDAGRunID()
	if err != nil {
		return "", err
	}

	err = scheduler.EnqueueCatchupRun(
		f.coord.Context,
		f.coord.DAGRunRepository,
		f.coord.QueueStore,
		f.logDir(),
		f.artifactDir(),
		f.coord.Config.Paths.BaseConfig,
		"",
		f.coord.Config.Paths.DAGsDir,
		f.dagWrapper.FileName(),
		f.dagWrapper.DAG,
		runID,
		ir.TriggerTypeCatchUp,
		scheduleTime,
		ir.ScheduleWindow{},
		"",
		"",
	)
	if err != nil {
		return "", err
	}

	return runID, nil
}

func (f *testFixture) start() error {
	f.t.Helper()
	return f.startWithLabels("")
}

func (f *testFixture) startWithLabels(labels string) error {
	f.t.Helper()
	subCmdBuilder := launcher.NewSubCmdBuilder(f.coord.Config)
	startSpec := subCmdBuilder.Start(f.dagWrapper.DAG, launcher.StartOptions{Quiet: true, Labels: labels})
	return f.launch(asUser(startSpec))
}

func (f *testFixture) retry(dagRunID string) error {
	f.t.Helper()
	subCmdBuilder := launcher.NewSubCmdBuilder(f.coord.Config)
	retrySpec := subCmdBuilder.Retry(f.dagWrapper.DAG, launcher.RetryOptions{DAGRunID: dagRunID})
	return f.launch(asUser(retrySpec))
}

// commandExitWait bounds how long the cleanup of a test waits for a command
// it started to exit before ending it.
const commandExitWait = 10 * time.Second

// launch starts the dagu command spec without waiting for it. The command
// follows its run, so the test's cleanup, which runs before the coordinator
// and workers stop, waits for it to exit. A command that outlives the wait
// fails the test and is ended, so none outlives the services it talks to.
func (f *testFixture) launch(spec launcher.CmdSpec) error {
	f.t.Helper()
	proc, err := launcher.StartProcess(f.coord.Context, spec)
	if err != nil {
		return err
	}
	f.t.Cleanup(func() {
		wait := distrTestTimeout(commandExitWait)
		select {
		case <-proc.Done:
			return
		case <-time.After(wait):
		}
		f.t.Errorf("dagu %s (pid %d) still running %s after the test; ending it", strings.Join(spec.Args, " "), proc.PID, wait)
		if p, err := os.FindProcess(proc.PID); err == nil {
			_ = p.Kill()
		}
		<-proc.Done
	})
	return nil
}

// asUser returns spec as a user runs the command: without the placement
// marker that the launcher adds for a run its caller already placed, so the
// command places the run itself.
func asUser(spec launcher.CmdSpec) launcher.CmdSpec {
	spec.Env = slices.DeleteFunc(slices.Clone(spec.Env), func(entry string) bool {
		return strings.HasPrefix(entry, runenv.EnvKeyRunPlaced+"=")
	})
	return spec
}

func (f *testFixture) waitForQueued() {
	f.t.Helper()
	f.requireEventuallyNoSchedulerError("DAG should be enqueued", 5*time.Second, 100*time.Millisecond, func() bool {
		items, err := f.coord.QueueStore.ListByDAGName(f.coord.Context, f.dagWrapper.ProcGroup(), f.dagWrapper.Name)
		return err == nil && len(items) == 1
	})
}

func (f *testFixture) waitForStatus(expected ir.Status, timeout time.Duration) ir.DAGRunStatus {
	f.t.Helper()
	var status ir.DAGRunStatus
	f.requireEventuallyNoSchedulerError(fmt.Sprintf("timeout waiting for status %s", expected), timeout, 100*time.Millisecond, func() bool {
		var err error
		status, err = f.latestStoredStatus()
		if err != nil {
			return false
		}
		return status.Status == expected
	})
	return status
}

func (f *testFixture) waitForStatusIn(expected []ir.Status, timeout time.Duration) ir.DAGRunStatus {
	f.t.Helper()
	var status ir.DAGRunStatus
	f.requireEventuallyNoSchedulerError(fmt.Sprintf("timeout waiting for status in %v", expected), timeout, 100*time.Millisecond, func() bool {
		var err error
		status, err = f.latestStoredStatus()
		if err != nil {
			return false
		}
		return slices.Contains(expected, status.Status)
	})
	return status
}

func (f *testFixture) waitForRunReleasedFromWorkers(dagRunID string, timeout time.Duration) {
	f.t.Helper()
	f.requireEventuallyNoSchedulerError(fmt.Sprintf("DAG run %s should be released from workers", dagRunID), timeout, 100*time.Millisecond, func() bool {
		workers, err := f.coordinatorClient.GetWorkers(f.coord.Context)
		if err != nil {
			return false
		}
		for _, worker := range workers {
			for _, task := range worker.RunningTasks {
				if task != nil && task.DagRunId == dagRunID {
					return false
				}
			}
		}
		return true
	})
}

func (f *testFixture) requireEventuallyNoSchedulerError(label string, timeout, interval time.Duration, condition func() bool) {
	f.t.Helper()
	var schedulerErr error
	f.h.Wait.EventuallyEveryWithin(label, distrTestTimeout(timeout), interval, func() bool {
		schedulerErr = f.pollSchedulerErr()
		if schedulerErr != nil {
			return true
		}
		return condition()
	})
	require.NoError(f.t, schedulerErr)
}

func (f *testFixture) pollSchedulerErr() error {
	if f.schedulerErrSet {
		return f.schedulerErr
	}
	if f.schedulerErrCh == nil {
		return nil
	}

	select {
	case err := <-f.schedulerErrCh:
		if err == nil {
			err = fmt.Errorf("scheduler exited unexpectedly")
		}
		f.schedulerErr = err
		f.schedulerErrSet = true
	default:
		return nil
	}

	return f.schedulerErr
}

func (f *testFixture) latestStatus() (ir.DAGRunStatus, error) {
	return f.latestStoredStatus()
}

func (f *testFixture) latestStoredStatus() (ir.DAGRunStatus, error) {
	repository := f.coord.DAGRunRepository

	attempt, err := repository.LatestAttempt(f.coord.Context, f.dagWrapper.Name, persis.DAGRunLatestAttemptOptions{})
	if err != nil {
		return ir.DAGRunStatus{}, err
	}

	status, err := attempt.ReadStatus(f.coord.Context)
	if err != nil {
		return ir.DAGRunStatus{}, err
	}
	if status == nil {
		return ir.DAGRunStatus{}, dagrun.ErrCorruptedStatusData
	}

	return *status, nil
}

func (f *testFixture) stop(dagRunID string) error {
	return f.coord.DAGRunMgr.Stop(f.coord.Context, f.dagWrapper.DAG, dagRunID)
}

func (f *testFixture) cleanup() {
	f.t.Helper()

	f.stopScheduler()
	f.schedulerErr = nil
	f.schedulerErrSet = false
}

func (f *testFixture) stopScheduler() {
	f.t.Helper()

	schedulerInst := f.scheduler
	schedulerCancel := f.schedulerCancel
	schedulerErrCh := f.schedulerErrCh
	schedulerErrSet := f.schedulerErrSet

	f.scheduler = nil
	f.schedulerCtx = nil
	f.schedulerCancel = nil
	f.schedulerErrCh = nil

	if schedulerCancel != nil {
		schedulerCancel()
	}
	if schedulerInst != nil {
		schedulerInst.Stop(context.Background())
	}
	if schedulerErrCh != nil && !schedulerErrSet {
		select {
		case err := <-schedulerErrCh:
			if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				f.t.Logf("scheduler stopped with error: %v", err)
			}
		case <-time.After(5 * time.Second):
			f.t.Log("scheduler did not stop within 5 seconds")
		}
	}
}

func (f *testFixture) assertAllNodesSucceeded(status ir.DAGRunStatus) {
	f.t.Helper()
	for _, node := range status.Nodes {
		require.Equal(f.t, ir.NodeSucceeded, node.Status, "step %s should have succeeded", node.Step.Name)
	}
}

func (f *testFixture) assertWorkerID(status ir.DAGRunStatus, expected string) {
	f.t.Helper()
	require.Equal(f.t, expected, status.WorkerID, "unexpected worker ID")
}

// logDir returns the log directory of the default project, whose runs the
// test starts.
func (f *testFixture) logDir() string {
	return f.coord.LogDir()
}

// artifactDir returns the artifact directory of the default project.
func (f *testFixture) artifactDir() string {
	f.t.Helper()
	paths, err := f.coord.Config.ProjectPaths(project.DefaultName)
	require.NoError(f.t, err)
	return paths.ArtifactDir
}

func findLogFiles(t *testing.T, logDir, dagName, dagRunID, stepName, suffix string) []string {
	t.Helper()

	baseDir := filepath.Join(logDir, dagName, dagRunID)
	var matches []string

	err := filepath.Walk(baseDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if !info.IsDir() {
			filename := fmt.Sprintf("%s.%s.log", stepName, suffix)
			if filepath.Base(path) == filename {
				matches = append(matches, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Logf("Error walking log directory: %v", err)
	}

	return matches
}

func assertLogContains(t *testing.T, logDir, dagName, dagRunID, stepName, expected string) {
	t.Helper()

	matches := findLogFiles(t, logDir, dagName, dagRunID, stepName, "stdout")
	require.NotEmpty(t, matches, "no stdout log file found for step %s", stepName)

	content, err := os.ReadFile(matches[0])
	require.NoError(t, err, "failed to read log file %s", matches[0])
	assert.Contains(t, string(content), expected, "log file should contain expected content")
}

func assertLogExists(t *testing.T, logDir, dagName, dagRunID, stepName string) string {
	t.Helper()

	matches := findLogFiles(t, logDir, dagName, dagRunID, stepName, "stdout")
	require.NotEmpty(t, matches, "no stdout log file found for step %s", stepName)
	return matches[0]
}

func getLogContent(t *testing.T, logPath string) string {
	t.Helper()
	content, err := os.ReadFile(logPath)
	require.NoError(t, err, "failed to read log file")
	return string(content)
}

// assertArtifactDirInTree checks that a worker's artifacts landed in the
// coordinator's date-partitioned tree under an entry naming the DAG.
func assertArtifactDirInTree(t *testing.T, f *testFixture, archiveDir string) {
	t.Helper()

	assert.True(t, strings.HasPrefix(archiveDir, f.artifactDir()+string(os.PathSeparator)),
		"artifact directory %q is outside the coordinator artifact tree", archiveDir)
	parsed, ok := artifactpath.ParseRunDirName(filepath.Base(archiveDir))
	require.True(t, ok, "artifact directory %q does not use the run directory layout", archiveDir)
	assert.Equal(t, f.dagWrapper.Name, parsed.DAGName)
}

func assertArtifactContains(t *testing.T, archiveDir, relativePath, expected string) {
	t.Helper()

	artifactPath := filepath.Join(archiveDir, relativePath)
	require.FileExists(t, artifactPath, "artifact should exist: %s", relativePath)

	content, err := os.ReadFile(artifactPath)
	require.NoError(t, err, "failed to read artifact file %s", artifactPath)
	assert.Contains(t, string(content), expected, "artifact file should contain expected content")
}
