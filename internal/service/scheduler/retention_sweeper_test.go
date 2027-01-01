// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/stretchr/testify/require"
)

// The sweeper waits for its delay, hands the defined DAGs to each sweep, and
// keeps sweeping after a sweep that panics.
func TestRetentionSweeper(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	defined := &ir.DAG{Name: "defined"}
	sweeps := make(chan []*ir.DAG)
	sweeper := &retentionSweeper{
		sweep: func(ctx context.Context, definitions []*ir.DAG) (persis.DAGRunSweepResult, error) {
			select {
			case sweeps <- definitions:
				panic("sweep failed")
			case <-ctx.Done():
				return persis.DAGRunSweepResult{}, ctx.Err()
			}
		},
		entries:  func() []DAGEntry { return []DAGEntry{{DAG: defined}} },
		delay:    50 * time.Millisecond,
		interval: time.Millisecond,
	}

	started := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		sweeper.run(ctx)
	}()

	for range 2 {
		select {
		case definitions := <-sweeps:
			require.Equal(t, []*ir.DAG{defined}, definitions)
		case <-time.After(5 * time.Second):
			t.Fatal("the sweeper did not sweep")
		}
	}
	require.GreaterOrEqual(t, time.Since(started), sweeper.delay)

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the sweeper did not stop")
	}
}

// Without a retention of runs, the sweeper still removes the expired copy
// for dagu migrate undo each interval.
func TestRetentionSweeperExpiresWithoutRetention(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	expired := make(chan struct{})
	sweeper := &retentionSweeper{
		expire: func(ctx context.Context) error {
			select {
			case expired <- struct{}{}:
			case <-ctx.Done():
			}
			return nil
		},
		entries:  func() []DAGEntry { return nil },
		delay:    time.Millisecond,
		interval: time.Millisecond,
	}
	go sweeper.run(ctx)

	for range 2 {
		select {
		case <-expired:
		case <-time.After(5 * time.Second):
			t.Fatal("the sweeper did not remove the expired copy")
		}
	}
}
