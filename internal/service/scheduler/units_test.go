// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

// The scheduler runs a unit for each registered project other than the
// default one, from the project's own stores, without a restart: while the
// project is not marked deleting and its DAG directory exists. A unit runs
// the slots of the minute it starts in, as the scheduler's first tick runs
// the default project's, and each later tick of the scheduler ticks it.
func TestProjectUnitsFollowRegistry(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	weather, sim := f.create(t, "weather"), f.create(t, "sim")
	require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.ProjectsDir, sim.Name)))
	f.writeDAG(t, weather, "forecast")

	f.registry.show(f.defaults, weather, sim)
	f.requireRunning(t, weather.ID)
	assert.False(t, f.units.isRunning(sim.ID), "a project whose DAG directory is missing")
	assert.Equal(t, "weather/forecast", f.nextRun(t), "the slot of the minute the unit starts in")

	f.process.runTickSafely(context.Background(), time.Now().Truncate(time.Minute).Add(time.Minute))
	assert.Equal(t, "weather/forecast", f.nextRun(t), "the slot of the scheduler's next tick")

	f.writeDAG(t, sim, "auction")
	f.requireRunning(t, sim.ID)

	deleting := weather
	deleting.Deleting = true
	f.registry.show(f.defaults, deleting, sim)
	assert.False(t, f.units.isRunning(weather.ID), "a project marked deleting stops before the change is followed")

	require.NoError(t, os.RemoveAll(filepath.Join(f.cfg.Paths.ProjectsDir, sim.Name)))
	require.Eventually(t, func() bool { return !f.units.isRunning(sim.ID) },
		5*time.Second, 10*time.Millisecond, "a project whose DAG directory is gone")
}

// A unit that starts while the service admits no run fires no schedule, on
// its first tick or on the scheduler's later ones.
func TestProjectUnitsHoldTicksWhileAdmissionClosed(t *testing.T) {
	t.Parallel()
	f := newIdleUnitsFixture(t, 0)
	gate := new(intake.Gate)
	gate.Close("Dagu is stopping and admits no new runs")
	f.process.admission = gate
	f.startUnits(t)
	weather := f.create(t, "weather")
	f.writeDAG(t, weather, "forecast")

	f.registry.show(f.defaults, weather)
	f.requireRunning(t, weather.ID)
	f.process.runTickSafely(context.Background(), time.Now().Truncate(time.Minute).Add(time.Minute))

	require.Never(t, func() bool { return len(f.runs) > 0 }, 200*time.Millisecond, 20*time.Millisecond)
}

// Units that start read the registry again: a project marked deleting since
// the cache last heard of the registry, as before the scheduler was listed
// in the service registry, gets no unit, and its release is recorded.
func TestProjectUnitsStartFromFreshRegistry(t *testing.T) {
	t.Parallel()
	f := newIdleUnitsFixture(t, 0)
	weather := f.create(t, "weather")
	f.writeDAG(t, weather, "forecast")
	released := make(chan []string, 10)
	f.onRelease = func(marks []string) { released <- marks }
	f.registry.show(f.defaults, weather)

	deleting, err := projectregistry.New(f.cfg.Paths.DataDir).SetDeleting(context.Background(), weather.ID, true)
	require.NoError(t, err)
	f.registry.list(f.defaults, deleting)
	f.startUnits(t)

	var marks []string
	for len(released) > 0 {
		marks = <-released
	}
	assert.Contains(t, marks, deleting.DeleteMark, "the release is recorded as the units start")
	f.awaitPasses(t, 2)
	assert.False(t, f.units.isRunning(weather.ID))
}

// A project whose DAG directory does not exist is not missing while a file
// that runs in place as its exists, as for a v2 workspace that migration
// made a project. Its unit restarts to read the directory once it exists,
// restarts to read none once the directory goes while the file stays, and
// stops once the file is gone too, even with a directory in its place.
func TestProjectUnitsRunInPlaceProject(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	billing, file := f.migrate(t, "billing", "invoices")
	dir := filepath.Join(f.cfg.Paths.ProjectsDir, billing.Name)
	require.NoDirExists(t, dir)

	f.registry.show(f.defaults, billing)
	f.requireDirless(t, billing.ID, true)

	f.writeDAG(t, billing, "ledger")
	assert.Equal(t, "billing/ledger", f.nextRun(t), "the slot of the minute the restarted unit starts in")
	f.requireDirless(t, billing.ID, false)

	require.NoError(t, fileutil.RemoveAll(dir))
	f.requireDirless(t, billing.ID, true)

	require.NoError(t, fileutil.Remove(file))
	require.NoError(t, os.Mkdir(file, 0o750))
	require.Eventually(t, func() bool { return !f.units.isRunning(billing.ID) },
		5*time.Second, 10*time.Millisecond, "a project whose file that runs in place is gone")
}

