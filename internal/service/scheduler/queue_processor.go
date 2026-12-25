// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/persis"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

const queueAgeWarningThreshold = 2 * time.Minute
const queueProcessMinInterval = 3 * time.Second

// leaseReleaseMinInterval is the least time between queue passes that the
// release of a distributed run's lease wakes. Each pass reads the leases of
// every active queue, so a burst of releases shares one pass.
const leaseReleaseMinInterval = time.Second

const queueProcessFallbackInterval = 30 * time.Second
const queueScanItemLimit = 100
const queueHeadItemLimit = 1
const maxConcurrentQueueScans = 8
const maxConcurrentDispatchHandoffs = 8

var (
	errProcessorClosed              = errors.New("processor closed")
	errNotStarted                   = errors.New("execution not started")
	errExecutionExitedBeforeStartup = errors.New("execution exited before startup")
	errRunLivenessUnavailable       = errors.New("run liveness unavailable")
)

const suspendedQueueDropReason = "dag schedule suspended before dispatch"

// disabledQueueDropReason is the error of a queued run aborted because its DAG
// set disabled: true before the run started.
const disabledQueueDropReason = "dag disabled before dispatch"

// BackoffConfig holds configuration for exponential backoff retry logic.
type BackoffConfig struct {
	InitialInterval    time.Duration
	MaxInterval        time.Duration
	MaxRetries         int
	StartupGracePeriod time.Duration
}

// DefaultBackoffConfig returns the default backoff configuration.
func DefaultBackoffConfig() BackoffConfig {
	startupGracePeriod := 100 * time.Millisecond
	if runtime.GOOS == "windows" {
		startupGracePeriod = time.Second
	}

	return BackoffConfig{
		InitialInterval:    500 * time.Millisecond,
		MaxInterval:        5 * time.Second,
		MaxRetries:         8,
		StartupGracePeriod: startupGracePeriod,
	}
}

type startupWaitState struct {
	launchedAt time.Time
	execErrCh  <-chan error
	execDone   func() (bool, error)
}

func (s startupWaitState) executionDone() (bool, error) {
	if s.execDone == nil {
		return false, nil
	}
	return s.execDone()
}

type startupExecutionError struct {
	err error
}

func newStartupExecutionError(err error) error {
	if err == nil {
		return nil
	}
	return startupExecutionError{err: err}
}

func (e startupExecutionError) Error() string {
	return e.err.Error()
}

func (e startupExecutionError) Unwrap() error {
	return e.err
}

// QueueProcessor is responsible for processing queued DAG runs.
type QueueProcessor struct {
	queueStore             queuedomain.QueueStore
	dagRunRepository       *persis.DAGRunRepository
	procRepository         queueProcessRepository
	dagRunLeaseStore       dispatch.DAGRunLeaseStore
	dispatchTaskStore      dispatch.DispatchTaskStore
	dispatchAdmissionStore dispatch.DispatchAdmissionStore
	dispatchScope          dispatch.NamespaceScope // Namespace whose queues it serves
	workerHeartbeatStore   dispatch.WorkerHeartbeatStore
	workerStaleAfter       time.Duration
	dagExecutor            *DAGExecutor
	isSuspended            IsSuspendedFunc
	isPaused               IsPausedFunc
	isDisabled             IsDisabledFunc
	queues                 sync.Map // map[string]*queue
	wakeUpCh               chan struct{}
	runEndCh               chan struct{} // wakes a pass the minimum interval does not hold back
	leaseReleaseCh         chan struct{} // wakes a pass held back by leaseReleaseMinInterval only
	hasQueuedWork          atomic.Bool
	dispatchHandoffs       chan struct{}
	quit                   chan struct{}
	wg                     sync.WaitGroup
	stopOnce               sync.Once
	prevTime               time.Time
	lock                   sync.Mutex
	backoffConfig          BackoffConfig
	leaseStaleThreshold    time.Duration
	scanItemLimit          int
	fallbackInterval       time.Duration
	// admission, while closed, leaves every queued run queued.
	admission *intake.Gate
	// sharedElsewhere reports that the supervisor admits the runs of the
	// queues defined in config.yaml, so this processor leaves them alone.
	sharedElsewhere bool
	// server, set on the supervisor's processor, admits the runs of every
	// namespace to the queues defined in config.yaml.
	server *serverAdmission
}

