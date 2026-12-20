// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

// While namespaces are on, the runs of every namespace wait together in each
// queue defined in config.yaml. The supervisor's processor admits them
// oldest first under the queue's limit and hands each run to its namespace's
// processor, which launches it as it launches the runs of its own queues:
//
//	server store   items of every namespace, and the runs admitted to each queue
//	 |
//	 +- supervisor   counts the admitted runs, admits the next items,
//	     |           and frees the slots of runs it finds ended
//	     +- default namespace's processor   launches its runs
//	     +- unit: weather's processor     launches its runs
//
// A run launched here frees its slot when its process exits. A run handed
// to a worker, and a run a previous scheduler process admitted, frees its
// slot once the supervisor reads it as ended from its namespace's run store.

// unitPresence is whether a namespace's runs can be launched now.
type unitPresence int

const (
	// unitRunning: the namespace's processor runs.
	unitRunning unitPresence = iota
	// unitPending: the namespace's processor is about to run: the registry
	// is not read yet, or the namespace's unit is starting.
	unitPending
	// unitAbsent: the namespace is registered but not scheduled: it is
	// missing or marked deleting.
	unitAbsent
	// unitUnregistered: the registry holds no such namespace.
	unitUnregistered
)

// serverAdmission admits runs to the queues defined in config.yaml.
type serverAdmission struct {
	store *store.ServerQueueStore
	// processorOf returns the queue processor of the namespace with the given
	// ID, "" for the default namespace.
	processorOf func(namespaceID string) (*QueueProcessor, unitPresence)
	// contextOf, when set, returns ctx for work done in the namespace with
	// the given ID.
	contextOf func(ctx context.Context, namespaceID string) context.Context
	// handedOff, when set, reports whether a worker task or a fresh worker
	// lease holds a run of a namespace whose processor does not run. A check
	// that fails counts as held.
	handedOff func(ctx context.Context, queueName string, ref ir.DAGRunRef, attempt dagrun.Attempt, status *ir.DAGRunStatus) bool
	// runsOf, when set, returns the run store of a registered namespace whose
	// processor does not run, or nil when it cannot be opened.
	runsOf func(namespaceID string) (*persis.DAGRunRepository, *persis.ProcRepository)
	// held holds, by admittedKey, the slot of each admitted run that this
	// process frees or has just handed to a worker.
	held sync.Map
	// warned holds the admitted runs whose stuck slot has been logged, so
	// each is logged once.
	warned sync.Map
	// units counts the namespace units started.
	units atomic.Uint64
}

// inNamespace returns ctx for work on a run of the namespace with the given
// ID, whose events go to that namespace's event store.
func (a *serverAdmission) inNamespace(ctx context.Context, namespaceID string) context.Context {
	if a.contextOf == nil {
		return ctx
	}
	return a.contextOf(ctx, namespaceID)
}

func admittedKey(queueName string, run queuedomain.AdmittedRun) string {
	return queueName + "\x00" + run.NamespaceID + "\x00" + run.DAGRun.Name + "\x00" + run.DAGRun.ID
}

func admittedRunAttrs(queueName string, run queuedomain.AdmittedRun) []slog.Attr {
	return []slog.Attr{tag.Queue(queueName), slog.String("namespace", namespaceLabel(run.NamespaceID)),
		tag.DAG(run.DAGRun.Name), tag.RunID(run.DAGRun.ID)}
}

// namespaceLabel names a namespace ID in logs.
func namespaceLabel(id string) string {
	if id == "" {
		return "default"
	}
	return id
}

// occupied returns the admittedKey of each run that holds a slot of the
// queue. It first frees the slots of the runs it reads as ended.
func (a *serverAdmission) occupied(ctx context.Context, queueName string) (map[string]struct{}, error) {
	runs, err := a.store.Admitted(ctx, queueName)
	if err != nil {
		return nil, err
	}
	holding := make(map[string]struct{}, len(runs))
	lives := make(liveRuns)
	for _, run := range runs {
		key := admittedKey(queueName, run)
		// A slot this process holds counts as is while its hand-off runs or
		// a goroutine waits for the run. Once handed to a worker, the run is
		// read, with the grace counted from the hand-off's end.
		graceFrom := run.AdmittedAt
		if v, ok := a.held.Load(key); ok {
			handedOffAt, settled := v.(*admittedSlot).handedOff()
			if !settled {
				holding[key] = struct{}{}
				continue
			}
			graceFrom = handedOffAt
		}
		if !a.ended(ctx, queueName, run, graceFrom, lives) {
			holding[key] = struct{}{}
			continue
		}
		if err := a.store.Release(ctx, queueName, run); err != nil {
			logger.Error(ctx, "Failed to free the queue slot of an admitted run that ended; retrying on the next pass",
				append(admittedRunAttrs(queueName, run), tag.Error(err))...)
			holding[key] = struct{}{}
			continue
		}
		a.warned.Delete(key)
		if v, ok := a.held.Load(key); ok {
			a.held.CompareAndDelete(key, v)
		}
		logger.Info(ctx, "Freed the queue slot of an admitted run that ended", admittedRunAttrs(queueName, run)...)
	}
	return holding, nil
}

