// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package convert_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestDispatchTaskToProtoClonesWorkerSelector(t *testing.T) {
	t.Parallel()

	task := &dispatch.DispatchTask{
		WorkerSelector: map[string]string{"host": "server-a"},
	}

	protoTask, err := convert.DispatchTaskToProto(task)
	require.NoError(t, err)
	require.NotNil(t, protoTask)

	task.WorkerSelector["host"] = "server-b"
	task.WorkerSelector["zone"] = "zone-1"

	assert.Equal(t, map[string]string{"host": "server-a"}, protoTask.WorkerSelector)
}

func TestDispatchTaskAttributionRoundTrips(t *testing.T) {
	t.Parallel()

	baseWorkspace := "ops"
	task := &dispatch.DispatchTask{
		BaseConfigWorkspace: &baseWorkspace,
		ProfileName:         "prod",
		DefinitionID:        "ops/daily",
		TriggerActor:        "alice",
		TriggerType:         ir.TriggerTypeManual,
		ParallelItem:        "item-1",
		IncludeDownstream:   true,
	}

	protoTask, err := convert.DispatchTaskToProto(task)
	require.NoError(t, err)
	require.NotNil(t, protoTask)
	assert.Equal(t, "prod", protoTask.ProfileName)
	assert.Equal(t, "ops/daily", protoTask.DefinitionId)
	assert.Equal(t, "alice", protoTask.TriggerActor)
	assert.Equal(t, "manual", protoTask.TriggerType)
	assert.Equal(t, "item-1", protoTask.ParallelItem)
	assert.True(t, protoTask.IncludeDownstream)
	assert.Equal(t, &baseWorkspace, protoTask.BaseConfigWorkspace)

	got, err := convert.ProtoToDispatchTask(protoTask)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "prod", got.ProfileName)
	assert.Equal(t, "ops/daily", got.DefinitionID)
	assert.Equal(t, "alice", got.TriggerActor)
	assert.Equal(t, ir.TriggerTypeManual, got.TriggerType)
	assert.Equal(t, "item-1", got.ParallelItem)
	assert.True(t, got.IncludeDownstream)
	assert.Equal(t, &baseWorkspace, got.BaseConfigWorkspace)
}

func TestRetryOptionsRoundTrip(t *testing.T) {
	t.Parallel()

	for _, set := range []bool{false, true} {
		task := &dispatch.DispatchTask{BypassPreconditions: set, LiveRetry: set}
		if set {
			task.LiveRetryActor = "alice"
		}
		wire, err := convert.DispatchTaskToProto(task)
		require.NoError(t, err)
		data, err := proto.Marshal(wire)
		require.NoError(t, err)
		received := new(coordinatorv1.Task)
		require.NoError(t, proto.Unmarshal(data, received))
		got, err := convert.ProtoToDispatchTask(received)
		require.NoError(t, err)
		require.Equal(t, set, got.BypassPreconditions)
		require.Equal(t, set, got.LiveRetry)
		require.Equal(t, task.LiveRetryActor, got.LiveRetryActor)
	}
}

func TestDispatchTaskTargetWorkerRoundTrips(t *testing.T) {
	t.Parallel()

	task := &dispatch.DispatchTask{TargetWorkerID: "worker-a", BoundNode: "worker-a", NodeStep: "deploy"}
	protoTask, err := convert.DispatchTaskToProto(task)
	require.NoError(t, err)
	assert.Equal(t, "worker-a", protoTask.TargetWorkerId)
	assert.Equal(t, "worker-a", protoTask.BoundNode)
	assert.Equal(t, "deploy", protoTask.NodeStep)

	got, err := convert.ProtoToDispatchTask(protoTask)
	require.NoError(t, err)
	assert.Equal(t, task, got)
}