// A unit is built as its project was found when the registry was followed:
// a project whose DAG directory goes as its unit is built, and which has no
// file that runs in place, gets no unit that reads no DAG.
func TestProjectUnitsDirectoryGoesWhileStarting(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	weather := f.create(t, "weather")
	dir := filepath.Join(f.cfg.Paths.ProjectsDir, weather.Name)
	read, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.onOpen = func(project.Project) { assert.NoError(t, fileutil.RemoveAll(dir)) }
	// The next pass reads the records, as the directory is gone, and waits
	// there before it can stop a unit.
	var once sync.Once
	f.inPlace.onRead = func() {
		once.Do(func() { close(read) })
		<-release
	}

	f.registry.show(f.defaults, weather)
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no pass followed the registry after the unit was built")
	}
	assert.False(t, f.units.isRunning(weather.ID))
}

// A pass reads the records of the files that run in place once, whatever
// the number of projects with no DAG directory, as Spec 102 bounds the
// reads of the registry by process, not by project.
func TestProjectUnitsReadInPlaceOncePerPass(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	billing, _ := f.migrate(t, "billing", "invoices")
	sales, _ := f.migrate(t, "sales", "orders")
	ops, _ := f.migrate(t, "ops", "backups")
	f.registry.show(f.defaults, billing, sales, ops)
	for _, p := range []project.Project{billing, sales, ops} {
		f.requireRunning(t, p.ID)
	}

	f.awaitPasses(t, 1)
	reads, passes := f.inPlace.reads.Load(), f.passCount.Load()
	f.awaitPasses(t, 10)
	reads, passes = f.inPlace.reads.Load()-reads, f.passCount.Load()-passes
	// A pass under way at either count adds at most one read.
	assert.LessOrEqual(t, reads, passes+1, "%d reads in %d passes", reads, passes)
}

// A failed read of the records of the files that run in place keeps a
// running dirless unit and starts none, so a missing project stays
// stopped, and a project whose DAG directory goes stops as before.
func TestProjectUnitsInPlaceReadFails(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	billing, _ := f.migrate(t, "billing", "invoices")
	sim, weather := f.create(t, "sim"), f.create(t, "weather")
	require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.ProjectsDir, sim.Name)))
	f.registry.show(f.defaults, billing, sim, weather)
	f.requireRunning(t, billing.ID)
	f.requireRunning(t, weather.ID)

	f.inPlace.fail.Store(true)
	require.NoError(t, fileutil.RemoveAll(filepath.Join(f.cfg.Paths.ProjectsDir, weather.Name)))
	f.awaitPasses(t, 2)
	assert.True(t, f.units.isRunning(billing.ID), "a running dirless unit")
	assert.False(t, f.units.isRunning(sim.ID), "a missing project")
	assert.False(t, f.units.isRunning(weather.ID), "a project whose DAG directory is gone")
}

// A project with no DAG directory schedules the files that run in place
// as its, as for a v2 workspace that migration made a project, so none of
// its DAGs stops being scheduled at the upgrade.
func TestProjectUnitsScheduleFilesInPlace(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	billing, file := f.migrate(t, "billing", "invoices")
	require.NoError(t, os.WriteFile(file, []byte("schedule: \"* * * * *\"\nsteps:\n  - run: echo ok\n"), 0o600))

	f.registry.show(f.defaults, billing)
	f.requireDirless(t, billing.ID, true)
	assert.Equal(t, "billing/invoices", f.nextRun(t), "the slot of the minute the unit starts in")
}

// After a takeover, a unit replays the slots its project missed within the
// scheduler's recovery window, as the default project does (Spec 085).
func TestProjectUnitsReplayAfterTakeover(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 10*time.Minute)
	weather := f.create(t, "weather")
	f.writeDAG(t, weather, "forecast")
	f.saveLastTick(t, weather, "forecast", time.Now().Truncate(time.Minute).Add(-5*time.Minute))

	f.registry.show(f.defaults, weather)
	f.requireRunning(t, weather.ID)
	for {
		if run := f.nextRun(t); run == "weather/forecast catch-up" {
			return
		}
	}
}

// A unit that starts after the scheduler became active replays no slot,
// even after a takeover: only the units that start with the scheduler
// replay what the failover missed.
func TestProjectUnitsStartedLaterReplayNothing(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 10*time.Minute)
	sim := f.create(t, "sim")
	f.registry.show(f.defaults, sim)
	f.requireRunning(t, sim.ID)

	weather := f.create(t, "weather")
	f.writeDAG(t, weather, "forecast")
	f.saveLastTick(t, weather, "forecast", time.Now().Truncate(time.Minute).Add(-5*time.Minute))
	f.registry.show(f.defaults, sim, weather)
	f.requireRunning(t, weather.ID)
	assert.Equal(t, "weather/forecast", f.nextRun(t), "the slot of the minute the unit starts in")
	f.process.runTickSafely(context.Background(), time.Now().Truncate(time.Minute).Add(time.Minute))
	assert.Equal(t, "weather/forecast", f.nextRun(t), "the slot of the scheduler's next tick")
	assert.Empty(t, f.queuedRuns(), "a catch-up run of a unit started after the takeover")
}

