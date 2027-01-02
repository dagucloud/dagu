// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/desktop"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/opencodehost"
	"github.com/dagucloud/dagu/v3/internal/proto/convert"
	rtagent "github.com/dagucloud/dagu/v3/internal/runtime/agent"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/sql"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/service/healthcheck"
	"github.com/dagucloud/dagu/v3/internal/service/resource"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
)

// Worker represents a worker instance that polls for tasks from the coordinator.
type Worker struct {
	id             string
	maxActiveRuns  int
	coordinatorCli coordinator.Client
	handler        TaskHandler
	labels         map[string]string
	labelErr       error
	cfg            *config.Config
	// host names the machine the worker runs on; empty when unknown.
	host string
	// machine samples that machine for heartbeats; nil sends no sample.
	machine Machine
	// screen sends the worker's screen to those who watch it; nil keeps it
	// private.
	screen *screenSharer
	// sandboxCheck returns what the host lacks to start a sandbox, or nil;
	// nil leaves sandboxed steps off. sandboxes is done once a check passed,
	// which calls enableSandboxes, and sandboxRecheck is the time between
	// checks until then.
	sandboxCheck    func() error
	sandboxRecheck  time.Duration
	sandboxes       context.Context
	enableSandboxes context.CancelFunc
	// sandboxCalls answers the calls of the server to the named sandboxes
	// of the host; nil for a worker that does not manage them.
	sandboxCalls *sandboxAnswerer

	// For tracking poller states and heartbeats
	pollersMu    sync.Mutex
	runningTasks map[string]*runningTaskState // attemptKey -> running task
	pollerTasks  map[string]string            // pollerID -> attemptKey

	// For cancellation support (key is AttemptKey)
	cancelFuncs map[string]context.CancelFunc
	// For graceful shutdown requests to running tasks (key is AttemptKey)
	runSignals map[string]*runSignal
	stopping   bool

	// For graceful shutdown. Start holds startMu while it sets the fields below
	// and starts the goroutines. It does neither once stopped is set, which Stop
	// does first.
	startMu     sync.Mutex
	stopped     bool
	stopOnce    sync.Once
	stopPolling context.CancelFunc // Stops polling for new tasks
	cancelPoll  context.CancelFunc // Ends the polls and their claim acknowledgments at once; pollersMu guards it
	stopCancel  context.CancelFunc // Cancels the worker's internal context
	runsCtx     context.Context    // Running tasks are canceled when this is done
	pollersDone chan struct{}      // Signals when all pollers, and so all tasks, have stopped
	stopDone    chan struct{}      // Signals when all goroutines have stopped
	// removed is closed, and removal canceled, once a coordinator refuses
	// the worker's certificate as revoked. publishRemoval does both under
	// pollersMu. removalExit returns the failure the worker then exits
	// with; nil for a worker of no membership.
	removed       chan struct{}
	removal       context.Context
	cancelRemoval context.CancelFunc
	removalExit   func(context.Context) error

	// For global PostgreSQL connection pool
	poolManager  *sql.GlobalPoolManager
	healthServer *healthcheck.Server
	openCodeHost *opencodehost.Host

	afterTaskAckHook func(context.Context, *coordinatorv1.Task) bool

	// ready reports that a heartbeat has reached a coordinator, so the
	// worker can take runs. Its health server answers readiness from it.
	ready atomic.Bool
	// beforeExecute and afterAdmit, when set, run between a run's
	// registration and its move into execution, and between that move and
	// the executor. Tests set them.
	beforeExecute func()
	afterAdmit    func(context.Context)
}

type runningTaskState struct {
	task                 *coordinatorv1.RunningTask
	owner                serviceregistry.HostInfo
	lastOwnerHeartbeatAt time.Time
	// stop ends the run's context with a cause.
	stop context.CancelCauseFunc
}

// TaskHandler defines the interface for executing tasks.
type TaskHandler interface {
	Handle(ctx context.Context, task *coordinatorv1.Task) error
}

var errTaskClaimRejectedBeforeExecution = errors.New("task claim rejected before execution")

// errWorkerRemoved is the error Start and Stop return once a coordinator
// refused the worker's certificate as revoked, for a worker whose client came
// from no membership. A membership's failure matches it too.
var errWorkerRemoved = errors.New("this worker was removed from the coordinator")

const (
	ownerRunHeartbeatCallTimeout = 10 * time.Second
	ownerHeartbeatTimeout        = dagrun.DefaultStaleLeaseThreshold
)

// Reasons a worker cancels a running task.
const (
	cancelByCoordinator  = "coordinator directive"
	cancelByOwnerTimeout = "owner coordinator unreachable"
)

// Machine samples the resources of the machine a worker runs on, or of its
// container when that has limits.
type Machine interface {
	// Since returns the latest sample with CPU use averaged, and its peak
	// taken, over the samples after since; false before a sample.
	Since(since time.Time) (resource.Sample, bool)
}

// machineCPUWindow is how far back a heartbeat averages the machine's CPU
// use.
const machineCPUWindow = time.Minute

// sandboxRecheckInterval is the time between the checks of a host that could
// not start a sandbox.
const sandboxRecheckInterval = time.Minute

// SetHandler sets a custom task executor for testing or custom execution logic
func (w *Worker) SetHandler(executor TaskHandler) {
	w.handler = executor
}

// SetHealthServer makes the worker serve its health check on server, such
// as one already started, which reports the worker ready once a heartbeat
// reaches a coordinator. Call it before Start.
func (w *Worker) SetHealthServer(server *healthcheck.Server) {
	server.SetReadyFunc(w.ready.Load)
	w.healthServer = server
}

// SetMachine makes heartbeats carry the latest sample of the worker's
// machine. Call it before Start.
func (w *Worker) SetMachine(machine Machine) {
	w.machine = machine
}

// SetSandboxCheck makes the worker run sandboxed steps once check, which
// returns what the host lacks to start a sandbox, passes. Call it before
// Start.
func (w *Worker) SetSandboxCheck(check func() error) {
	w.sandboxCheck = check
}