// ended reports whether run no longer holds its slot: it is neither
// running nor on its way to a worker. A run still queued within the lease
// threshold after graceFrom keeps its slot. A run that cannot be read keeps
// its slot, and why is logged once with how to free it.
func (a *serverAdmission) ended(ctx context.Context, queueName string, run queuedomain.AdmittedRun, graceFrom time.Time, lives liveRuns) bool {
	processor, presence := a.processorOf(run.NamespaceID)
	switch presence {
	case unitUnregistered:
		return true
	case unitRunning:
	case unitPending, unitAbsent:
		// The namespace's run store is read though its processor does not
		// run, so an ended run frees its slot.
		if a.runsOf != nil {
			if runs, procs := a.runsOf(run.NamespaceID); runs != nil && runFinished(ctx, runs, procs, queueName, run.DAGRun, graceFrom, a.handedOff) {
				return true
			}
		}
		if presence == unitAbsent {
			a.warnStuck(ctx, queueName, run, nil,
				"A run admitted to a queue holds a slot while its namespace is not scheduled; the slot frees once the namespace is scheduled again and the run is read as ended, or once the namespace is deleted")
		}
		return false
	}
	// A run with a live process holds its slot whatever its status reads:
	// a retry reads as its earlier attempt until it writes its own status.
	if processor.procRepository != nil {
		if alive, err := lives.alive(ctx, processor, run.NamespaceID, queueName, run.DAGRun); err != nil || alive {
			if err != nil {
				a.warnStuck(ctx, queueName, run, err, stuckReadMessage)
			}
			return false
		}
	}
	attempt, err := processor.dagRunRepository.FindAttempt(ctx, run.DAGRun)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return true
	}
	if err != nil {
		a.warnStuck(ctx, queueName, run, err, stuckReadMessage)
		return false
	}
	if attempt.Hidden() {
		return true
	}
	status, err := attempt.ReadStatusUncached(ctx)
	if errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, dagrun.ErrCorruptedStatusData) {
		// A worker may run the attempt though its status cannot be read;
		// its fresh lease, found by the attempt's key, keeps the slot.
		if leased, leaseErr := attemptLeased(ctx, processor, run.DAGRun, attempt); leaseErr != nil || leased {
			return false
		}
		logger.Warn(ctx, "Freeing the queue slot of an admitted run whose status cannot be decoded",
			append(admittedRunAttrs(queueName, run), tag.Error(err))...)
		return true
	}
	if err != nil {
		a.warnStuck(ctx, queueName, run, err, stuckReadMessage)
		return false
	}
	if status.Status == ir.Running {
		// A run whose process died keeps reading as running until the
		// zombie detector fails it, which a scheduler may not run. With no
		// live process, checked above, and no fresh worker lease, it holds
		// no slot.
		leased, err := processor.newQueueDispatcher().hasFreshDistributedLease(ctx, queueName, run.DAGRun, attempt, status)
		if err != nil || leased {
			return false
		}
		// The pass read the live processes before this status: a process
		// that started in between shows now.
		if processor.procRepository != nil {
			alive, err := processor.procRepository.IsRunAlive(ctx, queueName, run.DAGRun)
			return err == nil && !alive
		}
		return true
	}
	// A run a worker claimed reads as not started until the worker starts
	// it; it waits for a worker as a queued run does.
	if status.Status != ir.Queued && status.Status != ir.NotStarted {
		return true
	}
	// A run handed to a worker stays queued until a worker starts it,
	// and one an earlier scheduler launched here until its process
	// writes its first status. Queued again with neither, it waits for
	// a new admission. The coordinator's task for a run just handed
	// off may not show in this process's dispatch index yet, so a run
	// admitted within the lease threshold keeps its slot.
	d := processor.newQueueDispatcher()
	if time.Since(graceFrom) < d.leaseStaleThresholdOrDefault() {
		return false
	}
	pending, err := d.hasOutstandingDispatchReservation(ctx, run.DAGRun)
	if err == nil && !pending {
		pending, err = d.hasFreshDistributedLease(ctx, queueName, run.DAGRun, attempt, status)
	}
	if err != nil {
		a.warnStuck(ctx, queueName, run, err, stuckReadMessage)
		return false
	}
	return !pending
}

