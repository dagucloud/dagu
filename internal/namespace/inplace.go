// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package namespace

import "context"

// InPlaceRecords reads the registry's records of the files that run in
// place: DAG files outside a namespace's DAG directory that the registry
// records as that namespace's. A record stays while its file is absent, and
// ends once the namespace's DAG directory gets a DAG of the same name; no
// method returns an ended record. A read of the records ends those whose
// namespace's DAG directory holds a DAG file of the recorded file's name at
// its top; the namespace's DAG store ends the rest with EndInPlace when it
// lists the namespace's DAGs. Implementations are safe for concurrent use.
type InPlaceRecords interface {
	// InPlaceOwner returns the name, as stored, of the namespace that runs
	// the file at path in place, or "" when no record names the file. The
	// path is absolute, with its symbolic links resolved.
	InPlaceOwner(ctx context.Context, path string) (string, error)

	// InPlaceFiles returns the recorded paths of the files that run in
	// place as the namespace called name, given in any case, whether or not
	// each file exists.
	InPlaceFiles(ctx context.Context, name string) ([]string, error)

	// InPlaceFilesOf returns InPlaceFiles of each namespace called one of
	// names, keyed by the name as given, from one read of the registry
	// whatever the number of names. A namespace with no such file has no
	// entry.
	InPlaceFilesOf(ctx context.Context, names []string) (map[string][]string, error)

	// EndInPlace ends the records that the files at paths run in place as
	// the namespace called name, given in any case, for a caller that found
	// a DAG of the same name in the namespace's DAG directory. A file
	// without such a record is left as it is, and when no record ends, the
	// registry is not written. The paths are as InPlaceFiles returns them.
	EndInPlace(ctx context.Context, name string, paths []string) error

	// Unsettled returns the record that migration made of the file at path
	// for an unsettled workspace label, and false when it made none. The
	// path is absolute, with its symbolic links resolved.
	Unsettled(ctx context.Context, path string) (UnsettledFile, bool, error)

	// EndUnsettled ends the record that Unsettled returns for the file at
	// path, for a caller that read the file's first document without a
	// workspace label. A file without a record is left as it is. The path
	// is absolute, with its symbolic links resolved.
	EndUnsettled(ctx context.Context, path string) error

	// MigratedNamespace returns the name, as stored, of the namespace made
	// from a v2 workspace that the workspace label value label names, by
	// the namespace's name or by the name of the workspace it came from, in
	// any case, or "" when none does.
	MigratedNamespace(ctx context.Context, label string) (string, error)
}

// UnsettledFile is the record that migration made of a DAG file of the
// default namespace whose workspace label it placed in no namespace, or that
// it could not read.
type UnsettledFile struct {
	// Label is the workspace label of the file's first document, such as
	// "workspace=ops", or "" when migration could not read the file.
	Label string
	// HideOnly reports that the record hides the file only from a caller
	// whose role in the default namespace is a Fallback grant alone.
	// Otherwise the record keeps the file from loading.
	HideOnly bool
}
