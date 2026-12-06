// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
)

// A worker that predates projects, or has them off, would run another
// project's task as one of the default project, so it claims only
// default-project tasks.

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
