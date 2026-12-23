// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/humantask"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/persis"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

const (
	// resumeWatchInterval is how often the due watches are settled.
	resumeWatchInterval = 30 * time.Second
	// maxResumeFailures is how many times a watch fails to settle before it
	// is given up. The waits between them double from resumeRetryDelay.
	maxResumeFailures = 6
	resumeRetryDelay  = 30 * time.Second
	// missingExecutableDelay is the wait after a launch that found no Dagu
	// executable.
	missingExecutableDelay = 10 * time.Minute
	// Bounds of the wait for the root of a sub-run to finalize its status
	// before a resume admits it.
	resumeSettleTimeout = 5 * time.Second
	resumeSettlePoll    = 50 * time.Millisecond
)

// errResumeUnclaimed reports a retry that exited before it claimed its run.
var errResumeUnclaimed = errors.New("the retry exited before it claimed the run")

// resumeWatcher resumes the runs whose manual action was stored by a process
// that died before a resume took the run. It reads only the runs that a
// watch names.
type resumeWatcher struct {
	repository *persis.DAGRunRepository
	processes  runProcesses
	queueStore queuedomain.QueueStore
	executor   *DAGExecutor
	// workers tells the workers that are up. Nil starts every resume, which a
	// coordinator then refuses for a missing worker.
	workers *queuedomain.Workers
	// closed reports that the scheduler admits no more runs.
	closed func() bool
	// changed hears of a watch that starts to wait for a worker.
	changed chan struct{}
	// seen holds the workers of the last read by checkWorkers.
	seen []dispatch.WorkerHeartbeatRecord

	mu sync.Mutex
	// states holds what this process knows of the watches it settles, by ID.
	// A pass drops the entries of watches that are gone.
	states map[string]*resumeWatchState
	// settling counts the watches being settled.
	settling sync.WaitGroup
}

// resumeWatchState is the progress of one watch.
type resumeWatchState struct {
	// active is set while the watch is settled, which for a retry on this
	// host lasts until the retry exits.
	active   bool
	failures int
	// next is when a watch that is not settled yet is due again.
	next time.Time
	// parked is set while the resume waits for a worker that is not up.
	parked *parkedResume
}

// parkedResume is a resume that waits for a worker. Until one is up, only the
// workers and the statuses of the two runs are read, not the runs' history.
type parkedResume struct {
	watch dagrun.ResumeWatch
	needs []queuedomain.WorkerNeed
	// missing is the worker that the runs tell.
	missing queuedomain.NoWorkerError
	// root and sub are the attempts whose runs wait. sub is nil for a rejected
	// sub-run, which has ended.
	root, sub dagrun.Attempt
	// rootTells is set when the root is part of the resume, and so tells the
	// wait too.
	rootTells bool
}

// waits reports whether the runs still wait and tell that they wait for a
// worker. A run that was stopped, deleted, or resumed otherwise does not.
func (p *parkedResume) waits(ctx context.Context) bool {
	return (p.sub == nil || stillWaits(ctx, p.sub, true)) && stillWaits(ctx, p.root, p.rootTells)
}

func stillWaits(ctx context.Context, attempt dagrun.Attempt, tells bool) bool {
	status, err := attempt.ReadStatus(ctx)
	return err == nil && status != nil && status.Status == ir.Waiting && (!tells || status.WorkerWait() != nil)
}

func (s *Scheduler) startResumeWatcher(ctx context.Context) {
	if s.dagRunRepository.ResumeWatches() == nil {
		return
	}
	w := &resumeWatcher{
		repository: s.dagRunRepository,
		processes:  runProcesses{s.queueProcessor.procRepository},
		queueStore: s.queueStore,
		executor:   s.queueProcessor.dagExecutor,
		closed:     s.admissionClosed,
		changed:    make(chan struct{}, 1),
	}
	if store := s.queueProcessor.workerHeartbeatStore; store != nil {
		w.workers = &queuedomain.Workers{
			Heartbeats: store, Certificates: s.workerCertificates,
			OtherNamespace: s.queueProcessor.dispatchScope != (dispatch.NamespaceScope{}),
		}
	}
	ticker := time.NewTicker(resumeWatchInterval)
	defer ticker.Stop()
	w.pass(ctx, time.Now())
	for {
		// No signal tells that a worker registers, so a wait for one reads the
		// heartbeats as often as a parked queue scan does.
		var workersDue <-chan time.Time
		if w.waitsForWorker() {
			workersDue = time.After(queueProcessMinInterval)
		}
		select {
		case <-ticker.C:
			w.pass(ctx, time.Now())
		case <-workersDue:
			w.checkWorkers(ctx)
		case <-w.changed:
		case <-s.quit:
			return
		case <-ctx.Done():
			return
		}
	}
}

