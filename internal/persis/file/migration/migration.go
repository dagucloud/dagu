// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package migration moves v2 state into the state directories of namespaces
// on the first start, and on the first start of a release that plans more
// moves. One process migrates under a lock; every other
// process waits for it.
//
//	<data_dir>/migration/
//	├── .dagu_lock/     held by the process that migrates
//	├── plan.json       the moves and their version, written before the first move
//	├── moved.log       the index of each finished move
//	├── installing.log  the index of each copy, before it takes its destination's name
//	├── status.json     progress, and the version of a finished migration
//	└── before-v3/      the copy of v2's settings for dagu migrate undo
package migration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	"github.com/dagucloud/dagu/v3/internal/workspace"
)

const (
	dirName = "migration"

	// pollInterval is how often a process checks again what it waits for:
	// the lock, v2 processes, or free space.
	pollInterval = time.Second
	// lockStaleThreshold frees the lock of a process killed while it
	// migrates, so the next start resumes.
	lockStaleThreshold = 30 * time.Second
	// statusEvery is how many moves pass between two writes of the status
	// that waiting processes report.
	statusEvery = 100
	// planVersion identifies the moves that this release plans. A release
	// that plans moves an earlier one did not make raises it, so the
	// migration runs again where the earlier one finished. Version 1 planned
	// no moves; version 2 moves the default namespace's state; version 3
	// makes each workspace a namespace and moves its DAGs' state on into it;
	// version 4 gives each such namespace its workspace's settings and grants
	// and puts the logs of sub-DAG runs beside their records; version 5
	// moves the items of the queues defined in config.yaml from the default
	// namespace's queues into the server-wide store; version 6 moves each
	// workspace's connections into its namespace, and those of DAGs without
	// a workspace label into the default namespace; version 7 renames the
	// hidden folder in which v2.32 kept the state of a path set apart;
	// version 8 gives each namespace made from a workspace a base.yaml.
	planVersion = 8
	// firstPlanVersion is the first version that plans moves. Each version
	// from it to planVersion is planned in turn, once the one before it is
	// finished, since each moves state that the one before placed.
	firstPlanVersion = 2
)

// Phase is a stage of the migration.
type Phase string

const (
	// phaseStarting is reported until the migrating process writes its
	// first status.
	phaseStarting Phase = "starting"
	// phaseWaitingForV2 waits while a v2 scheduler or coordinator is live.
	phaseWaitingForV2 Phase = "waiting-for-v2"
	// phaseStoppingRuns cancels the runs whose process is live and waits
	// for those processes to exit.
	phaseStoppingRuns Phase = "stopping-runs"
	// phaseWaitingForRuns waits, cancelling none, until no run's process is
	// live.
	phaseWaitingForRuns Phase = "waiting-for-runs"
	// phaseWaitingForLegacyRuns waits until no run is live in the state
	// that an earlier release left, whose runs cannot be cancelled.
	phaseWaitingForLegacyRuns Phase = "waiting-for-legacy-runs"
	// phasePlanning follows the waits until the first move, while the
	// migration records its report and plans its moves.
	phasePlanning Phase = "planning"
	// phaseMoving moves state.
	phaseMoving Phase = "moving"
	// phaseWaitingForSpace waits for free space to copy state.
	phaseWaitingForSpace Phase = "waiting-for-space"
	// phaseDone reports that the state is migrated.
	phaseDone Phase = "done"
)

// Progress reports how far the migration has come.
type Progress struct {
	Phase Phase `json:"phase"`
	// WaitingFor names each live v2 scheduler and coordinator, or each run
	// whose process has not exited yet.
	WaitingFor []string `json:"waitingFor,omitempty"`
	Moved      int      `json:"moved"`
	Total      int      `json:"total"`
	// Space describes the copy that waits for free space.
	Space *SpaceShortage `json:"space,omitempty"`
}

// SpaceShortage names a file system that lacks the free space a copy needs.
type SpaceShortage struct {
	Path   string `json:"path"`
	Needed uint64 `json:"neededBytes"`
	Free   uint64 `json:"freeBytes"`
}

