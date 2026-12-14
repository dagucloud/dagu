// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package toolcatalog reads the tool catalogs of connections, listing an
// MCP service again when its catalog is stale. One listing of a catalog
// runs at a time on a host, however many readers find it stale:
//
//	Catalog -> stored catalog fresh? -- yes --> return it
//	             |  no: one listing per catalog in this process
//	             v
//	           TryLock -- held by another --> wait for release,
//	             |                            read the catalog again
//	             v
//	           read again, tools/list, save, unlock
//
// A checked listing, of a static mcp connection's catalog or of the MCP
// gateway's own catalog of an OAuth mcp connection, is bound to the
// credential generation that listed it. It commits only while that
// generation is still stored, compared under the connection's lock that
// a rotation takes, and a catalog of another generation reads as missing.
package toolcatalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

const (
	// maxAge is how long a catalog serves readers before a reader lists the
	// service again.
	maxAge = 10 * time.Minute
	// listTimeout bounds one listing, which readers that join it share, so
	// it does not end with the reader that started it.
	listTimeout = 2 * time.Minute
	// failureHold is how long a failed listing's error answers the readers
	// of its process, so a server that keeps failing is not listed by every
	// reader.
	failureHold = 30 * time.Second
	// mcpService names the catalog of an mcp connection, whose one server
	// is no preset service.
	mcpService = "mcp"
	// gatewayService names the MCP gateway's own catalog of an OAuth mcp
	// connection, which no other reader reads or replaces.
	gatewayService = "mcp-gateway"
)

// ErrNotMCPService reports a service that the connection does not use, or
// that has no MCP server.
var ErrNotMCPService = errors.New("not an MCP service of the connection")

// Lister lists the tools of an MCP server for a connection.
type Lister interface {
	// ListTools returns every tool that the MCP server at endpoint lists,
	// sending the connection's token. It returns the server's error when
	// the listing fails.
	ListTools(ctx context.Context, conn *connection.Connection, endpoint string) ([]connection.Tool, error)
}

// Config is what a Reader needs.
type Config struct {
	Store  connection.Store
	Locks  connection.CatalogLocks
	Lister Lister
	// Static lists static mcp connections, and ConnectionLocks are the
	// locks that their rotations take. Without both, no static mcp
	// connection's tools are listed.
	Static          StaticLister
	ConnectionLocks connection.Locks
	// Gateway lists the MCP gateway's own catalogs of OAuth mcp
	// connections, and needs ConnectionLocks. Without it, GatewayCatalog
	// fails for an OAuth connection.
	Gateway GatewayLister
	// Now returns the current time. It defaults to time.Now.
	Now func() time.Time
}

// Reader returns the tool catalogs of connections.
type Reader struct {
	store     connection.Store
	locks     connection.CatalogLocks
	lister    Lister
	static    StaticLister
	gateway   GatewayLister
	connLocks connection.Locks
	now       func() time.Time
	// listTimeout bounds one listing; tests shorten it.
	listTimeout time.Duration

	mu sync.Mutex
	// listings holds the listings in flight and the failed ones held until
	// their retryAt, so it holds at most one entry per catalog. An expired
	// failure is dropped by the next stale read.
	listings map[listingKey]*listing
}

type listingKey struct {
	connectionID string
	service      string
	endpoint     string
	generation   int64
}

// listing is one listing of a catalog, whose result every reader that
// joins it receives.
type listing struct {
	done    chan struct{}
	catalog *connection.Catalog
	err     error
	// retryAt is set, under Reader.mu, once the listing failed. Until then
	// its error answers readers without a new listing.
	retryAt time.Time
}

// target is the catalog a reader asks for and the MCP server it lists.
// The catalog of a checked listing serves only the credential generation
// that the reader found stored.
type target struct {
	service  string
	endpoint string
	static   bool
	// gateway is set for the MCP gateway's own catalog of an OAuth mcp
	// connection.
	gateway    bool
	generation int64
}

// checked reports whether t is the catalog of a checked listing.
func (t target) checked() bool { return t.static || t.gateway }

// errStaticUnavailable reports a static mcp connection to a reader that
// was given no static lister.
var errStaticUnavailable = errors.New("this process does not list the tools of a static mcp connection")