type queue struct {
	maxConcurrency  int
	isGlobal        bool // true if this queue is defined in config (global queue)
	scanCursor      string
	scanGeneration  queueScanGeneration
	scanRetryAt     time.Time
	scanRetryNeeded bool
	generationSet   bool
	parked          bool
	// waitsForWorker reports that the scan holds a run until an eligible
	// worker registers.
	waitsForWorker bool
	inflight       atomic.Int32
	// running counts the queue's runs this processor launched and waits
	// for. Their end always wakes a pass; the end of another run may not.
	running atomic.Int32
	mu      sync.Mutex
}

// parkedWait is what a parked queue scan waits for that changes no queue
// file, so that no event reports it.
type parkedWait struct {
	name  string
	queue *queue
	// generation is the one the scan parked at.
	generation queueScanGeneration
	// worker reports a run held until an eligible worker registers.
	worker bool
	// capacity reports a queue whose capacity could not be read, or a full
	// queue with a slot held by a run whose end may wake no pass: one
	// another process started, or one a worker runs.
	capacity bool
}

type workerEligibilityGeneration struct {
	fingerprint [sha256.Size]byte
	enabled     bool
	available   bool
}

type queueScanGeneration struct {
	queueRevision int64
	workers       workerEligibilityGeneration
	capacity      queueCapacityGeneration
	// units counts the namespace units started, so the supervisor scans
	// again for the runs of a namespace whose unit just started.
	units uint64
}

func (q *queue) getMaxConcurrency() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.maxConcurrency
}

func (q *queue) isGlobalQueue() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.isGlobal
}

func (q *queue) getInflight() int {
	return int(q.inflight.Load())
}

func (q *queue) scanPosition(generation queueScanGeneration, now time.Time) (string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.generationSet || q.scanGeneration != generation {
		q.scanCursor = ""
		q.scanGeneration = generation
		q.scanRetryAt = time.Time{}
		q.scanRetryNeeded = false
		q.generationSet = true
		q.parked = false
	} else if q.parked && !q.scanRetryAt.IsZero() && !now.Before(q.scanRetryAt) {
		q.scanRetryAt = time.Time{}
		q.scanRetryNeeded = false
		q.parked = false
	}
	// Keep a worker wait across pages and unrelated wakes until a fresh scan.
	if !q.parked && q.scanCursor == "" {
		q.waitsForWorker = false
	}
	return q.scanCursor, q.parked
}

func (q *queue) waitForWorker() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waitsForWorker = true
}

// parkedWait returns what the queue's parked scan waits for that no event
// reports, and false when it waits for nothing of the kind.
func (q *queue) parkedWait(name string) (parkedWait, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.parked {
		return parkedWait{}, false
	}
	capacity := q.scanGeneration.capacity
	wait := parkedWait{
		name:       name,
		queue:      q,
		generation: q.scanGeneration,
		worker:     q.waitsForWorker && q.scanGeneration.workers.enabled,
		capacity: capacity.availability != queueCapacityAvailable ||
			(capacity.freeSlots() <= 0 && capacity.holders() > int(q.running.Load())),
	}
	return wait, wait.worker || wait.capacity
}

// retryAt returns when the queue's parked scan retries although nothing
// changed, and false when it waits for a change alone.
func (q *queue) retryAt() (time.Time, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.scanRetryAt, q.parked && !q.scanRetryAt.IsZero()
}

func (q *queue) advanceScan(generation queueScanGeneration, cursor string, retryNeeded bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.generationSet || q.scanGeneration != generation {
		q.scanRetryNeeded = false
	}
	q.scanGeneration = generation
	q.scanRetryAt = time.Time{}
	q.scanRetryNeeded = q.scanRetryNeeded || retryNeeded
	q.generationSet = true
	q.scanCursor = cursor
	q.parked = false
}

func (q *queue) parkScan(generation queueScanGeneration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.scanGeneration = generation
	q.scanRetryAt = time.Time{}
	q.scanRetryNeeded = false
	q.generationSet = true
	q.scanCursor = ""
	q.parked = true
}