// Migrator migrates the state of one paths.data_dir. Progress may be called
// while Run runs, and several processes may each run a Migrator on the same
// directory.
type Migrator struct {
	journal  journal
	lock     dirlock.DirLock
	services serviceregistry.ServiceRegistry
	mover    mover
	runs     Runs
	// planMoves returns the moves of a plan version. It runs once per
	// version, under the lock, before the first move of that version.
	planMoves func(ctx context.Context, version int) ([]move, error)
	// pollTicks returns the ticks on which a waiting process checks again,
	// and a function that stops them.
	pollTicks func() (<-chan time.Time, func())
	// now returns the current time, by which held judges the age of the
	// last renewal of the lock.
	now func() time.Time
	// afterMove, when set by tests, runs after each move and before the
	// journal records it.
	afterMove func(index int) error
	// beforeRecordCopy, when set by tests, runs before the journal records
	// a copy as installing.
	beforeRecordCopy func(index int) error
	// finished is the last plan version that the journal records as
	// finished. Only the process that holds the lock sets it.
	finished int
	// held fences the writes a planner makes: it fails once this process
	// lost the lock. It is set while the process holds the lock.
	held func() error
	// fromV2 reports that the data directory held v2 state. Only the
	// process that holds the lock sets it.
	fromV2 *bool
	// hasV2Records reports whether a user, API key, or v2 workspace that
	// its store can read exists, which only an install that ran before
	// holds when migration starts.
	hasV2Records func(context.Context) bool
	// runsDirs are v2's directories of run records, ephemeral ones too.
	runsDirs []string
	// dataDir holds the namespace registry.
	dataDir string
	// restored are the stores that the copy for dagu migrate undo holds.
	restored []restoreStore
	// restoreKept are the paths that the copy leaves out of a store: those
	// that the moves leave in place, and the journal, which holds the copy.
	restoreKept []string
	// renameLegacy gives the state that an earlier release left the names
	// that this one uses.
	renameLegacy func(ctx context.Context, held func() error) error
	// legacyRuns lists the runs whose process is live in the state that an
	// earlier release left under those names.
	legacyRuns func(ctx context.Context) ([]string, error)
	// report builds the report of the migration from the install as it is;
	// runs lists the runs that the migration cancelled.
	report func(ctx context.Context, runs AttentionGroup) (*Report, error)
	// cancelled names the runs that the migration cancelled. Only the
	// process that holds the lock sets it.
	cancelled []string
	// claimed is called once Run finds the lock held, by this process or
	// another, or nil.
	claimed func()
	// waitChanged is called when Run begins or stops to wait for another
	// process that migrates, or nil. waiting is what it was told last.
	waitChanged func(waiting bool)
	waiting     bool
	// cancelRuns is set once CancelRuns is called.
	cancelRuns atomic.Bool

	mu       sync.Mutex
	progress Progress
}

// Runs is how a Migrator makes sure that no run's process is live before it
// moves state.
type Runs struct {
	// check returns the runs whose process is live, and the runs cancelled
	// so far.
	check func(context.Context) (live, cancelled []string, err error)
	phase Phase
	// waiting is logged whenever the runs waited for change.
	waiting string
	// refuse makes Run fail in place of the waits for v2 and its runs;
	// check then returns the runs that a migration would cancel.
	refuse bool
	// onCancel, when set, takes the place of these Runs once CancelRuns is
	// called.
	onCancel *Runs
}

// StopRuns cancels each run whose process is live and waits for those
// processes to exit. stop cancels each such run, once per run, as dagu stop
// does, and returns the runs whose process has not exited yet and every run
// it has cancelled so far, those on workers included.
func StopRuns(stop func(context.Context) (live, cancelled []string, err error)) Runs {
	return Runs{
		check:   stop,
		phase:   phaseStoppingRuns,
		waiting: "Waiting for cancelled runs to exit before migrating state to namespaces",
	}
}

// AwaitRuns cancels no run: it waits until live, which returns the runs
// whose process is live, returns none. Once CancelRuns is called, it goes on
// as StopRuns(stop) does.
func AwaitRuns(live func(context.Context) ([]string, error), stop func(context.Context) (live, cancelled []string, err error)) Runs {
	cancelling := StopRuns(stop)
	return Runs{
		check: func(ctx context.Context) ([]string, []string, error) {
			runs, err := live(ctx)
			return runs, nil, err
		},
		phase:    phaseWaitingForRuns,
		waiting:  "Waiting for runs to finish before migrating state to namespaces",
		onCancel: &cancelling,
	}
}

// RefuseRuns cancels no run and waits for nothing of v2: while a run that
// active returns, a v2 scheduler or coordinator, or a run that an earlier
// release started is active, Run fails with an error that names them and
// what to do, and migrates nothing. active returns each run that StopRuns
// would cancel. Run still waits while another process migrates.
func RefuseRuns(active func(context.Context) ([]string, error)) Runs {
	return Runs{
		check: func(ctx context.Context) ([]string, []string, error) {
			runs, err := active(ctx)
			return runs, nil, err
		},
		refuse: true,
	}
}

// move moves the file or directory From to To.
type move struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// New returns the Migrator of cfg's paths.data_dir. services lists the live
// schedulers and coordinators, each of which is a v2 process while the
// migration is not done, since a v3.0 process registers only after it.
// Before it moves anything, the Migrator waits, as runs states, until no
// run's process is live. A Migrator that only reports Done needs neither.
func New(cfg *config.Config, services serviceregistry.ServiceRegistry, runs Runs) *Migrator {
	dir := filepath.Join(cfg.Paths.DataDir, dirName)
	m := &Migrator{
		journal:   journal{dir: dir},
		lock:      newLock(dir),
		services:  services,
		mover:     newMover(),
		runs:      runs,
		pollTicks: newPollTicker,
		now:       time.Now,
		progress:  Progress{Phase: phaseStarting},

		hasV2Records: v2RecordsReader(cfg),
		runsDirs:     v2RunsDirs(cfg),
		dataDir:      cfg.Paths.DataDir,
		restored:     restoreStores(cfg),
		restoreKept:  append(keptPaths(cfg, persisfile.DefaultNamespaceV2StateDirs(cfg), -1), dir),
		renameLegacy: func(ctx context.Context, held func() error) error {
			return renameLegacyLayout(ctx, cfg, held)
		},
		legacyRuns: func(ctx context.Context) ([]string, error) {
			return legacyLiveRuns(ctx, cfg)
		},
		report: func(ctx context.Context, runs AttentionGroup) (*Report, error) {
			return buildReport(ctx, cfg, runs)
		},
	}
	// The planner asks the mover, which tests replace, which paths share a
	// file system.
	m.planMoves = versionPlanner(cfg,
		func(a, b string) (bool, error) { return m.mover.sameFileSystem(a, b) },
		func() error {
			if m.held == nil {
				return fmt.Errorf("plan the migration: %w", dirlock.ErrLockNotHeld)
			}
			return m.held()
		})
	return m
}

