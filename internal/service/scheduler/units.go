// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// One scheduler process schedules every project. The scheduler holds what
// exists once per process, and schedules the default project itself; each
// other project gets a unit, a scheduler built from that project's stores:
//
//	Scheduler     HA lock, health server, service registration, signals,
//	 |            pause flag, restart backoff, cron loop, wake hold
//	 +- default project's entry reader, planner, queues, scanners, monitors
//	 +- projectUnits    follows the registry and the DAG directories
//	     +- unit: weather   (the same, for one project)
//	     +- unit: sim
//
// A unit runs only while the scheduler holds the lock, and ticks when the
// scheduler ticks.

// missingCheckInterval is how often the DAG directories of the projects
// are checked for a project that went missing or came back.
const missingCheckInterval = time.Minute

// scope is what a scheduler schedules: one project's DAGs, where its runs
// write, and the seed of its slots' run IDs.
type scope struct {
	// project names the project, or is "" for the default project, which
	// child processes address unless told otherwise.
	project                string
	projectID              string // The project's ID, or "" for the default project
	dagsDir                string
	logDir                 string
	artifactDir            string
	baseConfig             string
	baseConfigFallback     []string // The base config while baseConfig does not exist
	workspaceBaseConfigDir string
	slotSeed               string
	// displayName reads the project's display name as the registry holds
	// it now, or is nil while projects are off.
	displayName func() string
}

// configScope is the scope of the default project, on the configured paths.
func configScope(cfg *config.Config) scope {
	logDir, artifactDir := runDirs(cfg)
	return scope{
		dagsDir:                cfg.Paths.DAGsDir,
		logDir:                 logDir,
		artifactDir:            artifactDir,
		baseConfig:             cfg.Paths.BaseConfig,
		workspaceBaseConfigDir: cfg.WorkspaceBaseConfigDir(),
		slotSeed:               cfg.Paths.DataDir,
	}
}

// projectScope is the scope of project p, whose stores are given.
func projectScope(p namespace.Namespace, stores *persisfile.NamespaceStores) scope {
	baseConfig, workspaceDir := stores.BaseConfig()
	return scope{
		project:                p.Name,
		projectID:              p.ID,
		dagsDir:                stores.Paths.DAGsDir,
		logDir:                 stores.Paths.LogDir,
		artifactDir:            stores.Paths.ArtifactDir,
		baseConfig:             baseConfig,
		baseConfigFallback:     stores.BaseConfigFallback(),
		workspaceBaseConfigDir: workspaceDir,
		slotSeed:               p.SlotSeed,
	}
}

// dagLoadOptions load a DAG file of sc's project with the project's base
// configs. They bind no calendar, so a calendar file that does not load fails
// only the loads that add one.
func (sc scope) dagLoadOptions() []spec.LoadOption {
	opts := []spec.LoadOption{
		spec.WithoutEval(),
		spec.WithDAGsDir(sc.dagsDir),
		spec.WithWorkspaceBaseConfigDir(sc.workspaceBaseConfigDir),
	}
	if sc.baseConfig != "" {
		opts = append(opts, spec.WithBaseConfig(sc.baseConfig))
	}
	return append(opts, spec.WithBaseConfigFallback(sc.baseConfigFallback...))
}

