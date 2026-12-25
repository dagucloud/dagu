// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

var _ connection.Store = (*ConnectionStore)(nil)

const connectionStoreName = "connection store"

// notificationSegment holds the notification connection's records. It is
// not a valid workspace name, so no workspace shares it.
const notificationSegment = ".notification"

const upperCaseEscape = '~'

// modelCatalogID names a model connection's catalog among the tool catalogs
// of its connection. A model connection has no MCP service, so no tool
// catalog of it shares the name.
const modelCatalogID = "models"

// cleanupTimeout bounds the undo of a failed write, which goes on after the
// request that made the write ends.
const cleanupTimeout = 30 * time.Second

// CleanupContext returns the context of the undo of a failed write of ctx:
// it keeps ctx's values, outlives its cancellation, and ends after
// cleanupTimeout.
func CleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

// sharedKeySegment holds the catalogs of shared keys, by the key's ID. It is
// not a valid workspace name, so no workspace shares it.
const sharedKeySegment = ".shared-keys"

// ConnectionStore persists OAuth apps, connections, token state, and tool
// catalogs in four collections.
type ConnectionStore struct {
	apps     recordHelper
	conns    recordHelper
	tokens   persis.Collection
	catalogs recordHelper
	// lifecycle serializes Create and Delete, which each write several
	// records, across every process that shares the collections.
	lifecycle persis.Lock
	codec     connectionCodec
	// namespace, when set, is the one namespace whose connections the store
	// keeps. See NewNamespaceConnectionStore.
	namespace string
}

// NewConnectionStore creates a connection store that keeps apps,
// connection metadata, token state, and catalogs in the given collections,
// encrypting secrets with enc. lifecycle must be shared by every store of
// the same collections.
func NewConnectionStore(
	apps, conns, tokens, catalogs persis.Collection,
	lifecycle persis.Lock,
	enc *crypto.Encryptor,
) (*ConnectionStore, error) {
	if apps == nil || conns == nil || tokens == nil || catalogs == nil {
		return nil, errors.New("connection store: collections cannot be nil")
	}
	if lifecycle == nil {
		return nil, errors.New("connection store: lock cannot be nil")
	}
	if enc == nil {
		return nil, errors.New("connection store: encryptor cannot be nil")
	}
	return &ConnectionStore{
		apps:      recordHelper{col: apps, name: connectionStoreName},
		conns:     recordHelper{col: conns, name: connectionStoreName},
		tokens:    tokens,
		catalogs:  recordHelper{col: catalogs, name: connectionStoreName},
		lifecycle: lifecycle,
		codec:     connectionCodec{encryptor: enc},
	}, nil
}

// NewNamespaceConnectionStore creates a store of the connections of the
// namespace called namespace alone, as NewConnectionStore does. A connection's
// records are named by its name, and every connection the store returns
// belongs to namespace, whatever owner its record names, so the records of a
// connection keep their content when they move into the namespace. A key or
// connection of another owner is not found, and Create refuses it.
func NewNamespaceConnectionStore(
	namespace string,
	apps, conns, tokens, catalogs persis.Collection,
	lifecycle persis.Lock,
	enc *crypto.Encryptor,
) (*ConnectionStore, error) {
	if namespace == "" {
		return nil, errors.New("connection store: namespace cannot be empty")
	}
	s, err := NewConnectionStore(apps, conns, tokens, catalogs, lifecycle, enc)
	if err != nil {
		return nil, err
	}
	s.namespace = namespace
	return s, nil
}

func (s *ConnectionStore) CreateApp(ctx context.Context, app *connection.App) (*connection.App, error) {
	if app == nil {
		return nil, errors.New("connection store: app cannot be nil")
	}
	stored := *app
	stored.ID = uuid.NewString()
	stored.Status = cmp.Or(stored.Status, connection.AppStatusOK)
	stored.CreatedAt = time.Now().UTC()
	stored.UpdatedAt = stored.CreatedAt
	if err := stored.Validate(); err != nil {
		return nil, err
	}
	data, err := s.encodeApp(&stored)
	if err != nil {
		return nil, err
	}
	if err := s.apps.col.Create(ctx, &persis.Record{ID: stored.ID, Data: data, CreatedAt: stored.CreatedAt, UpdatedAt: stored.UpdatedAt}); err != nil {
		return nil, fmt.Errorf("connection store: create app: %w", err)
	}
	return &stored, nil
}

func (s *ConnectionStore) GetApp(ctx context.Context, id string) (*connection.App, error) {
	if uuid.Validate(id) != nil {
		return nil, connection.ErrAppNotFound
	}
	rec, err := s.apps.get(ctx, id, connection.ErrAppNotFound)
	if err != nil {
		return nil, err
	}
	return s.decodeApp(rec)
}

