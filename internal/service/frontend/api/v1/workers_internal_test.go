// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

	openapiv1 "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/backoff"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/service/namespaceaccess"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v3/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var _ coordinator.Client = (*stubCoordinatorClient)(nil)

type stubCoordinatorClient struct {
	workers []*coordinatorv1.WorkerInfo
	err     error
}

func (s *stubCoordinatorClient) Dispatch(context.Context, dispatch.DispatchRequest) error {
	return nil
}

func (s *stubCoordinatorClient) Cleanup(context.Context) error {
	return nil
}

func (s *stubCoordinatorClient) GetDAGRunStatus(context.Context, string, string, *ir.DAGRunRef) (*dispatch.DAGRunStatusResult, error) {
	return nil, nil
}

func (s *stubCoordinatorClient) RequestCancel(context.Context, string, string, *ir.DAGRunRef) error {
	return nil
}

func (s *stubCoordinatorClient) Poll(context.Context, backoff.RetryPolicy, *coordinatorv1.PollRequest) (*coordinatorv1.Task, error) {
	return nil, nil
}

func (s *stubCoordinatorClient) GetWorkers(context.Context) ([]*coordinatorv1.WorkerInfo, error) {
	return s.workers, s.err
}

func (s *stubCoordinatorClient) Heartbeat(context.Context, *coordinatorv1.HeartbeatRequest) (*coordinatorv1.HeartbeatResponse, error) {
	return nil, nil
}

func (s *stubCoordinatorClient) AckTaskClaimTo(context.Context, serviceregistry.HostInfo, *coordinatorv1.AckTaskClaimRequest) (*coordinatorv1.AckTaskClaimResponse, error) {
	return &coordinatorv1.AckTaskClaimResponse{Accepted: true}, nil
}

func (s *stubCoordinatorClient) RunHeartbeatTo(context.Context, serviceregistry.HostInfo, *coordinatorv1.RunHeartbeatRequest) (*coordinatorv1.RunHeartbeatResponse, error) {
	return &coordinatorv1.RunHeartbeatResponse{}, nil
}

func (s *stubCoordinatorClient) ReportStatus(context.Context, *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	return nil, nil
}

func (s *stubCoordinatorClient) ReportStatusTo(ctx context.Context, _ serviceregistry.HostInfo, req *coordinatorv1.ReportStatusRequest) (*coordinatorv1.ReportStatusResponse, error) {
	return s.ReportStatus(ctx, req)
}

func (s *stubCoordinatorClient) StreamLogs(context.Context) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	return nil, nil
}

func (s *stubCoordinatorClient) StreamLogsTo(ctx context.Context, _ serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamLogsClient, error) {
	return s.StreamLogs(ctx)
}

func (s *stubCoordinatorClient) StreamArtifacts(context.Context) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
	return nil, nil
}

func (s *stubCoordinatorClient) StreamArtifactsTo(ctx context.Context, _ serviceregistry.HostInfo) (coordinatorv1.CoordinatorService_StreamArtifactsClient, error) {
	return s.StreamArtifacts(ctx)
}

func (s *stubCoordinatorClient) Metrics() coordinator.Metrics {
	return coordinator.Metrics{}
}

func (s *stubCoordinatorClient) GetDAG(_ context.Context, _ string) (string, error) {
	return "", errors.New("not implemented")
}

// serveDefaultNamespace gives api the namespace access of a server whose only
// namespace is the default one.
func serveDefaultNamespace(t *testing.T, api *API) {
	t.Helper()
	registry := namespaceregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	api.namespaceRequests = namespaceaccess.New(registry)
}

