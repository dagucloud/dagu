// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

func TestDAGRunLeaseStore_UpsertTouchListAndDelete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))

	claimedAt := time.Now().Add(-time.Minute).UTC()
	require.NoError(t, s.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "attempt-key-1",
		DAGRun:          ir.NewDAGRunRef("dag-a", "run-1"),
		Root:            ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:       "attempt-1",
		QueueName:       "queue-a",
		WorkerID:        "worker-1",
		ClaimedAt:       claimedAt.UnixMilli(),
		LastHeartbeatAt: claimedAt.UnixMilli(),
	}))
	require.NoError(t, s.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "attempt-key-2",
		DAGRun:          ir.NewDAGRunRef("dag-b", "run-2"),
		Root:            ir.NewDAGRunRef("dag-b", "run-2"),
		AttemptID:       "attempt-2",
		QueueName:       "queue-b",
		WorkerID:        "worker-2",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))

	leases, err := s.ListByQueue(ctx, "queue-a")
	require.NoError(t, err)
	require.Len(t, leases, 1)
	assert.Equal(t, "attempt-key-1", leases[0].AttemptKey)

	touchedAt := time.Now().UTC()
	require.NoError(t, s.Touch(ctx, "attempt-key-1", touchedAt))

	lease, err := s.Get(ctx, "attempt-key-1")
	require.NoError(t, err)
	assert.Equal(t, claimedAt.UnixMilli(), lease.ClaimedAt)
	assert.GreaterOrEqual(t, lease.LastHeartbeatAt, touchedAt.UnixMilli())

	require.NoError(t, s.Delete(ctx, "attempt-key-1"))
	_, err = s.Get(ctx, "attempt-key-1")
	assert.ErrorIs(t, err, dispatch.ErrDAGRunLeaseNotFound)
}

func TestDAGRunLeaseStore_PreservesBundleDigest(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))
	initial := dispatch.DAGRunLease{
		AttemptKey:            "attempt-key",
		WorkerID:              "worker-1",
		WorkspaceBundleDigest: "bundle-a",
	}
	require.NoError(t, s.Upsert(ctx, initial))

	heartbeat := initial
	heartbeat.WorkspaceBundleDigest = ""
	heartbeat.LastHeartbeatAt = time.Now().UTC().UnixMilli()
	require.NoError(t, s.Upsert(ctx, heartbeat))
	lease, err := s.Get(ctx, initial.AttemptKey)
	require.NoError(t, err)
	assert.Equal(t, initial.WorkspaceBundleDigest, lease.WorkspaceBundleDigest)

	conflict := initial
	conflict.WorkspaceBundleDigest = "bundle-b"
	require.ErrorIs(t, s.Upsert(ctx, conflict), dispatch.ErrDAGRunLeaseConflict)
}

// A lease keeps the certificate it was accepted with when a later write
// names none, as a refresh from a run's status does, and refuses another.
// A lease written without one, as an older coordinator writes it, keeps
// none when a retried acceptance names one. A reader that predates the
// field decodes the lease and ignores it.
func TestDAGRunLeaseStore_PreservesCertificateID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))
	initial := dispatch.DAGRunLease{AttemptKey: "attempt-key", WorkerID: "worker-1", CertificateID: "cert-a"}
	require.NoError(t, s.Upsert(ctx, initial))

	refresh := initial
	refresh.CertificateID = ""
	refresh.LastHeartbeatAt = time.Now().UTC().UnixMilli()
	require.NoError(t, s.Upsert(ctx, refresh))
	lease, err := s.Get(ctx, initial.AttemptKey)
	require.NoError(t, err)
	assert.Equal(t, "cert-a", lease.CertificateID)

	conflict := initial
	conflict.CertificateID = "cert-b"
	require.ErrorIs(t, s.Upsert(ctx, conflict), dispatch.ErrDAGRunLeaseConflict)

	unnamed := dispatch.DAGRunLease{AttemptKey: "attempt-key-2", WorkerID: "worker-1", ClaimToken: "claim-1"}
	require.NoError(t, s.Upsert(ctx, unnamed))
	unnamed.CertificateID = "cert-a"
	require.NoError(t, s.Upsert(ctx, unnamed))
	kept, err := s.Get(ctx, unnamed.AttemptKey)
	require.NoError(t, err)
	assert.Empty(t, kept.CertificateID)

	var older struct {
		AttemptKey string `json:"attemptKey"`
		WorkerID   string `json:"workerId"`
	}
	data, err := json.Marshal(lease)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &older))
	assert.Equal(t, initial.WorkerID, older.WorkerID)
}

// rewriteBeforeSwap writes the lease again without its certificate just
// before the first compare-and-swap, as an older coordinator that refreshes
// the lease does.
type rewriteBeforeSwap struct {
	persis.Collection
	rewrite func()
	done    bool
}

func (c *rewriteBeforeSwap) CompareAndSwap(ctx context.Context, id string, expected, next []byte) error {
	if !c.done {
		c.done = true
		c.rewrite()
	}
	return c.Collection.CompareAndSwap(ctx, id, expected, next)
}

// A stop request marks a lease only while it names the certificate, also
// when a write takes the certificate off the lease between the request's
// read and its write.
func TestDAGRunLeaseStore_RequestStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dag_run_leases")
	s := store.NewDAGRunLeaseStore(col)
	named := dispatch.DAGRunLease{AttemptKey: "named", WorkerID: "worker-1", CertificateID: "cert-a"}
	require.NoError(t, s.Upsert(ctx, named))
	require.NoError(t, s.Upsert(ctx, dispatch.DAGRunLease{AttemptKey: "unnamed", WorkerID: "worker-1"}))

	requested, err := s.RequestStop(ctx, "named", "cert-b")
	require.NoError(t, err)
	assert.False(t, requested, "another certificate")
	requested, err = s.RequestStop(ctx, "unnamed", "cert-a")
	require.NoError(t, err)
	assert.False(t, requested, "no certificate")
	requested, err = s.RequestStop(ctx, "missing", "cert-a")
	require.NoError(t, err)
	assert.False(t, requested, "no lease")
	requested, err = s.RequestStop(ctx, "named", "cert-a")
	require.NoError(t, err)
	assert.True(t, requested)
	lease, err := s.Get(ctx, "named")
	require.NoError(t, err)
	assert.True(t, lease.StopRequested)
	// Renewals keep the request: a touch, and a write of the lease without
	// it, as a heartbeat makes.
	require.NoError(t, s.Touch(ctx, "named", time.Now()))
	require.NoError(t, s.Upsert(ctx, named))
	lease, err = s.Get(ctx, "named")
	require.NoError(t, err)
	assert.True(t, lease.StopRequested, "a renewal keeps the stop request")

	raced := dispatch.DAGRunLease{AttemptKey: "raced", WorkerID: "worker-1", CertificateID: "cert-a"}
	require.NoError(t, s.Upsert(ctx, raced))
	rewriting := store.NewDAGRunLeaseStore(&rewriteBeforeSwap{Collection: col, rewrite: func() {
		unnamed := raced
		unnamed.CertificateID = ""
		require.NoError(t, s.Delete(ctx, raced.AttemptKey))
		require.NoError(t, s.Upsert(ctx, unnamed))
	}})
	requested, err = rewriting.RequestStop(ctx, "raced", "cert-a")
	require.NoError(t, err)
	assert.False(t, requested, "the lease lost its certificate before the mark was written")
	ended := store.NewDAGRunLeaseStore(&rewriteBeforeSwap{Collection: col, rewrite: func() {
		require.NoError(t, s.Delete(ctx, "ended"))
	}})
	require.NoError(t, s.Upsert(ctx, dispatch.DAGRunLease{AttemptKey: "ended", WorkerID: "worker-1", CertificateID: "cert-a"}))
	requested, err = ended.RequestStop(ctx, "ended", "cert-a")
	require.NoError(t, err, "a lease whose run ended before the mark needs none")
	assert.False(t, requested)
	lease, err = s.Get(ctx, "raced")
	require.NoError(t, err)
	assert.False(t, lease.StopRequested)
}

func TestDAGRunLeaseStore_PinsProfileName(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))
	lease := dispatch.DAGRunLease{AttemptKey: "attempt-key", WorkerID: "worker-1"}
	require.NoError(t, s.Upsert(ctx, lease))

	backfill := lease
	backfill.ProfileName = "prod"
	require.NoError(t, s.Upsert(ctx, backfill))
	require.NoError(t, s.Upsert(ctx, lease))

	persisted, err := s.Get(ctx, lease.AttemptKey)
	require.NoError(t, err)
	assert.Equal(t, "prod", persisted.ProfileName)

	conflict := lease
	conflict.ProfileName = "other"
	require.ErrorIs(t, s.Upsert(ctx, conflict), dispatch.ErrDAGRunLeaseConflict)
}

func TestDAGRunLeaseStore_ConcurrentTouchPreservesLatestHeartbeat(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))

	require.NoError(t, s.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "attempt-key-concurrent",
		DAGRun:          ir.NewDAGRunRef("dag-a", "run-1"),
		Root:            ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:       "attempt-1",
		QueueName:       "queue-a",
		WorkerID:        "worker-1",
		LastHeartbeatAt: time.Now().Add(-time.Minute).UTC().UnixMilli(),
	}))

	// Use distinct observedAt per goroutine so the assertion meaningfully
	// catches a regression where one Touch's write would clobber another's.
	base := time.Now().UTC().Truncate(time.Second)
	observed := []time.Time{base, base.Add(time.Second), base.Add(2 * time.Second)}

	var wg sync.WaitGroup
	errCh := make(chan error, len(observed))
	for _, ts := range observed {
		wg.Add(1)
		go func(observedAt time.Time) {
			defer wg.Done()
			errCh <- s.Touch(ctx, "attempt-key-concurrent", observedAt)
		}(ts)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	lease, err := s.Get(ctx, "attempt-key-concurrent")
	require.NoError(t, err)
	require.NotNil(t, lease)
	assert.Equal(t, observed[len(observed)-1].UnixMilli(), lease.LastHeartbeatAt)
}

func TestDAGRunLeaseStore_RejectsWorkerTransfer(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))

	initial := dispatch.DAGRunLease{
		AttemptKey:      "attempt-key-clobber",
		DAGRun:          ir.NewDAGRunRef("dag-a", "run-1"),
		Root:            ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:       "attempt-1",
		QueueName:       "queue-a",
		WorkerID:        "worker-old",
		ClaimedAt:       time.Now().Add(-time.Hour).UTC().UnixMilli(),
		LastHeartbeatAt: time.Now().Add(-time.Minute).UTC().UnixMilli(),
	}
	require.NoError(t, s.Upsert(ctx, initial))

	touchAt := time.Now().UTC().Truncate(time.Second)
	replacement := initial
	replacement.WorkerID = "worker-claim-update"
	replacement.LastHeartbeatAt = touchAt.UnixMilli()
	require.ErrorIs(t, s.Upsert(ctx, replacement), dispatch.ErrDAGRunLeaseConflict)
	require.NoError(t, s.Touch(ctx, "attempt-key-clobber", touchAt))

	lease, err := s.Get(ctx, "attempt-key-clobber")
	require.NoError(t, err)
	require.NotNil(t, lease)
	assert.Equal(t, initial.WorkerID, lease.WorkerID)
	assert.GreaterOrEqual(t, lease.LastHeartbeatAt, touchAt.UnixMilli())
	assert.Equal(t, initial.ClaimedAt, lease.ClaimedAt)
}

