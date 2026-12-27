// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// ErrNoScheduler refuses to leave a DAG-run to the scheduler while none runs.
var ErrNoScheduler = errors.New("no scheduler is running to resume the DAG-run; start one and try again")

const (
	// beatingWithin is the age of its last heartbeat up to which a worker is
	// up. A worker sends one every second.
	beatingWithin = 5 * time.Second
	// heartbeatPoll paces the reads that wait for the next heartbeat.
	heartbeatPoll = 500 * time.Millisecond
)

// WorkerNeed is what a worker must offer to take a DAG-run.
type WorkerNeed struct {
	// Selector holds the labels that the worker must carry.
	Selector map[string]string
	// WorkerID is the only worker that can take the DAG-run, or "".
	WorkerID string
	// Consumers are the connection consumers that the worker must run.
	Consumers []string
	// OtherNamespace asks for a worker that runs the DAG-runs of namespaces
	// other than the default one.
	OtherNamespace bool
}

// NewWorkerNeed returns what a worker must offer to take the DAG-run of dag with
// status, the stored status that it continues, or nil. A worker that cannot hold
// steps would run a held one.
func NewWorkerNeed(dag *ir.DAG, status *ir.DAGRunStatus, workerID string, otherNamespace bool) WorkerNeed {
	consumers := spec.ConnectionConsumers(dag)
	if status != nil && slices.ContainsFunc(status.Nodes, func(node *ir.Node) bool { return node != nil && node.Hold != nil }) {
		consumers = append(consumers, spec.ConnectionConsumerHold)
	}
	return WorkerNeed{
		Selector: dag.WorkerSelector, WorkerID: workerID,
		Consumers: consumers, OtherNamespace: otherNamespace,
	}
}

// WorkerShortfall tells why no worker can take a DAG-run now. The reasons are
// in the order from the worker that is furthest from taking it to the closest.
type WorkerShortfall int

const (
	// NoShortfall means that a worker can take the DAG-run.
	NoShortfall WorkerShortfall = iota
	// NoAvailableWorker means that no worker is up.
	NoAvailableWorker
	// NoMatchingWorker means that no worker carries the labels.
	NoMatchingWorker
	// NoConnectionWorker means that no matching worker runs the consumers that
	// need a connection.
	NoConnectionWorker
	// NoIdentityWorker means that no matching worker supports the key identity.
	NoIdentityWorker
	// NoAgentRunWorker means that no matching worker runs agent.run.
	NoAgentRunWorker
	// NoChatWorker means that no matching worker runs chat steps.
	NoChatWorker
	// NoSandboxWorker means that no matching worker can run a sandbox.
	NoSandboxWorker
	// NoHoldWorker means that no matching worker keeps held steps from starting.
	NoHoldWorker
	// NoLiveRetryWorker means that no matching worker takes a retry of a step in a
	// child run while the root run is running.
	NoLiveRetryWorker
	// NoNamespaceWorker means that no matching worker runs the DAG-runs of
	// other namespaces.
	NoNamespaceWorker
)

// Shortfall tells why none of the workers that records report can take the
// DAG-run at now. A worker whose record is older than staleAfter is down.
func (n WorkerNeed) Shortfall(records []dispatch.WorkerHeartbeatRecord, now time.Time, staleAfter time.Duration) WorkerShortfall {
	_, shortfall := n.find(records, func(record dispatch.WorkerHeartbeatRecord) bool {
		return dispatch.WorkerHeartbeatFresh(record, now, staleAfter)
	})
	return shortfall
}

// Ends reports whether a worker of records ends wait, the condition of a
// DAG-run that waited for one: it sent a heartbeat in the last seconds, or
// since wait was checked.
func (n WorkerNeed) Ends(wait *ir.DAGRunCondition, records []dispatch.WorkerHeartbeatRecord, now time.Time) bool {
	checkedAt, err := stringutil.ParseTime(wait.CheckedAt)
	_, shortfall := n.find(records, func(record dispatch.WorkerHeartbeatRecord) bool {
		return dispatch.WorkerHeartbeatFresh(record, now, beatingWithin) ||
			err == nil && record.LastHeartbeatTime().After(checkedAt)
	})
	return shortfall == NoShortfall
}