// newLock returns the migration lock in the journal directory dir.
func newLock(dir string) dirlock.DirLock {
	return dirlock.New(dir, &dirlock.LockOptions{
		StaleThreshold:   lockStaleThreshold,
		ObserveHeartbeat: true,
	})
}

func newPollTicker() (<-chan time.Time, func()) {
	ticker := time.NewTicker(pollInterval)
	return ticker.C, ticker.Stop
}

// Done reports whether the state is migrated, up to the moves that this
// release plans and the names it gives the state. It fails, saying why and
// what to do, while dagu migrate undo gives the data back to v2 and after
// it did. It changes nothing on disk.
func (m *Migrator) Done() (bool, error) {
	status, found, err := m.journal.readStatus()
	if err != nil || !found {
		return false, err
	}
	if err := m.refuseReturned(status); err != nil || !status.done() {
		return false, err
	}
	legacy, err := legacyLayout(m.dataDir)
	return !legacy, err
}

// Progress returns the progress of the migration, whichever process runs it.
func (m *Migrator) Progress() Progress {
	m.mu.Lock()
	defer m.mu.Unlock()
	progress := m.progress
	progress.WaitingFor = slices.Clone(progress.WaitingFor)
	if cancel := m.runs.onCancel; cancel != nil && m.cancelRuns.Load() && progress.Phase == m.runs.phase {
		progress.Phase = cancel.phase
	}
	return progress
}

// Run returns once the state is migrated, by this process under the lock or
// by another one it waits for. A migration that a killed process left
// resumes where it stopped. Run waits while a v2 scheduler or coordinator is
// live, unless runs refuse, and while a copy lacks free space, until ctx
// ends. It fails as Done does for data that dagu migrate undo gives back.
func (m *Migrator) Run(ctx context.Context) error {
	ticks, stop := m.pollTicks()
	defer stop()
	defer m.setWaiting(false)

	waitLogged := false
	for {
		if done, err := m.checkDone(); err != nil || done {
			return err
		}
		// Taking the lock creates files, so a process that refuses checks
		// first. Only TryLock tells whether a lock that is there is stale.
		if m.runs.refuse && !fileutil.IsDir(filepath.Join(m.journal.dir, dirlock.LockDirectoryName)) {
			if err := m.refuseActive(ctx); err != nil {
				return err
			}
		}
		err := m.lock.TryLock()
		if err == nil {
			m.setWaiting(false)
			m.claim()
			return m.migrateLocked(ctx, ticks)
		}
		if !errors.Is(err, dirlock.ErrLockConflict) {
			return fmt.Errorf("take the migration lock: %w", err)
		}
		m.claim()
		m.setWaiting(true)
		if !waitLogged {
			logger.Info(ctx, "Waiting for another process to migrate state to namespaces",
				tag.Dir(m.journal.dir))
			waitLogged = true
		}
		if err := waitTick(ctx, ticks); err != nil {
			return err
		}
	}
}

// OnClaim makes Run call claimed once it holds the migration lock or finds
// that another process holds it, so that no process can begin the
// migration after that while the holder lives. Run does not call it when
// the state is migrated before then. Call OnClaim before Run.
func (m *Migrator) OnClaim(claimed func()) {
	m.claimed = claimed
}

// OnWait makes Run call changed with true when it begins to wait for
// another process that migrates, and with false before it stops waiting.
// Call OnWait before Run.
func (m *Migrator) OnWait(changed func(waiting bool)) {
	m.waitChanged = changed
}

func (m *Migrator) setWaiting(waiting bool) {
	if m.waitChanged != nil && m.waiting != waiting {
		m.waiting = waiting
		m.waitChanged(waiting)
	}
}

// CancelRuns makes a Migrator of AwaitRuns go on as one of StopRuns from its
// next check: it cancels each run whose process is live, and waits for those
// processes to exit. Progress reports the runs as stopping at once. Later
// calls change nothing, and a Migrator of StopRuns or RefuseRuns ignores it.
// It may be called while Run runs.
func (m *Migrator) CancelRuns() {
	m.cancelRuns.Store(true)
}

// claim calls the function that OnClaim set, the first time only.
func (m *Migrator) claim() {
	if claimed := m.claimed; claimed != nil {
		m.claimed = nil
		claimed()
	}
}

