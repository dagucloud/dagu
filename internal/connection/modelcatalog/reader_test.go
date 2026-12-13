// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package modelcatalog_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/modelcatalog"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

const waitFor = 10 * time.Second

// A reader gets the stored catalog. A missing catalog, and one whose last
// good read is 24 hours old, start one read in the background, and a fresh
// one starts none.
func TestCatalogReadsWhenDue(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	fetcher := &fakeFetcher{}
	r := f.reader(t, fetcher)

	catalog, err := r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	assert.Empty(t, catalog.Models)
	waitModels(t, r, f.conn, "model-1")
	assert.Equal(t, 1, fetcher.count(), "a fresh catalog starts no read")

	f.clock.advance(24 * time.Hour)
	catalog, err = r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	assert.Equal(t, []connection.Model{{ID: "model-1"}}, catalog.Models, "a reader gets the old catalog at once")
	waitModels(t, r, f.conn, "model-2")
	settle(t, r, f.conn)
}

// A failed read keeps the last good models and records its error. For 60
// seconds no reader starts another read.
func TestFailedReadKeepsModels(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	fetcher := &fakeFetcher{}
	r := f.reader(t, fetcher)
	good, err := r.Reload(t.Context(), f.conn)
	require.NoError(t, err)

	f.clock.advance(25 * time.Hour)
	fetcher.fail(errors.New("the provider answered 401 Unauthorized"))
	failed, err := r.Reload(t.Context(), f.conn)
	require.NoError(t, err, "a failed read is in the catalog")
	assert.Equal(t, good.Models, failed.Models)
	assert.Equal(t, good.RefreshedAt, failed.RefreshedAt)
	assert.Equal(t, "the provider answered 401 Unauthorized", failed.Error)
	assert.Equal(t, f.clock.now(), failed.ErrorAt)

	f.clock.advance(59 * time.Second)
	_, err = r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	assert.Equal(t, 2, fetcher.count(), "a recent failure holds readers")

	fetcher.fail(nil)
	f.clock.advance(time.Second)
	_, err = r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	assert.Empty(t, waitModels(t, r, f.conn, "model-3").Error, "a good read clears the error")
	settle(t, r, f.conn)
}

// A reader that finds a read in flight joins it rather than starting one.
// A refresh during a read, after a change of the key, reads once more when
// it ends, and a reload in flight receives that read's catalog.
func TestReadsJoin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	gate := make(chan struct{})
	fetcher := &fakeFetcher{gate: gate}
	r := f.reader(t, fetcher)

	reloaded := make(chan *connection.ModelCatalog, 1)
	go func() {
		catalog, err := r.Reload(t.Context(), f.conn)
		assert.NoError(t, err)
		reloaded <- catalog
	}()
	require.Eventually(t, func() bool { return fetcher.count() == 1 }, waitFor, time.Millisecond)
	_, err := r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	r.Refresh(t.Context(), f.conn)
	gate <- struct{}{}
	gate <- struct{}{}
	assert.Equal(t, []connection.Model{{ID: "model-2"}}, (<-reloaded).Models)
	assert.Equal(t, 2, fetcher.count())
}

// A connection with no models URL has no catalog, and nothing reads one.
func TestNoModelsURL(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	fetcher := &fakeFetcher{}
	r := f.reader(t, fetcher)
	custom, err := f.store.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "custom", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolOpenAIChat: {Origin: "https://models.example.com", Auth: connection.AuthBearer},
		}},
	})
	require.NoError(t, err)
	// openai lists its models under openai-responses, which this one lacks.
	chatOnly, err := f.store.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "chat-only", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "openai", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolOpenAIChat: {Origin: "https://api.openai.com", Auth: connection.AuthBearer},
		}},
	})
	require.NoError(t, err)

	for _, conn := range []*connection.Connection{custom, chatOnly} {
		_, err = r.Catalog(t.Context(), conn)
		require.ErrorIs(t, err, modelcatalog.ErrNoModelsURL)
		_, err = r.Reload(t.Context(), conn)
		require.ErrorIs(t, err, modelcatalog.ErrNoModelsURL)
		r.Refresh(t.Context(), conn)
	}
	assert.Zero(t, fetcher.count())
}

type fixture struct {
	cfg   *config.Config
	store connection.Store
	conn  *connection.Connection
	clock *clock
}

// newFixture returns an anthropic model connection without a catalog.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		cfg:   &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}},
		clock: &clock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)},
	}
	s, err := file.NewServerStores(f.cfg).ConnectionStore()
	require.NoError(t, err)
	f.store = s
	f.conn, err = s.Create(t.Context(), &connection.Connection{
		Workspace: "ops", Name: "main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "anthropic", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolAnthropicMessages: {Origin: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
		}},
	})
	require.NoError(t, err)
	return f
}

func (f *fixture) reader(t *testing.T, fetcher modelcatalog.Fetcher) *modelcatalog.Reader {
	t.Helper()
	stores := file.NewServerStores(f.cfg)
	s, err := stores.ConnectionStore()
	require.NoError(t, err)
	r, err := modelcatalog.New(modelcatalog.Config{Store: s, Locks: stores.ConnectionCatalogLocks(), Fetcher: fetcher, Now: f.clock.now})
	require.NoError(t, err)
	return r
}

// waitModels waits until r's catalog of conn holds one model, id, and
// returns it.
func waitModels(t *testing.T, r *modelcatalog.Reader, conn *connection.Connection, id string) *connection.ModelCatalog {
	t.Helper()
	var catalog *connection.ModelCatalog
	require.Eventually(t, func() bool {
		var err error
		catalog, err = r.Catalog(context.Background(), conn)
		return err == nil && len(catalog.Models) == 1 && catalog.Models[0].ID == id
	}, waitFor, time.Millisecond)
	return catalog
}

// settle waits until no read of conn's catalog runs in the background, so
// none writes to the data directory after the test.
func settle(t *testing.T, r *modelcatalog.Reader, conn *connection.Connection) {
	t.Helper()
	_, err := r.Reload(t.Context(), conn)
	require.NoError(t, err)
}

// fakeFetcher returns the model model-<n> on its nth read, or fails with
// err. With gate, each read waits for a value of it.
type fakeFetcher struct {
	gate chan struct{}

	mu    sync.Mutex
	calls int
	err   error
}

func (f *fakeFetcher) ReadModels(ctx context.Context, _ *connection.Connection) ([]connection.Model, bool, error) {
	f.mu.Lock()
	f.calls++
	n, err := f.calls, f.err
	f.mu.Unlock()
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	if err != nil {
		return nil, false, err
	}
	return []connection.Model{{ID: fmt.Sprintf("model-%d", n)}}, false, nil
}

func (f *fakeFetcher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeFetcher) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}
