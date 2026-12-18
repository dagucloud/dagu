// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/stretchr/testify/require"
)

func TestRestoreQueuedCheckpointReplay(t *testing.T) {
	t.Parallel()
	f := newRestorePathFixture(t)
	ctx := t.Context()
	f.api.config.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: f.root.Name, MaxActiveRuns: 1}}}
	f.api.queueStore = store.NewQueueStore(file.NewCollection(t.TempDir()))
	audits := &restAuditStore{}
	f.api.auditService = audit.New(audits)
	stopped, err := f.rootAttempt.ReadStatusUncached(ctx)
	require.NoError(t, err)
	body := &api.RestoreStepRequest{AttemptId: stopped.AttemptID, Reason: "verified checkpoint", Resume: ptrOf(true)}
	result, err := f.api.restoreStep(ctx, f.root, "", stopped.Nodes[0].Step.Name, body)
	require.NoError(t, err)
	require.True(t, result.Resumed)
	f.api.admission = new(intake.Gate)
	f.api.admission.Close("draining")
	result, err = f.api.restoreStep(ctx, f.root, "", stopped.Nodes[0].Step.Name, body)
	require.NoError(t, err)
	require.True(t, result.Resumed)
	current, err := f.rootAttempt.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, current.Status)
	require.NotEqual(t, stopped.QueuedAt, current.QueuedAt)
	require.True(t, current.MatchesStepRestoration(current.Nodes[0].Restoration))
	items, err := f.api.queueStore.List(ctx, f.root.Name)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Len(t, audits.entries, 2)
}
