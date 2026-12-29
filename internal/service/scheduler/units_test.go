// Copyright The Dagu Authors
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

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/intake"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v3/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/publicwebhook"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
)

// The scheduler runs a unit for each registered namespace other than the
// default one, from the namespace's own stores, without a restart: while the
// namespace is not marked deleting and its DAG directory exists. A unit runs
// the slots of the minute it starts in, as the scheduler's first tick runs
// the default namespace's, and each later tick of the scheduler ticks it.
func TestNamespaceUnitsFollowRegistry(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	weather, sim := f.create(t, "weather"), f.create(t, "sim")
	require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.NamespacesDir, sim.Name)))
	f.writeDAG(t, weather, "forecast")

	f.registry.show(f.defaults, weather, sim)
	f.requireRunning(t, weather.ID)
	assert.False(t, f.units.isRunning(sim.ID), "a namespace whose DAG directory is missing")
	assert.Equal(t, "weather/forecast", f.nextRun(t), "the slot of the minute the unit starts in")

	f.process.runTickSafely(context.Background(), time.Now().Truncate(time.Minute).Add(time.Minute))
	assert.Equal(t, "weather/forecast", f.nextRun(t), "the slot of the scheduler's next tick")

	f.writeDAG(t, sim, "auction")
	f.requireRunning(t, sim.ID)

	deleting := weather
	deleting.Deleting = true
	f.registry.show(f.defaults, deleting, sim)
	assert.False(t, f.units.isRunning(weather.ID), "a namespace marked deleting stops before the change is followed")

	require.NoError(t, os.RemoveAll(filepath.Join(f.cfg.Paths.NamespacesDir, sim.Name)))
	require.Eventually(t, func() bool { return !f.units.isRunning(sim.ID) },
		5*time.Second, 10*time.Millisecond, "a namespace whose DAG directory is gone")
}