// liveRuns holds, by namespace ID, the runs with a live process in a queue,
// read once per pass.
type liveRuns map[string]map[ir.DAGRunRef]bool

// alive reports whether ref has a live process in queueName of the namespace
// whose processor is given.
func (l liveRuns) alive(ctx context.Context, processor *QueueProcessor, namespaceID, queueName string, ref ir.DAGRunRef) (bool, error) {
	lister, ok := processor.procRepository.(aliveLister)
	if !ok {
		return processor.procRepository.IsRunAlive(ctx, queueName, ref)
	}
	runs, read := l[namespaceID]
	if !read {
		refs, err := lister.ListAlive(ctx, queueName)
		if err != nil {
			return false, err
		}
		runs = make(map[ir.DAGRunRef]bool, len(refs))
		for _, r := range refs {
			runs[r] = true
		}
		l[namespaceID] = runs
	}
	return runs[ref], nil
}

// attemptLeased reports whether a worker holds a fresh lease of attempt,
// by the attempt's key.
func attemptLeased(ctx context.Context, processor *QueueProcessor, ref ir.DAGRunRef, attempt dagrun.Attempt) (bool, error) {
	if processor.dagRunLeaseStore == nil {
		return false, nil
	}
	key := ir.GenerateAttemptKey(ref.Name, ref.ID, ref.Name, ref.ID, attempt.ID())
	lease, err := processor.dagRunLeaseStore.Get(ctx, key)
	if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return lease != nil && lease.IsFresh(time.Now().UTC(), processor.leaseStaleThresholdOrDefault()), nil
}

// runFinished reports whether runs reads ref as gone or ended: neither
// running nor queued, running here with no live process in procs, or still
// queued with none the lease threshold after graceFrom. A namespace that is
// not scheduled hands its queued runs to no worker, so such a run was left
// by a scheduler that stopped before its hand-off.
func runFinished(
	ctx context.Context,
	runs *persis.DAGRunRepository,
	procs *persis.ProcRepository,
	queueName string,
	ref ir.DAGRunRef,
	graceFrom time.Time,
	handedOff func(context.Context, string, ir.DAGRunRef, dagrun.Attempt, *ir.DAGRunStatus) bool,
) bool {
	// A live process holds the slot whatever the status reads, as a retry
	// reads as its earlier attempt until it writes its own status.
	if procs != nil {
		if alive, err := procs.IsRunAlive(ctx, queueName, ref); err != nil || alive {
			return false
		}
	}
	attempt, err := runs.FindAttempt(ctx, ref)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return true
	}
	if err != nil {
		return false
	}
	if attempt.Hidden() {
		return true
	}
	status, err := attempt.ReadStatusUncached(ctx)
	if err != nil {
		return false
	}
	if status.Status == ir.Running {
		// Running here, its process, checked above, is gone. Running on a
		// worker, it holds the slot while the worker's lease or task does.
		if localWorker(status.WorkerID) {
			return procs != nil
		}
		return handedOff != nil && !handedOff(ctx, queueName, ref, attempt, status)
	}
	if status.Status != ir.Queued && status.Status != ir.NotStarted {
		return true
	}
	// A task the coordinator holds, or a worker's lease, keeps the slot of
	// a run handed off before its namespace stopped being scheduled.
	if procs == nil || time.Since(graceFrom) < dagrun.DefaultStaleLeaseThreshold {
		return false
	}
	return handedOff == nil || !handedOff(ctx, queueName, ref, attempt, status)
}

// localWorker reports whether a run's worker ID names this host's
// processes rather than a distributed worker.
func localWorker(workerID string) bool {
	return workerID == "" || workerID == "local"
}

const stuckReadMessage = "A run admitted to a queue holds a slot, but its run cannot be read; " +
	"the slot frees once the run reads as ended. To free it now, stop the run with `dagu stop`, " +
	"or fix or remove its unreadable run record"

