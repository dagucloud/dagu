// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
)

// While namespaces are on, every namespace shares the queues defined in
// config.yaml, whose limits count the runs of every namespace. The queue
// paths list such a queue's runs of the namespaces the caller can see, and
// count those of the others without naming them:
//
//	shared queue ──▶ admitted runs ──▶ visible namespace: read, listed
//	                               └─▶ other namespace:   counted
//	             ──▶ queue index   ──▶ visible namespace: read, listed
//	                               └─▶ other namespace:   counted, unread

// sharedQueueView is what one request sees of the shared queues.
type sharedQueueView struct {
	store queue.SharedQueues
	// names holds the names of the shared queues.
	names map[string]struct{}
	// namespaces holds the caller's access to each namespace it can see, by
	// the ID that a queued item records for it.
	namespaces map[string]namespaceaccess.Access
	// lines holds each shared queue's line once read, so that one request
	// sees one line of each queue, its slot holders included.
	lines map[string]queue.SharedLine
}

// sharesQueues reports whether the queues defined in config.yaml hold the
// runs of every namespace.
func (a *API) sharesQueues() bool {
	return a.sharedQueues != nil && a.NamespacesEnabled()
}

// sharedQueueView returns what the caller sees of the shared queues, or nil
// while namespaces are off.
func (a *API) sharedQueueView(ctx context.Context) (*sharedQueueView, error) {
	if !a.sharesQueues() {
		return nil, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, err
	}
	visible, err := a.namespaceRequests.List(ctx, user)
	if err != nil {
		return nil, err
	}
	view := &sharedQueueView{
		store:      a.sharedQueues,
		names:      make(map[string]struct{}),
		namespaces: make(map[string]namespaceaccess.Access, len(visible)),
		lines:      make(map[string]queue.SharedLine),
	}
	if a.config != nil && a.config.Queues.Enabled {
		for _, q := range a.config.Queues.Config {
			view.names[q.Name] = struct{}{}
		}
	}
	for _, access := range visible {
		view.namespaces[queuedNamespaceID(access.Namespace)] = access
	}
	return view, nil
}

// queuedNamespaceID returns the ID that a queued item records for p: none for
// the default namespace.
func queuedNamespaceID(p namespace.Namespace) string {
	if strings.EqualFold(p.Name, namespace.DefaultName) {
		return ""
	}
	return p.ID
}

// shares reports whether the queue called name is a shared one.
func (v *sharedQueueView) shares(name string) bool {
	if v == nil {
		return false
	}
	_, ok := v.names[name]
	return ok
}

// line returns the line of the shared queue called name, which it reads on
// first use.
func (v *sharedQueueView) line(ctx context.Context, name string) (queue.SharedLine, error) {
	if line, ok := v.lines[name]; ok {
		return line, nil
	}
	line, err := v.store.ReadShared(ctx, name, v.visible)
	if err != nil {
		return nil, err
	}
	v.lines[name] = line
	return line, nil
}