// A project the registry marks deleting is recorded as released only once
// its unit has stopped, also while the unit is still starting or already
// stopping when the change comes.
func TestProjectUnitsReleaseAfterUnitStops(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		// hold makes the unit of p hold in that step until released fires.
		hold func(f *unitsFixture, p project.Project, released <-chan struct{})
		// begin brings the unit of p into that step.
		begin func(t *testing.T, f *unitsFixture, p project.Project)
	}{
		{
			name: "starting",
			hold: func(f *unitsFixture, p project.Project, released <-chan struct{}) {
				f.onOpen = holdFor(p, released)
			},
			begin: func(_ *testing.T, f *unitsFixture, p project.Project) {
				f.registry.show(f.defaults, p)
			},
		},
		{
			name: "stopping",
			hold: func(f *unitsFixture, p project.Project, released <-chan struct{}) {
				f.onStop = holdFor(p, released)
			},
			begin: func(t *testing.T, f *unitsFixture, p project.Project) {
				f.registry.show(f.defaults, p)
				f.requireRunning(t, p.ID)
				require.NoError(t, os.RemoveAll(filepath.Join(f.cfg.Paths.ProjectsDir, p.Name)))
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newUnitsFixture(t, 0)
			weather := f.create(t, "weather")
			released := make(chan struct{})
			var once sync.Once
			var early atomic.Bool
			f.onRelease = func(ids []string) {
				if slices.Contains(ids, deleteMark) {
					early.Store(!f.units.idle(weather.ID))
					once.Do(func() { close(released) })
				}
			}
			tt.hold(f, weather, released)
			tt.begin(t, f, weather)
			require.Eventually(t, func() bool { return f.units.isBusy(weather.ID) },
				5*time.Second, 10*time.Millisecond)

			deleting := weather
			deleting.Deleting, deleting.DeleteMark = true, deleteMark
			f.registry.show(f.defaults, deleting)
			select {
			case <-released:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the release was not recorded")
			}
			assert.False(t, early.Load(), "the release was recorded while the unit was %s", tt.name)
			assert.False(t, f.units.isRunning(weather.ID))
		})
	}
}

// A pass that starts several units reads the registry once. A project the
// registry marks deleting while an earlier unit of the pass starts gets no
// unit once its release is recorded.
func TestProjectUnitsSkipProjectDroppedMidPass(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	weather, sim := f.create(t, "weather"), f.create(t, "sim")
	released := make(chan struct{})
	var once sync.Once
	var dropped atomic.Value
	var openedAfterRelease atomic.Bool
	first := make(chan project.Project, 1)
	f.onRelease = func(ids []string) {
		if slices.Contains(ids, deleteMark) {
			once.Do(func() { close(released) })
		}
	}
	f.onOpen = func(p project.Project) {
		select {
		case <-released:
			if p.ID == dropped.Load() {
				openedAfterRelease.Store(true)
			}
			return
		default:
		}
		select {
		case first <- p:
			// Hold the first unit of the pass until the other is released.
			select {
			case <-released:
			case <-time.After(5 * time.Second):
			}
		default:
		}
	}

	f.registry.show(f.defaults, weather, sim)
	starting := <-first
	other := weather
	if starting.ID == weather.ID {
		other = sim
	}
	dropped.Store(other.ID)
	deleting := other
	deleting.Deleting, deleting.DeleteMark = true, deleteMark
	f.registry.show(f.defaults, starting, deleting)
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the release was not recorded")
	}
	f.requireRunning(t, starting.ID)
	// A pass that ends after the release ends after the held one, which
	// decided on the other project.
	for len(f.passes) > 0 {
		<-f.passes
	}
	<-f.passes
	assert.False(t, openedAfterRelease.Load(), "the unit of %s was opened after its release", other.Name)
}

