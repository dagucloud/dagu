// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

// Limits on the queues one report lists; queues_total counts them all.
const (
	maxQueues = 256
	// maxQueueNameLen is the longest queue name Dagu Console takes; a queue
	// with a longer name is left out.
	maxQueueNameLen = 128
	// queuesEvery is how long one read of the queues serves reports, so
	// reports sent early do not read them again.
	queuesEvery = time.Minute
	// maxQueueReasons bounds the queued runs one read opens to say why
	// they wait, and reasonAfter is how long the next run in line waits,
	// with room in its queue, before a read asks.
	maxQueueReasons = 50
	reasonAfter     = time.Minute
)

// Queues is what reports read of the server's queues. A nil Store leaves
// queues out of reports; a nil Procs, Leases, or Runs leaves out what it
// tells. A report whose read of the queues or of the runs in progress
// fails leaves the queues out, rather than send counts that are short.
//
// While namespaces are on, Store holds the queues config.yaml defines, which
// every namespace shares, and Shared names them. Each namespace's own queues
// and its runs on the server's processes come from the namespace
// (Namespace.Queues and Namespace.Procs), and its queued runs are read through
// Namespace.Runs; Procs and Runs are not used.
type Queues struct {
	// Store sums up the queues that hold queued runs, and reads a queue's
	// next run in line.
	Store QueueStore
	// Procs lists the runs in progress on the server's own processes, by
	// queue, and Leases those on distributed workers.
	Procs  ProcLister
	Leases LeaseLister
	// Runs opens a queued run's attempt, to read why it cannot start.
	Runs RunFinder
	// Capacity is how many runs of the queue may run at once; a queue runs
	// at least one, as the scheduler does.
	Capacity func(queue string) int
	// Shared names the queues config.yaml defines while namespaces are on.
	Shared []string

	// namespaces lists the namespaces while they are on, and is nil while they
	// are off. Reports set it from the reporter.
	namespaces func() ([]Namespace, bool)
}

// QueueStore sums up the queues that hold queued runs and reads a queued
// run by its item ID.
type QueueStore interface {
	queue.Summarizer
	GetByItemID(ctx context.Context, name, itemID string) (queue.QueuedItemData, error)
}

// ProcLister lists the runs in progress on the server's own processes, by
// queue.
type ProcLister interface {
	ListAllAlive(ctx context.Context) (map[string][]ir.DAGRunRef, error)
}

// LeaseLister lists the leases of runs on distributed workers.
type LeaseLister interface {
	ListAll(ctx context.Context) ([]dispatch.DAGRunLease, error)
}

// RunFinder finds a run's latest attempt.
type RunFinder interface {
	FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error)
}

// queueHealth is a queue in a report's health: how many runs wait and run,
// how many may run at once, when the next run in line was queued, and,
// when the server knows, why it cannot start.
type queueHealth struct {
	// Namespace is the namespace whose own queue it is, and zero for a queue
	// config.yaml defines or while namespaces are off.
	Namespace     reportedNamespace `json:"namespace,omitzero"`
	Name          string            `json:"name"`
	Queued        int               `json:"queued"`
	Running       int               `json:"running"`
	MaxActive     int               `json:"max_active"`
	NextQueuedAt  string            `json:"next_queued_at,omitempty"`
	BlockedReason string            `json:"blocked_reason,omitempty"`

	// next is the next run in line, by its item ID and when it was queued.
	next   string
	nextAt time.Time
}

// queueRead is one read of the queues, when it was made, and what it asked
// of why queues' next runs wait.
type queueRead struct {
	queues []queueHealth
	total  int
	at     time.Time
	checks reasonChecks
}

// queueKey identifies a queue in a read: by its name, and by the ID of the
// namespace whose own queue it is, empty for any other.
type queueKey struct{ namespace, name string }

func (h *queueHealth) key() queueKey { return queueKey{namespace: h.Namespace.ID, name: h.Name} }

// reasonChecks are, by queue, why its next run waited when a read last
// asked, when it asked, and that run's item ID.
type reasonChecks map[queueKey]reasonCheck

type reasonCheck struct {
	reason string
	at     time.Time
	next   string
}

