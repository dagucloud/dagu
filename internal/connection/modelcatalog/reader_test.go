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
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

const waitFor = 10 * time.Second

// A reader gets the stored catalog. A missing catalog, and one whose last
// good read is as old as the refresh age, start one read in the background,
// and a fresher one starts none.
func TestCatalogReadsWhenDue(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.refreshAge = 6 * time.Hour
	fetcher := &fakeFetcher{}
	r := f.reader(t, fetcher)

	catalog, err := r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	assert.Empty(t, catalog.Models)
	waitModels(t, r, f.conn, "model-1")
	f.clock.advance(6*time.Hour - time.Second)
	_, err = r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	assert.Equal(t, 1, fetcher.count(), "a fresh catalog starts no read")

	f.clock.advance(time.Second)
	catalog, err = r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	assert.Equal(t, []connection.Model{{ID: "model-1"}}, catalog.Models, "a reader gets the old catalog at once")
	waitModels(t, r, f.conn, "model-2")
	settle(t, r, f.conn)
}

// A failed read keeps the last good models and records its error. For 60
// seconds no reader of the process starts another read.
func TestFailedReadKeepsModels(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	fetcher := &fakeFetcher{}
	r := f.reader(t, fetcher)
	good, err := reload(r, f.conn)
	require.NoError(t, err)

	f.clock.advance(25 * time.Hour)
	fetcher.fail(errors.New("the provider answered 401 Unauthorized"))
	failed, err := reload(r, f.conn)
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
// A refresh after a rotation during the read gets the new credential's
// models, and the read with the old one saves nothing.
func TestReadsJoin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	gate := make(chan struct{})
	fetcher := &fakeFetcher{gate: gate}
	r := f.reader(t, fetcher)

	result := reloadAsync(t, r, f.conn)
	require.Eventually(t, func() bool { return fetcher.count() == 1 }, waitFor, time.Millisecond)
	_, err := r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)

	f.rotate(t)
	r.Refresh(f.conn)
	gate <- struct{}{}
	gate <- struct{}{}
	catalog := <-result
	assert.Equal(t, []connection.Model{{ID: "model-2"}}, catalog.Models)
	assert.Equal(t, int64(1), catalog.Generation)
	assert.Equal(t, 2, fetcher.count(), "the refresh found the new credential's models saved")
}

// Two processes that share the data directory read one at a time. A read
// that began with a key rotated since saves nothing of it, and reads again
// with the new key.
func TestReadAcrossProcessesAndRotation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	gate := make(chan struct{})
	first := &fakeFetcher{gate: gate}
	second := &fakeFetcher{}
	rA, rB := f.reader(t, first), f.reader(t, second)

	resultA := reloadAsync(t, rA, f.conn)
	require.Eventually(t, func() bool { return first.count() == 1 }, waitFor, time.Millisecond)
	f.rotate(t)
	resultB := reloadAsync(t, rB, f.conn)
	gate <- struct{}{}
	require.Eventually(t, func() bool { return first.count() == 2 }, waitFor, time.Millisecond)
	stored, err := f.store.ModelCatalog(t.Context(), f.conn)
	require.ErrorIs(t, err, connection.ErrCatalogNotFound, "the read with the old key saved nothing: %v", stored)
	assert.Zero(t, second.count(), "the other process waits for the catalog lock")
	gate <- struct{}{}

	catalogA := <-resultA
	assert.Equal(t, []connection.Model{{ID: "model-2"}}, catalogA.Models)
	catalogB := <-resultB
	assert.Equal(t, []connection.Model{{ID: "model-1"}}, catalogB.Models, "the other process read on its own")
	assert.Equal(t, int64(1), catalogB.Generation)
}

// A read that ends after its connection was removed, by another process,
// saves nothing.
func TestReadAfterDelete(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	gate := make(chan struct{})
	fetcher := &fakeFetcher{gate: gate}
	r := f.reader(t, fetcher)

	errs := make(chan error, 1)
	go func() {
		_, err := r.Reload(t.Context(), f.conn)
		errs <- err
	}()
	require.Eventually(t, func() bool { return fetcher.count() == 1 }, waitFor, time.Millisecond)
	other, err := file.NewServerStores(f.cfg).ConnectionStore()
	require.NoError(t, err)
	require.NoError(t, other.Delete(t.Context(), f.conn.Key()))
	gate <- struct{}{}
	require.ErrorIs(t, <-errs, connection.ErrNotFound)
	_, err = f.store.ModelCatalog(t.Context(), f.conn)
	require.ErrorIs(t, err, connection.ErrCatalogNotFound)
}

