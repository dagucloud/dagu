// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package modelcatalog keeps the model catalogs of model connections: the
// models that each provider lists at its connection's models URL. Readers
// get the stored catalog; reads of the provider run only when one is due,
// after a new credential, or on a person's request:
//
//	Catalog -> stored catalog, and when it is due, a read in the background
//	Refresh -> a read in the background, after a new credential
//	Reload  -> a read now, which the caller waits for
//
// A read runs under the catalog's lock, so one runs at a time on a host,
// and callers in one process join it. It saves its result only while the
// credential it read with is still stored:
//
//	catalog lock -> snapshot of record and generation (connection lock)
//	  -> provider -> save under the connection lock, which a rotation
//	     holds, and the store's lock, which a delete holds
//
// The connections on a shared key read the key's one catalog, with the key's
// credential and generation. The store's lock, which a change of the key
// holds, guards its save.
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
	// failureHold is how long a failed read of this process stops its
	// readers from starting another.
	failureHold = 60 * time.Second
	// saveReserve is the time that a read has beyond its read timeout for
	// its waits for locks and for saving its result.
	saveReserve = 5 * time.Second
	// lockName names the catalog among the catalog locks of its connection.
	lockName = "models"
	// sharedKeyOwner stands for the owner of a shared key's catalog lock. It
	// is no valid workspace or namespace name, so no connection's key is the
	// lock's.
	sharedKeyOwner = ".shared-key"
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
	// Context ends the reads. It defaults to context.Background.
	Context context.Context
	Store   connection.Store
	// Locks are the connection locks, which a rotation holds while it
	// writes the credential and the record.
	Locks        connection.Locks
	CatalogLocks connection.CatalogLocks
	Fetcher      Fetcher
	// RefreshAge is how long a good read serves readers before a reader
	// starts another (Spec 093 "When Dagu Reads"). Zero reads a catalog
	// only through Refresh and Reload.
	RefreshAge time.Duration
	// ReadTimeout limits the provider's read of one catalog, all its pages
	// together. It must be positive.
	ReadTimeout time.Duration
	// Now returns the current time. It defaults to time.Now.
	Now func() time.Time
}

// Reader returns and refreshes the model catalogs of connections.
type Reader struct {
	ctx          context.Context
	store        connection.Store
	locks        connection.Locks
	catalogLocks connection.CatalogLocks
	fetcher      Fetcher
	refreshAge   time.Duration
	readTimeout  time.Duration
	now          func() time.Time

	mu sync.Mutex
	// reads holds the reads in flight, at most one per catalog.
	reads map[string]*read
	// failed holds when a read of this process last failed, per catalog,
	// until failureHold passes.
	failed map[string]time.Time
}

// read is a read of a catalog, whose result every caller of the process
// that joins it receives.
type read struct {
	done    chan struct{}
	catalog *connection.ModelCatalog
	err     error
	// force reads even when the catalog is not due.
	force bool
	// renew reads unless the stored catalog was read with the credential
	// stored now.
	renew bool
	// again asks for one more pass, with force and renew, for a caller that
	// needs a read that starts after its call.
	again bool
}

// New returns a reader over cfg's store, locks, and fetcher.
func New(cfg Config) (*Reader, error) {
	if cfg.Store == nil || cfg.Locks == nil || cfg.CatalogLocks == nil || cfg.Fetcher == nil {
		return nil, errors.New("model catalog: store, locks, and fetcher are required")
	}
	if cfg.RefreshAge < 0 || cfg.ReadTimeout <= 0 {
		return nil, errors.New("model catalog: the refresh age must not be negative, and the read timeout must be positive")
	}
	r := &Reader{
		ctx: cfg.Context, store: cfg.Store, locks: cfg.Locks, catalogLocks: cfg.CatalogLocks, fetcher: cfg.Fetcher,
		refreshAge: cfg.RefreshAge, readTimeout: cfg.ReadTimeout, now: cfg.Now,
		reads: make(map[string]*read), failed: make(map[string]time.Time),
	}
	if r.ctx == nil {
		r.ctx = context.Background()
	}
	if r.now == nil {
		r.now = time.Now
	}
	return r, nil
}

// Catalog returns the stored catalog of conn, and never waits for the
// provider. A catalog that no read saved yet has no models. When the last
// good read is older than the refresh age, or missing, and no read of this
// process failed in the last 60 seconds, Catalog starts a read in the
// background, which callers see once it is saved. It fails with
// ErrNoModelsURL for a connection with no models URL. Callers must not
// change the catalog.
func (r *Reader) Catalog(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	if err := hasModels(conn); err != nil {
		return nil, err
	}
	catalog, _, err := r.stored(ctx, conn)
	if err != nil {
		return nil, err
	}
	if r.due(catalogID(conn), catalog) {
		r.start(conn, false, false)
	}
	return catalog, nil
}