// sortedNames returns the names of the shared queues, sorted.
func (v *sharedQueueView) sortedNames() []string {
	if v == nil {
		return nil
	}
	names := make([]string, 0, len(v.names))
	for name := range v.names {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// visible reports whether the caller can see the namespace whose queued item
// records namespaceID.
func (v *sharedQueueView) visible(namespaceID string) bool {
	_, ok := v.namespaces[namespaceID]
	return ok
}

// collectSharedRunning adds to each shared queue in queueMap, or to
// onlyQueue alone when set, the runs of the namespaces the caller can see
// that hold its slots, and counts those of the others. A queue whose line
// cannot be read is left as it is, and the other queues are still read.
func (a *API) collectSharedRunning(ctx context.Context, view *sharedQueueView, queueMap map[string]*queueInfo, onlyQueue string, scan queueScan, reads *scanBudget) {
	for _, name := range view.sortedNames() {
		q, ok := queueMap[name]
		if !ok || (onlyQueue != "" && name != onlyQueue) {
			continue
		}
		line, err := view.line(ctx, name)
		if err != nil {
			// Counting the queue's waiting runs reads the line again, and
			// reports the failure as a failed count does.
			logger.Warn(ctx, "Failed to read the runs that hold queue slots",
				tag.Queue(name),
				tag.Error(err))
			continue
		}
		runs := line.Admitted()
		q.held = len(runs)
		for _, run := range runs {
			access, ok := view.namespaces[run.NamespaceID]
			if !ok {
				q.hiddenRunning++
				continue
			}
			if reads.exhausted() {
				q.runningCapped = true
				continue
			}
			reads.consume()
			summary, ok := a.sharedRunningSummary(ctx, access, run.DAGRun)
			if ok && scan.accepts(summary) {
				q.running = append(q.running, summary)
			}
		}
	}
}

// sharedRunningSummary returns the summary of a run of the namespace access
// names that holds a slot of a shared queue, and false once it does not.
func (a *API) sharedRunningSummary(ctx context.Context, access namespaceaccess.Access, ref ir.DAGRunRef) (api.DAGRunSummary, bool) {
	target, ok := a.namespaceAPIs(access.Namespace)
	if !ok {
		return api.DAGRunSummary{}, false
	}
	attempt, err := target.dagRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return api.DAGRunSummary{}, false
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return api.DAGRunSummary{}, false
	}
	summary, ok := slotHolderSummary(status)
	if ok {
		summary.Namespace = new(access.Namespace.Name)
	}
	return summary, ok
}

// queuedReader reads the waiting runs of one queue.
type queuedReader interface {
	// list returns up to limit items from cursor on.
	list(ctx context.Context, cursor string, limit int) (pagination.CursorResult[queue.QueuedItemData], error)
	// summary returns the summary of ref, the run that item queues.
	summary(ctx context.Context, item queue.QueuedItemData, ref ir.DAGRunRef) (api.DAGRunSummary, error)
}

// queuedReaderFor returns the reader of the queue called name: a shared
// queue's runs of the namespaces the caller can see, or the runs of the
// namespace of the API.
func (a *API) queuedReaderFor(view *sharedQueueView, name string) queuedReader {
	if view.shares(name) {
		return &sharedQueued{a: a, view: view, name: name}
	}
	return ownQueued{a: a, name: name}
}

// ownQueued reads a queue of the namespace of the API.
type ownQueued struct {
	a    *API
	name string
}

func (o ownQueued) list(ctx context.Context, cursor string, limit int) (pagination.CursorResult[queue.QueuedItemData], error) {
	return o.a.queueStore.ListCursor(ctx, o.name, cursor, limit)
}

func (o ownQueued) summary(ctx context.Context, _ queue.QueuedItemData, ref ir.DAGRunRef) (api.DAGRunSummary, error) {
	return o.a.fetchDAGRunSummary(ctx, ref)
}

// sharedQueued reads a shared queue's waiting runs of the namespaces the
// caller can see, paging through the line the request read.
type sharedQueued struct {
	a    *API
	view *sharedQueueView
	name string
}

func (s *sharedQueued) list(ctx context.Context, cursor string, limit int) (pagination.CursorResult[queue.QueuedItemData], error) {
	line, err := s.view.line(ctx, s.name)
	if err != nil {
		return pagination.CursorResult[queue.QueuedItemData]{}, err
	}
	return line.Page(ctx, cursor, limit)
}

func (s *sharedQueued) summary(ctx context.Context, item queue.QueuedItemData, ref ir.DAGRunRef) (api.DAGRunSummary, error) {
	var namespaceID string
	if p, ok := item.(queue.NamespaceItem); ok {
		namespaceID = p.NamespaceID()
	}
	access, ok := s.view.namespaces[namespaceID]
	if !ok {
		return api.DAGRunSummary{}, namespaceNotFound(namespaceID)
	}
	target, ok := s.a.namespaceAPIs(access.Namespace)
	if !ok {
		return api.DAGRunSummary{}, namespaceUnserved(access.Namespace, access.Namespace.Name)
	}
	summary, err := target.fetchDAGRunSummary(withNamespaceScope(ctx, access), ref)
	if err != nil {
		return summary, err
	}
	summary.Namespace = new(access.Namespace.Name)
	return summary, nil
}

// hiddenCount returns how many runs of the namespaces the caller cannot see
// wait in the whole queue.
func (s *sharedQueued) hiddenCount(ctx context.Context) (int, error) {
	line, err := s.view.line(ctx, s.name)
	if err != nil {
		return 0, err
	}
	return line.Hidden(), nil
}

// countQueued counts the waiting runs of the queue called name, and, for a
// shared queue, those of the namespaces the caller cannot see.
func (a *API) countQueued(ctx context.Context, view *sharedQueueView, name string, budget *scanBudget, scan queueScan) (visibleQueued, error) {
	reader := a.queuedReaderFor(view, name)
	queued, err := a.countVisibleQueuedItems(ctx, reader, budget, scan)
	if err != nil {
		return queued, err
	}
	if shared, ok := reader.(*sharedQueued); ok {
		queued.hidden, err = shared.hiddenCount(ctx)
	}
	return queued, err
}