// The units stop before the scheduler releases its lock, a unit a registry
// change is already stopping included: its state is flushed by then.
func TestProjectUnitsStopWaitsForStoppingUnit(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	weather := f.create(t, "weather")
	release := make(chan struct{})
	var releaseOnce sync.Once
	// A failed assertion must not leave the stopping unit blocked.
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	var flushed atomic.Bool
	f.onStop = func(p project.Project) {
		if p.ID == weather.ID {
			<-release
			flushed.Store(true)
		}
	}
	f.registry.show(f.defaults, weather)
	f.requireRunning(t, weather.ID)

	deleting := weather
	deleting.Deleting = true
	go f.registry.show(f.defaults, deleting)
	require.Eventually(t, func() bool { return f.units.isBusy(weather.ID) },
		5*time.Second, 10*time.Millisecond)

	stopped := make(chan bool)
	go func() {
		f.units.stop()
		stopped <- flushed.Load()
	}()
	select {
	case <-stopped:
		require.FailNow(t, "the units stopped while a unit was still stopping")
	case <-time.After(200 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	assert.True(t, <-stopped, "the stopping unit flushed before the units stopped")
}

// A unit that starts while the scheduler holds its ticks after a wake runs
// the held ticks from the minute it started in, not from the minute the
// host woke in: before it started, its project was not scheduled.
func TestProjectUnitsHeldTicksStartAtUnitStart(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	pause := &memPauseStore{}
	_, err := pause.SetHold(t.Context(), true, wakeHoldReason)
	require.NoError(t, err)
	f.process.pauseStore = pause
	weather := f.create(t, "weather")
	f.writeDAG(t, weather, "forecast")

	started := time.Now().Truncate(time.Minute)
	f.registry.show(f.defaults, weather)
	f.requireRunning(t, weather.ID)
	assert.Empty(t, f.queuedRuns(), "a run while the scheduler held its ticks")

	f.process.runHeldTicks(context.Background(), started.Add(-5*time.Minute))
	ticks := int(time.Now().Truncate(time.Minute).Sub(started)/time.Minute) + 1
	runs := f.queuedRuns()
	assert.NotEmpty(t, runs, "the held tick of the minute the unit started in")
	assert.LessOrEqual(t, len(runs), ticks, "runs of slots before the unit started: %v", runs)
}

// holdFor returns a hook that holds a step of the unit of p until released
// fires, or a second passes: long enough for an early release to show.
func holdFor(p project.Project, released <-chan struct{}) func(project.Project) {
	return func(q project.Project) {
		if q.ID != p.ID {
			return
		}
		select {
		case <-released:
		case <-time.After(time.Second):
		}
	}
}

// idle reports whether no unit of the project is running, starting, or
// stopping.
func (u *projectUnits) idle(id string) bool {
	return !u.isBusy(id) && !u.isRunning(id)
}

func (u *projectUnits) isBusy(id string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	_, ok := u.busy[id]
	return ok
}

// unitsFixture runs the units of an install whose registry a test changes,
// in a scheduler process with the given recovery window. Each unit reports
// a run it starts as "<project>/<DAG>", and a run it queues to catch up as
// "<project>/<DAG> catch-up". A test sets the hooks before it shows the
// registry anything.
type unitsFixture struct {
	cfg      *config.Config
	server   *persisfile.ServerStores
	defaults project.Project
	registry *unitsRegistry
	process  *Scheduler
	units    *projectUnits
	inPlace  *fixtureInPlace
	runs     chan string
	// passes receives a value after each pass that follows the registry,
	// when it has room, and passCount counts the passes.
	passes    chan struct{}
	passCount atomic.Int64

	// onOpen runs as a unit is built, onStop as it stops, and onRelease
	// as the cache records released projects.
	onOpen    func(project.Project)
	onStop    func(project.Project)
	onRelease func([]string)
	// webhooks holds, by project name, the webhooks a unit is built with.
	webhooks map[string]publicwebhook.Webhooks
	// failOpen names the projects whose units fail to build.
	failOpen map[string]bool

	// ctx and wg run the cache and the units until the test ends.
	ctx context.Context
	wg  sync.WaitGroup
}

func newUnitsFixture(t *testing.T, recovery time.Duration) *unitsFixture {
	t.Helper()
	f := newIdleUnitsFixture(t, recovery)
	f.startUnits(t)
	return f
}

// newIdleUnitsFixture is newUnitsFixture with the cache running and the
// units not started yet.
func newIdleUnitsFixture(t *testing.T, recovery time.Duration) *unitsFixture {
	t.Helper()
	root := t.TempDir()
	data := filepath.Join(root, "data")
	cfg := &config.Config{ProjectsEnabled: true}
	cfg.Core.SkipExamples = true
	cfg.Core.Location = time.UTC
	cfg.Queues.Enabled = true
	cfg.Paths = config.PathsConfig{
		DAGsDir:            filepath.Join(root, "dags"),
		ProjectsDir:        filepath.Join(root, "projects"),
		DataDir:            data,
		LogDir:             filepath.Join(root, "logs"),
		ArtifactDir:        filepath.Join(data, "artifacts"),
		ServiceRegistryDir: filepath.Join(data, "service-registry"),
	}
	server := persisfile.NewServerStores(cfg)
	defaults, err := projectregistry.New(data).EnsureDefault(context.Background())
	require.NoError(t, err)
	planner, _ := newTestTickPlanner(&mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))})
	planner.cfg.RecoveryWindow = func() time.Duration { return recovery }
	f := &unitsFixture{
		cfg: cfg, server: server, defaults: defaults,
		registry: &unitsRegistry{defaults: defaults, contents: make(chan []project.Project), followed: make(chan struct{})},
		process:  &Scheduler{planner: planner, clock: time.Now, dagExecutor: &DAGExecutor{}},
		runs:     make(chan string, 100),
		passes:   make(chan struct{}, 1),
	}
	cache := persisfile.NewProjectStoreCache(f.registry, nil,
		func(ctx context.Context, p project.Project) (*persisfile.ProjectStores, error) {
			return persisfile.NewProjectStores(ctx, cfg, server, p, persisfile.ProjectStoreOptions{})
		}, fixtureReleases{f})
	f.inPlace = &fixtureInPlace{InPlaceRecords: projectregistry.New(data).InPlace(cfg.Paths.ProjectsDir)}
	f.units = newProjectUnits(f.process, cache, f.inPlace, f.openUnit)
	f.units.recheck = 10 * time.Millisecond
	f.units.followed = func() {
		f.passCount.Add(1)
		select {
		case f.passes <- struct{}{}:
		default:
		}
	}
	f.process.units = f.units

	ctx, cancel := context.WithCancel(context.Background())
	f.ctx = ctx
	f.wg.Go(func() { cache.Run(ctx) })
	t.Cleanup(func() {
		f.units.stop()
		cancel()
		f.wg.Wait()
	})
	return f
}

