// Copyright The Dagu Authors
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

// A worker that predates namespaces, or has them off, would run another
// namespace's task as one of the default namespace, so it claims only
// default-namespace tasks.

// servesNamespaces reports whether the coordinator has namespaces on, and so
// serves the tasks of every namespace.
func (h *Handler) servesNamespaces() bool {
	return h != nil && h.namespaces != nil
}

// logDefaultOnlyWorker logs that a worker whose heartbeat does not say it
// has namespaces gets only default-namespace tasks, with both versions and what
// to upgrade.
func (h *Handler) logDefaultOnlyWorker(ctx context.Context, workerID, workerVersion string) {
	if !h.servesNamespaces() {
		return
	}
	logger.Warn(ctx, "Worker gets only tasks of the default namespace's own DAGs: it runs a Dagu version without namespaces, or has namespaces off; upgrade it to the coordinator's version and turn namespaces on",
		tag.WorkerID(workerID),
		slog.String("worker-version", workerVersion),
		slog.String("coordinator-version", config.Version))
}

// namespaceWorkerShortfall returns errNoNamespaceWorkers, naming the matching
// workers that lack namespaces and their versions, when no worker that runs
// another namespace's task matches task; nil when one does.
func namespaceWorkerShortfall(workers []dispatch.WorkerHeartbeatRecord, task *coordinatorv1.Task, needs taskNeeds) error {
	const named = 3
	var without []string
	for _, worker := range workers {
		if !needs.metByRecord(worker) ||
			!dispatch.WorkerHeartbeatMatches(worker, task.WorkerSelector, task.TargetWorkerId) {
			continue
		}
		if worker.Namespaces {
			return nil
		}
		without = append(without, fmt.Sprintf("%s (%s)", worker.WorkerID, daguVersion(worker.Version)))
	}
	sort.Strings(without)
	list := strings.Join(without[:min(len(without), named)], ", ")
	if len(without) > named {
		list += fmt.Sprintf(" and %d more", len(without)-named)
	}
	return fmt.Errorf("%w: %s; upgrade them to %s and turn namespaces on", errNoNamespaceWorkers, list, daguVersion(config.Version))
}

// daguVersion names a Dagu version as logs and errors show it.
func daguVersion(version string) string {
	if version == "" {
		return "a Dagu version that reports none"
	}
	return "Dagu " + version
}