func TestDispatchTaskToProtoValidatesOwnerPort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		port    int
		wantErr bool
	}{
		{name: "zero", port: 0},
		{name: "max", port: 65535},
		{name: "negative", port: -1, wantErr: true},
		{name: "too_large", port: 65536, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := convert.DispatchTaskToProto(&dispatch.DispatchTask{
				Owner: dispatch.CoordinatorEndpoint{Port: tt.port},
			})
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "owner coordinator port out of range")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestProtoToDispatchTaskClonesWorkerSelector(t *testing.T) {
	t.Parallel()

	protoTask := &coordinatorv1.Task{
		WorkerSelector: map[string]string{"host": "server-a"},
	}

	task, err := convert.ProtoToDispatchTask(protoTask)
	require.NoError(t, err)
	require.NotNil(t, task)

	protoTask.WorkerSelector["host"] = "server-b"
	protoTask.WorkerSelector["zone"] = "zone-1"

	assert.Equal(t, map[string]string{"host": "server-a"}, task.WorkerSelector)
}

func TestProtoToDispatchTaskValidatesOwnerPort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		port    int32
		wantErr bool
	}{
		{name: "zero", port: 0},
		{name: "max", port: 65535},
		{name: "negative", port: -1, wantErr: true},
		{name: "too_large", port: 65536, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := convert.ProtoToDispatchTask(&coordinatorv1.Task{
				OwnerCoordinatorPort: tt.port,
			})
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "owner coordinator port out of range")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestDispatchTaskPassedEnvRoundTrips(t *testing.T) {
	t.Parallel()

	task := &dispatch.DispatchTask{
		PassedEnv: []string{"TODAY=2026-01-01", "GH_USER=octocat"},
	}

	protoTask, err := convert.DispatchTaskToProto(task)
	require.NoError(t, err)
	require.NotNil(t, protoTask)
	assert.Equal(t, []string{"TODAY=2026-01-01", "GH_USER=octocat"}, protoTask.PassedEnvs)

	got, err := convert.ProtoToDispatchTask(protoTask)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, []string{"TODAY=2026-01-01", "GH_USER=octocat"}, got.PassedEnv)
}

func TestDispatchTaskParentSecretsRoundTrips(t *testing.T) {
	t.Parallel()

	task := &dispatch.DispatchTask{ParentSecrets: []string{"s3cr3t", "other"}}

	protoTask, err := convert.DispatchTaskToProto(task)
	require.NoError(t, err)
	assert.Equal(t, []string{"s3cr3t", "other"}, protoTask.ParentSecrets)

	got, err := convert.ProtoToDispatchTask(protoTask)
	require.NoError(t, err)
	assert.Equal(t, []string{"s3cr3t", "other"}, got.ParentSecrets)
}

func TestDispatchTaskCallPathRoundTrips(t *testing.T) {
	t.Parallel()

	task := &dispatch.DispatchTask{CallPath: ir.CallPath{
		From: "run-1", Calls: []ir.DAGCall{{Name: "etl/load", Digest: "ab12"}, {NodeStep: "restart"}},
	}}
	wire, err := convert.DispatchTaskToProto(task)
	require.NoError(t, err)
	got, err := convert.ProtoToDispatchTask(wire)
	require.NoError(t, err)
	assert.Equal(t, task.CallPath, got.CallPath)
}

func TestDispatchTaskTargetNodesRoundTrips(t *testing.T) {
	t.Parallel()

	protoTask, err := convert.DispatchTaskToProto(&dispatch.DispatchTask{TargetNodes: []string{"web01", "web03"}})
	require.NoError(t, err)
	got, err := convert.ProtoToDispatchTask(protoTask)
	require.NoError(t, err)
	assert.Equal(t, []string{"web01", "web03"}, got.TargetNodes)
}

// The skills of a dispatched run cross the wire whole, so the worker runs the
// steps with the skills that the run received.
func TestDispatchTaskSkillsRoundTrip(t *testing.T) {
	t.Parallel()

	skills := []ir.SkillEntry{{Name: "tone", Description: "Voice", Hash: "h1"}}
	protoTask, err := convert.DispatchTaskToProto(&dispatch.DispatchTask{Skills: skills})
	require.NoError(t, err)
	got, err := convert.ProtoToDispatchTask(protoTask)
	require.NoError(t, err)
	assert.Equal(t, skills, got.Skills)

	protoTask, err = convert.DispatchTaskToProto(&dispatch.DispatchTask{})
	require.NoError(t, err)
	assert.Empty(t, protoTask.SkillsJson)
}