// startUnits starts the units, as the scheduler does once it is active.
func (f *unitsFixture) startUnits(t *testing.T) {
	t.Helper()
	require.NoError(t, f.units.start(f.ctx, &f.wg))
}

func (f *unitsFixture) openUnit(_ context.Context, p project.Project, stores *persisfile.ProjectStores, dirless bool) (*Scheduler, error) {
	if f.onOpen != nil {
		f.onOpen(p)
	}
	if f.failOpen[p.Name] {
		return nil, errors.New("the unit cannot be built")
	}
	baseConfig, workspaceDir := stores.BaseConfig()
	var readerOpts []filedag.EntryReaderOption
	if p.MigratedFrom != "" {
		readerOpts = append(readerOpts, filedag.IncludeFilesInPlace())
	}
	unit, err := f.process.newUnit(f.cfg, p, stores, Dependencies{
		EntryReader: filedag.NewFileEntryReader(stores.Paths.DAGsDir, stores.DAGRepository,
			false, baseConfig, workspaceDir, readerOpts...),
		DAGRunManager:       runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, f.cfg),
		DAGRepository:       stores.DAGRepository,
		DAGRunRepository:    stores.DAGRunRepository,
		QueueStore:          stores.QueueStore,
		ProcRepository:      stores.ProcRepository,
		SchedulerStateStore: stores.SchedulerStateStore,
		RestartBackoffStore: f.server.RestartBackoffStore.ForProject(p.ID),
		Webhooks:            f.webhooks[p.Name],
		CoordinatorClient: stopHook{onStop: func() {
			if f.onStop != nil {
				f.onStop(p)
			}
		}},
	}, dirless)
	if err != nil {
		return nil, err
	}
	unit.SetDispatchFunc(func(_ context.Context, entry DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
		f.runs <- p.Name + "/" + entry.DAG.Name
		return nil
	})
	unit.planner.cfg.Enqueue = func(_ context.Context, entry DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
		f.runs <- p.Name + "/" + entry.DAG.Name + " catch-up"
		return nil
	}
	return unit, nil
}

// nextRun returns the next run a unit started or queued.
func (f *unitsFixture) nextRun(t *testing.T) string {
	t.Helper()
	select {
	case run := <-f.runs:
		return run
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no unit started or queued a run")
		return ""
	}
}

// queuedRuns returns the runs started or queued since the last read.
func (f *unitsFixture) queuedRuns() []string {
	var runs []string
	for {
		select {
		case run := <-f.runs:
			runs = append(runs, run)
		default:
			return runs
		}
	}
}

// saveLastTick saves the state of a scheduler of p that last ticked, and
// last scheduled the DAG name, at lastTick.
func (f *unitsFixture) saveLastTick(t *testing.T, p project.Project, name string, lastTick time.Time) {
	t.Helper()
	stores, err := persisfile.NewProjectStores(context.Background(), f.cfg, f.server, p, persisfile.ProjectStoreOptions{})
	require.NoError(t, err)
	require.NoError(t, stores.SchedulerStateStore.Save(context.Background(), &schedulerstate.State{
		LastTick: lastTick,
		DAGs: map[string]schedulerstate.DAGWatermark{
			name: {LastScheduledTime: lastTick, FirstSeen: lastTick.Add(-time.Hour)},
		},
	}))
}

