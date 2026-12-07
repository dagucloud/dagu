// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A queued run of another project whose matching workers all lack projects
// waits under a condition that says so and what to upgrade, rather than one
// that says no worker matches.
func TestQueuedProjectRunWaitsForProjectWorker(t *testing.T) {
	t.Parallel()

	now := time.Now()
	dag := &ir.DAG{Name: "forecast", WorkerSelector: map[string]string{"gpu": "true"}}
	older := dispatch.WorkerHeartbeatRecord{
		WorkerID: "gpu-1", Labels: map[string]string{"gpu": "true"}, LastHeartbeatAt: now.UnixMilli(),
	}

	available, defs := workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{older}, now, time.Minute, dag, nil, true)
	assert.False(t, available)
	assert.Equal(t, noProjectWorkerConditionDefs, defs)
	assert.Contains(t, defs[0].message, "Upgrade the matching workers and turn projects on")

	available, _ = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{older}, now, time.Minute, dag, nil, false)
	assert.True(t, available, "a default-project run takes the older worker")

	older.Projects = true
	available, _ = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{older}, now, time.Minute, dag, nil, true)
	assert.True(t, available)
}