func TestDAGRunLeaseStore_SharedFileInstancesPreserveLeaseIdentity(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	dir := t.TempDir()
	first := store.NewDAGRunLeaseStore(file.NewCollection(dir))
	second := store.NewDAGRunLeaseStore(file.NewCollection(dir))
	initialHeartbeat := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	latestHeartbeat := initialHeartbeat.Add(30 * time.Second)
	lease := dispatch.DAGRunLease{
		AttemptKey:      "shared-attempt",
		DAGRun:          ir.NewDAGRunRef("dag-a", "run-1"),
		Root:            ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:       "attempt-1",
		QueueName:       "queue-a",
		WorkerID:        "worker-1",
		Owner:           dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "coordinator", Port: 50055},
		ClaimToken:      "claim-token",
		ClaimedAt:       initialHeartbeat.UnixMilli(),
		LastHeartbeatAt: initialHeartbeat.UnixMilli(),
	}
	require.NoError(t, first.Upsert(ctx, lease))

	start := make(chan struct{})
	errCh := make(chan error, 2)
	go func() {
		<-start
		errCh <- first.Touch(ctx, lease.AttemptKey, latestHeartbeat)
	}()
	go func() {
		<-start
		replacement := lease
		replacement.Owner = dispatch.CoordinatorEndpoint{ID: "coord-b", Host: "coordinator-b", Port: 50056}
		replacement.LastHeartbeatAt = initialHeartbeat.Add(10 * time.Second).UnixMilli()
		errCh <- second.Upsert(ctx, replacement)
	}()
	close(start)
	require.NoError(t, <-errCh)
	require.NoError(t, <-errCh)

	stored, err := second.Get(ctx, lease.AttemptKey)
	require.NoError(t, err)
	require.Equal(t, "worker-1", stored.WorkerID)
	require.Equal(t, "claim-token", stored.ClaimToken)
	require.Equal(t, "coord-a", stored.Owner.ID)
	require.Equal(t, "coordinator", stored.Owner.Host)
	require.Equal(t, 50055, stored.Owner.Port)
	require.Equal(t, latestHeartbeat.UnixMilli(), stored.LastHeartbeatAt)
}

func TestDAGRunLeaseStore_ListAllSurfacesCorruptRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	corruptPath := filepath.Join(dir, encodedKey("corrupt-lease")+".json")
	require.NoError(t, os.WriteFile(corruptPath, []byte("{"), 0o600))

	s := store.NewDAGRunLeaseStore(file.NewCollection(dir))
	_, err := s.ListAll(ctx)
	require.Error(t, err)
	assert.ErrorIs(t, err, persis.ErrCorrupt)
	assert.Contains(t, err.Error(), "corrupt")
	_, statErr := os.Stat(corruptPath)
	assert.NoError(t, statErr)
}

func TestDAGRunLeaseStore_UpsertReplacesCorruptRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, encodedKey("repair-lease")+".json")
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	s := store.NewDAGRunLeaseStore(file.NewCollection(dir))
	require.NoError(t, s.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      "repair-lease",
		DAGRun:          ir.NewDAGRunRef("dag-a", "run-1"),
		Root:            ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:       "attempt-1",
		QueueName:       "queue-a",
		WorkerID:        "worker-1",
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}))

	lease, err := s.Get(ctx, "repair-lease")
	require.NoError(t, err)
	require.NotNil(t, lease)
	assert.Equal(t, "queue-a", lease.QueueName)
}

func TestDAGRunLeaseStore_ListAllRemovesStaleCorruptRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, encodedKey("stale-corrupt-lease")+".json")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	old := time.Now().Add(-2 * time.Minute)
	require.NoError(t, os.Chtimes(path, old, old))

	s := store.NewDAGRunLeaseStore(
		file.NewCollection(dir),
		store.WithCorruptRecordGracePeriod(time.Minute),
	)
	leases, err := s.ListAll(ctx)
	require.NoError(t, err)
	assert.Empty(t, leases)

	_, err = os.Stat(path)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestActiveDistributedRunStore_UpsertListGetAndDelete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewActiveDistributedRunStore(testutil.NewMemoryBackend().Collection("active_runs"))

	require.NoError(t, s.Upsert(ctx, dispatch.ActiveDistributedRun{
		AttemptKey: "attempt-key-1",
		DAGRun:     ir.NewDAGRunRef("dag-a", "run-1"),
		Root:       ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:  "attempt-1",
		WorkerID:   "worker-1",
		Status:     ir.Running,
	}))
	require.NoError(t, s.Upsert(ctx, dispatch.ActiveDistributedRun{
		AttemptKey: "attempt-key-2",
		DAGRun:     ir.NewDAGRunRef("dag-b", "run-2"),
		Root:       ir.NewDAGRunRef("dag-b", "run-2"),
		AttemptID:  "attempt-2",
		WorkerID:   "worker-2",
		Status:     ir.NotStarted,
	}))

	record, err := s.Get(ctx, "attempt-key-1")
	require.NoError(t, err)
	require.NotNil(t, record)
	assert.Equal(t, "attempt-1", record.AttemptID)
	assert.Equal(t, "worker-1", record.WorkerID)
	assert.NotZero(t, record.UpdatedAt)

	records, err := s.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, records, 2)

	require.NoError(t, s.Delete(ctx, "attempt-key-1"))
	_, err = s.Get(ctx, "attempt-key-1")
	assert.ErrorIs(t, err, dispatch.ErrActiveRunNotFound)
}

func TestActiveDistributedRunStore_UpsertRefreshesUpdatedAt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewActiveDistributedRunStore(testutil.NewMemoryBackend().Collection("active_runs"))

	staleUpdatedAt := time.Now().Add(-time.Hour).UTC().UnixMilli()
	require.NoError(t, s.Upsert(ctx, dispatch.ActiveDistributedRun{
		AttemptKey: "attempt-key-refresh",
		DAGRun:     ir.NewDAGRunRef("dag-a", "run-1"),
		Root:       ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:  "attempt-1",
		WorkerID:   "worker-1",
		Status:     ir.Running,
		UpdatedAt:  staleUpdatedAt,
	}))

	record, err := s.Get(ctx, "attempt-key-refresh")
	require.NoError(t, err)
	require.NotNil(t, record)
	assert.Greater(t, record.UpdatedAt, staleUpdatedAt)
}

// TestActiveDistributedRunStore_ConcurrentUpsertSerializes spawns five
// goroutines all upserting the same attempt key with distinct WorkerIDs.
// After all complete, exactly one WorkerID survives — no data loss, no
// orphan partial state.
func TestActiveDistributedRunStore_ConcurrentUpsertSerializes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewActiveDistributedRunStore(testutil.NewMemoryBackend().Collection("active_runs"))

	base := dispatch.ActiveDistributedRun{
		AttemptKey: "attempt-key-active-concurrent",
		DAGRun:     ir.NewDAGRunRef("dag-a", "run-1"),
		Root:       ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:  "attempt-1",
		Status:     ir.Running,
	}

	const writers = 5
	workers := make([]string, writers)
	for i := range writers {
		workers[i] = "worker-" + string(rune('0'+i))
	}

	var wg sync.WaitGroup
	errCh := make(chan error, writers)
	for _, w := range workers {
		wg.Add(1)
		go func(worker string) {
			defer wg.Done()
			r := base
			r.WorkerID = worker
			errCh <- s.Upsert(ctx, r)
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	rec, err := s.Get(ctx, "attempt-key-active-concurrent")
	require.NoError(t, err)
	require.NotNil(t, rec)
	assert.Contains(t, workers, rec.WorkerID, "final WorkerID must be one of the concurrent writers")
}

func TestActiveDistributedRunStore_ListAllSkipsCorruptRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	s := store.NewActiveDistributedRunStore(file.NewCollection(dir))
	require.NoError(t, s.Upsert(ctx, dispatch.ActiveDistributedRun{
		AttemptKey: "attempt-key-1",
		DAGRun:     ir.NewDAGRunRef("dag-a", "run-1"),
		Root:       ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:  "attempt-1",
		WorkerID:   "worker-1",
		Status:     ir.Running,
	}))
	corruptPath := filepath.Join(dir, encodedKey("corrupt-active")+".json")
	require.NoError(t, os.WriteFile(corruptPath, []byte("{"), 0o600))

	records, err := s.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, records, 1)
	assert.Equal(t, "attempt-key-1", records[0].AttemptKey)
	_, statErr := os.Stat(corruptPath)
	assert.NoError(t, statErr)
}

func TestActiveDistributedRunStore_UpsertReplacesCorruptRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, encodedKey("repair-active")+".json")
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	s := store.NewActiveDistributedRunStore(file.NewCollection(dir))
	require.NoError(t, s.Upsert(ctx, dispatch.ActiveDistributedRun{
		AttemptKey: "repair-active",
		DAGRun:     ir.NewDAGRunRef("dag-a", "run-1"),
		Root:       ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:  "attempt-1",
		WorkerID:   "worker-1",
		Status:     ir.Running,
	}))

	record, err := s.Get(ctx, "repair-active")
	require.NoError(t, err)
	require.NotNil(t, record)
	assert.Equal(t, "worker-1", record.WorkerID)
}

func TestActiveDistributedRunStore_ListAllRemovesStaleCorruptRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, encodedKey("stale-corrupt-active")+".json")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	old := time.Now().Add(-2 * time.Minute)
	require.NoError(t, os.Chtimes(path, old, old))

	s := store.NewActiveDistributedRunStore(
		file.NewCollection(dir),
		store.WithCorruptRecordGracePeriod(time.Minute),
	)
	records, err := s.ListAll(ctx)
	require.NoError(t, err)
	assert.Empty(t, records)

	_, err = os.Stat(path)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// markBeforeExpiry marks the claim leasing through another store right
// before the first compare-and-swap, as an acceptance on another
// coordinator that begins its lease write after the expiry read the claim.
type markBeforeExpiry struct {
	persis.Collection
	mark  func()
	armed atomic.Bool
}

func (c *markBeforeExpiry) CompareAndSwap(ctx context.Context, id string, expected, next []byte) error {
	if c.armed.CompareAndSwap(true, false) {
		c.mark()
	}
	return c.Collection.CompareAndSwap(ctx, id, expected, next)
}

// afterRequeue runs hook once, right after the first pending record is
// written.
type afterRequeue struct {
	persis.Collection
	hook  func()
	armed atomic.Bool
	// failCreate fails the first creation of a pending record once set,
	// as when a coordinator stops before it.
	failCreate atomic.Bool
}

func (c *afterRequeue) Create(ctx context.Context, rec *persis.Record) error {
	if strings.HasPrefix(rec.ID, "pending/") && c.failCreate.CompareAndSwap(true, false) {
		return errors.New("stopped")
	}
	err := c.Collection.Create(ctx, rec)
	c.requeued(rec, err)
	return err
}

func (c *afterRequeue) Put(ctx context.Context, rec *persis.Record) error {
	err := c.Collection.Put(ctx, rec)
	c.requeued(rec, err)
	return err
}

func (c *afterRequeue) requeued(rec *persis.Record, err error) {
	if err == nil && strings.HasPrefix(rec.ID, "pending/") && c.armed.CompareAndSwap(true, false) {
		c.hook()
	}
}

// expiringStore returns a dispatch store with a short claim timeout over
// col, and a task of run-a that worker-1 claimed through it.
func expiringStore(t *testing.T, col persis.Collection) (*store.DispatchTaskStore, *dispatch.ClaimedDispatchTask) {
	t.Helper()
	ctx := t.Context()
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))
	active := store.NewActiveDistributedRunStore(testutil.NewMemoryBackend().Collection("active_runs"))
	s := store.NewDispatchTaskStore(col, store.WithDispatchAdmissionLiveness(leases, active), store.WithDispatchReservationTTL(50*time.Millisecond))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "attempt-key-a"}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1", PollerID: "poller-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	return s, claimed
}

// A claim expires, and the moment its task is queued again, another
// coordinator takes the task for worker-2 while a late acceptance of the
// expired claim tries to mark it. The acceptance finds the claim gone, so
// only worker-2 runs the task (Spec 108 §Removal).
func TestDispatchTaskStore_ExpiryDecidedBeforeRequeue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	col := &afterRequeue{Collection: base}
	s, claimed := expiringStore(t, col)
	other := store.NewDispatchTaskStore(base)
	var taken *dispatch.ClaimedDispatchTask
	col.hook = func() {
		var err error
		taken, err = other.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2", PollerID: "poller-2"})
		require.NoError(t, err)
		assert.ErrorIs(t, other.MarkClaimLeasing(ctx, claimed.ClaimToken), dispatch.ErrDispatchTaskNotFound)
	}
	col.armed.Store(true)
	time.Sleep(100 * time.Millisecond)

	_, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-3", PollerID: "poller-3"})
	require.NoError(t, err)
	require.NotNil(t, taken, "the queued task was claimable")
	assert.Equal(t, "run-a", taken.Task.DAGRunID)
	_, err = s.GetClaim(ctx, claimed.ClaimToken)
	assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)
	claims, err := base.List(ctx, persis.ListQuery{Prefix: "claims/"})
	require.NoError(t, err)
	assert.Len(t, claims.Records, 1)
}

