// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// WorkDirStore manages durable execution work directories for DAG runs.
type WorkDirStore interface {
	Materialize(ctx context.Context, ref WorkDirRef) (string, error)
	Snapshot(ctx context.Context, ref WorkDirRef, localDir string) error
	Remove(ctx context.Context, ref WorkDirRef) error
}

// PrivateWorkDirStore is a WorkDirStore that keeps the work directories of
// each root run in a private folder of that run (Spec 103).
type PrivateWorkDirStore interface {
	// MaterializeInPrivate is Materialize that also returns the private
	// folder of the run: the folder directly above the work directory, which
	// holds files of the root run only. It is empty when the work directory
	// has none, such as one of an earlier layout.
	MaterializeInPrivate(ctx context.Context, ref WorkDirRef) (dir, privateDir string, err error)
}

// WorkDirRef identifies the execution work directory belonging to a DAG run.
type WorkDirRef struct {
	RootDAGRun ir.DAGRunRef
	DAGRun     ir.DAGRunRef
}
