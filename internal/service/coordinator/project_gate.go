// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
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
// has projects gets only default-project tasks, with both versions and what
// to upgrade.
func (h *Handler) logDefaultOnlyWorker(ctx context.Context, workerID, workerVersion string) {
	if !h.servesProjects() {
		return
	}
	logger.Warn(ctx, "Worker gets only tasks of the default project's own DAGs: it runs a Dagu version without projects, or has projects off; upgrade it to the coordinator's version and turn projects on",
		tag.WorkerID(workerID),
		slog.String("worker-version", workerVersion),
		slog.String("coordinator-version", config.Version))
}

// projectWorkerShortfall returns errNoProjectWorkers, naming the matching
// workers that lack projects and their versions, when no worker that runs
// another project's task matches task; nil when one does.
func projectWorkerShortfall(workers []dispatch.WorkerHeartbeatRecord, task *coordinatorv1.Task, consumers []string) error {
	const named = 3
	var without []string
	for _, worker := range workers {
		if !dispatch.RunsConnectionConsumers(worker.ConnectionConsumers, consumers) ||
			!dispatch.WorkerHeartbeatMatches(worker, task.WorkerSelector, task.TargetWorkerId) {
			continue
		}
		if worker.Projects {
			return nil
		}
		without = append(without, fmt.Sprintf("%s (%s)", worker.WorkerID, daguVersion(worker.Version)))
	}
	sort.Strings(without)
	list := strings.Join(without[:min(len(without), named)], ", ")
	if len(without) > named {
		list += fmt.Sprintf(" and %d more", len(without)-named)
	}
	return fmt.Errorf("%w: %s; upgrade them to %s and turn projects on", errNoProjectWorkers, list, daguVersion(config.Version))
}

// daguVersion names a Dagu version as logs and errors show it.
func daguVersion(version string) string {
	if version == "" {
		return "a Dagu version that reports none"
	}
	return "Dagu " + version
}