// SetAfterTaskAckHook installs a hook that runs after a task claim has been
// acknowledged but before the worker registers or executes the task. Returning
// true abandons execution for that claimed task. This is intended for tests.
func (w *Worker) SetAfterTaskAckHook(hook func(context.Context, *coordinatorv1.Task) bool) {
	w.pollersMu.Lock()
	defer w.pollersMu.Unlock()
	w.afterTaskAckHook = hook
}

// NewWorker creates a new worker instance. With membership, the one whose
// Connect returned coordinatorClient, the worker stops as removed once a
// coordinator refuses that client's certificate as revoked, on any call, and
// Start and Stop then return the removed worker's failure. Without one, nil,
// the worker runs as before Spec 108.
func NewWorker(
	workerID string,
	maxActiveRuns int,
	coordinatorClient coordinator.Client,
	labels map[string]string,
	cfg *config.Config,
	membership *Membership,
) *Worker {
	host, err := os.Hostname()
	if err != nil {
		host = ""
	}
	// Generate default worker ID if not provided
	if workerID == "" {
		workerID = fmt.Sprintf("%s@%d", cmp.Or(host, "unknown"), os.Getpid())
	}

	healthPort := 0
	openCodeConfig := config.OpenCodeConfig{Executable: "opencode"}
	if cfg != nil {
		healthPort = cfg.Worker.HealthPort
		openCodeConfig = cfg.OpenCode
	}
	labels, labelErr := workerLabels(labels)

	w := &Worker{
		id:             workerID,
		maxActiveRuns:  maxActiveRuns,
		coordinatorCli: coordinatorClient,
		labels:         labels,
		labelErr:       labelErr,
		cfg:            cfg,
		host:           host,
		runningTasks:   make(map[string]*runningTaskState),
		pollerTasks:    make(map[string]string),
		cancelFuncs:    make(map[string]context.CancelFunc),
		runSignals:     make(map[string]*runSignal),
		removed:        make(chan struct{}),
		healthServer:   healthcheck.NewServer("worker", healthPort),
		openCodeHost:   opencodehost.New(context.Background(), openCodeConfig),
		sandboxRecheck: sandboxRecheckInterval,
	}
	w.sandboxes, w.enableSandboxes = context.WithCancel(context.Background())
	w.healthServer.SetReadyFunc(w.ready.Load)
	if cfg != nil && cfg.Worker.ShareScreen {
		w.screen = &screenSharer{workerID: workerID, open: desktop.OpenViewer, send: coordinatorClient.SendScreenTo}
	}
	w.removal, w.cancelRemoval = context.WithCancel(context.Background())
	if membership != nil {
		w.removalExit = membership.removed
		membership.bindWorker(w.publishRemoval)
	}
	return w
}

// checkSandboxes reports whether the host can start a sandbox, and lets the
// worker take sandboxed steps when it can. A check reads the sandbox
// programs, and on Linux starts runsc, so no poll or heartbeat runs it. A
// host that cannot is no fault of a worker whose DAGs use no sandbox, so it
// logs one line of information that points to "dagu sandbox check". The
// error of the check, with the commands that fix it, goes to debug: that
// command runs in another process, which can pass where the worker fails,
// as under a service manager that forbids user namespaces.
func (w *Worker) checkSandboxes(ctx context.Context) bool {
	if err := w.sandboxCheck(); err != nil {
		logger.Info(ctx, `The host of this worker cannot run sandboxes, so the worker takes only DAG runs without sandboxed steps; "dagu sandbox check" on this host tells what it lacks`,
			tag.WorkerID(w.id))
		logger.Debug(ctx, "The sandbox check of this worker failed",
			tag.WorkerID(w.id), tag.Error(err))
		return false
	}
	w.enableSandboxes()
	return true
}

// recheckSandboxes checks the host again every sandboxRecheck until a check
// passes or ctx ends, so that a host repaired while the worker runs takes
// sandboxed steps without a restart.
func (w *Worker) recheckSandboxes(ctx context.Context) {
	ticker := time.NewTicker(w.sandboxRecheck)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if w.sandboxCheck() == nil {
			w.enableSandboxes()
			logger.Info(ctx, "The host of this worker can start a sandbox now, so the worker takes DAG runs with sandboxed steps",
				tag.WorkerID(w.id))
			return
		}
	}
}

