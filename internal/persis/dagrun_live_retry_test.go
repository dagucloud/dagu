// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestLiveRetryAdmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	open := func() *persis.LiveRetryInbox {
		return testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{
			LiveRetries: file.NewCollection(filepath.Join(dir, ".live-retries")),
		}).LiveRetryInbox()
	}
	first, second := open(), open()
	req := dagrun.LiveRetry{
		ID: "first", Root: ir.NewDAGRunRef("root", "run"), State: dagrun.LiveRetryPending,
		Path: dagrun.RetryPath{Hops: []dagrun.RetryHop{{RunID: "child"}}, Step: "work"},
	}

	// A second frontend must not publish another request for the same leaf
	// through a different owner, even when both start with an empty inbox.
	other := req
	other.ID, other.OwnerWorker = "second", "worker"
	other.Path.Hops = []dagrun.RetryHop{{RunID: "middle"}, {RunID: "child"}}
	start, errs := make(chan struct{}), make(chan error, 2)
	for inbox, request := range map[*persis.LiveRetryInbox]dagrun.LiveRetry{first: req, second: other} {
		go func() {
			<-start
			_, err := inbox.Submit(ctx, request)
			errs <- err
		}()
	}
	close(start)
	a, b := <-errs, <-errs
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a)
	require.ErrorIs(t, b, persis.ErrLiveRetryPending)
	pending, err := second.Pending(ctx, req.Root)
	require.NoError(t, err)
	require.Len(t, pending, 1)

	// One step name on different child runs must not collide. Eight
	// outstanding requests exhaust only this root's capacity.
	for i := 1; i < 8; i++ {
		child := req
		child.ID = fmt.Sprintf("request-%d", i)
		child.Path.Hops = []dagrun.RetryHop{{RunID: fmt.Sprintf("child-%d", i)}}
		_, err := first.Submit(ctx, child)
		require.NoError(t, err)
	}
	next := req
	next.ID, next.Path.Step = "next", "other"
	_, err = second.Submit(ctx, next)
	require.ErrorIs(t, err, persis.ErrLiveRetryLimit)
	_, err = first.Get(ctx, req.Root, next.ID)
	require.ErrorIs(t, err, persis.ErrNotFound)
	isolated := next
	isolated.Root.ID = "other"
	_, err = second.Submit(ctx, isolated)
	require.NoError(t, err)

	// The first waiter vanished. A terminal record frees room even when
	// it is retained for replay, but a claim is still outstanding.
	_, err = first.Claim(ctx, req.Root, "request-1", "", "")
	require.NoError(t, err)
	_, err = second.Submit(ctx, next)
	require.ErrorIs(t, err, persis.ErrLiveRetryLimit)
	_, err = first.RejectClaim(ctx, req.Root, "request-1", "", "", "owner stopped")
	require.NoError(t, err)
	_, err = second.Submit(ctx, next)
	require.NoError(t, err)
}

func TestLiveRetryAdmissionExpiry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	inbox := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{
		LiveRetries: file.NewCollection(filepath.Join(dir, ".live-retries")),
	}).LiveRetryInbox()
	req := dagrun.LiveRetry{
		ID: "expired", Root: ir.NewDAGRunRef("root", "run"), State: dagrun.LiveRetryPending,
		Path:      dagrun.RetryPath{Hops: []dagrun.RetryHop{{RunID: "child"}}, Step: "work"},
		CreatedAt: time.Now().Add(-time.Minute),
	}
	release, err := inbox.Submit(ctx, req)
	require.NoError(t, err)
	req.ID, req.CreatedAt = "current", time.Time{}
	_, err = inbox.Submit(ctx, req)
	require.NoError(t, err)
	release() // A late waiter cannot free a replacement's slot.
	req.ID = "duplicate"
	_, err = inbox.Submit(ctx, req)
	require.ErrorIs(t, err, persis.ErrLiveRetryPending)
}

type failingRetryCreate struct {
	persis.Collection
	publish bool
}

func (c failingRetryCreate) Create(ctx context.Context, rec *persis.Record) error {
	if filepath.Base(rec.ID) != "failing" || strings.HasPrefix(rec.ID, "pending/") {
		return c.Collection.Create(ctx, rec)
	}
	if c.publish {
		if err := c.Collection.Create(ctx, rec); err != nil {
			return err
		}
	}
	return errors.New("retry write failed")
}