// Reload reads conn's models now, or joins a read of them in flight in
// this process, and returns the catalog that the read saved. The read ends
// within the read timeout and 5 seconds more, its waits for locks included.
// A failed read of the provider is no error: the catalog holds it. Callers
// must not change the catalog.
func (r *Reader) Reload(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	if err := hasModels(conn); err != nil {
		return nil, err
	}
	rd := r.start(conn, true, false)
	select {
	case <-rd.done:
		return rd.catalog, rd.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Refresh starts a read of conn's models in the background after a change
// wrote a new credential, and does not wait for it. After a change of a
// shared key, conn is connection.SharedKeyConnection of the key. The read starts after
// the call, so it uses the new credential. A connection with no models URL
// is ignored.
func (r *Reader) Refresh(conn *connection.Connection) {
	if hasModels(conn) == nil {
		r.start(conn, true, true)
	}
}

// start returns the read of conn in flight, starting one when there is
// none. force reads even when the catalog is not due. renew asks for a read
// that starts after the call, so a read in flight is followed by one more.
func (r *Reader) start(conn *connection.Connection, force, renew bool) *read {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := catalogID(conn)
	if rd, ok := r.reads[id]; ok {
		rd.force = rd.force || force
		rd.again = rd.again || renew
		return rd
	}
	now := r.now()
	for id, at := range r.failed {
		if !now.Before(at.Add(failureHold)) {
			delete(r.failed, id)
		}
	}
	rd := &read{done: make(chan struct{}), force: force, renew: renew}
	r.reads[id] = rd
	go r.run(conn, rd)
	return rd
}

// run reads conn's models, and once more while a caller asks for it, then
// gives the result to every caller that joined. Every pass shares one
// budget, so no caller waits longer than the read timeout and saveReserve.
func (r *Reader) run(conn *connection.Connection, rd *read) {
	ctx, cancel := context.WithTimeout(r.ctx, r.readTimeout+saveReserve)
	defer cancel()
	id := catalogID(conn)
	for {
		catalog, fetched, err := r.read(ctx, conn, rd)
		r.mu.Lock()
		if fetched {
			if catalog.Error != "" {
				r.failed[id] = r.now()
			} else {
				delete(r.failed, id)
			}
		}
		if rd.again {
			rd.again, rd.force, rd.renew = false, true, true
			r.mu.Unlock()
			continue
		}
		rd.catalog, rd.err = catalog, err
		delete(r.reads, id)
		r.mu.Unlock()
		close(rd.done)
		if err != nil && !errors.Is(err, connection.ErrNotFound) {
			logger.Warn(r.ctx, "Model catalog: the catalog was not saved", tag.Name(conn.Name), tag.Error(err))
		}
		return
	}
}

// read reads conn's models under the catalog's lock and saves the catalog,
// reporting whether it called the provider. Without force, a catalog that
// is not due once the lock is held is returned as it is.
func (r *Reader) read(ctx context.Context, conn *connection.Connection, rd *read) (*connection.ModelCatalog, bool, error) {
	lockKey := catalogLockKey(conn)
	catalogLock, err := takeLock(func() (connection.Lock, error) { return r.catalogLocks.TryLock(ctx, lockKey, lockName) },
		func() error { return r.catalogLocks.WaitUnlocked(ctx, lockKey, lockName) })
	if err != nil {
		return nil, false, err
	}
	defer catalogLock.Unlock()
	for {
		current, generation, err := r.snapshot(ctx, conn)
		if err != nil {
			return nil, false, err
		}
		catalog, found, err := r.stored(ctx, current)
		if err != nil {
			return nil, false, err
		}
		r.mu.Lock()
		force, renew := rd.force, rd.renew
		r.mu.Unlock()
		if !force && !r.due(catalogID(current), catalog) {
			return catalog, false, nil
		}
		if renew && found && catalog.Generation == generation {
			// A read since the change already saved this credential's models.
			return catalog, false, nil
		}
		next := r.fetch(ctx, current, catalog, generation)
		err = r.save(ctx, current, next, catalogLock)
		if errors.Is(err, connection.ErrStaleCatalog) {
			// A rotation overtook the read: read with the new credential.
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("connection %q: save the model catalog: %w", conn.Name, err)
		}
		return next, true, nil
	}
}

// snapshot returns conn's record and its credential generation as one
// rotation left them: both are read under the connection lock, which a
// rotation holds while it writes them. For a connection on a shared key, it
// returns a connection on the key as read, with the key's generation, both
// from one record.
func (r *Reader) snapshot(ctx context.Context, conn *connection.Connection) (*connection.Connection, int64, error) {
	if conn.App != "" {
		app, err := r.store.GetApp(ctx, conn.App)
		if errors.Is(err, connection.ErrAppNotFound) {
			return nil, 0, connection.ErrNotFound
		}
		if err != nil {
			return nil, 0, err
		}
		return connection.SharedKeyConnection(app), app.Generation, nil
	}
	lock, err := r.connectionLock(ctx, conn.Key())
	if err != nil {
		return nil, 0, err
	}
	defer lock.Unlock()
	current, err := r.store.Get(ctx, conn.Key())
	if err == nil && current.ID != conn.ID {
		err = connection.ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	state, err := r.store.TokenState(ctx, current)
	if err != nil {
		return nil, 0, err
	}
	return current, state.Generation, nil
}

// fetch reads conn's models and returns the catalog to save, marked with
// generation, the credential generation of the snapshot: the models of a
// good read, or catalog's models with the error of a failed one.
func (r *Reader) fetch(ctx context.Context, conn *connection.Connection, catalog *connection.ModelCatalog, generation int64) *connection.ModelCatalog {
	fetchCtx, cancel := context.WithTimeout(ctx, r.readTimeout)
	defer cancel()
	if deadline, ok := ctx.Deadline(); ok {
		fetchCtx, cancel = context.WithDeadline(fetchCtx, deadline.Add(-saveReserve))
		defer cancel()
	}
	models, truncated, readErr := r.fetcher.ReadModels(fetchCtx, conn)
	next := *catalog
	if readErr != nil {
		next.Error, next.ErrorAt = readErr.Error(), r.now()
	} else {
		if models == nil {
			models = []connection.Model{}
		}
		next = connection.ModelCatalog{Models: models, Truncated: truncated, RefreshedAt: r.now()}
	}
	next.Generation = generation
	return &next
}

// save stores catalog under conn's lock, which a rotation holds, so no
// rotation comes between the store's generation check and its write. The
// store checks right before the write that the budget, this lock, and the
// catalog lock still hold. A shared key's catalog needs no connection lock:
// the store's own lock keeps a change of the key out.
func (r *Reader) save(ctx context.Context, conn *connection.Connection, catalog *connection.ModelCatalog, catalogLock connection.Lock) error {
	if conn.App != "" {
		return r.store.SaveModelCatalog(ctx, conn, catalog, func() error {
			return errors.Join(ctx.Err(), catalogLock.Held())
		})
	}
	lock, err := r.connectionLock(ctx, conn.Key())
	if err != nil {
		return err
	}
	defer lock.Unlock()
	return r.store.SaveModelCatalog(ctx, conn, catalog, func() error {
		return errors.Join(ctx.Err(), lock.Held(), catalogLock.Held())
	})
}

func (r *Reader) connectionLock(ctx context.Context, key connection.Key) (connection.Lock, error) {
	return takeLock(func() (connection.Lock, error) { return r.locks.TryLock(ctx, key) },
		func() error { return r.locks.WaitUnlocked(ctx, key) })
}

// takeLock takes a lock with try, waiting with wait, which ends with its
// context, while another holder has it.
func takeLock(try func() (connection.Lock, error), wait func() error) (connection.Lock, error) {
	for {
		lock, err := try()
		if !errors.Is(err, connection.ErrLocked) {
			return lock, err
		}
		if err := wait(); err != nil {
			return nil, err
		}
	}
}

// stored returns the stored catalog of conn, or an empty one when none was
// saved, and reports whether one was.
func (r *Reader) stored(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, bool, error) {
	catalog, err := r.store.ModelCatalog(ctx, conn)
	if errors.Is(err, connection.ErrCatalogNotFound) {
		return &connection.ModelCatalog{Models: []connection.Model{}}, false, nil
	}
	return catalog, err == nil, err
}

// due reports whether a reader of catalog starts a read: its last good read
// is old or missing, and no read of this process failed recently. With no
// refresh age, no catalog is due.
func (r *Reader) due(connectionID string, catalog *connection.ModelCatalog) bool {
	if r.refreshAge == 0 {
		return false
	}
	now := r.now()
	r.mu.Lock()
	failedAt, failed := r.failed[connectionID]
	r.mu.Unlock()
	held := failed && now.Before(failedAt.Add(failureHold))
	return !now.Before(catalog.RefreshedAt.Add(r.refreshAge)) && !held
}

// catalogID names the catalog that conn reads among the reads and failures
// of the process: its own, or its shared key's.
func catalogID(conn *connection.Connection) string {
	if conn.App != "" {
		return sharedKeyOwner + "/" + conn.App
	}
	return conn.ID
}

// catalogLockKey returns the key of the catalog lock of the catalog that
// conn reads.
func catalogLockKey(conn *connection.Connection) connection.Key {
	if conn.App != "" {
		return connection.Key{Workspace: sharedKeyOwner, Name: conn.App}
	}
	return conn.Key()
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