// Start begins the worker's operation, launching multiple polling goroutines.
// It returns nil at once when Stop was called before.
func (w *Worker) Start(ctx context.Context) (err error) {
	if w.labelErr != nil {
		return w.labelErr
	}
	logger.Info(ctx, "Starting worker",
		tag.WorkerID(w.id),
		tag.MaxConcurrency(w.maxActiveRuns))

	if w.handler == nil {
		return fmt.Errorf("worker task handler is not configured")
	}
	recheckSandboxes := w.sandboxCheck != nil && !w.checkSandboxes(ctx)

	w.startMu.Lock()
	started := sync.OnceFunc(w.startMu.Unlock)
	defer started()
	if w.stopped {
		return nil
	}

	// Create an internal context that can be cancelled by Stop()
	// This context is cancelled when either the parent context is done OR Stop() is called
	internalCtx, cancel := context.WithCancel(ctx)
	internalCtx = opencodehost.WithHost(internalCtx, w.openCodeHost)
	if w.cfg != nil {
		// Each run executes with the configuration of the worker, also when
		// the caller's context carries none, as an embedded worker's.
		internalCtx = config.WithConfig(internalCtx, w.cfg)
	}
	w.stopCancel = cancel
	w.stopDone = make(chan struct{})
	// Stop() ends polling first so that running tasks can finish before
	// internalCtx is canceled.
	pollingStopped, stopPolling := context.WithCancel(context.Background())
	w.stopPolling = stopPolling
	w.runsCtx = internalCtx
	w.pollersDone = make(chan struct{})

	if w.cfg != nil {
		w.poolManager = sql.NewGlobalPoolManager(sql.GlobalPoolConfig{
			MaxOpenConns:    w.cfg.Worker.PostgresPool.MaxOpenConns,
			MaxIdleConns:    w.cfg.Worker.PostgresPool.MaxIdleConns,
			ConnMaxLifetime: time.Duration(w.cfg.Worker.PostgresPool.ConnMaxLifetime) * time.Second,
			ConnMaxIdleTime: time.Duration(w.cfg.Worker.PostgresPool.ConnMaxIdleTime) * time.Second,
		})
		internalCtx = sql.WithPoolManager(internalCtx, w.poolManager)
		logger.Info(ctx, "Global PostgreSQL pool manager initialized",
			tag.WorkerID(w.id),
			slog.Int("maxOpenConns", w.cfg.Worker.PostgresPool.MaxOpenConns),
			slog.Int("maxIdleConns", w.cfg.Worker.PostgresPool.MaxIdleConns))
	}

	defer func() {
		// stopRemoved has released these for a removal.
		if err == nil || errors.Is(err, errWorkerRemoved) {
			return
		}

		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()

		if w.healthServer != nil {
			_ = w.healthServer.Stop(cleanupCtx)
		}
		if hostErr := w.openCodeHost.Close(cleanupCtx); hostErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to stop OpenCode host: %w", hostErr))
		}
		if w.poolManager != nil {
			_ = w.poolManager.Close()
			w.poolManager = nil
		}
	}()

	if w.healthServer != nil {
		if err := w.healthServer.Start(ctx); err != nil {
			return fmt.Errorf("failed to start worker health check server: %w", err)
		}
	}

	pollCtx, cancelPoll := context.WithCancel(internalCtx)
	context.AfterFunc(pollingStopped, cancelPoll)
	w.pollersMu.Lock()
	w.cancelPoll = cancelPoll
	w.pollersMu.Unlock()

	// Create a wait group to track all polling goroutines
	var wg sync.WaitGroup
	var pollers sync.WaitGroup

	// Launch polling goroutines
	for i := 0; i < w.maxActiveRuns; i++ {
		pollers.Add(1)
		go func(pollerIndex int) {
			defer pollers.Done()
			// Create a wrapper task handler that tracks task state
			wrappedHandler := &trackingHandler{
				worker:      w,
				pollerIndex: pollerIndex,
				handler:     w.handler,
			}
			poller := NewPoller(w.id, w.coordinatorCli, wrappedHandler, pollerIndex, w.labels)
			poller.removal = w.removal
			poller.sandboxes = w.sandboxes
			poller.Run(pollCtx)
		}(i)
	}
	wg.Go(func() {
		pollers.Wait()
		cancelPoll()
		close(w.pollersDone)
	})

	// Start heartbeat goroutine
	wg.Go(func() {
		w.sendHeartbeats(internalCtx)
	})
	wg.Go(func() {
		w.sendRunHeartbeats(internalCtx)
	})
	wg.Go(func() {
		w.cleanupAgentSessions(pollCtx)
	})
	if recheckSandboxes {
		wg.Go(func() {
			w.recheckSandboxes(internalCtx)
		})
	}
	if w.sandboxCalls != nil {
		// The worker answers as long as its heartbeats report its host:
		// while Stop waits for the runs too.
		w.sandboxCalls.start(internalCtx)
		wg.Go(func() {
			<-internalCtx.Done()
			w.sandboxCalls.stop()
		})
	}
	// Wait for all goroutines to complete, then signal done
	go func() {
		wg.Wait()
		close(w.stopDone)
	}()
	started()

	// Block until all goroutines complete, or until a coordinator refuses
	// the worker's certificate as revoked.
	select {
	case <-w.stopDone:
		// A removal that a stop overtook still ends Start as a removal.
		if w.isRemoved() {
			return w.removedError(ctx)
		}
		return nil
	case <-w.removed:
	}
	w.stopRemoved(ctx)
	return w.removedError(ctx)
}

// workerLabels applies the label rules to the configured labels and adds the
// built-in platform labels. The error names every label that breaks the
// rules.
func workerLabels(configured map[string]string) (map[string]string, error) {
	labels, err := ir.WorkerLabels(configured)
	if err != nil {
		return nil, err
	}
	for _, platform := range []struct {
		key   string
		value string
	}{
		{key: "os", value: runtime.GOOS},
		{key: "arch", value: runtime.GOARCH},
	} {
		if configuredValue, ok := labels[platform.key]; ok && configuredValue != platform.value {
			return nil, fmt.Errorf(
				"worker label %q conflicts with built-in platform value %q",
				platform.key,
				platform.value,
			)
		}
		labels[platform.key] = platform.value
	}
	return labels, nil
}

func (w *Worker) cleanupAgentSessions(ctx context.Context) {
	client, ok := w.coordinatorCli.(coordinator.AgentSessionCleanupClient)
	if !ok {
		return
	}
	for {
		claimCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		resp, err := client.ClaimAgentSessionCleanup(claimCtx, &coordinatorv1.ClaimAgentSessionCleanupRequest{WorkerId: w.id})
		cancel()
		if err != nil {
			logger.Debug(ctx, "Failed to claim agent session cleanup", tag.WorkerID(w.id), tag.Error(err))
			if !waitForAgentSessionCleanup(ctx, 30*time.Second) {
				return
			}
			continue
		}
		if resp == nil || !resp.Found {
			if !waitForAgentSessionCleanup(ctx, 5*time.Second) {
				return
			}
			continue
		}

		var cleanupErr error
		if resp.Provider != "opencode" {
			cleanupErr = fmt.Errorf("unsupported managed agent provider %q", resp.Provider)
		} else {
			hostConfig, hostErr := w.openCodeHost.Ensure()
			if hostErr != nil {
				cleanupErr = hostErr
			} else {
				cleanupErr = opencodehost.DeleteSession(ctx, hostConfig, resp.Directory, resp.SessionId)
			}
		}

		message := ""
		if cleanupErr != nil {
			message = cleanupErrorMessage(cleanupErr)
		}
		owner := serviceregistry.HostInfo{
			ID: resp.OwnerCoordinatorId, Host: resp.OwnerCoordinatorHost, Port: int(resp.OwnerCoordinatorPort),
		}
		completeCtx, completeCancel := context.WithTimeout(ctx, 15*time.Second)
		_, completeErr := client.CompleteAgentSessionCleanupTo(completeCtx, owner, &coordinatorv1.CompleteAgentSessionCleanupRequest{
			WorkerId: w.id, JobId: resp.JobId, ClaimToken: resp.ClaimToken, Error: message, Namespace: resp.Namespace,
		})
		completeCancel()
		if completeErr != nil {
			logger.Warn(ctx, "Failed to update agent session cleanup claim", tag.WorkerID(w.id), tag.Error(completeErr))
			continue
		}
		if cleanupErr != nil {
			logger.Warn(ctx, "Agent session cleanup failed", tag.WorkerID(w.id), tag.Error(cleanupErr))
			continue
		}
		logger.Info(ctx, "Removed retained agent session",
			tag.WorkerID(w.id), slog.String("provider", resp.Provider), slog.String("session-id", resp.SessionId))
	}
}

