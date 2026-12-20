// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// olderCoordinatorRecheck is how long a worker with namespaces on polls no
// more a coordinator that answered a poll without namespaces. The coordinator
// may be upgraded in place meanwhile.
const olderCoordinatorRecheck = 5 * time.Minute

// withoutNamespaces says why a worker with namespaces on takes no task from a
// coordinator, and what to change.
const withoutNamespaces = "answers without namespaces, as it runs a Dagu version older than this worker's or has namespaces off; upgrade it to the worker's version and turn namespaces on"

// errNoCoordinatorServesNamespaces fails a poll or heartbeat of a worker with
// namespaces on while every coordinator it knows answered without namespaces.
var errNoCoordinatorServesNamespaces = fmt.Errorf("no coordinator serves namespaces: every coordinator answers without namespaces, so it runs a Dagu version older than this worker's %s or has namespaces off; upgrade the coordinators to %s and turn namespaces on",
	daguVersion(config.Version), daguVersion(config.Version))

// olderCoordinators holds the coordinators a worker with namespaces on takes
// no task from, each until its recheck. They are as many as the
// coordinators.
type olderCoordinators struct {
	mu    sync.Mutex
	until map[string]time.Time
	// polls cancels, by coordinator, the polls waiting on it, so a refusal
	// that a heartbeat learns ends them.
	polls map[string]map[*context.CancelFunc]struct{}
}

// track records the poll that cancel ends as waiting on the coordinator
// member, and returns what forgets it. A poll of a coordinator refused
// meanwhile ends at once.
func (o *olderCoordinators) track(member serviceregistry.HostInfo, cancel context.CancelFunc) func() {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := coordinatorMemberKey(member)
	if time.Now().Before(o.until[key]) {
		cancel()
	}
	if o.polls == nil {
		o.polls = make(map[string]map[*context.CancelFunc]struct{})
	}
	if o.polls[key] == nil {
		o.polls[key] = make(map[*context.CancelFunc]struct{})
	}
	o.polls[key][&cancel] = struct{}{}
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(o.polls[key], &cancel)
		if len(o.polls[key]) == 0 {
			delete(o.polls, key)
		}
	}
}

// refuse records that the coordinator member answered without namespaces at
// now. It reports whether the coordinator was not refused already, so the
// refusal is logged once per recheck.
func (o *olderCoordinators) refuse(member serviceregistry.HostInfo, now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := coordinatorMemberKey(member)
	first := !now.Before(o.until[key])
	if o.until == nil {
		o.until = make(map[string]time.Time)
	}
	o.until[key] = now.Add(olderCoordinatorRecheck)
	for cancel := range o.polls[key] {
		(*cancel)()
	}
	return first
}

// serving returns the members not refused at now.
func (o *olderCoordinators) serving(members []serviceregistry.HostInfo, now time.Time) []serviceregistry.HostInfo {
	o.mu.Lock()
	defer o.mu.Unlock()
	serving := make([]serviceregistry.HostInfo, 0, len(members))
	for _, member := range members {
		key := coordinatorMemberKey(member)
		if until, ok := o.until[key]; ok {
			if now.Before(until) {
				continue
			}
			delete(o.until, key)
		}
		serving = append(serving, member)
	}
	return serving
}

// refuseOlderCoordinator records and logs that the coordinator member
// answered a poll or heartbeat of a worker with namespaces on without
// namespaces. The task it answered with, if any, is not run: its claim lapses
// and the task returns to the queue.
func (cli *clientImpl) refuseOlderCoordinator(ctx context.Context, member serviceregistry.HostInfo) error {
	if cli.older.refuse(member, time.Now()) {
		logger.Warn(ctx, "Taking no task from a coordinator that "+withoutNamespaces,
			slog.String("coordinator-id", member.ID),
			tag.Host(member.Host),
			tag.Port(member.Port),
			slog.String("worker-version", config.Version))
	}
	return errors.New("coordinator " + member.ID + " does not serve namespaces")
}

// namespaceMembers returns the members that may take a call for the runs
// scope addresses: every member for the default namespace's own DAGs, and
// otherwise those this client has not refused, which would look the run up
// among the default namespace's.
func (cli *clientImpl) namespaceMembers(members []serviceregistry.HostInfo, scope dispatch.NamespaceScope) ([]serviceregistry.HostInfo, error) {
	if scope == (dispatch.NamespaceScope{}) {
		return members, nil
	}
	if members = cli.older.serving(members, time.Now()); len(members) == 0 {
		return nil, errNoCoordinatorServesNamespaces
	}
	return members, nil
}
