// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type slowRetryCollection struct {
	persis.Collection
	started chan struct{}
	resume  chan struct{}
}

func (c slowRetryCollection) List(ctx context.Context, q persis.ListQuery) (*persis.Page, error) {
	close(c.started)
	<-c.resume
	return c.Collection.List(ctx, q)
}

func TestLiveRetryNamespaceScans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	slow := slowRetryCollection{file.NewCollection(t.TempDir()), make(chan struct{}), make(chan struct{})}
	defaults := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{LiveRetries: slow})
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{LiveRetries: file.NewCollection(t.TempDir())})
	recipient := liveRetryRecipient{"worker", ir.NewDAGRunRef("root", "run")}
	req := dagrun.LiveRetry{ID: uuid.NewString(), Root: recipient.root, OwnerWorker: recipient.worker, State: dagrun.LiveRetryPending}
	require.NoError(t, repo.LiveRetryInbox().Create(ctx, req))
	other := context.WithValue(ctx, scopedStoresKey{}, scopedStores{scope: dispatch.NamespaceScope{ID: "other"}, stores: &NamespaceStores{DAGRunRepository: repo}})

	var cache liveRetryCache
	done := make(chan struct{})
	go func() {
		defer close(done)
		cache.pending(ctx, defaults.LiveRetryInbox(), recipient)
	}()
	<-slow.started
	defer func() {
		close(slow.resume)
		<-done
	}()
	ready := make(chan []dagrun.LiveRetry, 1)
	go func() {
		ready <- cache.pending(other, repo.LiveRetryInbox(), recipient)
	}()
	select {
	case got := <-ready:
		require.Len(t, got, 1)
		require.Equal(t, req.ID, got[0].ID)
	case <-time.After(time.Second):
		t.Fatal("a slow inbox blocked a different namespace's heartbeat")
	}
}

type liveRetryLeaseReads struct {
	*store.DAGRunLeaseStore
	readErr error
}

func (s *liveRetryLeaseReads) Get(ctx context.Context, key string) (*dispatch.DAGRunLease, error) {
	if s.readErr != nil {
		return nil, s.readErr
	}
	return s.DAGRunLeaseStore.Get(ctx, key)
}

type liveRetryClaimSync struct {
	persis.Collection
	fail bool
}

func (s *liveRetryClaimSync) CompareAndSwap(ctx context.Context, id string, before, after []byte) error {
	if err := s.Collection.CompareAndSwap(ctx, id, before, after); err != nil {
		return err
	}
	if s.fail {
		return errors.New("claim sync failed")
	}
	return nil
}

func TestLiveRetryCarrierAndStop(t *testing.T) {
	t.Parallel()
	for _, stopped := range []string{"lease", "root lease", "root", "owner", "carrier"} {
		t.Run(stopped, func(t *testing.T) {
			testLiveRetryCarrierAndStop(t, stopped)
		})
	}
}