// checkDone reads the status that the migrating process writes, so this
// process reports it while it waits.
func (m *Migrator) checkDone() (bool, error) {
	status, found, err := m.journal.readStatus()
	if err != nil || !found {
		return false, err
	}
	if err := m.refuseReturned(status); err != nil {
		return false, err
	}
	if !status.done() {
		// Only the process that holds the lock keeps the status up to date.
		// One that ended before it was done tells nothing about this start.
		if holder, err := m.lock.Info(); err != nil || holder == nil || m.lock.IsHeldByMe() {
			status.Progress = Progress{Phase: phaseStarting}
		}
		m.setProgress(status.Progress)
		return false, nil
	}
	m.setProgress(status.Progress)
	legacy, err := legacyLayout(m.dataDir)
	return !legacy, err
}

func (m *Migrator) migrateLocked(ctx context.Context, ticks <-chan time.Time) error {
	held, stopRenewing := m.keepLock(ctx)
	m.held = held
	defer func() {
		m.held = nil
		stopRenewing()
		_ = m.lock.Unlock()
	}()

	// Another process may have finished between the check and the lock.
	if done, err := m.checkDone(); err != nil || done {
		return err
	}
	status, found, err := m.journal.readStatus()
	if err != nil {
		return err
	}
	m.finished, m.fromV2 = status.Version, status.FromV2
	// A release with namespaces that finished a migration here before the
	// moves of the default namespace's state were planned ran with namespaces
	// on, so the accounts and runs since then are no v2 evidence: the
	// origin is unknown, and access stays as namespaces give it.
	if found && status.Phase == phaseDone && status.Version < firstPlanVersion && m.fromV2 == nil {
		unknown := false
		m.fromV2 = &unknown
	}
	if m.runs.refuse {
		// Run took over a stale lock without a check, or v2 started since.
		if err := m.refuseActive(ctx); err != nil {
			return err
		}
	} else {
		if err := m.waitForV2(ctx, ticks, held); err != nil {
			return err
		}
		if err := m.waitForRuns(ctx, ticks, held); err != nil {
			return err
		}
		if err := m.waitForLegacyRuns(ctx, ticks, held); err != nil {
			return err
		}
	}
	// A release with projects finished the moves; only their names are left.
	if found && status.done() {
		if err := m.renameLegacy(ctx, held); err != nil {
			return err
		}
		// A wait above published its progress in place of the finished status.
		return m.publishHeld(status.Progress, held)
	}
	if err := m.publishHeld(Progress{Phase: phasePlanning}, held); err != nil {
		return err
	}
	if err := m.saveRestorePoint(ctx, ticks, status, found, held); err != nil {
		return err
	}
	if err := m.recordReport(ctx, held); err != nil {
		return err
	}
	// moves counts the moves of every plan, so an install with nothing to
	// move logs nothing at info level.
	moves := 0
	for {
		plan, err := m.loadOrPlan(ctx, max(m.finished+1, firstPlanVersion), held)
		if err != nil {
			return err
		}
		// The plan of the default namespace's state records whether v2 left
		// state here. A plan an earlier release recorded without it shows
		// an upgrade only through the runs it moves: accounts made since
		// may come from a release with namespaces.
		if plan.Version == firstPlanVersion && m.fromV2 == nil {
			m.fromV2 = plan.FromV2
			if plan.FromV2 == nil {
				held, err := m.heldV2State(ctx, plan, false, false)
				if err != nil {
					return err
				}
				// Without runs the origin stays unknown, and the namespaces
				// made of v2 workspaces decide it.
				if held {
					m.fromV2 = &held
				}
			}
		}
		progress, err := m.makeMoves(ctx, ticks, plan.Moves, held)
		if err != nil {
			return err
		}
		moves += len(plan.Moves)
		m.finished = plan.Version
		if plan.Version >= planVersion {
			// The plan may be one a release with projects left, whose
			// moves kept its names.
			if err := m.renameLegacy(ctx, held); err != nil {
				return err
			}
			// The origin is fixed when migration finishes, so a namespace
			// deleted later does not change it.
			if m.fromV2 == nil {
				migrated, err := hasMigratedNamespace(ctx, m.dataDir)
				if err != nil {
					return err
				}
				m.fromV2 = &migrated
			}
			progress.Phase = phaseDone
			if err := m.publishHeld(progress, held); err != nil {
				return err
			}
			if moves > 0 {
				logger.Info(ctx, "Migrated state to namespaces", slog.Int("moves", moves))
			}
			m.logReport(ctx)
			m.logUndo(ctx)
			return nil
		}
		// A plan of an earlier version is finished; plan the next one. The
		// status records the finished version before its plan goes, so a
		// crash in between plans the next version, not this one again.
		logger.Debug(ctx, "Planning the next moves of the migration",
			slog.Int("from-version", plan.Version), slog.Int("version", planVersion))
		if err := m.publishHeld(progress, held); err != nil {
			return err
		}
		if err := m.journal.reset(); err != nil {
			return err
		}
	}
}