// A claim's expiry records its decision and stops before it queues the
// task again. A later pass queues the task, so it is not lost (Spec 108
// §Removal).
func TestDispatchTaskStore_ExpiryFinishedAfterStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	col := &afterRequeue{Collection: testutil.NewMemoryBackend().Collection("dispatch_tasks")}
	s, claimed := expiringStore(t, col)
	col.failCreate.Store(true)
	time.Sleep(100 * time.Millisecond)
	_, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2", PollerID: "poller-2"})
	require.Error(t, err)

	again, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2", PollerID: "poller-2"})
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.Equal(t, "run-a", again.Task.DAGRunID)
	_, err = s.GetClaim(ctx, claimed.ClaimToken)
	assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)
}

// failingLeaseGet fails every lease read of one attempt.
type failingLeaseGet struct {
	dispatch.DAGRunLeaseStore
	attemptKey string
}

func (s failingLeaseGet) Get(ctx context.Context, attemptKey string) (*dispatch.DAGRunLease, error) {
	if attemptKey == s.attemptKey {
		return nil, errors.New("unreadable lease")
	}
	return s.DAGRunLeaseStore.Get(ctx, attemptKey)
}

// A claim's expiry read the claim before an acceptance marked it leasing.
// The expiry writes its decision from that read's version, so it fails,
// and another worker does not get the task (Spec 108 §Removal).
func TestDispatchTaskStore_LeasingClaimNotRequeued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))
	active := store.NewActiveDistributedRunStore(testutil.NewMemoryBackend().Collection("active_runs"))
	marker := store.NewDispatchTaskStore(base, store.WithDispatchAdmissionLiveness(leases, active))
	var token string
	col := &markBeforeExpiry{Collection: base, mark: func() { require.NoError(t, marker.MarkClaimLeasing(ctx, token)) }}
	s := store.NewDispatchTaskStore(col, store.WithDispatchAdmissionLiveness(leases, active), store.WithDispatchReservationTTL(50*time.Millisecond))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "attempt-key-a"}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1", PollerID: "poller-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	token = claimed.ClaimToken
	col.armed.Store(true)
	time.Sleep(100 * time.Millisecond)

	again, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2", PollerID: "poller-2"})
	require.NoError(t, err)
	assert.Nil(t, again, "the leasing claim keeps its task")
	_, err = s.GetClaim(ctx, token)
	assert.NoError(t, err)
}

// An expired leasing claim whose lease cannot be read waits for a later
// pass, and another task is still claimed.
func TestDispatchTaskStore_UnreadableLeaseKeepsOnlyItsClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("dag_run_leases"))
	active := store.NewActiveDistributedRunStore(testutil.NewMemoryBackend().Collection("active_runs"))
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"),
		store.WithDispatchAdmissionLiveness(failingLeaseGet{DAGRunLeaseStore: leases, attemptKey: "attempt-key-a"}, active),
		store.WithDispatchReservationTTL(50*time.Millisecond))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "attempt-key-a"}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1", PollerID: "poller-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.NoError(t, s.MarkClaimLeasing(ctx, claimed.ClaimToken))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{DAGRunID: "run-b", Target: "dag-b", AttemptID: "attempt-b", AttemptKey: "attempt-key-b"}))
	time.Sleep(100 * time.Millisecond)

	other, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2", PollerID: "poller-2"})
	require.NoError(t, err)
	require.NotNil(t, other)
	assert.Equal(t, "run-b", other.Task.DAGRunID)
	_, err = s.GetClaim(ctx, claimed.ClaimToken)
	assert.NoError(t, err, "the claim waits for its lease to be readable")
}

func TestDispatchTaskStore_ClaimRecycleAndSelectorFiltering(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	claimTimeout := 50 * time.Millisecond
	s := store.NewDispatchTaskStore(col, store.WithDispatchReservationTTL(claimTimeout))

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-a",
		Target:         "dag-a",
		AttemptID:      "attempt-a",
		AttemptKey:     "attempt-key-a",
		WorkerSelector: map[string]string{"type": "gpu"},
	}))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:            "run-b",
		Target:              "dag-b",
		AttemptID:           "attempt-b",
		AttemptKey:          "attempt-key-b",
		WorkerSelector:      map[string]string{"type": "cpu"},
		BypassPreconditions: true,
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		PollerID: "poller-1",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-b", claimed.Task.DAGRunID)
	assert.True(t, claimed.Task.BypassPreconditions)
	assert.Equal(t, "coord-a", claimed.Task.Owner.ID)
	assert.NotEmpty(t, claimed.Task.ClaimToken)

	secondClaim, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-2",
		PollerID: "poller-2",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-b"},
	})
	require.NoError(t, err)
	assert.Nil(t, secondClaim)

	gpuClaim, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-3",
		PollerID: "poller-3",
		Labels:   map[string]string{"type": "gpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-c"},
	})
	require.NoError(t, err)
	require.NotNil(t, gpuClaim)
	assert.Equal(t, "run-a", gpuClaim.Task.DAGRunID)
	assert.False(t, gpuClaim.Task.BypassPreconditions)

	var reclaimed *dispatch.ClaimedDispatchTask
	var reclaimErr error
	require.Eventually(t, func() bool {
		reclaimed, reclaimErr = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-2",
			PollerID: "poller-2",
			Labels:   map[string]string{"type": "cpu"},
			Owner:    dispatch.CoordinatorEndpoint{ID: "coord-b"},
		})
		return reclaimErr == nil && reclaimed != nil
	}, 500*time.Millisecond, 10*time.Millisecond)
	require.NoError(t, reclaimErr)
	require.NotNil(t, reclaimed)
	assert.Equal(t, "run-b", reclaimed.Task.DAGRunID)
	assert.True(t, reclaimed.Task.BypassPreconditions)
	assert.Equal(t, "coord-b", reclaimed.Task.Owner.ID)

	_, err = s.GetClaim(ctx, claimed.ClaimToken)
	assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)
}

func TestDispatchTaskStore_ClaimsTaskOnlyOnTargetWorker(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "key-a",
		TargetWorkerID: "worker-a",
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-b", PollerID: "poller-b"})
	require.NoError(t, err)
	assert.Nil(t, claimed)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-a", claimed.Task.DAGRunID)
}

// A task whose DAG uses connections waits for a worker that runs each of
// its connection consumers, even after the same worker polled running
// fewer.
func TestDispatchTaskStore_ClaimsConnectionTaskOnlyWithTokens(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "key-a",
		NeedsConnectionTokens: true,
		ConnectionConsumers:   []string{spec.ConnectionConsumerHTTP, spec.ConnectionConsumerMCP},
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a"})
	require.NoError(t, err)
	assert.Nil(t, claimed)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-a", PollerID: "poller-b",
		ConnectionConsumers: []string{spec.ConnectionConsumerMCP, spec.ConnectionConsumerSecret},
	})
	require.NoError(t, err)
	assert.Nil(t, claimed)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-a", PollerID: "poller-c", ConnectionConsumers: spec.SupportedConnectionConsumers(),
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-a", claimed.Task.DAGRunID)
}

// A task that an older coordinator wrote declares connections without
// naming its consumers, and goes to a worker that runs any.
func TestDispatchTaskStore_ClaimsUnnamedConnectionTask(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "key-a",
		NeedsConnectionTokens: true,
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a"})
	require.NoError(t, err)
	assert.Nil(t, claimed)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-a", PollerID: "poller-b", ConnectionConsumers: []string{spec.ConnectionConsumerMCP},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-a", claimed.Task.DAGRunID)
}

// A task that needs a sandbox waits for a worker with a sandbox mode, even
// after the same worker polled without one, as an older worker does; the
// modes user and off both count. A task that needs none goes to a worker
// without a mode.
func TestDispatchTaskStore_ClaimsSandboxTaskOnlyWithMode(t *testing.T) {
	t.Parallel()

	for _, mode := range []config.SandboxMode{config.SandboxModeUser, config.SandboxModeOff} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
			require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
				DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "key-a",
				NeedsSandbox: new(true),
			}))

			claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a"})
			require.NoError(t, err)
			assert.Nil(t, claimed)

			claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
				WorkerID: "worker-a", PollerID: "poller-b", SandboxMode: string(mode),
			})
			require.NoError(t, err)
			require.NotNil(t, claimed)
			assert.Equal(t, "run-a", claimed.Task.DAGRunID)
		})
	}

	t.Run("no need", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
		require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "key-a",
			NeedsSandbox: new(false),
		}))

		claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a"})
		require.NoError(t, err)
		require.NotNil(t, claimed)
		assert.Equal(t, "run-a", claimed.Task.DAGRunID)
	})
}

// A task that an older coordinator wrote carries no sandbox need. The store
// reads it from the task's definition, so an untrusted run still waits for a
// worker with a mode and a trusted one does not. Without a reader the task
// counts as needing a sandbox.
func TestDispatchTaskStore_ReadsSandboxNeedOfOlderTask(t *testing.T) {
	t.Parallel()

	const untrusted = "steps:\n  - name: verify\n    untrusted: true\n    run: make test\n"
	const trusted = "steps:\n  - name: build\n    run: make\n"
	reader := store.WithTaskSandboxNeed(func(task *dispatch.DispatchTask) bool {
		return strings.Contains(task.Definition, "untrusted: true")
	})
	for _, tc := range []struct {
		name       string
		definition string
		opts       []store.DispatchTaskStoreOption
		claimed    bool
	}{
		{"untrusted", untrusted, []store.DispatchTaskStoreOption{reader}, false},
		{"trusted", trusted, []store.DispatchTaskStoreOption{reader}, true},
		{"no reader", trusted, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"), tc.opts...)
			require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
				DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "key-a",
				Definition: tc.definition,
			}))

			claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a"})
			require.NoError(t, err)
			assert.Equal(t, tc.claimed, claimed != nil)

			claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
				WorkerID: "worker-b", PollerID: "poller-b", SandboxMode: string(config.SandboxModeUser),
			})
			require.NoError(t, err)
			assert.Equal(t, !tc.claimed, claimed != nil, "a worker with a mode takes what the other left")
		})
	}
}