// read lists the queues that hold queued or running runs as of now, up to
// maxQueues, in the order queueRank gives, and counts them all. checks are
// what earlier reads asked of why queues' next runs wait. It returns false
// when the namespaces, the queues, or the runs in progress cannot be read.
func (q Queues) read(ctx context.Context, now time.Time, checks reasonChecks) (queueRead, bool) {
	lines, ok := q.lines()
	if !ok {
		return queueRead{}, false
	}
	byKey := make(map[queueKey]*queueHealth)
	add := func(key queueKey) *queueHealth {
		h, ok := byKey[key]
		if !ok {
			h = &queueHealth{Namespace: lines.namespace(key.namespace), Name: key.name, MaxActive: q.capacity(key.name)}
			byKey[key] = h
		}
		return h
	}
	for _, src := range lines.stores() {
		summaries, err := src.store.Summaries(ctx)
		if err != nil {
			logger.Debug(ctx, "Failed to read the queues for the server report", tag.Error(err))
			return queueRead{}, false
		}
		for _, s := range summaries {
			if src.namespace != "" && lines.shares(s.Name) {
				continue
			}
			h := add(queueKey{namespace: src.namespace, name: s.Name})
			h.Queued, h.next, h.nextAt = s.Queued, s.Next, s.NextQueuedAt
			if !s.NextQueuedAt.IsZero() {
				h.NextQueuedAt = formatTime(s.NextQueuedAt)
			}
		}
	}
	running, ok := lines.running(ctx, now)
	if !ok {
		return queueRead{}, false
	}
	for key, n := range running {
		add(key).Running = n
	}

	queues := make([]queueHealth, 0, len(byKey))
	for key, h := range byKey {
		if key.name != "" && len(key.name) <= maxQueueNameLen {
			queues = append(queues, *h)
		}
	}
	checks = lines.explain(ctx, queues, now, checks)
	slices.SortFunc(queues, func(a, b queueHealth) int {
		return cmp.Or(
			cmp.Compare(queueRank(a), queueRank(b)),
			compareWaiting(a.nextAt, b.nextAt),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Namespace.Name, b.Namespace.Name),
		)
	})
	total := len(queues)
	return queueRead{queues: queues[:min(total, maxQueues)], total: total, at: now, checks: checks}, true
}

// queueLines is what one read lists: the server's queues while namespaces are
// off, and while they are on, the queues every namespace shares and each
// namespace's own.
type queueLines struct {
	Queues
	// namespaces are the namespaces by ID, and scopes their IDs by the namespace
	// ID their runs' leases and queued items carry. Both are nil while
	// namespaces are off.
	namespaces map[string]Namespace
	scopes     map[string]string
	shared     map[string]struct{}
}

// queueSource is a store of queues and the ID of the namespace whose own
// queues it holds, empty for any other.
type queueSource struct {
	namespace string
	store     QueueStore
}

// procSource lists the runs in progress on the server's processes of the
// namespace that scope names.
type procSource struct {
	scope string
	procs ProcLister
}

// lines returns what a read lists, and false when the namespaces are not
// known.
func (q Queues) lines() (queueLines, bool) {
	lines := queueLines{Queues: q}
	if q.namespaces == nil {
		return lines, true
	}
	namespaces, ok := q.namespaces()
	if !ok {
		return queueLines{}, false
	}
	lines.namespaces = make(map[string]Namespace, len(namespaces))
	lines.scopes = make(map[string]string, len(namespaces))
	for _, p := range namespaces {
		lines.namespaces[p.ID] = p
		lines.scopes[scopeID(p)] = p.ID
	}
	lines.shared = make(map[string]struct{}, len(q.Shared))
	for _, name := range q.Shared {
		lines.shared[name] = struct{}{}
	}
	return lines, true
}

// scopeID is the namespace ID that p's runs' leases and queued items carry:
// empty for the default namespace.
func scopeID(p Namespace) string {
	if p.Name == namespace.DefaultName {
		return ""
	}
	return p.ID
}

func (l queueLines) namespace(id string) reportedNamespace {
	p, ok := l.namespaces[id]
	if !ok {
		return reportedNamespace{}
	}
	return reportedNamespace{ID: p.ID, Name: p.Name, DisplayName: p.DisplayName}
}

