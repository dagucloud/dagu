// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	notificationservice "github.com/dagucloud/dagu/v2/internal/service/notification"
)

// The notification connection belongs to no workspace. Whoever may change
// the notification settings creates, reads, and removes it, on an oauth2
// app only, and only they see it in the attention count, which leaves it
// out of the workspace counts.
func TestNotificationConnection(t *testing.T) {
	t.Parallel()
	f := newConnectionsFixture(t, apiv1.WithNotificationService(notificationservice.New(nil, nil)))
	developer := asConnectionUser(auth.RoleDeveloper, auth.AllWorkspaceAccess())
	viewer := asConnectionUser(auth.RoleViewer, auth.AllWorkspaceAccess())
	oauth2App := f.createOAuth2App(t, endpoints("https://auth.example.com"), testClientSecret)
	googleApp := f.createApp(t, f.admin())

	create := func(ctx context.Context, app string) (apigen.Connection, error) {
		resp, err := f.api.CreateNotificationConnection(ctx, apigen.CreateNotificationConnectionRequestObject{
			Body: &apigen.CreateNotificationConnectionRequest{App: app, Scopes: &[]string{"mail"}, BoundHosts: []string{"smtp.example.com"}},
		})
		if err := expectResponse[apigen.CreateNotificationConnection201JSONResponse](resp, err); err != nil {
			return apigen.Connection{}, err
		}
		return apigen.Connection(resp.(apigen.CreateNotificationConnection201JSONResponse)), nil
	}
	get := func(ctx context.Context) (apigen.Connection, error) {
		resp, err := f.api.GetNotificationConnection(ctx, apigen.GetNotificationConnectionRequestObject{})
		if err := expectResponse[apigen.GetNotificationConnection200JSONResponse](resp, err); err != nil {
			return apigen.Connection{}, err
		}
		return apigen.Connection(resp.(apigen.GetNotificationConnection200JSONResponse)), nil
	}
	attention := func(ctx context.Context) apigen.ConnectionAttention {
		resp, err := f.api.GetConnectionAttention(ctx, apigen.GetConnectionAttentionRequestObject{})
		require.NoError(t, err)
		return apigen.ConnectionAttention(resp.(apigen.GetConnectionAttention200JSONResponse))
	}

	_, err := create(viewer, oauth2App.Id)
	requireStatus(t, http.StatusForbidden, err)
	_, err = create(developer, googleApp.Id)
	requireStatus(t, http.StatusBadRequest, err)
	created, err := create(developer, oauth2App.Id)
	require.NoError(t, err)
	assert.Equal(t, connection.NotificationName, created.Name)
	assert.Empty(t, created.Workspace)
	assert.Equal(t, apigen.ConnectionStatusPending, created.Status)
	_, err = create(developer, oauth2App.Id)
	requireStatus(t, http.StatusConflict, err)
	_, err = get(viewer)
	requireStatus(t, http.StatusForbidden, err)
	read, err := get(developer)
	require.NoError(t, err)
	assert.Equal(t, []string{"smtp.example.com"}, read.BoundHosts)

	conn, err := f.store.Get(t.Context(), connection.NotificationKey())
	require.NoError(t, err)
	_, err = f.store.UpdateTokenState(t.Context(), conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusNeedsReconnect
		return nil
	})
	require.NoError(t, err)
	f.api.ConnectionsChanged()
	found := attention(developer)
	assert.Equal(t, new(apigen.ConnectionAttentionNotificationConnectionNeedsReconnect), found.NotificationConnection)
	assert.Zero(t, found.NeedsReconnect)
	assert.Nil(t, attention(viewer).NotificationConnection)

	resp, err := f.api.DeleteNotificationConnection(developer, apigen.DeleteNotificationConnectionRequestObject{})
	require.NoError(t, expectResponse[apigen.DeleteNotificationConnection204Response](resp, err))
	_, err = get(developer)
	requireStatus(t, http.StatusNotFound, err)
}

// While connections are off, the notification settings take no connection.
func TestNotificationSettingsConnectionWhileOff(t *testing.T) {
	t.Parallel()
	a := apiv1.New(nil, nil, nil, nil, runtime.Manager{}, &config.Config{}, nil, nil, prometheus.NewRegistry(), nil,
		apiv1.WithNotificationService(notificationservice.New(nil, nil)))
	admin := asConnectionUser(auth.RoleAdmin, auth.AllWorkspaceAccess())
	resp, err := a.UpdateNotificationSettings(admin, apigen.UpdateNotificationSettingsRequestObject{
		Body: &apigen.NotificationWorkspaceSettingsInput{Smtp: &apigen.NotificationSMTPSettingsInput{
			Host: new("smtp.example.com"), Port: new("587"), Username: new("ops@example.com"), From: new("ops@example.com"), Connection: new(true),
		}},
	})
	requireStatus(t, http.StatusBadRequest, expectResponse[apigen.UpdateNotificationSettings200JSONResponse](resp, err))
}
