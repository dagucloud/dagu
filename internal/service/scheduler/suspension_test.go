// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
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

// A run's DAG is disabled as the current definition in the file the run came
// from says, with the base configs the checker is given. A local DAG that a
// dag.enqueue step queued reads its own document of that file, which is never
// disabled by itself, even when a disabled DAG file goes by its name. The
// snapshot saved with the run decides when it records no file or the file is
// gone.
func TestDisabledChecker(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	off := write("off.yaml", "name: renamed\ndisabled: true\nsteps:\n  - run: echo hi\n")
	on := write("on.yaml", "steps:\n  - run: echo hi\n")
	parent := write("parent.yaml", "steps:\n  - run: echo hi\n---\nname: off\nsteps:\n  - run: echo local\n")
	parentOff := write("parent-off.yaml", "disabled: true\nsteps:\n  - run: echo hi\n---\nname: cleanup\nsteps:\n  - run: echo local\n")
	base := write("base.yaml", "disabled: true\n")
	gone := filepath.Join(dir, "gone.yaml")
	isDisabled := newDisabledChecker(nil)
	underDisabledBase := newDisabledChecker([]spec.LoadOption{spec.WithBaseConfig(base)})

	for _, tc := range []struct {
		name     string
		check    IsDisabledFunc
		snapshot *ir.DAG
		want     bool
	}{
		{name: "CurrentDisabled", check: isDisabled, snapshot: &ir.DAG{Name: "off", SourceFile: off}, want: true},
		{name: "CurrentEnabled", check: isDisabled, snapshot: &ir.DAG{Name: "on", SourceFile: on, Disabled: true}},
		{name: "BaseConfigDisabled", check: underDisabledBase, snapshot: &ir.DAG{Name: "on", SourceFile: on}, want: true},
		{name: "LocalDAGOfDisabledName", check: isDisabled, snapshot: &ir.DAG{Name: "off", SourceFile: parent}},
		{name: "LocalDAGOfDisabledFile", check: isDisabled, snapshot: &ir.DAG{Name: "cleanup", SourceFile: parentOff}},
		{name: "GoneSnapshotDisabled", check: isDisabled, snapshot: &ir.DAG{Name: "gone", SourceFile: gone, Disabled: true}, want: true},
		{name: "GoneSnapshotEnabled", check: isDisabled, snapshot: &ir.DAG{Name: "gone", SourceFile: gone}},
		{name: "NoFileSnapshotDisabled", check: isDisabled, snapshot: &ir.DAG{Name: "inline", Disabled: true}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.check(t.Context(), tc.snapshot))
		})
	}
}

// A suspension snapshot holds every DAG while an operator pauses the
// scheduler, but not during a wake hold, and otherwise answers from the
// suspend flags. A failed read of the pause yields no snapshot.
func TestNewSuspensionSnapshot(t *testing.T) {
	t.Parallel()

	flags := func(context.Context) (IsSuspendedFunc, error) {
		return func(_ context.Context, name string) (bool, error) { return name == "suspended", nil }, nil
	}
	pause := &memPauseStore{}
	snapshot := newSuspensionSnapshot(pause, flags)
	assertSuspended := func(want map[string]bool, msg string) {
		t.Helper()
		check, err := snapshot(t.Context())
		require.NoError(t, err)
		for name, suspended := range want {
			got, err := check(t.Context(), name)
			require.NoError(t, err)
			assert.Equal(t, suspended, got, "%s: %s", msg, name)
		}
	}

	assertSuspended(map[string]bool{"active": false, "suspended": true}, "flags decide")
	held, err := pause.SetHold(t.Context(), true, wakeHoldReason)
	require.NoError(t, err)
	require.True(t, held)
	assertSuspended(map[string]bool{"active": false, "suspended": true}, "a wake hold is no pause")
	require.NoError(t, pause.Set(t.Context(), true, "alice", "maintenance"))
	assertSuspended(map[string]bool{"active": true, "suspended": true}, "a pause holds every DAG")

	readErr := errors.New("pause read failed")
	_, err = newSuspensionSnapshot(stubPauseStore{err: readErr}, flags)(t.Context())
	assert.ErrorIs(t, err, readErr)
}