// create creates a project, its DAG directory included.
func (f *unitsFixture) create(t *testing.T, name string) project.Project {
	t.Helper()
	p, err := persisfile.CreateProject(context.Background(), f.cfg, projectregistry.New(f.cfg.Paths.DataDir),
		project.CreateInput{Name: name})
	require.NoError(t, err)
	return p
}

// migrate registers a project as migration does for a v2 workspace: with no
// DAG directory, and a DAG file called dagName that runs in place as its.
// It returns the project and the file.
func (f *unitsFixture) migrate(t *testing.T, name, dagName string) (project.Project, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	file := filepath.Join(dir, dagName+".yaml")
	require.NoError(t, os.WriteFile(file, []byte("steps:\n  - run: echo ok\n"), 0o600))
	p, err := projectregistry.New(f.cfg.Paths.DataDir).RegisterMigrated(context.Background(),
		project.CreateInput{Name: name, MigratedFrom: name, InPlaceFiles: []string{file}})
	require.NoError(t, err)
	return p, file
}

// writeDAG writes a DAG that runs every minute into the DAG directory of p.
func (f *unitsFixture) writeDAG(t *testing.T, p project.Project, name string) {
	t.Helper()
	dir := filepath.Join(f.cfg.Paths.ProjectsDir, p.Name)
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".yaml"),
		[]byte("schedule: \"* * * * *\"\nsteps:\n  - run: echo ok\n"), 0o600))
}

// requireDirless requires that a unit of the project with the given ID
// comes to run, built with or without the project's DAG directory as
// dirless says.
func (f *unitsFixture) requireDirless(t *testing.T, id string, dirless bool) {
	t.Helper()
	require.Eventually(t, func() bool {
		r, ok := f.units.snapshot()[id]
		return ok && r.scheduler.dirless == dirless
	}, 5*time.Second, 10*time.Millisecond, "no unit of %s running with dirless %v", id, dirless)
}

// awaitPasses waits for n passes that follow the registry and end after
// the call, the first of which may have started before it.
func (f *unitsFixture) awaitPasses(t *testing.T, n int) {
	t.Helper()
	for len(f.passes) > 0 {
		<-f.passes
	}
	for range n {
		select {
		case <-f.passes:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "no pass followed the registry")
		}
	}
}

func (f *unitsFixture) requireRunning(t *testing.T, id string) {
	t.Helper()
	require.Eventually(t, func() bool { return f.units.isRunning(id) },
		5*time.Second, 10*time.Millisecond, "the unit of %s did not start", id)
}

// unitsRegistry hands the store cache each registry content a test shows,
// and waits until the cache has followed it.
type unitsRegistry struct {
	project.Registry
	defaults project.Project
	contents chan []project.Project
	followed chan struct{}

	// listed is what List returns: the content last shown, or one set
	// that Watch has not reported yet.
	mu     sync.Mutex
	listed []project.Project
}

// list sets what List returns, as a change Watch has not reported yet.
func (r *unitsRegistry) list(projects ...project.Project) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed = projects
}

func (r *unitsRegistry) List(context.Context) ([]project.Project, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.listed), nil
}

func (r *unitsRegistry) show(projects ...project.Project) {
	r.contents <- projects
	<-r.followed
}

func (r *unitsRegistry) EnsureDefault(context.Context) (project.Project, error) {
	return r.defaults, nil
}

func (r *unitsRegistry) Watch(ctx context.Context, onChange func([]project.Project)) {
	for {
		select {
		case <-ctx.Done():
			return
		case projects := <-r.contents:
			r.list(projects...)
			onChange(projects)
			r.followed <- struct{}{}
		}
	}
}

// fixtureInPlace reads the records of the files that run in place, counts
// the reads, and fails each read while fail is set.
type fixtureInPlace struct {
	project.InPlaceRecords
	fail  atomic.Bool
	reads atomic.Int64
	// onRead, when set, runs as each read of the records starts.
	onRead func()
}

func (r *fixtureInPlace) InPlaceFiles(ctx context.Context, name string) ([]string, error) {
	if err := r.read(); err != nil {
		return nil, err
	}
	return r.InPlaceRecords.InPlaceFiles(ctx, name)
}

func (r *fixtureInPlace) InPlaceFilesOf(ctx context.Context, names []string) (map[string][]string, error) {
	if err := r.read(); err != nil {
		return nil, err
	}
	return r.InPlaceRecords.InPlaceFilesOf(ctx, names)
}

func (r *fixtureInPlace) read() error {
	r.reads.Add(1)
	if r.onRead != nil {
		r.onRead()
	}
	if r.fail.Load() {
		return errors.New("records unreadable")
	}
	return nil
}

// fixtureReleases hands each record of released projects to onRelease.
type fixtureReleases struct{ f *unitsFixture }

// deleteMark is the delete mark of the project that a test marks deleting.
const deleteMark = "mark-1"

