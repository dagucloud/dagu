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

// NewWorkerNeed returns what a worker must offer to take a DAG-run of dag.
func NewWorkerNeed(dag *ir.DAG, workerID string, otherNamespace bool) WorkerNeed {
	return WorkerNeed{
		Selector: dag.WorkerSelector, WorkerID: workerID,
		Consumers: spec.ConnectionConsumers(dag), OtherNamespace: otherNamespace,
	}
}

// WorkerShortfall tells why no worker can take a DAG-run now.
type WorkerShortfall int

const (
	// NoShortfall means that a worker can take the DAG-run.
	NoShortfall WorkerShortfall = iota
	// NoAvailableWorker means that no worker is up.
	NoAvailableWorker
	// NoMatchingWorker means that no worker carries the labels.
	NoMatchingWorker
	// NoConnectionWorker means that no matching worker runs the connection
	// consumers.
	NoConnectionWorker
	// NoIdentityWorker means that no matching worker supports the key identity.
	NoIdentityWorker
	// NoAgentRunWorker means that no matching worker runs agent.run.
	NoAgentRunWorker
	// NoChatWorker means that no matching worker runs chat steps.
	NoChatWorker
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
// can take the DAG-run, or why there is none.
func (n WorkerNeed) find(records []dispatch.WorkerHeartbeatRecord, up func(dispatch.WorkerHeartbeatRecord) bool) (dispatch.WorkerHeartbeatRecord, WorkerShortfall) {
	// The consumers other than chat steps, those other than agent.run, and those
	// other than identity tell a worker that lacks only one of them from one
	// that lacks more.
	withoutChat := slices.DeleteFunc(slices.Clone(n.Consumers), func(consumer string) bool {
		return consumer == spec.ConnectionConsumerChat
	})
	others := slices.DeleteFunc(slices.Clone(n.Consumers), spec.IsAgentRunConsumer)
	withoutIdentity := slices.DeleteFunc(slices.Clone(n.Consumers), func(consumer string) bool {
		return consumer == connection.ConsumerIdentity
	})
	healthyWorkers := 0
	tooOld, withoutChatSteps, withoutAgentRun, withoutIdentities, withoutNamespaces := false, false, false, false, false
	for _, record := range records {
		if !up(record) {
			continue
		}
		healthyWorkers++
		if !dispatch.WorkerHeartbeatMatches(record, n.Selector, n.WorkerID) {
			continue
		}
		// Only a worker that runs each connection consumer of the DAG runs
		// it, and only one with namespaces runs another namespace's run, as only
		// such a worker claims it.
		if !dispatch.RunsConnectionConsumers(record.ConnectionConsumers, n.Consumers) {
			switch {
			case dispatch.RunsConnectionConsumers(record.ConnectionConsumers, withoutChat):
				withoutChatSteps = true
			case dispatch.RunsConnectionConsumers(record.ConnectionConsumers, others):
				withoutAgentRun = true
			case dispatch.RunsConnectionConsumers(record.ConnectionConsumers, withoutIdentity):
				withoutIdentities = true
			default:
				tooOld = true
			}
			continue
		}
		if n.OtherNamespace && !record.Namespaces {
			withoutNamespaces = true
			continue
		}
		return record, NoShortfall
	}
	shortfall := NoMatchingWorker
	switch {
	case withoutNamespaces:
		shortfall = NoNamespaceWorker
	case withoutChatSteps:
		shortfall = NoChatWorker
	case withoutAgentRun:
		shortfall = NoAgentRunWorker
	case withoutIdentities:
		shortfall = NoIdentityWorker
	case tooOld:
		shortfall = NoConnectionWorker
	case healthyWorkers == 0 && len(n.Selector) == 0 && n.WorkerID == "":
		shortfall = NoAvailableWorker
	}
	return dispatch.WorkerHeartbeatRecord{}, shortfall
}

// RefusedShortfall tells for which missing worker the coordinator refused a
// dispatch with err, or NoShortfall when it did not refuse it for one.
func RefusedShortfall(err error) WorkerShortfall {
	if err == nil {
		return NoShortfall
	}
	message := strings.ToLower(err.Error())
	switch {
	// A coordinator of a release with projects words it with projects.
	case strings.Contains(message, "no matching worker has namespaces on"),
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
		conditions = ir.NoIdentityWorkerConditions(checkedAt)
	case NoAgentRunWorker:
		conditions = ir.NoAgentRunWorkerConditions(checkedAt)
	case NoChatWorker:
		conditions = ir.NoChatWorkerConditions(checkedAt)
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

// Need returns what a worker must offer to take a DAG-run of dag.
func (w *Workers) Need(dag *ir.DAG) WorkerNeed {
	return NewWorkerNeed(dag, "", w.OtherNamespace)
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