func TestAPIGetWorkers_ReturnsPartialResultsWithErrors(t *testing.T) {
	t.Parallel()

	api := &API{
		coordinatorCli: &stubCoordinatorClient{
			workers: []*coordinatorv1.WorkerInfo{
				{
					WorkerId:        "worker-1",
					LastHeartbeatAt: 1710000000,
				},
			},
			err: fmt.Errorf("%w: %w", coordinator.ErrPartialWorkers, status.Error(codes.Unavailable, "coordinator unavailable")),
		},
	}

	serveDefaultNamespace(t, api)
	resp, err := api.GetWorkers(context.Background(), openapiv1.GetWorkersRequestObject{})
	require.NoError(t, err)

	okResp, ok := resp.(openapiv1.GetWorkers200JSONResponse)
	require.True(t, ok)
	require.Len(t, okResp.Workers, 1)
	require.Equal(t, "worker-1", okResp.Workers[0].Id)
	require.Equal(t, []string{"partial failure getting workers: rpc error: code = Unavailable desc = coordinator unavailable"}, okResp.Errors)
	// Another coordinator listed its workers, so none is missing.
	require.Nil(t, okResp.ErrorReason)
}

// A list that no coordinator answered says why, so the page can name the
// cause instead of a coordinator failure.
func TestAPIGetWorkers_NamesWhyNoCoordinatorListed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		client coordinator.Client
		reason openapiv1.WorkerAccessReason
	}{
		{"NotConfigured", nil, openapiv1.WorkerAccessReasonNoCoordinator},
		{"NoneRegistered", &stubCoordinatorClient{err: errors.New("no coordinators available")}, openapiv1.WorkerAccessReasonNoCoordinator},
		{"Unreachable", &stubCoordinatorClient{err: status.Error(codes.Unavailable, "connection refused")}, openapiv1.WorkerAccessReasonNoCoordinator},
		{"Refused", &stubCoordinatorClient{err: status.Error(codes.Unauthenticated, "peer token required")}, openapiv1.WorkerAccessReasonCoordinatorRefused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			api := &API{coordinatorCli: tt.client}
			serveDefaultNamespace(t, api)
			resp, err := api.GetWorkers(context.Background(), openapiv1.GetWorkersRequestObject{})
			require.NoError(t, err)

			okResp, ok := resp.(openapiv1.GetWorkers200JSONResponse)
			require.True(t, ok)
			require.Empty(t, okResp.Workers)
			require.NotEmpty(t, okResp.Errors)
			require.NotNil(t, okResp.ErrorReason)
			require.Equal(t, tt.reason, *okResp.ErrorReason)
		})
	}
}

func TestAPIGetWorkers_ReturnsWorkerVersion(t *testing.T) {
	t.Parallel()

	api := &API{
		coordinatorCli: &stubCoordinatorClient{
			workers: []*coordinatorv1.WorkerInfo{
				{WorkerId: "current", LastHeartbeatAt: 1710000000, Version: "2.27.0"},
				{WorkerId: "earlier-release", LastHeartbeatAt: 1710000000},
			},
		},
	}

	serveDefaultNamespace(t, api)
	resp, err := api.GetWorkers(context.Background(), openapiv1.GetWorkersRequestObject{})
	require.NoError(t, err)

	okResp, ok := resp.(openapiv1.GetWorkers200JSONResponse)
	require.True(t, ok)
	require.Len(t, okResp.Workers, 2)
	require.NotNil(t, okResp.Workers[0].Version)
	require.Equal(t, "2.27.0", *okResp.Workers[0].Version)
	require.Nil(t, okResp.Workers[1].Version)
	require.Equal(t, openapiv1.WorkerVersionDriftUnknown, okResp.Workers[1].VersionDrift)
}