// newUnit builds the unit of project p from deps. The unit leaves the
// lock, health server, and service registration to s, and keeps s's clock
// and OpenCode host. It replays no missed slot unless projectUnits gives
// it the recovery window of a takeover. A dirless unit is built for a
// project found with no DAG directory, whose DAGs are the files that run
// in place as its; its entry reader reads those alone.
func (s *Scheduler) newUnit(cfg *config.Config, p namespace.Namespace, stores *persisfile.NamespaceStores, deps Dependencies, dirless bool) (*Scheduler, error) {
	sc := projectScope(p, stores)
	if s.units != nil {
		sc.displayName = s.units.displayNameOf(p.Name)
	}
	unit, err := newWithScope(cfg, deps, sc)
	if err != nil {
		return nil, err
	}
	unit.dirless = dirless
	// A project's DAGs missed no slot before it was created. A migrated
	// project's DAGs ran on v2 before, so they keep the whole window.
	if p.MigratedFrom == "" {
		unit.planner.cfg.scheduledSince = p.CreatedAt
	}
	unit.disableHealthServer = true
	unit.serviceRegistry = nil
	unit.SetClock(s.clock)
	unit.dagExecutor.openCodeHost = s.dagExecutor.openCodeHost
	unit.SetAdmission(s.admission)
	unit.queueProcessor.sharedElsewhere = s.serverQueues != nil
	unit.sharedQueues = s.sharedQueues
	if s.units != nil {
		unit.stopRetries = s.units.quit
	}
	unit.lockOwnerLost = s.lockLostError
	unit.planner.cfg.BeforeFlush = s.renewLeaseBeforeFlush
	return unit, nil
}

// projectName names the scheduler's project.
func (s *Scheduler) projectName() string {
	if s.scope.project == "" {
		return namespace.DefaultName
	}
	return s.scope.project
}

// startAsUnit migrates the suspension state of the unit's project and
// starts the unit. The unit's loops run on wg until ctx ends or the unit
// stops.
func (s *Scheduler) startAsUnit(ctx context.Context, wg *sync.WaitGroup) error {
	var state startupState
	err := s.dagRepository.MigrateSuspensionState(ctx)
	if err == nil {
		err = s.startUnit(ctx, wg, &state)
	}
	if err != nil {
		s.cleanupFailedStartup(state)
	}
	return err
}

// projectUnits runs a unit for each registered project other than the
// default one, while the project is not marked deleting and is not missing:
// its DAG directory exists, or a file that runs in place as its does. It
// opens no store: the cache does.
type projectUnits struct {
	// parent is the scheduler the units run in.
	parent *Scheduler
	stores *persisfile.NamespaceStoreCache
	// inPlace records the files that run in place as each project's.
	inPlace namespace.InPlaceRecords
	// open builds the unit of a project, dirless or not.
	open func(ctx context.Context, p namespace.Namespace, stores *persisfile.NamespaceStores, dirless bool) (*Scheduler, error)
	// recheck is how often the DAG directories are checked.
	recheck time.Duration
	// followed, when set, is called after each pass of follow.
	followed func()

	// changed wakes run when the registry changed.
	changed chan struct{}
	// ready closes once the first pass after the registry was heard has
	// started the units it wants.
	ready     chan struct{}
	readyOnce sync.Once
	// quit ends run; done closes when run has stopped every unit.
	quit     chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	// mu guards projects, started, busy, and the changes to missing. A unit joins running under mu,
	// so it never joins after a change that drops its project was heard.
	mu sync.Mutex
	// projects is the registry's content as last heard.
	projects []namespace.Namespace
	// started reports that run started, so stop waits for it.
	started bool
	// busy holds, by project ID, the units starting or stopping, each with
	// a channel that closes when it is done.
	busy map[string]chan struct{}
	// recovery is the window in which the units that start when the
	// scheduler becomes active replay the slots their projects missed; 0
	// once they have started. Only run touches it.
	recovery time.Duration

	// tickMu keeps a unit from stopping during a tick of it, and guards
	// running and each unit's ticked.
	tickMu  sync.Mutex
	running map[string]*unit
	// view is a copy of running, replaced with each change, which readers
	// that must not wait for a tick take without a lock.
	view atomic.Pointer[map[string]*unit]
	// registered holds, by ID, the registered projects other than the
	// default one as last heard; replaced with each change, it is read
	// without a lock.
	registered atomic.Pointer[map[string]registration]
	// displayNames holds the display name of each registered project, the
	// default one included, by its name in lower case; replaced with each
	// change, it is read without a lock.
	displayNames atomic.Pointer[map[string]string]
	// missing holds the projects last found missing, so each change is
	// logged once. Only run changes it, under mu.
	missing map[string]bool
}