func (q *queue) deferScan(generation queueScanGeneration, retryAt time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.scanGeneration = generation
	q.scanRetryAt = retryAt
	q.scanRetryNeeded = false
	q.generationSet = true
	q.scanCursor = ""
	q.parked = true
}

func (q *queue) finishScan(generation queueScanGeneration, retryNeeded bool, retryAt time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.generationSet && q.scanGeneration == generation {
		retryNeeded = retryNeeded || q.scanRetryNeeded
	}
	q.scanGeneration = generation
	q.scanRetryNeeded = false
	q.generationSet = true
	q.scanCursor = ""
	q.parked = true
	q.scanRetryAt = time.Time{}
	if retryNeeded {
		q.scanRetryAt = retryAt
	}
}

func (q *queue) incInflight() { q.inflight.Add(1) }
func (q *queue) decInflight() { q.inflight.Add(-1) }
func (q *queue) incRunning()  { q.running.Add(1) }
func (q *queue) decRunning()  { q.running.Add(-1) }

// QueueProcessorOption is a functional option for configuring QueueProcessor.
type QueueProcessorOption func(*QueueProcessor)

// WithBackoffConfig sets a custom backoff configuration for the processor.
func WithBackoffConfig(cfg BackoffConfig) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.backoffConfig = cfg
	}
}

// WithLeaseStaleThreshold overrides the distributed lease stale threshold used
// for queue concurrency accounting.
func WithLeaseStaleThreshold(threshold time.Duration) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.leaseStaleThreshold = threshold
	}
}

// WithDAGRunLeaseStore sets the shared distributed run lease store.
func WithDAGRunLeaseStore(store dispatch.DAGRunLeaseStore) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.dagRunLeaseStore = store
	}
}

// WithWorkerHeartbeatStore sets the shared worker heartbeat store.
func WithWorkerHeartbeatStore(store dispatch.WorkerHeartbeatStore) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.workerHeartbeatStore = store
	}
}

// WithWorkerHeartbeatStaleThreshold sets the worker heartbeat freshness threshold.
func WithWorkerHeartbeatStaleThreshold(threshold time.Duration) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.workerStaleAfter = threshold
	}
}

// WithDispatchTaskStore sets the shared distributed dispatch reservation store.
func WithDispatchTaskStore(store dispatch.DispatchTaskStore) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.dispatchTaskStore = store
		p.dispatchAdmissionStore = dispatchAdmissionStoreFromTaskStore(store)
	}
}

func WithDispatchAdmissionStore(store dispatch.DispatchAdmissionStore) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.dispatchAdmissionStore = store
	}
}

func dispatchAdmissionStoreFromTaskStore(store dispatch.DispatchTaskStore) dispatch.DispatchAdmissionStore {
	admissionStore, _ := store.(dispatch.DispatchAdmissionStore)
	return admissionStore
}

// WithIsPaused sets the checker of an operator's pause, which holds queued
// backfill runs.
func WithIsPaused(isPaused IsPausedFunc) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.isPaused = isPaused
	}
}

// WithIsDisabled sets the checker of a disabled DAG, whose queued runs are
// aborted instead of started.
func WithIsDisabled(isDisabled IsDisabledFunc) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.isDisabled = isDisabled
	}
}

// WithIsSuspended sets the suspend-flag checker used by the queue processor.
func WithIsSuspended(isSuspended IsSuspendedFunc) QueueProcessorOption {
	return func(p *QueueProcessor) {
		p.isSuspended = isSuspended
	}
}

