// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package modelcatalog keeps the model catalogs of model connections: the
// models that each provider lists at its connection's models URL. Readers
// get the stored catalog; reads of the provider run only when one is due,
// after a change, or on a person's request:
//
//	Catalog -> stored catalog, and when it is due, a read in the background
//	Refresh -> a read in the background, after a change of the credential
//	Reload  -> a read now, which the caller waits for
//
// A read runs under the catalog's lock, so one runs at a time on a host; a
// caller that finds a read in flight, in its process or another, takes its
// result. A read saves its result only while the credential it read with
// is still stored:
//
//	catalog lock -> current record and credential generation -> provider
//	  -> connection lock, which a rotation holds
//	  -> store, under the lock that a delete holds:
//	     same connection and generation? -> save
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
	// failureHold is how long a failed read of this process stops its
	// readers from starting another.
	failureHold = 60 * time.Second
	// readBudget bounds a read, its waits for locks and for a read in
	// flight included, so a Reload answers within the CLI's 30-second
	// timeout and the server's 60-second write deadline.
	readBudget = 25 * time.Second
	// saveReserve is the part of readBudget that the provider's read leaves
	// for saving its result.
	saveReserve = 5 * time.Second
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
	// Context ends the reads in the background. It defaults to
	// context.Background.
	Context context.Context
	Store   connection.Store
	// Locks are the connection locks, which a rotation holds while it
	// writes the credential.
	Locks        connection.Locks
	CatalogLocks connection.CatalogLocks
	Fetcher      Fetcher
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
	now          func() time.Time

	mu sync.Mutex
	// reads holds the reads in flight, at most one per connection.
	reads map[string]*Read
	// failed holds when a read of this process last failed, per
	// connection, until failureHold passes.
	failed map[string]time.Time
}

// Read is a read of a catalog, whose result every caller that joins it
// receives.
type Read struct {
	done    chan struct{}
	catalog *connection.ModelCatalog
	err     error
	// since is when the read was asked for. A catalog that another process
	// saved at or after it answers the read.
	since time.Time
	// force reads even when the catalog is not due.
	force bool
	// renew reads unless the stored catalog was read with the credential
	// stored now.
	renew bool
	// again, when set, is the record to read once more, with force and
	// renew, after this read, for a caller that needs a read that starts
	// after its call at againSince.
	again      *connection.Connection
	againSince time.Time
}

// Done is closed once the read ended.
func (rd *Read) Done() <-chan struct{} { return rd.done }

// Result waits for the read and returns the catalog that it saved or found.
// A failed read of the provider is no error: the catalog holds it. Callers
// must not change the catalog.
func (rd *Read) Result() (*connection.ModelCatalog, error) {
	<-rd.done
	return rd.catalog, rd.err
}