// New returns a reader over cfg's store, locks, and lister.
func New(cfg Config) (*Reader, error) {
	if cfg.Store == nil || cfg.Locks == nil || cfg.Lister == nil {
		return nil, errors.New("tool catalog: store, locks, and lister are required")
	}
	if (cfg.Static != nil || cfg.Gateway != nil) != (cfg.ConnectionLocks != nil) {
		return nil, errors.New("tool catalog: a static or gateway lister needs the connection locks, which serve no other")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Reader{
		store:       cfg.Store,
		locks:       cfg.Locks,
		lister:      cfg.Lister,
		static:      cfg.Static,
		gateway:     cfg.Gateway,
		connLocks:   cfg.ConnectionLocks,
		now:         now,
		listTimeout: listTimeout,
		listings:    make(map[listingKey]*listing),
	}, nil
}

// Catalog returns the catalog of service for conn. A catalog listed less
// than 10 minutes ago is returned as stored. An older or missing one is
// listed again, once in a process however many readers ask for it
// together, and by one process of a host at a time. A failed listing
// returns the server's error, keeps the stored catalog, and answers the
// process's readers for 30 seconds. service names one of conn's preset
// services that has an MCP server, or is empty for an mcp connection;
// any other service fails with ErrNotMCPService. Each reader receives a
// catalog of its own.
//
// A static mcp connection's catalog is listed only while the connection
// is connected, and serves only the credential generation that listed
// it. Its listing is saved only while that generation is still stored at
// the write; otherwise nothing is saved, and the reader and each reader
// that joined the listing fail with connection_changed. Its errors are
// the fixed texts of Spec 095 Errors.
func (r *Reader) Catalog(ctx context.Context, conn *connection.Connection, service string) (*connection.Catalog, error) {
	if conn == nil {
		return nil, connection.ErrNotFound
	}
	t, err := r.target(ctx, conn, service)
	if err != nil {
		return nil, err
	}
	return r.read(ctx, conn, t)
}

// GatewayCatalog returns the catalog of conn, an mcp connection, that the
// MCP gateway reads (Spec 107 "Tool Catalog"): the catalog that the readers
// of a static connection share, and the gateway's own catalog of an OAuth
// connection. Only the gateway's listings write that catalog, and they
// never read another catalog of the connection, such as one that a check
// after consent saved. Both are bound to conn and its credential
// generation, and are listed and kept as Catalog states for a static
// connection.
func (r *Reader) GatewayCatalog(ctx context.Context, conn *connection.Connection) (*connection.Catalog, error) {
	if conn == nil {
		return nil, connection.ErrNotFound
	}
	if conn.Provider != connection.ProviderMCP {
		return nil, fmt.Errorf("%w: connection %q is an %s connection, not an %s connection", ErrNotMCPService, conn.Name, conn.Provider, connection.ProviderMCP)
	}
	if conn.Grant == connection.GrantStatic {
		return r.Catalog(ctx, conn, "")
	}
	if r.gateway == nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, errGatewayUnavailable)
	}
	t, err := resolve(conn, "")
	if err != nil {
		return nil, err
	}
	t.service, t.gateway = gatewayService, true
	st, err := r.credentialState(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	t.generation = st.Generation
	return r.read(ctx, conn, t)
}