func waitForAgentSessionCleanup(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func cleanupErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	return stringutil.TruncUTF8Bytes(err.Error(), 1024)
}

const (
	// stopCanceledRunsTimeout bounds the wait for canceled runs to exit and
	// report their final status once the Stop context is done.
	stopCanceledRunsTimeout = 10 * time.Second
	// stopCleanupTimeout bounds closing the coordinator client, health server
	// and OpenCode host once the Stop context is done.
	stopCleanupTimeout = 5 * time.Second
)

// Stop gracefully shuts down the worker. It stops polling, waits up to
// signal_handling.drain_timeout for running tasks to finish, then sends
// SIGTERM to those left and waits until they finish their cleanup window and
// lifecycle handlers, or until ctx is done. Without a deadline on ctx, Stop can wait
// indefinitely for a task that does not exit. When ctx is done first, Stop
// cancels the remaining tasks, waits up to stopCanceledRunsTimeout for them to
// exit, then up to stopCleanupTimeout to release its resources.
func (w *Worker) Stop(ctx context.Context) error {
	var err error
	w.stopOnce.Do(func() {
		logger.Info(ctx, "Worker stopping", tag.WorkerID(w.id))
		w.startMu.Lock()
		w.stopped = true
		w.startMu.Unlock()

		// Stop polling, then ask running tasks to stop the way a local run
		// handles SIGTERM. Their contexts stay live so cleanup, lifecycle
		// handlers and the final status report can run.
		if w.stopPolling != nil {
			w.stopPolling()
		}
		// A removal during the waits stops the runs at once instead.
		if !w.drain(ctx) {
			w.signalRunningTasks(syscall.SIGTERM)
		}
		if w.pollersDone != nil && !w.isRemoved() {
			select {
			case <-w.pollersDone:
			case <-w.removed:
			case <-ctx.Done():
				logger.Warn(ctx, "Worker stop timed out waiting for running tasks",
					tag.WorkerID(w.id))
			}
		}
		if w.isRemoved() {
			w.haltRemoved(ctx)
			return
		}
		err = w.halt(ctx)
	})
	// A removal decides how the worker ends, whatever stopped it.
	if w.isRemoved() {
		return w.removedError(ctx)
	}
	return err
}

// stopRemoved stops the worker once a coordinator refused its certificate
// as revoked.
func (w *Worker) stopRemoved(ctx context.Context) {
	w.stopOnce.Do(func() {
		if w.stopPolling != nil {
			w.stopPolling()
		}
		w.haltRemoved(ctx)
	})
}

// haltRemoved stops a removed worker and releases what it holds, once
// publishRemoval stopped its runs.
func (w *Worker) haltRemoved(ctx context.Context) {
	w.publishRemoval()
	// A done context bounds the waits.
	done, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cancel()
	if err := w.halt(done); err != nil {
		logger.Warn(ctx, "Worker stop failed", tag.WorkerID(w.id), tag.Error(err))
	}
}

// logContext is the context the worker logs with outside a call: the one
// of its runs once it started.
func (w *Worker) logContext() context.Context {
	if w.runsCtx != nil {
		return w.runsCtx
	}
	return context.Background()
}

// isRemoved reports whether a coordinator refused the worker's certificate
// as revoked.
func (w *Worker) isRemoved() bool {
	select {
	case <-w.removed:
		return true
	default:
		return false
	}
}

// removedError returns the failure a removed worker exits with: the
// membership's, which handles the removal, or errWorkerRemoved without one.
func (w *Worker) removedError(ctx context.Context) error {
	if w.removalExit != nil {
		return w.removalExit(ctx)
	}
	return errWorkerRemoved
}

// logRemovedRun logs a run that the worker stops since it was removed.
func logRemovedRun(ctx context.Context, task *coordinatorv1.RunningTask) {
	logger.Warn(ctx, "Stopping run: this worker was removed from the coordinator",
		tag.DAG(task.DagName),
		tag.RunID(task.DagRunId),
		tag.AttemptKey(task.AttemptKey))
}

// publishRemoval records, the moment a refusal as revoked arrives, that the
// worker was removed, which ends Start, and stops what may no longer run:
// under the lock that admission takes, it ends the context of each
// registered run, with the removal as its cause, and cancels the claim
// acknowledgments under way. Its runs can no longer report to a
// coordinator, so each is logged. The coordinator ends them as it does when
// a worker stops sending heartbeats.
func (w *Worker) publishRemoval() {
	w.pollersMu.Lock()
	if w.isRemoved() {
		w.pollersMu.Unlock()
		return
	}
	// The runs stop first, then the polls and their acknowledgments, then
	// the removal is published, all before anything that could wait, such
	// as a log line.
	stopped := make([]*coordinatorv1.RunningTask, 0, len(w.runningTasks))
	for _, state := range w.runningTasks {
		if state == nil {
			continue
		}
		if state.stop != nil {
			state.stop(errWorkerRemoved)
		}
		if state.task != nil {
			stopped = append(stopped, state.task)
		}
	}
	if w.cancelPoll != nil {
		w.cancelPoll()
	}
	w.cancelRemoval()
	close(w.removed)
	w.pollersMu.Unlock()
	for _, task := range stopped {
		logRemovedRun(w.logContext(), task)
	}
}

