// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// unreachableOwnerClient is a client whose calls to a run's owner
// coordinator find it down.
type unreachableOwnerClient struct {
	coordinator.Client
}

func (unreachableOwnerClient) RunHeartbeatTo(context.Context, serviceregistry.HostInfo, *coordinatorv1.RunHeartbeatRequest) (*coordinatorv1.RunHeartbeatResponse, error) {
	return nil, status.Error(codes.Unavailable, "coordinator is down")
}

// A worker keeps a run while the coordinator that owns it is unreachable for
// less than the stale lease threshold, as during a coordinator restart longer
// than 90 seconds, and cancels it once the coordinator has been unreachable
// for longer, when a coordinator fails the run.
func TestOwnerUnreachableCancelsAfterStaleLeaseThreshold(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		unreachable time.Duration
		cancelled   bool
	}{
		{name: "RestartOfTwoMinutes", unreachable: 2 * time.Minute},
		{name: "PastThreshold", unreachable: dagrun.DefaultStaleLeaseThreshold + time.Second, cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := NewWorker("test-worker", 1, unreachableOwnerClient{}, map[string]string{}, &config.Config{}, nil)
			const attemptKey = "attempt-key"
			w.runningTasks[attemptKey] = &runningTaskState{
				task:                 &coordinatorv1.RunningTask{AttemptKey: attemptKey},
				owner:                serviceregistry.HostInfo{ID: "coordinator-1", Host: "127.0.0.1", Port: 50055},
				lastOwnerHeartbeatAt: time.Now().UTC().Add(-tc.unreachable),
			}
			cancelled := false
			w.cancelFuncs[attemptKey] = func() { cancelled = true }

			w.sendOwnerRunHeartbeats(t.Context())

			assert.Equal(t, tc.cancelled, cancelled)
		})
	}
}
