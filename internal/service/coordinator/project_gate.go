// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"fmt"
	"log/slog"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// Workers and coordinators that predate projects, or have them off, would
// run another project's task as one of the default project:
//
//	worker without projects      claims only default-project tasks
//	coordinator without projects shares the dispatch store, so no other
//	                             project's task is queued while one is
//	                             registered

// servesProjects reports whether the coordinator has projects on, and so
// serves the tasks of every project.
func (h *Handler) servesProjects() bool {
	return h != nil && h.projects != nil
}

// logDefaultOnlyWorker logs that a worker whose heartbeat does not say it
// has projects gets only default-project tasks.
func (h *Handler) logDefaultOnlyWorker(ctx context.Context, workerID string) {
	if !h.servesProjects() {
		return
	}
	logger.Warn(ctx, "Worker gets only tasks of the default project's own DAGs: it runs a Dagu version without projects, or has projects off",
		tag.WorkerID(workerID))
}

// checkCoordinatorsServeProjects refuses another project's task while a
// coordinator that shares this one's stores does not serve every project:
// it would hand the task to its workers as a default-project task.
func (h *Handler) checkCoordinatorsServeProjects(ctx context.Context) error {
	if h.coordinators == nil {
		return nil
	}
	members, err := h.coordinators.GetServiceMembers(ctx, serviceregistry.ServiceNameCoordinator)
	if err != nil {
		return status.Error(codes.Unavailable, "failed to list the coordinators: "+err.Error())
	}
	for _, member := range members {
		if member.Projects {
			continue
		}
		reason := fmt.Sprintf("coordinator %s on %s shares this coordinator's stores but runs a Dagu version without projects, or has projects off; upgrade it to run other projects' tasks on workers", member.ID, member.Host)
		h.mu.Lock()
		logged := h.olderCoordinator == member.ID
		h.olderCoordinator = member.ID
		h.mu.Unlock()
		if !logged {
			logger.Warn(ctx, "Refusing other projects' tasks while an older coordinator is registered",
				slog.String("coordinator-id", member.ID), slog.String("reason", reason))
		}
		return status.Error(codes.FailedPrecondition, reason)
	}
	return nil
}