// halt cancels the running tasks, waits for the worker's goroutines, and
// releases its resources.
func (w *Worker) halt(ctx context.Context) error {
	var err error
	// Cancel the internal context to signal all goroutines to stop
	if w.stopCancel != nil {
		w.stopCancel()
	}

	// An expired ctx would fail the remaining steps at once, and the
	// canceled tasks still need time to report their final status.
	var cancelWait context.CancelFunc
	ctx, cancelWait = liveStopContext(ctx, stopCanceledRunsTimeout)
	defer cancelWait()

	// Wait for all goroutines to complete (with timeout from ctx)
	if w.stopDone != nil {
		select {
		case <-w.stopDone:
			// All goroutines have stopped
		case <-ctx.Done():
			logger.Warn(ctx, "Worker stop timed out waiting for goroutines",
				tag.WorkerID(w.id))
		}
	}

	var cancelCleanup context.CancelFunc
	ctx, cancelCleanup = liveStopContext(ctx, stopCleanupTimeout)
	defer cancelCleanup()

	// Close the global PostgreSQL pool manager if initialized
	if w.poolManager != nil {
		if poolErr := w.poolManager.Close(); poolErr != nil {
			logger.Error(ctx, "Failed to close PostgreSQL pool manager",
				tag.WorkerID(w.id),
				tag.Error(poolErr))
			if err == nil {
				err = fmt.Errorf("failed to close PostgreSQL pool manager: %w", poolErr)
			}
		} else {
			logger.Info(ctx, "PostgreSQL pool manager closed", tag.WorkerID(w.id))
		}
	}

	// Cleanup coordinator client connections
	if cleanupErr := w.coordinatorCli.Cleanup(ctx); cleanupErr != nil {
		if err == nil {
			err = fmt.Errorf("failed to cleanup coordinator client: %w", cleanupErr)
		}
	}

	if w.healthServer != nil {
		if stopErr := w.healthServer.Stop(ctx); stopErr != nil && err == nil {
			err = fmt.Errorf("failed to stop worker health check server: %w", stopErr)
		}
	}
	if hostErr := w.openCodeHost.Close(ctx); hostErr != nil && err == nil {
		err = fmt.Errorf("failed to stop OpenCode host: %w", hostErr)
	}
	return err
}

// drain waits up to signal_handling.drain_timeout, or until ctx is done, for
// the running tasks to finish without a signal. It reports whether a removal
// ended the wait.
func (w *Worker) drain(ctx context.Context) bool {
	if w.cfg == nil || w.cfg.SignalHandling.DrainTimeout <= 0 || w.pollersDone == nil {
		return w.isRemoved()
	}
	select {
	case <-w.pollersDone:
		return w.isRemoved()
	default:
	}
	timeout := w.cfg.SignalHandling.DrainTimeout
	logger.Info(ctx, "Worker waiting for running tasks to finish",
		tag.WorkerID(w.id),
		slog.Duration("timeout", timeout),
	)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-w.pollersDone:
		logger.Info(ctx, "Worker tasks finished", tag.WorkerID(w.id))
	case <-timer.C:
		logger.Warn(ctx, "Worker tasks still running after the drain timeout", tag.WorkerID(w.id))
	case <-w.removed:
	case <-ctx.Done():
	}
	return w.isRemoved()
}