func TestDispatchTaskStore_ClaimsLegacyProtoJSONTaskRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	s := store.NewDispatchTaskStore(file.NewCollection(dir))

	statusData, err := json.Marshal(ir.DAGRunStatus{
		Name:     "dag-legacy",
		DAGRunID: "run-legacy",
		Status:   ir.Running,
	})
	require.NoError(t, err)

	fileName := "task_00000000000000000001_legacy.json"
	writeJSONFile(t, filepath.Join(dir, "pending", fileName), map[string]any{
		"version":      1,
		"taskFileName": fileName,
		"enqueuedAt":   time.Now().UTC().UnixMilli(),
		"task": map[string]any{
			"root_dag_run_name":             "root-dag",
			"root_dag_run_id":               "root-run",
			"parent_dag_run_name":           "parent-dag",
			"parent_dag_run_id":             "parent-run",
			"operation":                     int32(dispatch.DispatchOperationRetry),
			"dag_run_id":                    "run-legacy",
			"target":                        "dag-legacy",
			"definition":                    "steps:\n  - run: echo legacy\n",
			"worker_id":                     "worker-old",
			"attempt_id":                    "attempt-legacy",
			"attempt_key":                   "attempt-key-legacy",
			"step":                          "step-a",
			"params":                        "PARAM=value",
			"queue_name":                    "queue-legacy",
			"base_config":                   "env:\n  - BASE=1\n",
			"labels":                        "team=ops",
			"schedule_time":                 "2026-05-31T00:00:00Z",
			"source_file":                   "/dags/legacy.yaml",
			"worker_selector":               map[string]string{"type": "gpu"},
			"external_step_retry":           true,
			"workspace_bundle_digest":       "sha256:legacy",
			"workspace_bundle_size":         42,
			"workspace_bundle_dag_path":     "legacy.yaml",
			"workspace_bundle_original_ref": "main",
			"workspace_bundle_resolved_ref": "abc123",
			"owner_coordinator_id":          "coord-old",
			"owner_coordinator_host":        "old.example.test",
			"owner_coordinator_port":        int32(8090),
			"claim_token":                   "claim-old",
			"previous_status":               map[string]any{"json_data": string(statusData)},
		},
	})

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		PollerID: "poller-1",
		Labels:   map[string]string{"type": "gpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-new", Host: "new.example.test", Port: 9090},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.NotNil(t, claimed.Task)

	assert.Equal(t, "root-dag", claimed.Task.RootDAGRunName)
	assert.Equal(t, "root-run", claimed.Task.RootDAGRunID)
	assert.Equal(t, "parent-dag", claimed.Task.ParentDAGRunName)
	assert.Equal(t, "parent-run", claimed.Task.ParentDAGRunID)
	assert.Equal(t, dispatch.DispatchOperationRetry, claimed.Task.Operation)
	assert.Equal(t, "run-legacy", claimed.Task.DAGRunID)
	assert.Equal(t, "dag-legacy", claimed.Task.Target)
	assert.Equal(t, "attempt-legacy", claimed.Task.AttemptID)
	assert.Equal(t, "attempt-key-legacy", claimed.Task.AttemptKey)
	assert.Equal(t, "step-a", claimed.Task.Step)
	assert.Equal(t, "PARAM=value", claimed.Task.Params)
	assert.Equal(t, "queue-legacy", claimed.Task.QueueName)
	assert.Equal(t, "team=ops", claimed.Task.Labels)
	assert.Equal(t, map[string]string{"type": "gpu"}, claimed.Task.WorkerSelector)
	assert.Equal(t, "sha256:legacy", claimed.Task.WorkspaceBundleDigest)
	assert.Equal(t, int64(42), claimed.Task.WorkspaceBundleSize)
	assert.Equal(t, "legacy.yaml", claimed.Task.WorkspaceBundleDAGPath)
	assert.Equal(t, "main", claimed.Task.WorkspaceBundleOriginalRef)
	assert.Equal(t, "abc123", claimed.Task.WorkspaceBundleResolvedRef)
	assert.Equal(t, dispatch.CoordinatorEndpoint{ID: "coord-new", Host: "new.example.test", Port: 9090}, claimed.Task.Owner)
	assert.NotEmpty(t, claimed.Task.ClaimToken)
	require.NotNil(t, claimed.Task.PreviousStatus)
	assert.Equal(t, "dag-legacy", claimed.Task.PreviousStatus.Name)
	assert.Equal(t, "run-legacy", claimed.Task.PreviousStatus.DAGRunID)
	assert.Equal(t, ir.Running, claimed.Task.PreviousStatus.Status)
}

func TestDispatchTaskStore_ReleaseClaimReturnsTaskToPending(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-release",
		Target:         "dag-release",
		AttemptID:      "attempt-release",
		AttemptKey:     "attempt-key-release",
		WorkerSelector: map[string]string{"type": "cpu"},
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		PollerID: "poller-1",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.NotEmpty(t, claimed.ClaimToken)

	require.NoError(t, s.ReleaseClaim(ctx, claimed.ClaimToken))

	_, err = s.GetClaim(ctx, claimed.ClaimToken)
	assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)

	reclaimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-2",
		PollerID: "poller-2",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-b"},
	})
	require.NoError(t, err)
	require.NotNil(t, reclaimed)
	assert.Equal(t, "run-release", reclaimed.Task.DAGRunID)
	assert.Equal(t, "coord-b", reclaimed.Task.Owner.ID)
	assert.NotEqual(t, claimed.ClaimToken, reclaimed.ClaimToken)
}

func TestDispatchTaskStore_ListBundleDigests(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:              "run-pending",
		Target:                "pending",
		WorkerSelector:        map[string]string{"state": "pending"},
		WorkspaceBundleDigest: "bundle-pending",
	}))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:              "run-claimed",
		Target:                "claimed",
		WorkerSelector:        map[string]string{"state": "claimed"},
		WorkspaceBundleDigest: "bundle-claimed",
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		Labels:   map[string]string{"state": "claimed"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	digests, err := s.ListBundleDigests(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"bundle-claimed", "bundle-pending"}, digests)

	require.NoError(t, s.ReleaseClaim(ctx, claimed.ClaimToken))
	digests, err = s.ListBundleDigests(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"bundle-claimed", "bundle-pending"}, digests)
}

func TestDispatchTaskStore_ListBundleDigestsDuringTransitions(t *testing.T) {
	ctx := t.Context()
	baseCol := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	var transitionMu sync.Mutex
	transitionAttempted := make(chan struct{}, 1)
	transitionLock := func(ctx context.Context, fn func(context.Context) error) error {
		select {
		case transitionAttempted <- struct{}{}:
		default:
		}
		transitionMu.Lock()
		defer transitionMu.Unlock()
		return fn(ctx)
	}
	writer := store.NewDispatchTaskStore(baseCol, store.WithDispatchTransitionLock(transitionLock))
	require.NoError(t, writer.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:              "run-transitioning",
		Target:                "task",
		WorkspaceBundleDigest: "bundle-transitioning",
	}))
	claimed, err := writer.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	select {
	case <-transitionAttempted:
	default:
	}

	var released atomic.Bool
	releaseDone := make(chan error, 1)
	col := &transitioningListCollection{
		Collection: baseCol,
		afterFirstPending: func() {
			go func() {
				releaseDone <- writer.ReleaseClaim(ctx, claimed.ClaimToken)
			}()
			select {
			case err := <-releaseDone:
				require.NoError(t, err)
				released.Store(true)
			case <-transitionAttempted:
			}
		},
		afterClaims: func() {
			if !released.Load() {
				return
			}
			reclaimed, err := writer.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1"})
			require.NoError(t, err)
			require.NotNil(t, reclaimed)
		},
	}
	reader := store.NewDispatchTaskStore(col)

	var digests []string
	transitionMu.Lock()
	digests, err = reader.ListBundleDigests(ctx)
	transitionMu.Unlock()
	require.NoError(t, err)
	assert.Equal(t, []string{"bundle-transitioning"}, digests)
	if !released.Load() {
		require.NoError(t, <-releaseDone)
	}
}

// pauseAfterClaimRead pauses right after the first read of a claim record
// until release closes.
type pauseAfterClaimRead struct {
	persis.Collection
	reads   atomic.Int32
	reached chan struct{}
	release chan struct{}
}

func (c *pauseAfterClaimRead) Get(ctx context.Context, id string) (*persis.Record, error) {
	rec, err := c.Collection.Get(ctx, id)
	if strings.HasPrefix(id, "claims/") && c.reads.Add(1) == 1 {
		close(c.reached)
		<-c.release
	}
	return rec, err
}

// A claim's expiry records its decision and stops before it queues the
// task again. Another coordinator's pass reads the decided claim, and before
// it goes on, the first coordinator finishes the expiry and a poll takes the
// queued task. The late pass finds the claim gone and queues nothing, so
// the task is claimed once (Spec 108 §Removal).
func TestDispatchTaskStore_ExpiryReplayAfterTaskTaken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	stopping := &afterRequeue{Collection: base}
	first, claimed := expiringStore(t, stopping)
	time.Sleep(100 * time.Millisecond)
	stopping.failCreate.Store(true)
	_, err := first.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2", PollerID: "poller-2"})
	require.Error(t, err, "the expiry stops after its decision")
	paused := &pauseAfterClaimRead{Collection: base, reached: make(chan struct{}), release: make(chan struct{})}
	late := store.NewDispatchTaskStore(paused, store.WithDispatchReservationTTL(50*time.Millisecond))
	lateClaim := make(chan *dispatch.ClaimedDispatchTask, 1)
	go func() {
		task, err := late.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-3", PollerID: "poller-3"})
		assert.NoError(t, err)
		lateClaim <- task
	}()
	<-paused.reached

	taken, err := first.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2", PollerID: "poller-2"})
	require.NoError(t, err)
	require.NotNil(t, taken)
	close(paused.release)
	assert.Nil(t, <-lateClaim, "the late pass queues nothing")
	claims, err := base.List(ctx, persis.ListQuery{Prefix: "claims/"})
	require.NoError(t, err)
	assert.Len(t, claims.Records, 1)
	pending, err := base.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	assert.Empty(t, pending.Records)
	_, err = first.GetClaim(ctx, claimed.ClaimToken)
	assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)
}

// beforeFirstWrite runs hook once, right before the first write.
type beforeFirstWrite struct {
	persis.Collection
	hook  func()
	armed atomic.Bool
}

func (c *beforeFirstWrite) write() {
	if c.armed.CompareAndSwap(true, false) {
		c.hook()
	}
}

func (c *beforeFirstWrite) CompareAndSwap(ctx context.Context, id string, expected, next []byte) error {
	c.write()
	return c.Collection.CompareAndSwap(ctx, id, expected, next)
}

func (c *beforeFirstWrite) Put(ctx context.Context, rec *persis.Record) error {
	c.write()
	return c.Collection.Put(ctx, rec)
}

func (c *beforeFirstWrite) Create(ctx context.Context, rec *persis.Record) error {
	c.write()
	return c.Collection.Create(ctx, rec)
}

// A coordinator reads a claim to release it, and another coordinator's
// expiry of the same claim runs in full before the release writes. The task
// is queued once, and the release finds the claim gone (Spec 108 §Removal).
func TestDispatchTaskStore_ReleaseAfterExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	expiring := store.NewDispatchTaskStore(base, store.WithDispatchReservationTTL(50*time.Millisecond))
	col := &beforeFirstWrite{Collection: base}
	releasing := store.NewDispatchTaskStore(col)
	require.NoError(t, expiring.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "attempt-key-a", TargetWorkerID: "worker-1",
	}))
	claimed, err := expiring.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1", PollerID: "poller-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	time.Sleep(100 * time.Millisecond)
	col.hook = func() {
		// worker-2 cannot take the task, so the pass only expires the claim.
		taken, err := expiring.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2", PollerID: "poller-2"})
		require.NoError(t, err)
		require.Nil(t, taken)
	}
	col.armed.Store(true)

	err = releasing.ReleaseClaim(ctx, claimed.ClaimToken)
	assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)
	pending, err := base.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	assert.Len(t, pending.Records, 1, "the task is queued once")
	claims, err := base.List(ctx, persis.ListQuery{Prefix: "claims/"})
	require.NoError(t, err)
	assert.Empty(t, claims.Records)
}

// An acceptance marks a claim after a release read it. The release finds
// the claim no longer its own and queues nothing, so the acceptance keeps
// the task.
func TestDispatchTaskStore_ReleaseLosesToAcceptance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	marker := store.NewDispatchTaskStore(base)
	var token string
	col := &markBeforeExpiry{Collection: base, mark: func() { require.NoError(t, marker.MarkClaimLeasing(ctx, token)) }}
	s := store.NewDispatchTaskStore(col)
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "attempt-key-a"}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1", PollerID: "poller-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	token = claimed.ClaimToken
	col.armed.Store(true)

	err = s.ReleaseClaim(ctx, token)
	assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)
	pending, err := base.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	assert.Empty(t, pending.Records)
	_, err = s.GetClaim(ctx, token)
	assert.NoError(t, err, "the acceptance keeps its claim")
}

func TestDispatchTaskStore_GetClaimReturnsClaimedTask(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-get-claim",
		Target:     "dag-get-claim",
		QueueName:  "queue-a",
		AttemptID:  "attempt-get-claim",
		AttemptKey: "attempt-key-get-claim",
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		PollerID: "poller-1",
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "coord.example.test", Port: 8090},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	got, err := s.GetClaim(ctx, claimed.ClaimToken)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, claimed.ClaimToken, got.ClaimToken)
	assert.Equal(t, "run-get-claim", got.Task.DAGRunID)
	assert.Equal(t, "worker-1", got.WorkerID)
	assert.Equal(t, "poller-1", got.PollerID)
	assert.Equal(t, dispatch.CoordinatorEndpoint{ID: "coord-a", Host: "coord.example.test", Port: 8090}, got.Owner)

	require.NoError(t, s.DeleteClaim(ctx, claimed.ClaimToken))
	_, err = s.GetClaim(ctx, claimed.ClaimToken)
	assert.ErrorIs(t, err, dispatch.ErrDispatchTaskNotFound)
}

