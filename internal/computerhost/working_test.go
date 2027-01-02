// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package computerhost_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkingStoreKeepsAStepWhileItIsAtWork(t *testing.T) {
	t.Parallel()

	store := computerhost.NewWorkingStore(t.TempDir())
	_, err := store.Load("run-1", "post")
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, store.Save(computerhost.Working{DAGName: "invoices", DAGRunID: "run-1", StepName: "post", Apps: []string{"expense"}}))
	record, err := store.Load("run-1", "post")
	require.NoError(t, err)
	assert.Equal(t, []string{"expense"}, record.Apps)
	assert.Equal(t, os.Getpid(), record.OwnerPID)

	require.NoError(t, store.Delete("run-1", "post"))
	require.NoError(t, store.Delete("run-1", "post"), "deleting twice is not an error")
	_, err = store.Load("run-1", "post")
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestWorkingStoreIgnoresWhatACrashLeftBehind(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := computerhost.NewWorkingStore(dir)
	require.NoError(t, store.Save(computerhost.Working{DAGRunID: "run-1", StepName: "post", Apps: []string{"expense"}}))
	paths, err := filepath.Glob(filepath.Join(dir, "working", "*.json"))
	require.NoError(t, err)
	require.Len(t, paths, 1)
	record, err := store.Load("run-1", "post")
	require.NoError(t, err)
	if record.OwnerStartedAt == 0 {
		t.Skip("the host reports no start time of a process")
	}

	// Another process has the PID now.
	record.OwnerStartedAt -= 3_600_000
	data, err := json.Marshal(record)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(paths[0], data, 0o600))
	_, err = store.Load("run-1", "post")
	assert.ErrorIs(t, err, os.ErrNotExist)
}
