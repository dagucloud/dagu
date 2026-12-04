// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// olderCoordinatorRecheck is how long a worker with projects on polls no
// more a coordinator that answered a poll without projects. The coordinator
// may be upgraded in place meanwhile.
const olderCoordinatorRecheck = 5 * time.Minute

// errNoCoordinatorServesProjects fails a poll of a worker with projects on
// while every coordinator it knows answered without projects.
var errNoCoordinatorServesProjects = status.Error(codes.Unavailable, "no coordinator serves projects: every coordinator runs a Dagu version without projects, or has projects off")

// olderCoordinators holds, for a client that knows its coordinators only
// by address, which ones answered with projects and which without, each
// refusal until its recheck. They are as many as the coordinators.
type olderCoordinators struct {
	mu        sync.Mutex
	until     map[string]time.Time
	confirmed map[string]bool
}

// refuse records that the coordinator member answered without projects at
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
	delete(o.confirmed, key)
	return first
}

// confirm records that the coordinator member answered with projects.
func (o *olderCoordinators) confirm(member serviceregistry.HostInfo) {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := coordinatorMemberKey(member)
	if o.confirmed == nil {
		o.confirmed = make(map[string]bool)
	}
	o.confirmed[key] = true
	delete(o.until, key)
}

// serving returns the members not refused at now, and with confirmed only
// those that answered with projects.
func (o *olderCoordinators) serving(members []serviceregistry.HostInfo, now time.Time, confirmed bool) []serviceregistry.HostInfo {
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
		if confirmed && !o.confirmed[key] {
			continue
		}
		serving = append(serving, member)
	}
	return serving
}

// servingMembers returns the members that serve every project: those whose
// registry entry says so, or, from a fixed list of addresses that says
// nothing, those not refused, and with confirmed only those that answered
// a poll or heartbeat with projects. It fails when none is left.
func (cli *clientImpl) servingMembers(members []serviceregistry.HostInfo, confirmed bool) ([]serviceregistry.HostInfo, error) {
	var serving []serviceregistry.HostInfo
	if _, fixed := cli.registry.(*StaticRegistry); fixed {
		serving = cli.older.serving(members, time.Now(), confirmed)
	} else {
		for _, member := range members {
			if member.Projects {
				serving = append(serving, member)
			}
		}
	}
	if len(serving) == 0 {
		return nil, errNoCoordinatorServesProjects
	}
	return serving, nil
}

// projectMembers returns the members that may take a call addressing
// scope. A coordinator without projects would look the run up among the
// default project's, so another project's call goes only to members known
// to serve every project.
func (cli *clientImpl) projectMembers(members []serviceregistry.HostInfo, scope dispatch.ProjectScope) ([]serviceregistry.HostInfo, error) {
	if scope == (dispatch.ProjectScope{}) {
		return members, nil
	}
	return cli.servingMembers(members, true)
}

// checkServesProjects records whether the coordinator member answered a
// call of a client with projects on with projects, and refuses it when
// not.
func (cli *clientImpl) checkServesProjects(ctx context.Context, member serviceregistry.HostInfo, projects bool) error {
	if projects {
		cli.older.confirm(member)
		return nil
	}
	return cli.refuseOlderCoordinator(ctx, member)
}

// refuseOlderCoordinator records and logs that the coordinator member
// answered the poll of a worker with projects on without projects. The task
// it answered with, if any, is not run: its claim lapses and the task
// returns to the queue.
func (cli *clientImpl) refuseOlderCoordinator(ctx context.Context, member serviceregistry.HostInfo) error {
	if cli.older.refuse(member, time.Now()) {
		logger.Warn(ctx, "Taking no task from a coordinator that runs a Dagu version without projects, or has projects off, since this worker has projects on; upgrade the coordinator",
			slog.String("coordinator-id", member.ID),
			tag.Host(member.Host),
			tag.Port(member.Port))
	}
	return errors.New("coordinator " + member.ID + " does not serve projects")
}