// warnStuck logs once why run keeps its slot.
func (a *serverAdmission) warnStuck(ctx context.Context, queueName string, run queuedomain.AdmittedRun, err error, msg string) {
	if _, logged := a.warned.LoadOrStore(admittedKey(queueName, run), struct{}{}); logged {
		return
	}
	attrs := admittedRunAttrs(queueName, run)
	if err != nil {
		attrs = append(attrs, tag.Error(err))
	}
	logger.Warn(ctx, msg, attrs...)
}

// admittedSlot is the slot of an admitted run while the supervisor hands it
// to its namespace. Its methods do nothing on a nil slot.
type admittedSlot struct {
	admission *serverAdmission
	queueName string
	run       queuedomain.AdmittedRun
	// freed wakes the supervisor once the slot is free.
	freed   func()
	mu      sync.Mutex
	waiting bool
	done    bool
	// settledAt is when the hand-off of a run handed to a worker ended.
	settledAt time.Time
}

// hold admits run to the queue for this process: its slot stays held until
// the slot is freed or settled.
func (a *serverAdmission) hold(queueName string, run queuedomain.AdmittedRun, freed func()) *admittedSlot {
	slot := &admittedSlot{admission: a, queueName: queueName, run: run, freed: freed}
	a.held.Store(admittedKey(queueName, run), slot)
	return slot
}

// wait records that a goroutine of this process frees the slot when the
// run's process exits.
func (s *admittedSlot) wait() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiting = true
}

// free frees the slot, once.
func (s *admittedSlot) free() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	s.mu.Unlock()

	ctx := context.Background()
	key := admittedKey(s.queueName, s.run)
	if err := s.admission.store.Release(ctx, s.queueName, s.run); err != nil {
		// Unheld, the record is freed once the run reads as ended.
		logger.Error(ctx, "Failed to free the queue slot of a run; it frees once the run reads as ended",
			append(admittedRunAttrs(s.queueName, s.run), tag.Error(err))...)
	} else {
		s.admission.warned.Delete(key)
	}
	s.admission.held.CompareAndDelete(key, s)
	s.freed()
}

// settle ends the hand-off. A slot neither freed nor waited for belongs to
// a run handed to a worker, which keeps it until the run reads as ended.
func (s *admittedSlot) settle() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.waiting && !s.done {
		s.settledAt = time.Now()
	}
}

// handedOff returns when the run was handed to a worker, and whether it
// was: false while the hand-off runs, or while a goroutine waits for the
// run.
func (s *admittedSlot) handedOff() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settledAt, !s.settledAt.IsZero()
}

// pickedItem is an item the supervisor admits, with the processor of its
// namespace.
type pickedItem struct {
	item        queuedomain.QueuedItemData
	namespaceID string
	processor   *QueueProcessor
}

// serverQueueCapacity is the capacity of a queue defined in config.yaml,
// whose slots the runs in holding take.
func serverQueueCapacity(maxConcurrency int, holding map[string]struct{}) queueCapacityGeneration {
	return queueCapacityGeneration{maxConcurrency: maxConcurrency, localAliveCount: len(holding)}
}

// processServerQueue admits the next runs of a queue defined in config.yaml
// and hands each to its namespace's processor.
func (p *QueueProcessor) processServerQueue(
	ctx context.Context,
	queueName string,
	q *queue,
	workerSnapshot *workerHeartbeatSnapshot,
	workerGeneration workerEligibilityGeneration,
) {
	if !q.isGlobalQueue() {
		p.returnUnshared(ctx, queueName)
		return
	}
	holding, err := p.server.occupied(ctx, queueName)
	occupied := len(holding)
	if err != nil {
		logger.Error(ctx, "Failed to read the runs admitted to the queue", tag.Error(err))
		return
	}
	revision, err := p.queueStore.Revision(ctx, queueName)
	if err != nil {
		logger.Error(ctx, "Failed to read queue revision", tag.Error(err))
		return
	}
	maxConcurrency := q.getMaxConcurrency()
	generation := queueScanGeneration{
		queueRevision: revision,
		workers:       workerGeneration,
		capacity:      serverQueueCapacity(maxConcurrency, holding),
		units:         p.server.units.Load(),
	}
	cursor, parked := q.scanPosition(generation, time.Now())
	if parked {
		return
	}
	page, err := p.listQueueScanPage(ctx, queueName, cursor)
	if err != nil {
		logger.Error(ctx, "Failed to get queued items", tag.Error(err))
		return
	}
	if len(page.Items) == 0 {
		p.finishQueueScan(q, generation, false)
		return
	}

	free := maxConcurrency - occupied
	if free <= 0 {
		logger.Debug(ctx, "Max concurrency reached", tag.MaxConcurrency(maxConcurrency), tag.Alive(occupied))
		p.recordServerQueueFull(ctx, queueName, page.Items)
		p.finishQueueScan(q, generation, false)
		return
	}
	picked, outcome := p.pickServerQueueItems(ctx, queueName, page.Items, free, holding, workerSnapshot)
	if outcome.waitsForWorker {
		q.waitForWorker()
	}
	if len(picked) == 0 {
		if page.HasMore && page.NextCursor != "" {
			q.advanceScan(generation, page.NextCursor, outcome.retryScan)
			p.wakeUp()
		} else {
			p.finishQueueScan(q, generation, outcome.retryScan)
		}
		return
	}
	logger.Info(ctx, "Admitting queued runs", tag.Count(len(picked)), tag.MaxConcurrency(maxConcurrency), tag.Alive(occupied))

	var wg sync.WaitGroup
	for _, pick := range picked {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					logger.Error(ctx, "Queue item processing panicked", tag.Error(panicToError(r)))
				}
			}()
			p.admitServerQueueItem(ctx, queueName, q, pick)
		})
	}
	wg.Wait()
	q.deferScan(generation, time.Now().Add(p.fallbackInterval))
}

