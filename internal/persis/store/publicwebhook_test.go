// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/publicwebhook"
)

func newPublicWebhookStore() *store.PublicWebhookStore {
	return store.NewPublicWebhookStore(testutil.NewMemoryBackend().Collection("public_webhooks"))
}

// A log keeps the latest deliveries, newest first, and a delivery sent again
// replaces its earlier entry.
func TestPublicWebhookLog(t *testing.T) {
	ctx := context.Background()
	s := newPublicWebhookStore()

	log, err := s.Log(ctx, "wh-1")
	require.NoError(t, err)
	assert.Empty(t, log.Deliveries)

	for i := range publicwebhook.LogSize + 2 {
		require.NoError(t, s.AddDelivery(ctx, "wh-1", publicwebhook.Delivery{ID: fmt.Sprintf("d-%d", i), Outcome: publicwebhook.OutcomeWaiting}))
	}
	started := publicwebhook.Delivery{ID: "d-15", Outcome: publicwebhook.OutcomeStarted, RunID: "d-15"}
	require.NoError(t, s.AddDelivery(ctx, "wh-1", started))
	require.NoError(t, s.AddDelivery(ctx, "wh-1", publicwebhook.Delivery{ID: "d-15", Outcome: publicwebhook.OutcomeSkipped}))

	log, err = s.Log(ctx, "wh-1")
	require.NoError(t, err)
	require.Len(t, log.Deliveries, publicwebhook.LogSize)
	assert.Equal(t, started, log.Deliveries[0])
	assert.Equal(t, "d-21", log.Deliveries[1].ID)
	ids := make([]string, len(log.Deliveries))
	for i, d := range log.Deliveries {
		ids[i] = d.ID
	}
	assert.NotContains(t, ids, "d-0", "the oldest deliveries are dropped")
	assert.Len(t, ids, publicwebhook.LogSize)

	other, err := s.Log(ctx, "wh-2")
	require.NoError(t, err)
	assert.Empty(t, other.Deliveries, "logs are per webhook")

	require.NoError(t, s.DeleteLog(ctx, "wh-1"))
	log, err = s.Log(ctx, "wh-1")
	require.NoError(t, err)
	assert.Empty(t, log.Deliveries)
}

func TestPublicWebhookReplay(t *testing.T) {
	ctx := t.Context()
	col := testutil.NewMemoryBackend().Collection("public_webhooks")
	s := store.NewPublicWebhookStore(col)
	now := time.Now()
	for _, d := range []publicwebhook.Delivery{
		{ID: "expired", Received: now.Add(-8 * 24 * time.Hour), Outcome: publicwebhook.OutcomeStarted},
		{ID: "recent", Received: now.Add(-6 * 24 * time.Hour), Outcome: publicwebhook.OutcomeStarted},
		{ID: "skipped", Received: now, Outcome: publicwebhook.OutcomeSkipped},
	} {
		require.NoError(t, s.AddDelivery(ctx, "one", d))
	}
	for i := range publicwebhook.LogSize {
		require.NoError(t, s.AddDelivery(ctx, "one", publicwebhook.Delivery{ID: fmt.Sprint(i)}))
	}
	s = store.NewPublicWebhookStore(col)
	check := func(hook, id string, want bool) {
		t.Helper()
		got, err := s.Started(ctx, hook, id)
		require.NoError(t, err)
		assert.Equal(t, want, got, "%s/%s", hook, id)
	}
	check("one", "recent", true)
	check("one", "expired", false)
	check("one", "skipped", false)
	check("one", "new", false)
	check("two", "recent", false)
	require.NoError(t, s.DeleteLog(ctx, "one"))
	check("one", "recent", false)
}

func TestPublicWebhookDeleteCorruptBucket(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	col := file.NewCollection(dir)
	s := store.NewPublicWebhookStore(col)
	for _, hook := range []string{"one", "one-more"} {
		require.NoError(t, s.AddDelivery(ctx, hook, publicwebhook.Delivery{
			ID: "started", Received: time.Now(), Outcome: publicwebhook.OutcomeStarted, RunID: "started",
		}))
		for i := range publicwebhook.LogSize {
			require.NoError(t, s.AddDelivery(ctx, hook, publicwebhook.Delivery{ID: fmt.Sprint(i)}))
		}
	}
	buckets, err := col.RecordIDs(ctx, "started/one/")
	require.NoError(t, err)
	require.Len(t, buckets, 1)
	path := filepath.Join(dir, buckets[0]+".json")
	require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
	_, err = col.Get(ctx, buckets[0])
	require.ErrorIs(t, err, persis.ErrCorrupt)

	require.NoError(t, s.DeleteLog(ctx, "one"))
	assert.NoFileExists(t, path)
	started, err := s.Started(ctx, "one-more", "started")
	require.NoError(t, err)
	assert.True(t, started)
}

func TestPublicWebhookMissed(t *testing.T) {
	ctx := context.Background()
	s := newPublicWebhookStore()
	first := time.Date(2026, 10, 14, 1, 0, 0, 0, time.UTC)

	require.NoError(t, s.AddMissed(ctx, "wh-1", 2, 0, first))
	require.NoError(t, s.AddMissed(ctx, "wh-1", 1, 3, first.Add(time.Hour)))
	log, err := s.Log(ctx, "wh-1")
	require.NoError(t, err)
	assert.Equal(t, publicwebhook.Missed{Expired: 3, Refused: 3, Since: first}, log.Missed)

	require.NoError(t, s.ClearMissed(ctx, "wh-1"))
	log, err = s.Log(ctx, "wh-1")
	require.NoError(t, err)
	assert.Equal(t, publicwebhook.Missed{}, log.Missed)
}

// Deliveries added at once, as from several in flight, are all kept.
func TestPublicWebhookConcurrentDeliveries(t *testing.T) {
	ctx := context.Background()
	s := newPublicWebhookStore()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			assert.NoError(t, s.AddDelivery(ctx, "wh-1", publicwebhook.Delivery{ID: fmt.Sprintf("d-%d", i)}))
		})
	}
	wg.Wait()
	log, err := s.Log(ctx, "wh-1")
	require.NoError(t, err)
	assert.Len(t, log.Deliveries, 8)
}

func TestPublicWebhookStatus(t *testing.T) {
	ctx := context.Background()
	s := newPublicWebhookStore()

	status, err := s.Status(ctx)
	require.NoError(t, err)
	assert.Equal(t, publicwebhook.Status{}, status)

	want := publicwebhook.Status{
		Connected: true,
		URL:       "https://hooks.example/obj",
		MaxHooks:  1,
		LeftOut:   []string{"d2"},
		UpdatedAt: time.Date(2026, 10, 14, 1, 0, 0, 0, time.UTC),
	}
	require.NoError(t, s.SetStatus(ctx, want))
	status, err = s.Status(ctx)
	require.NoError(t, err)
	assert.Equal(t, want, status)
}