// NewQueueProcessor creates a new QueueProcessor.
func NewQueueProcessor(
	queueStore queuedomain.QueueStore,
	dagRunRepository *persis.DAGRunRepository,
	procRepository queueProcessRepository,
	dagExecutor *DAGExecutor,
	queuesConfig config.Queues,
	opts ...QueueProcessorOption,
) *QueueProcessor {
	p := &QueueProcessor{
		queueStore:       queueStore,
		dagRunRepository: dagRunRepository,
		procRepository:   procRepository,
		dagExecutor:      dagExecutor,
		wakeUpCh:         make(chan struct{}, 1),
		runEndCh:         make(chan struct{}, 1),
		leaseReleaseCh:   make(chan struct{}, 1),
		dispatchHandoffs: make(chan struct{}, maxConcurrentDispatchHandoffs),
		quit:             make(chan struct{}),
		// Seed prevTime in the past so Start()'s initial wake-up is not
		// throttled by the minimum processing interval.
		prevTime:            time.Now().Add(-queueProcessMinInterval),
		backoffConfig:       DefaultBackoffConfig(),
		leaseStaleThreshold: dagrun.DefaultStaleLeaseThreshold,
		workerStaleAfter:    dispatch.DefaultStaleWorkerHeartbeatThreshold,
		isSuspended:         func(context.Context, string) (bool, error) { return false, nil },
		scanItemLimit:       queueScanItemLimit,
		fallbackInterval:    queueProcessFallbackInterval,
	}

	for _, opt := range opts {
		opt(p)
	}

	for _, queueConfig := range queuesConfig.Config {
		conc := max(queueConfig.MaxActiveRuns, 1)
		p.queues.Store(queueConfig.Name, &queue{
			maxConcurrency: conc,
			isGlobal:       true, // Queues from config are global queues
		})
	}

	return p
}

// Start starts the queue processor.
func (p *QueueProcessor) Start(ctx context.Context, notifyCh <-chan struct{}) {
	p.lock.Lock()
	defer p.lock.Unlock()

	// Start the main loop of the processor
	p.wg.Go(func() {
		p.loop(ctx)
	})

	p.wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-p.quit:
				return
			case <-notifyCh:
				p.wakeUp()
			}
		}
	})

	p.wakeUp() // initial execution
}

// Stop stops the queue processor.
func (p *QueueProcessor) Stop() {
	p.lock.Lock()
	defer p.lock.Unlock()

	p.stopOnce.Do(func() {
		close(p.quit)
		p.wg.Wait()
	})
}

func (p *QueueProcessor) loop(ctx context.Context) {
	var fallback <-chan time.Time
	var waits []parkedWait
	var retryAt time.Time
	for {
		if fallback == nil {
			// A parked scan due for a retry sooner passes at its deadline.
			delay := p.fallbackInterval
			if !retryAt.IsZero() {
				delay = min(delay, time.Until(retryAt))
			}
			fallback = time.After(delay)
		}
		var recheck <-chan time.Time
		if len(waits) > 0 {
			recheck = time.After(queueProcessMinInterval)
		}
		minInterval := queueProcessMinInterval
		select {
		case <-ctx.Done():
			return
		case <-p.quit:
			return
		case <-p.wakeUpCh:
		case <-p.runEndCh:
			minInterval = 0
		case <-p.leaseReleaseCh:
			minInterval = leaseReleaseMinInterval
		case <-fallback:
		case <-recheck:
			// No queue file changes when a worker registers, or when a run
			// this processor does not wait for frees a slot. While what the
			// parked queues wait for holds, leave them and the fallback
			// deadline alone.
			if !p.parkedWaitChanged(ctx, waits) {
				continue
			}
		}
		fallback = nil
		waits = nil
		retryAt = time.Time{}

		if !p.awaitMinInterval(ctx, minInterval) {
			return
		}
		p.prevTime = time.Now()

		// Now process each queue
		queueList, err := p.listQueues(ctx)
		if err != nil {
			logger.Error(ctx, "Failed to get queue list", tag.Error(err))
			continue
		}

		// A release during the capacity check must wake the next pass.
		p.hasQueuedWork.Store(len(queueList) > 0)

		// Initialize queues that don't exist yet
		activeQueues := make(map[string]struct{}, len(queueList))
		for _, queueName := range queueList {
			if _, ok := p.queues.Load(queueName); !ok {
				p.queues.Store(queueName, &queue{
					maxConcurrency: 1,
					isGlobal:       false,
				})
			}
			activeQueues[queueName] = struct{}{}
		}

		// Remove inactive non-global queues
		p.removeInactiveQueues(activeQueues)

		waits, retryAt = p.processActiveQueues(ctx, activeQueues)
	}
}

