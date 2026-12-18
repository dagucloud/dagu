// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A disabled DAG counts as suspended, so every guard of the scheduler holds
// it back.
func TestIsSuspendedDAGDisabled(t *testing.T) {
	t.Parallel()

	notSuspended := func(context.Context, string) (bool, error) { return false, nil }
	for _, disabled := range []bool{false, true} {
		suspended, err := isSuspendedDAG(t.Context(), notSuspended, &ir.DAG{Name: "dag", Disabled: disabled}, "")
		require.NoError(t, err)
		assert.Equal(t, disabled, suspended)
	}
}

// A run's DAG is disabled as its current definition says, which the run's
// definition ID finds whatever the DAG is named. The snapshot saved with the
// run decides only once that definition is gone.
func TestDisabledChecker(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for file, content := range map[string]string{
		"off.yaml": "name: renamed\ndisabled: true\nsteps:\n  - run: echo hi\n",
		"on.yaml":  "name: on\nsteps:\n  - run: echo hi\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600))
	}
	isDisabled := newDisabledChecker(testutil.NewFileDAGRepository(dir))
	enabled, disabled := &ir.DAG{Name: "snapshot"}, &ir.DAG{Name: "snapshot", Disabled: true}

	for _, tc := range []struct {
		name         string
		definitionID string
		snapshot     *ir.DAG
		want         bool
	}{
		{name: "CurrentDisabled", definitionID: "off", snapshot: enabled, want: true},
		{name: "CurrentEnabled", definitionID: "on", snapshot: disabled},
		{name: "GoneSnapshotDisabled", definitionID: "gone", snapshot: disabled, want: true},
		{name: "GoneSnapshotEnabled", definitionID: "gone", snapshot: enabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := &ir.DAGRunStatus{Name: "snapshot", DefinitionID: tc.definitionID}
			assert.Equal(t, tc.want, isDisabled(t.Context(), status, tc.snapshot))
		})
	}
}