func TestLiveRetryAdmissionFailure(t *testing.T) {
	t.Parallel()
	for _, publish := range []bool{false, true} {
		t.Run(fmt.Sprintf("published=%t", publish), func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			inbox := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{
				LiveRetries: failingRetryCreate{file.NewCollection(filepath.Join(dir, ".live-retries")), publish},
			}).LiveRetryInbox()
			req := dagrun.LiveRetry{
				ID: "failing", Root: ir.NewDAGRunRef("root", "run"), State: dagrun.LiveRetryPending,
				Path: dagrun.RetryPath{Hops: []dagrun.RetryHop{{RunID: "child"}}, Step: "work"},
			}
			_, err := inbox.Submit(ctx, req)
			require.ErrorContains(t, err, "retry write failed")
			req.ID = "replacement"
			_, err = inbox.Submit(ctx, req)
			if publish {
				require.ErrorIs(t, err, persis.ErrLiveRetryPending)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestLiveRetryClaimRace(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "runs")
	first := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{LiveRetries: file.NewCollection(filepath.Join(dir, ".live-retries"))}).LiveRetryInbox()
	second := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{LiveRetries: file.NewCollection(filepath.Join(dir, ".live-retries"))}).LiveRetryInbox()
	ctx := t.Context()
	req := dagrun.LiveRetry{
		ID: "claim-race", Root: ir.NewDAGRunRef("root", "run"), State: dagrun.LiveRetryPending,
	}
	require.NoError(t, first.Create(ctx, req))
	start, results := make(chan struct{}), make(chan error, 2)
	go func() {
		<-start
		_, err := first.Claim(ctx, req.Root, req.ID, "", "")
		results <- err
	}()
	go func() {
		<-start
		_, err := second.Reject(ctx, req.Root, req.ID, "", dagrun.LiveRetryPending, "")
		results <- err
	}()
	close(start)
	one, two := <-results, <-results
	if one == nil {
		require.ErrorIs(t, two, persis.ErrConflict)
	} else {
		require.ErrorIs(t, one, persis.ErrConflict)
		require.NoError(t, two)
	}
	observed, err := first.Get(ctx, req.Root, req.ID)
	require.NoError(t, err)
	require.Contains(t, []dagrun.LiveRetryState{dagrun.LiveRetryClaimed, dagrun.LiveRetryRejected}, observed.State)
}

type retryScan struct {
	persis.Collection
	listed int
}

func (s *retryScan) List(ctx context.Context, q persis.ListQuery) (*persis.Page, error) {
	page, err := s.Collection.List(ctx, q)
	if err == nil {
		s.listed += len(page.Records)
	}
	return page, err
}

func TestLiveRetryOfferScan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	records := &retryScan{Collection: file.NewCollection(t.TempDir())}
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{LiveRetries: records})
	inbox := repo.LiveRetryInbox()
	req := dagrun.LiveRetry{ID: "claimed", Root: ir.NewDAGRunRef("root", "id"), State: dagrun.LiveRetryPending, OwnerWorker: "worker"}
	require.NoError(t, inbox.Create(ctx, req))
	_, err := inbox.Claim(ctx, req.Root, req.ID, "worker", "lease")
	require.NoError(t, err)
	require.NoError(t, inbox.Create(ctx, dagrun.LiveRetry{
		ID: "confirmed", Root: req.Root, State: dagrun.LiveRetryAccepted, OwnerWorker: "worker", CarrierAttemptKey: "lease",
	}))
	req.ID = "rejected"
	require.NoError(t, inbox.Create(ctx, req))
	_, err = inbox.Reject(ctx, req.Root, req.ID, "worker", dagrun.LiveRetryPending, "stopped")
	require.NoError(t, err)
	req.ID = "pending"
	require.NoError(t, inbox.Create(ctx, req))
	offers, err := inbox.Pending(ctx, ir.DAGRunRef{})
	require.NoError(t, err)
	require.Len(t, offers, 1)
	require.Equal(t, "pending", offers[0].ID)
	require.Equal(t, 1, records.listed)
	require.NoError(t, inbox.Confirm(ctx, req.Root, "confirmed", "worker", "lease"))
}

// A directory sync can fail after the replacement is already visible.
type failedRetrySync struct {
	persis.Collection
	err       error
	published func()
	skipFirst bool
}

