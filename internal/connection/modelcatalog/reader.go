// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package modelcatalog keeps the model catalogs of model connections: the
// models that each provider lists at its connection's models URL. Readers
// get the stored catalog; reads of the provider run only when one is due,
// after a change, or on a person's request:
//
//	Catalog -> stored catalog, and when it is due, a read in the background
//	Refresh -> a read in the background, after a change of the key or URLs
//	Reload  -> a read now, waited for
//
// A read runs under the catalog's lock, so one runs at a time on a host. It
// saves the models of a good read, or keeps the last good models with the
// error of a failed one.
package modelcatalog

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

const (
	// refreshAge is how long a good read serves readers before a reader
	// starts another (Spec 093 "When Dagu Reads").
	refreshAge = 24 * time.Hour
	// failureHold is how long a failed read stops readers from starting
	// another.
	failureHold = 60 * time.Second
	// readDeadline bounds a read with its wait for the lock, so a read in
	// the background ends.
	readDeadline = 2 * time.Minute
	// lockName names the catalog among the catalog locks of its connection.
	lockName = "models"
)

// ErrNoModelsURL reports a model connection with no models URL, which has no
// catalog.
var ErrNoModelsURL = errors.New("the connection has no models URL")

// Fetcher reads the models of a model connection from its provider.
type Fetcher interface {
	// ReadModels returns the models in the provider's order, and whether
	// the read stopped at its limit of models or pages. Its error holds no
	// secret.
	ReadModels(ctx context.Context, conn *connection.Connection) ([]connection.Model, bool, error)
}

// Config is what a Reader needs.
type Config struct {
	Store   connection.Store
	Locks   connection.CatalogLocks
	Fetcher Fetcher
	// Now returns the current time. It defaults to time.Now.
	Now func() time.Time
}

// Reader returns and refreshes the model catalogs of connections.
type Reader struct {
	store   connection.Store
	locks   connection.CatalogLocks
	fetcher Fetcher
	now     func() time.Time

	mu sync.Mutex
	// reads holds the reads in flight, at most one per connection.
	reads map[string]*read
}

// read is one read of a catalog, whose result every caller that joins it
// receives.
type read struct {
	done    chan struct{}
	catalog *connection.ModelCatalog
	err     error
	// force reads even when the catalog is not due.
	force bool
	// again, when set, is the record to read once more, with force, after
	// this read, for a caller that needs a read that starts after its call.
	again *connection.Connection
}