// makeMoves makes each move that the journal does not record, and returns
// the progress once all are made.
func (m *Migrator) makeMoves(ctx context.Context, ticks <-chan time.Time, moves []move, held func() error) (Progress, error) {
	moved, err := m.journal.readMoved(len(moves))
	if err != nil {
		return Progress{}, err
	}
	installing, err := m.journal.readInstalling(len(moves))
	if err != nil {
		return Progress{}, err
	}
	progress := Progress{Phase: phaseMoving, Moved: len(moved), Total: len(moves)}
	// floors holds, by destination, the space a copy needs at least, learned
	// when its file system filled up during the copy.
	floors := make(map[string]uint64)
	if err := m.waitForSpace(ctx, ticks, pendingMoves(moves, moved, 0), floors, progress, held); err != nil {
		return Progress{}, err
	}
	if err := m.publishHeld(progress, held); err != nil {
		return Progress{}, err
	}
	if len(moves) > 0 {
		logger.Info(ctx, "Migrating state to namespaces",
			slog.Int("moves", len(moves)), slog.Int("done", len(moved)))
	}

	for i := 0; i < len(moves); {
		if _, ok := moved[i]; ok {
			i++
			continue
		}
		if err := ctx.Err(); err != nil {
			return Progress{}, err
		}
		_, recorded := installing[i]
		err := m.moveOne(ctx, i, moves[i], recorded, held)
		if isNoSpace(err) {
			// The estimate fell short, another writer took the room, or the
			// journal's file system is full.
			err = m.waitAfterFull(ctx, ticks, moves[i], err, pendingMoves(moves, moved, i), floors, progress, held)
			if err != nil {
				return Progress{}, err
			}
			if err := m.publishHeld(progress, held); err != nil {
				return Progress{}, err
			}
			continue
		}
		if err != nil {
			return Progress{}, err
		}
		i++
		progress.Moved++
		if progress.Moved%statusEvery != 0 {
			m.setProgress(progress)
		} else if err := m.publishHeld(progress, held); err != nil {
			return Progress{}, err
		}
	}
	return progress, nil
}

// moveOne makes the move at index and records it in the journal. recorded
// reports that the journal records the move's copy as installing.
func (m *Migrator) moveOne(ctx context.Context, index int, mv move, recorded bool, held func() error) error {
	install := installRecord{
		recorded: recorded,
		record: func() error {
			if m.beforeRecordCopy != nil {
				if err := m.beforeRecordCopy(index); err != nil {
					return err
				}
			}
			return m.journal.markInstalling(index)
		},
	}
	if err := m.mover.move(ctx, mv, install, held); err != nil {
		return fmt.Errorf("move %s to %s: %w", mv.From, mv.To, err)
	}
	if m.afterMove != nil {
		if err := m.afterMove(index); err != nil {
			return err
		}
	}
	return m.journal.markMoved(index)
}

// keepLock renews the lock until stop is called, so a long migration keeps
// it. held fences each step that changes state: it refuses once this process
// lost the lock, or once its last renewal is three quarters of the stale
// threshold old, before a waiting process could judge the lock stale.
func (m *Migrator) keepLock(ctx context.Context) (held func() error, stop func()) {
	var renewedAt atomic.Int64
	renewedAt.Store(m.now().UnixNano())
	ctx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(lockStaleThreshold / 4)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				start := m.now()
				if err := m.lock.Heartbeat(ctx); err != nil {
					logger.Warn(ctx, "Failed to renew the migration lock", tag.Error(err))
					continue
				}
				renewedAt.Store(start.UnixNano())
			}
		}
	}()
	held = func() error {
		renewed := time.Unix(0, renewedAt.Load())
		if m.now().Sub(renewed) > lockStaleThreshold*3/4 || !m.lock.IsHeldByMe() {
			return fmt.Errorf("lost the migration lock: %w", dirlock.ErrLockNotHeld)
		}
		return nil
	}
	stop = func() {
		cancel()
		<-stopped
	}
	return held, stop
}

// waitForV2 returns once no v2 scheduler or coordinator is live. A v2
// server has no service registry entry, so stopping it is the operator's
// step. It returns an error once this process loses the lock: after the
// process that took it over finishes, the live schedulers are v3.0 ones.
func (m *Migrator) waitForV2(ctx context.Context, ticks <-chan time.Time, held func() error) error {
	var reported []string
	for {
		if err := held(); err != nil {
			return err
		}
		live, err := m.liveV2(ctx)
		if err != nil {
			return err
		}
		if len(live) == 0 {
			return nil
		}
		if !slices.Equal(live, reported) {
			logger.Info(ctx, "Waiting for v2 processes to stop before migrating state to namespaces",
				slog.Any("processes", live))
			if err := m.publishHeld(Progress{Phase: phaseWaitingForV2, WaitingFor: live}, held); err != nil {
				return err
			}
			reported = live
		}
		if err := waitTick(ctx, ticks); err != nil {
			return err
		}
	}
}

// waitForRuns returns once no run's process is live, so no process writes
// the state while it moves. It fails once ctx ends, even when the last run
// has just exited, so a stop during the wait moves nothing.
func (m *Migrator) waitForRuns(ctx context.Context, ticks <-chan time.Time, held func() error) error {
	var reported Progress
	for {
		if err := held(); err != nil {
			return err
		}
		runs := m.runs
		if runs.onCancel != nil && m.cancelRuns.Load() {
			runs = *runs.onCancel
		}
		live, cancelled, err := runs.check(ctx)
		if err != nil {
			return fmt.Errorf("check the runs whose process is live: %w", err)
		}
		m.cancelled = cancelled
		if len(live) == 0 {
			return ctx.Err()
		}
		if runs.phase != reported.Phase || !slices.Equal(live, reported.WaitingFor) {
			logger.Info(ctx, runs.waiting, slog.Any("runs", live))
			reported = Progress{Phase: runs.phase, WaitingFor: live}
			if err := m.publishHeld(reported, held); err != nil {
				return err
			}
		}
		if err := waitTick(ctx, ticks); err != nil {
			return err
		}
	}
}

