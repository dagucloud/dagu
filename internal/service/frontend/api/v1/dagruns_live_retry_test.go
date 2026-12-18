// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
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

func TestLiveRetryFallbackAttempt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := ir.NewDAGRunRef("root", "run")
	repo := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	_, err := repo.CreateAttempt(ctx, &ir.DAG{Name: root.Name}, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	child, err := repo.CreateAttempt(ctx, &ir.DAG{Name: "child"}, time.Now(), "child-run", persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	require.NoError(t, child.Open(ctx))
	require.NoError(t, child.Write(ctx, ir.DAGRunStatus{
		Name: "child", DAGRunID: "child-run", Root: root, Parent: root, AttemptID: "reported", Status: ir.Failed,
	}))
	require.NoError(t, child.Close(ctx))
	server := &API{dagRunRepository: repo}
	require.NoError(t, server.checkLiveRetryTarget(ctx, root, "child-run", "reported"))
	var conflict *Error
	require.ErrorAs(t, server.checkLiveRetryTarget(ctx, root, "child-run", child.ID()), &conflict)
	require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
}

func TestLiveRetryDuplicate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	open := func() *persis.LiveRetryInbox {
		return testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{
			LiveRetries: file.NewCollection(filepath.Join(dir, ".live-retries")),
		}).LiveRetryInbox()
	}
	first, second := open(), open()
	req := dagrun.LiveRetry{
		ID: "first", State: dagrun.LiveRetryPending, Root: ir.NewDAGRunRef("root", "run"),
		Path: dagrun.RetryPath{Hops: []dagrun.RetryHop{{RunID: "child"}}, Step: "work"},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := waitForLiveRetry(ctx, first, req)
		done <- err
	}()
	require.Eventually(t, func() bool {
		_, err := second.Get(t.Context(), req.Root, req.ID)
		return err == nil
	}, 3*time.Second, 10*time.Millisecond)

	duplicate := req
	duplicate.ID, duplicate.OwnerWorker, duplicate.IncludeDownstream = "duplicate", "worker", true
	checkDuplicate := func() {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := waitForLiveRetry(ctx, second, duplicate)
		var conflict *Error
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
		_, err = first.Get(t.Context(), req.Root, duplicate.ID)
		require.ErrorIs(t, err, persis.ErrNotFound)
	}
	checkDuplicate()
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	// A disconnected HTTP caller does not withdraw an owner's offer.
	checkDuplicate()
	_, err := first.Reject(t.Context(), req.Root, req.ID, "", dagrun.LiveRetryPending, dagrun.LiveRetryOwnerGone)
	require.NoError(t, err)
	// A different owner can take the next request immediately.
	duplicate.State = dagrun.LiveRetryAccepted
	answer, err := waitForLiveRetry(t.Context(), second, duplicate)
	require.NoError(t, err)
	require.Equal(t, dagrun.LiveRetryAccepted, answer.State)
}

func TestWaitForLiveRetryDeadlines(t *testing.T) {
	t.Parallel()
	for _, state := range []dagrun.LiveRetryState{dagrun.LiveRetryPending, dagrun.LiveRetryClaimed, dagrun.LiveRetryAuthorized} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			repo := testutil.NewFileDAGRunRepository(dir, persis.DAGRunRepositoryOptions{
				LiveRetries: file.NewCollection(filepath.Join(dir, ".live-retries")),
			})
			req := dagrun.LiveRetry{
				ID: "request", State: state, Root: ir.NewDAGRunRef("root", "run"),
				CreatedAt: time.Now().Add(-time.Minute),
			}
			inbox := repo.LiveRetryInbox()
			answer, err := waitForLiveRetry(t.Context(), inbox, req)
			switch state {
			case dagrun.LiveRetryPending:
				require.NoError(t, err)
				require.Equal(t, dagrun.LiveRetryRejected, answer.State)
				require.Equal(t, dagrun.LiveRetryPickupTimeout, answer.Reason)
			case dagrun.LiveRetryClaimed:
				require.NoError(t, err)
				require.Equal(t, dagrun.LiveRetryRejected, answer.State)
				require.Equal(t, dagrun.LiveRetryOwnerGone, answer.Reason)
			case dagrun.LiveRetryAuthorized:
				var timeout *Error
				require.ErrorAs(t, err, &timeout)
				require.Equal(t, http.StatusGatewayTimeout, timeout.HTTPStatus)
				require.Equal(t, dagrun.LiveRetryAuthorized, answer.State)
			case dagrun.LiveRetryAccepted, dagrun.LiveRetryRejected:
				t.Fatalf("unexpected terminal state in deadline test: %s", state)
			}
			persisted, err := inbox.Get(t.Context(), req.Root, req.ID)
			if state == dagrun.LiveRetryAuthorized {
				require.NoError(t, err)
				require.Equal(t, answer.State, persisted.State)
			} else {
				require.ErrorIs(t, err, persis.ErrNotFound)
			}
		})
	}
}

type failedRetryRejection struct{ persis.Collection }

func (failedRetryRejection) CompareAndSwap(context.Context, string, []byte, []byte) error {
	return errors.New("retry storage unavailable")
}

func TestWaitForLiveRetryRejectionFailure(t *testing.T) {
	t.Parallel()
	inbox := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
		LiveRetries: failedRetryRejection{file.NewCollection(filepath.Join(t.TempDir(), "inbox"))},
	}).LiveRetryInbox()
	req := dagrun.LiveRetry{
		ID: "request", State: dagrun.LiveRetryPending, Root: ir.NewDAGRunRef("root", "run"),
		CreatedAt: time.Now().Add(-time.Minute),
	}
	answer, err := waitForLiveRetry(t.Context(), inbox, req)
	require.ErrorContains(t, err, "retry storage unavailable")
	require.Empty(t, answer.State)
	persisted, err := inbox.Get(t.Context(), req.Root, req.ID)
	require.NoError(t, err)
	require.Equal(t, dagrun.LiveRetryPending, persisted.State)
}

func TestWaitForLiveRetryTerminalRetention(t *testing.T) {
	t.Parallel()
	for _, worker := range []string{"", "worker"} {
		inbox := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
			LiveRetries: file.NewCollection(filepath.Join(t.TempDir(), "inbox")),
		}).LiveRetryInbox()
		req := dagrun.LiveRetry{
			ID: "request", State: dagrun.LiveRetryAccepted, Root: ir.NewDAGRunRef("root", "run"),
			OwnerWorker: worker,
		}
		answer, err := waitForLiveRetry(t.Context(), inbox, req)
		require.NoError(t, err)
		require.Equal(t, dagrun.LiveRetryAccepted, answer.State)
		retained, err := inbox.Get(t.Context(), req.Root, req.ID)
		if worker == "" {
			require.ErrorIs(t, err, persis.ErrNotFound)
		} else {
			require.NoError(t, err)
			require.Equal(t, dagrun.LiveRetryAccepted, retained.State)
		}
	}
}