// pass starts to settle each watch that is due at now and not settled yet.
func (w *resumeWatcher) pass(ctx context.Context, now time.Time) {
	if w.closed() {
		return
	}
	watches, err := w.repository.ResumeWatches().List(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to list resume watches", tag.Error(err))
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	states := make(map[string]*resumeWatchState, len(watches))
	for _, watch := range watches {
		state := w.states[watch.ID]
		if state == nil {
			state = &resumeWatchState{next: watch.Due}
		}
		states[watch.ID] = state
		if state.active || now.Before(state.next) {
			continue
		}
		if state.parked != nil && state.parked.waits(ctx) {
			continue
		}
		w.start(ctx, watch, state)
	}
	w.states = states
}

// start settles watch in the background. The caller holds the lock.
func (w *resumeWatcher) start(ctx context.Context, watch dagrun.ResumeWatch, state *resumeWatchState) {
	state.active, state.parked = true, nil
	w.settling.Go(func() { w.settleSafely(ctx, watch, state) })
}

// waitsForWorker reports whether a resume waits for a worker that is not up.
func (w *resumeWatcher) waitsForWorker() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, state := range w.states {
		if state.parked != nil {
			return true
		}
	}
	return false
}

// checkWorkers reads the workers once, and starts to settle each watch whose
// workers are up now, or that misses another worker than its runs tell.
func (w *resumeWatcher) checkWorkers(ctx context.Context) {
	if w.closed() {
		return
	}
	records, err := w.workers.Heartbeats.List(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to list worker heartbeats", tag.Error(err))
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	previous := w.seen
	w.seen = records
	for _, state := range w.states {
		if state.parked == nil {
			continue
		}
		err := w.workers.Missing(ctx, records, previous, state.parked.needs...)
		if missing, ok := errors.AsType[*queuedomain.NoWorkerError](err); !ok || !missing.Same(state.parked.missing) {
			w.start(ctx, state.parked.watch, state)
		}
	}
}

func (w *resumeWatcher) settleSafely(ctx context.Context, watch dagrun.ResumeWatch, state *resumeWatchState) {
	ctx = logger.WithValues(ctx, tag.DAG(watch.DAGRun.Name), tag.RunID(watch.DAGRun.ID))
	settled, err := func() (settled bool, err error) {
		defer func() {
			if r := recover(); r != nil {
				err = panicToError(r)
			}
		}()
		return w.settle(ctx, watch)
	}()

	parked := w.park(ctx, watch, err)

	w.mu.Lock()
	state.active = false
	switch {
	case err == nil:
	case errors.Is(err, launcher.ErrExecutableMissing):
		// A missing executable says nothing about the run, so it does not
		// count as a failure.
		state.next = time.Now().Add(missingExecutableDelay)
		logger.Error(ctx, "A resumed DAG run waits because the Dagu executable does not exist; restart the scheduler", tag.Error(err))
	case parked != nil || queuedomain.RefusedShortfall(err) != queuedomain.NoShortfall:
		// Nor does a missing worker, which may be started on demand: the next
		// pass looks again.
		state.parked = parked
		logger.Info(ctx, "A resumed DAG run waits for a worker", tag.Error(err))
	default:
		state.failures++
		if state.failures < maxResumeFailures {
			state.next = time.Now().Add(resumeRetryDelay << (state.failures - 1))
			logger.Warn(ctx, "Failed to resume a DAG run after its manual action; trying again later", tag.Error(err), tag.Attempt(state.failures))
			break
		}
		settled = true
		logger.Error(ctx, "Gave up resuming a DAG run after its manual action. The action stays stored; retry the DAG run, or the next step of the sub DAG run, to continue it",
			tag.Error(err), tag.Attempt(state.failures))
	}
	w.mu.Unlock()

	if parked != nil {
		select {
		case w.changed <- struct{}{}:
		default:
		}
	}
	if !settled {
		return
	}
	if err := w.repository.ResumeWatches().Remove(context.WithoutCancel(ctx), watch.ID); err != nil {
		logger.Error(ctx, "Failed to remove a resume watch", tag.Error(err))
	}
}

// park records on the runs of watch that they wait for a worker when err, the
// error of their resume, tells so. It returns the resume to park, or nil when
// err does not tell the worker to wait for: a coordinator that refuses a
// resume although a worker is up is asked again.
func (w *resumeWatcher) park(ctx context.Context, watch dagrun.ResumeWatch, err error) *parkedResume {
	wait, ok := errors.AsType[*pathresume.WorkerWait](err)
	if !ok {
		return nil
	}
	if err := wait.Record(ctx, w.repository); err != nil {
		logger.Warn(ctx, "Failed to record that a resumed DAG run waits for a worker", tag.Error(err))
		return nil
	}
	if len(wait.Needs) == 0 {
		return nil
	}
	root, rootStatus, rootErr := w.read(ctx, ir.DAGRunRef{}, watch.Root)
	sub, subStatus, subErr := w.read(ctx, watch.Root, watch.DAGRun)
	if rootErr != nil || subErr != nil || root == nil || sub == nil {
		return nil
	}
	if subStatus.Status == ir.Rejected {
		sub = nil
	}
	return &parkedResume{
		watch: watch, needs: wait.Needs, missing: *wait.Missing,
		root: root, sub: sub, rootTells: rootStatus.WorkerWait() != nil,
	}
}

// settle resumes the run of watch when its status shows the action and no
// resume took it. It reports whether the watch is done; one that is not is
// read again on a later pass.
func (w *resumeWatcher) settle(ctx context.Context, watch dagrun.ResumeWatch) (bool, error) {
	attempt, status, err := w.read(ctx, watch.Root, watch.DAGRun)
	if err != nil {
		return false, err
	}
	if status == nil || status.AttemptID != watch.AttemptID {
		// The run is gone, or a later attempt took the action.
		return true, nil
	}
	if watch.Root.Zero() {
		return w.settleRoot(ctx, watch, attempt, status)
	}
	return w.settleSubRun(ctx, watch, attempt, status)
}

// read returns the latest attempt of run, stored under root when root is
// set, and its status, or nil for a run or a status that does not exist.
func (w *resumeWatcher) read(ctx context.Context, root, run ir.DAGRunRef) (dagrun.Attempt, *ir.DAGRunStatus, error) {
	var (
		attempt dagrun.Attempt
		err     error
	)
	if root.Zero() {
		attempt, err = w.repository.FindAttempt(ctx, run)
	} else {
		attempt, err = w.repository.FindSubAttempt(ctx, root, run.ID)
	}
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("find DAG run %s: %w", run, err)
	}
	status, err := attempt.ReadStatusUncached(ctx)
	if errors.Is(err, dagrun.ErrNoStatusData) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read DAG run %s: %w", run, err)
	}
	return attempt, status, nil
}