// pickServerQueueItems picks, in line, up to free items that can run now.
// The items of a namespace whose processor does not run wait, and so does an
// item whose run holds a slot already, which an earlier hand-off left
// behind; it leaves the queue once that run ends. It also returns what the
// scan found besides.
func (p *QueueProcessor) pickServerQueueItems(
	ctx context.Context,
	queueName string,
	items []queuedomain.QueuedItemData,
	free int,
	holding map[string]struct{},
	workerSnapshot *workerHeartbeatSnapshot,
) ([]pickedItem, queueScanOutcome) {
	var picked []pickedItem
	var outcome queueScanOutcome
	for _, item := range items {
		if len(picked) >= free {
			break
		}
		namespaceID := itemNamespace(item)
		if ref, err := item.Data(); err == nil {
			key := admittedKey(queueName, queuedomain.AdmittedRun{NamespaceID: namespaceID, DAGRun: *ref})
			if _, ok := holding[key]; ok {
				continue
			}
		}
		processor, presence := p.server.processorOf(namespaceID)
		if presence != unitRunning {
			outcome.retryScan = true
			continue
		}
		runnable, found, err := processor.newQueueDispatcher().selectRunnableQueueItemsInQueue(
			p.server.inNamespace(ctx, namespaceID), queueName, []queuedomain.QueuedItemData{item}, 1, workerSnapshot)
		outcome.retryScan = outcome.retryScan || found.retryScan
		outcome.waitsForWorker = outcome.waitsForWorker || found.waitsForWorker
		if err != nil {
			logger.Error(ctx, "Failed to check whether a queued run can start", tag.Error(err),
				slog.String("namespace", namespaceLabel(namespaceID)))
			outcome.retryScan = true
			continue
		}
		if len(runnable) == 1 {
			picked = append(picked, pickedItem{item: item, namespaceID: namespaceID, processor: processor})
		}
	}
	return picked, outcome
}

// admitServerQueueItem admits the item's run and hands it to its namespace's
// processor. The item leaves the queue once the run is handled.
func (p *QueueProcessor) admitServerQueueItem(ctx context.Context, queueName string, q *queue, pick pickedItem) {
	ref, err := pick.item.Data()
	if err != nil {
		logger.Error(ctx, "Failed to get item data", tag.Error(err))
		return
	}
	run := queuedomain.AdmittedRun{NamespaceID: pick.namespaceID, DAGRun: *ref, ItemID: pick.item.ID(), AdmittedAt: time.Now()}
	ctx = logger.WithValues(ctx, slog.String("namespace", namespaceLabel(pick.namespaceID)))
	ctx = p.server.inNamespace(ctx, pick.namespaceID)
	admitted, err := p.server.store.Admit(ctx, queueName, run)
	if err != nil {
		logger.Error(ctx, "Failed to admit a queued run", tag.Error(err), tag.RunID(ref.ID))
		return
	}
	if !admitted {
		// A slot held under this run already, left by an earlier hand-off,
		// is freed once the run reads as ended.
		logger.Debug(ctx, "Queued run is admitted already", tag.RunID(ref.ID))
		return
	}
	slot := p.server.hold(queueName, run, p.runEnded)
	defer slot.settle()
	// The run's namespace processor stops after the supervisor, so stopping
	// the supervisor ends the hand-off's waits itself.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-p.quit:
			cancel()
		case <-ctx.Done():
		}
	}()
	dispatcher := pick.processor.newQueueDispatcher()
	// The supervisor holds the queue's one limit. The namespace's own
	// reservation for a worker guards the hand-off alone, so it counts
	// against no limit of its own.
	batch := queueDispatchBatch{maxConcurrency: math.MaxInt32}
	if !dispatcher.dispatchQueuedItem(ctx, pick.item, queueName, batch, q, slot) {
		return
	}
	// Through the namespace's own view, which deletes only its item, so an
	// item of another namespace that took the ID meanwhile stays.
	if _, err := pick.processor.queueStore.DeleteByItemIDs(ctx, queueName, []string{pick.item.ID()}); err != nil {
		logger.Error(ctx, "Failed to delete processed queue item", tag.Error(err))
	}
}