// find returns the first worker of records that up reports to be up and that
// can take the DAG-run, or why there is none: what the worker lacks that comes
// closest, which is the last in the order of the constants.
func (n WorkerNeed) find(records []dispatch.WorkerHeartbeatRecord, up func(dispatch.WorkerHeartbeatRecord) bool) (dispatch.WorkerHeartbeatRecord, WorkerShortfall) {
	shortfall := NoMatchingWorker
	if len(n.Selector) == 0 && n.WorkerID == "" {
		shortfall = NoAvailableWorker
	}
	for _, record := range records {
		if !up(record) {
			continue
		}
		lacked := n.lackedBy(record)
		if lacked == NoShortfall {
			return record, NoShortfall
		}
		shortfall = max(shortfall, lacked)
	}
	return dispatch.WorkerHeartbeatRecord{}, shortfall
}

// lackedBy returns what the worker of record lacks to take the DAG-run. Of
// several things, it is the first in the order of the constants: connections
// only when the worker lacks a consumer that needs one.
func (n WorkerNeed) lackedBy(record dispatch.WorkerHeartbeatRecord) WorkerShortfall {
	if !dispatch.WorkerHeartbeatMatches(record, n.Selector, n.WorkerID) {
		return NoMatchingWorker
	}
	var lacked []WorkerShortfall
	for _, consumer := range n.Consumers {
		switch {
		case dispatch.RunsConnectionConsumers(record.ConnectionConsumers, []string{consumer}):
		case consumer == connection.ConsumerIdentity:
			lacked = append(lacked, NoIdentityWorker)
		case spec.IsAgentRunConsumer(consumer):
			lacked = append(lacked, NoAgentRunWorker)
		case consumer == spec.ConnectionConsumerChat:
			lacked = append(lacked, NoChatWorker)
		case consumer == spec.ConnectionConsumerSandbox:
			lacked = append(lacked, NoSandboxWorker)
		case consumer == spec.ConnectionConsumerHold:
			lacked = append(lacked, NoHoldWorker)
		case consumer == spec.ConnectionConsumerLiveRetry:
			lacked = append(lacked, NoLiveRetryWorker)
		default:
			lacked = append(lacked, NoConnectionWorker)
		}
	}
	// Only a worker with namespaces claims another namespace's run.
	if n.OtherNamespace && !record.Namespaces {
		lacked = append(lacked, NoNamespaceWorker)
	}
	if len(lacked) == 0 {
		return NoShortfall
	}
	return slices.Min(lacked)
}

// RefusedShortfall tells for which missing worker the coordinator refused a
// dispatch with err, or NoShortfall when it did not refuse it for one.
func RefusedShortfall(err error) WorkerShortfall {
	if err == nil {
		return NoShortfall
	}
	message := strings.ToLower(err.Error())
	switch {
	// A coordinator of an earlier release words it as a switch, with
	// namespaces or projects.
	case strings.Contains(message, "no matching worker supports namespaces"),
		strings.Contains(message, "no matching worker has namespaces on"),
		strings.Contains(message, "no matching worker has projects on"):
		return NoNamespaceWorker
	case strings.Contains(message, "the dag declares connections, which no matching worker supports"):
		return NoConnectionWorker
	case strings.Contains(message, "the dag uses an identity, which no matching worker supports"):
		return NoIdentityWorker
	case strings.Contains(message, "no worker runs agent.run"):
		return NoAgentRunWorker
	case strings.Contains(message, "no worker runs chat steps"):
		return NoChatWorker
	case strings.Contains(message, "no matching worker can run a sandbox"):
		return NoSandboxWorker
	case strings.Contains(message, "no matching worker can hold steps"):
		return NoHoldWorker
	case strings.Contains(message, "no matching worker can retry a step of a child run"):
		return NoLiveRetryWorker
	case strings.Contains(message, "no workers match the required selector"):
		return NoMatchingWorker
	case strings.Contains(message, "no available workers"):
		return NoAvailableWorker
	}
	return NoShortfall
}