// waitForLegacyRuns returns once no run is live in the state that an earlier
// release left, so no run writes under a name that the migration replaces.
// It cancels none, since this release cannot address them.
func (m *Migrator) waitForLegacyRuns(ctx context.Context, ticks <-chan time.Time, held func() error) error {
	var reported []string
	for {
		if err := held(); err != nil {
			return err
		}
		live, err := m.legacyRuns(ctx)
		if err != nil {
			return fmt.Errorf("check the runs whose process is live: %w", err)
		}
		if len(live) == 0 {
			return ctx.Err()
		}
		if !slices.Equal(live, reported) {
			logger.Info(ctx, "Waiting for runs that an earlier release started to finish before "+
				"renaming their state to namespaces; stopping a run's process lets migration go on",
				slog.Any("runs", live))
			if err := m.publishHeld(Progress{Phase: phaseWaitingForLegacyRuns, WaitingFor: live}, held); err != nil {
				return err
			}
			reported = live
		}
		if err := waitTick(ctx, ticks); err != nil {
			return err
		}
	}
}

// refuseActive returns an *activeError that names each live v2 scheduler
// and coordinator, each run that the migration would cancel, and each live
// run that an earlier release started, or nil when there is none.
func (m *Migrator) refuseActive(ctx context.Context) error {
	v2, err := m.liveV2(ctx)
	if err != nil {
		return err
	}
	runs, _, err := m.runs.check(ctx)
	if err != nil {
		return fmt.Errorf("check the runs whose process is live: %w", err)
	}
	legacy, err := m.legacyRuns(ctx)
	if err != nil {
		return fmt.Errorf("check the runs whose process is live: %w", err)
	}
	if len(v2)+len(runs)+len(legacy) == 0 {
		return nil
	}
	return &activeError{dataDir: m.dataDir, v2: v2, runs: runs, legacy: legacy}
}

func (m *Migrator) liveV2(ctx context.Context) ([]string, error) {
	var live []string
	for _, name := range []serviceregistry.ServiceName{
		serviceregistry.ServiceNameScheduler,
		serviceregistry.ServiceNameCoordinator,
	} {
		members, err := m.services.GetServiceMembers(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("list live %s processes: %w", name, err)
		}
		for _, member := range members {
			live = append(live, fmt.Sprintf("%s %s on %s", name, member.ID, member.Host))
		}
	}
	slices.Sort(live)
	return live, nil
}

// loadOrPlan returns the plan of an earlier attempt, which an earlier
// release may have made, or plans the moves of version and records them
// before the first one.
func (m *Migrator) loadOrPlan(ctx context.Context, version int, held func() error) (planFile, error) {
	plan, found, err := m.journal.readPlan()
	if err != nil || found {
		return plan, err
	}
	// The moves are planned in the layout of namespaces, so a release with
	// projects that left no plan has its names replaced first.
	if err := m.renameLegacy(ctx, held); err != nil {
		return planFile{}, err
	}
	moves, err := m.planMoves(ctx, version)
	if err != nil {
		return planFile{}, fmt.Errorf("plan the migration: %w", err)
	}
	if err := checkPlan(moves); err != nil {
		return planFile{}, err
	}
	plan = planFile{Version: version, Moves: moves}
	if version == firstPlanVersion {
		fromV2, err := m.heldV2State(ctx, plan, true, true)
		if err != nil {
			return planFile{}, err
		}
		plan.FromV2 = &fromV2
	}
	if err := held(); err != nil {
		return planFile{}, err
	}
	if err := m.journal.writePlan(plan); err != nil {
		return planFile{}, err
	}
	return plan, nil
}

// checkPlan refuses a plan that would stop partway or lose state, before any
// move is made:
//   - a destination that exists, which its move would refuse;
//   - a path, source or destination or the staging copy of a destination,
//     that names another path of the plan again or lies in one, so that one
//     move would change or discard what another moves, or create the
//     destination another finds.
func checkPlan(moves []move) error {
	paths := make(map[string]string, 3*len(moves))
	for _, mv := range moves {
		for _, path := range []string{mv.From, mv.To, mv.To + copySuffix} {
			key := planKey(path)
			if other, dup := paths[key]; dup {
				return fmt.Errorf("plan the migration: %s and %s name one path", other, path)
			}
			paths[key] = path
		}
		found, err := exists(mv.To)
		switch {
		case err != nil:
			return fmt.Errorf("plan the migration: %w", err)
		case found:
			return fmt.Errorf("plan the migration: %s already exists", mv.To)
		}
	}
	for _, mv := range moves {
		for _, path := range []string{mv.From, mv.To} {
			key := planKey(path)
			for parent := filepath.Dir(key); parent != key; key, parent = parent, filepath.Dir(parent) {
				if other, ok := paths[parent]; ok {
					return fmt.Errorf("plan the migration: %s lies in %s", path, other)
				}
			}
		}
	}
	return nil
}

