// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
)

// runNoticeLimit bounds the changes kept, and so the size of one read: about
// 25 KB. A read of every namespace keeps as many.
const runNoticeLimit = 100

// everyNamespaceNotices is the identifier of the topic of the latest changes
// of the runs of every namespace the caller can see.
const everyNamespaceNotices = "allnamespaces"

// noticedStatuses are the states that a change of a root run reaches to be
// kept: queued, started, waiting for approval, or ended.
var noticedStatuses = map[ir.Status]struct{}{
	ir.Queued:             {},
	ir.Running:            {},
	ir.Waiting:            {},
	ir.Succeeded:          {},
	ir.PartiallySucceeded: {},
	ir.Failed:             {},
	ir.Aborted:            {},
	ir.Rejected:           {},
}

// GetDAGRunNotices returns the latest changes of the runs that the caller
// can see. Only the run events tell of them: a server without them answers
// 501.
func (a *API) GetDAGRunNotices(ctx context.Context, _ api.GetDAGRunNoticesRequestObject) (api.GetDAGRunNoticesResponseObject, error) {
	if a.eventService == nil {
		return nil, &Error{
			HTTPStatus: http.StatusNotImplemented,
			Code:       api.ErrorCodeInternalError,
			Message:    "the changes of runs come from the event store, which this server does not run",
		}
	}
	return api.GetDAGRunNotices200JSONResponse(a.dagRunNotices(ctx)), nil
}

// GetDAGRunNoticesData returns the latest changes of runs for SSE: those of
// the namespace that ctx addresses, or of every namespace the caller can see.
// The topic parser checks the identifier.
func (a *API) GetDAGRunNoticesData(ctx context.Context, identifier string) (any, error) {
	if identifier == everyNamespaceNotices {
		return a.everyNamespaceRunNotices(ctx)
	}
	return a.dagRunNotices(ctx), nil
}

// everyNamespaceRunNotices returns the latest changes of the runs of every
// namespace the caller can see, the newest first. A namespace whose stores are
// not open yet tells of no run until they are.
func (a *API) everyNamespaceRunNotices(ctx context.Context) (api.DAGRunNotices, error) {
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return api.DAGRunNotices{}, err
	}
	visible, err := a.namespaceRequests.List(ctx, user)
	if err != nil {
		return api.DAGRunNotices{}, err
	}
	changes := make([]api.DAGRunNotice, 0)
	for _, access := range visible {
		if access.Namespace.Deleting {
			continue
		}
		target, ok := a.namespaceAPIs(access.Namespace)
		if !ok {
			continue
		}
		changes = append(changes, target.dagRunNotices(withNamespaceScope(ctx, access)).Changes...)
	}
	slices.SortStableFunc(changes, func(x, y api.DAGRunNotice) int { return cmp.Compare(y.ChangedAt, x.ChangedAt) })
	return api.DAGRunNotices{Changes: changes[:min(len(changes), runNoticeLimit)]}, nil
}

func (a *API) dagRunNotices(ctx context.Context) api.DAGRunNotices {
	// The DAG index tells the service DAGs, as for the activity, and is
	// built once when none is saved.
	service := make(map[string]struct{})
	for _, name := range a.excludedDAGNames(ctx, true) {
		service[name] = struct{}{}
	}
	filter := a.workspaceFilterForContext(ctx)
	notices := a.runNotices.read(func(name string, labels ir.Labels) bool {
		_, isService := service[name]
		return !isService && filter.MatchesLabels(labels)
	})
	// The notices are those of the namespace that ctx addresses.
	own := namespace.Namespace{Name: namespace.DefaultName, DisplayName: namespace.DefaultName}
	if access, ok := namespaceScopeFrom(ctx); ok {
		own = access.Namespace
	}
	for i := range notices.Changes {
		notices.Changes[i].Namespace = own.Name
		notices.Changes[i].NamespaceDisplayName = own.DisplayName
	}
	return notices
}

// runNotices keeps the latest changes of root runs that the run events tell
// of, oldest first. It holds no runs that the events did not tell of: a
// server that starts holds none.
type runNotices struct {
	mu      sync.Mutex
	changes []runNotice
	// last is the time of the latest change, in Unix milliseconds. Each
	// change gets a later one, so that a client can tell which changes it
	// has seen.
	last int64
	// now is the clock; nil means time.Now.
	now func() time.Time
}

type runNotice struct {
	notice api.DAGRunNotice
	labels ir.Labels
}

func (n *runNotices) clock() time.Time {
	if n.now != nil {
		return n.now()
	}
	return time.Now()
}

// record keeps the changes of one read of the run events, possibly none.
func (n *runNotices) record(changes []*eventstore.DAGRunStatusSnapshot) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, change := range changes {
		if _, ok := noticedStatuses[change.Status]; !ok {
			continue
		}
		n.last = max(n.clock().UnixMilli(), n.last+1)
		status := change.DAGRunStatus()
		run := toActivityRun(status)
		if isUnsuccessfulStatus(status.Status) {
			step, message := firstFailure(status)
			if step != "" {
				run.FailedStep = &step
			}
			if message != "" {
				run.Error = &message
			}
		}
		n.changes = append(n.changes, runNotice{
			notice: api.DAGRunNotice{ChangedAt: n.last, Run: run},
			labels: ir.NewLabels(status.Labels),
		})
	}
	if extra := len(n.changes) - runNoticeLimit; extra > 0 {
		n.changes = slices.Delete(n.changes, 0, extra)
	}
}

// read returns the kept changes that visible passes, the newest first.
func (n *runNotices) read(visible func(name string, labels ir.Labels) bool) api.DAGRunNotices {
	n.mu.Lock()
	defer n.mu.Unlock()
	notices := make([]api.DAGRunNotice, 0, len(n.changes))
	for _, change := range slices.Backward(n.changes) {
		if visible(change.notice.Run.Name, change.labels) {
			notices = append(notices, change.notice)
		}
	}
	return api.DAGRunNotices{Changes: notices}
}
