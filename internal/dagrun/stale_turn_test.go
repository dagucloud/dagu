// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

// An active turn of the same DAG-run is stale, whichever step left it. One
// of another DAG-run is stale only once its attempt no longer runs, and
// counts as running when nothing can tell.
func TestStaleTurn(t *testing.T) {
	t.Parallel()
	root := ir.NewDAGRunRef("deploy", "run-1")
	child := ir.NewDAGRunRef("review", "run-2")
	childTurn := dagrun.ActiveTurn{DAGRun: child, AttemptID: "attempt-2"}
	stale := func(liveness dagrun.AttemptLiveness, active dagrun.ActiveTurn) bool {
		t.Helper()
		stale, err := dagrun.StaleTurn(liveness, root, root)(t.Context(), active)
		require.NoError(t, err)
		return stale
	}

	require.True(t, stale(nil, dagrun.ActiveTurn{DAGRun: root, AttemptID: "attempt-1", Step: "plan"}))
	require.False(t, stale(nil, childTurn))
	require.False(t, stale(liveAttempts{"attempt-2": true}, childTurn))
	require.True(t, stale(liveAttempts{}, childTurn))
}

// liveAttempts reports the attempts it holds as running.
type liveAttempts map[string]bool

func (l liveAttempts) AttemptAlive(_ context.Context, _, _ ir.DAGRunRef, attemptID string) (bool, error) {
	return l[attemptID], nil
}