// liveStopContext returns ctx while it is live. Once ctx is done, it returns a
// context that keeps ctx's values and expires after timeout.
func liveStopContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx.Err() == nil {
		return ctx, func() {}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

// WaitReady blocks until the worker appears in coordinator registration.
func (w *Worker) WaitReady(ctx context.Context) error {
	if w == nil {
		return fmt.Errorf("worker is not initialized")
	}
	if w.coordinatorCli == nil {
		return fmt.Errorf("worker coordinator client is not configured")
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		workers, err := w.coordinatorCli.GetWorkers(ctx)
		if err == nil {
			for _, item := range workers {
				if item != nil && item.WorkerId == w.id {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for worker %q registration: %w", w.id, ctx.Err())
		case <-ticker.C:
		}
	}
}

// trackingHandler wraps a TaskHandler to track running task state
type trackingHandler struct {
	worker      *Worker
	pollerIndex int
	handler     TaskHandler
}

func (w *Worker) shouldAbandonTaskAfterAck(ctx context.Context, task *coordinatorv1.Task) bool {
	w.pollersMu.Lock()
	hook := w.afterTaskAckHook
	w.pollersMu.Unlock()

	return hook != nil && hook(ctx, task)
}

// Handle tracks task state and delegates to the inner executor
func (t *trackingHandler) Handle(ctx context.Context, task *coordinatorv1.Task) error {
	if t.worker.shouldAbandonTaskAfterAck(ctx, task) {
		logger.Warn(ctx, "Abandoning claimed task before execution",
			tag.WorkerID(t.worker.id),
			tag.RunID(task.DagRunId))
		if err := ctx.Err(); err != nil {
			return err
		}
		return context.Canceled
	}

	pollerID := fmt.Sprintf("poller-%d", t.pollerIndex)
	attemptKey := task.AttemptKey
	if attemptKey == "" {
		attemptKey = fmt.Sprintf("%s:%s", task.DagRunId, pollerID)
	}
	owner, err := taskOwner(task)
	if err != nil {
		return err
	}

	// Create a cancellable context for this task. It outlives the poll
	// context so a graceful stop can finish; Stop cancels it through runsCtx.
	taskCtx, stop := context.WithCancelCause(context.WithoutCancel(ctx))
	cancel := func() { stop(nil) }
	defer cancel()
	// A stop of the run lets its handlers go on. A removal of the worker, and
	// its exit, end them too, also after such a stop.
	handlersCtx, endHandlers := context.WithCancel(context.Background())
	defer endHandlers()
	taskCtx = rtagent.WithEndHandlers(taskCtx, handlersCtx)
	if t.worker.runsCtx != nil {
		defer context.AfterFunc(t.worker.runsCtx, func() {
			endHandlers()
			cancel()
		})()
	}
	signal := &runSignal{}
	taskCtx = context.WithValue(taskCtx, runSignalKey{}, signal)

	runningTask := &coordinatorv1.RunningTask{
		DagRunId:         task.DagRunId,
		DagName:          task.Target,
		StartedAt:        time.Now().Unix(),
		RootDagRunName:   task.RootDagRunName,
		RootDagRunId:     task.RootDagRunId,
		ParentDagRunName: task.ParentDagRunName,
		ParentDagRunId:   task.ParentDagRunId,
		AttemptKey:       attemptKey,
		Namespace:        task.GetNamespace(),
	}

	if task.AttemptKey != "" && owner.Host != "" {
		cancelled, heartbeatErr := t.worker.validateClaimedTask(taskCtx, owner, runningTask)
		if heartbeatErr != nil {
			logger.Warn(taskCtx, "Failed to validate claimed task with owner coordinator before execution",
				tag.WorkerID(t.worker.id),
				tag.RunID(task.DagRunId),
				tag.AttemptKey(attemptKey),
				tag.Error(heartbeatErr),
			)
		} else if cancelled {
			logger.Warn(taskCtx, "Owner coordinator rejected claimed task before execution",
				tag.WorkerID(t.worker.id),
				tag.RunID(task.DagRunId),
				tag.AttemptKey(attemptKey),
			)
			return errTaskClaimRejectedBeforeExecution
		}
	}

	// Register the task only after preflight validation has accepted it or
	// failed softly. This keeps rejected claims from consuming worker capacity.
	t.worker.pollersMu.Lock()
	// A removal stops the runs that registered before it, and no run
	// reaches the executor after it, also one whose preflight it canceled.
	if t.worker.isRemoved() {
		t.worker.pollersMu.Unlock()
		logRemovedRun(taskCtx, runningTask)
		return errWorkerRemoved
	}
	t.worker.runningTasks[attemptKey] = &runningTaskState{
		task:                 runningTask,
		owner:                owner,
		lastOwnerHeartbeatAt: time.Now().UTC(),
		stop: func(cause error) {
			endHandlers()
			stop(cause)
		},
	}
	t.worker.pollerTasks[pollerID] = attemptKey
	t.worker.cancelFuncs[attemptKey] = cancel
	t.worker.runSignals[attemptKey] = signal
	stopping := t.worker.stopping
	t.worker.pollersMu.Unlock()
	defer func() {
		t.worker.pollersMu.Lock()
		delete(t.worker.runningTasks, attemptKey)
		delete(t.worker.pollerTasks, pollerID)
		delete(t.worker.cancelFuncs, attemptKey)
		delete(t.worker.runSignals, attemptKey)
		t.worker.pollersMu.Unlock()
	}()
	if stopping {
		signal.send(taskCtx, syscall.SIGTERM)
	}
	if t.worker.beforeExecute != nil {
		t.worker.beforeExecute()
	}
	// The move into execution and a removal's stop of the registered runs
	// take the same lock. A run the removal finds first never starts. A run
	// that moved first is one the removal stops: it ends the run's context
	// under that lock, so the run enters the executor stopped if it has not
	// entered yet.
	t.worker.pollersMu.Lock()
	removed := t.worker.isRemoved()
	t.worker.pollersMu.Unlock()
	if removed {
		// The removal logged the run, which was registered by then.
		return errWorkerRemoved
	}
	if t.worker.afterAdmit != nil {
		t.worker.afterAdmit(taskCtx)
	}

	// Execute the task with cancellable context
	return t.handler.Handle(taskCtx, task)
}

func (w *Worker) validateClaimedTask(ctx context.Context, owner serviceregistry.HostInfo, task *coordinatorv1.RunningTask) (bool, error) {
	if task == nil || task.AttemptKey == "" || owner.Host == "" {
		return false, nil
	}

	callCtx, cancel := context.WithTimeout(ctx, ownerRunHeartbeatCallTimeout)
	resp, err := w.coordinatorCli.RunHeartbeatTo(callCtx, owner, w.runHeartbeat(owner, []*coordinatorv1.RunningTask{task}))
	cancel()
	if err != nil {
		return false, err
	}
	if resp == nil || len(resp.CancelledRuns) == 0 {
		return false, nil
	}

	for _, cancelled := range resp.CancelledRuns {
		if cancelled != nil && cancelled.AttemptKey == task.AttemptKey {
			return true, nil
		}
	}
	return false, nil
}

func (w *Worker) runHeartbeat(owner serviceregistry.HostInfo, tasks []*coordinatorv1.RunningTask) *coordinatorv1.RunHeartbeatRequest {
	return &coordinatorv1.RunHeartbeatRequest{
		WorkerId:           w.id,
		OwnerCoordinatorId: owner.ID,
		RunningTasks:       tasks,
		CommandOps:         dagrun.WorkerCommandOps(),
	}
}

// sendHeartbeats sends periodic heartbeats to the coordinator
func (w *Worker) sendHeartbeats(ctx context.Context) {
	basePolicy := backoff.NewExponentialBackoffPolicy(1 * time.Second)
	basePolicy.BackoffFactor = 1.5
	basePolicy.MaxInterval = 15 * time.Second
	basePolicy.MaxRetries = 0 // unlimited retries
	retryPolicy := backoff.WithJitter(basePolicy, backoff.Jitter)
	retrier := backoff.NewRetrier(retryPolicy)

	const healthyInterval = 1 * time.Second

	waitWithContext := func(ctx context.Context, d time.Duration) bool {
		if d <= 0 {
			return ctx.Err() == nil
		}
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}

	nextDelay := time.Duration(0)

	for {
		if !waitWithContext(ctx, nextDelay) {
			return
		}

		if err := w.sendHeartbeat(ctx); err != nil {
			nextInterval, nextErr := retrier.Next(err)
			if nextErr != nil {
				logger.Error(ctx, "Failed to compute heartbeat backoff interval",
					tag.WorkerID(w.id),
					tag.Error(err))
				nextInterval = healthyInterval
			} else {
				logger.Warn(ctx, "Heartbeat send failed; will retry with backoff",
					tag.WorkerID(w.id),
					tag.Error(err),
					tag.Interval(nextInterval))
			}

			nextDelay = nextInterval
			continue
		}

		// Successful heartbeat; reset backoff and schedule healthy interval
		w.ready.Store(true)
		retrier.Reset()
		nextDelay = healthyInterval
	}
}

func (w *Worker) sendRunHeartbeats(ctx context.Context) {
	const interval = 1 * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.sendOwnerRunHeartbeats(ctx)
		}
	}
}

func (w *Worker) sendOwnerRunHeartbeats(ctx context.Context) {
	type ownerGroup struct {
		owner serviceregistry.HostInfo
		tasks []*coordinatorv1.RunningTask
	}

	w.pollersMu.Lock()
	groups := make(map[string]*ownerGroup)
	lastSeen := make(map[string]time.Time, len(w.runningTasks))
	for attemptKey, state := range w.runningTasks {
		if state == nil || state.task == nil || state.owner.Host == "" {
			continue
		}
		key := fmt.Sprintf("%s|%d", state.owner.Host, state.owner.Port)
		group := groups[key]
		if group == nil {
			group = &ownerGroup{owner: state.owner}
			groups[key] = group
		}
		group.tasks = append(group.tasks, state.task)
		lastSeen[attemptKey] = state.lastOwnerHeartbeatAt
	}
	w.pollersMu.Unlock()

	for _, group := range groups {
		callCtx, cancel := context.WithTimeout(ctx, ownerRunHeartbeatCallTimeout)
		resp, err := w.coordinatorCli.RunHeartbeatTo(callCtx, group.owner, w.runHeartbeat(group.owner, group.tasks))
		cancel()

		if err != nil {
			w.cancelTasksForOwnerTimeout(ctx, group.owner, group.tasks, lastSeen)
			continue
		}

		w.markOwnerHeartbeatSuccess(group.tasks, time.Now().UTC())
		if resp != nil && len(resp.CancelledRuns) > 0 {
			w.processCancellations(ctx, resp.CancelledRuns, cancelByCoordinator)
		}
		w.passCommands(ctx, resp.GetCommands())
	}
}

func (w *Worker) markOwnerHeartbeatSuccess(tasks []*coordinatorv1.RunningTask, observedAt time.Time) {
	w.pollersMu.Lock()
	defer w.pollersMu.Unlock()

	for _, task := range tasks {
		if task == nil {
			continue
		}
		if state, ok := w.runningTasks[task.AttemptKey]; ok && state != nil {
			state.lastOwnerHeartbeatAt = observedAt
		}
	}
}

func (w *Worker) cancelTasksForOwnerTimeout(ctx context.Context, owner serviceregistry.HostInfo, tasks []*coordinatorv1.RunningTask, lastSeen map[string]time.Time) {
	now := time.Now().UTC()
	var timedOut []*coordinatorv1.CancelledRun
	for _, task := range tasks {
		if task == nil {
			continue
		}
		if now.Sub(lastSeen[task.AttemptKey]) <= ownerHeartbeatTimeout {
			continue
		}
		logger.Warn(ctx, "Owner coordinator unreachable; cancelling distributed run",
			tag.WorkerID(w.id),
			tag.AttemptKey(task.AttemptKey),
			slog.String("owner-id", owner.ID),
			tag.Host(owner.Host),
			tag.Port(owner.Port),
		)
		timedOut = append(timedOut, &coordinatorv1.CancelledRun{AttemptKey: task.AttemptKey})
	}
	if len(timedOut) > 0 {
		w.processCancellations(ctx, timedOut, cancelByOwnerTimeout)
	}
}

// sendHeartbeat sends a single heartbeat to the coordinator
func (w *Worker) sendHeartbeat(ctx context.Context) error {
	w.pollersMu.Lock()

	// Calculate stats
	busyCount := len(w.runningTasks)
	runningTasks := make([]*coordinatorv1.RunningTask, 0, busyCount)
	for _, task := range w.runningTasks {
		runningTasks = append(runningTasks, task.task)
	}

	w.pollersMu.Unlock()

	// Safely convert to int32, capping at max int32 if needed
	totalPollers := int32(min(w.maxActiveRuns, math.MaxInt32)) //nolint:gosec
	busyCount32 := int32(min(busyCount, math.MaxInt32))        //nolint:gosec

	req := &coordinatorv1.HeartbeatRequest{
		WorkerId: w.id,
		Labels:   w.labels,
		Stats: &coordinatorv1.WorkerStats{
			TotalPollers: totalPollers,
			BusyPollers:  busyCount32,
			RunningTasks: runningTasks,
		},
		Host:    w.host,
		Machine: convert.MachineSampleToProto(w.machineSample()),
		Version: config.Version,
		// The remote task handler asks the coordinator for connection
		// tokens, so the worker may run a DAG that declares connections.
		ConnectionTokens:    true,
		ConnectionConsumers: connectionConsumers(w.sandboxes.Err() != nil),
		Environment:         coordinator.ProcessEnvironment(),
		// The worker runs the tasks of every namespace, and takes tasks
		// only from coordinators that serve every namespace.
		Namespaces:   true,
		SharesScreen: w.screen != nil,
	}
	if w.sandboxCalls != nil {
		req.SandboxHost = w.sandboxCalls.hostReport(w.sandboxes.Err() != nil)
	}

	resp, err := w.coordinatorCli.Heartbeat(ctx, req)
	if err != nil {
		return err
	}

	// Process cancellation directives from the coordinator
	if resp != nil && len(resp.CancelledRuns) > 0 {
		w.processCancellations(ctx, resp.CancelledRuns, cancelByCoordinator)
	}
	if resp != nil && w.screen != nil {
		w.screen.answer(ctx, resp.ScreenWatch)
	}
	if resp != nil && w.sandboxCalls != nil {
		w.sandboxCalls.answer(resp.SandboxCalls)
	}

	return nil
}

// machineSample is the worker's machine as a heartbeat reports it, with CPU
// use over the last machineCPUWindow; nil without a sampler or before its
// first sample.
func (w *Worker) machineSample() *dispatch.MachineSample {
	if w.machine == nil {
		return nil
	}
	sample, ok := w.machine.Since(time.Now().Add(-machineCPUWindow))
	if !ok {
		return nil
	}
	out := &dispatch.MachineSample{
		CPUs:           sample.CPUs,
		CPULimit:       sample.CPULimit,
		CPUPercent:     sample.CPUPercent,
		CPUPeakPercent: sample.CPUPeak,
		Memory:         machineUsageOf(sample.Memory),
		Disk:           machineUsageOf(sample.Disk),
		LogDisk:        machineUsageOf(sample.LogDisk),
	}
	if l := sample.Load; l != nil {
		out.Load = &dispatch.MachineLoad{Load1: l.Load1, Load5: l.Load5, Load15: l.Load15}
	}
	return out
}

func machineUsageOf(u *resource.Usage) *dispatch.MachineUsage {
	if u == nil {
		return nil
	}
	return &dispatch.MachineUsage{UsedPercent: u.UsedPercent, UsedBytes: u.UsedBytes, TotalBytes: u.TotalBytes,
		Limited: u.Limited, InodesUsedPercent: u.InodesUsedPercent}
}

// runSignal forwards a worker shutdown signal, and commands, to the run started
// for a task.
type runSignal struct {
	mu      sync.Mutex
	handler func(context.Context, os.Signal)
	ctx     context.Context
	sig     os.Signal
	// commands takes the commands for the run of the task, and for child runs in its
	// process, by attempt key.
	commands map[string]func([]dagrun.Command)
}

type runSignalKey struct{}

// onShutdownSignal registers handler to receive the worker shutdown signal
// for the task running under ctx. A signal sent earlier is delivered at once.
func onShutdownSignal(ctx context.Context, handler func(context.Context, os.Signal)) {
	s, ok := ctx.Value(runSignalKey{}).(*runSignal)
	if !ok {
		return
	}
	s.mu.Lock()
	s.handler, s.ctx = handler, ctx
	sig := s.sig
	s.mu.Unlock()
	if sig != nil {
		go handler(ctx, sig)
	}
}

// Receive implements rtagent.Commands for the runs of the task running under ctx.
func (remoteCommands) Receive(ctx context.Context, attemptKey string, take func(context.Context, []dagrun.Command)) (stop func()) {
	s, ok := ctx.Value(runSignalKey{}).(*runSignal)
	if !ok {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.commands == nil {
		s.commands = make(map[string]func([]dagrun.Command))
	}
	s.commands[attemptKey] = func(commands []dagrun.Command) { take(ctx, commands) }
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.commands, attemptKey)
	}
}

