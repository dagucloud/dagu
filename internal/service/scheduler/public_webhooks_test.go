// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type profileResolverFunc func() (string, error)

func (f profileResolverFunc) ResolveProfile(context.Context, string, string) (string, error) {
	return f()
}

// A DAG whose default profile cannot run fails its deliveries; a profile
// store that cannot be read only delays them.
func TestWebhookRunsProfileErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		labels  []string
		err     error
		invalid bool
	}{
		{name: "disabled profile", err: fmt.Errorf("runtime profile prod: %w", profile.ErrDisabled), invalid: true},
		{name: "missing profile", err: fmt.Errorf("runtime profile prod: %w", profile.ErrNotFound), invalid: true},
		{name: "invalid workspace label", labels: []string{"workspace=bad/name"}, invalid: true},
		{name: "unreadable profile store", err: errors.New("read profiles: input/output error")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := &webhookRuns{dagExecutor: NewDAGExecutor(nil, nil, "", "",
				WithDAGExecutorProfileResolver(profileResolverFunc(func() (string, error) { return "", tc.err })))}
			dag := &ir.DAG{Name: "ci", Labels: ir.NewLabels(tc.labels)}

			err := runs.Enqueue(context.Background(), &auth.Webhook{DAGName: "ci.yaml"}, dag, "delivery-1", "")
			require.Error(t, err)
			assert.Equal(t, tc.invalid, errors.Is(err, publicwebhook.ErrInvalidRun), err)
		})
	}
}

// The cap on a webhook's deliveries counts the runs waiting on its DAG's
// queue. A DAG whose runs resolve their own queues has no one queue, so its
// runs waiting on any queue count, and those of other DAGs do not.
func TestWebhookRunsQueuedInQueuesFromParams(t *testing.T) {
	f := newQueueFixture(t)
	for _, item := range []struct{ queue, dag, id string }{
		{"bench-a", "device-dag", "run-1"},
		{"bench-b", "device-dag", "run-2"},
		{"bench-a", "other-dag", "run-3"},
	} {
		require.NoError(t, f.queueStore.Enqueue(f.ctx, item.queue, queuedomain.QueuePriorityLow, ir.NewDAGRunRef(item.dag, item.id)))
	}
	runs := &webhookRuns{queueStore: f.queueStore}
	dag := &ir.DAG{Name: "device-dag", Queue: "bench-${params.DEVICE_ID}"}

	queued, err := runs.Queued(f.ctx, &auth.Webhook{DAGName: "device-dag"}, dag)
	require.NoError(t, err)
	assert.Equal(t, 2, queued)
}

func TestPublicWebhookReplayNamespace(t *testing.T) {
	f := newIdleUnitsFixture(t, 0)
	first, second := f.create(t, "first"), f.create(t, "second")
	a := &auth.Webhook{ID: "a", DAGName: "job"}
	b := &auth.Webhook{ID: "b", DAGName: "job"}
	f.process.webhooks = &fakeWebhooks{}
	f.webhooks = map[string]publicwebhook.Webhooks{
		first.Name:  &fakeWebhooks{list: []*auth.Webhook{a}},
		second.Name: &fakeWebhooks{list: []*auth.Webhook{b}},
	}
	f.writeDAGFile(t, first, "job", "name: runtime-name\nsteps:\n  - run: echo ok\n")
	f.writeDAGFile(t, second, "job", "name: runtime-name\nsteps:\n  - run: echo ok\n")
	f.startUnits(t)
	f.registry.show(f.defaults, first, second)
	f.requireRunning(t, first.ID)
	f.requireRunning(t, second.ID)
	every := newNamespaceWebhooks(f.process)
	_, err := every.ListComplete(t.Context())
	require.NoError(t, err)
	dag, err := every.DAG(t.Context(), a)
	require.NoError(t, err)
	require.NoError(t, every.Enqueue(t.Context(), a, dag, "shared-id", ""))
	log := store.NewPublicWebhookStore(testutil.NewMemoryBackend().Collection(persis.CollectionPublicWebhooks))
	require.NoError(t, log.AddDelivery(t.Context(), a.ID, publicwebhook.Delivery{
		ID: "shared-id", RunID: "shared-id", Received: time.Now(), Outcome: publicwebhook.OutcomeStarted,
	}))
	for i := range publicwebhook.LogSize {
		require.NoError(t, log.AddDelivery(t.Context(), a.ID, publicwebhook.Delivery{ID: fmt.Sprint(i)}))
	}
	for _, hook := range []*auth.Webhook{a, b} {
		wh, err := every.GetByID(t.Context(), hook.ID)
		require.NoError(t, err)
		started, err := log.Started(t.Context(), wh.ID, "shared-id")
		require.NoError(t, err)
		assert.Equal(t, hook == a, started)
	}
}