// A unit that starts while the service admits no run fires no schedule, on
// its first tick or on the scheduler's later ones.
func TestNamespaceUnitsHoldTicksWhileAdmissionClosed(t *testing.T) {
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

// Units that start read the registry again: a namespace marked deleting since
// the cache last heard of the registry, as before the scheduler was listed
// in the service registry, gets no unit, and its release is recorded.
func TestNamespaceUnitsStartFromFreshRegistry(t *testing.T) {
	t.Parallel()
	f := newIdleUnitsFixture(t, 0)
	weather := f.create(t, "weather")
	f.writeDAG(t, weather, "forecast")
	released := make(chan []string, 10)
	f.onRelease = func(marks []string) { released <- marks }
	f.registry.show(f.defaults, weather)

	deleting, err := namespaceregistry.New(f.cfg.Paths.DataDir).SetDeleting(context.Background(), weather.ID, true)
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

// A namespace whose DAG directory does not exist is not missing while a file
// that runs in place as its exists, as for a v2 workspace that migration
// made a namespace. Its unit restarts to read the directory once it exists,
// restarts to read none once the directory goes while the file stays, and
// stops once the file is gone too, even with a directory in its place.
func TestNamespaceUnitsRunInPlaceNamespace(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	billing, file := f.migrate(t, "billing", "invoices")
	dir := filepath.Join(f.cfg.Paths.NamespacesDir, billing.Name)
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
		5*time.Second, 10*time.Millisecond, "a namespace whose file that runs in place is gone")
}

// A unit is built as its namespace was found when the registry was followed:
// a namespace whose DAG directory goes as its unit is built, and which has no
// file that runs in place, gets no unit that reads no DAG.
func TestNamespaceUnitsDirectoryGoesWhileStarting(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	weather := f.create(t, "weather")
	dir := filepath.Join(f.cfg.Paths.NamespacesDir, weather.Name)
	read, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.onOpen = func(namespace.Namespace) { assert.NoError(t, fileutil.RemoveAll(dir)) }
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
// the number of namespaces with no DAG directory, as Spec 102 bounds the
// reads of the registry by process, not by namespace.
func TestNamespaceUnitsReadInPlaceOncePerPass(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	billing, _ := f.migrate(t, "billing", "invoices")
	sales, _ := f.migrate(t, "sales", "orders")
	ops, _ := f.migrate(t, "ops", "backups")
	f.registry.show(f.defaults, billing, sales, ops)
	for _, p := range []namespace.Namespace{billing, sales, ops} {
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
// running dirless unit and starts none, so a missing namespace stays
// stopped, and a namespace whose DAG directory goes stops as before.
func TestNamespaceUnitsInPlaceReadFails(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	billing, _ := f.migrate(t, "billing", "invoices")
	sim, weather := f.create(t, "sim"), f.create(t, "weather")
	require.NoError(t, os.Remove(filepath.Join(f.cfg.Paths.NamespacesDir, sim.Name)))
	f.registry.show(f.defaults, billing, sim, weather)
	f.requireRunning(t, billing.ID)
	f.requireRunning(t, weather.ID)

	f.inPlace.fail.Store(true)
	require.NoError(t, fileutil.RemoveAll(filepath.Join(f.cfg.Paths.NamespacesDir, weather.Name)))
	f.awaitPasses(t, 2)
	assert.True(t, f.units.isRunning(billing.ID), "a running dirless unit")
	assert.False(t, f.units.isRunning(sim.ID), "a missing namespace")
	assert.False(t, f.units.isRunning(weather.ID), "a namespace whose DAG directory is gone")
}

// A namespace with no DAG directory schedules the files that run in place
// as its, as for a v2 workspace that migration made a namespace, so none of
// its DAGs stops being scheduled at the upgrade.
func TestNamespaceUnitsScheduleFilesInPlace(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	billing, file := f.migrate(t, "billing", "invoices")
	require.NoError(t, os.WriteFile(file, []byte("schedule: \"* * * * *\"\nsteps:\n  - run: echo ok\n"), 0o600))

	f.registry.show(f.defaults, billing)
	f.requireDirless(t, billing.ID, true)
	assert.Equal(t, "billing/invoices", f.nextRun(t), "the slot of the minute the unit starts in")
}

// After a takeover, a unit replays the slots its namespace missed within the
// scheduler's recovery window, as the default namespace does (Spec 085).
func TestNamespaceUnitsReplayAfterTakeover(t *testing.T) {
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
func TestNamespaceUnitsStartedLaterReplayNothing(t *testing.T) {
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

// A namespace created with a DAG already in its directory, as a checkout
// brings it, replays no slot from before the namespace existed: its DAGs
// missed none, whatever their catch-up window. The clock stands at the
// moment of the create, so no slot comes due between the create and the
// unit's start.
func TestNamespaceUnitsCreatedNamespaceReplaysNothing(t *testing.T) {
	t.Parallel()
	f := newIdleUnitsFixture(t, 0)
	weather := f.create(t, "weather")
	f.writeDAGFile(t, weather, "forecast", "schedule: \"* * * * *\"\ncatchup_window: 1h\nsteps:\n  - run: echo ok\n")
	f.process.clock = func() time.Time { return weather.CreatedAt }
	f.startUnits(t)

	f.registry.show(f.defaults, weather)
	f.requireRunning(t, weather.ID)
	assert.Equal(t, "weather/forecast", f.nextRun(t), "the slot of the minute the unit starts in")
	assert.Empty(t, f.queuedRuns(), "a catch-up run of a slot before the namespace existed")
}

// A namespace the registry marks deleting is recorded as released only once
// its unit has stopped, also while the unit is still starting or already
// stopping when the change comes.
func TestNamespaceUnitsReleaseAfterUnitStops(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		// hold makes the unit of p hold in that step until released fires.
		hold func(f *unitsFixture, p namespace.Namespace, released <-chan struct{})
		// begin brings the unit of p into that step.
		begin func(t *testing.T, f *unitsFixture, p namespace.Namespace)
	}{
		{
			name: "starting",
			hold: func(f *unitsFixture, p namespace.Namespace, released <-chan struct{}) {
				f.onOpen = holdFor(p, released)
			},
			begin: func(_ *testing.T, f *unitsFixture, p namespace.Namespace) {
				f.registry.show(f.defaults, p)
			},
		},
		{
			name: "stopping",
			hold: func(f *unitsFixture, p namespace.Namespace, released <-chan struct{}) {
				f.onStop = holdFor(p, released)
			},
			begin: func(t *testing.T, f *unitsFixture, p namespace.Namespace) {
				f.registry.show(f.defaults, p)
				f.requireRunning(t, p.ID)
				require.NoError(t, os.RemoveAll(filepath.Join(f.cfg.Paths.NamespacesDir, p.Name)))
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

// A pass that starts several units reads the registry once. A namespace the
// registry marks deleting while an earlier unit of the pass starts gets no
// unit once its release is recorded.
func TestNamespaceUnitsSkipNamespaceDroppedMidPass(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	weather, sim := f.create(t, "weather"), f.create(t, "sim")
	released := make(chan struct{})
	var once sync.Once
	var dropped atomic.Value
	var openedAfterRelease atomic.Bool
	first := make(chan namespace.Namespace, 1)
	f.onRelease = func(ids []string) {
		if slices.Contains(ids, deleteMark) {
			once.Do(func() { close(released) })
		}
	}
	f.onOpen = func(p namespace.Namespace) {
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
	// decided on the other namespace.
	for len(f.passes) > 0 {
		<-f.passes
	}
	<-f.passes
	assert.False(t, openedAfterRelease.Load(), "the unit of %s was opened after its release", other.Name)
}

// The units stop before the scheduler releases its lock, a unit a registry
// change is already stopping included: its state is flushed by then.
func TestNamespaceUnitsStopWaitsForStoppingUnit(t *testing.T) {
	t.Parallel()
	f := newUnitsFixture(t, 0)
	weather := f.create(t, "weather")
	release := make(chan struct{})
	var releaseOnce sync.Once
	// A failed assertion must not leave the stopping unit blocked.
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	var flushed atomic.Bool
	f.onStop = func(p namespace.Namespace) {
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
// host woke in: before it started, its namespace was not scheduled.
func TestNamespaceUnitsHeldTicksStartAtUnitStart(t *testing.T) {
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
func holdFor(p namespace.Namespace, released <-chan struct{}) func(namespace.Namespace) {
	return func(q namespace.Namespace) {
		if q.ID != p.ID {
			return
		}
		select {
		case <-released:
		case <-time.After(time.Second):
		}
	}
}

// idle reports whether no unit of the namespace is running, starting, or
// stopping.
func (u *namespaceUnits) idle(id string) bool {
	return !u.isBusy(id) && !u.isRunning(id)
}

func (u *namespaceUnits) isBusy(id string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	_, ok := u.busy[id]
	return ok
}

// unitsFixture runs the units of an install whose registry a test changes,
// in a scheduler process with the given recovery window. Each unit reports
// a run it starts as "<namespace>/<DAG>", and a run it queues to catch up as
// "<namespace>/<DAG> catch-up". A test sets the hooks before it shows the
// registry anything.
type unitsFixture struct {
	cfg      *config.Config
	server   *persisfile.ServerStores
	defaults namespace.Namespace
	registry *unitsRegistry
	process  *Scheduler
	units    *namespaceUnits
	inPlace  *fixtureInPlace
	runs     chan string
	// passes receives a value after each pass that follows the registry,
	// when it has room, and passCount counts the passes.
	passes    chan struct{}
	passCount atomic.Int64

	// onOpen runs as a unit is built, onStop as it stops, and onRelease
	// as the cache records released namespaces.
	onOpen    func(namespace.Namespace)
	onStop    func(namespace.Namespace)
	onRelease func([]string)
	// webhooks holds, by namespace name, the webhooks a unit is built with.
	webhooks map[string]publicwebhook.Webhooks
	// failOpen names the namespaces whose units fail to build.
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
	cfg := &config.Config{}
	cfg.Core.SkipExamples = true
	cfg.Core.Location = time.UTC
	cfg.Queues.Enabled = true
	cfg.Paths = config.PathsConfig{
		DAGsDir:            filepath.Join(root, "dags"),
		NamespacesDir:      filepath.Join(root, "namespaces"),
		DataDir:            data,
		LogDir:             filepath.Join(root, "logs"),
		ArtifactDir:        filepath.Join(data, "artifacts"),
		ServiceRegistryDir: filepath.Join(data, "service-registry"),
	}
	server := persisfile.NewServerStores(cfg)
	defaults, err := namespaceregistry.New(data).EnsureDefault(context.Background())
	require.NoError(t, err)
	planner, _ := newTestTickPlanner(&mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))})
	planner.cfg.RecoveryWindow = func() time.Duration { return recovery }
	f := &unitsFixture{
		cfg: cfg, server: server, defaults: defaults,
		registry: &unitsRegistry{defaults: defaults, contents: make(chan []namespace.Namespace), followed: make(chan struct{})},
		process:  &Scheduler{planner: planner, clock: time.Now, dagExecutor: &DAGExecutor{}},
		runs:     make(chan string, 100),
		passes:   make(chan struct{}, 1),
	}
	cache := persisfile.NewNamespaceStoreCache(f.registry, nil,
		func(ctx context.Context, p namespace.Namespace) (*persisfile.NamespaceStores, error) {
			return persisfile.NewNamespaceStores(ctx, cfg, server, p, persisfile.NamespaceStoreOptions{})
		}, fixtureReleases{f})
	f.inPlace = &fixtureInPlace{InPlaceRecords: namespaceregistry.New(data).InPlace(cfg.Paths.NamespacesDir)}
	f.units = newNamespaceUnits(f.process, cache, f.inPlace, f.openUnit)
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

func (f *unitsFixture) openUnit(_ context.Context, p namespace.Namespace, stores *persisfile.NamespaceStores, dirless bool) (*Scheduler, error) {
	if f.onOpen != nil {
		f.onOpen(p)
	}
	if f.failOpen[p.Name] {
		return nil, errors.New("the unit cannot be built")
	}
	baseConfig := stores.BaseConfig()
	var readerOpts []filedag.EntryReaderOption
	if p.MigratedFrom != "" {
		readerOpts = append(readerOpts, filedag.IncludeFilesInPlace())
	}
	unit, err := f.process.newUnit(f.cfg, p, stores, Dependencies{
		EntryReader: filedag.NewFileEntryReader(stores.Paths.DAGsDir, stores.DAGRepository,
			false, baseConfig, readerOpts...),
		DAGRunManager:       runtime.NewManager(stores.DAGRunRepository, stores.ProcRepository, f.cfg),
		DAGRepository:       stores.DAGRepository,
		DAGRunRepository:    stores.DAGRunRepository,
		QueueStore:          stores.QueueStore,
		ProcRepository:      stores.ProcRepository,
		SchedulerStateStore: stores.SchedulerStateStore,
		RestartBackoffStore: f.server.RestartBackoffStore.ForNamespace(p.ID),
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
func (f *unitsFixture) saveLastTick(t *testing.T, p namespace.Namespace, name string, lastTick time.Time) {
	t.Helper()
	stores, err := persisfile.NewNamespaceStores(context.Background(), f.cfg, f.server, p, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	require.NoError(t, stores.SchedulerStateStore.Save(context.Background(), &schedulerstate.State{
		LastTick: lastTick,
		DAGs: map[string]schedulerstate.DAGWatermark{
			name: {LastScheduledTime: lastTick, FirstSeen: lastTick.Add(-time.Hour)},
		},
	}))
}

// create creates a namespace, its DAG directory included.
func (f *unitsFixture) create(t *testing.T, name string) namespace.Namespace {
	t.Helper()
	p, err := persisfile.CreateNamespace(context.Background(), f.cfg, namespaceregistry.New(f.cfg.Paths.DataDir),
		namespace.CreateInput{Name: name})
	require.NoError(t, err)
	return p
}

// migrate registers a namespace as migration does for a v2 workspace: with no
// DAG directory, and a DAG file called dagName that runs in place as its.
// It returns the namespace and the file.
func (f *unitsFixture) migrate(t *testing.T, name, dagName string) (namespace.Namespace, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	file := filepath.Join(dir, dagName+".yaml")
	require.NoError(t, os.WriteFile(file, []byte("steps:\n  - run: echo ok\n"), 0o600))
	p, err := namespaceregistry.New(f.cfg.Paths.DataDir).RegisterMigrated(context.Background(),
		namespace.CreateInput{Name: name, MigratedFrom: name, InPlaceFiles: []string{file}})
	require.NoError(t, err)
	return p, file
}

// writeDAG writes a DAG that runs every minute into the DAG directory of p.
func (f *unitsFixture) writeDAG(t *testing.T, p namespace.Namespace, name string) {
	t.Helper()
	f.writeDAGFile(t, p, name, "schedule: \"* * * * *\"\nsteps:\n  - run: echo ok\n")
}

// writeDAGFile writes the DAG name with the given YAML into the DAG
// directory of p. A directory that does not exist yet appears with the DAG
// in it, since a unit that starts between the two skips the slot of the
// minute it starts in.
func (f *unitsFixture) writeDAGFile(t *testing.T, p namespace.Namespace, name, yaml string) {
	t.Helper()
	dir := filepath.Join(f.cfg.Paths.NamespacesDir, p.Name)
	target := dir
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		target = filepath.Join(t.TempDir(), p.Name)
		require.NoError(t, os.Mkdir(target, 0o750))
	}
	require.NoError(t, os.WriteFile(filepath.Join(target, name+".yaml"), []byte(yaml), 0o600))
	if target != dir {
		require.NoError(t, os.MkdirAll(f.cfg.Paths.NamespacesDir, 0o750))
		require.NoError(t, fileutil.Rename(target, dir))
	}
}

// requireDirless requires that a unit of the namespace with the given ID
// comes to run, built with or without the namespace's DAG directory as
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
	namespace.Registry
	defaults namespace.Namespace
	contents chan []namespace.Namespace
	followed chan struct{}

	// listed is what List returns: the content last shown, or one set
	// that Watch has not reported yet.
	mu     sync.Mutex
	listed []namespace.Namespace
}

// list sets what List returns, as a change Watch has not reported yet.
func (r *unitsRegistry) list(namespaces ...namespace.Namespace) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed = namespaces
}

func (r *unitsRegistry) List(context.Context) ([]namespace.Namespace, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.listed), nil
}

func (r *unitsRegistry) show(namespaces ...namespace.Namespace) {
	r.contents <- namespaces
	<-r.followed
}

func (r *unitsRegistry) EnsureDefault(context.Context) (namespace.Namespace, error) {
	return r.defaults, nil
}

func (r *unitsRegistry) Watch(ctx context.Context, onChange func([]namespace.Namespace)) {
	for {
		select {
		case <-ctx.Done():
			return
		case namespaces := <-r.contents:
			r.list(namespaces...)
			onChange(namespaces)
			r.followed <- struct{}{}
		}
	}
}

// fixtureInPlace reads the records of the files that run in place, counts
// the reads, and fails each read while fail is set.
type fixtureInPlace struct {
	namespace.InPlaceRecords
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

// fixtureReleases hands each record of released namespaces to onRelease.
type fixtureReleases struct{ f *unitsFixture }

// deleteMark is the delete mark of the namespace that a test marks deleting.
const deleteMark = "mark-1"

func (r fixtureReleases) SetReleasedNamespaces(_ context.Context, ids []string) error {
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

// A unit's queues count the tasks of its namespace's runs that wait for a
// worker, and its restart scanner sees an attempt of its namespace that the
// coordinator holds for a worker and does not fail the run.
func TestUnitReadsItsNamespacesDistributedState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfg := &config.Config{}
	cfg.Core.Location = time.UTC
	cfg.Paths = config.PathsConfig{
		DAGsDir:       filepath.Join(root, "dags"),
		NamespacesDir: filepath.Join(root, "namespaces"),
		DataDir:       filepath.Join(root, "data"),
		LogDir:        filepath.Join(root, "logs"),
	}
	server := persisfile.NewServerStores(cfg)
	weather := namespace.Namespace{ID: "weather-id", Name: "weather"}
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, weather, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	status := &ir.DAGRunStatus{Name: "service", DAGRunID: "run-1", AttemptID: "attempt-1"}
	require.NoError(t, server.DispatchTaskStore.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID: "run-1", Target: "service", QueueName: "service", AttemptID: "attempt-1",
		AttemptKey: dispatch.AttemptKeyForStatus(status, status.AttemptID),
		Namespace:  dispatch.NamespaceScope{ID: weather.ID},
	}))

	process := &Scheduler{clock: time.Now, dagExecutor: &DAGExecutor{}}
	baseConfig := stores.BaseConfig()
	unit, err := process.newUnit(cfg, weather, stores, Dependencies{
		EntryReader: filedag.NewFileEntryReader(stores.Paths.DAGsDir, stores.DAGRepository,
			false, baseConfig),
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

// newLeasedUnit returns the unit of a namespace in a scheduler that holds lock,
// and the store the unit saves its planner state to.
func newLeasedUnit(t *testing.T, lock dirlock.DirLock) (*Scheduler, *mockStateStore) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	cfg := &config.Config{}
	cfg.Core.Location = time.UTC
	cfg.Paths = config.PathsConfig{
		DAGsDir:       filepath.Join(root, "dags"),
		NamespacesDir: filepath.Join(root, "namespaces"),
		DataDir:       filepath.Join(root, "data"),
		LogDir:        filepath.Join(root, "logs"),
	}
	server := persisfile.NewServerStores(cfg)
	weather := namespace.Namespace{ID: "weather-id", Name: "weather"}
	stores, err := persisfile.NewNamespaceStores(ctx, cfg, server, weather, persisfile.NamespaceStoreOptions{})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(stores.Paths.DAGsDir, 0o750))

	lease, err := startLockLease(ctx, lock, testLeaseStale)
	require.NoError(t, err)
	process := &Scheduler{quit: make(chan any), clock: time.Now, dagExecutor: &DAGExecutor{}, dirLock: lock}
	process.lease.Store(lease)

	store := &mockStateStore{state: newMockState(time.Now().Truncate(time.Minute))}
	baseConfig := stores.BaseConfig()
	unit, err := process.newUnit(cfg, weather, stores, Dependencies{
		EntryReader: filedag.NewFileEntryReader(stores.Paths.DAGsDir, stores.DAGRepository,
			false, baseConfig),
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
	return unit, store
}

// A unit runs under the lock of the scheduler it runs in, so its planner
// saves no state as it stops once that lock is lost.
func TestUnitSavesNoStateWithoutProcessLock(t *testing.T) {
	t.Parallel()

	var lost atomic.Bool
	unit, store := newLeasedUnit(t, &scriptedLock{heartbeat: func(int32) error {
		if lost.Load() {
			return dirlock.ErrLockNotHeld
		}
		return nil
	}})
	require.NoError(t, unit.planner.Init(context.Background(), nil))
	saved := store.saveCount()
	require.Equal(t, 1, saved, "Init saves the state while the lock is held")

	lost.Store(true)
	unit.planner.Advance(nextTick())
	unit.planner.Stop(context.Background())

	require.Equal(t, saved, store.saveCount(), "state saved without the lock")
}

// A unit that finds the lock of its scheduler lost as it starts fails to
// start: its planner, once started, would save state without the lock.
func TestUnitStartFailsWithoutProcessLock(t *testing.T) {
	t.Parallel()

	// The first renewal confirms the lock as it is acquired, and the next
	// finds it taken over.
	unit, store := newLeasedUnit(t, &scriptedLock{heartbeat: func(beat int32) error {
		if beat > 1 {
			return dirlock.ErrLockNotHeld
		}
		return nil
	}})

	var loops sync.WaitGroup
	err := unit.startAsUnit(context.Background(), &loops)

	require.ErrorIs(t, err, ErrLockLost)
	loops.Wait()
	require.False(t, unit.planner.started.Load(), "the planner started without the lock")
	require.Zero(t, store.saveCount(), "state saved without the lock")
}

// A unit's notifications read their namespace's display name as the registry
// was last heard, so a rename shows without restarting the unit, and the
// namespace's name before the registry is heard.
func TestNamespaceUnitsDisplayName(t *testing.T) {
	t.Parallel()

	var none *namespaceUnits
	assert.Equal(t, "ops", none.displayNameOf("ops")())

	u := &namespaceUnits{missing: map[string]bool{}}
	ops := u.displayNameOf("ops")
	assert.Equal(t, "ops", ops())
	u.namespaces = []namespace.Namespace{{ID: "id-ops", Name: "Ops", DisplayName: "Ops Team"}}
	u.publishRegistered()
	assert.Equal(t, "Ops Team", ops())
	u.namespaces[0].DisplayName = "Operations"
	u.publishRegistered()
	assert.Equal(t, "Operations", ops())
}
