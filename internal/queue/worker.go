// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

var (
	// ErrNoWorker reports that no worker which is up can take a DAG-run.
	ErrNoWorker = errors.New("no worker can take the DAG-run")
	// ErrNoScheduler reports a DAG-run that cannot be left to a scheduler.
	ErrNoScheduler = errors.New("no scheduler is running to resume the DAG-run; start one and try again")
)

const (
	// beatingWithin is the age of its last heartbeat up to which a worker is
	// up. A worker sends one every second.
	beatingWithin = 5 * time.Second
	// heartbeatPoll paces the reads that wait for the next heartbeat.
	heartbeatPoll = 500 * time.Millisecond
)

// Workers tells which workers are up.
type Workers struct {
	Heartbeats dispatch.WorkerHeartbeatStore
	// StaleAfter is the age of its last heartbeat from which a worker counts
	// as gone whatever it does next.
	StaleAfter time.Duration
	// OtherNamespace reports that the DAG-runs belong to a namespace other
	// than the default one.
	OtherNamespace bool
}

// Check returns ErrNoWorker unless, for each of dags, a worker is up that can
// take a DAG-run of it. A worker that stopped does not count: when only
// workers that were silent for a while match, Check waits a few seconds for
// their next heartbeat.
func (w *Workers) Check(ctx context.Context, dags ...*ir.DAG) error {
	if len(dags) == 0 {
		return nil
	}
	seen, err := w.Heartbeats.List(ctx)
	if err != nil {
		return fmt.Errorf("list the workers: %w", err)
	}
	now := time.Now()
	if w.missing(seen, dags, func(record dispatch.WorkerHeartbeatRecord) bool {
		return now.Sub(record.LastHeartbeatTime()).Abs() <= beatingWithin
	}) == nil {
		return nil
	}
	missing := w.missing(seen, dags, func(record dispatch.WorkerHeartbeatRecord) bool {
		return dispatch.WorkerHeartbeatFresh(record, now, w.StaleAfter)
	})
	if missing != nil {
		return missing
	}
	// The clock of the coordinator that recorded the heartbeats may differ, so
	// only a new heartbeat tells whether a silent worker is up.
	last := make(map[string]int64, len(seen))
	for _, record := range seen {
		last[record.WorkerID] = record.LastHeartbeatAt
	}
	beats := func(record dispatch.WorkerHeartbeatRecord) bool {
		return record.LastHeartbeatAt != last[record.WorkerID]
	}
	for deadline := now.Add(beatingWithin); ; {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(heartbeatPoll):
		}
		records, err := w.Heartbeats.List(ctx)
		if err != nil {
			return fmt.Errorf("list the workers: %w", err)
		}
		if missing = w.missing(records, dags, beats); missing == nil || time.Now().After(deadline) {
			return missing
		}
	}
}

// missing returns ErrNoWorker for the first of dags that none of the workers of
// records which up selects can take, or nil when there is one for each.
func (w *Workers) missing(records []dispatch.WorkerHeartbeatRecord, dags []*ir.DAG, up func(dispatch.WorkerHeartbeatRecord) bool) error {
	for _, dag := range dags {
		consumers := spec.ConnectionConsumers(dag)
		if !slices.ContainsFunc(records, func(record dispatch.WorkerHeartbeatRecord) bool {
			return up(record) && dispatch.WorkerHeartbeatMatches(record, dag.WorkerSelector, "") &&
				dispatch.RunsConnectionConsumers(record.ConnectionConsumers, consumers) &&
				(!w.OtherNamespace || record.Namespaces)
		}) {
			return fmt.Errorf("%w: DAG %s with worker selector %s", ErrNoWorker, dag.Name, ir.FormatWorkerSelector(dag.WorkerSelector))
		}
	}
	return nil
}
