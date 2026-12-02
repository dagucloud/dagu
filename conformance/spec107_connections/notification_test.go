// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/test/oauth2test"
)

// The notification settings own one connection, outside every workspace,
// which connects through its own REST paths in paste mode. The settings'
// SMTP block then signs in through it and takes no password beside it, and
// no DAG can name it. Removing it leaves none.
func TestNotificationConnection(t *testing.T) {
	t.Parallel()
	provider := oauth2test.New(t, oauth2test.Options{
		ClientID: oauth2ClientID, ClientSecret: oauth2ClientSecret, ExpiresIn: 3600,
		IDClaims: map[string]any{"sub": "sub-1", "email": "ops@example.com", "email_verified": true},
	})
	s := startServer(t)
	dagu, env, api := s.dagu, s.env, s.api

	var app struct{ ID string }
	api.call(t, http.MethodPost, "/oauth-apps", map[string]any{
		"name": "mail", "provider": "oauth2", "clientId": oauth2ClientID, "clientSecret": oauth2ClientSecret,
		"clientType": "desktop",
		"endpoints":  map[string]string{"authorizeUrl": provider.AuthorizeURL(), "tokenUrl": provider.TokenURL()},
	}, &app)
	var created struct{ Name, Workspace, Status string }
	api.call(t, http.MethodPost, "/notification-settings/connection", map[string]any{
		"app": app.ID, "scopes": []string{"openid", "mail"}, "boundHosts": []string{"smtp.example.com"},
	}, &created)
	require.Equal(t, "notifications", created.Name)
	require.Empty(t, created.Workspace)
	require.Equal(t, "pending", created.Status)

	var start struct {
		Session          string
		AuthorizationURL string `json:"authorizationUrl"`
	}
	api.call(t, http.MethodPost, "/notification-settings/connection/authorization", map[string]any{"mode": "paste"}, &start)
	landed := provider.Consent(t, start.AuthorizationURL)
	api.call(t, http.MethodPost, "/notification-settings/connection/authorization/complete", map[string]any{"redirectUrl": landed}, nil)
	var conn struct{ Status, Account string }
	api.call(t, http.MethodPost, "/notification-settings/connection/authorization/confirm", map[string]any{"session": start.Session}, &conn)
	require.Equal(t, "connected", conn.Status)
	api.call(t, http.MethodGet, "/notification-settings/connection", nil, &conn)
	require.Equal(t, "connected", conn.Status)
	require.Equal(t, "ops@example.com", conn.Account)

	smtp := map[string]any{"host": "smtp.example.com", "port": "587", "username": "ops@example.com", "from": "ops@example.com", "connection": true}
	withPassword := map[string]any{"password": "secret"}
	for k, v := range smtp {
		withPassword[k] = v
	}
	status, body := api.send(t, http.MethodPut, "/notification-settings", map[string]any{"smtp": withPassword})
	require.Equal(t, http.StatusBadRequest, status)
	require.Contains(t, body, "smtp connection cannot be combined with password or oauth")
	var settings struct {
		SMTP struct{ Connection bool } `json:"smtp"`
	}
	api.call(t, http.MethodPut, "/notification-settings", map[string]any{"smtp": smtp}, &settings)
	require.True(t, settings.SMTP.Connection)

	result := dagu.RunWithEnv(env, "start", "notification_name.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`connection not found: "notifications"`)
	dagu.ExpectNoFile("executed.txt")

	api.call(t, http.MethodDelete, "/notification-settings/connection", nil, nil)
	status, _ = api.send(t, http.MethodGet, "/notification-settings/connection", nil)
	require.Equal(t, http.StatusNotFound, status)
}

// send sends body as JSON to path and returns the status and the body of
// the answer.
func (a restAPI) send(t *testing.T, method, path string, body any) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, string(a)+path, reader)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(data)
}