// The relay the scheduler holds takes the public webhooks of every namespace
// it schedules, once the units that start with it have started, and a
// delivery to a namespace's webhook queues the run in that namespace. A
// namespace whose webhooks cannot be read keeps its URLs as last read, as
// does one whose unit stops while the registry holds it; one the registry
// drops leaves the relay's set.
func TestPublicWebhooksOfEveryNamespace(t *testing.T) {
	t.Parallel()
	f := newIdleUnitsFixture(t, 0)
	report := &auth.Webhook{ID: "d1", DAGName: "report", Public: &auth.WebhookPublic{Token: "t1"}}
	forecast := &auth.Webhook{ID: "w1", DAGName: "forecast", Public: &auth.WebhookPublic{Token: "t2"}}
	weatherHooks := &fakeWebhooks{list: []*auth.Webhook{forecast}}
	f.process.webhooks = &fakeWebhooks{list: []*auth.Webhook{report}}
	f.webhooks = map[string]publicwebhook.Webhooks{"weather": weatherHooks}
	weather := f.create(t, "weather")
	f.writeDAG(t, weather, "forecast")
	f.startUnits(t)
	select {
	case <-f.units.ready:
		require.FailNow(t, "ready before the registry was heard")
	default:
	}
	f.registry.show(f.defaults, weather)
	f.requireRunning(t, weather.ID)
	select {
	case <-f.units.ready:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "not ready once the units started")
	}
	every := newNamespaceWebhooks(f.process)

	// Until a namespace's webhooks were read once, the relay keeps its set.
	weatherHooks.fail(errors.New("unreadable record"))
	_, err := every.ListComplete(context.Background())
	require.Error(t, err)
	weatherHooks.fail(nil)

	all, err := every.ListComplete(context.Background())
	require.NoError(t, err)
	assert.ElementsMatch(t, []*auth.Webhook{report, forecast}, all)
	found, err := every.GetByID(context.Background(), "w1")
	require.NoError(t, err)
	assert.Same(t, forecast, found)

	weatherHooks.fail(errors.New("unreadable record"))
	all, err = every.ListComplete(context.Background())
	require.NoError(t, err)
	assert.ElementsMatch(t, []*auth.Webhook{report, forecast}, all, "an unreadable namespace keeps its URLs")
	found, err = every.GetByID(context.Background(), "d1")
	require.NoError(t, err, "an unreadable namespace hides no other namespace's webhook")
	assert.Same(t, report, found)
	weatherHooks.fail(nil)

	dag, err := every.DAG(context.Background(), forecast)
	require.NoError(t, err)
	require.NoError(t, every.Enqueue(context.Background(), forecast, dag, "delivery-1", ""))
	unit, ok := f.units.snapshot()[weather.ID]
	require.True(t, ok)
	queued, err := unit.stores.QueueStore.Len(context.Background(), dag.ProcGroup())
	require.NoError(t, err)
	assert.Equal(t, 1, queued, "the run waits in the namespace's queue")
	queued, err = every.Queued(context.Background(), forecast, dag)
	require.NoError(t, err)
	assert.Equal(t, 1, queued)

	// A library DAG the name finds is not found.
	library := unit.scheduler.webhookRuns()
	library.libraryDAG = func(context.Context, string) (bool, error) { return true, nil }
	_, err = library.DAG(context.Background(), forecast)
	assert.ErrorIs(t, err, persis.ErrDAGNotFound)

	unit.scheduler.endRelay()
	assert.ErrorIs(t, every.Enqueue(context.Background(), forecast, dag, "delivery-2", ""), publicwebhook.ErrUnavailable,
		"a stopping unit takes no more deliveries; they wait at the relay")

	// A registered namespace whose unit stopped, here for its missing DAG
	// directory, keeps its URLs, and its deliveries wait.
	require.NoError(t, os.RemoveAll(filepath.Join(f.cfg.Paths.NamespacesDir, weather.Name)))
	require.Eventually(t, func() bool { return !f.units.isRunning(weather.ID) }, 5*time.Second, 10*time.Millisecond)
	all, err = every.ListComplete(context.Background())
	require.NoError(t, err)
	assert.ElementsMatch(t, []*auth.Webhook{report, forecast}, all)
	_, err = every.GetByID(context.Background(), "w1")
	assert.ErrorIs(t, err, publicwebhook.ErrUnavailable)

	// Marked deleting, which a delete may undo, the namespace keeps its URLs
	// and its deliveries wait; dropped from the registry, it leaves the set.
	deleting := weather
	deleting.Deleting = true
	f.registry.show(f.defaults, deleting)
	all, err = every.ListComplete(context.Background())
	require.NoError(t, err)
	assert.ElementsMatch(t, []*auth.Webhook{report, forecast}, all)
	_, err = every.GetByID(context.Background(), "w1")
	assert.ErrorIs(t, err, publicwebhook.ErrUnavailable)

	f.registry.show(f.defaults)
	all, err = every.ListComplete(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []*auth.Webhook{report}, all)
	_, err = every.GetByID(context.Background(), "w1")
	assert.ErrorIs(t, err, auth.ErrWebhookNotFound)
}