func TestDispatchTaskStore_ReleaseClaimRejectsMissingAndMalformedClaim(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	require.ErrorIs(t, s.ReleaseClaim(ctx, "missing-claim"), dispatch.ErrDispatchTaskNotFound)

	token := "malformed-claim"
	putClaimDispatchTaskRecord(t, col, token, dispatchTaskRecord{
		Version:      1,
		TaskFileName: "task_00000000000000000001_malformed.json",
		ClaimToken:   token,
		ClaimedAt:    time.Now().UTC().UnixMilli(),
	})
	require.ErrorIs(t, s.ReleaseClaim(ctx, token), dispatch.ErrDispatchTaskNotFound)
}

func TestDispatchTaskStore_RemovesPendingDuplicateWhenActiveClaimExists(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, 5*time.Millisecond)
	store.SetDispatchClaimSettleTimeForTest(t, 0)

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-duplicate",
		Target:     "dag-duplicate",
		QueueName:  "queue-a",
		AttemptID:  "attempt-duplicate",
		AttemptKey: "attempt-key-duplicate",
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		PollerID: "poller-1",
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	putPendingDuplicateFromClaim(t, col, claimed.ClaimToken)
	waitDispatchIndexReconcileInterval()

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	next, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2"})
	require.NoError(t, err)
	assert.Nil(t, next)

	page, err := col.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	assert.Empty(t, page.Records)
}

func TestDispatchTaskStore_KeepsNewerPendingDuplicateDuringActiveClaimCleanup(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, 5*time.Millisecond)
	store.SetDispatchClaimSettleTimeForTest(t, 0)

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-newer-pending",
		Target:     "dag-newer-pending",
		QueueName:  "queue-a",
		AttemptID:  "attempt-newer-pending",
		AttemptKey: "attempt-key-newer-pending",
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		PollerID: "poller-1",
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	putNewerPendingDuplicateFromClaim(t, col, claimed.ClaimToken)
	waitDispatchIndexReconcileInterval()

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Equal(t, 2, count)
}

func TestDispatchTaskStore_ConcurrentClaimIsExclusive(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-exclusive",
		Target:         "dag-exclusive",
		AttemptID:      "attempt-exclusive",
		AttemptKey:     "attempt-key-exclusive",
		WorkerSelector: map[string]string{"type": "cpu"},
	}))

	const pollers = 16
	results := make(chan *dispatch.ClaimedDispatchTask, pollers)
	errs := make(chan error, pollers)

	var wg sync.WaitGroup
	for i := range pollers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
				WorkerID: "worker-1",
				PollerID: "poller-" + string(rune('a'+idx)),
				Labels:   map[string]string{"type": "cpu"},
				Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
			})
			errs <- err
			results <- claimed
		}(i)
	}
	wg.Wait()
	close(errs)
	close(results)

	for err := range errs {
		require.NoError(t, err)
	}

	claimedCount := 0
	for claimed := range results {
		if claimed != nil {
			claimedCount++
		}
	}
	assert.Equal(t, 1, claimedCount)
}

func TestDispatchTaskStore_ClaimNextSurfacesCorruptPendingRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "pending"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pending", "task_corrupt.json"), []byte("{"), 0o600))

	s := store.NewDispatchTaskStore(file.NewCollection(dir))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1"})
	require.Error(t, err)
	assert.Nil(t, claimed)
	assert.Contains(t, err.Error(), "corrupt")
}

func TestDispatchTaskStore_ClaimNextSurfacesCorruptPendingRecordAfterIndexWarmup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-corrupt-after-index",
		Target:     "dag-corrupt-after-index",
		AttemptID:  "attempt-corrupt-after-index",
		AttemptKey: "attempt-key-corrupt-after-index",
	}))
	rewritePendingRecords(t, col, func(rec *persis.Record) {
		rec.Data = []byte("{")
		rec.UpdatedAt = time.Now().UTC()
	})

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1"})
	require.Error(t, err)
	assert.Nil(t, claimed)
	assert.Contains(t, err.Error(), "decode")
}

func TestDispatchTaskStore_ClaimNextSkipsTasklessPendingRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	putPendingDispatchTaskRecord(t, col, "task_00000000000000000001_taskless.json", nil, time.Now().UTC())
	putPendingDispatchTaskRecord(t, col, "task_00000000000000000002_valid.json", &dispatch.DispatchTask{
		DAGRunID:   "run-valid-after-taskless",
		Target:     "dag-valid-after-taskless",
		AttemptID:  "attempt-valid-after-taskless",
		AttemptKey: "attempt-key-valid-after-taskless",
	}, time.Now().UTC())

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-valid-after-taskless", claimed.Task.DAGRunID)
}

func TestDispatchTaskStore_RepeatedNoMatchDoesNotRereadPendingRecords(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := newCountingRecordIDsCollection(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	s := store.NewDispatchTaskStore(col)

	for i := range 8 {
		require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID:       "run-no-match-" + string(rune('a'+i)),
			Target:         "dag-no-match",
			AttemptID:      "attempt-no-match",
			AttemptKey:     "attempt-key-no-match-" + string(rune('a'+i)),
			WorkerSelector: map[string]string{"type": "gpu"},
		}))
	}

	col.Reset()

	for range 3 {
		claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-cpu",
			PollerID: "poller-cpu",
			Labels:   map[string]string{"type": "cpu"},
			Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		require.NoError(t, err)
		require.Nil(t, claimed)
	}

	assert.LessOrEqual(t, col.GetCount(), int64(1), "repeated no-match claims should use indexed metadata instead of reading every pending record")
}

func TestDispatchTaskStore_DueIDReconciliationSkipsRecordReadsWhenIDsUnchanged(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, 5*time.Millisecond)
	ctx := context.Background()
	col := newCountingRecordIDsCollection(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	s := store.NewDispatchTaskStore(col)

	for i := range 3 {
		require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID:   "run-reconcile-unchanged-" + string(rune('a'+i)),
			Target:     "dag-reconcile-unchanged",
			QueueName:  "queue-a",
			AttemptID:  "attempt-reconcile-unchanged",
			AttemptKey: "attempt-key-reconcile-unchanged-" + string(rune('a'+i)),
		}))
	}

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	require.Equal(t, 3, count)

	col.Reset()
	waitDispatchIndexReconcileInterval()

	count, err = s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	require.Equal(t, 3, count)

	assert.GreaterOrEqual(t, col.RecordIDsCount(), int64(2), "due reconciliation should compare pending and claim IDs")
	assert.Zero(t, col.ListCount(), "unchanged IDs should avoid a full rebuild")
	assert.Zero(t, col.GetCount(), "unchanged IDs should avoid per-record reads")
}

func TestDispatchTaskStore_ClaimNextReconcilesDueNoMatchIDs(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, time.Hour)
	ctx := context.Background()
	col := newCountingRecordIDsCollection(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	s := store.NewDispatchTaskStore(col)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		PollerID: "poller-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.Nil(t, claimed)

	putPendingDispatchTaskRecord(t, col.Collection, "task_00000000000000000001_reconcile_no_match.json", &dispatch.DispatchTask{
		DAGRunID:       "run-reconcile-no-match",
		Target:         "dag-reconcile-no-match",
		AttemptID:      "attempt-reconcile-no-match",
		AttemptKey:     "attempt-key-reconcile-no-match",
		WorkerSelector: map[string]string{"type": "cpu"},
	}, time.Now().UTC())

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		PollerID: "poller-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.Nil(t, claimed, "external pending IDs may be hidden until reconciliation is due")

	store.MarkDispatchIndexReconcileDueForTest(t, s)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		PollerID: "poller-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-reconcile-no-match", claimed.Task.DAGRunID)
}

func TestDispatchTaskStore_ClaimNextReconcilesDueAfterSuccessfulClaim(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, 5*time.Millisecond)
	ctx := context.Background()
	col := newCountingRecordIDsCollection(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	s := store.NewDispatchTaskStore(col)

	for _, runID := range []string{"run-local-a", "run-local-b"} {
		require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID:       runID,
			Target:         "dag-local",
			AttemptID:      "attempt-" + runID,
			AttemptKey:     "attempt-key-" + runID,
			WorkerSelector: map[string]string{"type": "cpu"},
		}))
	}
	putPendingDispatchTaskRecord(t, col.Collection, "task_00000000000000000001_external_after_claim.json", &dispatch.DispatchTask{
		DAGRunID:       "run-external-after-claim",
		Target:         "dag-external-after-claim",
		AttemptID:      "attempt-external-after-claim",
		AttemptKey:     "attempt-key-external-after-claim",
		WorkerSelector: map[string]string{"type": "cpu"},
	}, time.Now().UTC())

	waitDispatchIndexReconcileInterval()

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Contains(t, []string{"run-local-a", "run-local-b"}, claimed.Task.DAGRunID)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-external-after-claim", claimed.Task.DAGRunID)
	assert.GreaterOrEqual(t, col.RecordIDsCount(), int64(2), "successful due claim should trigger cheap ID reconciliation")
}

func TestDispatchTaskStore_DueIDReconciliationRebuildsWhenPendingIDsChange(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, 5*time.Millisecond)
	ctx := context.Background()
	col := newCountingRecordIDsCollection(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	s := store.NewDispatchTaskStore(col)

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	require.Zero(t, count)

	putPendingDispatchTaskRecord(t, col.Collection, "task_00000000000000000001_reconcile_changed.json", &dispatch.DispatchTask{
		DAGRunID:   "run-reconcile-changed",
		Target:     "dag-reconcile-changed",
		QueueName:  "queue-a",
		AttemptID:  "attempt-reconcile-changed",
		AttemptKey: "attempt-key-reconcile-changed",
	}, time.Now().UTC())

	col.Reset()
	waitDispatchIndexReconcileInterval()

	count, err = s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.Greater(t, col.GetCount(), int64(0), "changed IDs should trigger a full rebuild")
}

func TestDispatchTaskStore_NoMatchCacheIsCapped(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	// The cache is only populated while a pending task exists.
	seedNeverMatchingDispatchTask(t, ctx, s)

	for i := range 1025 {
		claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-cpu",
			PollerID: "poller-cpu",
			Labels:   map[string]string{"type": "cpu-" + strconv.Itoa(i)},
			Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		require.NoError(t, err)
		require.Nil(t, claimed)
	}

	assert.LessOrEqual(t, store.DispatchNoMatchCacheSizeForTest(s), 1024)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-cache-cap",
		Target:         "dag-cache-cap",
		AttemptID:      "attempt-cache-cap",
		AttemptKey:     "attempt-key-cache-cap",
		WorkerSelector: map[string]string{"type": "cpu-1024"},
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		PollerID: "poller-cpu",
		Labels:   map[string]string{"type": "cpu-1024"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-cache-cap", claimed.Task.DAGRunID)
}

func TestDispatchTaskStore_TwoStoreInstancesClaimExactlyOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	first := store.NewDispatchTaskStore(col)
	second := store.NewDispatchTaskStore(col)

	require.NoError(t, first.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-two-store",
		Target:     "dag-two-store",
		AttemptID:  "attempt-two-store",
		AttemptKey: "attempt-key-two-store",
	}))

	start := make(chan struct{})
	results := make(chan *dispatch.ClaimedDispatchTask, 2)
	errs := make(chan error, 2)
	for _, s := range []*store.DispatchTaskStore{first, second} {
		go func(dispatchStore *store.DispatchTaskStore) {
			<-start
			claimed, err := dispatchStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{
				WorkerID: "worker-two-store",
				PollerID: "poller-two-store",
				Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
			})
			results <- claimed
			errs <- err
		}(s)
	}
	close(start)

	var claimedCount int
	for range 2 {
		require.NoError(t, <-errs)
		if claimed := <-results; claimed != nil {
			claimedCount++
			assert.Equal(t, "run-two-store", claimed.Task.DAGRunID)
		}
	}
	assert.Equal(t, 1, claimedCount)
}

// beforePendingDelete runs hook once, right before the first pending record
// is deleted, as a claim does after it wrote itself.
type beforePendingDelete struct {
	persis.Collection
	hook  func()
	armed atomic.Bool
}

func (c *beforePendingDelete) CompareAndDelete(ctx context.Context, expected *persis.Record) error {
	if strings.HasPrefix(expected.ID, "pending/") && c.armed.CompareAndSwap(true, false) {
		c.hook()
	}
	return c.Collection.CompareAndDelete(ctx, expected)
}

