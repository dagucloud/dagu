// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker_test

import (
	"context"
	"errors"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/service/worker"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportTaskLoadFailurePreservesProfileName(t *testing.T) {
	t.Parallel()

	status, err := worker.ReportTaskLoadFailureStatusForTest(
		context.Background(),
		&coordinatorv1.Task{
			Target:      "child",
			DagRunId:    "run-1",
			AttemptId:   "attempt-1",
			Params:      "ENV=prod",
			TriggerType: "manual",
		},
		ir.NewDAGRunRef("root", "root-run"),
		ir.NewDAGRunRef("parent", "parent-run"),
		errors.New("load failed"),
		"prod",
	)
	require.NoError(t, err)

	assert.Equal(t, ir.Failed, status.Status)
	assert.Equal(t, "prod", status.ProfileName)
	assert.Equal(t, ir.TriggerTypeManual, status.TriggerType)
	assert.Equal(t, ir.NewDAGRunRef("root", "root-run"), status.Root)
	assert.Equal(t, ir.NewDAGRunRef("parent", "parent-run"), status.Parent)
}

func TestReportTaskInitFailurePreservesProfileName(t *testing.T) {
	t.Parallel()

	status, err := worker.ReportTaskInitFailureStatusForTest(
		context.Background(),
		&coordinatorv1.Task{
			Target:      "child",
			DagRunId:    "run-1",
			AttemptId:   "attempt-1",
			Params:      "ENV=prod",
			TriggerType: "manual",
		},
		ir.NewDAGRunRef("root", "root-run"),
		ir.NewDAGRunRef("parent", "parent-run"),
		errors.New("init failed"),
		"prod",
	)
	require.NoError(t, err)

	assert.Equal(t, ir.Failed, status.Status)
	assert.Equal(t, "prod", status.ProfileName)
	assert.Equal(t, ir.TriggerTypeManual, status.TriggerType)
	assert.Equal(t, ir.NewDAGRunRef("root", "root-run"), status.Root)
	assert.Equal(t, ir.NewDAGRunRef("parent", "parent-run"), status.Parent)
}

// A run that fails before its first step is still one whose model usage was
// recorded: it used none.
func TestTaskFailureStatusesRecordModelUsage(t *testing.T) {
	t.Parallel()

	task := &coordinatorv1.Task{Target: "child", DagRunId: "run-1", AttemptId: "attempt-1"}
	loaded, err := worker.ReportTaskLoadFailureStatusForTest(context.Background(), task, ir.DAGRunRef{}, ir.DAGRunRef{}, errors.New("load failed"), "")
	require.NoError(t, err)
	assert.True(t, loaded.ModelUsageRecorded, "load failure")

	initialized, err := worker.ReportTaskInitFailureStatusForTest(context.Background(), task, ir.DAGRunRef{}, ir.DAGRunRef{}, errors.New("init failed"), "")
	require.NoError(t, err)
	assert.True(t, initialized.ModelUsageRecorded, "init failure")
}

// A run that fails before its first step keeps what its task holds for a retry:
// the node list, so the retry stays narrowed, and the item of a parallel run.
func TestTaskFailureStatusesKeepTaskFields(t *testing.T) {
	t.Parallel()

	task := &coordinatorv1.Task{Target: "deploy", DagRunId: "run-1", AttemptId: "attempt-1", TargetNodes: []string{"web01"}, ParallelItem: "blue"}
	loaded, err := worker.ReportTaskLoadFailureStatusForTest(context.Background(), task, ir.DAGRunRef{}, ir.DAGRunRef{}, errors.New("load failed"), "")
	require.NoError(t, err)
	assert.Equal(t, []string{"web01"}, loaded.TargetNodes, "load failure")
	assert.Equal(t, "blue", loaded.ParallelItem, "load failure")

	initialized, err := worker.ReportTaskInitFailureStatusForTest(context.Background(), task, ir.DAGRunRef{}, ir.DAGRunRef{}, errors.New("init failed"), "")
	require.NoError(t, err)
	assert.Equal(t, []string{"web01"}, initialized.TargetNodes, "init failure")
	assert.Equal(t, "blue", initialized.ParallelItem, "init failure")
}