// processActiveQueues returns what the parked queues wait for that no event
// reports, and the earliest retry deadline of a parked scan, zero when none.
func (p *QueueProcessor) processActiveQueues(ctx context.Context, activeQueues map[string]struct{}) ([]parkedWait, time.Time) {
	workerCount := min(len(activeQueues), maxConcurrentQueueScans)
	if workerCount == 0 {
		return nil, time.Time{}
	}
	workerSnapshot := p.loadWorkerHeartbeatSnapshot(ctx)
	workerGeneration := workerSnapshot.generation(p.workerHeartbeatStore != nil, p.workerStaleAfter)

	queueNames := make(chan string)
	var wg sync.WaitGroup
	for range workerCount {
		wg.Go(func() {
			for queueName := range queueNames {
				func() {
					defer func() {
						if r := recover(); r != nil {
							logger.Error(ctx, "Queue processing panicked",
								tag.Queue(queueName),
								tag.Error(panicToError(r)),
							)
						}
					}()
					queueCtx := logger.WithValues(ctx, tag.Queue(queueName))
					p.processQueueItems(queueCtx, queueName, workerSnapshot, workerGeneration)
				}()
			}
		})
	}

sendQueues:
	for queueName := range activeQueues {
		select {
		case queueNames <- queueName:
		case <-ctx.Done():
			break sendQueues
		case <-p.quit:
			break sendQueues
		}
	}
	close(queueNames)
	wg.Wait()
	// A closed admission leaves every queue as it is.
	if p.admissionClosed() {
		return nil, time.Time{}
	}
	var waits []parkedWait
	var retryAt time.Time
	for name := range activeQueues {
		v, ok := p.queues.Load(name)
		if !ok {
			continue
		}
		q := v.(*queue)
		if wait, ok := q.parkedWait(name); ok {
			waits = append(waits, wait)
		}
		if at, ok := q.retryAt(); ok && (retryAt.IsZero() || at.Before(retryAt)) {
			retryAt = at
		}
	}
	return waits, retryAt
}

// parkedWaitChanged reports whether what a parked queue waits for has
// changed since its scan parked, so that a pass would scan it again.
func (p *QueueProcessor) parkedWaitChanged(ctx context.Context, waits []parkedWait) bool {
	var workers *workerEligibilityGeneration
	for _, wait := range waits {
		if wait.worker {
			if workers == nil {
				generation := p.loadWorkerHeartbeatSnapshot(ctx).generation(true, p.workerStaleAfter)
				workers = &generation
			}
			if *workers != wait.generation.workers {
				return true
			}
		}
		if wait.capacity {
			capacity, ok := p.capacityGeneration(ctx, wait.name, wait.queue)
			if ok && capacity != wait.generation.capacity {
				return true
			}
		}
	}
	return false
}

// capacityGeneration reads the capacity a pass compares a queue's parked
// scan by. It reports false when the pass could not read it either, and
// would leave the queue as it is.
func (p *QueueProcessor) capacityGeneration(ctx context.Context, queueName string, q *queue) (queueCapacityGeneration, bool) {
	if p.server != nil {
		holding, err := p.server.occupied(ctx, queueName)
		if err != nil {
			return queueCapacityGeneration{}, false
		}
		return serverQueueCapacity(q.getMaxConcurrency(), holding), true
	}
	capacity := p.newQueueDispatcher().queueCapacity(ctx, queueName, q.getMaxConcurrency(), q.getInflight())
	return capacity.queueCapacityGeneration, true
}

// admissionClosed reports whether the service admits no run.
func (p *QueueProcessor) admissionClosed() bool {
	_, closed := p.admission.Closed()
	return closed
}

func (p *QueueProcessor) isClosed() bool {
	select {
	case <-p.quit:
		return true
	default:
		return false
	}
}