// New returns a reader over cfg's store, locks, and fetcher.
func New(cfg Config) (*Reader, error) {
	if cfg.Store == nil || cfg.Locks == nil || cfg.Fetcher == nil {
		return nil, errors.New("model catalog: store, locks, and fetcher are required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Reader{store: cfg.Store, locks: cfg.Locks, fetcher: cfg.Fetcher, now: now, reads: make(map[string]*read)}, nil
}

// Catalog returns the stored catalog of conn, and never waits for the
// provider. A catalog that no read saved yet has no models. When the last
// good read is older than 24 hours, or missing, and no read failed in the
// last 60 seconds, Catalog starts a read in the background, which callers
// see once it is saved. It fails with ErrNoModelsURL for a connection with
// no models URL. Callers must not change the catalog.
func (r *Reader) Catalog(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	if err := hasModels(conn); err != nil {
		return nil, err
	}
	catalog, err := r.stored(ctx, conn)
	if err != nil {
		return nil, err
	}
	if r.due(catalog) {
		r.start(ctx, conn, false, false)
	}
	return catalog, nil
}

// Reload reads the models of conn now, or joins a read of them in flight,
// and returns the catalog that the read saved. A failed read of the
// provider is no error: the catalog holds it. Callers must not change the
// catalog.
func (r *Reader) Reload(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	if err := hasModels(conn); err != nil {
		return nil, err
	}
	rd := r.start(ctx, conn, true, false)
	select {
	case <-rd.done:
		return rd.catalog, rd.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Refresh starts a read of conn's models in the background, after a change
// of its key or base URLs, and does not wait for it. The read starts after
// the call, so it uses the change. A connection with no models URL is
// ignored.
func (r *Reader) Refresh(ctx context.Context, conn *connection.Connection) {
	if hasModels(conn) == nil {
		r.start(ctx, conn, true, true)
	}
}

// start returns the read of conn in flight, starting one when there is
// none. force reads even when the catalog is not due. renew asks for a read
// that starts after the call, so a read in flight is followed by one more;
// so does force on a read in flight without it.
func (r *Reader) start(ctx context.Context, conn *connection.Connection, force, renew bool) *read {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rd, ok := r.reads[conn.ID]; ok {
		if renew || (force && !rd.force) {
			rd.again, rd.force = conn, true
		}
		return rd
	}
	rd := &read{done: make(chan struct{}), force: force}
	r.reads[conn.ID] = rd
	go r.run(context.WithoutCancel(ctx), conn, force, rd)
	return rd
}

// run reads conn's models, and once more while a caller asks for it, then
// gives the result to every caller that joined.
func (r *Reader) run(ctx context.Context, conn *connection.Connection, force bool, rd *read) {
	for {
		catalog, err := r.read(ctx, conn, force)
		r.mu.Lock()
		if rd.again != nil {
			conn, force, rd.again = rd.again, true, nil
			r.mu.Unlock()
			continue
		}
		rd.catalog, rd.err = catalog, err
		delete(r.reads, conn.ID)
		r.mu.Unlock()
		close(rd.done)
		if err != nil && !errors.Is(err, connection.ErrNotFound) {
			logger.Warn(ctx, "Model catalog: the catalog was not saved", tag.Name(conn.Name), tag.Error(err))
		}
		return
	}
}

// read reads conn's models under the catalog's lock and saves the catalog.
// Without force, a catalog that is not due once the lock is held is
// returned as stored, since another process read it meanwhile.
func (r *Reader) read(ctx context.Context, conn *connection.Connection, force bool) (*connection.ModelCatalog, error) {
	ctx, cancel := context.WithTimeout(ctx, readDeadline)
	defer cancel()
	lock, err := r.lock(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	catalog, err := r.stored(ctx, conn)
	if err != nil {
		return nil, err
	}
	if !force && !r.due(catalog) {
		return catalog, nil
	}
	models, truncated, readErr := r.fetcher.ReadModels(ctx, conn)
	next := *catalog
	if readErr != nil {
		next.Error, next.ErrorAt = readErr.Error(), r.now()
	} else {
		if models == nil {
			models = []connection.Model{}
		}
		next = connection.ModelCatalog{Models: models, Truncated: truncated, RefreshedAt: r.now()}
	}
	if err := lock.Held(); err != nil {
		return nil, err
	}
	if err := r.store.SaveModelCatalog(ctx, conn, &next); err != nil {
		return nil, fmt.Errorf("connection %q: save the model catalog: %w", conn.Name, err)
	}
	return &next, nil
}

// lock takes the lock of conn's catalog, waiting while another holder has
// it.
func (r *Reader) lock(ctx context.Context, conn *connection.Connection) (connection.Lock, error) {
	for {
		lock, err := r.locks.TryLock(ctx, conn.Key(), lockName)
		if !errors.Is(err, connection.ErrLocked) {
			return lock, err
		}
		if err := r.locks.WaitUnlocked(ctx, conn.Key(), lockName); err != nil {
			return nil, err
		}
	}
}

// stored returns the stored catalog of conn, or an empty one when none was
// saved.
func (r *Reader) stored(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	catalog, err := r.store.ModelCatalog(ctx, conn)
	if errors.Is(err, connection.ErrCatalogNotFound) {
		return &connection.ModelCatalog{Models: []connection.Model{}}, nil
	}
	return catalog, err
}

// due reports whether a reader of catalog starts a read: its last good read
// is old or missing, and no read failed recently.
func (r *Reader) due(catalog *connection.ModelCatalog) bool {
	now := r.now()
	return !now.Before(catalog.RefreshedAt.Add(refreshAge)) && !now.Before(catalog.ErrorAt.Add(failureHold))
}

// hasModels reports why conn has no catalog.
func hasModels(conn *connection.Connection) error {
	switch {
	case conn == nil:
		return connection.ErrNotFound
	case !conn.Provider.HoldsModelKey() || conn.Model == nil:
		return fmt.Errorf("connection %q: %w", conn.Name, connection.ErrNotModelConnection)
	}
	if _, ok := conn.Model.ModelsProtocol(); !ok {
		return fmt.Errorf("connection %q: %w", conn.Name, ErrNoModelsURL)
	}
	return nil
}