func (c *failedRetrySync) CompareAndSwap(ctx context.Context, id string, expected, next []byte) error {
	if err := c.Collection.CompareAndSwap(ctx, id, expected, next); err != nil {
		return err
	}
	if c.skipFirst {
		c.skipFirst = false
		return nil
	}
	if c.published != nil {
		c.published()
	}
	return c.err
}

func TestLiveRetryDeadlines(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "runs")
	newRepo := func() *persis.DAGRunRepository {
		return testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{
			LiveRetries: file.NewCollection(filepath.Join(dir, ".live-retries")),
		})
	}
	repo := newRepo()
	writer, reader := repo.LiveRetryInbox(), newRepo().LiveRetryInbox()
	root := ir.NewDAGRunRef("root", "root-id")
	now := time.Now()
	rootAttempt, err := repo.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, now, root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, rootAttempt.Open(ctx))
	defer func() { require.NoError(t, rootAttempt.Close(ctx)) }()
	require.NoError(t, rootAttempt.Write(ctx, ir.DAGRunStatus{
		Name: root.Name, DAGRunID: root.ID, AttemptID: rootAttempt.ID(), Status: ir.Running,
	}))
	child, err := repo.CreateAttempt(ctx, &ir.DAG{Name: "child"}, now, "child-id", persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	require.NoError(t, child.Open(ctx))
	defer func() { require.NoError(t, child.Close(ctx)) }()
	const childAttempt = "reported-child-attempt"
	require.NoError(t, child.Write(ctx, ir.DAGRunStatus{
		Name: "child", DAGRunID: "child-id", Root: root, Parent: root, AttemptID: childAttempt,
		Status: ir.Failed, FinishedAt: now.Format(time.RFC3339),
		Nodes: []*ir.Node{{Step: ir.Step{Name: "work"}, Status: ir.NodeFailed}},
	}))

	task := persis.LiveRetryCarrier{}
	req := dagrun.LiveRetry{
		Root: root, Owner: root, RootAttempt: rootAttempt.ID(), OwnerAttempt: rootAttempt.ID(),
		TargetAttempt: childAttempt, OwnerWorker: "worker", State: dagrun.LiveRetryPending, CreatedAt: now,
		Path: dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "fanout", RunID: "child-id"}}, Step: "work"},
	}

	t.Run("replacement owner", func(t *testing.T) {
		stale := req
		stale.ID, stale.OwnerWorker, stale.OwnerAttempt = "old-owner", "", "previous"
		require.NoError(t, writer.Create(ctx, stale))
		var owners dagrun.LiveRetryRegistry
		defer owners.Register(ctx, root, root, req.OwnerAttempt, func(context.Context, dagrun.LiveRetryDelivery) error {
			t.Fatal("replacement owner received an earlier attempt's request")
			return nil
		})()
		writer.Deliver(ctx, stale, &owners)
		answer, err := reader.Get(ctx, root, stale.ID)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryRejected, answer.State)
		require.Equal(t, dagrun.LiveRetryOwnerGone, answer.Reason)
	})

	t.Run("local confirmation sync failure", func(t *testing.T) {
		req := req
		req.ID, req.OwnerWorker = "local", ""
		require.NoError(t, writer.Create(ctx, req))
		records := &failedRetrySync{Collection: file.NewCollection(filepath.Join(dir, ".live-retries"))}
		inbox := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{LiveRetries: records}).LiveRetryInbox()
		var owners dagrun.LiveRetryRegistry
		scheduled := 0
		defer owners.Register(ctx, root, root, req.OwnerAttempt, func(ctx context.Context, delivery dagrun.LiveRetryDelivery) error {
			if err := delivery.Accept(ctx); err != nil {
				return err
			}
			scheduled++
			records.err = errors.New("directory sync failed")
			return nil
		})()
		inbox.Deliver(ctx, req, &owners)
		inbox.Deliver(ctx, req, &owners)
		require.Equal(t, 1, scheduled)
		answer, err := reader.Get(ctx, root, req.ID)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryAccepted, answer.State)
	})

	t.Run("expired offer", func(t *testing.T) {
		req := req
		req.ID, req.PickupDeadline = "expired", now.Add(-time.Second)
		require.NoError(t, writer.Create(ctx, req))
		pending, err := reader.Pending(ctx, root)
		require.NoError(t, err)
		require.Empty(t, pending)
		_, err = reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.ErrorContains(t, err, dagrun.LiveRetryPickupTimeout)
	})

	t.Run("expired decision", func(t *testing.T) {
		req := req
		req.ID, req.State, req.CarrierAttemptKey = "stale-claim", dagrun.LiveRetryClaimed, "carrier"
		req.DecisionDeadline = now.Add(-time.Second)
		require.NoError(t, writer.Create(ctx, req))
		require.ErrorContains(t, reader.Accept(ctx, root, req.ID, "worker", "carrier", task), dagrun.LiveRetryOwnerGone)
	})

	t.Run("lost replies", func(t *testing.T) {
		req := req
		req.ID = "lost"
		require.NoError(t, writer.Create(ctx, req))
		_, err := reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		_, err = writer.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		_, err = writer.Claim(ctx, root, req.ID, "worker", "sibling")
		require.ErrorIs(t, err, persis.ErrConflict)
		require.ErrorIs(t, writer.Accept(ctx, root, req.ID, "worker", "sibling", task), persis.ErrConflict)
		require.NoError(t, reader.Accept(ctx, root, req.ID, "worker", "carrier", task))
		observed, err := writer.Get(ctx, root, req.ID)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryAuthorized, observed.State)
		_, err = writer.Reject(ctx, root, req.ID, "worker", dagrun.LiveRetryClaimed, "timed out")
		require.ErrorIs(t, err, persis.ErrConflict)
		require.NoError(t, writer.Accept(ctx, root, req.ID, "worker", "carrier", persis.LiveRetryCarrier{Check: func() error {
			return errors.New("authorization was already committed")
		}}))
		require.ErrorIs(t, reader.Confirm(ctx, root, req.ID, "worker", "sibling"), persis.ErrConflict)
		require.NoError(t, reader.Confirm(ctx, root, req.ID, "worker", "carrier"))
		require.NoError(t, writer.Confirm(ctx, root, req.ID, "worker", "carrier"))
	})

	t.Run("failed authorization sync", func(t *testing.T) {
		req := req
		req.ID = "failed-sync"
		require.NoError(t, writer.Create(ctx, req))
		_, err := reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		records := &failedRetrySync{
			Collection: file.NewCollection(filepath.Join(dir, ".live-retries")),
			err:        errors.New("directory sync failed"),
		}
		inbox := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{LiveRetries: records}).LiveRetryInbox()
		require.ErrorIs(t, inbox.Accept(ctx, root, req.ID, "worker", "carrier", task), records.err)
		_, err = reader.RejectClaim(ctx, root, req.ID, "worker", "carrier", "not scheduled")
		require.NoError(t, err)
		stored, err := writer.Get(ctx, root, req.ID)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryRejected, stored.State)
	})

	t.Run("decision visible after durable authorization", func(t *testing.T) {
		req := req
		req.ID = "decision-sync"
		require.NoError(t, writer.Create(ctx, req))
		_, err := reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		records := &failedRetrySync{
			Collection: file.NewCollection(filepath.Join(dir, ".live-retries")),
			err:        errors.New("decision sync failed"),
			skipFirst:  true,
		}
		inbox := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{LiveRetries: records}).LiveRetryInbox()
		require.NoError(t, inbox.Accept(ctx, root, req.ID, "worker", "carrier", task))
		require.NoError(t, reader.Confirm(ctx, root, req.ID, "worker", "carrier"))
	})

	for _, failReplay := range []bool{false, true} {
		t.Run(fmt.Sprintf("concurrent authorization replay fails=%t", failReplay), func(t *testing.T) {
			req := req
			req.ID = fmt.Sprintf("replayed-sync-%t", failReplay)
			require.NoError(t, writer.Create(ctx, req))
			_, err := reader.Claim(ctx, root, req.ID, "worker", "carrier")
			require.NoError(t, err)
			records := &failedRetrySync{
				Collection: file.NewCollection(filepath.Join(dir, ".live-retries")),
				err:        errors.New("directory sync failed"),
			}
			inbox := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{LiveRetries: records}).LiveRetryInbox()
			replay := reader
			if failReplay {
				replay = inbox
			}
			result := make(chan error, 1)
			records.published = func() {
				records.published = nil
				// Let the replay read the first publication before sync fails.
				checked := make(chan struct{})
				go func() {
					guarded := persis.WithWriteGuard(ctx, func() error {
						select {
						case <-checked:
						default:
							close(checked)
						}
						return nil
					})
					result <- replay.Accept(guarded, root, req.ID, "worker", "carrier", task)
				}()
				select {
				case <-checked:
				case err := <-result:
					t.Fatalf("replay skipped admission: %v", err)
				case <-time.After(3 * time.Second):
					t.Fatal("replay did not reach admission")
				}
			}
			require.ErrorIs(t, inbox.Accept(ctx, root, req.ID, "worker", "carrier", task), records.err)
			err = <-result
			if failReplay {
				require.ErrorIs(t, err, records.err)
				_, err = writer.RejectClaim(ctx, root, req.ID, "worker", "carrier", "not scheduled")
				require.NoError(t, err)
			} else {
				require.NoError(t, err)
				_, err = writer.RejectClaim(ctx, root, req.ID, "worker", "carrier", "not scheduled")
				require.ErrorIs(t, err, persis.ErrConflict)
				require.NoError(t, reader.Confirm(ctx, root, req.ID, "worker", "carrier"))
			}
		})
	}

	t.Run("authorization races expiration", func(t *testing.T) {
		req := req
		req.ID = "race"
		require.NoError(t, writer.Create(ctx, req))
		_, err := reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		start, result := make(chan struct{}), make(chan error, 2)
		go func() {
			<-start
			result <- reader.Accept(ctx, root, req.ID, "worker", "carrier", task)
		}()
		go func() {
			<-start
			_, err := writer.Reject(ctx, root, req.ID, "worker", dagrun.LiveRetryClaimed, "timed out")
			result <- err
		}()
		close(start)
		first, second := <-result, <-result
		if first == nil {
			require.ErrorIs(t, second, persis.ErrConflict)
		} else {
			require.ErrorIs(t, first, persis.ErrConflict)
			require.NoError(t, second)
		}
	})
	t.Run("claim expires at publication", func(t *testing.T) {
		req := req
		req.ID = "delayed-claim"
		req.PickupDeadline = time.Now().Add(time.Second)
		require.NoError(t, writer.Create(ctx, req))
		guarded := persis.WithWriteGuard(ctx, func() error {
			time.Sleep(time.Until(req.PickupDeadline))
			return nil
		})
		_, err := reader.Claim(guarded, root, req.ID, "worker", "carrier")
		require.ErrorContains(t, err, dagrun.LiveRetryPickupTimeout)
		stored, err := reader.Get(ctx, root, req.ID)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryPending, stored.State)
	})

	t.Run("authorization expires at publication", func(t *testing.T) {
		req := req
		req.ID, req.DecisionDeadline = "delayed-authorization", time.Now().Add(time.Second)
		require.NoError(t, writer.Create(ctx, req))
		_, err := reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		guarded := persis.WithWriteGuard(ctx, func() error {
			time.Sleep(time.Until(req.DecisionDeadline))
			return nil
		})
		require.ErrorContains(t, reader.Accept(guarded, root, req.ID, "worker", "carrier", task), dagrun.LiveRetryOwnerGone)
		stored, err := reader.Get(ctx, root, req.ID)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryClaimed, stored.State)
	})

	t.Run("stop before durable replay", func(t *testing.T) {
		req := req
		req.ID = "authorized-before-stop"
		require.NoError(t, writer.Create(ctx, req))
		_, err := reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		require.NoError(t, reader.Accept(ctx, root, req.ID, "worker", "carrier", task))
		authorized := req.ID

		req.ID = "stop-after-sync-error"
		require.NoError(t, writer.Create(ctx, req))
		_, err = reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		records := &failedRetrySync{
			Collection: file.NewCollection(filepath.Join(dir, ".live-retries")),
			err:        errors.New("directory sync failed"),
		}
		inbox := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{LiveRetries: records}).LiveRetryInbox()
		require.ErrorIs(t, inbox.Accept(ctx, root, req.ID, "worker", "carrier", task), records.err)
		require.NoError(t, rootAttempt.Abort(ctx))
		require.ErrorContains(t, reader.Accept(ctx, root, req.ID, "worker", "carrier", task), "stopping")
		require.NoError(t, reader.Accept(ctx, root, authorized, "worker", "carrier", task))
		require.NoError(t, reader.Confirm(ctx, root, authorized, "worker", "carrier"))
		_, err = writer.RejectClaim(ctx, root, req.ID, "worker", "carrier", "stopped")
		require.NoError(t, err)
	})
}