// shares reports whether every namespace shares the queue called name.
func (l queueLines) shares(name string) bool {
	_, ok := l.shared[name]
	return ok
}

// stores returns the stores of the queues listed.
func (l queueLines) stores() []queueSource {
	stores := []queueSource{{store: l.Store}}
	for _, p := range l.namespaces {
		if p.Queues != nil {
			stores = append(stores, queueSource{namespace: p.ID, store: p.Queues})
		}
	}
	return stores
}

func (l queueLines) procs() []procSource {
	if l.namespaces == nil {
		if l.Procs == nil {
			return nil
		}
		return []procSource{{procs: l.Procs}}
	}
	var procs []procSource
	for _, p := range l.namespaces {
		if p.Procs != nil {
			procs = append(procs, procSource{scope: scopeID(p), procs: p.Procs})
		}
	}
	return procs
}

// owner returns the ID of the namespace whose own queue name is, for a run of
// the namespace that scope names: empty while namespaces are off or for a
// queue every namespace shares, and false for a namespace not listed.
func (l queueLines) owner(scope, name string) (string, bool) {
	if l.namespaces == nil || l.shares(name) {
		return "", true
	}
	id, ok := l.scopes[scope]
	return id, ok
}

// running counts the runs in progress on the server's processes and on
// distributed workers, by queue, each run once. It returns false when
// either cannot be read.
func (l queueLines) running(ctx context.Context, now time.Time) (map[queueKey]int, bool) {
	type runKey struct {
		scope string
		run   ir.DAGRunRef
	}
	counts := make(map[queueKey]int)
	counted := make(map[runKey]struct{})
	for _, src := range l.procs() {
		alive, err := src.procs.ListAllAlive(ctx)
		if err != nil {
			logger.Debug(ctx, "Failed to read the runs in progress for the server report", tag.Error(err))
			return nil, false
		}
		for name, runs := range alive {
			owner, _ := l.owner(src.scope, name)
			counts[queueKey{namespace: owner, name: name}] += len(runs)
			for _, run := range runs {
				counted[runKey{scope: src.scope, run: run}] = struct{}{}
			}
		}
	}
	if l.Leases != nil {
		leases, err := l.Leases.ListAll(ctx)
		if err != nil {
			logger.Debug(ctx, "Failed to read the distributed runs for the server report", tag.Error(err))
			return nil, false
		}
		// Leases are kept per attempt, so a run can hold more than one.
		for _, lease := range leases {
			key := runKey{scope: lease.Namespace.ID, run: lease.DAGRun}
			if _, seen := counted[key]; seen || !lease.IsFresh(now, dagrun.DefaultStaleLeaseThreshold) {
				continue
			}
			counted[key] = struct{}{}
			name := cmp.Or(lease.QueueName, lease.DAGRun.Name)
			if owner, ok := l.owner(lease.Namespace.ID, name); ok {
				counts[queueKey{namespace: owner, name: name}]++
			}
		}
	}
	return counts, true
}

// explain says why the next run cannot start, of each queue with room
// whose next run waited reasonAfter. It asks of at most maxQueueReasons of
// them, those an earlier read asked of longest ago first, then the longest
// waits, then by name, so with more of them each is asked in turn; the
// others keep the answer an earlier read got of the same next run. A queue
// whose next run changed counts as not asked. It returns what it and
// earlier reads asked of the queues still waiting.
func (l queueLines) explain(ctx context.Context, queues []queueHealth, now time.Time, prev reasonChecks) reasonChecks {
	checks := make(reasonChecks)
	if l.namespaces == nil && l.Runs == nil {
		return checks
	}
	var waiting []*queueHealth
	for i := range queues {
		h := &queues[i]
		if h.next != "" && h.Running < h.MaxActive && now.Sub(h.nextAt) >= reasonAfter {
			waiting = append(waiting, h)
		}
	}
	asked := func(h *queueHealth) (reasonCheck, bool) {
		c, ok := prev[h.key()]
		return c, ok && c.next == h.next
	}
	askedAt := func(h *queueHealth) time.Time {
		if c, ok := asked(h); ok {
			return c.at
		}
		return time.Time{}
	}
	slices.SortFunc(waiting, func(a, b *queueHealth) int {
		return cmp.Or(askedAt(a).Compare(askedAt(b)), a.nextAt.Compare(b.nextAt), cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Namespace.Name, b.Namespace.Name))
	})
	for i, h := range waiting {
		if i < maxQueueReasons {
			h.BlockedReason = l.blockedReason(ctx, h)
			checks[h.key()] = reasonCheck{reason: h.BlockedReason, at: now, next: h.next}
		} else if c, ok := asked(h); ok {
			h.BlockedReason = c.reason
			checks[h.key()] = c
		}
	}
	return checks
}