func testLiveRetryCarrierAndStop(t *testing.T, stopped string) {
	t.Helper()
	ctx := t.Context()
	root := ir.NewDAGRunRef("root", "root")
	carrier := ir.NewDAGRunRef("carrier", "carrier")
	nested := ir.NewDAGRunRef("local", "local")
	sibling := ir.NewDAGRunRef("sibling", "sibling")
	leaf := ir.NewDAGRunRef("leaf", "leaf")
	dir := t.TempDir()
	records := &liveRetryClaimSync{Collection: file.NewCollection(filepath.Join(dir, ".live-retries"))}
	repo := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{LiveRetries: records})
	write := func(ref, parent ir.DAGRunRef, claimKey string, state ir.Status) string {
		opts := persis.DAGRunCreateAttemptOptions{}
		if ref != root {
			opts.RootDAGRun = root
		}
		now := time.Now()
		attempt, err := repo.CreateAttempt(ctx, &ir.DAG{Name: ref.Name}, now, ref.ID, opts)
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		defer func() { require.NoError(t, attempt.Close(ctx)) }()
		status := ir.DAGRunStatus{
			Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Parent: parent,
			Root: opts.RootDAGRun, WorkerID: "worker", ClaimKey: claimKey, Status: state,
		}
		if ref == nested {
			// A coordinator can bootstrap the file for an in-process
			// worker child with a separate storage attempt ID.
			status.AttemptID = "reported-local-attempt"
		}
		if state == ir.Failed {
			status.FinishedAt = now.Format(time.RFC3339)
			status.Nodes = []*ir.Node{{Step: ir.Step{Name: "work"}, Status: ir.NodeFailed}}
		}
		require.NoError(t, attempt.Write(ctx, status))
		return status.AttemptID
	}
	rootID := write(root, ir.DAGRunRef{}, "root-lease", ir.Running)
	carrierID := write(carrier, root, "carrier-lease", ir.Running)
	siblingID := write(sibling, root, "sibling-lease", ir.Running)
	nestedID := write(nested, carrier, "carrier-lease", ir.Running)
	leafID := write(leaf, nested, "", ir.Failed)

	leases := &liveRetryLeaseReads{DAGRunLeaseStore: store.NewDAGRunLeaseStore(file.NewCollection(filepath.Join(dir, "leases")))}
	now := time.Now().UnixMilli()
	for _, lease := range []dispatch.DAGRunLease{
		{DAGRun: sibling, AttemptKey: "sibling-lease", AttemptID: siblingID, StopRequested: true},
		{DAGRun: carrier, AttemptKey: "carrier-lease", AttemptID: carrierID},
		{DAGRun: root, AttemptKey: "root-lease", AttemptID: rootID},
	} {
		lease.Root, lease.WorkerID, lease.CertificateID = root, "worker", "test-cert"
		lease.ClaimToken = lease.AttemptKey + "-token"
		lease.LastHeartbeatAt, lease.ClaimedAt = now, now
		require.NoError(t, leases.Upsert(ctx, lease))
	}
	h := NewHandler(HandlerConfig{DAGRunRepository: repo, DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute})
	defer h.Close(ctx)
	inbox := repo.LiveRetryInbox()
	makeRequest := func(owner ir.DAGRunRef, attempt string) dagrun.LiveRetry {
		req := dagrun.LiveRetry{
			ID: uuid.NewString(), Root: root, RootAttempt: rootID, Owner: owner, OwnerAttempt: attempt,
			OwnerWorker: "worker", TargetAttempt: leafID, State: dagrun.LiveRetryPending,
			Path: dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "fanout", RunID: leaf.ID}}, Step: "work"},
		}
		require.NoError(t, inbox.Create(ctx, req))
		return req
	}
	transitionWithToken := func(ctx context.Context, id, lease, token string, decision coordinatorv1.LiveRetryDecision) error {
		_, err := h.TransitionLiveRetry(ctx, &coordinatorv1.TransitionLiveRetryRequest{
			WorkerId: "worker", Offer: &coordinatorv1.LiveRetryOffer{Id: id, AttemptKey: lease}, Decision: decision, ClaimToken: token,
		})
		return err
	}
	transition := func(ctx context.Context, id, lease string, decision coordinatorv1.LiveRetryDecision) error {
		return transitionWithToken(ctx, id, lease, lease+"-token", decision)
	}
	const (
		claim   = coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CLAIM
		accept  = coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_ACCEPT
		confirm = coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_CONFIRM
	)

	local := makeRequest(nested, nestedID)
	running := func(ref ir.DAGRunRef, key string) *coordinatorv1.RunningTask {
		return &coordinatorv1.RunningTask{
			DagName: ref.Name, DagRunId: ref.ID, RootDagRunName: root.Name, RootDagRunId: root.ID, AttemptKey: key,
		}
	}
	stale := time.Now().Add(-time.Hour).UnixMilli()
	for _, lease := range []dispatch.DAGRunLease{
		{AttemptKey: "stale-lease", WorkerID: "worker", LastHeartbeatAt: stale},
		{AttemptKey: "foreign-lease", WorkerID: "other", LastHeartbeatAt: now},
	} {
		lease.Root, lease.DAGRun, lease.AttemptID, lease.ClaimedAt = root, carrier, carrierID, lease.LastHeartbeatAt
		require.NoError(t, leases.Upsert(ctx, lease))
	}
	invalid := []*coordinatorv1.RunningTask{
		running(sibling, "carrier-lease"), running(carrier, "missing-lease"),
		running(carrier, "stale-lease"), running(carrier, "foreign-lease"), running(sibling, "sibling-lease"),
	}
	for _, token := range []string{"", "sibling-lease-token"} {
		tasks := []*coordinatorv1.RunningTask{running(carrier, "carrier-lease")}
		require.Empty(t, h.liveRetryOffers(ctx, "worker", true, tasks, []string{token}))
		require.Empty(t, h.liveRetryOffers(ctx, "worker", false, tasks, []string{token}))
		require.Equal(t, codes.PermissionDenied, status.Code(transitionWithToken(ctx, local.ID, "carrier-lease", token, claim)))
	}
	tokens := []string{"carrier-lease-token", "", "", "", "sibling-lease-token"}
	require.Empty(t, h.liveRetryOffers(ctx, "worker", true, invalid, tokens))
	h.liveRetryOffers(ctx, "worker", false, invalid, tokens)
	untouched, err := inbox.Get(ctx, root, local.ID)
	require.NoError(t, err)
	require.Equal(t, dagrun.LiveRetryPending, untouched.State)

	for _, tasks := range [][]*coordinatorv1.RunningTask{
		{running(sibling, "sibling-lease"), running(carrier, "carrier-lease")},
		{running(carrier, "carrier-lease"), running(sibling, "sibling-lease")},
	} {
		offers := h.liveRetryOffers(ctx, "worker", true, tasks, []string{tasks[0].AttemptKey + "-token", tasks[1].AttemptKey + "-token"})
		require.Len(t, offers, 1)
		require.Equal(t, local.ID, offers[0].Id)
		require.Equal(t, nestedID, offers[0].OwnerAttemptId)
		require.Empty(t, offers[0].AttemptKey)
	}

	require.ErrorContains(t, transition(ctx, local.ID, "sibling-lease", claim), "does not carry")
	require.ErrorContains(t, transition(ctx, local.ID, "root-lease", claim), "does not carry")
	records.fail = true
	require.Equal(t, codes.Unavailable, status.Code(transition(ctx, local.ID, "carrier-lease", claim)))
	records.fail = false
	require.NoError(t, transition(ctx, local.ID, "carrier-lease", claim))
	reject := coordinatorv1.LiveRetryDecision_LIVE_RETRY_DECISION_REJECT
	require.Equal(t, codes.PermissionDenied, status.Code(transitionWithToken(ctx, local.ID, "carrier-lease", "", reject)))
	require.Error(t, transition(ctx, local.ID, "sibling-lease", accept))
	require.NoError(t, transition(ctx, local.ID, "carrier-lease", accept))
	require.Equal(t, codes.PermissionDenied, status.Code(transitionWithToken(ctx, local.ID, "carrier-lease", "", confirm)))

	direct := makeRequest(carrier, carrierID)
	require.NoError(t, transition(ctx, direct.ID, "carrier-lease", claim))
	pending := direct
	if stopped != "lease" && stopped != "root lease" {
		// Use an in-process owner to distinguish its stop from its carrier.
		pending = makeRequest(nested, nestedID)
		require.NoError(t, transition(ctx, pending.ID, "carrier-lease", claim))
	}
	var stopErr error
	beforePublish := persis.WithWriteGuard(ctx, func() error {
		if stopped == "lease" || stopped == "root lease" {
			var marked bool
			key := "carrier-lease"
			if stopped == "root lease" {
				key = "root-lease"
			}
			marked, stopErr = leases.RequestStop(ctx, key, "test-cert")
			if stopErr == nil && !marked {
				stopErr = errors.New("carrier lease was not marked")
			}
			return stopErr
		}
		var attempt dagrun.Attempt
		switch stopped {
		case "root":
			attempt, stopErr = repo.FindAttempt(ctx, root)
		case "owner":
			attempt, stopErr = repo.FindSubAttempt(ctx, root, nested.ID)
		case "carrier":
			attempt, stopErr = repo.FindSubAttempt(ctx, root, carrier.ID)
		}
		if stopErr == nil {
			stopErr = attempt.Abort(ctx)
		}
		return stopErr
	})
	err = transition(beforePublish, pending.ID, "carrier-lease", accept)
	require.NoError(t, stopErr)
	require.ErrorContains(t, err, "stopping")
	answer, err := inbox.Get(ctx, root, pending.ID)
	require.NoError(t, err)
	require.Equal(t, dagrun.LiveRetryClaimed, answer.State)

	// A stop after authorization does not turn a committed delivery into a
	// rejection or prevent the worker from replaying a lost response.
	require.NoError(t, transition(ctx, local.ID, "carrier-lease", accept))
	require.Equal(t, codes.FailedPrecondition, status.Code(transition(ctx, pending.ID, "carrier-lease", confirm)))
	require.Equal(t, codes.PermissionDenied, status.Code(transition(ctx, local.ID, "missing-lease", confirm)))
	leases.readErr = errors.New("stale file handle")
	require.Equal(t, codes.Unavailable, status.Code(transition(ctx, local.ID, "carrier-lease", confirm)))
	leases.readErr = nil
	writeFailure := persis.WithWriteGuard(ctx, func() error { return errors.New("storage unavailable") })
	require.Equal(t, codes.Unavailable, status.Code(transition(writeFailure, local.ID, "carrier-lease", confirm)))
	require.NoError(t, transition(ctx, local.ID, "carrier-lease", confirm))
}