func (s *ConnectionStore) ListApps(ctx context.Context) ([]*connection.App, error) {
	recs, err := s.apps.listTolerant(ctx, "", "app")
	if err != nil {
		return nil, fmt.Errorf("connection store: list apps: %w", err)
	}
	apps := make([]*connection.App, 0, len(recs))
	for _, rec := range recs {
		app, err := s.decodeApp(rec)
		if err != nil {
			logger.Warn(ctx, "connection store: failed to load app", slog.String("record", rec.ID), tag.Error(err))
			continue
		}
		apps = append(apps, app)
	}
	slices.SortFunc(apps, func(a, b *connection.App) int { return cmp.Compare(a.Name, b.Name) })
	return apps, nil
}

func (s *ConnectionStore) UpdateApp(ctx context.Context, id string, fn func(*connection.App) error) (*connection.App, error) {
	if uuid.Validate(id) != nil {
		return nil, connection.ErrAppNotFound
	}
	var updated *connection.App
	// The lock keeps a shared key's catalog save out between its check of
	// the generation and its write.
	err := s.lifecycle.Do(ctx, func(held func() error) error {
		return swapRecord(persis.WithWriteGuard(ctx, held), s.apps.col, id, connection.ErrAppNotFound, func(current *persis.Record) ([]byte, error) {
			app, err := s.decodeApp(current)
			if err != nil {
				return nil, err
			}
			// fn may change the endpoints in place, so the token URL is kept apart.
			before, beforeTokenURL := *app, app.TokenURL()
			var beforeCredential connection.ModelCredential
			if app.ModelCredential != nil {
				beforeCredential = *app.ModelCredential
			}
			if err := fn(app); err != nil {
				return nil, err
			}
			app.ID, app.CreatedAt, app.UpdatedAt = before.ID, before.CreatedAt, time.Now().UTC()
			app.Generation = before.Generation
			// Where and how the client sends its secret are part of its
			// credentials: a server refuses a client that sends it the wrong way,
			// or to the wrong endpoint, as it refuses a wrong secret.
			if app.ClientID != before.ClientID || app.ClientSecret != before.ClientSecret || app.TokenAuth != before.TokenAuth ||
				app.TokenURL() != beforeTokenURL {
				app.Status, app.StatusReason = connection.AppStatusOK, ""
			}
			if app.ModelCredential != nil && !sameModelCredential(beforeCredential, *app.ModelCredential) {
				app.Generation++
				// A new key is a rotation, which ends a rejection.
				if app.ModelCredential.KeyUpdatedAt != beforeCredential.KeyUpdatedAt {
					app.Status, app.StatusReason = connection.AppStatusOK, ""
				}
			}
			if err := app.Validate(); err != nil {
				return nil, err
			}
			// Each namespace created later gets one connection per key shared
			// with all namespaces, named after the key.
			if app.SharedWithAll && (!before.SharedWithAll || app.Name != before.Name) {
				if err := s.requireSharedWithAllName(ctx, app); err != nil {
					return nil, err
				}
			}
			updated = app
			return s.encodeApp(app)
		})
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// requireSharedWithAllName returns ErrInvalid when another key shared with
// all namespaces has app's name.
func (s *ConnectionStore) requireSharedWithAllName(ctx context.Context, app *connection.App) error {
	apps, err := s.ListApps(ctx)
	if err != nil {
		return err
	}
	for _, other := range apps {
		if other.ID != app.ID && other.SharedWithAll && other.Name == app.Name {
			return fmt.Errorf("%w: shared key %q, which is shared with all namespaces, has the name %q already", connection.ErrInvalid, other.ID, app.Name)
		}
	}
	return nil
}

// sameModelCredential reports whether a and b send the same key to the same
// URLs in the same way.
func sameModelCredential(a, b connection.ModelCredential) bool {
	return a.Key == b.Key && a.KeyUpdatedAt.Equal(b.KeyUpdatedAt) && a.ModelsURL == b.ModelsURL && maps.Equal(a.Endpoints, b.Endpoints)
}

func (s *ConnectionStore) DeleteApp(ctx context.Context, id string) error {
	return s.DeleteAppHeld(ctx, id, func() error { return nil })
}

// DeleteAppHeld is DeleteApp for a caller that holds a lock of its own:
// held is called right before each delete, so a caller that lost its lock
// deletes nothing more.
func (s *ConnectionStore) DeleteAppHeld(ctx context.Context, id string, held func() error) error {
	if uuid.Validate(id) != nil {
		return connection.ErrAppNotFound
	}
	// The lock keeps Create and ShareApp out between the check of a shared
	// key's users and the delete. Its catalog goes first, under the lock
	// that its save holds, so no save comes after, and a delete that fails
	// on it leaves the key to delete again.
	return s.lifecycle.Do(ctx, func(storeHeld func() error) error {
		check := func() error { return errors.Join(storeHeld(), held()) }
		app, err := s.GetApp(ctx, id)
		if err != nil {
			return err
		}
		if app.Provider.HoldsModelKey() {
			owners, err := s.appOwners(ctx, id)
			if err != nil {
				return err
			}
			if len(owners) > 0 {
				return connection.ErrAppInUse
			}
		}
		if err := check(); err != nil {
			return err
		}
		err = s.catalogs.delete(ctx, sharedKeyCatalogID(id), persis.ErrNotFound, "model catalog")
		if err != nil && !errors.Is(err, persis.ErrNotFound) {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		return s.apps.delete(ctx, id, connection.ErrAppNotFound, "app")
	})
}

// SharedKeyOwners reads the key and its connections under the lock that
// ShareApp and DeleteApp hold.
func (s *ConnectionStore) SharedKeyOwners(ctx context.Context, id string) ([]string, bool, error) {
	var owners []string
	var all bool
	err := s.lifecycle.Do(ctx, func(func() error) error {
		app, err := s.GetApp(ctx, id)
		if err != nil {
			return err
		}
		all = app.SharedWithAll
		if owners, err = s.appOwners(ctx, id); err != nil {
			return err
		}
		// A connection without an owner is the server's own, not a share.
		owners = slices.DeleteFunc(owners, func(owner string) bool { return owner == "" })
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return owners, all, nil
}

// appOwners returns the owners of the connections of the store that use
// the app with id, sorted. A record that cannot be read fails the read.
func (s *ConnectionStore) appOwners(ctx context.Context, id string) ([]string, error) {
	recs, err := listAllStrict(ctx, s.conns.col, persis.ListQuery{})
	if err != nil {
		return nil, fmt.Errorf("connection store: list connections: %w", err)
	}
	owners := []string{}
	for _, rec := range recs {
		var stored connectionRecord
		if err := persis.Decode(rec, &stored); err != nil {
			return nil, fmt.Errorf("connection store: decode connection %q: %w", rec.ID, err)
		}
		if stored.App == id {
			owners = append(owners, cmp.Or(s.namespace, stored.Workspace))
		}
	}
	slices.Sort(owners)
	return owners, nil
}

// ShareApp shares the key with workspaces, which hold the connections
// while namespaces are off. The caller checks that each workspace exists.
func (s *ConnectionStore) ShareApp(ctx context.Context, id string, owners []string, all bool) ([]*connection.Connection, error) {
	if all {
		return nil, fmt.Errorf("%w: a shared key is shared with all namespaces only while namespaces are on", connection.ErrInvalid)
	}
	var created []*connection.Connection
	err := s.lifecycle.Do(ctx, func(held func() error) error {
		app, err := s.GetApp(ctx, id)
		if err != nil {
			return err
		}
		conns, err := SharedKeyConnections(ctx, s, app, owners)
		if err != nil {
			return err
		}
		for _, conn := range conns {
			c, err := s.create(ctx, conn, held)
			if err != nil {
				cleanupCtx, cancel := CleanupContext(ctx)
				defer cancel()
				for _, done := range created {
					if rollbackErr := s.deleteCreated(cleanupCtx, done, held); rollbackErr != nil {
						err = errors.Join(err, rollbackErr)
					}
				}
				created = nil
				return err
			}
			created = append(created, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// SharedKeyConnections returns the connections that a share of app, a
// shared key, creates in owners, whose connections store reads. It
// returns ErrInvalid for an app that is no shared key, and a
// *connection.ShareConflictError naming each owner that has a connection
// of the key's name.
func SharedKeyConnections(ctx context.Context, store connection.Store, app *connection.App, owners []string) ([]*connection.Connection, error) {
	if !app.Provider.HoldsModelKey() {
		return nil, fmt.Errorf("%w: app %q is no shared key", connection.ErrInvalid, app.Name)
	}
	conns := make([]*connection.Connection, 0, len(owners))
	var taken []string
	for _, owner := range owners {
		_, err := store.Get(ctx, connection.Key{Workspace: owner, Name: app.Name})
		switch {
		case errors.Is(err, connection.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("connection store: read connection %q of %s: %w", app.Name, owner, err)
		default:
			taken = append(taken, owner)
			continue
		}
		conn := &connection.Connection{Workspace: owner, Name: app.Name, Provider: connection.ProviderModel, App: app.ID, Grant: connection.GrantAPIKey}
		conn.UseSharedKey(app)
		conns = append(conns, conn)
	}
	if len(taken) > 0 {
		return nil, &connection.ShareConflictError{Name: app.Name, Owners: taken}
	}
	return conns, nil
}

func (s *ConnectionStore) Create(ctx context.Context, conn *connection.Connection) (*connection.Connection, error) {
	var created *connection.Connection
	err := s.lifecycle.Do(ctx, func(held func() error) error {
		var err error
		created, err = s.create(ctx, conn, held)
		return err
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// create is Create under the lifecycle lock.
func (s *ConnectionStore) create(ctx context.Context, conn *connection.Connection, held func() error) (*connection.Connection, error) {
	if conn == nil {
		return nil, errors.New("connection store: connection cannot be nil")
	}
	stored := *conn
	stored.ID = uuid.NewString()
	stored.Holder = cmp.Or(stored.Holder, connection.HolderLocal)
	stored.CreatedAt = time.Now().UTC()
	stored.UpdatedAt = stored.CreatedAt
	if err := stored.Validate(); err != nil {
		return nil, err
	}
	if !s.holds(stored.Key()) {
		return nil, fmt.Errorf("%w: the connection belongs to %q, not to namespace %q", connection.ErrInvalid, stored.Workspace, s.namespace)
	}
	data, err := persis.Encode(connectionToRecord(&stored))
	if err != nil {
		return nil, fmt.Errorf("connection store: encode connection: %w", err)
	}
	id := s.recordID(stored.Key())
	rec := &persis.Record{ID: id, Data: data, CreatedAt: stored.CreatedAt, UpdatedAt: stored.UpdatedAt}
	// DeleteApp holds the lock too, so the key stays until the create ends.
	if stored.App != "" && stored.Provider.HoldsModelKey() {
		if _, err := s.GetApp(ctx, stored.App); err != nil {
			return nil, err
		}
	}
	if err := held(); err != nil {
		return nil, err
	}
	if err := s.conns.col.Create(ctx, rec); err != nil {
		if errors.Is(err, persis.ErrConflict) {
			return nil, connection.ErrAlreadyExists
		}
		return nil, fmt.Errorf("connection store: create connection: %w", err)
	}
	// The metadata claims the key first, so a failed create never
	// replaces the token state of a connection that holds the key.
	if err := s.resetTokenState(ctx, &stored, held); err != nil {
		cleanupCtx, cancel := CleanupContext(ctx)
		defer cancel()
		if rollbackErr := s.conns.col.CompareAndDelete(cleanupCtx, rec); rollbackErr != nil {
			err = errors.Join(err, rollbackErr)
		}
		return nil, err
	}
	return &stored, nil
}

// resetTokenState gives conn pending token state, or none for an identity
// connection, replacing any left under its key, so a new connection never
// inherits an earlier one's tokens. Catalogs need no reset: Catalog returns
// only those saved for conn.
func (s *ConnectionStore) resetTokenState(ctx context.Context, conn *connection.Connection, held func() error) error {
	id := s.recordID(conn.Key())
	data, err := s.encodeTokenState(pendingTokenState(conn))
	if err != nil {
		return err
	}
	return retryConflict(ctx, func(ctx context.Context) error {
		current, err := s.tokens.Get(ctx, id)
		if err != nil && !errors.Is(err, persis.ErrNotFound) {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		if conn.Provider.WorkloadIdentity() {
			if current == nil {
				return nil
			}
			return s.tokens.CompareAndDelete(ctx, current)
		}
		now := time.Now().UTC()
		return createOrSwap(ctx, s.tokens, current, &persis.Record{ID: id, Data: data, CreatedAt: now, UpdatedAt: now})
	})
}

func (s *ConnectionStore) Get(ctx context.Context, key connection.Key) (*connection.Connection, error) {
	if !s.holds(key) {
		return nil, connection.ErrNotFound
	}
	rec, err := s.conns.get(ctx, s.recordID(key), connection.ErrNotFound)
	if err != nil {
		return nil, err
	}
	return s.decodeConnectionFor(ctx, rec, key)
}

func (s *ConnectionStore) List(ctx context.Context, workspace string) ([]*connection.Connection, error) {
	prefix := workspaceSegment(workspace) + "/"
	if s.namespace != "" {
		if workspace != s.namespace {
			return []*connection.Connection{}, nil
		}
		prefix = ""
	}
	recs, err := s.conns.listTolerant(ctx, prefix, "connection")
	if err != nil {
		return nil, fmt.Errorf("connection store: list connections: %w", err)
	}
	conns := make([]*connection.Connection, 0, len(recs))
	apps := make(sharedKeys)
	for _, rec := range recs {
		conn, err := s.decodeConnection(ctx, rec, apps)
		if err != nil {
			logger.Warn(ctx, "connection store: failed to load connection", slog.String("record", rec.ID), tag.Error(err))
			continue
		}
		if conn.Workspace != workspace {
			continue
		}
		conns = append(conns, conn)
	}
	slices.SortFunc(conns, func(a, b *connection.Connection) int { return cmp.Compare(a.Name, b.Name) })
	return conns, nil
}

func (s *ConnectionStore) ListAll(ctx context.Context) ([]*connection.Connection, error) {
	recs, err := listAllStrict(ctx, s.conns.col, persis.ListQuery{})
	if err != nil {
		return nil, fmt.Errorf("connection store: list connections: %w", err)
	}
	conns := make([]*connection.Connection, 0, len(recs))
	apps := make(sharedKeys)
	for _, rec := range recs {
		conn, err := s.decodeConnection(ctx, rec, apps)
		if err != nil {
			return nil, fmt.Errorf("connection store: record %q: %w", rec.ID, err)
		}
		conns = append(conns, conn)
	}
	return conns, nil
}

func (s *ConnectionStore) Update(ctx context.Context, key connection.Key, fn func(*connection.Connection) error) (*connection.Connection, error) {
	if !s.holds(key) {
		return nil, connection.ErrNotFound
	}
	var updated *connection.Connection
	err := swapRecord(ctx, s.conns.col, s.recordID(key), connection.ErrNotFound, func(current *persis.Record) ([]byte, error) {
		conn, err := s.decodeConnectionFor(ctx, current, key)
		if err != nil {
			return nil, err
		}
		before := *conn
		if err := fn(conn); err != nil {
			return nil, err
		}
		if conn.ID != before.ID || conn.Key() != before.Key() {
			return nil, fmt.Errorf("%w: the ID and key of a connection cannot change", connection.ErrInvalid)
		}
		conn.CreatedAt, conn.UpdatedAt = before.CreatedAt, time.Now().UTC()
		if err := conn.Validate(); err != nil {
			return nil, err
		}
		updated = conn
		data, err := persis.Encode(connectionToRecord(conn))
		if err != nil {
			return nil, fmt.Errorf("connection store: encode connection: %w", err)
		}
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (s *ConnectionStore) Delete(ctx context.Context, key connection.Key) error {
	if !s.holds(key) {
		return connection.ErrNotFound
	}
	return s.lifecycle.Do(ctx, func(held func() error) error {
		return s.delete(ctx, key, held)
	})
}

// DeleteConnection removes conn, and keeps a connection that has replaced
// it under its key.
func (s *ConnectionStore) DeleteConnection(ctx context.Context, conn *connection.Connection) error {
	if !s.holds(conn.Key()) {
		return connection.ErrNotFound
	}
	return s.lifecycle.Do(ctx, func(held func() error) error {
		return s.deleteCreated(ctx, conn, held)
	})
}

// deleteCreated is DeleteConnection under the lifecycle lock, which Create
// holds too, so the connection that it checks stays until the delete.
func (s *ConnectionStore) deleteCreated(ctx context.Context, conn *connection.Connection, held func() error) error {
	current, err := s.Get(ctx, conn.Key())
	if errors.Is(err, connection.ErrNotFound) || (err == nil && current.ID != conn.ID) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.delete(ctx, conn.Key(), held)
}

// delete is Delete under the lifecycle lock.
func (s *ConnectionStore) delete(ctx context.Context, key connection.Key, held func() error) error {
	id := s.recordID(key)
	// The lock keeps Create out until every record of the connection
	// is gone. Each removal also checks that the record still carries
	// the connection's ID, so a delete that resumes after losing the
	// lock never removes a later connection's records.
	conn, err := s.Get(ctx, key)
	if err != nil {
		return err
	}
	// Secrets go first, so an interrupted delete leaves no tokens.
	err = deleteConnectionRecord(ctx, s.tokens, id, conn.ID, held, func(rec *persis.Record) (string, error) {
		var stored tokenStateRecord
		err := persis.Decode(rec, &stored)
		return stored.ConnectionID, err
	})
	if err != nil {
		return fmt.Errorf("connection store: delete token state: %w", err)
	}
	// Catalogs are found by record ID, so one that cannot be read is
	// removed too.
	catalogs, err := recordIDs(ctx, s.catalogs.col, id+"/")
	if err != nil {
		return fmt.Errorf("connection store: list catalogs: %w", err)
	}
	for _, catalogID := range catalogs {
		err := deleteConnectionRecord(ctx, s.catalogs.col, catalogID, conn.ID, held, func(rec *persis.Record) (string, error) {
			var stored catalogRecord
			err := persis.Decode(rec, &stored)
			return stored.ConnectionID, err
		})
		if err != nil {
			return fmt.Errorf("connection store: delete catalog: %w", err)
		}
	}
	err = deleteConnectionRecord(ctx, s.conns.col, id, conn.ID, held, func(rec *persis.Record) (string, error) {
		var stored connectionRecord
		err := persis.Decode(rec, &stored)
		return stored.ID, err
	})
	if err != nil {
		return fmt.Errorf("connection store: delete connection: %w", err)
	}
	return nil
}

// deleteConnectionRecord removes record id of col while owner reads
// connectionID from it. A record that is missing or belongs to another
// connection is kept. A record that cannot be read is removed: it lies
// under the key of the connection being deleted, which Create cannot take
// while the lifecycle lock is held, so it is that connection's or one an
// earlier connection left.
func deleteConnectionRecord(
	ctx context.Context,
	col persis.Collection,
	id, connectionID string,
	held func() error,
	owner func(*persis.Record) (string, error),
) error {
	return retryConflict(ctx, func(ctx context.Context) error {
		rec, err := col.Get(ctx, id)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		corrupt := errors.Is(err, persis.ErrCorrupt)
		if err != nil && !corrupt {
			return err
		}
		if !corrupt {
			got, err := owner(rec)
			if err == nil && got != connectionID {
				return nil
			}
		}
		if err := held(); err != nil {
			return err
		}
		// A corrupt record gives nothing to compare with.
		if corrupt {
			return col.Delete(ctx, id)
		}
		err = col.CompareAndDelete(ctx, rec)
		if errors.Is(err, persis.ErrNotFound) {
			return nil
		}
		return err
	})
}

func (s *ConnectionStore) TokenState(ctx context.Context, conn *connection.Connection) (*connection.TokenState, error) {
	if conn == nil || !s.holds(conn.Key()) {
		return nil, connection.ErrNotFound
	}
	if conn.Provider.WorkloadIdentity() {
		return pendingTokenState(conn), nil
	}
	rec, err := s.tokens.Get(ctx, s.recordID(conn.Key()))
	if errors.Is(err, persis.ErrNotFound) {
		return pendingTokenState(conn), nil
	}
	if err != nil {
		return nil, tokenStateError(err)
	}
	state, err := s.decodeTokenState(rec)
	if err != nil {
		return nil, err
	}
	if state.ConnectionID != conn.ID {
		return pendingTokenState(conn), nil
	}
	return state, nil
}

func (s *ConnectionStore) UpdateTokenState(
	ctx context.Context,
	conn *connection.Connection,
	fn func(*connection.TokenState) error,
) (*connection.TokenState, error) {
	if conn == nil || !s.holds(conn.Key()) {
		return nil, connection.ErrNotFound
	}
	id := s.recordID(conn.Key())
	var updated *connection.TokenState
	err := retryConflict(ctx, func(ctx context.Context) error {
		// Only Create writes a new record, so a write that races Delete
		// fails instead of bringing the tokens back.
		current, err := s.tokens.Get(ctx, id)
		if errors.Is(err, persis.ErrNotFound) {
			return connection.ErrNotFound
		}
		if err != nil {
			return tokenStateError(err)
		}
		state, err := s.decodeTokenState(current)
		if err != nil {
			return err
		}
		if state.ConnectionID != conn.ID {
			return connection.ErrNotFound
		}
		if err := fn(state); err != nil {
			return err
		}
		state.ConnectionID = conn.ID
		data, err := s.encodeTokenState(state)
		if err != nil {
			return err
		}
		next := &persis.Record{ID: id, Data: data, CreatedAt: current.CreatedAt, UpdatedAt: time.Now().UTC()}
		if err := createOrSwap(ctx, s.tokens, current, next); err != nil {
			return err
		}
		updated = state
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// ensureCurrent returns ErrNotFound unless conn is the connection that
// holds its key.
func (s *ConnectionStore) ensureCurrent(ctx context.Context, conn *connection.Connection) error {
	current, err := s.Get(ctx, conn.Key())
	if err != nil {
		return err
	}
	if current.ID != conn.ID {
		return connection.ErrNotFound
	}
	return nil
}

func (s *ConnectionStore) Catalog(ctx context.Context, conn *connection.Connection, service string) (*connection.Catalog, error) {
	if conn == nil || !s.holds(conn.Key()) || connection.ValidateName(service) != nil {
		return nil, connection.ErrCatalogNotFound
	}
	rec, err := s.catalogs.get(ctx, s.catalogRecordID(conn.Key(), service), connection.ErrCatalogNotFound)
	if err != nil {
		return nil, err
	}
	var stored catalogRecord
	if err := persis.Decode(rec, &stored); err != nil {
		return nil, fmt.Errorf("connection store: decode catalog: %w", err)
	}
	if stored.ConnectionID != conn.ID {
		return nil, connection.ErrCatalogNotFound
	}
	return catalogFromRecord(&stored), nil
}

func (s *ConnectionStore) SaveCatalog(ctx context.Context, conn *connection.Connection, catalog *connection.Catalog) (*connection.Catalog, error) {
	if conn == nil || catalog == nil {
		return nil, errors.New("connection store: connection and catalog cannot be nil")
	}
	if err := connection.ValidateName(catalog.Service); err != nil {
		return nil, fmt.Errorf("service: %w", err)
	}
	if err := s.ensureCurrent(ctx, conn); err != nil {
		return nil, err
	}
	// A catalog saved for a connection that was replaced meanwhile keeps
	// the old ID, so Catalog never returns it for the new connection.
	stored := catalogToRecord(conn.ID, catalog)
	if err := s.catalogs.put(ctx, s.catalogRecordID(conn.Key(), catalog.Service), stored); err != nil {
		return nil, err
	}
	return catalogFromRecord(stored), nil
}

func (s *ConnectionStore) ModelCatalog(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	switch {
	case conn != nil && conn.App != "":
		return s.readModelCatalog(ctx, sharedKeyCatalogID(conn.App), conn.App)
	case conn == nil || !s.holds(conn.Key()):
		return nil, connection.ErrCatalogNotFound
	}
	return s.readModelCatalog(ctx, s.catalogRecordID(conn.Key(), modelCatalogID), conn.ID)
}

// readModelCatalog returns the model catalog of record id, which the
// connection or shared key with ownerID saved, or ErrCatalogNotFound.
func (s *ConnectionStore) readModelCatalog(ctx context.Context, id, ownerID string) (*connection.ModelCatalog, error) {
	rec, err := s.catalogs.get(ctx, id, connection.ErrCatalogNotFound)
	if err != nil {
		return nil, err
	}
	var stored modelCatalogRecord
	if err := persis.Decode(rec, &stored); err != nil {
		return nil, fmt.Errorf("connection store: decode model catalog: %w", err)
	}
	if stored.ConnectionID != ownerID {
		return nil, connection.ErrCatalogNotFound
	}
	return modelCatalogFromRecord(&stored), nil
}

func (s *ConnectionStore) SaveModelCatalog(ctx context.Context, conn *connection.Connection, catalog *connection.ModelCatalog, callerHeld func() error) error {
	if conn == nil || catalog == nil {
		return errors.New("connection store: connection and model catalog cannot be nil")
	}
	if conn.App != "" {
		return s.saveSharedKeyCatalog(ctx, conn.App, catalog, callerHeld)
	}
	if !s.holds(conn.Key()) {
		return connection.ErrNotFound
	}
	return s.lifecycle.Do(ctx, func(held func() error) error {
		if err := s.ensureCurrent(ctx, conn); err != nil {
			return err
		}
		state, err := s.TokenState(ctx, conn)
		if err != nil {
			return err
		}
		if state.Generation != catalog.Generation {
			return connection.ErrStaleCatalog
		}
		// The collection checks both leases under the record's lock, right
		// before it writes.
		guarded := persis.WithWriteGuard(ctx, func() error { return errors.Join(held(), callerHeld()) })
		return s.catalogs.put(guarded, s.catalogRecordID(conn.Key(), modelCatalogID), modelCatalogToRecord(conn.ID, catalog))
	})
}

// saveSharedKeyCatalog replaces the catalog of the shared key with id while
// the key's credential is that of catalog.Generation. UpdateApp and DeleteApp
// hold the lock that the check and the write hold.
func (s *ConnectionStore) saveSharedKeyCatalog(ctx context.Context, id string, catalog *connection.ModelCatalog, callerHeld func() error) error {
	return s.lifecycle.Do(ctx, func(held func() error) error {
		app, err := s.GetApp(ctx, id)
		if errors.Is(err, connection.ErrAppNotFound) {
			return connection.ErrNotFound
		}
		if err != nil {
			return err
		}
		if app.Generation != catalog.Generation {
			return connection.ErrStaleCatalog
		}
		guarded := persis.WithWriteGuard(ctx, func() error { return errors.Join(held(), callerHeld()) })
		return s.catalogs.put(guarded, sharedKeyCatalogID(id), modelCatalogToRecord(id, catalog))
	})
}

// sharedKeyCatalogID names the model catalog of the shared key with id.
func sharedKeyCatalogID(id string) string {
	return sharedKeySegment + "/" + id + "/" + modelCatalogID
}

func (s *ConnectionStore) encodeApp(app *connection.App) ([]byte, error) {
	rec, err := s.codec.appToRecord(app)
	if err != nil {
		return nil, err
	}
	return persis.Encode(rec)
}

func (s *ConnectionStore) decodeApp(rec *persis.Record) (*connection.App, error) {
	var stored appRecord
	if err := persis.Decode(rec, &stored); err != nil {
		return nil, fmt.Errorf("connection store: decode app: %w", err)
	}
	return s.codec.appFromRecord(&stored)
}

// decodeConnectionFor decodes rec and returns ErrNotFound unless it holds
// the connection with key.
func (s *ConnectionStore) decodeConnectionFor(ctx context.Context, rec *persis.Record, key connection.Key) (*connection.Connection, error) {
	conn, err := s.decodeConnection(ctx, rec, make(sharedKeys))
	if err != nil {
		return nil, err
	}
	if conn.Key() != key {
		return nil, connection.ErrNotFound
	}
	return conn, nil
}

// sharedKeys holds the shared keys that one read of connections found, by
// ID, so connections on one key read it once.
type sharedKeys map[string]*connection.App

// decodeConnection decodes rec. A namespace's store owns each connection it
// holds, whatever owner the record names. A connection on a shared key takes
// the key's settings, read through apps. A key that is gone leaves the
// connection without them, so it can still be listed and removed.
func (s *ConnectionStore) decodeConnection(ctx context.Context, rec *persis.Record, apps sharedKeys) (*connection.Connection, error) {
	var stored connectionRecord
	if err := persis.Decode(rec, &stored); err != nil {
		return nil, fmt.Errorf("connection store: decode connection: %w", err)
	}
	conn := connectionFromRecord(&stored)
	if s.namespace != "" {
		conn.Workspace = s.namespace
	}
	if conn.App == "" || !conn.Provider.HoldsModelKey() {
		return conn, nil
	}
	app, ok := apps[conn.App]
	if !ok {
		var err error
		app, err = s.GetApp(ctx, conn.App)
		switch {
		case errors.Is(err, connection.ErrAppNotFound):
			logger.Warn(ctx, "connection store: the shared key of a connection is gone", slog.String("record", rec.ID))
		case err != nil:
			return nil, fmt.Errorf("connection store: read the shared key of connection %q: %w", conn.Name, err)
		}
		apps[conn.App] = app
	}
	if app != nil {
		conn.UseSharedKey(app)
	}
	return conn, nil
}

func (s *ConnectionStore) encodeTokenState(state *connection.TokenState) ([]byte, error) {
	rec, err := s.codec.tokenStateToRecord(state)
	if err != nil {
		return nil, err
	}
	return persis.Encode(rec)
}

func (s *ConnectionStore) decodeTokenState(rec *persis.Record) (*connection.TokenState, error) {
	var stored tokenStateRecord
	if err := persis.Decode(rec, &stored); err != nil {
		return nil, fmt.Errorf("connection store: decode token state: %w: %w", connection.ErrCorrupt, err)
	}
	state, err := s.codec.tokenStateFromRecord(&stored)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", connection.ErrCorrupt, err)
	}
	return state, nil
}

// tokenStateError marks a token state record that the backend found
// corrupt.
func tokenStateError(err error) error {
	if errors.Is(err, persis.ErrCorrupt) {
		return fmt.Errorf("%w: %w", connection.ErrCorrupt, err)
	}
	return err
}

func pendingTokenState(conn *connection.Connection) *connection.TokenState {
	if conn.App != "" && conn.Provider.HoldsModelKey() || conn.Provider.CloudHeld() || conn.Provider.WorkloadIdentity() {
		// A connection on a shared key holds no key of its own: the key's
		// status stands for its own. Dagu Cloud holds the account of a
		// cloud-held connection, which its token requests report on. An
		// identity connection has nothing to connect.
		return &connection.TokenState{ConnectionID: conn.ID, Status: connection.TokenStatusConnected}
	}
	return &connection.TokenState{ConnectionID: conn.ID, Status: connection.TokenStatusPending}
}

// swapRecord replaces the record id with the data next derives from it,
// reading again and rederiving when another write came between. It returns
// notFound when the record does not exist.
func swapRecord(
	ctx context.Context,
	col persis.Collection,
	id string,
	notFound error,
	next func(current *persis.Record) ([]byte, error),
) error {
	return retryConflict(ctx, func(ctx context.Context) error {
		current, err := col.Get(ctx, id)
		if errors.Is(err, persis.ErrNotFound) {
			return notFound
		}
		if err != nil {
			return err
		}
		data, err := next(current)
		if err != nil {
			return err
		}
		return createOrSwap(ctx, col, current, &persis.Record{
			ID: id, Data: data, CreatedAt: current.CreatedAt, UpdatedAt: time.Now().UTC(),
		})
	})
}

// holds reports whether key names a connection the store may keep.
func (s *ConnectionStore) holds(key connection.Key) bool {
	return key.Validate() == nil && (s.namespace == "" || key.Workspace == s.namespace)
}

// recordID names the records of the connection with key in the connection
// and token collections. Its catalogs are below it. A namespace's store,
// which holds one owner's connections, names them by name alone.
func (s *ConnectionStore) recordID(key connection.Key) string {
	if s.namespace != "" {
		return key.Name
	}
	return workspaceSegment(key.Workspace) + "/" + key.Name
}

func (s *ConnectionStore) catalogRecordID(key connection.Key, service string) string {
	return s.recordID(key) + "/" + service
}

// recordIDs returns the IDs of col's records under prefix, also of records
// that cannot be read, where the collection lists IDs apart from records.
func recordIDs(ctx context.Context, col persis.Collection, prefix string) ([]string, error) {
	if idCol, ok := col.(recordIDsCollection); ok {
		return idCol.RecordIDs(ctx, prefix)
	}
	recs, err := listAll(ctx, col, persis.ListQuery{Prefix: prefix})
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(recs))
	for i, rec := range recs {
		ids[i] = rec.ID
	}
	return ids, nil
}

// workspaceSegment writes each uppercase letter as upperCaseEscape and its
// lowercase form. Workspace names differ in case, and a file system that
// ignores case would otherwise give two workspaces one record. The escape
// is not a workspace name character, so no two names share a segment.
func workspaceSegment(workspace string) string {
	if workspace == "" {
		return notificationSegment
	}
	var b strings.Builder
	for _, r := range workspace {
		if unicode.IsUpper(r) {
			b.WriteRune(upperCaseEscape)
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}
