// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

// A process that stops while it writes the latest attempt pointer leaves the
// pointer's lock held. A new attempt of the DAG, such as the restart of the
// run whose process stopped, does not wait for that lock to go stale.
//
// Not parallel: it replaces the package's pointer write while a status write
// holds it.
func TestNewAttemptDoesNotWaitForAPointerWrite(t *testing.T) {
	th := setupTestRepository(t)
	dag := th.DAG("pointer-lock")
	ctx := context.Background()

	first, err := th.Repository.CreateAttempt(ctx, dag.DAG, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, first.Open(ctx))
	t.Cleanup(func() { _ = first.Close(ctx) })

	writing, release := make(chan struct{}), make(chan struct{})
	write := writeLatestAttemptPointer
	t.Cleanup(func() { writeLatestAttemptPointer = write })
	writeLatestAttemptPointer = func(path string, data []byte, perm os.FileMode) error {
		close(writing)
		<-release
		return write(path, data, perm)
	}

	statusWritten := make(chan error, 1)
	go func() { statusWritten <- first.Write(ctx, createTestStatus(ir.Running)) }()
	select {
	case <-writing:
	case <-time.After(5 * time.Second):
		t.Fatal("the status write wrote no pointer")
	}

	createCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err = th.Repository.CreateAttempt(createCtx, dag.DAG, time.Now(), "run-2", persis.DAGRunCreateAttemptOptions{})
	close(release)
	require.NoError(t, err, "a new attempt waits for no pointer write")
	require.NoError(t, <-statusWritten)
}