func (p *QueueProcessor) newQueueDispatcher() *queueDispatcher {
	return newQueueDispatcher(queueDispatchDeps{
		queueStore:             p.queueStore,
		dagRunRepository:       p.dagRunRepository,
		procRepository:         p.procRepository,
		dagRunLeaseStore:       p.dagRunLeaseStore,
		dispatchTaskStore:      p.dispatchTaskStore,
		dispatchAdmissionStore: p.dispatchAdmissionStore,
		dispatchScope:          p.dispatchScope,
		workerHeartbeatStore:   p.workerHeartbeatStore,
		workerStaleAfter:       p.workerStaleAfter,
		dagExecutor:            p.dagExecutor,
		isSuspended:            p.isSuspended,
		isPaused:               p.isPaused,
		isDisabled:             p.isDisabled,
		backoffConfig:          p.backoffConfig,
		leaseStaleThreshold:    p.leaseStaleThreshold,
		isClosed:               p.isClosed,
		admissionClosed:        p.admissionClosed,
		wakeUp:                 p.wakeUp,
		runEnded:               p.runEnded,
		acquireDispatchHandoff: p.acquireDispatchHandoff,
	})
}

func (p *QueueProcessor) acquireDispatchHandoff(ctx context.Context) (func(), bool) {
	select {
	case p.dispatchHandoffs <- struct{}{}:
		return func() { <-p.dispatchHandoffs }, true
	case <-ctx.Done():
		return nil, false
	case <-p.quit:
		return nil, false
	}
}

// ProcessQueueItems processes items in the specified queue.
func (p *QueueProcessor) ProcessQueueItems(ctx context.Context, queueName string) {
	workerSnapshot := p.loadWorkerHeartbeatSnapshot(ctx)
	p.processQueueItems(
		ctx,
		queueName,
		workerSnapshot,
		workerSnapshot.generation(p.workerHeartbeatStore != nil, p.workerStaleAfter),
	)
}

func (p *QueueProcessor) processQueueItems(
	ctx context.Context,
	queueName string,
	workerSnapshot *workerHeartbeatSnapshot,
	workerGeneration workerEligibilityGeneration,
) {
	if p.isClosed() || p.admissionClosed() {
		return
	}

	v, ok := p.queues.Load(queueName)
	if !ok {
		logger.Warn(ctx, "Queue not found in processor config")
		return
	}
	q := v.(*queue)
	logger.Debug(ctx, "Processing queue", tag.MaxConcurrency(q.getMaxConcurrency()))
	if p.server != nil {
		p.processServerQueue(ctx, queueName, q, workerSnapshot, workerGeneration)
		return
	}
	dispatcher := p.newQueueDispatcher()

	revision, err := p.queueStore.Revision(ctx, queueName)
	if err != nil {
		logger.Error(ctx, "Failed to read queue revision", tag.Error(err))
		return
	}
	capacity := dispatcher.queueCapacity(ctx, queueName, q.getMaxConcurrency(), q.getInflight())
	generation := queueScanGeneration{
		queueRevision: revision,
		workers:       workerGeneration,
		capacity:      capacity.queueCapacityGeneration,
	}
	cursor, parked := q.scanPosition(generation, time.Now())
	if parked {
		logger.Debug(ctx, "Queue scan parked until relevant state changes")
		return
	}

	page, err := p.listQueueScanPage(ctx, queueName, cursor)
	if err != nil {
		logger.Error(ctx, "Failed to get queued items", tag.Error(err))
		return
	}
	items := page.Items
	logger.Debug(ctx, "Loaded bounded queue scan",
		slog.Int("scanned_count", len(items)),
		slog.Bool("has_more", page.HasMore),
	)

	if len(items) == 0 {
		p.finishQueueScan(q, generation, false)
		logger.Debug(ctx, "No item found")
		return
	}

	batch, err := dispatcher.selectDispatchBatch(ctx, queueName, items, capacity, workerSnapshot)
	if err != nil {
		if capacity.err != nil {
			q.parkScan(generation)
		}
		return
	}
	if batch.waitsForWorker {
		q.waitForWorker()
	}
	if len(batch.items) == 0 {
		if page.HasMore && page.NextCursor != "" {
			q.advanceScan(generation, page.NextCursor, batch.retryScan)
			p.wakeUp()
		} else {
			p.finishQueueScan(q, generation, batch.retryScan)
		}
		return
	}
	logger.Info(ctx, "Processing batch of items",
		tag.Count(len(batch.items)),
		tag.MaxConcurrency(batch.maxConcurrency),
		tag.Alive(batch.aliveCount),
	)

	var wg sync.WaitGroup
	for _, item := range batch.items {
		wg.Add(1)
		go func(queuedItem queuedomain.QueuedItemData) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					logger.Error(ctx, "Queue item processing panicked", tag.Error(panicToError(r)))
				}
			}()
			if !dispatcher.dispatchQueuedItem(ctx, queuedItem, queueName, batch, q, nil) {
				return
			}
			if _, err := p.queueStore.DeleteByItemIDs(ctx, queueName, []string{queuedItem.ID()}); err != nil {
				logger.Error(ctx, "Failed to delete processed queue item", tag.Error(err))
			}
		}(item)
	}
	wg.Wait()
	if dispatcher.admissionLost.Load() {
		// A lost admission needs another pass even though the queue did not change.
		q.deferScan(generation, time.Now())
		p.wakeUp()
		return
	}
	q.deferScan(generation, time.Now().Add(p.fallbackInterval))
}

