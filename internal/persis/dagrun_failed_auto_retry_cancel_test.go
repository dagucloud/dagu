// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failedAutoRetryCancelStoreStub struct {
	testutil.DAGRunStoreStub
	compareAndSwap func(
		ctx context.Context,
		req persis.DAGRunCompareAndSwapStatusRequest,
	) (*ir.DAGRunStatus, bool, error)
}

func (s *failedAutoRetryCancelStoreStub) CompareAndSwapLatestAttemptStatus(
	ctx context.Context,
	req persis.DAGRunCompareAndSwapStatusRequest,
) (*ir.DAGRunStatus, bool, error) {
	return s.compareAndSwap(ctx, req)
}

// statusAttempt is an attempt with a fixed status and no control log.
type statusAttempt struct {
	dagrun.Attempt
	status ir.DAGRunStatus
}

func (a statusAttempt) ReadStatus(context.Context) (*ir.DAGRunStatus, error) {
	return &a.status, nil
}

// noRing stands for a run whose process nobody tells about a command.
func noRing() error { return nil }

func TestStopFailedAutoRetryPendingRun(t *testing.T) {
	t.Parallel()

	status := ir.DAGRunStatus{
		Name:           "retry-dag",
		DAGRunID:       "run-1",
		AttemptID:      "attempt-1",
		Status:         ir.Failed,
		AutoRetryCount: 1,
		AutoRetryLimit: 3,
	}
	stop := func(status ir.DAGRunStatus, compareAndSwap func(
		context.Context, persis.DAGRunCompareAndSwapStatusRequest,
	) (*ir.DAGRunStatus, bool, error)) error {
		store := &failedAutoRetryCancelStoreStub{compareAndSwap: compareAndSwap}
		repository := persis.NewDAGRunRepository(store, nil, persis.DAGRunRepositoryOptions{})
		cmd, err := dagrun.NewStopCommand(time.Now())
		require.NoError(t, err)
		_, err = repository.SubmitCommand(t.Context(), statusAttempt{status: status}, cmd, noRing)
		return err
	}

	t.Run("MutatesToAborted", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, stop(status, func(
			_ context.Context, req persis.DAGRunCompareAndSwapStatusRequest,
		) (*ir.DAGRunStatus, bool, error) {
			assert.Equal(t, status.DAGRun(), req.DAGRun)
			assert.Equal(t, status.AttemptID, req.ExpectedAttemptID)
			assert.Equal(t, ir.Failed, req.ExpectedStatus)

			latest := status
			require.NoError(t, req.Mutate(&latest))
			assert.Equal(t, ir.Aborted, latest.Status)
			return &latest, true, nil
		}))
	})

	t.Run("ReturnsStateChangedError", func(t *testing.T) {
		t.Parallel()
		err := stop(status, func(
			context.Context, persis.DAGRunCompareAndSwapStatusRequest,
		) (*ir.DAGRunStatus, bool, error) {
			return &ir.DAGRunStatus{Status: ir.Queued}, false, nil
		})
		require.ErrorIs(t, err, dagrun.ErrFailedAutoRetryCancelStateChanged)

		var stateChangedErr *dagrun.FailedAutoRetryCancelStateChangedError
		require.ErrorAs(t, err, &stateChangedErr)
		require.NotNil(t, stateChangedErr.CurrentStatus)
		assert.Equal(t, ir.Queued, stateChangedErr.CurrentStatus.Status)
	})

	t.Run("LeavesEndedRun", func(t *testing.T) {
		t.Parallel()
		ended := status
		ended.Status = ir.Succeeded
		require.NoError(t, stop(ended, func(
			context.Context, persis.DAGRunCompareAndSwapStatusRequest,
		) (*ir.DAGRunStatus, bool, error) {
			t.Error("the ended run was changed")
			return nil, false, nil
		}))
	})

	t.Run("WrapsStoreError", func(t *testing.T) {
		t.Parallel()
		storeErr := errors.New("store failure")
		err := stop(status, func(
			context.Context, persis.DAGRunCompareAndSwapStatusRequest,
		) (*ir.DAGRunStatus, bool, error) {
			return nil, false, storeErr
		})
		require.ErrorIs(t, err, storeErr)
		assert.ErrorContains(t, err, "cancel failed auto-retry pending DAG-run")
	})
}