// Current reports whether conn, an mcp connection, and its credential of
// generation are still stored, as the MCP gateway checks before a call. It
// fails with connection_changed after a rotation, a reconnect, a removal,
// or a replacement, which ConnectionChanged reports, and with
// reconnect_required when the credential cannot be read.
func (r *Reader) Current(ctx context.Context, conn *connection.Connection, generation int64) error {
	t := target{static: conn.Grant == connection.GrantStatic, gateway: conn.Grant != connection.GrantStatic, generation: generation}
	if err := r.credentialCurrent(ctx, conn, t); err != nil {
		return fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	return nil
}

// ConnectionChanged reports whether err is a connection_changed of a
// checked listing or of Current.
func ConnectionChanged(err error) bool { return errors.Is(err, errConnectionChanged) }

// read returns the catalog of t for conn, listing it when it is stale or
// missing.
func (r *Reader) read(ctx context.Context, conn *connection.Connection, t target) (*connection.Catalog, error) {
	// A hit of a checked listing is checked against the stored generation
	// again, so a reconnect after t was read never serves the old catalog.
	if catalog, ok, err := r.listed(ctx, conn, t); ok || err != nil {
		return catalog, err
	}
	l := r.join(ctx, conn, t)
	select {
	case <-l.done:
		if l.err != nil {
			return nil, l.err
		}
		return cloneCatalog(l.catalog), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Stored returns the catalog of service for conn as last saved, whatever
// its age, and never lists the server. It fails with
// connection.ErrCatalogNotFound when none was saved. service is as for
// Catalog.
func (r *Reader) Stored(ctx context.Context, conn *connection.Connection, service string) (*connection.Catalog, error) {
	if conn == nil {
		return nil, connection.ErrNotFound
	}
	t, err := r.target(ctx, conn, service)
	if err != nil {
		return nil, err
	}
	catalog, err := r.store.Catalog(ctx, conn, t.service)
	if err == nil && !t.serves(catalog) {
		return nil, connection.ErrCatalogNotFound
	}
	return catalog, err
}

// Summary is what a list of connections shows of a stored catalog.
type Summary struct {
	// Listed reports whether a catalog is stored, listed at ListedAt with
	// Tools tools.
	Listed   bool
	ListedAt time.Time
	Tools    int
	// Error is why the catalog's last listing failed, while this process
	// holds the failure: the fixed text of a static connection's outcome,
	// and one fixed text for any other connection, whose server's own text
	// could hold its token.
	Error string
}

// listingFailed stands for the held failure of an OAuth connection's
// listing in a Summary.
const listingFailed = "the last listing of the tools failed; list them again to see why"

// Summarize returns the summary of the catalog that the readers of conn,
// an mcp connection, share. generation is the credential generation in
// conn's token state: a static connection's catalog of another generation
// reads as missing. It never lists the server, and reads only the stored
// catalog.
func (r *Reader) Summarize(ctx context.Context, conn *connection.Connection, generation int64) (Summary, error) {
	if conn == nil || conn.Provider != connection.ProviderMCP {
		return Summary{}, ErrNotMCPService
	}
	t, err := resolve(conn, "")
	if err != nil {
		return Summary{}, err
	}
	if t.static {
		t.generation = generation
	}
	var s Summary
	catalog, err := r.store.Catalog(ctx, conn, t.service)
	switch {
	case errors.Is(err, connection.ErrCatalogNotFound):
	case err != nil:
		return Summary{}, err
	case t.serves(catalog):
		s.Listed, s.ListedAt, s.Tools = true, catalog.ListedAt, len(catalog.Tools)
	}
	if err := r.heldFailure(conn, t); err != nil {
		s.Error = listingFailed
		if t.static {
			s.Error = err.Error()
		}
	}
	return s, nil
}

// Probe lists service for conn with lister, whatever the stored catalog's
// age, and saves the result, as a check after consent does with tokens
// that are not live yet. It waits while another listing holds the
// catalog's lock. Readers receive the probed catalog while it is fresh,
// even when an earlier failed listing's error is held. service is as for
// Catalog.
func (r *Reader) Probe(ctx context.Context, conn *connection.Connection, service string, lister Lister) (*connection.Catalog, error) {
	if conn == nil {
		return nil, connection.ErrNotFound
	}
	t, err := resolve(conn, service)
	if err != nil {
		return nil, err
	}
	if t.static {
		return nil, fmt.Errorf("connection %q: a static mcp connection is listed only by its readers", conn.Name)
	}
	lock, err := r.lock(ctx, conn, t.service)
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	return r.save(ctx, conn, t, lock, lister)
}

// lock takes the lock of service's catalog of conn, waiting while another
// holder has it.
func (r *Reader) lock(ctx context.Context, conn *connection.Connection, service string) (connection.Lock, error) {
	for {
		lock, err := r.locks.TryLock(ctx, conn.Key(), service)
		if !errors.Is(err, connection.ErrLocked) {
			return lock, err
		}
		if err := r.locks.WaitUnlocked(ctx, conn.Key(), service); err != nil {
			return nil, err
		}
	}
}

// join returns the listing of t in flight, or its failure while held,
// starting a listing when there is neither.
func (r *Reader) join(ctx context.Context, conn *connection.Connection, t target) *listing {
	key := keyOf(conn, t)
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for k, l := range r.listings {
		if !l.retryAt.IsZero() && !now.Before(l.retryAt) {
			delete(r.listings, k)
		}
	}
	if l, ok := r.listings[key]; ok {
		return l
	}
	l := &listing{done: make(chan struct{})}
	r.listings[key] = l
	go func() {
		listCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.listTimeout)
		defer cancel()
		catalog, err := r.list(listCtx, conn, t)
		if t.checked() && err != nil {
			err = r.checkedFailure(listCtx, conn, t, err)
		}
		r.mu.Lock()
		l.catalog, l.err = catalog, err
		if err != nil {
			l.retryAt = r.now().Add(failureHold)
		} else {
			delete(r.listings, key)
		}
		r.mu.Unlock()
		close(l.done)
	}()
	return l
}

// keyOf returns the key of t's listings for conn. A checked listing is
// keyed by its connection and pinned generation alone, so a change of the
// record's origin does not split it.
func keyOf(conn *connection.Connection, t target) listingKey {
	key := listingKey{connectionID: conn.ID, service: t.service, generation: t.generation}
	if !t.checked() {
		key.endpoint = t.endpoint
	}
	return key
}

// heldFailure returns the error of t's failed listing for conn while this
// process holds it, or nil.
func (r *Reader) heldFailure(conn *connection.Connection, t target) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.listings[keyOf(conn, t)]
	if !ok || l.retryAt.IsZero() || !r.now().Before(l.retryAt) {
		return nil
	}
	return l.err
}

// list lists t under its catalog lock. A reader that finds the lock held
// waits for the holder and reads its result; when the holder left no
// fresh catalog, as after a failed listing, the reader lists itself.
func (r *Reader) list(ctx context.Context, conn *connection.Connection, t target) (*connection.Catalog, error) {
	for {
		lock, err := r.locks.TryLock(ctx, conn.Key(), t.service)
		if errors.Is(err, connection.ErrLocked) {
			if err := r.locks.WaitUnlocked(ctx, conn.Key(), t.service); err != nil {
				return nil, err
			}
			if catalog, ok, err := r.listed(ctx, conn, t); ok || err != nil {
				return catalog, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		return r.listLocked(ctx, conn, t, lock)
	}
}

// listLocked lists t while lock is held and releases it.
func (r *Reader) listLocked(ctx context.Context, conn *connection.Connection, t target, lock connection.Lock) (*connection.Catalog, error) {
	defer lock.Unlock()
	// Another process may have listed between the first read and the lock.
	if catalog, ok, err := r.listed(ctx, conn, t); ok || err != nil {
		return catalog, err
	}
	if t.checked() {
		return r.saveChecked(ctx, conn, t, lock)
	}
	return r.save(ctx, conn, t, lock, r.lister)
}

// save lists t with lister while lock is held, and saves the catalog.
func (r *Reader) save(ctx context.Context, conn *connection.Connection, t target, lock connection.Lock, lister Lister) (*connection.Catalog, error) {
	tools, err := lister.ListTools(ctx, conn, t.endpoint)
	if err != nil {
		return nil, fmt.Errorf("connection %q: list the tools of %s: %w", conn.Name, t.endpoint, err)
	}
	if err := lock.Held(); err != nil {
		return nil, err
	}
	return r.store.SaveCatalog(ctx, conn, &connection.Catalog{
		Service:  t.service,
		ListedAt: r.now(),
		Tools:    tools,
	})
}

// saveChecked lists t of conn, a checked listing, while lock, the
// catalog's lock, is held, and commits the catalog.
func (r *Reader) saveChecked(ctx context.Context, conn *connection.Connection, t target, lock connection.Lock) (*connection.Catalog, error) {
	var tools []connection.Tool
	var err error
	if t.static {
		tools, err = r.static.ListStatic(ctx, conn, t.generation)
	} else {
		tools, err = r.gateway.ListGateway(ctx, conn, func(ctx context.Context) error {
			return r.credentialCurrent(ctx, conn, t)
		})
	}
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	catalog, err := r.commitChecked(ctx, conn, t, lock, &connection.Catalog{
		Service:    t.service,
		ListedAt:   r.now(),
		Generation: t.generation,
		Tools:      tools,
	})
	if err != nil {
		return nil, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	return catalog, nil
}

// commitChecked saves catalog, the catalog of t, only while conn and the
// generation that listed it are still stored. It holds the connection's
// lock, which a rotation holds while it writes a new generation, and the
// store checks both leases and the generation again under the record's
// lock, right before the catalog becomes visible, so a writer that stalled
// past its leases publishes nothing.
func (r *Reader) commitChecked(ctx context.Context, conn *connection.Connection, t target, catalogLock connection.Lock, catalog *connection.Catalog) (*connection.Catalog, error) {
	lock, err := r.lockConnection(ctx, conn.Key())
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()
	// The store calls current under the record's lock, right before the
	// catalog becomes visible: it reads the stored generation then, and
	// checks both leases and the listing's deadline last.
	current := func() error {
		if err := r.credentialCurrent(ctx, conn, t); err != nil {
			return err
		}
		if err := errors.Join(catalogLock.Held(), lock.Held()); err != nil {
			return err
		}
		return ctx.Err()
	}
	if err := current(); err != nil {
		return nil, err
	}
	saved, err := r.store.SaveCatalog(persis.WithWriteGuard(ctx, current), conn, catalog)
	switch {
	case errors.Is(err, connection.ErrNotFound), errors.Is(err, errConnectionChanged):
		return nil, errConnectionChanged
	case err != nil:
		return nil, err
	}
	return saved, nil
}

// lockConnection takes the lock of the connection with key, waiting while
// another holder has it.
func (r *Reader) lockConnection(ctx context.Context, key connection.Key) (connection.Lock, error) {
	for {
		// The lock renews itself until Unlock, also when ctx ends.
		lock, err := r.connLocks.TryLock(context.WithoutCancel(ctx), key)
		if !errors.Is(err, connection.ErrLocked) {
			return lock, err
		}
		if err := r.connLocks.WaitUnlocked(ctx, key); err != nil {
			return nil, err
		}
	}
}

// fresh returns the stored catalog of t when it serves readers.
func (r *Reader) fresh(ctx context.Context, conn *connection.Connection, t target) (*connection.Catalog, bool, error) {
	catalog, err := r.store.Catalog(ctx, conn, t.service)
	if errors.Is(err, connection.ErrCatalogNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !t.serves(catalog) {
		return nil, false, nil
	}
	return catalog, r.now().Before(catalog.ListedAt.Add(maxAge)), nil
}

// serves reports whether catalog, as stored, is the catalog of t.
func (t target) serves(catalog *connection.Catalog) bool {
	return !t.checked() || catalog.Generation == t.generation
}

// target returns the catalog and MCP server of service for conn, with the
// credential generation of a static mcp connection.
func (r *Reader) target(ctx context.Context, conn *connection.Connection, service string) (target, error) {
	t, err := resolve(conn, service)
	if err != nil || !t.static {
		return t, err
	}
	if r.static == nil {
		return target{}, fmt.Errorf("connection %q: %w", conn.Name, errStaticUnavailable)
	}
	st, err := r.credentialState(ctx, conn)
	if err != nil {
		return target{}, fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	t.generation = st.Generation
	return t, nil
}

// credentialState returns the token state of conn, an mcp connection.
// State that cannot be read, which the API shows as broken, fails with
// the fixed reconnect_required of errStaticUnreadable.
func (r *Reader) credentialState(ctx context.Context, conn *connection.Connection) (*connection.TokenState, error) {
	st, err := r.store.TokenState(ctx, conn)
	if errors.Is(err, connection.ErrCorrupt) {
		return nil, errStaticUnreadable
	}
	return st, err
}

// credentialCurrent reports whether conn and its credential of the
// generation of t, a checked listing, are still stored. It fails with
// connection_changed after a rotation, a reconnect, a removal, or a
// replacement, and with the fixed reconnect_required of
// errStaticUnreadable when the current connection's credential is missing
// or cannot be read.
func (r *Reader) credentialCurrent(ctx context.Context, conn *connection.Connection, t target) error {
	_, err := r.currentState(ctx, conn, t)
	return err
}

// currentState is credentialCurrent that returns the token state it read.
func (r *Reader) currentState(ctx context.Context, conn *connection.Connection, t target) (*connection.TokenState, error) {
	current, err := r.store.Get(ctx, conn.Key())
	switch {
	case errors.Is(err, connection.ErrNotFound):
		return nil, errConnectionChanged
	case err != nil:
		return nil, err
	case current.ID != conn.ID:
		return nil, errConnectionChanged
	}
	st, err := r.credentialState(ctx, conn)
	held := err == nil && (st.StaticCredential != nil || !t.static)
	switch {
	case held && st.Generation == t.generation:
		return st, nil
	case held:
		return nil, errConnectionChanged
	}
	// The state of a connection removed or replaced since the first read
	// is missing too, so the record is read again before the state counts
	// as broken.
	if again, getErr := r.store.Get(ctx, conn.Key()); getErr != nil || again.ID != conn.ID {
		return nil, errConnectionChanged
	}
	if err != nil {
		return nil, err
	}
	return nil, errStaticUnreadable
}

// Account returns the account that conn acts as under the credential of
// generation, for a run's record, with its stored values removed as from
// a listing. It fails as Current does once conn or generation is no longer
// stored.
func (r *Reader) Account(ctx context.Context, conn *connection.Connection, generation int64) (string, error) {
	t := target{static: conn.Grant == connection.GrantStatic, gateway: conn.Grant != connection.GrantStatic, generation: generation}
	st, err := r.currentState(ctx, conn, t)
	if err != nil {
		return "", fmt.Errorf("connection %q: %w", conn.Name, err)
	}
	return accountLabel(conn, st), nil
}

// listed returns the catalog of t that a listing of another holder of
// its lock saved, while it serves readers and conn and the pinned
// generation are still stored.
func (r *Reader) listed(ctx context.Context, conn *connection.Connection, t target) (*connection.Catalog, bool, error) {
	catalog, ok, err := r.fresh(ctx, conn, t)
	if !ok || err != nil || !t.checked() {
		return catalog, ok, err
	}
	if err := r.credentialCurrent(ctx, conn, t); err != nil {
		return nil, true, err
	}
	return catalog, true, nil
}

// checkedFailure returns the outcome that the readers of a failed checked
// listing of t receive: connection_changed once conn or the pinned generation is
// no longer stored, and reconnect_required when the credential is missing
// or cannot be read, whatever the failure; upstream_unavailable for a
// listing that ran out of time, its waits for a lock included; and err
// otherwise.
func (r *Reader) checkedFailure(ctx context.Context, conn *connection.Connection, t target, err error) error {
	// The listing's own deadline may have passed.
	cerr := r.credentialCurrent(context.WithoutCancel(ctx), conn, t)
	switch {
	case errors.Is(cerr, errConnectionChanged), errors.Is(cerr, errStaticUnreadable):
		return fmt.Errorf("connection %q: %w", conn.Name, cerr)
	case errors.Is(err, errConnectionChanged):
		return err
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return fmt.Errorf("connection %q: %w", conn.Name, errListingTimedOut)
	}
	return err
}

// resolve returns the catalog and MCP server of service for conn.
func resolve(conn *connection.Connection, service string) (target, error) {
	if conn.Provider == connection.ProviderMCP {
		if service != "" {
			return target{}, fmt.Errorf("%w: connection %q is an mcp connection, which has no service %q", ErrNotMCPService, conn.Name, service)
		}
		if conn.Resource == "" {
			return target{}, fmt.Errorf("%w: connection %q has no MCP server URL", ErrNotMCPService, conn.Name)
		}
		// A static connection's record holds the origin of its URL, which
		// keys its listings; the full URL is in its credential.
		return target{service: mcpService, endpoint: conn.Resource, static: conn.Grant == connection.GrantStatic}, nil
	}
	if !slices.ContainsFunc(conn.Services, func(s connection.Service) bool { return s.Name == service }) {
		return target{}, fmt.Errorf("%w: connection %q does not use service %q", ErrNotMCPService, conn.Name, service)
	}
	preset, ok := connection.LookupPreset(conn.Provider, service)
	if !ok || preset.MCPURL == "" {
		return target{}, fmt.Errorf("%w: service %q of connection %q has no MCP server", ErrNotMCPService, service, conn.Name)
	}
	return target{service: service, endpoint: preset.MCPURL}, nil
}

// cloneCatalog copies c, so readers that share a listing can each change
// their catalog.
func cloneCatalog(c *connection.Catalog) *connection.Catalog {
	clone := *c
	clone.Tools = make([]connection.Tool, len(c.Tools))
	for i, tool := range c.Tools {
		tool.InputSchema = slices.Clone(tool.InputSchema)
		tool.Annotations = slices.Clone(tool.Annotations)
		clone.Tools[i] = tool
	}
	return &clone
}