// unit is a started unit.
type unit struct {
	scheduler *Scheduler
	stores    *persisfile.NamespaceStores
	ctx       context.Context
	cancel    context.CancelFunc
	loops     sync.WaitGroup
	// ticked is the last tick the unit ran, so no minute runs twice.
	ticked time.Time
	// started is the minute the unit started in; its project was not
	// scheduled before it.
	started time.Time
}

func newProjectUnits(
	parent *Scheduler,
	stores *persisfile.NamespaceStoreCache,
	inPlace namespace.InPlaceRecords,
	open func(ctx context.Context, p namespace.Namespace, stores *persisfile.NamespaceStores, dirless bool) (*Scheduler, error),
) *projectUnits {
	u := &projectUnits{
		parent:  parent,
		stores:  stores,
		inPlace: inPlace,
		open:    open,
		recheck: missingCheckInterval,
		changed: make(chan struct{}, 1),
		ready:   make(chan struct{}),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
		running: make(map[string]*unit),
		missing: make(map[string]bool),
		busy:    make(map[string]chan struct{}),
	}
	stores.OnChange(u.heard)
	return u
}

// heard records the registry's content and wakes run. It returns once the
// units of the projects the content drops or marks deleting have stopped,
// those starting or stopping included, so the cache records their release
// only after that.
func (u *projectUnits) heard(projects []namespace.Namespace) {
	u.mu.Lock()
	u.projects = projects
	u.publishRegistered()
	var gone []string
	for _, id := range slices.Concat(slices.Collect(maps.Keys(u.snapshot())), slices.Collect(maps.Keys(u.busy))) {
		if _, ok := u.wanted(id); !ok {
			gone = append(gone, id)
		}
	}
	u.mu.Unlock()
	u.stopUnits(gone)
	select {
	case u.changed <- struct{}{}:
	default:
	}
}

// registration is how the registry, and the checks of DAG directories,
// last left a project.
type registration struct {
	deleting bool
	missing  bool
}

// displayNameOf returns what reads the display name of the project called
// name as the registry was last heard, or name before the registry holds
// it. It reads nothing while u is nil.
func (u *projectUnits) displayNameOf(name string) func() string {
	return func() string {
		if u != nil {
			if names := u.displayNames.Load(); names != nil {
				if displayName, ok := (*names)[strings.ToLower(name)]; ok {
					return displayName
				}
			}
		}
		return name
	}
}

// registration returns how the project with the given ID was last left,
// and false when the registry does not hold it.
func (u *projectUnits) registration(id string) (registration, bool) {
	if registered := u.registered.Load(); registered != nil {
		r, ok := (*registered)[id]
		return r, ok
	}
	return registration{}, false
}