// planKey returns the key under which checkPlan compares path. The file
// systems of macOS and Windows ignore case by default, so there two paths
// that differ in case only name one entry.
func planKey(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

// pendingMoves returns the moves from index from on that the journal does
// not record.
func pendingMoves(moves []move, moved map[int]struct{}, from int) []move {
	var pending []move
	for i := from; i < len(moves); i++ {
		if _, ok := moved[i]; !ok {
			pending = append(pending, moves[i])
		}
	}
	return pending
}

// waitForSpace returns once every copy the pending moves need fits in the
// free space of its file system. Until then it moves nothing.
func (m *Migrator) waitForSpace(
	ctx context.Context, ticks <-chan time.Time, pending []move, floors map[string]uint64,
	progress Progress, held func() error,
) error {
	copies, err := m.mover.pendingCopies(pending, floors, held)
	if err != nil {
		return err
	}
	return m.awaitSpace(ctx, ticks, copies, progress, held)
}

// awaitSpace returns once each of copies fits in the free space of its file
// system.
func (m *Migrator) awaitSpace(ctx context.Context, ticks <-chan time.Time, copies []pendingCopy, progress Progress, held func() error) error {
	if len(copies) == 0 {
		return nil
	}
	var reported *SpaceShortage
	for {
		if err := held(); err != nil {
			return err
		}
		shortage, err := m.mover.shortage(copies)
		if err != nil {
			return err
		}
		if shortage == nil {
			return nil
		}
		if reported == nil || *reported != *shortage {
			logger.Warn(ctx, "Waiting for free space to copy state",
				tag.Path(shortage.Path),
				slog.Uint64("needed-bytes", shortage.Needed),
				slog.Uint64("free-bytes", shortage.Free))
			if err := m.publishShortage(progress, shortage, held); err != nil {
				return err
			}
			reported = shortage
		}
		if err := waitTick(ctx, ticks); err != nil {
			return err
		}
	}
}

// waitAfterFull waits after a file system filled up during the move of mv:
// at least one tick, and, when moveErr reports that the copy filled the file
// system of mv.To, until that one has more room than the copy ran out of.
// Any other write that found its file system full, such as the journal's,
// sets no floor, since the destination is not what lacks room.
func (m *Migrator) waitAfterFull(
	ctx context.Context, ticks <-chan time.Time, mv move, moveErr error, pending []move,
	floors map[string]uint64, progress Progress, held func() error,
) error {
	if errors.Is(moveErr, errCopyFull) {
		free, err := m.mover.freeSpace(mv.To)
		if err != nil {
			return fmt.Errorf("check free space for %s: %w", mv.To, err)
		}
		floors[mv.To] = free + free/4 + allocationUnit
		shortage := &SpaceShortage{Path: filepath.Dir(mv.To), Needed: floors[mv.To], Free: free}
		logger.Warn(ctx, "File system filled up while migrating state; waiting for free space",
			tag.Path(shortage.Path), slog.Uint64("free-bytes", free))
		if err := m.publishShortage(progress, shortage, held); err != nil {
			return err
		}
	} else {
		logger.Warn(ctx, "File system filled up while migrating state; retrying", tag.Error(moveErr))
	}
	if err := waitTick(ctx, ticks); err != nil {
		return err
	}
	return m.waitForSpace(ctx, ticks, pending, floors, progress, held)
}

func (m *Migrator) publishShortage(progress Progress, shortage *SpaceShortage, held func() error) error {
	progress.Phase = phaseWaitingForSpace
	progress.Space = shortage
	return m.publishHeld(progress, held)
}

// publishHeld records progress for this process and, while it holds the
// lock, writes it for the processes that wait, with the last finished plan
// version. A process that lost the lock writes nothing, so it never
// replaces the status of the one that took the lock over.
func (m *Migrator) publishHeld(progress Progress, held func() error) error {
	if err := held(); err != nil {
		return err
	}
	m.setProgress(progress)
	return m.journal.writeStatus(statusFile{Progress: progress, Version: m.finished, FromV2: m.fromV2})
}

// heldV2State reports whether the data directory held v2 state when
// migration started: a run that plan moves, or, when accounts is set, a
// user, API key, or v2 workspace, which a fresh install creates only after
// migration. A move's destination counts only when destinations is set: a
// release with namespaces may have written runs there since.
func (m *Migrator) heldV2State(ctx context.Context, plan planFile, accounts, destinations bool) (bool, error) {
	if accounts && m.hasV2Records(ctx) {
		return true, nil
	}
	// Of the state that moves, a run that the run store finds in v2's run
	// directory is v2's mark: a log, a backup, or another file a deployment
	// placed is not.
	for _, mv := range plan.Moves {
		for _, dir := range m.runsDirs {
			var layout []string
			switch {
			case planKey(mv.From) == planKey(dir):
				layout = runLayout
			case planKey(filepath.Dir(mv.From)) == planKey(dir):
				layout = runLayout[1:]
			default:
				continue
			}
			roots := []string{mv.From}
			if destinations {
				roots = append(roots, mv.To)
			}
			for _, root := range roots {
				if hasRun(ctx, root, layout) {
					return true, nil
				}
				if err := ctx.Err(); err != nil {
					return false, err
				}
			}
		}
	}
	return false, nil
}

// runLayout is where the run store finds runs below its directory:
// <DAG>/dag-runs/YYYY/MM/DD/dag-run_....
var runLayout = []string{
	"*", "dag-runs", "[0-9][0-9][0-9][0-9]", "[0-9][0-9]", "[0-9][0-9]", filedagrun.DAGRunDirPrefix + "*",
}

// hasRun reports whether root holds, at layout below it, a run with an
// attempt whose status reads. It stops at the first such run, skips a
// directory that cannot be read, so the check never stops a migration,
// and stops when ctx ends.
func hasRun(ctx context.Context, root string, layout []string) bool {
	if ctx.Err() != nil {
		return false
	}
	if len(layout) == 0 {
		return hasReadableAttempt(ctx, root)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if ok, err := filepath.Match(layout[0], entry.Name()); err != nil || !ok {
			continue
		}
		path := filepath.Join(root, entry.Name())
		// A link to a directory counts as the directory.
		if !entry.IsDir() {
			if info, err := os.Stat(path); err != nil || !info.IsDir() {
				continue
			}
		}
		if hasRun(ctx, path, layout[1:]) {
			return true
		}
	}
	return false
}

// hasReadableAttempt reports whether the run in dir has an attempt whose
// status reads, skipping each one that does not.
func hasReadableAttempt(ctx context.Context, dir string) bool {
	run, err := filedagrun.NewDAGRun(dir)
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() || !filedagrun.IsAttemptDirName(entry.Name()) {
			continue
		}
		attempt, err := run.AttemptByDir(entry.Name(), nil)
		if err != nil {
			continue
		}
		if status, err := attempt.ReadStatus(ctx); err == nil && status.DAGRunID != "" {
			return true
		}
	}
	return false
}