// Conditions returns the conditions of a DAG-run that waits for a worker with
// the labels of selector because of s, or nil for NoShortfall.
func (s WorkerShortfall) Conditions(selector map[string]string, checkedAt time.Time) []ir.DAGRunCondition {
	var conditions []ir.DAGRunCondition
	switch s {
	case NoShortfall:
		return nil
	case NoAvailableWorker:
		conditions = ir.NoAvailableWorkerConditions(checkedAt)
	case NoMatchingWorker:
		conditions = ir.NoMatchingWorkerConditions(checkedAt)
	case NoConnectionWorker:
		conditions = ir.NoConnectionWorkerConditions(checkedAt)
	case NoIdentityWorker:
		conditions = []ir.DAGRunCondition{
			ir.NewDAGRunCondition(ir.DAGRunConditionRunnable, ir.DAGRunConditionStatusFalse, ir.DAGRunReasonNoMatchingWorker,
				"The DAG-run cannot start because its DAG uses an identity, which no healthy matching worker supports. Upgrade the matching workers.", checkedAt),
			ir.NewDAGRunCondition(ir.DAGRunConditionWorkerReady, ir.DAGRunConditionStatusFalse, ir.DAGRunReasonNoMatchingWorker,
				"No healthy matching worker supports identities. Upgrade the matching workers.", checkedAt),
		}
	case NoAgentRunWorker:
		conditions = ir.NoAgentRunWorkerConditions(checkedAt)
	case NoChatWorker:
		conditions = ir.NoChatWorkerConditions(checkedAt)
	case NoSandboxWorker:
		conditions = ir.NoSandboxWorkerConditions(checkedAt)
	case NoHoldWorker:
		conditions = []ir.DAGRunCondition{
			ir.NewDAGRunCondition(ir.DAGRunConditionRunnable, ir.DAGRunConditionStatusFalse, ir.DAGRunReasonNoMatchingWorker,
				"The DAG-run cannot continue because one of its steps is on hold, and no healthy matching worker can hold steps. Upgrade the matching workers.", checkedAt),
			ir.NewDAGRunCondition(ir.DAGRunConditionWorkerReady, ir.DAGRunConditionStatusFalse, ir.DAGRunReasonNoMatchingWorker,
				"No healthy matching worker can hold steps. Upgrade the matching workers.", checkedAt),
		}
	case NoLiveRetryWorker:
		conditions = []ir.DAGRunCondition{
			ir.NewDAGRunCondition(ir.DAGRunConditionRunnable, ir.DAGRunConditionStatusFalse, ir.DAGRunReasonNoMatchingWorker,
				"The retry cannot start because no healthy matching worker can retry a step of a child run while the root run is running. Upgrade the matching workers.", checkedAt),
			ir.NewDAGRunCondition(ir.DAGRunConditionWorkerReady, ir.DAGRunConditionStatusFalse, ir.DAGRunReasonNoMatchingWorker,
				"No healthy matching worker can take this retry. Upgrade the matching workers.", checkedAt),
		}
	case NoNamespaceWorker:
		conditions = ir.NoNamespaceWorkerConditions(checkedAt)
	}
	return ir.WithWorkerSelector(conditions, selector)
}

// NoWorkerError reports that no worker can take a DAG-run now.
type NoWorkerError struct {
	Shortfall WorkerShortfall
	// Selector holds the labels of the worker that is missing.
	Selector map[string]string
}

func (e *NoWorkerError) Error() string {
	if len(e.Selector) == 0 {
		return "no worker can take the DAG-run"
	}
	return "no worker with " + ir.FormatWorkerSelector(e.Selector) + " can take the DAG-run"
}

// Same reports whether other misses the same worker for the same reason.
func (e *NoWorkerError) Same(other NoWorkerError) bool {
	return e.Shortfall == other.Shortfall && maps.Equal(e.Selector, other.Selector)
}

// Workers tells which workers are up.
type Workers struct {
	Heartbeats dispatch.WorkerHeartbeatStore
	// Certificates, when set, tells the workers in removal, which take no more
	// DAG-runs.
	Certificates persis.WorkerCertificateStore
	// OtherNamespace reports that the DAG-runs belong to a namespace other
	// than the default one.
	OtherNamespace bool
}