func (p *QueueProcessor) finishQueueScan(q *queue, generation queueScanGeneration, retryNeeded bool) {
	q.finishScan(generation, retryNeeded, time.Now().Add(p.fallbackInterval))
}

func (p *QueueProcessor) listQueueScanPage(
	ctx context.Context,
	queueName string,
	cursor string,
) (pagination.CursorResult[queuedomain.QueuedItemData], error) {
	for attempt := range 2 {
		head, err := p.queueStore.ListCursor(ctx, queueName, "", queueHeadItemLimit)
		if err != nil || !head.HasMore || len(head.Items) == 0 {
			return head, err
		}

		rotatingCursor := cursor
		if rotatingCursor == "" {
			rotatingCursor = head.NextCursor
		}
		rotating, err := p.queueStore.ListCursor(
			ctx,
			queueName,
			rotatingCursor,
			p.scanItemLimit-queueHeadItemLimit,
		)
		if errors.Is(err, pagination.ErrInvalidCursor) && attempt == 0 {
			logger.Debug(ctx, "Queue scan cursor invalidated; restarting from head")
			cursor = ""
			continue
		}
		if err != nil {
			return pagination.CursorResult[queuedomain.QueuedItemData]{}, err
		}

		items := make([]queuedomain.QueuedItemData, 0, p.scanItemLimit)
		items = append(items, head.Items...)
		seen := map[string]struct{}{head.Items[0].ID(): {}}
		for _, item := range rotating.Items {
			if _, ok := seen[item.ID()]; ok {
				continue
			}
			seen[item.ID()] = struct{}{}
			items = append(items, item)
		}
		return pagination.CursorResult[queuedomain.QueuedItemData]{
			Items:      items,
			HasMore:    rotating.HasMore,
			NextCursor: rotating.NextCursor,
		}, nil
	}

	return pagination.CursorResult[queuedomain.QueuedItemData]{}, pagination.ErrInvalidCursor
}

func (p *QueueProcessor) loadWorkerHeartbeatSnapshot(ctx context.Context) *workerHeartbeatSnapshot {
	snapshot := &workerHeartbeatSnapshot{observedAt: time.Now().UTC()}
	if p.workerHeartbeatStore != nil {
		_, _ = snapshot.load(ctx, p.workerHeartbeatStore)
	}
	return snapshot
}