// blockedReason is why the queue's next run cannot start for want of a
// worker, or "" when its status says nothing of it or cannot be read.
func (l queueLines) blockedReason(ctx context.Context, h *queueHealth) string {
	reason, err := l.readBlockedReason(ctx, h)
	if err != nil {
		logger.Debug(ctx, "Failed to read why a queue's next run waits for the server report", tag.Queue(h.Name), tag.Error(err))
	}
	return reason
}

// readBlockedReason reads the queue's next run as summed up, so the answer
// is about the run its check names.
func (l queueLines) readBlockedReason(ctx context.Context, h *queueHealth) (string, error) {
	store := l.Store
	if h.Namespace.ID != "" {
		store = l.namespaces[h.Namespace.ID].Queues
	}
	item, err := store.GetByItemID(ctx, h.Name, h.next)
	if err != nil {
		return "", err
	}
	ref, err := item.Data()
	runs := l.runsOf(h.Namespace.ID, item)
	if err != nil || ref == nil || runs == nil {
		return "", err
	}
	attempt, err := runs.FindAttempt(ctx, *ref)
	if err != nil {
		return "", err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil || status == nil {
		return "", err
	}
	return workerBlockReason(status.Conditions), nil
}

// runsOf returns what reads the run of item, queued in the own queue of the
// namespace with the given ID or, when it is empty, in a queue no single
// namespace owns. It returns nil when nothing does.
func (l queueLines) runsOf(namespaceID string, item queue.QueuedItemData) RunFinder {
	if l.namespaces == nil {
		return l.Runs
	}
	if namespaceID == "" {
		scoped, ok := item.(queue.NamespaceItem)
		if !ok {
			return nil
		}
		if namespaceID, ok = l.scopes[scoped.NamespaceID()]; !ok {
			return nil
		}
	}
	return l.namespaces[namespaceID].Runs
}

// workerBlockReason is the reason a run's conditions give for why it cannot
// start for want of a worker, or "".
func workerBlockReason(conditions []ir.DAGRunCondition) string {
	for _, c := range conditions {
		if c.Type != ir.DAGRunConditionRunnable || c.Status == ir.DAGRunConditionStatusTrue {
			continue
		}
		switch c.Reason {
		case ir.DAGRunReasonNoMatchingWorker, ir.DAGRunReasonNoAvailableWorker, ir.DAGRunReasonWorkerDispatchUnavailable:
			return c.Reason
		}
	}
	return ""
}

func (q Queues) capacity(name string) int {
	if q.Capacity == nil {
		return 1
	}
	return max(q.Capacity(name), 1)
}

// queueRank orders the queues a report lists: those whose next run waits
// for a worker first, then those with room whose next run has not started,
// then those whose runs fill them, then those with nothing queued. A full
// queue's next run waits for its own runs, so it is busy, not stuck.
func queueRank(h queueHealth) int {
	switch {
	case h.BlockedReason != "":
		return 0
	case h.Queued > 0 && h.Running < h.MaxActive:
		return 1
	case h.Queued > 0:
		return 2
	}
	return 3
}

// compareWaiting orders the earlier queued first, and one with nothing
// queued last.
func compareWaiting(a, b time.Time) int {
	switch {
	case a.IsZero() && b.IsZero():
		return 0
	case a.IsZero():
		return 1
	case b.IsZero():
		return -1
	}
	return a.Compare(b)
}
