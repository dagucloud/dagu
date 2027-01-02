// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package namespace

import (
	"context"
	"errors"
)

// Errors returned by Registry methods and the name rules.
var (
	ErrNotFound           = errors.New("namespace not found")
	ErrNameTaken          = errors.New("a namespace with this name already exists")
	ErrInvalidName        = errors.New("invalid namespace name")
	ErrInvalidDisplayName = errors.New("invalid namespace display name")
	ErrDefaultNamespace   = errors.New("the default namespace cannot be deleted")
)

// Errors that refuse a create or a delete. A refused create or delete
// changes nothing.
var (
	// ErrStateDirTaken reports that a state directory of the name to create
	// records another namespace.
	ErrStateDirTaken = errors.New("a state directory of this name records another namespace")
	// ErrStateDirInUse reports that a browser session keeps a profile open in
	// a state directory that a create would clear.
	ErrStateDirInUse = errors.New("a state directory of this name is in use")
	// ErrProtectedPath reports that a namespace's DAG directory, or a state
	// directory that a create would clear, would be or contain a path that
	// the server, the library, or another namespace uses.
	ErrProtectedPath = errors.New("protected paths in the namespace directory")
	// ErrDeleteRefused reports that a namespace cannot be deleted in its
	// current state.
	ErrDeleteRefused = errors.New("namespace cannot be deleted")
	// ErrLifecycleBusy reports that another create or delete of a namespace
	// is in progress.
	ErrLifecycleBusy = errors.New("another namespace is being created or deleted; try again")
)

// Registry is the server-wide list of namespaces, and the only one: a namespace
// exists exactly when the registry holds it. Methods that take an ID return
// ErrNotFound when no namespace has it. Implementations are safe for
// concurrent use by several goroutines and processes.
type Registry interface {
	// List returns every registered namespace, ordered by name.
	List(ctx context.Context) ([]Namespace, error)

	// Get returns the namespace whose name matches name without regard to
	// case, with the name as stored. It returns ErrNotFound when none does.
	Get(ctx context.Context, name string) (Namespace, error)

	// GetByID returns the namespace with the given ID.
	GetByID(ctx context.Context, id string) (Namespace, error)

	// Create registers a namespace under in.ID, or a new ID when it is empty,
	// and returns it. It returns ErrInvalidName or ErrInvalidDisplayName
	// when in breaks the name rules, and ErrNameTaken when a namespace has the
	// same name without regard to case or the same ID.
	Create(ctx context.Context, in CreateInput) (Namespace, error)

	// EnsureDefault returns the default namespace, registering it first when
	// the registry lacks it.
	EnsureDefault(ctx context.Context) (Namespace, error)

	// SetDisplayName changes a namespace's display name and returns the
	// namespace. An empty display name restores the name. It returns
	// ErrInvalidDisplayName when displayName breaks the rules.
	SetDisplayName(ctx context.Context, id, displayName string) (Namespace, error)

	// SetDeleting marks or unmarks a namespace as being deleted and returns
	// the namespace. Each mark gets a new DeleteMark, also on a namespace that
	// is marked already. It returns ErrDefaultNamespace when asked to mark the
	// default namespace.
	SetDeleting(ctx context.Context, id string, deleting bool) (Namespace, error)

	// Delete removes a namespace from the registry. It returns
	// ErrDefaultNamespace for the default namespace.
	Delete(ctx context.Context, id string) error

	// Watch calls onChange with every registered namespace when it starts, or
	// once the registry can be read, and again each time the registry
	// changes, until ctx ends. Calls are made one at a time from the
	// goroutine that called Watch.
	Watch(ctx context.Context, onChange func([]Namespace))
}

// CreateInput describes a namespace to register.
type CreateInput struct {
	// ID is the ID of a namespace that its state directories record, set
	// only to restore that namespace. Empty gets a new ID.
	ID   string
	Name string
	// DisplayName is the name when empty.
	DisplayName string
	// MigratedFrom is the name of the v2 workspace a migrated namespace comes
	// from. It decides the namespace's slot seed; see Namespace.SlotSeed.
	MigratedFrom string
	// MigratedDAGs is Namespace.MigratedDAGs. Only migration sets it.
	MigratedDAGs []string
	// InPlaceFiles are the DAG files outside the namespace's DAG directory
	// that run in place as the namespace's, each absolute with its symbolic
	// links resolved. Only migration sets it. See InPlaceRecords.
	InPlaceFiles []string
}