// Each running task names the namespace of its run, so the page opens the
// run there, and the tasks of the namespaces the caller cannot see are left
// out.
func TestAPIGetWorkers_NamesTaskNamespaces(t *testing.T) {
	t.Parallel()

	registry := namespaceregistry.New(t.TempDir())
	_, err := registry.EnsureDefault(t.Context())
	require.NoError(t, err)
	weather, err := registry.Create(t.Context(), namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	hidden, err := registry.Create(t.Context(), namespace.CreateInput{Name: "hidden"})
	require.NoError(t, err)

	api := &API{coordinatorCli: &stubCoordinatorClient{workers: []*coordinatorv1.WorkerInfo{{
		WorkerId: "worker-1", LastHeartbeatAt: 1710000000,
		RunningTasks: []*coordinatorv1.RunningTask{
			{DagRunId: "run-default", DagName: "etl"},
			{DagRunId: "run-weather", DagName: "etl", Namespace: &coordinatorv1.NamespaceScope{NamespaceId: weather.ID}},
			{DagRunId: "run-hidden", DagName: "etl", Namespace: &coordinatorv1.NamespaceScope{NamespaceId: hidden.ID}},
		},
	}}}}
	api.namespaceRequests = namespaceaccess.New(registry)
	api.namespaceAPIs = func(namespace.Namespace) (*API, bool) { return api, true }

	tasks := func(ctx context.Context) map[string]string {
		t.Helper()
		resp, err := api.GetWorkers(ctx, openapiv1.GetWorkersRequestObject{})
		require.NoError(t, err)
		okResp, ok := resp.(openapiv1.GetWorkers200JSONResponse)
		require.True(t, ok)
		require.Len(t, okResp.Workers, 1)
		namespaces := map[string]string{}
		for _, task := range okResp.Workers[0].RunningTasks {
			require.NotNil(t, task.Namespace, task.DagRunId)
			namespaces[task.DagRunId] = *task.Namespace
		}
		return namespaces
	}

	assert.Equal(t, map[string]string{
		"run-default": "default", "run-weather": "weather", "run-hidden": "hidden",
	}, tasks(t.Context()))

	limited := auth.WithUser(t.Context(), &auth.User{
		Role:            auth.RoleDeveloper,
		WorkspaceAccess: &auth.WorkspaceAccess{},
		NamespaceGrants: []auth.NamespaceGrant{{NamespaceID: weather.ID, Role: auth.RoleDeveloper}},
		AuthProvider:    auth.AuthProviderCloud,
	})
	assert.Equal(t, map[string]string{"run-weather": "weather"}, tasks(limited))
}

func TestWorkerVersionDrift(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		worker, server string
		want           openapiv1.WorkerVersionDrift
	}{
		{"2.27.0", "2.27.0", openapiv1.WorkerVersionDriftNone},
		{"v2.27.0", "2.27.0", openapiv1.WorkerVersionDriftNone},
		{"2.25.3", "2.27.0", openapiv1.WorkerVersionDriftBehind},
		{"2.28.0", "2.27.0", openapiv1.WorkerVersionDriftAhead},
		{"", "2.27.0", openapiv1.WorkerVersionDriftUnknown},
		{"2.27.0", "dev", openapiv1.WorkerVersionDriftUnknown},
		{"dev", "2.27.0", openapiv1.WorkerVersionDriftUnknown},
	} {
		assert.Equal(t, tt.want, workerVersionDrift(tt.worker, tt.server), "worker %q, server %q", tt.worker, tt.server)
	}
}

