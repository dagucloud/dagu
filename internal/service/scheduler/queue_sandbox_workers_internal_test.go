// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A queued run with an untrusted step waits under the sandbox condition
// while no matching worker reports a sandbox mode, as an older worker does,
// and goes to a worker with user or off. A run without one takes any
// matching worker. The coordinator's refusal maps to the same condition.
func TestQueuedUntrustedRunWaitsForSandboxWorker(t *testing.T) {
	t.Parallel()

	now := time.Now()
	labels := map[string]string{"gpu": "true"}
	untrusted := &ir.DAG{Name: "verify", WorkerSelector: labels, Steps: []ir.Step{{Name: "verify", Untrusted: true}}}
	worker := dispatch.WorkerHeartbeatRecord{WorkerID: "gpu-1", Labels: labels, LastHeartbeatAt: now.UnixMilli(), SandboxMode: new("")}

	available, defs := workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{worker}, now, time.Minute, untrusted, nil, false)
	assert.False(t, available)
	assert.Equal(t, noSandboxWorkerConditionDefs, defs)

	trusted := &ir.DAG{Name: "build", WorkerSelector: labels, Steps: []ir.Step{{Name: "build"}}}
	available, _ = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{worker}, now, time.Minute, trusted, nil, false)
	assert.True(t, available, "a run without an untrusted step takes a worker without a mode")

	for _, mode := range []config.SandboxMode{config.SandboxModeUser, config.SandboxModeOff} {
		worker.SandboxMode = new(string(mode))
		available, _ = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{worker}, now, time.Minute, untrusted, nil, false)
		assert.True(t, available, mode)
	}

	// A worker with a mode outside the run's project does not hide that the
	// only worker of the project has none.
	outside := dispatch.WorkerHeartbeatRecord{WorkerID: "gpu-2", Labels: labels, LastHeartbeatAt: now.UnixMilli(), SandboxMode: new("off")}
	inside := dispatch.WorkerHeartbeatRecord{WorkerID: "gpu-3", Labels: labels, LastHeartbeatAt: now.UnixMilli(), SandboxMode: new(""), Projects: true}
	available, defs = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{outside, inside}, now, time.Minute, untrusted, nil, true)
	assert.False(t, available)
	assert.Equal(t, noSandboxWorkerConditionDefs, defs)

	refusal := errors.New("no worker has a sandbox: set sandbox.mode in the configuration of a worker that runs in a container")
	assert.Equal(t, noSandboxWorkerConditionDefs, queuedDispatchCondition(refusal))
	// A run bound to a worker node fails rather than waits (Spec 089).
	assert.True(t, isWorkerNodeUnreachable(fmt.Errorf(`worker node "gpu-1": %w`, refusal)))
}