// recordServerQueueFull records on the queued runs that the queue is full,
// through each run's namespace.
func (p *QueueProcessor) recordServerQueueFull(ctx context.Context, queueName string, items []queuedomain.QueuedItemData) {
	byNamespace := make(map[string][]queuedomain.QueuedItemData)
	for _, item := range queuedConditionItemsForRefresh(items) {
		id := itemNamespace(item)
		byNamespace[id] = append(byNamespace[id], item)
	}
	for id, items := range byNamespace {
		if processor, presence := p.server.processorOf(id); presence == unitRunning {
			processor.newQueueDispatcher().recordCapacityUnavailableConditions(p.server.inNamespace(ctx, id), queueName, items, false)
		}
	}
}

// serverQueues runs the supervisor's processor of the queues defined in
// config.yaml, and the watcher that wakes it.
type serverQueues struct {
	processor *QueueProcessor
	store     *store.ServerQueueStore

	mu      sync.Mutex
	watcher queuedomain.QueueWatcher
	waiting bool
	started bool
	stopped bool
	// quit ends the wait for the units; wg waits for that wait.
	quit chan struct{}
	wg   sync.WaitGroup
}

// newServerQueues builds the supervisor's processor of s, the scheduler of
// the default namespace, whose units the processor hands runs to.
func (s *Scheduler) newServerQueues(queues *store.ServerQueueStore, deps Dependencies) *serverQueues {
	// With queues off, no queue is shared: the supervisor returns any item
	// a process with an older config.yaml shared to its namespace's queue.
	shared := s.config.Queues
	if !shared.Enabled {
		shared.Config = nil
	}
	processor := NewQueueProcessor(queues, s.dagRunRepository, nil, s.dagExecutor, shared)
	processor.workerHeartbeatStore = deps.WorkerHeartbeatStore
	if deps.WorkerStaleAfter != 0 {
		processor.workerStaleAfter = deps.WorkerStaleAfter
	}
	processor.server = &serverAdmission{
		store: queues, processorOf: s.queueProcessorOf, contextOf: s.namespaceContext, runsOf: s.namespaceRuns,
		handedOff: s.handedOffRun,
	}
	return &serverQueues{processor: processor, store: queues, quit: make(chan struct{})}
}

// queueProcessorOf returns the queue processor of the namespace with the
// given ID, "" for the default namespace.
func (s *Scheduler) queueProcessorOf(namespaceID string) (*QueueProcessor, unitPresence) {
	if namespaceID == "" {
		return s.queueProcessor, unitRunning
	}
	if r, ok := s.units.current()[namespaceID]; ok {
		return r.scheduler.queueProcessor, unitRunning
	}
	if s.units.registered.Load() == nil {
		return nil, unitPending
	}
	r, ok := s.units.registration(namespaceID)
	switch {
	case !ok:
		return nil, unitUnregistered
	case r.missing || r.deleting:
		return nil, unitAbsent
	default:
		return nil, unitPending
	}
}

// unitStarted wakes the processor to admit the runs of a namespace whose
// unit just started. It does nothing on a nil q.
func (q *serverQueues) unitStarted() {
	if q == nil {
		return
	}
	q.processor.server.units.Add(1)
	q.processor.wakeUp()
}