func TestDispatchTaskScheduleWindowRoundTrips(t *testing.T) {
	t.Parallel()

	task := &dispatch.DispatchTask{
		ScheduleTime: "2026-03-13T12:00:00Z",
		ScheduleWindow: ir.ScheduleWindow{
			Start:    time.Date(2026, 3, 13, 11, 30, 0, 0, time.UTC),
			Next:     time.Date(2026, 3, 13, 12, 30, 0, 0, time.UTC),
			Timezone: "Asia/Tokyo",
		},
	}

	protoTask, err := convert.DispatchTaskToProto(task)
	require.NoError(t, err)
	assert.Equal(t, "2026-03-13T11:30:00Z", protoTask.IntervalStart)
	assert.Equal(t, "2026-03-13T12:30:00Z", protoTask.NextScheduledAt)
	assert.Equal(t, "Asia/Tokyo", protoTask.ScheduleTimezone)

	got, err := convert.ProtoToDispatchTask(protoTask)
	require.NoError(t, err)
	assert.Equal(t, task.ScheduleWindow, got.ScheduleWindow)
}

func TestMachineSampleRoundTrips(t *testing.T) {
	t.Parallel()

	cpu, peak, inodes := 12.5, 80.0, 3.0
	sample := &dispatch.MachineSample{
		CPUs:           8,
		CPULimit:       1.5,
		CPUPercent:     &cpu,
		CPUPeakPercent: &peak,
		Memory:         &dispatch.MachineUsage{UsedPercent: 50, UsedBytes: 256 << 20, TotalBytes: 512 << 20, Limited: true},
		Disk:           &dispatch.MachineUsage{UsedPercent: 91.5, UsedBytes: 915, TotalBytes: 1000, InodesUsedPercent: &inodes},
		Load:           &dispatch.MachineLoad{Load1: 1.5, Load5: 1.25, Load15: 0.75},
	}

	assert.Equal(t, sample, convert.ProtoToMachineSample(convert.MachineSampleToProto(sample)))
	assert.Nil(t, convert.ProtoToMachineSample(nil))
}

// The worker heartbeat record keeps the namespace of each running task, and a
// record that names none, as one an older coordinator wrote, reads as the
// default namespace's.
func TestWorkerStatsKeepRunningTaskNamespace(t *testing.T) {
	t.Parallel()

	stats := &coordinatorv1.WorkerStats{RunningTasks: []*coordinatorv1.RunningTask{
		{DagRunId: "run-weather", Namespace: &coordinatorv1.NamespaceScope{NamespaceId: "weather-id", Library: true}},
		{DagRunId: "run-default"},
	}}
	record := convert.ProtoToWorkerStats(stats)
	data, err := json.Marshal(record)
	require.NoError(t, err)
	var stored dispatch.WorkerStats
	require.NoError(t, json.Unmarshal(data, &stored))
	assert.Equal(t, dispatch.NamespaceScope{ID: "weather-id", Library: true}, stored.RunningTasks[0].Namespace)
	assert.Equal(t, dispatch.NamespaceScope{}, stored.RunningTasks[1].Namespace)
	assert.NotContains(t, string(data), `"project":{}`)

	back := convert.WorkerStatsToProto(&stored)
	assert.True(t, proto.Equal(stats.RunningTasks[0].Namespace, back.RunningTasks[0].Namespace))
	assert.Nil(t, back.RunningTasks[1].Namespace)

	var older dispatch.WorkerStats
	require.NoError(t, json.Unmarshal([]byte(`{"runningTasks":[{"dagRunId":"run-old"}]}`), &older))
	assert.Equal(t, dispatch.NamespaceScope{}, older.RunningTasks[0].Namespace)
}