// A claim writes itself before it deletes the pending record it takes.
// Another coordinator's cleanup that runs in between must not drop that
// record as a duplicate of the claim, or the claim fails and the task is
// lost.
func TestDispatchTaskStore_CleanupDuringClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	other := store.NewDispatchTaskStore(base)
	col := &beforePendingDelete{Collection: base}
	col.hook = func() {
		// worker-2 cannot take the task, so the poll only runs the cleanup.
		taken, err := other.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-2", PollerID: "poller-2"})
		require.NoError(t, err)
		require.Nil(t, taken)
	}
	s := store.NewDispatchTaskStore(col)
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID: "run-a", Target: "dag-a", AttemptID: "attempt-a", AttemptKey: "attempt-key-a", TargetWorkerID: "worker-1",
	}))
	col.armed.Store(true)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1", PollerID: "poller-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed, "the claim keeps its task")
	assert.Equal(t, "run-a", claimed.Task.DAGRunID)
}

func TestDispatchTaskStore_CountOutstandingSeesSecondStoreEnqueueAfterDueReconcile(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, time.Hour)
	ctx := context.Background()
	col := newCountingRecordIDsCollection(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	first := store.NewDispatchTaskStore(col)
	second := store.NewDispatchTaskStore(col)

	count, err := first.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	require.Zero(t, count)

	require.NoError(t, second.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-admission-count",
		Target:     "dag-admission-count",
		QueueName:  "queue-a",
		AttemptID:  "attempt-admission-count",
		AttemptKey: "attempt-key-admission-count",
	}))

	count, err = first.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Zero(t, count, "external enqueue may be hidden until reconciliation is due")

	store.MarkDispatchIndexReconcileDueForTest(t, first)

	count, err = first.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

func TestDispatchTaskStore_HasOutstandingAttemptSeesSecondStoreEnqueueAfterDueReconcile(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, time.Hour)
	ctx := context.Background()
	col := newCountingRecordIDsCollection(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	first := store.NewDispatchTaskStore(col)
	second := store.NewDispatchTaskStore(col)

	hasOutstanding, err := first.HasOutstandingAttempt(ctx, "attempt-key-admission-attempt", time.Second)
	require.NoError(t, err)
	require.False(t, hasOutstanding)

	require.NoError(t, second.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-admission-attempt",
		Target:     "dag-admission-attempt",
		QueueName:  "queue-a",
		AttemptID:  "attempt-admission-attempt",
		AttemptKey: "attempt-key-admission-attempt",
	}))

	hasOutstanding, err = first.HasOutstandingAttempt(ctx, "attempt-key-admission-attempt", time.Second)
	require.NoError(t, err)
	assert.False(t, hasOutstanding, "external enqueue may be hidden until reconciliation is due")

	store.MarkDispatchIndexReconcileDueForTest(t, first)

	hasOutstanding, err = first.HasOutstandingAttempt(ctx, "attempt-key-admission-attempt", time.Second)
	require.NoError(t, err)
	assert.True(t, hasOutstanding)
}

func TestDispatchTaskStore_NoMatchCacheDistinguishesSeparatorCharacters(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-label-collision",
		Target:         "dag-label-collision",
		AttemptID:      "attempt-label-collision",
		AttemptKey:     "attempt-key-label-collision",
		WorkerSelector: map[string]string{"a": "b", "c": "d"},
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-colliding-labels",
		Labels:   map[string]string{"a": "b\nc=d"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.Nil(t, claimed)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-matching-labels",
		Labels:   map[string]string{"a": "b", "c": "d"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-label-collision", claimed.Task.DAGRunID)
}

// A worker ID that embeds the label encoding must not share a cache entry
// with a different worker whose labels spell the same bytes.
func TestDispatchTaskStore_NoMatchCacheDistinguishesWorkerIDFromLabels(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-worker-collision",
		Target:         "dag-worker-collision",
		AttemptID:      "attempt-worker-collision",
		AttemptKey:     "attempt-key-worker-collision",
		TargetWorkerID: "b",
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "b\x001:a1:",
		Labels:   map[string]string{"os": "linux"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.Nil(t, claimed)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "b",
		Labels:   map[string]string{"a": "\x00", "os": "linux"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-worker-collision", claimed.Task.DAGRunID)
}

func TestDispatchTaskStore_RepeatedNoMatchWithClaimsUsesIndexedMetadata(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := newCountingRecordIDsCollection(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	s := store.NewDispatchTaskStore(col)

	for i := range 8 {
		require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID:       "run-claim-throttle-" + string(rune('a'+i)),
			Target:         "dag-claim-throttle",
			AttemptID:      "attempt-claim-throttle",
			AttemptKey:     "attempt-key-claim-throttle-" + string(rune('a'+i)),
			WorkerSelector: map[string]string{"type": "cpu"},
		}))
		claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-cpu",
			PollerID: "poller-cpu",
			Labels:   map[string]string{"type": "cpu"},
			Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		require.NoError(t, err)
		require.NotNil(t, claimed)
	}

	col.Reset()

	for range 3 {
		claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
			WorkerID: "worker-gpu",
			PollerID: "poller-gpu",
			Labels:   map[string]string{"type": "gpu"},
			Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
		})
		require.NoError(t, err)
		require.Nil(t, claimed)
	}

	assert.LessOrEqual(t, col.RecordIDsCount(), int64(2), "repeated no-match claims should avoid repeated ID reconciliation")
}

func TestDispatchTaskStore_EnqueueInvalidatesIndexedNoMatch(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	// The cache is only populated while a pending task exists.
	seedNeverMatchingDispatchTask(t, ctx, s)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		Labels:   map[string]string{"type": "cpu"},
	})
	require.NoError(t, err)
	require.Nil(t, claimed)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-cpu",
		Target:         "dag-cpu",
		AttemptID:      "attempt-cpu",
		AttemptKey:     "attempt-key-cpu",
		WorkerSelector: map[string]string{"type": "cpu"},
	}))

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-cpu", claimed.Task.DAGRunID)
}

// seedNeverMatchingDispatchTask enqueues a pending task whose selector no
// test worker satisfies, so ClaimNext exercises the no-match cache instead
// of the empty-store fast path.
func seedNeverMatchingDispatchTask(t *testing.T, ctx context.Context, s *store.DispatchTaskStore) {
	t.Helper()
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-never",
		Target:         "dag-never",
		AttemptID:      "attempt-never",
		AttemptKey:     "attempt-key-never",
		WorkerSelector: map[string]string{"type": "never"},
	}))
}

func TestDispatchTaskStore_ClaimNextRebuildsWhenIndexedPendingDisappears(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseCol := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	col := &disappearingRecordGetCollection{Collection: baseCol, prefix: "pending/"}
	s := store.NewDispatchTaskStore(col)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-disappears-a",
		Target:     "dag-disappears",
		AttemptID:  "attempt-disappears-a",
		AttemptKey: "attempt-key-disappears-a",
	}))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-disappears-b",
		Target:     "dag-disappears",
		AttemptID:  "attempt-disappears-b",
		AttemptKey: "attempt-key-disappears-b",
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		PollerID: "poller-1",
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.True(t, col.removed.Load())
	assert.Contains(t, []string{"run-disappears-a", "run-disappears-b"}, claimed.Task.DAGRunID)

	pending, err := baseCol.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	assert.Empty(t, pending.Records)
	claims, err := baseCol.List(ctx, persis.ListQuery{Prefix: "claims/"})
	require.NoError(t, err)
	assert.Len(t, claims.Records, 1)
}

func TestDispatchTaskStore_ClaimNextDeletesOrphanClaimAfterPendingConflict(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseCol := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	col := &conflictingPendingDeleteCollection{Collection: baseCol}
	s := store.NewDispatchTaskStore(col)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-conflict",
		Target:     "dag-conflict",
		AttemptID:  "attempt-conflict",
		AttemptKey: "attempt-key-conflict",
	}))

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		PollerID: "poller-1",
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.True(t, col.conflicted.Load())
	assert.Equal(t, "run-conflict", claimed.Task.DAGRunID)

	pending, err := baseCol.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	assert.Empty(t, pending.Records)
	claims, err := baseCol.List(ctx, persis.ListQuery{Prefix: "claims/"})
	require.NoError(t, err)
	require.Len(t, claims.Records, 1)

	var payload dispatchTaskRecord
	require.NoError(t, persis.Decode(claims.Records[0], &payload))
	assert.Equal(t, claimed.ClaimToken, payload.ClaimToken)
}

func TestDispatchTaskStore_ClaimNextRebuildsAfterExternalPendingRecordAppears(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, 5*time.Millisecond)
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.Nil(t, claimed)

	putPendingDispatchTaskRecord(t, col, "task_00000000000000000001_external.json", &dispatch.DispatchTask{
		DAGRunID:       "run-external",
		Target:         "dag-external",
		AttemptID:      "attempt-external",
		AttemptKey:     "attempt-key-external",
		WorkerSelector: map[string]string{"type": "cpu"},
	}, time.Now().UTC())
	waitDispatchIndexReconcileInterval()

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-external", claimed.Task.DAGRunID)
}

func TestDispatchTaskStore_ClaimNextRebuildsWhenExternalPendingRecordReplacesIndexedID(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, 5*time.Millisecond)
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-replaced-old",
		Target:         "dag-replaced",
		AttemptID:      "attempt-replaced-old",
		AttemptKey:     "attempt-key-replaced-old",
		WorkerSelector: map[string]string{"type": "gpu"},
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.Nil(t, claimed)

	pending, err := col.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	require.Len(t, pending.Records, 1)
	require.NoError(t, col.Delete(ctx, pending.Records[0].ID))
	putPendingDispatchTaskRecord(t, col, "task_00000000000000000001_replaced_new.json", &dispatch.DispatchTask{
		DAGRunID:       "run-replaced-new",
		Target:         "dag-replaced",
		AttemptID:      "attempt-replaced-new",
		AttemptKey:     "attempt-key-replaced-new",
		WorkerSelector: map[string]string{"type": "cpu"},
	}, time.Now().UTC())
	waitDispatchIndexReconcileInterval()

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-replaced-new", claimed.Task.DAGRunID)
}

func TestDispatchTaskStore_OutstandingQueryRebuildsAfterExternalPendingIDReplacement(t *testing.T) {
	store.SetDispatchIndexReconcileIntervalForTest(t, 5*time.Millisecond)
	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-versioned",
		Target:     "dag-versioned",
		QueueName:  "queue-a",
		AttemptID:  "attempt-versioned",
		AttemptKey: "attempt-key-versioned-a",
	}))
	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	pending, err := col.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	require.Len(t, pending.Records, 1)
	require.NoError(t, col.Delete(ctx, pending.Records[0].ID))
	putPendingDispatchTaskRecord(t, col, "task_00000000000000000001_replaced_outstanding.json", &dispatch.DispatchTask{
		DAGRunID:   "run-versioned-replaced",
		Target:     "dag-versioned",
		QueueName:  "queue-b-updated",
		AttemptID:  "attempt-versioned-replaced",
		AttemptKey: "attempt-key-versioned-updated",
	}, time.Now().UTC())
	waitDispatchIndexReconcileInterval()

	count, err = s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Zero(t, count)
	count, err = s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-b-updated", time.Second)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	hasOutstanding, err := s.HasOutstandingAttempt(ctx, "attempt-key-versioned-a", time.Second)
	require.NoError(t, err)
	assert.False(t, hasOutstanding)
	hasOutstanding, err = s.HasOutstandingAttempt(ctx, "attempt-key-versioned-updated", time.Second)
	require.NoError(t, err)
	assert.True(t, hasOutstanding)
}

