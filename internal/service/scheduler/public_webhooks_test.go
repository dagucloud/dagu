// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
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

// The relay the scheduler holds takes the public webhooks of every project
// it schedules, and a delivery to a project's webhook queues the run in
// that project. A project whose unit stops leaves the relay's set.
func TestPublicWebhooksOfEveryProject(t *testing.T) {
	t.Parallel()
	f := newIdleUnitsFixture(t, 0)
	report := &auth.Webhook{ID: "d1", DAGName: "report", Public: &auth.WebhookPublic{Token: "t1"}}
	forecast := &auth.Webhook{ID: "w1", DAGName: "forecast", Public: &auth.WebhookPublic{Token: "t2"}}
	f.process.webhooks = fakeWebhooks{report}
	f.webhooks = map[string]publicwebhook.Webhooks{"weather": fakeWebhooks{forecast}}
	f.startUnits(t)
	weather := f.create(t, "weather")
	f.writeDAG(t, weather, "forecast")
	f.registry.show(f.defaults, weather)
	f.requireRunning(t, weather.ID)
	every := projectWebhooks{root: f.process}

	all, err := every.ListComplete(context.Background())
	require.NoError(t, err)
	assert.ElementsMatch(t, []*auth.Webhook{report, forecast}, all)
	found, err := every.GetByID(context.Background(), "w1")
	require.NoError(t, err)
	assert.Same(t, forecast, found)

	dag, err := every.DAG(context.Background(), forecast)
	require.NoError(t, err)
	require.NoError(t, every.Enqueue(context.Background(), forecast, dag, "delivery-1", ""))
	stores, ok := f.units.snapshot()[weather.ID]
	require.True(t, ok)
	queued, err := stores.stores.QueueStore.Len(context.Background(), dag.ProcGroup())
	require.NoError(t, err)
	assert.Equal(t, 1, queued, "the run waits in the project's queue")
	queued, err = every.Queued(context.Background(), forecast, dag)
	require.NoError(t, err)
	assert.Equal(t, 1, queued)

	deleting := weather
	deleting.Deleting = true
	f.registry.show(f.defaults, deleting)
	all, err = every.ListComplete(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []*auth.Webhook{report}, all)
	_, err = every.GetByID(context.Background(), "w1")
	assert.ErrorIs(t, err, auth.ErrWebhookNotFound)
}

// fakeWebhooks is a project's webhooks.
type fakeWebhooks []*auth.Webhook

func (w fakeWebhooks) ListComplete(context.Context) ([]*auth.Webhook, error) { return w, nil }

func (w fakeWebhooks) GetByID(_ context.Context, id string) (*auth.Webhook, error) {
	for _, wh := range w {
		if wh.ID == id {
			return wh, nil
		}
	}
	return nil, auth.ErrWebhookNotFound
}