// handedOffRun reports whether the server-wide dispatch store holds a task
// of the run, or a worker holds a fresh lease of it, reading by the run's
// attempt key, which names its namespace. A check that fails counts as held.
func (s *Scheduler) handedOffRun(ctx context.Context, _ string, ref ir.DAGRunRef, attempt dagrun.Attempt, status *ir.DAGRunStatus) bool {
	p := s.queueProcessor
	key := queueAttemptKey(ref, attempt, status)
	if key == "" {
		return false
	}
	if p.dispatchTaskStore != nil {
		if pending, err := p.dispatchTaskStore.HasOutstandingAttempt(ctx, key, p.leaseStaleThresholdOrDefault()); err != nil || pending {
			return true
		}
	}
	if p.dagRunLeaseStore != nil {
		lease, err := p.dagRunLeaseStore.Get(ctx, key)
		if errors.Is(err, dispatch.ErrDAGRunLeaseNotFound) {
			return false
		}
		if err != nil {
			return true
		}
		return lease != nil && lease.IsFresh(time.Now().UTC(), p.leaseStaleThresholdOrDefault())
	}
	return false
}

// namespaceRuns returns the run store of the registered namespace with the
// given ID, or nil.
func (s *Scheduler) namespaceRuns(namespaceID string) (*persis.DAGRunRepository, *persis.ProcRepository) {
	if s.units == nil {
		return nil, nil
	}
	if stores, ok := s.units.stores.Get(namespaceID); ok {
		return stores.DAGRunRepository, stores.ProcRepository
	}
	return nil, nil
}

// namespaceContext returns ctx for work done in the namespace with the given
// ID: a unit's run events go to its namespace's event store, as the unit's
// own loops record them.
func (s *Scheduler) namespaceContext(ctx context.Context, namespaceID string) context.Context {
	if namespaceID == "" {
		return ctx
	}
	r, ok := s.units.current()[namespaceID]
	if !ok {
		return ctx
	}
	if source, ok := eventstore.SourceFromContext(ctx); ok && r.scheduler.events != nil {
		return eventstore.WithContext(ctx, r.scheduler.events, source)
	}
	return ctx
}

// start starts the processor once ready closes, until stop. Each namespace's
// unit counts the runs it finds in progress before ready closes, so none
// is admitted past them. It does nothing on a nil q.
func (q *serverQueues) start(ctx context.Context, ready <-chan struct{}) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped || q.waiting {
		return
	}
	q.waiting = true
	q.wg.Go(func() {
		select {
		case <-ready:
		case <-ctx.Done():
			return
		case <-q.quit:
			return
		}
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.stopped {
			return
		}
		watcher := q.store.QueueWatcher(ctx)
		notifyCh, err := watcher.Start(ctx)
		if err != nil {
			logger.Error(ctx, "Failed to watch the queues defined in config.yaml; their runs are admitted on each fallback pass", tag.Error(err))
		} else {
			q.watcher = watcher
		}
		q.processor.Start(ctx, notifyCh)
		q.started = true
	})
}

// stop stops the processor and waits for it. It does nothing on a nil q.
func (q *serverQueues) stop(ctx context.Context) {
	if q == nil {
		return
	}
	q.mu.Lock()
	if !q.stopped {
		q.stopped = true
		close(q.quit)
	}
	q.mu.Unlock()
	q.wg.Wait()
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.started {
		return
	}
	q.started = false
	q.processor.Stop()
	if q.watcher != nil {
		q.watcher.Stop(ctx)
	}
}

// queueSettler moves a namespace's queued items to the store their queue now
// lives in.
type queueSettler interface {
	SettleQueues(ctx context.Context) (int, error)
}

// settleQueues moves the items of the scheduler's namespace whose queue was
// added to or removed from config.yaml since they were queued, so none is
// left where no processor reads it.
func (s *Scheduler) settleQueues(ctx context.Context) {
	settler, ok := s.queueStore.(queueSettler)
	if !ok {
		return
	}
	moved, err := settler.SettleQueues(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to move queued runs whose queue was added to or removed from config.yaml; they stay queued and are moved at the next start",
			tag.Error(err))
	}
	if moved > 0 {
		logger.Info(ctx, "Moved queued runs whose queue was added to or removed from config.yaml", tag.Count(moved))
	}
	s.adoptRunning(ctx)
}

// aliveLister lists the runs whose process is alive in a queue.
type aliveLister interface {
	ListAlive(ctx context.Context, groupName string) ([]ir.DAGRunRef, error)
}