// commandHandler returns what takes the commands for the attempt of a run in this
// process, or nil when none does.
func (w *Worker) commandHandler(attemptKey string) func([]dagrun.Command) {
	w.pollersMu.Lock()
	defer w.pollersMu.Unlock()
	for _, s := range w.runSignals {
		s.mu.Lock()
		handler := s.commands[attemptKey]
		s.mu.Unlock()
		if handler != nil {
			return handler
		}
	}
	return nil
}

// passCommands hands the commands of a run heartbeat to their runs. It drops one whose
// run is not ready, since the coordinator sends each again until it has the answer.
func (w *Worker) passCommands(ctx context.Context, sent []*coordinatorv1.RunCommand) {
	commands := make(map[string][]dagrun.Command)
	for _, p := range sent {
		cmd, err := convert.ProtoToCommand(p)
		if err != nil {
			logger.Warn(ctx, "Failed to read a command for a DAG run", tag.AttemptKey(p.GetAttemptKey()), tag.Error(err))
			continue
		}
		commands[p.AttemptKey] = append(commands[p.AttemptKey], cmd)
	}
	for attemptKey, commands := range commands {
		if handler := w.commandHandler(attemptKey); handler != nil {
			handler(commands)
		}
	}
}

func (s *runSignal) send(ctx context.Context, sig os.Signal) {
	s.mu.Lock()
	if s.sig != nil {
		s.mu.Unlock()
		return
	}
	s.sig = sig
	handler := s.handler
	if s.ctx != nil {
		ctx = s.ctx
	}
	s.mu.Unlock()
	if handler != nil {
		go handler(ctx, sig)
	}
}

// signalRunningTasks forwards sig to every running task and to tasks that
// register after this call.
func (w *Worker) signalRunningTasks(sig os.Signal) {
	w.pollersMu.Lock()
	defer w.pollersMu.Unlock()
	w.stopping = true
	for _, s := range w.runSignals {
		s.send(context.Background(), sig)
	}
}

// processCancellations cancels the listed tasks for reason.
func (w *Worker) processCancellations(ctx context.Context, cancelledRuns []*coordinatorv1.CancelledRun, reason string) {
	w.pollersMu.Lock()
	defer w.pollersMu.Unlock()

	for _, run := range cancelledRuns {
		if cancelFunc, exists := w.cancelFuncs[run.AttemptKey]; exists {
			logger.Info(ctx, "Cancelling task",
				tag.WorkerID(w.id),
				tag.AttemptKey(run.AttemptKey),
				tag.Reason(reason))
			cancelFunc()
		}
	}
}