// settleRoot queues the resume of a root run, which its queue then places as
// any other. It also finishes a resume that was admitted and never queued or
// launched.
func (w *resumeWatcher) settleRoot(ctx context.Context, watch dagrun.ResumeWatch, attempt dagrun.Attempt, status *ir.DAGRunStatus) (bool, error) {
	admitted := status.Status == ir.Queued && status.Resume
	if !admitted && (!resumeOwed(status, watch) || !humanStepsReady(status, watch)) {
		return true, nil
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return false, fmt.Errorf("read the DAG: %w", err)
	}
	logger.Info(ctx, "Resuming a DAG run whose manual action was stored without a resume")
	if admitted && status.ResumeAdmission == nil {
		name := status.ProcGroup
		if name == "" {
			name = dag.ProcGroup()
		}
		return true, w.queueStore.Enqueue(ctx, name, queuedomain.PriorityOf(status), status.DAGRun())
	}
	queued, err := queuedomain.EnqueueRetry(ctx, w.repository, w.queueStore, dag, status, queuedomain.EnqueueRetryOptions{
		Resume: true, Processes: w.processes,
	})
	// A run that was admitted already may be past its queue. One that was
	// waiting and was not queued is read again.
	return err == nil && (queued || admitted), ignoreStale(err)
}

