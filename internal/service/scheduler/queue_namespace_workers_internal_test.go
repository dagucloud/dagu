// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A queued run of another namespace whose matching workers all lack namespaces
// waits under a condition that says so and what to upgrade, rather than one
// that says no worker matches.
func TestQueuedNamespaceRunWaitsForNamespaceWorker(t *testing.T) {
	t.Parallel()

	now := time.Now()
	dag := &ir.DAG{Name: "forecast", WorkerSelector: map[string]string{"gpu": "true"}}
	older := dispatch.WorkerHeartbeatRecord{
		WorkerID: "gpu-1", Labels: map[string]string{"gpu": "true"}, LastHeartbeatAt: now.UnixMilli(),
	}

	available, defs := workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{older}, now, time.Minute, dag, nil, true)
	assert.False(t, available)
	assert.Equal(t, noNamespaceWorkerConditionDefs, defs)
	assert.Contains(t, defs[0].message, "Upgrade the matching workers and turn namespaces on")

	available, _ = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{older}, now, time.Minute, dag, nil, false)
	assert.True(t, available, "a default-namespace run takes the older worker")

	older.Namespaces = true
	available, _ = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{older}, now, time.Minute, dag, nil, true)
	assert.True(t, available)
}

// A coordinator of either release refuses another namespace's run that no
// matching worker can take, and the run waits under the condition that says
// so.
func TestQueuedDispatchConditionOfNamespaceRefusal(t *testing.T) {
	t.Parallel()

	for _, refusal := range []string{
		"no workers match the required selector: the run belongs to another namespace than the default one, and no matching worker has namespaces on",
		"no workers match the required selector: the run belongs to another project than the default one, and no matching worker has projects on",
	} {
		assert.Equal(t, noNamespaceWorkerConditionDefs, queuedDispatchCondition(errors.New(refusal)), refusal)
	}
}
