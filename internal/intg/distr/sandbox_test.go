// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/require"
)

// A run with an untrusted step waits while only a worker without a sandbox
// mode matches it, and runs on the worker with sandbox.mode: off once that
// one registers, though the worker without a mode polls too (Spec 103).
func TestUntrustedRunGoesToSandboxWorker(t *testing.T) {
	t.Parallel()

	const yaml = `
worker_selector:
  test: "true"
steps:
  - name: verify
    untrusted: true
    run: echo verified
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
	status := f.waitForStatus(ir.Succeeded, executionStatusTimeout())
	f.assertWorkerID(status, "worker-sandbox")
}
