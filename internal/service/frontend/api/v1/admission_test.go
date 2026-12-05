// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	localapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// While the service admits no run, every request that would admit one gets
// 503 with admission_closed and the reason the gate gives, the other
// requests are served, and health reports why admission is closed.
func TestAdmissionClosed(t *testing.T) {
	t.Parallel()
	const reason = "Dagu is stopping and admits no new runs"
	gate := new(intake.Gate)
	server := test.SetupServer(t,
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Server.Auth.Mode = config.AuthModeBuiltin
			cfg.Server.Auth.Builtin.Token.Secret = "jwt-secret-key"
			cfg.Server.Auth.Builtin.Token.TTL = time.Hour
		}),
		test.WithServerOptions(
			frontend.WithLicenseManager(defaultTestLicenseManager()),
			frontend.WithAPIOption(localapi.WithAdmission(gate)),
		),
	)
	server.Client().Post("/api/v1/auth/setup", api.SetupRequest{Username: "admin", Password: "adminpass"}).
		ExpectStatus(http.StatusOK).Send(t)
	token := getWebhookAdminToken(t, server)
	createTestDAG(t, server, token, "held")
	var webhook api.WebhookCreateResponse
	server.Client().Post("/api/v1/dags/held/webhook", nil).WithBearerToken(token).
		ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &webhook)

	gate.Close(reason)

	spec := "steps:\n  - run: echo hello\n"
	for _, tc := range []struct {
		path  string
		body  any
		token string
	}{
		{path: "/api/v1/dags/held/start", body: api.ExecuteDAGJSONRequestBody{}},
		{path: "/api/v1/dags/held/start-sync", body: api.ExecuteDAGSyncJSONRequestBody{Timeout: 1}},
		{path: "/api/v1/dags/held/enqueue", body: api.EnqueueDAGDAGRunJSONRequestBody{}},
		{path: "/api/v1/dag-runs", body: api.ExecuteDAGRunFromSpecJSONRequestBody{Spec: spec}},
		{path: "/api/v1/dag-runs/enqueue", body: api.EnqueueDAGRunFromSpecJSONRequestBody{Spec: spec}},
		{path: "/api/v1/dag-runs/held/run-1/retry", body: api.RetryDAGRunJSONRequestBody{DagRunId: "run-1"}},
		{path: "/api/v1/dag-runs/held/run-1/reschedule", body: api.RescheduleDAGRunJSONRequestBody{}},
		{path: "/api/v1/dag-runs/held/run-1/edit-retry", body: api.EditRetryDAGRunJSONRequestBody{Spec: spec}},
		{path: "/api/v1/webhooks/held", body: api.WebhookRequest{}, token: webhook.Token},
		{path: "/api/v1/dags/held/backfills", body: api.SubmitBackfillJSONRequestBody{}},
		{path: "/api/v1/backfills/backfill-1/resume", body: nil},
	} {
		bearer := token
		if tc.token != "" {
			bearer = tc.token
		}
		var refused api.Error
		server.Client().Post(tc.path, tc.body).WithBearerToken(bearer).
			ExpectStatus(http.StatusServiceUnavailable).Send(t).Unmarshal(t, &refused)
		assert.Equal(t, api.ErrorCodeAdmissionClosed, refused.Code, tc.path)
		assert.Equal(t, reason, refused.Message, tc.path)
	}
	server.Client().Get("/api/v1/dags/held").WithBearerToken(token).
		ExpectStatus(http.StatusOK).Send(t)
	var health api.HealthResponse
	server.Client().Get("/api/v1/health").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &health)
	require.NotNil(t, health.Admission)
	assert.Equal(t, api.HealthResponseAdmissionClosed, *health.Admission)
	require.NotNil(t, health.AdmissionReason)
	assert.Equal(t, reason, *health.AdmissionReason)
}
