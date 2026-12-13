// Copyright The Dagu Authors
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

// A queued run with an agent.run step with sandbox: true waits under the
// sandbox condition while no matching worker reports the sandbox mode user,
// as an older worker does, and goes to a worker with user. A run without such
// a step takes any matching worker. The coordinator's refusal maps to the
// same condition.
func TestQueuedAgentRunWaitsForSandboxWorker(t *testing.T) {
	t.Parallel()

	now := time.Now()
	labels := map[string]string{"gpu": "true"}
	agent := &ir.DAG{Name: "verify", WorkerSelector: labels, Steps: []ir.Step{{Name: "verify", AgentRun: &ir.AgentRun{Provider: "claude", Sandbox: true}}}}
	worker := dispatch.WorkerHeartbeatRecord{WorkerID: "gpu-1", Labels: labels, LastHeartbeatAt: now.UnixMilli(), SandboxMode: new("")}

	available, defs := workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{worker}, now, time.Minute, agent, nil, false)
	assert.False(t, available)
	assert.Equal(t, noSandboxWorkerConditionDefs, defs)

	build := &ir.DAG{Name: "build", WorkerSelector: labels, Steps: []ir.Step{{Name: "build"}}}
	available, _ = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{worker}, now, time.Minute, build, nil, false)
	assert.True(t, available, "a run without an agent.run step takes a worker without a mode")

	unsandboxed := &ir.DAG{Name: "review", WorkerSelector: labels, Steps: []ir.Step{{Name: "review", AgentRun: &ir.AgentRun{Provider: "claude"}}}}
	available, _ = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{worker}, now, time.Minute, unsandboxed, nil, false)
	assert.True(t, available, "an agent.run step without sandbox: true takes a worker without a mode")

	// A record that does not say, as an older coordinator writes it, is no
	// worker that claims the run.
	worker.SandboxMode = nil
	available, defs = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{worker}, now, time.Minute, agent, nil, false)
	assert.False(t, available)
	assert.Equal(t, noSandboxWorkerConditionDefs, defs)

	worker.SandboxMode = new(string(config.SandboxModeUser))
	available, _ = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{worker}, now, time.Minute, agent, nil, false)
	assert.True(t, available)

	// A worker with a mode outside the run's project does not hide that the
	// only worker of the project has none.
	outside := dispatch.WorkerHeartbeatRecord{WorkerID: "gpu-2", Labels: labels, LastHeartbeatAt: now.UnixMilli(), SandboxMode: new("user")}
	inside := dispatch.WorkerHeartbeatRecord{WorkerID: "gpu-3", Labels: labels, LastHeartbeatAt: now.UnixMilli(), SandboxMode: new(""), Projects: true}
	available, defs = workerAvailableInSnapshot([]dispatch.WorkerHeartbeatRecord{outside, inside}, now, time.Minute, agent, nil, true)
	assert.False(t, available)
	assert.Equal(t, noSandboxWorkerConditionDefs, defs)

	refusal := errors.New("no worker has a sandbox: set the block sandbox in the configuration of a worker that runs in a container")
	assert.Equal(t, noSandboxWorkerConditionDefs, queuedDispatchCondition(refusal))
	// A run bound to a worker node fails rather than waits (Spec 089).
	assert.True(t, isWorkerNodeUnreachable(fmt.Errorf(`worker node "gpu-1": %w`, refusal)))
}

// The coordinator's refusal of a run with an agent.run step, when no
// matching worker runs agent.run, maps to the agent.run conditions, and a
// run bound to a worker node fails rather than waits (Spec 089).
func TestQueuedDispatchConditionNoAgentRunWorker(t *testing.T) {
	t.Parallel()

	refusal := errors.New("no worker runs agent.run: upgrade the matching workers")
	assert.Equal(t, noAgentRunWorkerConditionDefs, queuedDispatchCondition(refusal))
	assert.True(t, isWorkerNodeUnreachable(fmt.Errorf(`worker node "gpu-1": %w`, refusal)))
}