func TestDispatchTaskStore_ClaimNextRefreshesStaleSelectorMismatch(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-selector-refresh",
		Target:         "dag-selector-refresh",
		AttemptID:      "attempt-selector-refresh",
		AttemptKey:     "attempt-key-selector-refresh",
		WorkerSelector: map[string]string{"type": "cpu"},
	}))
	rewritePendingDispatchRecords(t, col, func(payload *dispatchTaskRecord) {
		payload.Task.WorkerSelector = map[string]string{"type": "gpu"}
	})

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-cpu",
		Labels:   map[string]string{"type": "cpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.Nil(t, claimed)

	claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-gpu",
		Labels:   map[string]string{"type": "gpu"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-selector-refresh", claimed.Task.DAGRunID)
}

func TestDispatchTaskStore_CountOutstandingKeepsFreshenedClaimWhenIndexLooksExpired(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseCol := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(&opaqueCollection{Collection: baseCol}, store.WithDispatchReservationTTL(100*time.Millisecond))

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-freshened-claim",
		Target:     "dag-freshened-claim",
		QueueName:  "queue-a",
		AttemptID:  "attempt-freshened-claim",
		AttemptKey: "attempt-key-freshened-claim",
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	time.Sleep(150 * time.Millisecond)
	rewriteClaimDispatchRecord(t, baseCol, claimed.ClaimToken, func(payload *dispatchTaskRecord) {
		payload.ClaimedAt = time.Now().UTC().UnixMilli()
	})

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

func TestDispatchTaskStore_CountOutstandingRemovesClaimMissingDuringCleanup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	baseCol := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	col := &disappearingRecordGetCollection{Collection: baseCol, prefix: "claims/"}
	s := store.NewDispatchTaskStore(col, store.WithDispatchReservationTTL(100*time.Millisecond))

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-missing-claim-cleanup",
		Target:     "dag-missing-claim-cleanup",
		QueueName:  "queue-a",
		AttemptID:  "attempt-missing-claim-cleanup",
		AttemptKey: "attempt-key-missing-claim-cleanup",
	}))
	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	time.Sleep(150 * time.Millisecond)

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Zero(t, count)
	assert.True(t, col.removed.Load())
}

func TestDispatchTaskStore_CountOutstandingSkipsTasklessClaimRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col)

	putClaimDispatchTaskRecord(t, col, "taskless-claim", dispatchTaskRecord{
		Version:      1,
		TaskFileName: "task_00000000000000000001_taskless_claim.json",
		ClaimToken:   "taskless-claim",
		ClaimedAt:    time.Now().UTC().UnixMilli(),
	})

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "", time.Second)
	require.NoError(t, err)
	assert.Zero(t, count)
}

func TestDispatchTaskStore_OutstandingQueriesUseIndexAfterWarmup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := newCountingRecordIDsCollection(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	s := store.NewDispatchTaskStore(col)

	for i := range 8 {
		require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID:   "run-outstanding-" + string(rune('a'+i)),
			Target:     "dag-outstanding",
			QueueName:  "queue-a",
			AttemptID:  "attempt-outstanding",
			AttemptKey: "attempt-key-outstanding-" + string(rune('a'+i)),
		}))
	}

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	require.Equal(t, 8, count)
	hasOutstanding, err := s.HasOutstandingAttempt(ctx, "attempt-key-outstanding-a", time.Second)
	require.NoError(t, err)
	require.True(t, hasOutstanding)

	col.Reset()

	for range 3 {
		count, err = s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
		require.NoError(t, err)
		require.Equal(t, 8, count)
		hasOutstanding, err = s.HasOutstandingAttempt(ctx, "attempt-key-outstanding-h", time.Second)
		require.NoError(t, err)
		require.True(t, hasOutstanding)
	}

	assert.Zero(t, col.GetCount(), "outstanding queries should use indexed metadata after warmup")
}

func TestDispatchTaskStore_CountOutstandingByQueueAndAttempt(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-a",
		Target:         "dag-a",
		QueueName:      "queue-a",
		AttemptID:      "attempt-a",
		AttemptKey:     "attempt-key-a",
		WorkerSelector: map[string]string{"type": "queue-a"},
	}))
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:       "run-b",
		Target:         "dag-b",
		QueueName:      "queue-b",
		AttemptID:      "attempt-b",
		AttemptKey:     "attempt-key-b",
		WorkerSelector: map[string]string{"type": "queue-b"},
	}))

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	hasOutstanding, err := s.HasOutstandingAttempt(ctx, "attempt-key-a", time.Second)
	require.NoError(t, err)
	assert.True(t, hasOutstanding)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{
		WorkerID: "worker-1",
		PollerID: "poller-1",
		Labels:   map[string]string{"type": "queue-a"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	})
	require.NoError(t, err)
	require.NotNil(t, claimed)

	count, err = s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "claimed reservations must still count against queue admission")
	hasOutstanding, err = s.HasOutstandingAttempt(ctx, "attempt-key-a", time.Second)
	require.NoError(t, err)
	assert.True(t, hasOutstanding)

	require.NoError(t, s.DeleteClaim(ctx, claimed.ClaimToken))

	count, err = s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Second)
	require.NoError(t, err)
	assert.Zero(t, count)

	hasOutstanding, err = s.HasOutstandingAttempt(ctx, "attempt-key-a", time.Second)
	require.NoError(t, err)
	assert.False(t, hasOutstanding)
}

func TestDispatchTaskStore_UsesStoreReservationTTLForCleanup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	col := testutil.NewMemoryBackend().Collection("dispatch_tasks")
	s := store.NewDispatchTaskStore(col, store.WithDispatchReservationTTL(5*time.Second))

	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID:   "run-shared-ttl",
		Target:     "dag-shared-ttl",
		QueueName:  "queue-a",
		AttemptID:  "attempt-shared-ttl",
		AttemptKey: "attempt-key-shared-ttl",
	}))
	agePendingDispatchRecords(t, col, 2*time.Second)

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, 1, count)

	hasOutstanding, err := s.HasOutstandingAttempt(ctx, "attempt-key-shared-ttl", time.Millisecond)
	require.NoError(t, err)
	assert.True(t, hasOutstanding)

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-shared-ttl", claimed.Task.DAGRunID)
}

func TestDistributedStores_ReadFileLayout(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	distributedDir := t.TempDir()
	leaseKey := "attempt-key-file-lease"
	activeKey := "attempt-key-file-active"

	fileLease := dispatch.DAGRunLease{
		AttemptKey:      leaseKey,
		DAGRun:          ir.NewDAGRunRef("dag-a", "run-1"),
		Root:            ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:       "attempt-1",
		QueueName:       "queue-a",
		WorkerID:        "worker-1",
		ClaimedAt:       time.Now().UTC().UnixMilli(),
		LastHeartbeatAt: time.Now().UTC().UnixMilli(),
	}
	writeJSONFile(t, filepath.Join(distributedDir, "leases", encodedKey(leaseKey)+".json"), fileLease)

	leaseStore := store.NewDAGRunLeaseStore(file.NewCollection(filepath.Join(distributedDir, "leases")))
	gotLease, err := leaseStore.Get(ctx, leaseKey)
	require.NoError(t, err)
	assert.Equal(t, fileLease.AttemptKey, gotLease.AttemptKey)
	assert.Empty(t, gotLease.WorkspaceBundleDigest)

	fileActive := dispatch.ActiveDistributedRun{
		AttemptKey: activeKey,
		DAGRun:     ir.NewDAGRunRef("dag-a", "run-1"),
		Root:       ir.NewDAGRunRef("dag-a", "run-1"),
		AttemptID:  "attempt-1",
		WorkerID:   "worker-1",
		Status:     ir.Running,
		UpdatedAt:  time.Now().UTC().UnixMilli(),
	}
	writeJSONFile(t, filepath.Join(distributedDir, "active-runs", encodedKey(activeKey)+".json"), fileActive)

	activeStore := store.NewActiveDistributedRunStore(file.NewCollection(filepath.Join(distributedDir, "active-runs")))
	gotActive, err := activeStore.Get(ctx, activeKey)
	require.NoError(t, err)
	assert.Equal(t, fileActive.AttemptKey, gotActive.AttemptKey)

	fileTask := dispatchTaskRecord{
		Version:      1,
		Task:         &dispatch.DispatchTask{DAGRunID: "run-file", Target: "dag-file", AttemptKey: "attempt-key-file-task"},
		TaskFileName: "task_00000000000000000001_file.json",
		EnqueuedAt:   time.Now().UTC().UnixMilli(),
	}
	writeJSONFile(t, filepath.Join(distributedDir, "pending", fileTask.TaskFileName), fileTask)

	dispatchStore := store.NewDispatchTaskStore(file.NewCollection(distributedDir))
	claimed, err := dispatchStore.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-1"})
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, "run-file", claimed.Task.DAGRunID)
}

func BenchmarkDispatchTaskStoreClaimNextNoMatch(b *testing.B) {
	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	seedBenchmarkDispatchTasks(b, ctx, s, 1000, map[string]string{"type": "gpu"}, "gpu")
	claim := dispatch.DispatchTaskClaim{WorkerID: "worker-cpu", Labels: map[string]string{"type": "cpu"}}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		claimed, err := s.ClaimNext(ctx, claim)
		if err != nil {
			b.Fatal(err)
		}
		if claimed != nil {
			b.Fatalf("unexpected claim %q", claimed.Task.DAGRunID)
		}
	}
}

func BenchmarkDispatchTaskStoreClaimNextMatchFirst(b *testing.B) {
	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	seedBenchmarkDispatchTasks(b, ctx, s, b.N, map[string]string{"type": "cpu"}, "cpu")
	claim := dispatch.DispatchTaskClaim{WorkerID: "worker-cpu", Labels: map[string]string{"type": "cpu"}}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		claimed, err := s.ClaimNext(ctx, claim)
		if err != nil {
			b.Fatal(err)
		}
		if claimed == nil {
			b.Fatal("expected claim")
		}
	}
}

func BenchmarkDispatchTaskStoreClaimNextMatchLate(b *testing.B) {
	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	seedBenchmarkDispatchTasks(b, ctx, s, 1000, map[string]string{"type": "gpu"}, "gpu")
	seedBenchmarkDispatchTasks(b, ctx, s, b.N, map[string]string{"type": "cpu"}, "cpu")
	claim := dispatch.DispatchTaskClaim{WorkerID: "worker-cpu", Labels: map[string]string{"type": "cpu"}}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		claimed, err := s.ClaimNext(ctx, claim)
		if err != nil {
			b.Fatal(err)
		}
		if claimed == nil {
			b.Fatal("expected claim")
		}
	}
}

func BenchmarkDispatchTaskStoreClaimNextConcurrentNoMatch(b *testing.B) {
	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	seedBenchmarkDispatchTasks(b, ctx, s, 1000, map[string]string{"type": "gpu"}, "gpu")
	claim := dispatch.DispatchTaskClaim{WorkerID: "worker-cpu", Labels: map[string]string{"type": "cpu"}}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			claimed, err := s.ClaimNext(ctx, claim)
			if err != nil {
				b.Fatal(err)
			}
			if claimed != nil {
				b.Fatalf("unexpected claim %q", claimed.Task.DAGRunID)
			}
		}
	})
}

// Idle pollers call ClaimNext on every fallback timer tick, so the empty
// store path must not build label keys or allocate at all.
func TestDispatchTaskStore_IdleClaimNextDoesNotAllocate(t *testing.T) {
	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	claim := dispatch.DispatchTaskClaim{
		WorkerID: "worker-idle",
		PollerID: "poller-idle",
		Labels:   map[string]string{"os": "linux", "arch": "amd64"},
		Owner:    dispatch.CoordinatorEndpoint{ID: "coord-a"},
	}

	claimed, err := s.ClaimNext(ctx, claim)
	require.NoError(t, err)
	require.Nil(t, claimed)

	allocs, err := minAllocsPerRun(200, func() error {
		claimed, err := s.ClaimNext(ctx, claim)
		if err != nil {
			return err
		}
		if claimed != nil {
			return errors.New("unexpected claim on empty store")
		}
		return nil
	})
	require.NoError(t, err)
	assert.Zero(t, allocs)
}

// minAllocsPerRun returns the lowest allocation count across several
// AllocsPerRun samples. GC and scheduler noise only inflate counts, so the
// minimum is the stable estimate.
func minAllocsPerRun(runs int, fn func() error) (float64, error) {
	const samples = 5
	best := math.MaxFloat64
	for range samples {
		var err error
		allocs := testing.AllocsPerRun(runs, func() {
			err = fn()
		})
		if err != nil {
			return 0, err
		}
		best = min(best, allocs)
	}
	return best, nil
}

func BenchmarkDispatchTaskStoreClaimNextIdle(b *testing.B) {
	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	claim := dispatch.DispatchTaskClaim{WorkerID: "worker-idle", Labels: map[string]string{"os": "linux", "arch": "amd64"}}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		claimed, err := s.ClaimNext(ctx, claim)
		if err != nil {
			b.Fatal(err)
		}
		if claimed != nil {
			b.Fatalf("unexpected claim %q", claimed.Task.DAGRunID)
		}
	}
}