// v2RecordsReader returns a check for a user, API key, or v2 workspace in
// the stores of cfg. Only a record the store reads counts, and an account
// with a namespace grant, which only a release with namespaces gives, does
// not; a stray or
// unreadable file, or a store that cannot open, counts as none, so the
// check never stops migration.
func v2RecordsReader(cfg *config.Config) func(context.Context) bool {
	return func(ctx context.Context) bool {
		server := persisfile.NewServerStores(cfg)
		if cfg.Paths.UsersDir != "" {
			if users, err := server.UserStore(); err == nil {
				list, err := users.List(ctx)
				if err == nil && slices.ContainsFunc(list, func(u *auth.User) bool { return u.ID != "" && u.Username != "" && len(u.NamespaceGrants) == 0 }) {
					return true
				}
			}
		}
		if cfg.Paths.APIKeysDir != "" {
			if keys, err := server.APIKeyStore(); err == nil {
				list, err := keys.List(ctx)
				if err == nil && slices.ContainsFunc(list, func(k *auth.APIKey) bool { return k.ID != "" && k.Name != "" && len(k.NamespaceGrants) == 0 }) {
					return true
				}
			}
		}
		if cfg.Paths.WorkspacesDir == "" {
			return false
		}
		// A record without an ID, such as a hand-made backup, is no
		// workspace v2 made.
		workspaces, err := server.WorkspaceStore()
		if err != nil {
			return false
		}
		list, err := workspaces.List(ctx)
		return err == nil && slices.ContainsFunc(list, func(ws *workspace.Workspace) bool { return ws.ID != "" && ws.Name != "" })
	}
}

// v2RunsDirs returns v2's directories of run records of cfg.
func v2RunsDirs(cfg *config.Config) []string {
	if cfg.Paths.DAGRunsDir == "" {
		return nil
	}
	return []string{cfg.Paths.DAGRunsDir, persisfile.EphemeralDAGRunsDir(cfg.Paths.DAGRunsDir)}
}

// UpgradedFromV2 reports whether the data directory of cfg was migrated
// from a v2 install, as opposed to made by a release with namespaces. It is
// false until migration finishes.
func UpgradedFromV2(cfg *config.Config) (bool, error) {
	status, found, err := (journal{dir: filepath.Join(cfg.Paths.DataDir, dirName)}).readStatus()
	if err != nil || !found || !status.done() {
		return false, err
	}
	if status.FromV2 != nil {
		return *status.FromV2, nil
	}
	// A release that did not record it migrated this directory; a namespace
	// made from a v2 workspace marks the upgrade.
	return hasMigratedNamespace(context.Background(), cfg.Paths.DataDir)
}

// hasMigratedNamespace reports whether the registry in dataDir holds a
// namespace made from a v2 workspace.
func hasMigratedNamespace(ctx context.Context, dataDir string) (bool, error) {
	namespaces, err := namespaceregistry.New(dataDir).List(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(namespaces, func(p namespace.Namespace) bool { return p.MigratedFrom != "" }), nil
}

func (m *Migrator) setProgress(progress Progress) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.progress = progress
}

func waitTick(ctx context.Context, ticks <-chan time.Time) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ticks:
		return nil
	}
}
