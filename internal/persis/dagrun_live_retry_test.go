// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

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

// A directory sync can fail after the replacement is already visible.
type failedRetrySync struct {
	persis.Collection
	err       error
	published func()
}

func (c *failedRetrySync) CompareAndSwap(ctx context.Context, id string, expected, next []byte) error {
	if err := c.Collection.CompareAndSwap(ctx, id, expected, next); err != nil {
		return err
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

	req := dagrun.LiveRetry{
		Root: root, Owner: root, RootAttempt: rootAttempt.ID(), OwnerAttempt: rootAttempt.ID(),
		TargetAttempt: childAttempt, OwnerWorker: "worker", State: dagrun.LiveRetryPending, CreatedAt: now,
		Path: dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "fanout", RunID: "child-id"}}, Step: "work"},
	}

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
		require.ErrorContains(t, reader.Accept(ctx, root, req.ID, "worker", "carrier", nil), dagrun.LiveRetryOwnerGone)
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
		require.ErrorIs(t, writer.Accept(ctx, root, req.ID, "worker", "sibling", nil), persis.ErrConflict)
		require.NoError(t, reader.Accept(ctx, root, req.ID, "worker", "carrier", nil))
		observed, err := writer.Get(ctx, root, req.ID)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryAuthorized, observed.State)
		_, err = writer.Reject(ctx, root, req.ID, "worker", dagrun.LiveRetryClaimed, "timed out")
		require.ErrorIs(t, err, persis.ErrConflict)
		require.NoError(t, writer.Accept(ctx, root, req.ID, "worker", "carrier", func() error {
			t.Error("authorization was already committed")
			return nil
		}))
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
		require.ErrorIs(t, inbox.Accept(ctx, root, req.ID, "worker", "carrier", nil), records.err)
		_, err = reader.RejectClaim(ctx, root, req.ID, "worker", "carrier", "not scheduled")
		require.NoError(t, err)
		stored, err := writer.Get(ctx, root, req.ID)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryRejected, stored.State)
	})

	t.Run("concurrent authorization replay", func(t *testing.T) {
		req := req
		req.ID = "replayed-sync"
		require.NoError(t, writer.Create(ctx, req))
		_, err := reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		records := &failedRetrySync{
			Collection: file.NewCollection(filepath.Join(dir, ".live-retries")),
			err:        errors.New("directory sync failed"),
		}
		inbox := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{LiveRetries: records}).LiveRetryInbox()
		records.published = func() {
			records.published = nil
			// The first authorization is visible, but replay also needs a durable write.
			require.ErrorIs(t, inbox.Accept(ctx, root, req.ID, "worker", "carrier", nil), records.err)
			require.NoError(t, reader.Accept(ctx, root, req.ID, "worker", "carrier", nil))
		}
		require.ErrorIs(t, inbox.Accept(ctx, root, req.ID, "worker", "carrier", nil), records.err)
		_, err = writer.RejectClaim(ctx, root, req.ID, "worker", "carrier", "not scheduled")
		require.ErrorIs(t, err, persis.ErrConflict)
		require.NoError(t, reader.Confirm(ctx, root, req.ID, "worker", "carrier"))
	})

	t.Run("authorization races expiration", func(t *testing.T) {
		req := req
		req.ID = "race"
		require.NoError(t, writer.Create(ctx, req))
		_, err := reader.Claim(ctx, root, req.ID, "worker", "carrier")
		require.NoError(t, err)
		start, result := make(chan struct{}), make(chan error, 2)
		go func() {
			<-start
			result <- reader.Accept(ctx, root, req.ID, "worker", "carrier", nil)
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
		require.ErrorContains(t, reader.Accept(guarded, root, req.ID, "worker", "carrier", nil), dagrun.LiveRetryOwnerGone)
		stored, err := reader.Get(ctx, root, req.ID)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryClaimed, stored.State)
	})

}
