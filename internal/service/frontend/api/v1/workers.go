// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/upgrade"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// workerConnections maps how a worker connects from the coordinator's report.
var workerConnections = map[coordinatorv1.WorkerConnection]api.WorkerConnection{
	coordinatorv1.WorkerConnection_WORKER_CONNECTION_CERTIFICATE: api.WorkerConnectionCertificate,
	coordinatorv1.WorkerConnection_WORKER_CONNECTION_TLS:         api.WorkerConnectionTls,
	coordinatorv1.WorkerConnection_WORKER_CONNECTION_PLAINTEXT:   api.WorkerConnectionPlaintext,
}

// GetWorkers implements the getWorkers operation
func (a *API) GetWorkers(ctx context.Context, _ api.GetWorkersRequestObject) (api.GetWorkersResponseObject, error) {
	if err := a.requireDeveloperOrAbove(ctx); err != nil {
		return nil, err
	}
	logger.Debug(ctx, "GetWorkers called")

	errs := []string{}
	workers := []api.Worker{}

	// Check if coordinator client is available
	if a.coordinatorCli == nil {
		return api.GetWorkers200JSONResponse{
			Workers:     workers,
			Errors:      []string{"Coordinator service not configured"},
			ErrorReason: new(api.WorkerAccessReasonNoCoordinator),
		}, nil
	}

	// Call the dispatcher to get workers from all coordinators
	workerInfos, err := a.coordinatorCli.GetWorkers(ctx)
	var reason *api.WorkerAccessReason
	if err != nil {
		errs = append(errs, err.Error())
		// A reason explains a read that no coordinator answered.
		if !errors.Is(err, coordinator.ErrPartialWorkers) {
			reason = errorReason(coordinatorCallError(err))
		}
	}

	namespaces, err := a.runningTaskNamespaces(ctx)
	if err != nil {
		return nil, err
	}

	// Transform the response
	for _, w := range workerInfos {
		// Transform protobuf health status to API health status
		var healthStatus api.WorkerHealthStatus
		switch w.HealthStatus {
		case coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_HEALTHY:
			healthStatus = api.WorkerHealthStatusHealthy
		case coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_WARNING:
			healthStatus = api.WorkerHealthStatusWarning
		case coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_UNHEALTHY:
			healthStatus = api.WorkerHealthStatusUnhealthy
		case coordinatorv1.WorkerHealthStatus_WORKER_HEALTH_STATUS_UNSPECIFIED:
			healthStatus = api.WorkerHealthStatusHealthy // Default to healthy if unspecified
		default:
			healthStatus = api.WorkerHealthStatusHealthy // Fallback for any future status values
		}

		worker := api.Worker{
			Id:              w.WorkerId,
			Labels:          w.Labels,
			TotalPollers:    int(w.TotalPollers),
			BusyPollers:     int(w.BusyPollers),
			RunningTasks:    transformRunningTasks(w.RunningTasks, namespaces),
			LastHeartbeatAt: time.Unix(w.LastHeartbeatAt, 0).Format(time.RFC3339),
			HealthStatus:    healthStatus,
			VersionDrift:    workerVersionDrift(w.Version, config.Version),
		}
		if w.Version != "" {
			worker.Version = &w.Version
		}
		if connection, ok := workerConnections[w.Connection]; ok {
			worker.Connection = &connection
			worker.PlaintextReason = plaintextReason(w.PlaintextReason)
		}
		if w.CertificateId != "" {
			worker.CertificateId = &w.CertificateId
			worker.InviteId = &w.InviteId
		}
		if w.Removing {
			worker.Removing = &w.Removing
		}
		if w.DefaultNamespaceOnly {
			worker.DefaultNamespaceOnly = &w.DefaultNamespaceOnly
		}
		if w.SharesScreen {
			worker.SharesScreen = &w.SharesScreen
		}
		if environment, ok := hostEnvironments[w.Environment]; ok {
			worker.Environment = &environment
		}
		workers = append(workers, worker)
	}

	return api.GetWorkers200JSONResponse{
		Workers:     workers,
		Errors:      errs,
		ErrorReason: reason,
	}, nil
}

// runningTaskNamespaces returns the name of each namespace the caller can see,
// by the namespace ID that a running task records for it, or nil when the API
// serves no namespaces.
func (a *API) runningTaskNamespaces(ctx context.Context) (map[string]string, error) {
	if !a.NamespacesEnabled() {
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
	names := make(map[string]string, len(visible))
	for _, access := range visible {
		names[queuedNamespaceID(access.Namespace)] = access.Namespace.Name
	}
	return names, nil
}

// transformRunningTasks converts proto running tasks to API running tasks.
// With namespaces, the name of each task's namespace, it names that namespace and
// leaves out the tasks of the namespaces missing from it.
func transformRunningTasks(tasks []*coordinatorv1.RunningTask, namespaces map[string]string) []api.RunningTask {
	result := make([]api.RunningTask, 0, len(tasks))
	for _, task := range tasks {
		item := api.RunningTask{
			DagRunId:         task.DagRunId,
			DagName:          task.DagName,
			StartedAt:        time.Unix(task.StartedAt, 0).Format(time.RFC3339),
			RootDagRunName:   &task.RootDagRunName,
			RootDagRunId:     &task.RootDagRunId,
			ParentDagRunName: &task.ParentDagRunName,
			ParentDagRunId:   &task.ParentDagRunId,
		}
		if namespaces != nil {
			name, ok := namespaces[task.GetNamespace().GetNamespaceId()]
			if !ok {
				continue
			}
			item.Namespace = &name
		}
		result = append(result, item)
	}
	return result
}

// plaintextReason returns reason as the API reports it, or nil when it is
// empty or unknown.
func plaintextReason(reason string) *api.PlaintextReason {
	r := api.PlaintextReason(reason)
	if !r.Valid() {
		return nil
	}
	return &r
}

// workerVersionDrift compares the Dagu version a worker reports with the
// server's.
func workerVersionDrift(workerVersion, serverVersion string) api.WorkerVersionDrift {
	worker, err := upgrade.ParseVersion(workerVersion)
	if err != nil {
		return api.WorkerVersionDriftUnknown
	}
	server, err := upgrade.ParseVersion(serverVersion)
	if err != nil {
		return api.WorkerVersionDriftUnknown
	}
	switch worker.Compare(server) {
	case -1:
		return api.WorkerVersionDriftBehind
	case 1:
		return api.WorkerVersionDriftAhead
	default:
		return api.WorkerVersionDriftNone
	}
}