// A delivery to a namespace marked deleting queues nothing, even before the
// relay's next read of the webhooks; it waits, since the delete may be
// refused.
func TestPublicWebhooksHoldADeletingNamespace(t *testing.T) {
	t.Parallel()
	f := newIdleUnitsFixture(t, 0)
	forecast := &auth.Webhook{ID: "w1", DAGName: "forecast", Public: &auth.WebhookPublic{Token: "t2"}}
	f.process.webhooks = &fakeWebhooks{}
	f.webhooks = map[string]publicwebhook.Webhooks{"weather": &fakeWebhooks{list: []*auth.Webhook{forecast}}}
	weather := f.create(t, "weather")
	f.writeDAG(t, weather, "forecast")
	f.startUnits(t)
	f.registry.show(f.defaults, weather)
	f.requireRunning(t, weather.ID)
	every := newNamespaceWebhooks(f.process)
	_, err := every.ListComplete(context.Background())
	require.NoError(t, err)

	deleting := weather
	deleting.Deleting = true
	f.registry.show(f.defaults, deleting)
	assert.ErrorIs(t, every.Enqueue(context.Background(), forecast, &ir.DAG{Name: "forecast"}, "delivery-1", ""), publicwebhook.ErrUnavailable)
}

// A registered namespace whose unit has not run since the scheduler
// started holds back the relay's set, which would otherwise drop what
// waits for its URLs; a missing one does not.
func TestPublicWebhooksWaitForEveryNamespace(t *testing.T) {
	t.Parallel()
	f := newIdleUnitsFixture(t, 0)
	f.process.webhooks = &fakeWebhooks{}
	f.failOpen = map[string]bool{"sim": true}
	f.startUnits(t)
	sim := f.create(t, "sim")
	f.writeDAG(t, sim, "auction")
	f.registry.show(f.defaults, sim)
	f.awaitPasses(t, 1)
	every := newNamespaceWebhooks(f.process)

	_, err := every.ListComplete(context.Background())
	assert.Error(t, err)

	require.NoError(t, os.RemoveAll(filepath.Join(f.cfg.Paths.NamespacesDir, sim.Name)))
	f.awaitPasses(t, 2)
	_, err = every.ListComplete(context.Background())
	assert.NoError(t, err)
}

// fakeWebhooks is a namespace's webhooks.
type fakeWebhooks struct {
	list []*auth.Webhook
	mu   sync.Mutex
	err  error
}

func (w *fakeWebhooks) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.err = err
}

func (w *fakeWebhooks) ListComplete(context.Context) ([]*auth.Webhook, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return nil, w.err
	}
	return w.list, nil
}

func (w *fakeWebhooks) GetByID(_ context.Context, id string) (*auth.Webhook, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return nil, w.err
	}
	for _, wh := range w.list {
		if wh.ID == id {
			return wh, nil
		}
	}
	return nil, auth.ErrWebhookNotFound
}

// A delivery records its run's events in the namespace of the webhook.
func TestPublicWebhookEventsInTheWebhooksNamespace(t *testing.T) {
	t.Parallel()
	root, unit := eventstore.New(nil), eventstore.New(nil)
	source := eventstore.Source{Service: "scheduler"}
	ctx := eventstore.WithContext(context.Background(), root, source)

	service, got, ok := eventstore.FromContext(inNamespaceEvents(ctx, &Scheduler{events: unit}))
	require.True(t, ok)
	assert.Same(t, unit, service)
	assert.Equal(t, source.Service, got.Service)
	_, _, ok = eventstore.FromContext(inNamespaceEvents(ctx, &Scheduler{}))
	assert.False(t, ok, "a namespace without an event store records none in another")
}

// Stopping the relay waits until it has stopped, so it sends no set after
// the units start stopping, and no relay starts after it.
func TestEndRelayConnectionWaitsForTheRelay(t *testing.T) {
	t.Parallel()
	s := &Scheduler{}
	ctx, cancel := context.WithCancel(context.Background())
	require.True(t, s.holdRelay(cancel))
	var ended atomic.Bool
	go func() {
		<-ctx.Done()
		ended.Store(true)
		s.relayStopped.Done()
	}()
	s.endRelayConnection()
	assert.True(t, ended.Load())
	assert.False(t, s.holdRelay(func() {}))
}