// GET /workers reports how each worker connects, and leaves the fields out
// for a coordinator of an earlier release (Spec 108 §Workers List).
func TestAPIGetWorkers_ReturnsConnection(t *testing.T) {
	t.Parallel()

	api := &API{
		coordinatorCli: &stubCoordinatorClient{
			workers: []*coordinatorv1.WorkerInfo{
				{WorkerId: "certificate", Connection: coordinatorv1.WorkerConnection_WORKER_CONNECTION_CERTIFICATE},
				{WorkerId: "tls", Connection: coordinatorv1.WorkerConnection_WORKER_CONNECTION_TLS},
				{WorkerId: "insecure", Connection: coordinatorv1.WorkerConnection_WORKER_CONNECTION_PLAINTEXT, PlaintextReason: "peer.insecure"},
				{WorkerId: "older", Connection: coordinatorv1.WorkerConnection_WORKER_CONNECTION_PLAINTEXT, PlaintextReason: "older version"},
				{WorkerId: "unknown-reason", Connection: coordinatorv1.WorkerConnection_WORKER_CONNECTION_PLAINTEXT, PlaintextReason: "something else"},
				{WorkerId: "earlier-coordinator"},
			},
		},
	}

	serveDefaultNamespace(t, api)
	resp, err := api.GetWorkers(context.Background(), openapiv1.GetWorkersRequestObject{})
	require.NoError(t, err)
	okResp, ok := resp.(openapiv1.GetWorkers200JSONResponse)
	require.True(t, ok)

	got := map[string]string{}
	for _, worker := range okResp.Workers {
		var connection, reason string
		if worker.Connection != nil {
			connection = string(*worker.Connection)
		}
		if worker.PlaintextReason != nil {
			reason = string(*worker.PlaintextReason)
		}
		got[worker.Id] = connection + "|" + reason
	}
	assert.Equal(t, map[string]string{
		"certificate":         "certificate|",
		"tls":                 "tls|",
		"insecure":            "plaintext|peer.insecure",
		"older":               "plaintext|older version",
		"unknown-reason":      "plaintext|",
		"earlier-coordinator": "|",
	}, got)
}

// GET /workers lists a certificate worker's certificate, invite, and
// removal, and the environment a heartbeat reports. A worker on the peer
// token, or one a coordinator of an earlier release lists, has none
// (Spec 108 §Workers List).
func TestAPIGetWorkers_ReturnsCertificate(t *testing.T) {
	t.Parallel()

	api := &API{
		coordinatorCli: &stubCoordinatorClient{
			workers: []*coordinatorv1.WorkerInfo{
				{
					WorkerId: "removing", CertificateId: "cert-1", InviteId: "invite-1", Removing: true,
					Environment: coordinatorv1.HostEnvironment_HOST_ENVIRONMENT_KUBERNETES,
				},
				{WorkerId: "certificate", CertificateId: "cert-2", InviteId: "invite-1"},
				{WorkerId: "earlier-coordinator"},
			},
		},
	}

	serveDefaultNamespace(t, api)
	resp, err := api.GetWorkers(context.Background(), openapiv1.GetWorkersRequestObject{})
	require.NoError(t, err)
	okResp, ok := resp.(openapiv1.GetWorkers200JSONResponse)
	require.True(t, ok)
	require.Len(t, okResp.Workers, 3)

	removing := okResp.Workers[0]
	assert.Equal(t, new("cert-1"), removing.CertificateId)
	assert.Equal(t, new("invite-1"), removing.InviteId)
	assert.Equal(t, new(true), removing.Removing)
	assert.Equal(t, new(openapiv1.HostEnvironmentKubernetes), removing.Environment)

	certificate := okResp.Workers[1]
	assert.Equal(t, new("cert-2"), certificate.CertificateId)
	assert.Nil(t, certificate.Removing)
	assert.Nil(t, certificate.Environment)

	earlier := okResp.Workers[2]
	assert.Nil(t, earlier.CertificateId)
	assert.Nil(t, earlier.InviteId)
	assert.Nil(t, earlier.Removing)
	assert.Nil(t, earlier.Environment)
}

func (*stubCoordinatorClient) SendScreenTo(context.Context, *coordinatorv1.ScreenWatch) (coordinatorv1.CoordinatorService_SendScreenClient, error) {
	return nil, nil
}

func (*stubCoordinatorClient) WatchScreens(context.Context, *coordinatorv1.WatchScreensRequest, func(*coordinatorv1.ScreenFrame) error) error {
	return nil
}

func (*stubCoordinatorClient) CallSandbox(context.Context, *coordinatorv1.SandboxCall) (coordinatorv1.CoordinatorService_CallSandboxClient, error) {
	return nil, nil
}

func (*stubCoordinatorClient) AnswerSandboxTo(context.Context, *coordinatorv1.SandboxTicket) (coordinatorv1.CoordinatorService_AnswerSandboxClient, error) {
	return nil, nil
}
