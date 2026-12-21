// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package namespace defines namespaces, the rules for their names, and the
// registry that lists them.
package namespace

import "time"

// Namespace is a registered namespace.
type Namespace struct {
	// ID is a random UUID. It never changes and is never reused.
	ID string
	// Name is unique without regard to case and never changes.
	Name string
	// DisplayName is the name pages show.
	DisplayName string
	// CreatedAt is when the namespace was registered.
	CreatedAt time.Time
	// MigratedFrom is the name of the v2 workspace a migrated namespace came
	// from. It is empty for any other namespace.
	MigratedFrom string
	// MigratedDAGs names the DAGs that migration placed in the namespace,
	// by their v2 names. Their v2 webhook URLs reach the namespace.
	MigratedDAGs []string
	// SlotSeed goes into the run ID of each slot of the namespace's
	// schedules. It is paths.data_dir, spelled as configured, for the
	// default namespace and each migrated one, so their slots keep the run
	// IDs v2 gave them, and the ID for any other namespace. It is set when
	// the namespace is registered and never changes.
	SlotSeed string
	// Binding is the namespace's Dagu Cloud binding.
	Binding Binding
	// Deleting reports that a delete of the namespace is in progress.
	Deleting bool
	// DeleteMark identifies the mark while Deleting. Each mark gets a new
	// one, so that a release a process recorded for an earlier mark does
	// not count for a later one.
	DeleteMark string
}

// Binding links a namespace to a Dagu Cloud namespace. The zero value is
// unbound.
type Binding struct {
	// CloudNamespaceID identifies the Dagu Cloud namespace.
	CloudNamespaceID string
}