// awaited returns the IDs of the registered projects, other than the
// default one, neither marked deleting nor found missing.
func (u *projectUnits) awaited() []string {
	var ids []string
	if registered := u.registered.Load(); registered != nil {
		for id, r := range *registered {
			if !r.missing && !r.deleting {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// publishRegistered replaces what registration and awaited read. The caller
// holds mu.
func (u *projectUnits) publishRegistered() {
	displayNames := make(map[string]string, len(u.projects))
	for _, p := range u.projects {
		displayNames[strings.ToLower(p.Name)] = p.DisplayName
	}
	u.displayNames.Store(&displayNames)
	registered := make(map[string]registration, len(u.projects))
	for _, p := range u.projects {
		if !strings.EqualFold(p.Name, namespace.DefaultName) {
			registered[p.ID] = registration{deleting: p.Deleting, missing: u.missing[p.ID]}
		}
	}
	u.registered.Store(&registered)
}

// wanted returns the project with the given ID when it is to have a unit
// by the registry's content. The caller holds mu.
func (u *projectUnits) wanted(id string) (namespace.Namespace, bool) {
	for _, p := range u.projects {
		if p.ID == id {
			return p, !p.Deleting && !strings.EqualFold(p.Name, namespace.DefaultName)
		}
	}
	return namespace.Namespace{}, false
}

// start reads the project registry again, then runs the units on wg until
// ctx ends or stop is called. It returns the error of the read, and does
// nothing on a nil u.
func (u *projectUnits) start(ctx context.Context, wg *sync.WaitGroup) error {
	if u == nil {
		return nil
	}
	// The cache may have read the registry before the scheduler was listed
	// in the service registry, so a delete that read the service registry
	// meanwhile did not wait for it. Reading the registry again now keeps
	// the units off a project marked deleting since.
	if err := u.stores.Refresh(ctx); err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	select {
	case <-u.quit:
		return nil
	default:
	}
	u.started = true
	wg.Go(func() { u.run(ctx) })
	return nil
}

// stop stops every unit and waits until they have stopped. It does nothing
// on a nil u.
func (u *projectUnits) stop() {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.stopOnce.Do(func() { close(u.quit) })
	started := u.started
	u.mu.Unlock()
	if started {
		<-u.done
	}
}

// tick calls fn with each running unit that has not run the tick at
// tickTime, and the minute the unit started in, and records the tick fn
// returns as the unit's last. It does nothing on a nil u.
func (u *projectUnits) tick(tickTime time.Time, fn func(ctx context.Context, unit *Scheduler, started time.Time) time.Time) {
	if u == nil {
		return
	}
	u.tickMu.Lock()
	defer u.tickMu.Unlock()
	for _, r := range u.running {
		if tickTime.After(r.ticked) {
			r.ticked = fn(r.ctx, r.scheduler, r.started)
		}
	}
}

func (u *projectUnits) run(ctx context.Context) {
	defer close(u.done)
	defer u.stopAll()
	ticker := time.NewTicker(u.recheck)
	defer ticker.Stop()
	// Only the units that start with the scheduler replay what a takeover
	// missed: a unit that starts later missed nothing to a failover.
	u.recovery = u.parent.planner.cfg.RecoveryWindow()
	for {
		u.follow(ctx)
		select {
		case <-ctx.Done():
			return
		case <-u.quit:
			return
		case <-u.changed:
		case <-ticker.C:
		}
	}
}

// follow starts and stops units to match the registry, the cache, and the
// DAG directories.
func (u *projectUnits) follow(ctx context.Context) {
	u.mu.Lock()
	projects := u.projects
	u.mu.Unlock()
	if projects != nil {
		defer func() {
			u.recovery = 0
			u.readyOnce.Do(func() { close(u.ready) })
		}()
	}

	stores := make(map[string]*persisfile.NamespaceStores)
	// dirless holds whether each project was found with no DAG directory.
	// A unit is built as its project was found, so a directory that goes
	// meanwhile is not taken for one the in-place check passed.
	dirless := make(map[string]bool)
	var found, noDir []namespace.Namespace
	for _, p := range projects {
		if p.Deleting || strings.EqualFold(p.Name, namespace.DefaultName) {
			continue
		}
		opened, ok := u.stores.Get(p.ID)
		if !ok {
			continue
		}
		found = append(found, p)
		stores[p.ID], dirless[p.ID] = opened, notExist(opened.Paths.DAGsDir)
		if dirless[p.ID] {
			noDir = append(noDir, p)
		}
	}
	inPlace := u.runInPlace(ctx, noDir)
	want := make(map[string]namespace.Namespace)
	for _, p := range found {
		if !u.noteMissing(ctx, p, stores[p.ID], dirless[p.ID] && !inPlace[p.ID]) {
			want[p.ID] = p
		}
	}

	// A dirless unit restarts once its project's DAG directory exists, and
	// the other way round, so it reads the right DAGs.
	var gone []string
	for id, r := range u.snapshot() {
		if _, ok := want[id]; !ok || stores[id] != r.stores || r.scheduler.dirless != dirless[id] {
			gone = append(gone, id)
		}
	}
	u.stopUnits(gone)
	for id, p := range want {
		if u.isRunning(id) || u.stopping() {
			continue
		}
		u.startUnit(ctx, p, stores[id], dirless[id])
	}
	if u.followed != nil {
		u.followed()
	}
}

// noteMissing records whether p is missing, with no DAG directory and no
// file that runs in place as its, logs when that changes, and returns
// missing.
func (u *projectUnits) noteMissing(ctx context.Context, p namespace.Namespace, stores *persisfile.NamespaceStores, missing bool) bool {
	switch was := u.missing[p.ID]; {
	case missing && !was:
		u.mu.Lock()
		u.missing[p.ID] = true
		u.publishRegistered()
		u.mu.Unlock()
		logger.Warn(ctx, "Not scheduling a project with no DAG directory or file that runs in place",
			slog.String("project", p.Name), tag.Dir(stores.Paths.DAGsDir))
	case !missing && was:
		u.mu.Lock()
		delete(u.missing, p.ID)
		u.publishRegistered()
		u.mu.Unlock()
		logger.Info(ctx, "Scheduling a project that is no longer missing",
			slog.String("project", p.Name), tag.Dir(stores.Paths.DAGsDir))
	}
	return missing
}

// runInPlace reports, by ID, which of projects have a file that runs in
// place as theirs, from one read of the records. When the records cannot
// be read, a project counts as having one while its dirless unit runs, so
// a failed read keeps a running dirless unit and starts none.
func (u *projectUnits) runInPlace(ctx context.Context, projects []namespace.Namespace) map[string]bool {
	if u.inPlace == nil || len(projects) == 0 {
		return nil
	}
	names := make([]string, len(projects))
	for i, p := range projects {
		names[i] = p.Name
	}
	files, err := u.inPlace.InPlaceFilesOf(ctx, names)
	found := make(map[string]bool, len(projects))
	if err != nil {
		logger.Warn(ctx, "Failed to read the files that run in place", tag.Error(err))
		u.tickMu.Lock()
		defer u.tickMu.Unlock()
		for _, p := range projects {
			r := u.running[p.ID]
			found[p.ID] = r != nil && r.scheduler.dirless
		}
		return found
	}
	for _, p := range projects {
		found[p.ID] = slices.ContainsFunc(files[p.Name], fileutil.IsFile)
	}
	return found
}

// notExist reports whether path is known not to exist.
func notExist(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func (u *projectUnits) startUnit(ctx context.Context, p namespace.Namespace, stores *persisfile.NamespaceStores, dirless bool) {
	// The check and the mark are one step, so a change that drops the
	// project either finds the unit starting and waits for it, or comes
	// first and the unit does not start.
	done := make(chan struct{})
	u.mu.Lock()
	if _, ok := u.wanted(p.ID); !ok {
		u.mu.Unlock()
		return
	}
	u.busy[p.ID] = done
	u.mu.Unlock()
	defer func() {
		u.mu.Lock()
		if u.busy[p.ID] == done {
			delete(u.busy, p.ID)
		}
		u.mu.Unlock()
		close(done)
	}()

	ctx = logger.WithValues(ctx, slog.String("project", p.Name))
	scheduler, err := u.open(ctx, p, stores, dirless)
	if err != nil {
		logger.Error(ctx, "Failed to build the scheduler unit of a project", tag.Error(err))
		return
	}
	recovery := u.recovery
	scheduler.planner.cfg.RecoveryWindow = func() time.Duration { return recovery }
	// The unit's runs record their events in the unit's project.
	if source, ok := eventstore.SourceFromContext(ctx); ok {
		if scheduler.events == nil {
			logger.Error(ctx, "Failed to start the scheduler unit of a project: its event store is unavailable")
			scheduler.closeDAGExecutor(ctx)
			return
		}
		ctx = eventstore.WithContext(ctx, scheduler.events, source)
	}
	r := &unit{scheduler: scheduler, stores: stores, started: scheduler.clock().Truncate(time.Minute)}
	r.ctx, r.cancel = context.WithCancel(ctx)
	if err := scheduler.startAsUnit(r.ctx, &r.loops); err != nil {
		r.cancel()
		logger.Error(ctx, "Failed to start the scheduler unit of a project", tag.Error(err))
		return
	}

	u.mu.Lock()
	_, ok := u.wanted(p.ID)
	if ok {
		u.tickMu.Lock()
		u.firstTick(r)
		u.running[p.ID] = r
		u.publish()
		u.tickMu.Unlock()
	}
	u.mu.Unlock()
	if !ok {
		u.stopStarted(r)
		return
	}
	logger.Info(ctx, "Started the scheduler unit of a project", tag.Dir(stores.Paths.DAGsDir))
	u.parent.serverQueues.unitStarted()
}

// firstTick runs a new unit's tick of the minute under way, as the
// scheduler's first tick runs it for the default project. While the
// scheduler may not dispatch, or holds its ticks after a wake, the unit
// waits for the scheduler's next tick, which recovers what it missed.
func (u *projectUnits) firstTick(r *unit) {
	if u.parent.leaseExpired(r.ctx) || u.parent.admissionClosed() || u.parent.wakeHeld(r.ctx) {
		return
	}
	r.ticked = r.scheduler.tickUnit(r.ctx, r.scheduler.clock().Truncate(time.Minute))
}

// stopUnits stops the running units with the given IDs, all at once.
func (u *projectUnits) stopUnits(ids []string) {
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() { u.stopUnit(id) })
	}
	wg.Wait()
}

// stopUnit stops the running unit of the project with the given ID. It
// also waits for a unit of the project that is starting or stopping.
func (u *projectUnits) stopUnit(id string) {
	u.mu.Lock()
	u.tickMu.Lock()
	r := u.running[id]
	delete(u.running, id)
	u.publish()
	u.tickMu.Unlock()
	if r == nil {
		busy := u.busy[id]
		u.mu.Unlock()
		if busy != nil {
			<-busy
		}
		return
	}
	done := make(chan struct{})
	u.busy[id] = done
	u.mu.Unlock()

	u.stopStarted(r)
	u.mu.Lock()
	if u.busy[id] == done {
		delete(u.busy, id)
	}
	u.mu.Unlock()
	close(done)
}

// stopStarted stops a started unit and waits for its loops.
func (u *projectUnits) stopStarted(r *unit) {
	// The unit flushes its state as it stops, so stopping must not be cut
	// short by the context that ended it. It first lets the relay's
	// deliveries to its project finish.
	r.scheduler.endRelay()
	stopCtx := context.WithoutCancel(r.ctx)
	r.scheduler.Stop(stopCtx)
	r.cancel()
	r.loops.Wait()
	logger.Info(stopCtx, "Stopped the scheduler unit of a project")
}

// stopAll stops every unit, those a registry change is stopping included,
// and waits until they have stopped.
func (u *projectUnits) stopAll() {
	u.mu.Lock()
	ids := slices.Concat(slices.Collect(maps.Keys(u.snapshot())), slices.Collect(maps.Keys(u.busy)))
	u.mu.Unlock()
	u.stopUnits(ids)
}

// publish replaces the view of the running units. The caller holds
// tickMu.
func (u *projectUnits) publish() {
	view := maps.Clone(u.running)
	u.view.Store(&view)
}

// current returns the running units, read-only, without waiting for a
// tick.
func (u *projectUnits) current() map[string]*unit {
	if view := u.view.Load(); view != nil {
		return *view
	}
	return nil
}

func (u *projectUnits) snapshot() map[string]*unit {
	u.tickMu.Lock()
	defer u.tickMu.Unlock()
	return maps.Clone(u.running)
}

func (u *projectUnits) isRunning(id string) bool {
	u.tickMu.Lock()
	defer u.tickMu.Unlock()
	_, ok := u.running[id]
	return ok
}

func (u *projectUnits) stopping() bool {
	select {
	case <-u.quit:
		return true
	default:
		return false
	}
}
