// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

// A run with an agent.run step with sandbox: true waits while only a worker
// without a sandbox matches it, though that worker polls (Spec 092, "Match").
// A worker with a sandbox needs a process that can change to the restricted
// user, so this test covers the wait only.
func TestAgentRunGoesToSandboxWorker(t *testing.T) {
	t.Parallel()

	const yaml = `
worker_selector:
  test: "true"
steps:
  - name: verify
    action: agent.run
    with: {provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, prompt: hello, sandbox: true}
`
	f := newTestFixture(t, yaml, withWorkerCount(0))
	f.workers = append(f.workers, f.setupWorker("worker-plain", map[string]string{"test": "true"}, ""))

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
}

// A run whose agent.run step does not set sandbox: true needs no sandbox: a
// worker without one takes it. The run then fails there, since its model
// connection does not exist.
func TestUnsandboxedAgentRunGoesToAnyWorker(t *testing.T) {
	t.Parallel()

	const yaml = `
worker_selector:
  test: "true"
steps:
  - name: verify
    action: agent.run
    with: {provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, prompt: hello}
`
	f := newTestFixture(t, yaml, withWorkerCount(0))
	f.workers = append(f.workers, f.setupWorker("worker-plain", map[string]string{"test": "true"}, ""))

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(30 * time.Second)
	status := f.waitForStatus(ir.Failed, executionStatusTimeout())
	f.assertWorkerID(status, "worker-plain")
}