// Need returns what a worker must offer to take the DAG-run of dag with status,
// or nil for a new one.
func (w *Workers) Need(dag *ir.DAG, status *ir.DAGRunStatus) WorkerNeed {
	return NewWorkerNeed(dag, status, "", w.OtherNamespace)
}

// Check returns a NoWorkerError for the first of needs that no worker meets
// now, and nil when a worker meets each. A worker that stopped does not count:
// when only workers that were silent for a while meet a need, Check waits a few
// seconds for their next heartbeat.
func (w *Workers) Check(ctx context.Context, needs ...WorkerNeed) error {
	if len(needs) == 0 {
		return nil
	}
	seen, err := w.Heartbeats.List(ctx)
	if err != nil {
		return fmt.Errorf("list the workers: %w", err)
	}
	if err := w.missing(ctx, seen, needs, silentToo); err != nil {
		return err
	}
	err = w.missing(ctx, seen, needs, beating(nil))
	for deadline := time.Now().Add(beatingWithin); err != nil && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(heartbeatPoll):
		}
		records, listErr := w.Heartbeats.List(ctx)
		if listErr != nil {
			return fmt.Errorf("list the workers: %w", listErr)
		}
		err = w.Missing(ctx, records, seen, needs...)
	}
	return err
}

// Missing returns a NoWorkerError for the first of needs that no worker of
// records, read just now, meets, and nil when a worker meets each. previous
// holds the records of an earlier read, if any: a worker with a new heartbeat
// since then is up.
func (w *Workers) Missing(ctx context.Context, records, previous []dispatch.WorkerHeartbeatRecord, needs ...WorkerNeed) error {
	// What a silent worker lacks tells more than that it is silent.
	if err := w.missing(ctx, records, needs, silentToo); err != nil {
		return err
	}
	return w.missing(ctx, records, needs, beating(previous))
}

func (w *Workers) missing(ctx context.Context, records []dispatch.WorkerHeartbeatRecord, needs []WorkerNeed, up func(dispatch.WorkerHeartbeatRecord) bool) error {
	leaving := make(map[string]bool)
	stays := func(record dispatch.WorkerHeartbeatRecord) bool { return !leaving[record.WorkerID] && up(record) }
	for _, need := range needs {
		for {
			worker, shortfall := need.find(records, stays)
			if shortfall != NoShortfall {
				return &NoWorkerError{Shortfall: shortfall, Selector: need.Selector}
			}
			takesTasks, err := w.takesTasks(ctx, worker)
			if err != nil {
				return err
			}
			if takesTasks {
				break
			}
			leaving[worker.WorkerID] = true
		}
	}
	return nil
}

// takesTasks reports whether worker is not in removal.
func (w *Workers) takesTasks(ctx context.Context, worker dispatch.WorkerHeartbeatRecord) (bool, error) {
	if w.Certificates == nil || worker.CertificateID == "" {
		return true, nil
	}
	certificate, err := w.Certificates.Get(ctx, worker.CertificateID)
	if errors.Is(err, persis.ErrWorkerCertificateNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the certificate of worker %s: %w", worker.WorkerID, err)
	}
	return certificate.State.TakesTasks(), nil
}

// silentToo counts every worker with a heartbeat record, which a coordinator
// removes a while after the worker stopped.
func silentToo(dispatch.WorkerHeartbeatRecord) bool { return true }

// beating returns the function that reports whether a worker sends heartbeats:
// it sent one in the last seconds, or since previous was read. The clock of the
// coordinator that recorded the heartbeats may differ, and then only a new one
// tells.
func beating(previous []dispatch.WorkerHeartbeatRecord) func(dispatch.WorkerHeartbeatRecord) bool {
	last := make(map[string]int64, len(previous))
	for _, record := range previous {
		last[record.WorkerID] = record.LastHeartbeatAt
	}
	return func(record dispatch.WorkerHeartbeatRecord) bool {
		at, seen := last[record.WorkerID]
		return (seen && record.LastHeartbeatAt != at) || time.Since(record.LastHeartbeatTime()).Abs() <= beatingWithin
	}
}