// adoptRunning records each run of the scheduler's namespace running in a
// queue defined in config.yaml as admitted, so a run started before the
// scheduler, or before its queue was added to config.yaml, holds a slot
// until it ends.
func (s *Scheduler) adoptRunning(ctx context.Context) {
	procs, ok := s.procRepository.(aliveLister)
	if s.sharedQueues == nil || !ok || !s.config.Queues.Enabled {
		return
	}
	// The supervisor admits nothing before every unit has counted its runs.
	// A read that keeps failing must not hold the scheduler's start, so the
	// count is tried a few times, and then the failure is logged with what
	// it risks.
	wait := adoptRetryInitial
	var err error
	for attempt := range adoptAttempts {
		if err = s.adopt(ctx, procs); err == nil {
			return
		}
		if attempt == adoptAttempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-s.quit:
			return
		case <-s.stopRetries:
			return
		case <-time.After(wait):
		}
		wait *= 2
	}
	logger.Error(ctx, "Failed to count the runs in progress in the queues defined in config.yaml; until they end, their queues may run more than max_active_runs at once. Check that the scheduler can read the namespace's process directory",
		tag.Error(err))
}

const (
	adoptAttempts     = 3
	adoptRetryInitial = time.Second
)

// adopt records the runs in progress of each queue defined in config.yaml
// as admitted, those it recorded before included. A queue it cannot read
// leaves the others counted.
func (s *Scheduler) adopt(ctx context.Context, procs aliveLister) error {
	var errs []error
	for _, q := range s.config.Queues.Config {
		if err := s.adoptQueue(ctx, procs, q.Name); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// adoptQueue records the runs in progress of the queue name as admitted.
func (s *Scheduler) adoptQueue(ctx context.Context, procs aliveLister, name string) error {
	refs, err := procs.ListAlive(ctx, name)
	if err != nil {
		return fmt.Errorf("read the runs in progress in queue %s: %w", name, err)
	}
	onWorkers, err := s.runsOnWorkers(ctx, name)
	if err != nil {
		return fmt.Errorf("read the runs workers run in queue %s: %w", name, err)
	}
	// Admitted long ago, the run is read as ended as soon as it is.
	adoptedAt := time.Unix(0, 0)
	for _, ref := range append(refs, onWorkers...) {
		run := queuedomain.AdmittedRun{NamespaceID: s.scope.namespaceID, DAGRun: ref, AdmittedAt: adoptedAt}
		if _, err := s.sharedQueues.Admit(ctx, name, run); err != nil {
			return fmt.Errorf("count run %s of %s against queue %s: %w", ref.ID, ref.Name, name, err)
		}
	}
	return nil
}

// runsOnWorkers returns the runs of the scheduler's namespace that workers
// run in the queue, by their fresh leases.
func (s *Scheduler) runsOnWorkers(ctx context.Context, queueName string) ([]ir.DAGRunRef, error) {
	p := s.queueProcessor
	if p == nil || p.dagRunLeaseStore == nil {
		return nil, nil
	}
	leases, err := p.dagRunLeaseStore.ListByQueue(ctx, queueName)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var refs []ir.DAGRunRef
	for _, lease := range leases {
		root := lease.Root.Name == "" || lease.Root == lease.DAGRun
		if root && !lease.Namespace.Library && lease.IsFresh(now, p.leaseStaleThresholdOrDefault()) {
			refs = append(refs, lease.DAGRun)
		}
	}
	return refs, nil
}

// returnUnshared moves the items of a queue config.yaml no longer defines,
// which a process with an older config.yaml wrote, to their namespaces' own
// queues, whose processors take them; the supervisor runs none of them.
func (p *QueueProcessor) returnUnshared(ctx context.Context, queueName string) {
	items, err := p.queueStore.List(ctx, queueName)
	if err != nil {
		logger.Error(ctx, "Failed to read a queue that config.yaml no longer defines", tag.Error(err))
		return
	}
	settled := make(map[string]bool)
	for _, item := range items {
		id := itemNamespace(item)
		if settled[id] {
			continue
		}
		settled[id] = true
		processor, presence := p.server.processorOf(id)
		if presence != unitRunning {
			continue
		}
		if settler, ok := processor.queueStore.(queueSettler); ok {
			if _, err := settler.SettleQueues(ctx); err != nil {
				logger.Error(ctx, "Failed to move runs of a queue that config.yaml no longer defines to their namespace's own queue",
					slog.String("namespace", namespaceLabel(id)), tag.Error(err))
			}
		}
	}
}

// itemNamespace returns the ID of the namespace of an item of the server store.
func itemNamespace(item queuedomain.QueuedItemData) string {
	if p, ok := item.(queuedomain.NamespaceItem); ok {
		return p.NamespaceID()
	}
	return ""
}
