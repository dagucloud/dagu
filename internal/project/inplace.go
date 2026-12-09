// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package project

import "context"

// InPlaceRecords reads the registry's records of the files that run in
// place: DAG files outside a project's DAG directory that the registry
// records as that project's. A record stays while its file is absent, and
// ends once the project's DAG directory gets a DAG of the same name; no
// method returns an ended record. A read of the records ends those whose
// project's DAG directory holds a DAG file of the recorded file's name at
// its top; the project's DAG store ends the rest with EndInPlace when it
// lists the project's DAGs. Implementations are safe for concurrent use.
type InPlaceRecords interface {
	// InPlaceOwner returns the name, as stored, of the project that runs
	// the file at path in place, or "" when no record names the file. The
	// path is absolute, with its symbolic links resolved.
	InPlaceOwner(ctx context.Context, path string) (string, error)

	// InPlaceFiles returns the recorded paths of the files that run in
	// place as the project called name, given in any case, whether or not
	// each file exists.
	InPlaceFiles(ctx context.Context, name string) ([]string, error)

	// InPlaceFilesOf returns InPlaceFiles of each project called one of
	// names, keyed by the name as given, from one read of the registry
	// whatever the number of names. A project with no such file has no
	// entry.
	InPlaceFilesOf(ctx context.Context, names []string) (map[string][]string, error)

	// EndInPlace ends the records that the files at paths run in place as
	// the project called name, given in any case, for a caller that found
	// a DAG of the same name in the project's DAG directory. A file
	// without such a record is left as it is, and when no record ends, the
	// registry is not written. The paths are as InPlaceFiles returns them.
	EndInPlace(ctx context.Context, name string, paths []string) error

	// UnsettledLabel returns the workspace label of the file at path when
	// migration recorded the file for that label being unsettled, or ""
	// when it did not. hideOnly reports that the file loads, and is hidden
	// only from a caller whose role in the default project is a Fallback
	// grant alone; otherwise it does not load. The path is absolute, with
	// its symbolic links resolved.
	UnsettledLabel(ctx context.Context, path string) (label string, hideOnly bool, err error)

	// EndUnsettled ends the record that UnsettledLabel returns for the file
	// at path, for a caller that read the file's first document without a
	// workspace label. A file without a record is left as it is. The path
	// is absolute, with its symbolic links resolved.
	EndUnsettled(ctx context.Context, path string) error

	// MigratedProject returns the name, as stored, of the project made
	// from a v2 workspace that the workspace label value label names, by
	// the project's name or by the name of the workspace it came from, or
	// "" when none does.
	MigratedProject(ctx context.Context, label string) (string, error)
}