// settleSubRun continues a sub-run, with the ancestors that wait on it, while
// its root waits.
func (w *resumeWatcher) settleSubRun(ctx context.Context, watch dagrun.ResumeWatch, attempt dagrun.Attempt, status *ir.DAGRunStatus) (bool, error) {
	_, root, err := w.read(ctx, ir.DAGRunRef{}, watch.Root)
	if err != nil {
		return false, err
	}
	if root == nil {
		return true, nil
	}
	if abandonedAdmission(root) {
		if root, err = w.reopen(ctx, watch.Root, root); err != nil || root == nil {
			return false, err
		}
	}
	switch root.Status { //nolint:exhaustive // Every other status is an ended root.
	case ir.Waiting:
	case ir.Running, ir.Queued, ir.NotStarted:
		// The root's own attempt may continue the sub-run. The watch stays
		// until the sub-run or the root shows how that ended.
		return false, nil
	default:
		// A sub-run of a root that ended does not resume.
		return true, w.endAdmitted(ctx, watch.Root, status)
	}

	if status.Status == ir.Queued && status.Resume {
		if !abandonedAdmission(status) {
			return false, nil
		}
		if status, err = w.reopen(ctx, watch.Root, status); err != nil || status == nil {
			return false, err
		}
	}
	rejected := status.Status == ir.Rejected && watch.WhenReady
	if !rejected && (!resumeOwed(status, watch) || !humanStepsReady(status, watch)) {
		return true, nil
	}
	logger.Info(ctx, "Resuming a sub DAG run whose manual action was stored without a resume")
	leaf := dagrun.RetryLeafResume
	if rejected {
		leaf = dagrun.RetryLeafReuse
	}
	resumed, err := w.resumeAlongPath(ctx, watch, status, leaf)
	if err != nil {
		return false, ignoreStale(err)
	}
	if resumed || rejected {
		return true, nil
	}

	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return false, fmt.Errorf("read the DAG: %w", err)
	}
	launched := false
	err = w.resumer().ResumeAlone(ctx, watch.Root, dag, status, func(ctx context.Context, admission *queuedomain.RetryAdmission) error {
		launched = true
		return w.launch(ctx, dag, admission.Status, admission, manualResume{root: watch.Root})
	})
	return err == nil && launched, ignoreStale(err)
}

func (w *resumeWatcher) resumer() pathresume.Resumer {
	return pathresume.Resumer{
		Repository: w.repository,
		Processes:  w.processes,
		Settle: func(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
			return queuedomain.Settle(ctx, w.processes, attempt, status, resumeSettleTimeout, resumeSettlePoll)
		},
		Workers:   w.workers,
		AnyWorker: w.executor.goesToAnyWorker,
	}
}

func (w *resumeWatcher) resumeAlongPath(ctx context.Context, watch dagrun.ResumeWatch, status *ir.DAGRunStatus, leaf dagrun.RetryLeaf) (bool, error) {
	return w.resumer().Resume(ctx, watch.Root, status.DAGRunID, watch.Step, leaf, func(ctx context.Context, plan *pathresume.Plan) error {
		return w.launch(ctx, plan.RootDAG, plan.Status, plan, manualResume{path: plan.Path, owner: plan.Owner})
	})
}

// launch continues the admitted checkpoint status. No queue item carries a
// sub-run or a retry path, so it starts the retry itself: it returns once the
// coordinator took the run or the retry on this host exited. It fails when no
// retry claimed the checkpoint, which the resumer then restores.
func (w *resumeWatcher) launch(
	ctx context.Context,
	dag *ir.DAG,
	status *ir.DAGRunStatus,
	admission interface{ Rollback(context.Context) error },
	resume manualResume,
) error {
	if w.executor.distributedRun(ctx, dag, status) {
		return w.executor.executeResume(ctx, dag, status, resume)
	}
	err := w.executor.executeResume(ctx, dag, status, resume)
	rollbackErr := admission.Rollback(context.WithoutCancel(ctx))
	switch {
	case errors.Is(rollbackErr, queuedomain.ErrRetryStaleLatest):
		// A retry claimed the run, whose status holds the outcome.
		return nil
	case err == nil:
		err = errResumeUnclaimed
	}
	return errors.Join(err, rollbackErr)
}

