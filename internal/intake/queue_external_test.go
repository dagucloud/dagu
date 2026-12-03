// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package intake_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestEnqueueRunDoesNotSeedQueuedCondition(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmp := t.TempDir()
	dag := &ir.DAG{Name: "queued-condition"}
	ir.InitializeDefaults(dag)
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmp, "dag-runs"), persis.DAGRunRepositoryOptions{})
	queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue")))
	now := time.Date(2026, 5, 19, 1, 2, 3, 0, time.UTC)

	_, err := intake.EnqueueRun(ctx, intake.QueueRequest{
		DAGRunRepository: dagRunRepository,
		QueueStore:       queueStore,
		DAG:              dag,
		DAGRunID:         "run-1",
		LogBaseDir:       filepath.Join(tmp, "logs"),
		Now:              func() time.Time { return now },
	})
	require.NoError(t, err)

	attempt, err := dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, "run-1"))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, status.Status)
	require.Empty(t, status.Conditions)
}

// A run whose queue item cannot be published stays recorded, so an enqueue of
// the same run ID that is refused as a duplicate never loses the run: the
// repair puts it on its queue.
func TestEnqueueRunKeepsRunWhenPublishFails(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmp := t.TempDir()
	dag := &ir.DAG{Name: "kept-run"}
	ir.InitializeDefaults(dag)
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmp, "dag-runs"), persis.DAGRunRepositoryOptions{})
	queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue")))
	request := func(queueStore queue.QueueStore) intake.QueueRequest {
		return intake.QueueRequest{
			DAGRunRepository: dagRunRepository,
			QueueStore:       queueStore,
			DAG:              dag,
			DAGRunID:         "run-1",
			LogBaseDir:       filepath.Join(tmp, "logs"),
		}
	}

	queued, err := intake.EnqueueRun(ctx, request(&unpublishableQueueStore{QueueStore: queueStore}))
	require.NoError(t, err)

	_, err = intake.EnqueueRun(ctx, request(queueStore))
	require.ErrorIs(t, err, dagrun.ErrDAGRunAlreadyExists)

	require.NoError(t, queue.RepairAdmissions(ctx, dagRunRepository, queueStore))
	items, err := queueStore.List(ctx, queued.QueueName)
	require.NoError(t, err)
	require.Len(t, items, 1)
	ref, err := items[0].Data()
	require.NoError(t, err)
	require.Equal(t, queued.DAGRun, *ref)
}

var errQueueOffline = errors.New("queue offline")

// unpublishableQueueStore fails every publication of a queue item.
type unpublishableQueueStore struct {
	*store.QueueStore
}

func (s *unpublishableQueueStore) Enqueue(context.Context, string, queue.QueuePriority, ir.DAGRunRef) error {
	return errQueueOffline
}

func (s *unpublishableQueueStore) EnsureRetryAdmission(context.Context, string, queue.QueuePriority, ir.DAGRunRef, queue.RetryAdmissionIdentity) (bool, error) {
	return false, errQueueOffline
}
