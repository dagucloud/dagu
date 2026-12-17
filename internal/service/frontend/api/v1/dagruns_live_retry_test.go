// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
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