// abandonedAdmission reports whether status is a checkpoint that a process
// admitted to launch its retry itself, and that no retry claimed in the time
// it had. A checkpoint with a ResumeAdmission belongs to its queue.
func abandonedAdmission(status *ir.DAGRunStatus) bool {
	if status.Status != ir.Queued || !status.Resume || status.ResumeAdmission != nil {
		return false
	}
	queuedAt, err := time.Parse(time.RFC3339Nano, status.QueuedAt)
	return err != nil || time.Since(queuedAt) >= dagrun.ResumeWatchDelay
}

// reopen makes the abandoned checkpoint status wait again, so that it can be
// resumed or stopped as before it was admitted. It returns nil when the run
// left the checkpoint meanwhile.
func (w *resumeWatcher) reopen(ctx context.Context, root ir.DAGRunRef, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
	return w.changeAdmitted(ctx, root, status, func(latest *ir.DAGRunStatus) {
		latest.Status, latest.Resume, latest.QueuedAt = ir.Waiting, false, ""
	})
}

// endAdmitted ends status when it is a checkpoint left queued, which
// stopping its root could not end.
func (w *resumeWatcher) endAdmitted(ctx context.Context, root ir.DAGRunRef, status *ir.DAGRunStatus) error {
	if status.Status != ir.Queued || !status.Resume {
		return nil
	}
	_, err := w.changeAdmitted(ctx, root, status, func(latest *ir.DAGRunStatus) {
		dagrun.AbortWaiting(latest, stringutil.FormatTime(time.Now()))
	})
	return err
}

func (w *resumeWatcher) changeAdmitted(ctx context.Context, root ir.DAGRunRef, status *ir.DAGRunStatus, change func(*ir.DAGRunStatus)) (*ir.DAGRunStatus, error) {
	var options persis.DAGRunCompareAndSwapOptions
	if root != status.DAGRun() {
		options.RootDAGRun = root
	}
	latest, swapped, err := w.repository.CompareAndSwapLatestAttemptStatus(ctx, status.DAGRun(), status.AttemptID, ir.Queued,
		func(latest *ir.DAGRunStatus) error {
			if latest.QueuedAt != status.QueuedAt || latest.ResumeAdmission != nil {
				return queuedomain.ErrRetryStaleLatest
			}
			change(latest)
			return nil
		}, options)
	if err != nil || !swapped {
		return nil, ignoreStale(err)
	}
	return latest, nil
}

// resumeOwed reports whether status, the waiting status of the run of watch,
// holds the action that the watch guards.
func resumeOwed(status *ir.DAGRunStatus, watch dagrun.ResumeWatch) bool {
	if status.Status != ir.Waiting {
		return false
	}
	node, err := status.NodeByName(watch.Step)
	return err == nil && node.Status != ir.NodeWaiting
}

// humanStepsReady reports whether the run of watch goes on now that the
// action is stored.
func humanStepsReady(status *ir.DAGRunStatus, watch dagrun.ResumeWatch) bool {
	if !watch.WhenReady {
		return true
	}
	if watch.Root.Zero() {
		return humantask.ApprovalResumeReady(status)
	}
	// A sub-run resumes only after every manual step is resolved.
	return !slices.ContainsFunc(status.Nodes, func(node *ir.Node) bool { return node.Status == ir.NodeWaiting })
}

// ignoreStale drops the error of a run that changed since it was read, which
// a later pass reads again.
func ignoreStale(err error) error {
	if errors.Is(err, queuedomain.ErrRetryStaleLatest) {
		return nil
	}
	return err
}

// runProcesses tells whether a process runs a run, whichever attempt it runs.
type runProcesses struct {
	processes interface {
		IsRunAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef) (bool, error)
	}
}

func (p runProcesses) IsAttemptAlive(ctx context.Context, group string, run ir.DAGRunRef, _ string) (bool, error) {
	return p.processes.IsRunAlive(ctx, group, run)
}
