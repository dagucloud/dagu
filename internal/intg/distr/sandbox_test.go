// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

// A run with an agent.run step waits while only a worker without a sandbox
// mode matches it, and goes to the worker with sandbox.mode: off once that
// one registers, though the worker without a mode polls too (Spec 103). The
// step then fails there: this version runs no agent.run step on a worker.
func TestAgentRunGoesToSandboxWorker(t *testing.T) {
	t.Parallel()

	const yaml = `
worker_selector:
  test: "true"
steps:
  - name: verify
    action: agent.run
    with: {provider: claude, prompt: hello}
`
	f := newTestFixture(t, yaml, withWorkerCount(0))
	labels := map[string]string{"test": "true"}
	f.workers = append(f.workers, f.setupWorker("worker-plain", labels, ""))

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(30 * time.Second)
	f.requireEventuallyNoSchedulerError(
		"the run waits for a worker with a sandbox",
		executionStatusTimeout(),
		100*time.Millisecond,
		func() bool {
			status, err := f.latestStoredStatus()
			if err != nil || status.Status != ir.Queued {
				return false
			}
			for _, condition := range status.Conditions {
				if condition.Type == ir.DAGRunConditionWorkerReady && condition.Message == ir.NoSandboxWorkerReadyMessage {
					return true
				}
			}
			return false
		},
	)

	f.workers = append(f.workers, f.setupSandboxWorker("worker-sandbox", labels, config.SandboxModeOff))
	status := f.waitForStatus(ir.Failed, executionStatusTimeout())
	f.assertWorkerID(status, "worker-sandbox")
}