// New returns a reader over cfg's store, locks, and fetcher.
func New(cfg Config) (*Reader, error) {
	if cfg.Store == nil || cfg.Locks == nil || cfg.CatalogLocks == nil || cfg.Fetcher == nil {
		return nil, errors.New("model catalog: store, locks, and fetcher are required")
	}
	r := &Reader{
		ctx: cfg.Context, store: cfg.Store, locks: cfg.Locks, catalogLocks: cfg.CatalogLocks, fetcher: cfg.Fetcher, now: cfg.Now,
		reads: make(map[string]*Read), failed: make(map[string]time.Time),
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
// good read is older than 24 hours, or missing, and no read of this process
// failed in the last 60 seconds, Catalog starts a read in the background,
// which callers see once it is saved. It fails with ErrNoModelsURL for a
// connection with no models URL. Callers must not change the catalog.
func (r *Reader) Catalog(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	if err := hasModels(conn); err != nil {
		return nil, err
	}
	catalog, err := r.stored(ctx, conn)
	if err != nil {
		return nil, err
	}
	if r.due(conn.ID, catalog) {
		r.start(conn, false, false)
	}
	return catalog, nil
}

// Reload starts a read of conn's models now, or joins a read of them in
// flight, and returns it. The read ends within 25 seconds, its waits for
// locks included, whether or not the caller waits for it.
func (r *Reader) Reload(conn *connection.Connection) (*Read, error) {
	if err := hasModels(conn); err != nil {
		return nil, err
	}
	return r.start(conn, true, false), nil
}

// Refresh starts a read of conn's models in the background after a change
// of its credential, and does not wait for it. The read starts after the
// call, so it uses the change. A connection whose stored catalog was read
// with the credential stored now, as after a change that changed nothing,
// and a connection with no models URL, are not read.
func (r *Reader) Refresh(ctx context.Context, conn *connection.Connection) {
	if hasModels(conn) != nil {
		return
	}
	if catalog, err := r.store.ModelCatalog(ctx, conn); err == nil {
		if state, err := r.store.TokenState(ctx, conn); err == nil && state.Generation == catalog.Generation {
			return
		}
	}
	r.start(conn, true, true)
}

// start returns the read of conn in flight, starting one when there is
// none. force reads even when the catalog is not due. renew asks for a read
// that starts after the call, so a read in flight is followed by one more.
func (r *Reader) start(conn *connection.Connection, force, renew bool) *Read {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if rd, ok := r.reads[conn.ID]; ok {
		rd.force = rd.force || force
		if renew {
			rd.again, rd.againSince = conn, now
		}
		return rd
	}
	for id, at := range r.failed {
		if !now.Before(at.Add(failureHold)) {
			delete(r.failed, id)
		}
	}
	rd := &Read{done: make(chan struct{}), since: now, force: force, renew: renew}
	r.reads[conn.ID] = rd
	go r.run(conn, rd)
	return rd
}

// run reads conn's models, and once more while a caller asks for it, then
// gives the result to every caller that joined. Every pass shares one
// budget, so no caller waits longer than readBudget.
func (r *Reader) run(conn *connection.Connection, rd *Read) {
	ctx, cancel := context.WithTimeout(r.ctx, readBudget)
	defer cancel()
	for {
		catalog, fetched, err := r.read(ctx, conn, rd)
		r.mu.Lock()
		if fetched {
			if catalog.Error != "" {
				r.failed[conn.ID] = r.now()
			} else {
				delete(r.failed, conn.ID)
			}
		}
		if rd.again != nil {
			conn, rd.since, rd.force, rd.renew, rd.again = rd.again, rd.againSince, true, true, nil
			r.mu.Unlock()
			continue
		}
		rd.catalog, rd.err = catalog, err
		delete(r.reads, conn.ID)
		r.mu.Unlock()
		close(rd.done)
		if err != nil && !errors.Is(err, connection.ErrNotFound) {
			logger.Warn(r.ctx, "Model catalog: the catalog was not saved", tag.Name(conn.Name), tag.Error(err))
		}
		return
	}
}

// read reads conn's models under the catalog's lock and saves the catalog,
// reporting whether it called the provider. A catalog that another holder
// of the lock saved since rd was asked for is returned as it is; without
// force, so is a catalog that is not due once the lock is held.
func (r *Reader) read(ctx context.Context, conn *connection.Connection, rd *Read) (*connection.ModelCatalog, bool, error) {
	r.mu.Lock()
	since := rd.since
	r.mu.Unlock()
	lock, joined, err := r.lockCatalog(ctx, conn, since)
	if err != nil || joined != nil {
		return joined, false, err
	}
	defer lock.Unlock()
	for {
		// The record is read under the lock, so a read asked for before a
		// change of the base URLs uses the change.
		current, err := r.store.Get(ctx, conn.Key())
		if err == nil && current.ID != conn.ID {
			err = connection.ErrNotFound
		}
		if err != nil {
			return nil, false, err
		}
		catalog, found, err := r.storedCatalog(ctx, current)
		if err != nil {
			return nil, false, err
		}
		r.mu.Lock()
		force, renew := rd.force, rd.renew
		r.mu.Unlock()
		if !force && !r.due(current.ID, catalog) {
			return catalog, false, nil
		}
		state, err := r.store.TokenState(ctx, current)
		if err != nil {
			return nil, false, err
		}
		if renew && found && catalog.Generation == state.Generation {
			// A read since the change already saved this credential's models.
			return catalog, false, nil
		}
		next := r.fetch(ctx, current, catalog, state.Generation)
		if err := lock.Held(); err != nil {
			return nil, false, err
		}
		err = r.save(ctx, current, next)
		if errors.Is(err, connection.ErrStaleCatalog) {
			// The credential changed during the read: read with the new one.
			continue
		}
		if err != nil {
			return nil, false, fmt.Errorf("connection %q: save the model catalog: %w", conn.Name, err)
		}
		return next, true, nil
	}
}

// fetch reads conn's models and returns the catalog to save, marked with
// generation, the credential generation stored before the read: the models
// of a good read, or catalog's models with the error of a failed one.
func (r *Reader) fetch(ctx context.Context, conn *connection.Connection, catalog *connection.ModelCatalog, generation int64) *connection.ModelCatalog {
	fetchCtx := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		fetchCtx, cancel = context.WithDeadline(ctx, deadline.Add(-saveReserve))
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

// save stores catalog under conn's lock, which a rotation holds while it
// writes the credential, so no rotation comes between the store's
// generation check and its write.
func (r *Reader) save(ctx context.Context, conn *connection.Connection, catalog *connection.ModelCatalog) error {
	lock, err := r.connectionLock(ctx, conn.Key())
	if err != nil {
		return err
	}
	defer lock.Unlock()
	if err := lock.Held(); err != nil {
		return err
	}
	return r.store.SaveModelCatalog(ctx, conn, catalog)
}

// connectionLock takes the connection lock of key, waiting while another
// holder has it.
func (r *Reader) connectionLock(ctx context.Context, key connection.Key) (connection.Lock, error) {
	for {
		lock, err := r.locks.TryLock(ctx, key)
		if !errors.Is(err, connection.ErrLocked) {
			return lock, err
		}
		if err := r.locks.WaitUnlocked(ctx, key); err != nil {
			return nil, err
		}
	}
}

// lockCatalog takes the lock of conn's catalog. While another holder has
// it, it waits; a catalog that the holder saved at or after since answers
// the caller, which then takes no lock.
func (r *Reader) lockCatalog(ctx context.Context, conn *connection.Connection, since time.Time) (connection.Lock, *connection.ModelCatalog, error) {
	for {
		lock, err := r.catalogLocks.TryLock(ctx, conn.Key(), lockName)
		if !errors.Is(err, connection.ErrLocked) {
			return lock, nil, err
		}
		if err := r.catalogLocks.WaitUnlocked(ctx, conn.Key(), lockName); err != nil {
			return nil, nil, err
		}
		catalog, err := r.store.ModelCatalog(ctx, conn)
		if err == nil && !savedAt(catalog).Before(since) {
			return nil, catalog, nil
		}
	}
}

// stored returns the stored catalog of conn, or an empty one when none was
// saved.
func (r *Reader) stored(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	catalog, _, err := r.storedCatalog(ctx, conn)
	return catalog, err
}

// storedCatalog is stored, and reports whether a catalog was saved.
func (r *Reader) storedCatalog(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, bool, error) {
	catalog, err := r.store.ModelCatalog(ctx, conn)
	if errors.Is(err, connection.ErrCatalogNotFound) {
		return &connection.ModelCatalog{Models: []connection.Model{}}, false, nil
	}
	return catalog, err == nil, err
}

// due reports whether a reader of catalog starts a read: its last good read
// is old or missing, and no read of this process failed recently.
func (r *Reader) due(connectionID string, catalog *connection.ModelCatalog) bool {
	now := r.now()
	r.mu.Lock()
	failedAt, failed := r.failed[connectionID]
	r.mu.Unlock()
	held := failed && now.Before(failedAt.Add(failureHold))
	return !now.Before(catalog.RefreshedAt.Add(refreshAge)) && !held
}

// savedAt returns when catalog was last saved.
func savedAt(catalog *connection.ModelCatalog) time.Time {
	if catalog.ErrorAt.After(catalog.RefreshedAt) {
		return catalog.ErrorAt
	}
	return catalog.RefreshedAt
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
