// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
)

// A live run of another namespace's DAG of the same name and queue holds back
// no restart and fills no queue of the default namespace, nor the reverse.
func TestNamespaceLeasesShowOwnRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))
	now := time.Now().UnixMilli()
	weather := dispatch.NamespaceScope{ID: "weather-id"}
	for key, scope := range map[string]dispatch.NamespaceScope{"default-key": {}, "weather-key": weather} {
		require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
			AttemptKey: key, AttemptID: "attempt-1", DAGRun: ir.NewDAGRunRef("etl", key),
			QueueName: "etl", WorkerID: "worker-1", ClaimedAt: now, LastHeartbeatAt: now, Namespace: scope,
		}))
	}

	for scope, want := range map[dispatch.NamespaceScope]string{{}: "default-key", weather: "weather-key"} {
		own := ownLeases(leases, scope)
		all, err := own.ListAll(ctx)
		require.NoError(t, err)
		require.Len(t, all, 1, scope)
		assert.Equal(t, want, all[0].AttemptKey)
		queued, err := own.ListByQueue(ctx, "etl")
		require.NoError(t, err)
		require.Len(t, queued, 1, scope)
		assert.Equal(t, want, queued[0].AttemptKey)
	}
	assert.Nil(t, ownLeases(nil, weather))
}

// A namespace's webhook store that fails to open reads as unreadable, and is
// opened again at the next read.
func TestOpeningWebhooksRetriesTheOpen(t *testing.T) {
	t.Parallel()
	opens := 0
	webhooks := &openingWebhooks{open: func() (publicwebhook.Webhooks, error) {
		opens++
		if opens == 1 {
			return nil, errors.New("encryption key unreadable")
		}
		return emptyWebhooks{}, nil
	}}
	_, err := webhooks.ListComplete(context.Background())
	require.Error(t, err)
	list, err := webhooks.ListComplete(context.Background())
	require.NoError(t, err)
	assert.Empty(t, list)
	_, err = webhooks.GetByID(context.Background(), "w1")
	assert.ErrorIs(t, err, auth.ErrWebhookNotFound)
	assert.Equal(t, 2, opens, "an opened store is kept")
}

type emptyWebhooks struct{}

func (emptyWebhooks) ListComplete(context.Context) ([]*auth.Webhook, error) { return nil, nil }

func (emptyWebhooks) GetByID(context.Context, string) (*auth.Webhook, error) {
	return nil, auth.ErrWebhookNotFound
}