func (r fixtureReleases) SetReleasedProjects(_ context.Context, ids []string) error {
	if r.f.onRelease != nil {
		r.f.onRelease(ids)
	}
	return nil
}

// stopHook is the coordinator client of a unit, which the unit cleans up as
// it stops. It dispatches nothing.
type stopHook struct {
	dispatch.Dispatcher
	onStop func()
}

func (h stopHook) Cleanup(context.Context) error {
	h.onStop()
	return nil
}

// A unit's queues count the tasks of its project's runs that wait for a
// worker, and its restart scanner sees an attempt of its project that the
// coordinator holds for a worker and does not fail the run.
func TestUnitReadsItsProjectsDistributedState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfg := &config.Config{ProjectsEnabled: true}
	cfg.Core.Location = time.UTC
	cfg.Paths = config.PathsConfig{
		DAGsDir:     filepath.Join(root, "dags"),
		ProjectsDir: filepath.Join(root, "projects"),
		DataDir:     filepath.Join(root, "data"),
		LogDir:      filepath.Join(root, "logs"),
	}
	server := persisfile.NewServerStores(cfg)
	weather := project.Project{ID: "weather-id", Name: "weather"}
	stores, err := persisfile.NewProjectStores(ctx, cfg, server, weather, persisfile.ProjectStoreOptions{})
	require.NoError(t, err)
	status := &ir.DAGRunStatus{Name: "service", DAGRunID: "run-1", AttemptID: "attempt-1"}
	require.NoError(t, server.DispatchTaskStore.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID: "run-1", Target: "service", QueueName: "service", AttemptID: "attempt-1",
		AttemptKey: dispatch.AttemptKeyForStatus(status, status.AttemptID),
		Project:    dispatch.ProjectScope{ID: weather.ID},
	}))

	process := &Scheduler{clock: time.Now, dagExecutor: &DAGExecutor{}}
	baseConfig, workspaceDir := stores.BaseConfig()
	unit, err := process.newUnit(cfg, weather, stores, Dependencies{
		EntryReader: filedag.NewFileEntryReader(stores.Paths.DAGsDir, stores.DAGRepository,
			false, baseConfig, workspaceDir),
		DAGRunManager:     runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, cfg),
		DAGRepository:     stores.DAGRepository,
		DAGRunRepository:  stores.DAGRunRepository,
		QueueStore:        stores.QueueStore,
		ProcRepository:    stores.ProcRepository,
		DAGRunLeaseStore:  server.DAGRunLeaseStore,
		DispatchTaskStore: server.DispatchTaskStore,
	}, false)
	require.NoError(t, err)

	outstanding, err := unit.queueProcessor.newQueueDispatcher().countOutstandingDispatchReservations(ctx, "service")
	require.NoError(t, err)
	assert.Equal(t, 1, outstanding)
	require.NotNil(t, unit.queueProcessor.dispatchAdmissionStore)
	require.NotNil(t, unit.restartScanner.cfg.IsDispatchPending)
	pending, err := unit.restartScanner.cfg.IsDispatchPending(ctx, status)
	require.NoError(t, err)
	assert.True(t, pending)
	assert.NotNil(t, unit.restartScanner.cfg.HasDistributedRun)
}

func TestUnitBeforeFlushUsesSupervisorLease(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	cfg := &config.Config{
		ProjectsEnabled: true,
		Core:            config.Core{Location: time.UTC},
		Paths: config.PathsConfig{
			DataDir:            filepath.Join(tmpDir, "data"),
			DAGsDir:            filepath.Join(tmpDir, "dags"),
			ProjectsDir:        filepath.Join(tmpDir, "projects"),
			DAGRunsDir:         filepath.Join(tmpDir, "data", "dag-runs"),
			ArtifactDir:        filepath.Join(tmpDir, "data", "artifacts"),
			QueueDir:           filepath.Join(tmpDir, "data", "queue"),
			ProcDir:            filepath.Join(tmpDir, "data", "proc"),
			ServiceRegistryDir: filepath.Join(tmpDir, "data", "service-registry"),
			LogDir:             filepath.Join(tmpDir, "logs"),
		},
		Scheduler: config.Scheduler{
			LockStaleThreshold: 30 * time.Second,
			LockRetryInterval:  50 * time.Millisecond,
		},
		DefaultExecMode: config.ExecutionModeLocal,
	}
	server := persisfile.NewServerStores(cfg)
	weather := project.Project{ID: "weather-id", Name: "weather"}
	stores, err := persisfile.NewProjectStores(ctx, cfg, server, weather, persisfile.ProjectStoreOptions{})
	require.NoError(t, err)

	var lockLost atomic.Bool
	lock := &switchableLock{
		scriptedLock: scriptedLock{
			heartbeat: func(int32) error {
				if lockLost.Load() {
					return dirlock.ErrLockNotHeld
				}
				return nil
			},
		},
	}
	lease, err := startLockLease(ctx, lock, cfg.Scheduler.LockStaleThreshold)
	require.NoError(t, err)

	process := &Scheduler{
		clock:       time.Now,
		dagExecutor: &DAGExecutor{},
		dirLock:     lock,
		lease:       lease,
	}
	store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
	baseConfig, workspaceDir := stores.BaseConfig()
	unit, err := process.newUnit(cfg, weather, stores, Dependencies{
		EntryReader:       filedag.NewFileEntryReader(stores.Paths.DAGsDir, stores.DAGRepository, false, baseConfig, workspaceDir),
		DAGRunManager:     runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, cfg),
		DAGRepository:     stores.DAGRepository,
		DAGRunRepository:  stores.DAGRunRepository,
		QueueStore:        stores.QueueStore,
		ProcRepository:    stores.ProcRepository,
		DAGRunLeaseStore:  server.DAGRunLeaseStore,
		DispatchTaskStore: server.DispatchTaskStore,
		SchedulerStateStore: store,
	}, false)
	require.NoError(t, err)

	require.NoError(t, unit.planner.Init(ctx, nil))
	savesBefore := store.saveCount()
	require.Equal(t, 1, savesBefore)

	lockLost.Store(true)
	unit.planner.Advance(time.Now().Truncate(time.Minute))
	unit.planner.Stop(ctx)
	require.Equal(t, savesBefore, store.saveCount(), "unit Stop must skip watermark flush when supervisor lock is lost")
}

