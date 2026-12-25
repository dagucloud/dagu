// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrNotFound      = errors.New("connection not found")
	ErrAlreadyExists = errors.New("connection already exists")
	ErrAppNotFound   = errors.New("oauth app not found")
	// ErrAppInUse reports an app that a connection uses.
	ErrAppInUse        = errors.New("oauth app is used by a connection")
	ErrCatalogNotFound = errors.New("tool catalog not found")
	// ErrStaleCatalog reports a model catalog read with a credential that
	// was replaced before it was saved.
	ErrStaleCatalog = errors.New("the model catalog was read with a replaced credential")
	// ErrInvalid reports a record or key that cannot be stored.
	ErrInvalid = errors.New("invalid connection record")
	// ErrReserved reports a value reserved for Dagu Cloud.
	ErrReserved = errors.New("reserved for Dagu Cloud")
	// ErrCorrupt reports a stored record that cannot be decoded or
	// decrypted, so reading it again does not help.
	ErrCorrupt = errors.New("connection record cannot be read")
)

// Store keeps OAuth apps, connections, their token state, and their tool
// catalogs. Secret fields are encrypted at rest and returned in plaintext.
// Each update function receives a copy of the current record and may be
// called more than once, so it must not have side effects.
type Store interface {
	// CreateApp stores a new app, assigning its ID and an empty status
	// AppStatusOK, and returns it.
	CreateApp(ctx context.Context, app *App) (*App, error)
	// GetApp returns the app with id, or ErrAppNotFound.
	GetApp(ctx context.Context, id string) (*App, error)
	// ListApps returns every app, ordered by name.
	ListApps(ctx context.Context) ([]*App, error)
	// UpdateApp applies fn to the app with id and stores the result, or
	// returns ErrAppNotFound. A change of the client ID or secret resets
	// the status to AppStatusOK. A change of a shared key's credential
	// increases its Generation, and a new key resets the status too.
	UpdateApp(ctx context.Context, id string, fn func(*App) error) (*App, error)
	// DeleteApp removes the app with id, with a shared key's model catalog,
	// or returns ErrAppNotFound. For a shared key, it returns ErrAppInUse
	// while a connection uses the key, and no ShareApp or Create on the key
	// comes between that check and the delete.
	DeleteApp(ctx context.Context, id string) error
	// ShareApp creates, in each owner of owners, a connection on the
	// shared key with id, named after the key, with the grant api_key; or,
	// with all, one in every namespace, and marks the key SharedWithAll, so
	// each namespace created later gets one too. It refuses the whole share
	// before any write: with ErrAppNotFound, with ErrInvalid for an app
	// that is no shared key, for an owner that does not exist, or for all
	// while namespaces are off, and with a *ShareConflictError naming each
	// owner that has a connection of the key's name. A create that fails
	// removes the connections created before it. It returns the created
	// connections. No share or delete of the key, and no create or delete
	// of a namespace, runs at the same time.
	ShareApp(ctx context.Context, id string, owners []string, all bool) ([]*Connection, error)
	// SharedKeyOwners returns the owners that have a connection on the
	// shared key with id, sorted, and whether the key is shared with all
	// namespaces, read while no ShareApp or DeleteApp of it runs. It returns
	// ErrAppNotFound.
	SharedKeyOwners(ctx context.Context, id string) (owners []string, all bool, err error)

	// Create stores a new connection, assigning its ID and an empty holder
	// HolderLocal, and returns it. It returns ErrAlreadyExists when the key
	// is taken, and ErrAppNotFound for a connection on a shared key that
	// does not exist. The connection starts with pending token state, or
	// connected on a shared key, whose status stands for its own, or none
	// for an identity connection, and no catalogs, replacing any left under
	// its key.
	Create(ctx context.Context, conn *Connection) (*Connection, error)
	// Get returns the connection with key, or ErrNotFound. Get and the
	// lists give a connection on a shared key the preset, protocols, and
	// models URL of the key (Connection.UseSharedKey), which its record
	// does not hold.
	Get(ctx context.Context, key Key) (*Connection, error)
	// List returns the connections of namespace, ordered by name. An empty
	// namespace lists the notification connection.
	List(ctx context.Context, namespace string) ([]*Connection, error)
	// ListAll returns the connections of every namespace and the
	// notification connection. Unlike List, it fails when a record cannot
	// be read.
	ListAll(ctx context.Context) ([]*Connection, error)
	// Update applies fn to the connection with key and stores the result,
	// or returns ErrNotFound. fn cannot change the ID or key.
	Update(ctx context.Context, key Key, fn func(*Connection) error) (*Connection, error)
	// Delete removes the connection with key, with its token state and
	// catalogs, also when they cannot be read, or returns ErrNotFound.
	Delete(ctx context.Context, key Key) error

	// TokenState returns the token state of conn. When the state is missing
	// or belongs to another connection with the same key, it returns
	// pending state without tokens. State that cannot be decoded or
	// decrypted fails with ErrCorrupt, as it does in UpdateTokenState. An
	// identity connection has none and always reads as connected.
	TokenState(ctx context.Context, conn *Connection) (*TokenState, error)
	// UpdateTokenState applies fn to the token state of conn and stores the
	// result only when no other write came between the read and the write;
	// otherwise it reads again and reapplies fn. An error from fn stores
	// nothing and is returned. It never creates token state: it returns
	// ErrNotFound when the state is missing, as an identity connection's
	// is, or when conn was removed or replaced by a connection with the same
	// key.
	UpdateTokenState(ctx context.Context, conn *Connection, fn func(*TokenState) error) (*TokenState, error)

	// Catalog returns the catalog of service that was saved for conn, or
	// ErrCatalogNotFound.
	Catalog(ctx context.Context, conn *Connection, service string) (*Catalog, error)
	// SaveCatalog replaces the catalog of catalog.Service for conn and
	// returns the stored catalog, with each tool's hash set. catalog is not
	// modified. It returns ErrNotFound when conn was removed or replaced by
	// a connection with the same key.
	SaveCatalog(ctx context.Context, conn *Connection, catalog *Catalog) (*Catalog, error)

	// ModelCatalog returns the model catalog that was saved for conn, a
	// model connection, or ErrCatalogNotFound. A connection on a shared key
	// reads the key's catalog, which its connections in every namespace
	// share.
	ModelCatalog(ctx context.Context, conn *Connection) (*ModelCatalog, error)
	// SaveModelCatalog replaces the model catalog of conn. It returns
	// ErrNotFound when conn was removed or replaced by a connection with the
	// same key, and ErrStaleCatalog when the generation of conn's token
	// state is no longer catalog.Generation. For a connection on a shared
	// key, it replaces the key's catalog, and checks the key and its
	// Generation instead. The check and the write hold
	// the lock that Create and Delete hold, so no delete comes between
	// them. held is called under the record's lock right before the write,
	// which an error of it prevents, so a caller that lost its own lock
	// while it waited writes nothing.
	SaveModelCatalog(ctx context.Context, conn *Connection, catalog *ModelCatalog, held func() error) error
}

// ShareConflictError reports the owners that have a connection of a shared
// key's name already, which a share refuses.
type ShareConflictError struct {
	// Name is the shared key's name.
	Name   string
	Owners []string
}

func (e *ShareConflictError) Error() string {
	return fmt.Sprintf("connection %q already exists in %s", e.Name, strings.Join(e.Owners, ", "))
}

// Is reports a ShareConflictError as ErrAlreadyExists.
func (e *ShareConflictError) Is(target error) bool { return target == ErrAlreadyExists }

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}