// With no refresh age, a reader starts no read, also of a missing catalog,
// and only a Reload or a Refresh reads.
func TestNoRefreshAge(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.refreshAge = 0
	fetcher := &fakeFetcher{}
	r := f.reader(t, fetcher)

	_, err := r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	assert.Never(t, func() bool { return fetcher.count() > 0 }, 50*time.Millisecond, time.Millisecond)

	catalog, err := reload(r, f.conn)
	require.NoError(t, err)
	assert.Equal(t, []connection.Model{{ID: "model-1"}}, catalog.Models)
	f.clock.advance(720 * time.Hour)
	_, err = r.Catalog(t.Context(), f.conn)
	require.NoError(t, err)
	assert.Never(t, func() bool { return fetcher.count() > 1 }, 50*time.Millisecond, time.Millisecond)
}

// The read timeout is the deadline of the provider's read: neither the
// former fixed budget nor the 5 seconds for the save extend it.
func TestReadTimeout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.readTimeout = 3 * time.Second
	fetcher := &deadlineFetcher{}
	r := f.reader(t, fetcher)

	catalog, err := reload(r, f.conn)
	require.NoError(t, err)
	assert.Empty(t, catalog.Error)
	assert.InDelta(t, float64(3*time.Second), float64(fetcher.left), float64(500*time.Millisecond))
}

// A connection with no models URL has no catalog, and nothing reads one.
func TestNoModelsURL(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	fetcher := &fakeFetcher{}
	r := f.reader(t, fetcher)
	// openai lists its models under openai-responses, which this one lacks.
	chatOnly, err := f.store.Create(t.Context(), &connection.Connection{
		Namespace: namespace.DefaultName, Name: "chat-only", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "openai", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolOpenAIChat: {Origin: "https://api.openai.com", Auth: connection.AuthBearer},
		}},
	})
	require.NoError(t, err)

	_, err = r.Catalog(t.Context(), chatOnly)
	require.ErrorIs(t, err, modelcatalog.ErrNoModelsURL)
	_, err = r.Reload(t.Context(), chatOnly)
	require.ErrorIs(t, err, modelcatalog.ErrNoModelsURL)
	r.Refresh(chatOnly)
	assert.Zero(t, fetcher.count())
}

type fixture struct {
	cfg   *config.Config
	store connection.Store
	conn  *connection.Connection
	clock *clock
	// refreshAge and readTimeout configure the readers of the fixture.
	refreshAge  time.Duration
	readTimeout time.Duration
}

// newFixture returns an anthropic model connection without a catalog.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		cfg:         &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}},
		clock:       &clock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)},
		refreshAge:  24 * time.Hour,
		readTimeout: 30 * time.Second,
	}
	s, err := file.NewServerStores(f.cfg).ConnectionStore()
	require.NoError(t, err)
	f.store = s
	f.conn, err = s.Create(t.Context(), &connection.Connection{
		Namespace: namespace.DefaultName, Name: "main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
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
	r, err := modelcatalog.New(modelcatalog.Config{
		Store: s, Locks: stores.ConnectionLocks(), CatalogLocks: stores.ConnectionCatalogLocks(), Fetcher: fetcher,
		RefreshAge: f.refreshAge, ReadTimeout: f.readTimeout, Now: f.clock.now,
	})
	require.NoError(t, err)
	return r
}

// rotate stands for a rotation of the connection's key: a new credential
// generation.
func (f *fixture) rotate(t *testing.T) {
	t.Helper()
	_, err := f.store.UpdateTokenState(t.Context(), f.conn, func(st *connection.TokenState) error {
		st.Generation++
		return nil
	})
	require.NoError(t, err)
}

func reload(r *modelcatalog.Reader, conn *connection.Connection) (*connection.ModelCatalog, error) {
	return r.Reload(context.Background(), conn)
}

// reloadAsync reloads conn's catalog in the background and sends the
// catalog once the reload ends.
func reloadAsync(t *testing.T, r *modelcatalog.Reader, conn *connection.Connection) <-chan *connection.ModelCatalog {
	t.Helper()
	result := make(chan *connection.ModelCatalog, 1)
	go func() {
		catalog, err := r.Reload(context.Background(), conn)
		assert.NoError(t, err)
		result <- catalog
	}()
	return result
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
	_, err := reload(r, conn)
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

// deadlineFetcher records how long its read had until its deadline, and
// reads no model.
type deadlineFetcher struct {
	left time.Duration
}

func (f *deadlineFetcher) ReadModels(ctx context.Context, _ *connection.Connection) ([]connection.Model, bool, error) {
	if deadline, ok := ctx.Deadline(); ok {
		f.left = time.Until(deadline)
	}
	return nil, false, nil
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
