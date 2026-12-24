// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// An attempt has at most maxSkillStreamsPerAttempt transfers of skill files
// open at once; one that ends frees its place. Other attempts count apart.
func TestSkillTransfersOpen(t *testing.T) {
	t.Parallel()
	var transfers skillTransfers
	var releases []func()
	for range maxSkillStreamsPerAttempt {
		release, err := transfers.open("attempt-1")
		require.NoError(t, err)
		releases = append(releases, release)
	}
	_, err := transfers.open("attempt-1")
	assert.ErrorContains(t, err, "transfers of skill files open")
	release, err := transfers.open("attempt-2")
	require.NoError(t, err, "another attempt counts apart")
	release()

	releases[0]()
	release, err = transfers.open("attempt-1")
	require.NoError(t, err, "an ended transfer frees its place")
	release()
}

// A transfer whose checks panic is not left open, so the attempt can start
// as many as before.
func TestSkillTransferPanic(t *testing.T) {
	t.Parallel()
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	now := time.Now().UTC().UnixMilli()
	require.NoError(t, leases.Upsert(t.Context(), dispatch.DAGRunLease{
		AttemptKey: "key-1", AttemptID: "attempt-1", WorkerID: "worker-1", ClaimToken: "claim-1",
		DAGRun: ir.DAGRunRef{Name: "dag", ID: "run-1"}, ClaimedAt: now, LastHeartbeatAt: now,
	}))
	h := NewHandler(HandlerConfig{
		// It has no store, so the read of the attempt panics.
		DAGRunRepository: &persis.DAGRunRepository{},
		DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute, SkillsDir: t.TempDir(),
	})
	for range maxSkillStreamsPerAttempt {
		require.Panics(t, func() {
			_, _, _ = h.authorizeSkillFiles(t.Context(), &coordinatorv1.FetchSkillFilesRequest{
				WorkerId: "worker-1", AttemptKey: "key-1", AttemptId: "attempt-1", ClaimToken: "claim-1",
				DagName: "dag", StepName: "review", SkillName: "guide",
			})
		})
	}
	release, err := h.skillTransfers.open("key-1")
	require.NoError(t, err)
	release()
}

// A full ledger refuses a new attempt. A call then reads the leases of a
// few attempts without an open transfer and forgets those whose lease is
// gone, as the coordinator removes it when an attempt ends. An attempt with
// a lease keeps its counts, even a stale one, which a heartbeat can renew.
func TestSkillLedgerReclaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	now, stale := time.Now().UTC().UnixMilli(), time.Now().Add(-time.Hour).UTC().UnixMilli()
	for key, heartbeat := range map[string]int64{"fresh": now, "stale": stale} {
		require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{AttemptKey: key, AttemptID: key, WorkerID: "worker-1", ClaimedAt: heartbeat, LastHeartbeatAt: heartbeat}))
	}
	h := NewHandler(HandlerConfig{DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute})
	keys := []string{"fresh", "stale"}
	for i := range maxSkillLedgers - len(keys) {
		keys = append(keys, fmt.Sprintf("ended-%d", i))
	}
	for _, key := range keys {
		release, err := h.skillTransfers.open(key)
		require.NoError(t, err)
		for range maxSkillFetchesPerAttempt {
			require.True(t, h.skillTransfers.fetch(key, "guide"))
		}
		release()
	}
	_, err := h.skillTransfers.open("new")
	require.ErrorIs(t, err, errSkillLedgerFull)

	h.reclaimSkillLedger(ctx)
	assert.GreaterOrEqual(t, len(h.skillTransfers.attempts), maxSkillLedgers-maxSkillReclaimChecks, "one call reads a bounded number of leases")
	release, err := h.skillTransfers.open("new")
	require.NoError(t, err, "an attempt whose lease is gone is forgotten")
	release()
	for _, key := range []string{"fresh", "stale"} {
		release, err := h.skillTransfers.open(key)
		require.NoError(t, err)
		assert.False(t, h.skillTransfers.fetch(key, "guide"), "%s keeps its counts", key)
		release()
	}
}
