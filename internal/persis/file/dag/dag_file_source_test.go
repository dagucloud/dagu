// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDAGFileSourceSnapshotRetriesTemporaryAbsence verifies transient missing files are retried before deletion,
// also when the namespace's own file is the one missing.
func TestDAGFileSourceSnapshotRetriesTemporaryAbsence(t *testing.T) {
	t.Parallel()

	scope := &namespaceScope{name: "default", owners: &Owners{}}
	for name, absent := range map[string]error{
		"NotExist":     os.ErrNotExist,
		"OwnNamespace": scope.lookupError("replace-test", Owner{Namespace: "default"}, false),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			attempts := 0
			source := &dagFileSource{
				dir: t.TempDir(),
				load: func(context.Context, string) (*ir.DAG, error) {
					attempts++
					if attempts == 1 {
						return nil, fmt.Errorf("open dag.yaml: %w", absent)
					}
					return &ir.DAG{Name: "replace-test"}, nil
				},
			}

			snapshot, err := source.snapshot(context.Background(), "replace-test.yaml")

			require.NoError(t, err)
			assert.True(t, snapshot.exists)
			assert.Equal(t, "replace-test", snapshot.dag.Name)
			assert.Equal(t, 2, attempts)
		})
	}
}

// A file that does not load until its workspace label is settled, or that
// another namespace owns, as one that runs in place as its, is left out at
// once, without the retries that wait for a missing file.
func TestDAGFileSourceSnapshotSkipsUnsettled(t *testing.T) {
	t.Parallel()

	scope := &namespaceScope{name: "default", owners: &Owners{}}
	for name, loadErr := range map[string]error{
		"Unsettled":      unsettledLoadError("typo", "workspace=nowhere"),
		"OtherNamespace": scope.lookupError("typo", Owner{Namespace: "billing"}, false),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			attempts := 0
			source := &dagFileSource{
				dir: t.TempDir(),
				load: func(context.Context, string) (*ir.DAG, error) {
					attempts++
					return nil, fmt.Errorf("locate: %w", loadErr)
				},
			}

			snapshot, err := source.snapshot(context.Background(), "typo.yaml")

			require.NoError(t, err)
			assert.False(t, snapshot.exists)
			assert.True(t, snapshot.blocked)
			assert.Equal(t, 1, attempts)
		})
	}
}

// TestDAGFileSourceSnapshotReturnsNonAbsenceError verifies parse/load errors are not treated as deletion.
func TestDAGFileSourceSnapshotReturnsNonAbsenceError(t *testing.T) {
	t.Parallel()

	loadErr := errors.New("invalid dag")
	source := &dagFileSource{
		dir: t.TempDir(),
		load: func(context.Context, string) (*ir.DAG, error) {
			return nil, loadErr
		},
	}

	snapshot, err := source.snapshot(context.Background(), "invalid.yaml")

	require.ErrorIs(t, err, loadErr)
	assert.False(t, snapshot.exists)
}

// TestDAGFileSourceSnapshotHonorsContextCancellation verifies retry waits stop on cancellation.
func TestDAGFileSourceSnapshotHonorsContextCancellation(t *testing.T) {
	t.Parallel()

	attempts := 0
	source := &dagFileSource{
		dir: t.TempDir(),
		load: func(context.Context, string) (*ir.DAG, error) {
			attempts++
			return nil, os.ErrNotExist
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	snapshot, err := source.snapshot(ctx, "missing.yaml")

	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, snapshot.exists)
	assert.Equal(t, 1, attempts)
}