func (s *workerHeartbeatSnapshot) generation(
	enabled bool,
	staleThreshold time.Duration,
) workerEligibilityGeneration {
	generation := workerEligibilityGeneration{enabled: enabled, available: s.err == nil}
	if !enabled || s.err != nil {
		return generation
	}

	entries := make([]string, 0, len(s.records))
	for _, record := range s.records {
		if !dispatch.WorkerHeartbeatFresh(record, s.observedAt, staleThreshold) {
			continue
		}
		keys := make([]string, 0, len(record.Labels))
		for key := range record.Labels {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		var entry strings.Builder
		entry.WriteString(strconv.Quote(record.WorkerID))
		for _, key := range keys {
			entry.WriteByte(':')
			entry.WriteString(strconv.Quote(key))
			entry.WriteByte('=')
			entry.WriteString(strconv.Quote(record.Labels[key]))
		}
		// A worker that is upgraded in place keeps its ID and labels.
		consumers := slices.Sorted(slices.Values(record.ConnectionConsumers))
		fmt.Fprintf(&entry, ":%q:%t", consumers, record.Namespaces)
		entries = append(entries, entry.String())
	}
	sort.Strings(entries)
	generation.fingerprint = sha256.Sum256([]byte(strings.Join(entries, "\n")))
	return generation
}

func currentStatusString(status *ir.DAGRunStatus) string {
	if status == nil {
		return "unknown"
	}
	return status.Status.String()
}

func (p *QueueProcessor) wakeUp() {
	select {
	case p.wakeUpCh <- struct{}{}:
	default:
	}
}

// runEnded wakes a pass at once after a run this processor started ends.
func (p *QueueProcessor) runEnded() {
	select {
	case p.runEndCh <- struct{}{}:
	default:
	}
}

// leaseReleased wakes a pass after a distributed run's lease is removed,
// no sooner than leaseReleaseMinInterval after the last pass.
func (p *QueueProcessor) leaseReleased() {
	select {
	case p.leaseReleaseCh <- struct{}{}:
	default:
	}
}

// awaitMinInterval prevents too frequent execution: it returns once
// minInterval has passed since the last pass, and false when the processor
// stops first. A run's end frees a slot of its queue, so it ends the wait
// at once; a lease release shortens the wait to leaseReleaseMinInterval.
func (p *QueueProcessor) awaitMinInterval(ctx context.Context, minInterval time.Duration) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-p.quit:
			return false
		case <-p.runEndCh:
			return true
		case <-p.leaseReleaseCh:
			minInterval = min(minInterval, leaseReleaseMinInterval)
		case <-time.After(time.Until(p.prevTime.Add(minInterval))):
			return true
		}
	}
}

// ownQueueLister lists a namespace's own queues, leaving out those every
// namespace shares.
type ownQueueLister interface {
	OwnQueueList(ctx context.Context) ([]string, error)
}

// listQueues lists the queues this processor processes. While the
// supervisor admits the queues defined in config.yaml, it reads none of
// their items.
func (p *QueueProcessor) listQueues(ctx context.Context) ([]string, error) {
	if lister, ok := p.queueStore.(ownQueueLister); ok && p.sharedElsewhere {
		return lister.OwnQueueList(ctx)
	}
	return p.queueStore.QueueList(ctx)
}

// removeInactiveQueues removes queues that are no longer active, preserving global queues from config.
func (p *QueueProcessor) removeInactiveQueues(activeQueues map[string]struct{}) {
	var toDelete []string
	p.queues.Range(func(key, value any) bool {
		name, ok := key.(string)
		if !ok {
			return true
		}
		q, ok := value.(*queue)
		if !ok || q.isGlobalQueue() {
			return true
		}
		if _, active := activeQueues[name]; !active {
			toDelete = append(toDelete, name)
		}
		return true
	})
	for _, name := range toDelete {
		p.queues.Delete(name)
	}
}

func readStartupExecutionError(execErrCh <-chan error) error {
	if execErrCh == nil {
		return nil
	}
	select {
	case err := <-execErrCh:
		return newStartupExecutionError(err)
	default:
		return nil
	}
}

func queueAttemptKey(runRef ir.DAGRunRef, attempt dagrun.Attempt, status *ir.DAGRunStatus) string {
	if status == nil {
		return ""
	}

	attemptID := status.AttemptID
	if attemptID == "" && attempt != nil {
		attemptID = attempt.ID()
	}
	if status.AttemptKey != "" {
		return status.AttemptKey
	}
	if attemptID == "" {
		return ""
	}
	return ir.GenerateAttemptKey(runRef.Name, runRef.ID, runRef.Name, runRef.ID, attemptID)
}

func (p *QueueProcessor) leaseStaleThresholdOrDefault() time.Duration {
	if p.leaseStaleThreshold <= 0 {
		return dagrun.DefaultStaleLeaseThreshold
	}
	return p.leaseStaleThreshold
}
