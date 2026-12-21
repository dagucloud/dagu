// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

func TestRestartBackoffStore(t *testing.T) {
	ctx := context.Background()
	s := store.NewRestartBackoffStore(testutil.NewMemoryBackend().Collection("scheduler"))

	backoff, err := s.Load(ctx)
	require.NoError(t, err)
	assert.Empty(t, backoff, "a store that was never written is empty")

	want := map[string]schedulerstate.RestartBackoff{"svc": {RunID: "run-3", Failures: 3}}
	require.NoError(t, s.Save(ctx, want))
	backoff, err = s.Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, want, backoff)

	require.NoError(t, s.Save(ctx, map[string]schedulerstate.RestartBackoff{}))
	backoff, err = s.Load(ctx)
	require.NoError(t, err)
	assert.Empty(t, backoff, "a save replaces what was there")
}

// Each namespace's backoff is saved apart, so one namespace's save keeps
// every other namespace's backoff, the default namespace's included.
func TestRestartBackoffStoreForNamespace(t *testing.T) {
	ctx := context.Background()
	s := store.NewRestartBackoffStore(testutil.NewMemoryBackend().Collection("scheduler"))
	weather, sim := s.ForNamespace("weather-id"), s.ForNamespace("sim-id")

	defaults := map[string]schedulerstate.RestartBackoff{"svc": {RunID: "run-1", Failures: 1}}
	forecast := map[string]schedulerstate.RestartBackoff{"svc": {RunID: "run-2", Failures: 2}}
	require.NoError(t, s.Save(ctx, defaults))
	require.NoError(t, weather.Save(ctx, forecast))
	require.NoError(t, sim.Save(ctx, nil))

	for _, tt := range []struct {
		store schedulerstate.RestartBackoffStore
		want  map[string]schedulerstate.RestartBackoff
	}{
		{store: s, want: defaults},
		{store: weather, want: forecast},
		{store: sim, want: nil},
	} {
		backoff, err := tt.store.Load(ctx)
		require.NoError(t, err)
		assert.Equal(t, tt.want, backoff)
	}

	require.NoError(t, s.Save(ctx, nil))
	backoff, err := weather.Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, forecast, backoff, "the default namespace's save keeps another namespace's backoff")
}

// A save after a failed read fails and keeps the other namespaces' backoff,
// while a record that does not decode is replaced.
func TestRestartBackoffStoreSaveAfterFailedRead(t *testing.T) {
	ctx := context.Background()
	col := &flakyCollection{Collection: testutil.NewMemoryBackend().Collection("scheduler")}
	s := store.NewRestartBackoffStore(col)
	weather := map[string]schedulerstate.RestartBackoff{"svc": {RunID: "run-2", Failures: 2}}
	require.NoError(t, s.ForNamespace("weather-id").Save(ctx, weather))

	col.failGet = errors.New("storage unavailable")
	require.Error(t, s.Save(ctx, map[string]schedulerstate.RestartBackoff{"svc": {RunID: "run-1", Failures: 1}}))
	col.failGet = nil
	backoff, err := s.ForNamespace("weather-id").Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, weather, backoff)

	col.failGet = fmt.Errorf("decode: %w", persis.ErrCorrupt)
	require.NoError(t, s.Save(ctx, nil))
	col.failGet = nil
	backoff, err = s.ForNamespace("weather-id").Load(ctx)
	require.NoError(t, err)
	assert.Empty(t, backoff, "a record that does not decode is replaced")
}

// flakyCollection fails Get with failGet while it is set.
type flakyCollection struct {
	persis.Collection
	failGet error
}

func (c *flakyCollection) Get(ctx context.Context, id string) (*persis.Record, error) {
	if c.failGet != nil {
		return nil, c.failGet
	}
	return c.Collection.Get(ctx, id)
}