func TestUnitStartAbortsOnSupervisorLockLossDuringInit(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	cfg := &config.Config{
		ProjectsEnabled: true,
		Core:            config.Core{Location: time.UTC},
		Paths: config.PathsConfig{
			DataDir:            filepath.Join(tmpDir, "data"),
			DAGsDir:            filepath.Join(tmpDir, "dags"),
			ProjectsDir:        filepath.Join(tmpDir, "projects"),
			DAGRunsDir:         filepath.Join(tmpDir, "data", "dag-runs"),
			ArtifactDir:        filepath.Join(tmpDir, "data", "artifacts"),
			QueueDir:           filepath.Join(tmpDir, "data", "queue"),
			ProcDir:            filepath.Join(tmpDir, "data", "proc"),
			ServiceRegistryDir: filepath.Join(tmpDir, "data", "service-registry"),
			LogDir:             filepath.Join(tmpDir, "logs"),
		},
		Scheduler: config.Scheduler{
			LockStaleThreshold: 30 * time.Second,
			LockRetryInterval:  50 * time.Millisecond,
		},
		DefaultExecMode: config.ExecutionModeLocal,
	}
	server := persisfile.NewServerStores(cfg)
	weather := project.Project{ID: "weather-id", Name: "weather"}
	stores, err := persisfile.NewProjectStores(ctx, cfg, server, weather, persisfile.ProjectStoreOptions{})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(stores.Paths.DAGsDir, 0o750))

	// Beat 1 confirms the supervisor lock during startLockLease; beat 2 simulates
	// losing ownership during unit.planner.Init.
	lock := &switchableLock{
		scriptedLock: scriptedLock{
			heartbeat: func(beat int32) error {
				if beat >= 2 {
					return dirlock.ErrLockNotHeld
				}
				return nil
			},
		},
	}
	lease, err := startLockLease(ctx, lock, cfg.Scheduler.LockStaleThreshold)
	require.NoError(t, err)

	process := &Scheduler{
		quit:        make(chan any),
		clock:       time.Now,
		dagExecutor: &DAGExecutor{},
		dirLock:     lock,
		lease:       lease,
	}
	store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
	baseConfig, workspaceDir := stores.BaseConfig()
	unit, err := process.newUnit(cfg, weather, stores, Dependencies{
		EntryReader:         filedag.NewFileEntryReader(stores.Paths.DAGsDir, stores.DAGRepository, false, baseConfig, workspaceDir),
		DAGRunManager:       runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, cfg),
		DAGRepository:       stores.DAGRepository,
		DAGRunRepository:    stores.DAGRunRepository,
		QueueStore:          stores.QueueStore,
		ProcRepository:      stores.ProcRepository,
		DAGRunLeaseStore:    server.DAGRunLeaseStore,
		DispatchTaskStore:   server.DispatchTaskStore,
		SchedulerStateStore: store,
	}, false)
	require.NoError(t, err)

	var wg sync.WaitGroup
	err = unit.startAsUnit(ctx, &wg)
	wg.Wait()
	require.ErrorIs(t, err, ErrLockLost)
	require.False(t, unit.planner.started.Load(), "unit must abort before starting its planner when supervisor lock is lost")
	require.Zero(t, store.saveCount(), "unit Init must skip watermark flush after supervisor lock loss")
}
