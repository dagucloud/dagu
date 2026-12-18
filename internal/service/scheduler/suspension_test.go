// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A disabled DAG counts as suspended, so every guard of the scheduler holds
// it back.
func TestIsSuspendedDAGDisabled(t *testing.T) {
	t.Parallel()

	notSuspended := func(context.Context, string) (bool, error) { return false, nil }
	for _, disabled := range []bool{false, true} {
		suspended, err := isSuspendedDAG(t.Context(), notSuspended, nil, &ir.DAG{Name: "dag", Disabled: disabled}, "")
		require.NoError(t, err)
		assert.Equal(t, disabled, suspended)
	}
}
