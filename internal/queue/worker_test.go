// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// Only a worker that still sends heartbeats and can run the DAG counts,
// however the clock of the coordinator that records them differs.
func TestWorkersCheck(t *testing.T) {
	t.Parallel()
	gpu := map[string]string{"gpu": "true"}
	chat := []string{spec.ConnectionConsumerChat}
	for _, tc := range []struct {
		name           string
		record         dispatch.WorkerHeartbeatRecord
		skew           time.Duration
		stoppedFor     time.Duration
		otherNamespace bool
		up             bool
	}{
		{name: "Up", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, up: true},
		{name: "CoordinatorClockBehind", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, skew: -20 * time.Second, up: true},
		{name: "CoordinatorClockAhead", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, skew: 20 * time.Second, up: true},
		{name: "Stopped", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, stoppedFor: 10 * time.Second},
		{name: "OtherLabels", record: dispatch.WorkerHeartbeatRecord{ConnectionConsumers: chat}},
		{name: "NoChatSteps", record: dispatch.WorkerHeartbeatRecord{Labels: gpu}},
		{name: "NoNamespaces", record: dispatch.WorkerHeartbeatRecord{Labels: gpu, ConnectionConsumers: chat}, otherNamespace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				heartbeats := heartbeatsFunc(func() dispatch.WorkerHeartbeatRecord {
					// A worker sends a heartbeat every second.
					last := time.Now().Truncate(time.Second)
					if tc.stoppedFor > 0 {
						last = start.Add(-tc.stoppedFor)
					}
					record := tc.record
					record.WorkerID, record.LastHeartbeatAt = "worker-1", last.Add(tc.skew).UnixMilli()
					return record
				})
				workers := &queue.Workers{Heartbeats: heartbeats, StaleAfter: 30 * time.Second, OtherNamespace: tc.otherNamespace}
				dag := &ir.DAG{Name: "child", WorkerSelector: gpu, Steps: []ir.Step{{Name: "plan", Chat: true}}}

				err := workers.Check(t.Context(), dag)

				if tc.up {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, queue.ErrNoWorker)
				}
				assert.Less(t, time.Since(start), 10*time.Second)
			})
		})
	}
}

// heartbeatsFunc is a store with the heartbeat of one worker.
type heartbeatsFunc func() dispatch.WorkerHeartbeatRecord

func (f heartbeatsFunc) List(context.Context) ([]dispatch.WorkerHeartbeatRecord, error) {
	return []dispatch.WorkerHeartbeatRecord{f()}, nil
}

func (heartbeatsFunc) Upsert(context.Context, dispatch.WorkerHeartbeatRecord) error { return nil }

func (heartbeatsFunc) Get(context.Context, string) (*dispatch.WorkerHeartbeatRecord, error) {
	return nil, nil
}

func (heartbeatsFunc) DeleteStale(context.Context, time.Time) (int, error) { return 0, nil }