func seedBenchmarkDispatchTasks(b *testing.B, ctx context.Context, s *store.DispatchTaskStore, count int, selector map[string]string, suffix string) {
	b.Helper()

	for i := range count {
		err := s.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID:       "run-bench-" + suffix + "-" + strconv.Itoa(i),
			Target:         "dag-bench",
			AttemptID:      "attempt-bench-" + suffix + "-" + strconv.Itoa(i),
			AttemptKey:     "attempt-key-bench-" + suffix + "-" + strconv.Itoa(i),
			WorkerSelector: selector,
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

type dispatchTaskRecord struct {
	Version      int                          `json:"version"`
	Task         *dispatch.DispatchTask       `json:"task"`
	TaskFileName string                       `json:"taskFileName"`
	EnqueuedAt   int64                        `json:"enqueuedAt"`
	ClaimToken   string                       `json:"claimToken,omitempty"`
	ClaimedAt    int64                        `json:"claimedAt,omitempty"`
	WorkerID     string                       `json:"workerId,omitempty"`
	PollerID     string                       `json:"pollerId,omitempty"`
	Owner        dispatch.CoordinatorEndpoint `json:"owner,omitzero"`
}

func putPendingDuplicateFromClaim(t *testing.T, col persis.Collection, claimToken string) {
	t.Helper()

	ctx := context.Background()
	claimRec, err := col.Get(ctx, "claims/claim_"+encodedKey(claimToken))
	require.NoError(t, err)

	var payload dispatchTaskRecord
	require.NoError(t, persis.Decode(claimRec, &payload))
	payload.ClaimToken = ""
	payload.ClaimedAt = 0
	payload.WorkerID = ""
	payload.PollerID = ""
	payload.Owner = dispatch.CoordinatorEndpoint{}
	if payload.Task != nil {
		payload.Task.Owner = dispatch.CoordinatorEndpoint{}
		payload.Task.ClaimToken = ""
		payload.Task.WorkerID = ""
	}
	data, err := persis.Encode(payload)
	require.NoError(t, err)

	now := time.Now().UTC()
	require.NoError(t, col.Put(ctx, &persis.Record{
		ID:        pendingRecordIDForTest(payload.TaskFileName),
		Data:      data,
		CreatedAt: now,
		UpdatedAt: now,
	}))
}

func putNewerPendingDuplicateFromClaim(t *testing.T, col persis.Collection, claimToken string) {
	t.Helper()

	ctx := context.Background()
	claimRec, err := col.Get(ctx, "claims/claim_"+encodedKey(claimToken))
	require.NoError(t, err)

	var payload dispatchTaskRecord
	require.NoError(t, persis.Decode(claimRec, &payload))
	payload.EnqueuedAt = time.Now().Add(time.Second).UTC().UnixMilli()
	payload.ClaimToken = ""
	payload.ClaimedAt = 0
	payload.WorkerID = ""
	payload.PollerID = ""
	payload.Owner = dispatch.CoordinatorEndpoint{}
	if payload.Task != nil {
		payload.Task.Owner = dispatch.CoordinatorEndpoint{}
		payload.Task.ClaimToken = ""
		payload.Task.WorkerID = ""
	}
	data, err := persis.Encode(payload)
	require.NoError(t, err)

	now := time.Now().UTC()
	require.NoError(t, col.Put(ctx, &persis.Record{
		ID:        pendingRecordIDForTest(payload.TaskFileName),
		Data:      data,
		CreatedAt: now,
		UpdatedAt: now,
	}))
}

func pendingRecordIDForTest(fileName string) string {
	return "pending/" + strings.TrimSuffix(filepath.Base(fileName), ".json")
}

func agePendingDispatchRecords(t *testing.T, col persis.Collection, age time.Duration) {
	t.Helper()

	ctx := context.Background()
	page, err := col.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	require.NotEmpty(t, page.Records)

	targetTime := time.Now().Add(-age).UTC()
	for _, rec := range page.Records {
		var payload dispatchTaskRecord
		require.NoError(t, persis.Decode(rec, &payload))
		payload.EnqueuedAt = targetTime.UnixMilli()
		data, err := persis.Encode(payload)
		require.NoError(t, err)

		rec.Data = data
		rec.CreatedAt = targetTime
		rec.UpdatedAt = targetTime
		require.NoError(t, col.Put(ctx, rec))
	}
}

func putPendingDispatchTaskRecord(
	t *testing.T,
	col persis.Collection,
	fileName string,
	task *dispatch.DispatchTask,
	enqueuedAt time.Time,
) {
	t.Helper()

	payload := dispatchTaskRecord{
		Version:      1,
		Task:         task,
		TaskFileName: fileName,
		EnqueuedAt:   enqueuedAt.UnixMilli(),
	}
	data, err := persis.Encode(payload)
	require.NoError(t, err)
	require.NoError(t, col.Put(context.Background(), &persis.Record{
		ID:        pendingRecordIDForTest(fileName),
		Data:      data,
		CreatedAt: enqueuedAt,
		UpdatedAt: enqueuedAt,
	}))
}

func putClaimDispatchTaskRecord(t *testing.T, col persis.Collection, claimToken string, payload dispatchTaskRecord) {
	t.Helper()

	data, err := persis.Encode(payload)
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, col.Put(context.Background(), &persis.Record{
		ID:        "claims/claim_" + encodedKey(claimToken),
		Data:      data,
		CreatedAt: now,
		UpdatedAt: now,
	}))
}

func rewritePendingDispatchRecords(t *testing.T, col persis.Collection, rewrite func(*dispatchTaskRecord)) {
	t.Helper()

	ctx := context.Background()
	page, err := col.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	require.NotEmpty(t, page.Records)

	now := time.Now().UTC()
	for _, rec := range page.Records {
		var payload dispatchTaskRecord
		require.NoError(t, persis.Decode(rec, &payload))
		rewrite(&payload)
		data, err := persis.Encode(payload)
		require.NoError(t, err)
		rec.Data = data
		rec.UpdatedAt = now
		require.NoError(t, col.Put(ctx, rec))
	}
}

func rewritePendingRecords(t *testing.T, col persis.Collection, rewrite func(*persis.Record)) {
	t.Helper()

	ctx := context.Background()
	page, err := col.List(ctx, persis.ListQuery{Prefix: "pending/"})
	require.NoError(t, err)
	require.NotEmpty(t, page.Records)

	for _, rec := range page.Records {
		rewrite(rec)
		require.NoError(t, col.Put(ctx, rec))
	}
}

func rewriteClaimDispatchRecord(t *testing.T, col persis.Collection, claimToken string, rewrite func(*dispatchTaskRecord)) {
	t.Helper()

	ctx := context.Background()
	rec, err := col.Get(ctx, "claims/claim_"+encodedKey(claimToken))
	require.NoError(t, err)

	var payload dispatchTaskRecord
	require.NoError(t, persis.Decode(rec, &payload))
	rewrite(&payload)
	data, err := persis.Encode(payload)
	require.NoError(t, err)
	rec.Data = data
	rec.UpdatedAt = time.Now().UTC()
	require.NoError(t, col.Put(ctx, rec))
}

func waitDispatchIndexReconcileInterval() {
	time.Sleep(10 * time.Millisecond)
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()

	data, err := json.Marshal(value)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

func encodedKey(input string) string {
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])
}

type countingRecordIDsCollection struct {
	persis.Collection
	gets      atomic.Int64
	lists     atomic.Int64
	recordIDs atomic.Int64
}

func newCountingRecordIDsCollection(col persis.Collection) *countingRecordIDsCollection {
	return &countingRecordIDsCollection{Collection: col}
}

func (c *countingRecordIDsCollection) Get(ctx context.Context, id string) (*persis.Record, error) {
	c.gets.Add(1)
	return c.Collection.Get(ctx, id)
}

func (c *countingRecordIDsCollection) List(ctx context.Context, q persis.ListQuery) (*persis.Page, error) {
	c.lists.Add(1)
	return c.Collection.List(ctx, q)
}

func (c *countingRecordIDsCollection) RecordIDs(ctx context.Context, prefix string) ([]string, error) {
	c.recordIDs.Add(1)

	type recordIDsCollection interface {
		RecordIDs(context.Context, string) ([]string, error)
	}
	if idCol, ok := c.Collection.(recordIDsCollection); ok {
		return idCol.RecordIDs(ctx, prefix)
	}

	q := persis.ListQuery{Prefix: prefix}
	var ids []string
	for {
		page, err := c.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, rec := range page.Records {
			ids = append(ids, rec.ID)
		}
		if page.NextCursor == "" {
			return ids, nil
		}
		q.Cursor = page.NextCursor
	}
}

func (c *countingRecordIDsCollection) Reset() {
	c.gets.Store(0)
	c.lists.Store(0)
	c.recordIDs.Store(0)
}

func (c *countingRecordIDsCollection) GetCount() int64 {
	return c.gets.Load()
}

func (c *countingRecordIDsCollection) ListCount() int64 {
	return c.lists.Load()
}

func (c *countingRecordIDsCollection) RecordIDsCount() int64 {
	return c.recordIDs.Load()
}

type disappearingRecordGetCollection struct {
	persis.Collection
	prefix  string
	removed atomic.Bool
}

func (c *disappearingRecordGetCollection) Get(ctx context.Context, id string) (*persis.Record, error) {
	if strings.HasPrefix(id, c.prefix) && c.removed.CompareAndSwap(false, true) {
		if err := c.Delete(ctx, id); err != nil {
			return nil, err
		}
		return nil, persis.ErrNotFound
	}
	return c.Collection.Get(ctx, id)
}

type conflictingPendingDeleteCollection struct {
	persis.Collection
	conflicted atomic.Bool
}

func (c *conflictingPendingDeleteCollection) CompareAndDelete(ctx context.Context, expected *persis.Record) error {
	if strings.HasPrefix(expected.ID, "pending/") && c.conflicted.CompareAndSwap(false, true) {
		return persis.ErrConflict
	}
	return c.Collection.CompareAndDelete(ctx, expected)
}

type opaqueCollection struct {
	persis.Collection
}

type transitioningListCollection struct {
	persis.Collection
	afterFirstPending func()
	afterClaims       func()
	pendingLists      atomic.Int32
}

func (c *transitioningListCollection) List(ctx context.Context, q persis.ListQuery) (*persis.Page, error) {
	page, err := c.Collection.List(ctx, q)
	if err != nil || q.Cursor != "" {
		return page, err
	}

	switch q.Prefix {
	case "pending/":
		if c.pendingLists.Add(1) == 1 {
			c.afterFirstPending()
		}
	case "claims/":
		c.afterClaims()
	}
	return page, nil
}

// A queue's outstanding tasks count apart from another project's tasks in a
// queue of the same name.
func TestDispatchTaskStore_CountOutstandingByQueueKeepsProjectsApart(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	weather := dispatch.ProjectScope{ID: "weather"}
	require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
		DAGRunID: "run-weather", Target: "dag-a", QueueName: "queue-a", AttemptID: "attempt-weather",
		AttemptKey: "key-weather", Project: weather,
	}))

	count, err := s.CountOutstandingByQueue(ctx, dispatch.ProjectScope{}, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Zero(t, count)
	count, err = s.CountOutstandingByQueue(ctx, weather, "queue-a", time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

// A worker that does not run every project's tasks claims only the default
// project's own DAGs' tasks, even after it polled with nothing to claim.
func TestDispatchTaskStore_ClaimsProjectTaskOnlyWithProjects(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := store.NewDispatchTaskStore(testutil.NewMemoryBackend().Collection("dispatch_tasks"))
	for _, scope := range []dispatch.ProjectScope{{ID: "weather"}, {Library: true}} {
		require.NoError(t, s.Enqueue(ctx, &dispatch.DispatchTask{
			DAGRunID: "run-" + scope.ID, Target: "dag-a", AttemptID: "attempt-" + scope.ID, AttemptKey: "key-" + scope.ID,
			Project: scope,
		}))
	}

	claimed, err := s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-a"})
	require.NoError(t, err)
	assert.Nil(t, claimed)

	for range 2 {
		claimed, err = s.ClaimNext(ctx, dispatch.DispatchTaskClaim{WorkerID: "worker-a", PollerID: "poller-b", Projects: true})
		require.NoError(t, err)
		require.NotNil(t, claimed)
		assert.NotZero(t, claimed.Task.Project)
	}
}
