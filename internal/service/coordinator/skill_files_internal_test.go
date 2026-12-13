// Copyright (C) 2026 Yota Hamada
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
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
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

// A full ledger refuses a new attempt and keeps the counts of those it has,
// until the lease of an attempt without an open transfer no longer
// authorizes it: then the coordinator forgets the attempt and takes a new
// one.
func TestSkillLedgerReclaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	now := time.Now().UTC().UnixMilli()
	for i := range maxSkillLedgers {
		key := fmt.Sprintf("attempt-%d", i)
		// attempt-0 has no lease; the others keep a fresh one.
		if i > 0 {
			require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{AttemptKey: key, AttemptID: key, WorkerID: "worker-1", ClaimedAt: now, LastHeartbeatAt: now}))
		}
	}
	h := NewHandler(HandlerConfig{DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute})
	for i := range maxSkillLedgers {
		release, err := h.skillTransfers.open(fmt.Sprintf("attempt-%d", i))
		require.NoError(t, err)
		require.True(t, h.skillTransfers.fetch(fmt.Sprintf("attempt-%d", i), skillFetch{step: "review", skill: "guide"}, 1))
		release()
	}
	_, err := h.skillTransfers.open("new")
	require.ErrorIs(t, err, errSkillLedgerFull)

	h.reclaimSkillLedger(ctx)
	release, err := h.skillTransfers.open("new")
	require.NoError(t, err, "the attempt without a lease is forgotten")
	release()
	assert.Len(t, h.skillTransfers.attempts, maxSkillLedgers)
	release, err = h.skillTransfers.open("attempt-1")
	require.NoError(t, err)
	defer release()
	assert.False(t, h.skillTransfers.fetch("attempt-1", skillFetch{step: "review", skill: "guide"}, 1), "an attempt with a fresh lease keeps its count")
}
