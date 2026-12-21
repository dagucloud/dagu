// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	dagucrypto "github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/license"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNotificationChannels_CreateCommandChannel(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t)
	command := `notify-send "Dagu" "$DAG_NAME $STATUS"`
	created := server.Client().Post("/api/v1/notification-channels", api.NotificationChannelInput{
		Name:    "Desktop",
		Type:    api.NotificationProviderTypeCommand,
		Enabled: true,
		Command: &api.NotificationCommandTarget{Command: command},
	}).ExpectStatus(http.StatusCreated).Send(t)

	var channel api.NotificationChannel
	created.Unmarshal(t, &channel)
	require.NotNil(t, channel.Command)
	assert.Equal(t, command, channel.Command.Command)
	assert.Equal(t, api.NotificationProviderTypeCommand, channel.Type)

	listed := server.Client().Get("/api/v1/notification-channels").
		ExpectStatus(http.StatusOK).Send(t)
	var result api.NotificationChannelListResponse
	listed.Unmarshal(t, &result)
	require.Len(t, result.Channels, 1)
	require.NotNil(t, result.Channels[0].Command)
	assert.Equal(t, command, result.Channels[0].Command.Command)
}

// Command channels run shell commands on the server, so saving or
// test-sending one, directly or through a DAG, is limited to admins.
func TestNotificationChannels_CommandChannelRequiresAdmin(t *testing.T) {
	t.Parallel()

	server := setupWebhookTestServer(t)
	adminToken := getWebhookAdminToken(t, server)
	developerToken := createRuntimeProfileUserToken(t, server, adminToken, "developer-user", "developer1", api.UserRoleDeveloper)
	input := commandChannelInput()

	server.Client().Post("/api/v1/notification-channels", input).
		WithBearerToken(developerToken).ExpectStatus(http.StatusForbidden).Send(t)
	created := server.Client().Post("/api/v1/notification-channels", input).
		WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t)
	var channel api.NotificationChannel
	created.Unmarshal(t, &channel)

	server.Client().Put("/api/v1/notification-channels/"+channel.Id, input).
		WithBearerToken(developerToken).ExpectStatus(http.StatusForbidden).Send(t)
	server.Client().Post("/api/v1/notification-channels/"+channel.Id+"/test", nil).
		WithBearerToken(developerToken).ExpectStatus(http.StatusForbidden).Send(t)

	createTestDAG(t, server, adminToken, "daily-report")
	server.Client().Put("/api/v1/dags/daily-report/notifications", api.UpdateDAGNotificationsRequest{
		Enabled:       true,
		Events:        []api.NotificationEventType{api.NotificationEventTypeDagRunFailed},
		Targets:       []api.NotificationTargetInput{},
		Subscriptions: &[]api.NotificationSubscriptionInput{{ChannelId: channel.Id, Enabled: true}},
	}).WithBearerToken(developerToken).ExpectStatus(http.StatusOK).Send(t)
	// The DAG test does not name the channel it would run, so the error does.
	denied := server.Client().Post("/api/v1/dags/daily-report/notifications/test", nil).
		WithBearerToken(developerToken).ExpectStatus(http.StatusForbidden).Send(t)
	var errResp api.Error
	denied.Unmarshal(t, &errResp)
	assert.Equal(t, "Only admins can change or test local command channels", errResp.Message)
	server.Client().Post("/api/v1/dags/daily-report/notifications/test", nil).
		WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)
}

// While namespaces are on, channels are server-wide: only admins change or
// test them, and a developer sees a channel's name and type, never its URL
// or a preview of it. With namespaces off, a developer manages channels as
// before.
func TestNotificationChannels_NamespacesAdminOnly(t *testing.T) {
	t.Parallel()

	for _, namespacesOn := range []bool{true, false} {
		t.Run(fmt.Sprintf("NamespacesOn=%t", namespacesOn), func(t *testing.T) {
			t.Parallel()

			server := setupWebhookTestServer(t, func(cfg *config.Config) { cfg.NamespacesEnabled = namespacesOn })
			adminToken := getWebhookAdminToken(t, server)
			developerToken := createRuntimeProfileUserToken(t, server, adminToken, "developer-user", "developer1", api.UserRoleDeveloper)
			input := api.NotificationChannelInput{
				Name:    "Ops",
				Type:    api.NotificationProviderTypeWebhook,
				Enabled: true,
				Webhook: &api.NotificationWebhookTargetInput{Url: new("https://hooks.example.com/T000/secret")},
			}
			changeStatus := http.StatusCreated
			if namespacesOn {
				changeStatus = http.StatusForbidden
			}
			server.Client().Post("/api/v1/notification-channels", input).
				WithBearerToken(developerToken).ExpectStatus(changeStatus).Send(t)

			var channel api.NotificationChannel
			server.Client().Post("/api/v1/notification-channels", input).
				WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &channel)
			listed := server.Client().Get("/api/v1/notification-channels").
				WithBearerToken(developerToken).ExpectStatus(http.StatusOK).Send(t)
			var list api.NotificationChannelListResponse
			listed.Unmarshal(t, &list)
			idx := slices.IndexFunc(list.Channels, func(c api.NotificationChannel) bool { return c.Id == channel.Id })
			require.NotEqual(t, -1, idx)
			got := server.Client().Get("/api/v1/notification-channels/" + channel.Id).
				WithBearerToken(developerToken).ExpectStatus(http.StatusOK).Send(t)
			var fetched api.NotificationChannel
			got.Unmarshal(t, &fetched)
			// Each answer is checked on its own, since the list and the
			// detail endpoint build theirs separately.
			for _, seen := range []api.NotificationChannel{list.Channels[idx], fetched} {
				assert.Equal(t, "Ops", seen.Name)
				assert.Equal(t, api.NotificationProviderTypeWebhook, seen.Type)
				assert.Equal(t, !namespacesOn, seen.Webhook != nil)
			}
			for _, body := range []string{listed.Body, got.Body} {
				assert.Equal(t, !namespacesOn, strings.Contains(body, "urlPreview"), body)
				assert.NotContains(t, body, "hooks.example.com")
			}
			server.Client().Get("/api/v1/notification-channels/"+channel.Id).
				WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &fetched)
			assert.NotNil(t, fetched.Webhook)

			// The notification settings show a developer whether SMTP is set,
			// but no host, account, or sender.
			server.Client().Put("/api/v1/notification-settings", api.UpdateNotificationSettingsJSONRequestBody{
				Smtp: &api.NotificationSMTPSettingsInput{
					Host:     new("smtp.example.com"),
					Port:     new("587"),
					Username: new("mailer-account"),
					Password: new("smtp-password"),
					From:     new("dagu@example.com"),
				},
			}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)
			var settings api.NotificationWorkspaceSettings
			smtpBody := server.Client().Get("/api/v1/notification-settings").
				WithBearerToken(developerToken).ExpectStatus(http.StatusOK).Send(t)
			smtpBody.Unmarshal(t, &settings)
			require.NotNil(t, settings.Smtp)
			assert.True(t, settings.Smtp.PasswordConfigured)
			for _, value := range []string{"smtp.example.com", "mailer-account", "dagu@example.com"} {
				assert.Equal(t, !namespacesOn, strings.Contains(smtpBody.Body, value), value)
			}
			if !namespacesOn {
				return
			}

			server.Client().Put("/api/v1/notification-channels/"+channel.Id, input).
				WithBearerToken(developerToken).ExpectStatus(http.StatusForbidden).Send(t)
			server.Client().Post("/api/v1/notification-channels/"+channel.Id+"/test", nil).
				WithBearerToken(developerToken).ExpectStatus(http.StatusForbidden).Send(t)
			server.Client().Delete("/api/v1/notification-channels/" + channel.Id).
				WithBearerToken(developerToken).ExpectStatus(http.StatusForbidden).Send(t)
			server.Client().Put("/api/v1/notification-settings", api.UpdateNotificationSettingsJSONRequestBody{}).
				WithBearerToken(developerToken).ExpectStatus(http.StatusForbidden).Send(t)
		})
	}
}

// A developer's test send to a saved channel, through a DAG or to the
// channel itself, reports a failed delivery by the channel's name and type,
// since the transport error names the channel's URL. With namespaces off, the
// report keeps the cause with a URL preview. An admin still gets the error
// itself. With namespaces on, only admins test a channel itself.
func TestDAGNotifications_HideChannelErrors(t *testing.T) {
	t.Parallel()

	for _, namespacesOn := range []bool{true, false} {
		t.Run(fmt.Sprintf("NamespacesOn=%t", namespacesOn), func(t *testing.T) {
			t.Parallel()

			server := setupWebhookTestServer(t, func(cfg *config.Config) { cfg.NamespacesEnabled = namespacesOn })
			adminToken := getWebhookAdminToken(t, server)
			developerToken := createRuntimeProfileUserToken(t, server, adminToken, "developer-user", "developer1", api.UserRoleDeveloper)
			// Nothing listens on port 1, so the delivery fails in transport.
			var channel api.NotificationChannel
			server.Client().Post("/api/v1/notification-channels", api.NotificationChannelInput{
				Name:    "Ops",
				Type:    api.NotificationProviderTypeWebhook,
				Enabled: true,
				Webhook: &api.NotificationWebhookTargetInput{
					Url:                 new("http://127.0.0.1:1/T000/secret-token"),
					AllowInsecureHttp:   new(true),
					AllowPrivateNetwork: new(true),
				},
			}).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &channel)
			server.Client().Put("/api/v1/notification-routes/global", api.NotificationRouteSetInput{
				Enabled: true,
				Routes:  []api.NotificationRouteInput{{ChannelId: channel.Id, Enabled: true}},
			}).WithBearerToken(adminToken).ExpectStatus(http.StatusOK).Send(t)
			createTestDAG(t, server, adminToken, "daily-report")

			paths := []string{"/api/v1/dags/daily-report/notifications/test"}
			if !namespacesOn {
				paths = append(paths, "/api/v1/notification-channels/"+channel.Id+"/test")
			}
			for _, path := range paths {
				for token, hidden := range map[string]bool{developerToken: true, adminToken: false} {
					var resp api.TestDAGNotificationResponse
					server.Client().Post(path, nil).
						WithBearerToken(token).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &resp)
					require.Len(t, resp.Results, 1, path)
					require.False(t, resp.Results[0].Delivered, path)
					require.NotNil(t, resp.Results[0].Error, path)
					message := *resp.Results[0].Error
					assert.Equal(t, !hidden, strings.Contains(message, "secret-token"), "%s: %s", path, message)
					switch {
					case hidden && namespacesOn:
						assert.Equal(t, `delivery to webhook channel "Ops" failed; see the server log`, message, path)
					case hidden:
						assert.True(t, strings.HasPrefix(message, `delivery to webhook channel "Ops" failed: Post "http...oken": dial tcp 127.0.0.1:1: `), "%s: %s", path, message)
						assert.True(t, strings.HasSuffix(message, "; see the server log"), "%s: %s", path, message)
					}
				}
			}
		})
	}
}

func TestNotificationChannels_CommandChannelRequiresDAGPermissions(t *testing.T) {
	t.Parallel()

	for _, permission := range []config.Permission{config.PermissionWriteDAGs, config.PermissionRunDAGs} {
		t.Run(string(permission), func(t *testing.T) {
			t.Parallel()

			server := setupWebhookTestServer(t, func(cfg *config.Config) {
				cfg.Server.Permissions = map[config.Permission]bool{
					config.PermissionWriteDAGs: true,
					config.PermissionRunDAGs:   true,
				}
				cfg.Server.Permissions[permission] = false
			})
			resp := server.Client().Post("/api/v1/notification-channels", commandChannelInput()).
				WithBearerToken(getWebhookAdminToken(t, server)).
				ExpectStatus(http.StatusForbidden).Send(t)
			var errResp api.Error
			resp.Unmarshal(t, &errResp)
			assert.Equal(t, "Local command channels need permissions.write_dags and permissions.run_dags on this server", errResp.Message)
		})
	}
}

func commandChannelInput() api.NotificationChannelInput {
	return api.NotificationChannelInput{
		Name:    "Desktop",
		Type:    api.NotificationProviderTypeCommand,
		Enabled: true,
		Command: &api.NotificationCommandTarget{Command: "exit 0"},
	}
}

func TestDAGNotifications_RejectCommandTarget(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t)
	createTestDAG(t, server, "", "daily-report")
	server.Client().Put("/api/v1/dags/daily-report/notifications", map[string]any{
		"enabled": true,
		"events":  []string{"dag.run.failed"},
		"targets": []map[string]any{{
			"name":    "Desktop",
			"type":    "command",
			"enabled": true,
		}},
	}).ExpectStatus(http.StatusBadRequest).Send(t)
}

func TestNotificationChannels_AvailableWithoutLicense(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t)
	resp := server.Client().Get("/api/v1/notification-channels").
		ExpectStatus(http.StatusOK).Send(t)

	var result api.NotificationChannelListResponse
	resp.Unmarshal(t, &result)
	assert.Empty(t, result.Channels)
}

func TestNotificationChannels_TestDelivery(t *testing.T) {
	t.Parallel()
	var deliveries atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		deliveries.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(destination.Close)
	server := test.SetupServer(t)
	created := server.Client().Post("/api/v1/notification-channels", api.NotificationChannelInput{
		Name:    "Test destination",
		Type:    api.NotificationProviderTypeWebhook,
		Enabled: false,
		Webhook: &api.NotificationWebhookTargetInput{
			Url:                 new(destination.URL),
			AllowInsecureHttp:   new(true),
			AllowPrivateNetwork: new(true),
		},
	}).ExpectStatus(http.StatusCreated).Send(t)
	var channel api.NotificationChannel
	created.Unmarshal(t, &channel)

	// Explicit delivery tests also work before a channel is enabled or routed.
	response := server.Client().Post("/api/v1/notification-channels/"+channel.Id+"/test", nil).
		ExpectStatus(http.StatusOK).Send(t)
	var result api.TestDAGNotificationResponse
	response.Unmarshal(t, &result)
	require.Len(t, result.Results, 1)
	assert.True(t, result.Results[0].Delivered)
	assert.Equal(t, channel.Id, result.Results[0].TargetId)
	assert.EqualValues(t, 1, deliveries.Load())
}

// A webhook channel's stored headers and HMAC secret go only to the URL
// they were entered for. A developer who may edit the channel but cannot
// read its secrets must not be able to point it at another server and
// receive them there.
func TestNotificationChannels_RetargetDropsSecrets(t *testing.T) {
	t.Parallel()

	type delivery struct{ authorization, signature string }
	deliveries := make(chan delivery, 4)
	newDestination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deliveries <- delivery{r.Header.Get("Authorization"), r.Header.Get("X-Dagu-Signature")}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(newDestination.Close)

	server := setupWebhookTestServer(t)
	adminToken := getWebhookAdminToken(t, server)
	developerToken := createRuntimeProfileUserToken(t, server, adminToken, "developer-user", "developer1", api.UserRoleDeveloper)
	webhook := func(url *string, headers *map[string]string, hmacSecret *string) *api.NotificationWebhookTargetInput {
		return &api.NotificationWebhookTargetInput{
			Url:                 url,
			Headers:             headers,
			HmacSecret:          hmacSecret,
			AllowInsecureHttp:   new(true),
			AllowPrivateNetwork: new(true),
		}
	}
	channelInput := func(name string, target *api.NotificationWebhookTargetInput) api.NotificationChannelInput {
		return api.NotificationChannelInput{Name: name, Type: api.NotificationProviderTypeWebhook, Enabled: true, Webhook: target}
	}
	var channel api.NotificationChannel
	server.Client().Post("/api/v1/notification-channels", channelInput("Ops", webhook(
		new("https://hooks.example.com/ops"),
		&map[string]string{"Authorization": "Bearer stored-secret"},
		new("stored-hmac"),
	))).WithBearerToken(adminToken).ExpectStatus(http.StatusCreated).Send(t).Unmarshal(t, &channel)
	update := func(input api.NotificationChannelInput) api.NotificationChannel {
		var saved api.NotificationChannel
		server.Client().Put("/api/v1/notification-channels/"+channel.Id, input).
			WithBearerToken(developerToken).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &saved)
		require.NotNil(t, saved.Webhook)
		return saved
	}
	testSend := func() delivery {
		var result api.TestDAGNotificationResponse
		server.Client().Post("/api/v1/notification-channels/"+channel.Id+"/test", nil).
			WithBearerToken(developerToken).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &result)
		require.Len(t, result.Results, 1)
		require.True(t, result.Results[0].Delivered, testValue(result.Results[0].Error))
		return <-deliveries
	}

	// An update that keeps the URL keeps the stored secrets.
	saved := update(channelInput("Ops renamed", webhook(nil, nil, nil)))
	assert.Contains(t, testValue(saved.Webhook.Headers), "Authorization")
	assert.True(t, saved.Webhook.HmacSecretConfigured)

	saved = update(channelInput("Ops renamed", webhook(new(newDestination.URL), nil, nil)))
	assert.Empty(t, testValue(saved.Webhook.Headers))
	assert.False(t, saved.Webhook.HmacSecretConfigured)
	assert.Equal(t, delivery{}, testSend())

	// Secrets entered with the new URL are kept and sent.
	update(channelInput("Ops renamed", webhook(
		new(newDestination.URL),
		&map[string]string{"Authorization": "Bearer new-secret"},
		new("new-hmac"),
	)))
	got := testSend()
	assert.Equal(t, "Bearer new-secret", got.authorization)
	assert.NotEmpty(t, got.signature)
}

func TestNotificationChannels_TestMissing(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	server.Client().Post("/api/v1/notification-channels/missing/test", nil).
		ExpectStatus(http.StatusNotFound).Send(t)
}

func TestNotificationChannels_TestFailure(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t)
	created := server.Client().Post("/api/v1/notification-channels", api.NotificationChannelInput{
		Name:    "Email without SMTP",
		Type:    api.NotificationProviderTypeEmail,
		Enabled: true,
		Email:   &api.NotificationEmailTarget{To: []string{"alerts@example.com"}},
	}).ExpectStatus(http.StatusCreated).Send(t)
	var channel api.NotificationChannel
	created.Unmarshal(t, &channel)
	response := server.Client().Post("/api/v1/notification-channels/"+channel.Id+"/test", nil).
		ExpectStatus(http.StatusOK).Send(t)
	var result api.TestDAGNotificationResponse
	response.Unmarshal(t, &result)
	require.Len(t, result.Results, 1)
	assert.False(t, result.Results[0].Delivered)
	assert.NotEmpty(t, result.Results[0].Error)
}

func TestNotificationChannels_UnavailableWithoutEventStore(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.EventStore.Enabled = false
	}))
	resp := server.Client().Get("/api/v1/notification-channels").
		ExpectStatus(http.StatusServiceUnavailable).Send(t)

	var result api.Error
	resp.Unmarshal(t, &result)
	assert.Contains(t, result.Message, "Notification delivery is unavailable")
	assert.Contains(t, result.Message, "notification store")
	assert.Contains(t, result.Message, "notification state")
}

func TestNotificationChannels_AcceptExistingLicenseWithoutFeatureClaim(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t,
		test.WithServerOptions(frontend.WithLicenseManager(license.NewTestManager())),
	)
	resp := server.Client().Get("/api/v1/notification-channels").
		ExpectStatus(http.StatusOK).Send(t)

	var result api.NotificationChannelListResponse
	resp.Unmarshal(t, &result)
	assert.Empty(t, result.Channels)
}

func TestNotificationRoutes_AvailableWithoutLicense(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t)
	resp := server.Client().Get("/api/v1/notification-routes/global").
		ExpectStatus(http.StatusOK).Send(t)

	var result api.NotificationRouteSet
	resp.Unmarshal(t, &result)
	assert.Equal(t, api.NotificationRouteScopeGlobal, result.Scope)
}

func TestNotificationRoutes_GlobalAndWorkspaceRouteSets(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t)

	channelResp := server.Client().Post("/api/v1/notification-channels", api.NotificationChannelInput{
		Name:    "Ops Webhook",
		Type:    api.NotificationProviderTypeWebhook,
		Enabled: true,
		Webhook: &api.NotificationWebhookTargetInput{
			Url: new("https://example.com/webhook"),
		},
	}).ExpectStatus(http.StatusCreated).Send(t)
	var channel api.NotificationChannel
	channelResp.Unmarshal(t, &channel)

	globalResp := server.Client().Put("/api/v1/notification-routes/global", api.NotificationRouteSetInput{
		Enabled:       true,
		InheritGlobal: true,
		Routes: []api.NotificationRouteInput{{
			Id:        new("global-route"),
			ChannelId: channel.Id,
			Enabled:   true,
			Events: &[]api.NotificationRouteEventType{
				api.NotificationRouteEventTypeDagRunFailed,
				api.NotificationRouteEventTypeDagRunPartiallySucceeded,
			},
		}},
	}).ExpectStatus(http.StatusOK).Send(t)
	var globalRoutes api.NotificationRouteSet
	globalResp.Unmarshal(t, &globalRoutes)
	assert.Equal(t, api.NotificationRouteScopeGlobal, globalRoutes.Scope)
	assert.True(t, globalRoutes.InheritGlobal)
	require.Len(t, globalRoutes.Routes, 1)
	assert.Equal(t, "global-route", globalRoutes.Routes[0].Id)
	require.NotNil(t, globalRoutes.Routes[0].Events)
	assert.Contains(t, *globalRoutes.Routes[0].Events, api.NotificationRouteEventTypeDagRunPartiallySucceeded)

	server.Client().Post("/api/v1/workspaces", api.CreateWorkspaceRequest{
		Name: "ops",
	}).ExpectStatus(http.StatusCreated).Send(t)
	workspaceResp := server.Client().Put("/api/v1/notification-routes/workspaces/ops", api.NotificationRouteSetInput{
		Enabled:       true,
		InheritGlobal: false,
		Routes: []api.NotificationRouteInput{{
			Id:        new("ops-route"),
			ChannelId: channel.Id,
			Enabled:   true,
			Events:    &[]api.NotificationRouteEventType{api.NotificationRouteEventTypeDagRunWaiting},
		}},
	}).ExpectStatus(http.StatusOK).Send(t)
	var workspaceRoutes api.NotificationRouteSet
	workspaceResp.Unmarshal(t, &workspaceRoutes)
	assert.Equal(t, api.NotificationRouteScopeWorkspace, workspaceRoutes.Scope)
	assert.Equal(t, "ops", testValue(workspaceRoutes.Workspace))
	assert.False(t, workspaceRoutes.InheritGlobal)
	require.Len(t, workspaceRoutes.Routes, 1)
	assert.Equal(t, "ops-route", workspaceRoutes.Routes[0].Id)

	listResp := server.Client().Get("/api/v1/notification-routes").
		ExpectStatus(http.StatusOK).Send(t)
	var list api.NotificationRouteSetListResponse
	listResp.Unmarshal(t, &list)
	require.Len(t, list.RouteSets, 2)
}

func TestNotificationSettings_SMTPTransportIsNotReusableChannelLicensed(t *testing.T) {
	t.Parallel()

	server := test.SetupServer(t)
	response := server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Host:     new("smtp.example.com"),
			Port:     new("587"),
			Username: new("smtp-user"),
			Password: new("smtp-secret"),
			From:     new("dagu@example.com"),
		},
	}).ExpectStatus(http.StatusOK).Send(t)

	var settings api.NotificationWorkspaceSettings
	response.Unmarshal(t, &settings)
	require.NotNil(t, settings.Smtp)
	assert.Equal(t, "smtp.example.com", testValue(settings.Smtp.Host))
	assert.Equal(t, "587", testValue(settings.Smtp.Port))
	assert.Equal(t, "smtp-user", testValue(settings.Smtp.Username))
	assert.Equal(t, "dagu@example.com", testValue(settings.Smtp.From))
	assert.True(t, settings.Smtp.PasswordConfigured)

	response = server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Host:     new("smtp2.example.com"),
			Port:     new("2525"),
			Username: new("smtp-user"),
			From:     new("dagu@example.com"),
		},
	}).ExpectStatus(http.StatusOK).Send(t)
	response.Unmarshal(t, &settings)
	require.NotNil(t, settings.Smtp)
	assert.Equal(t, "smtp2.example.com", testValue(settings.Smtp.Host))
	// The stored password goes only to the host it was entered for.
	assert.False(t, settings.Smtp.PasswordConfigured)

	for _, password := range []*string{new("smtp-secret"), nil} {
		response = server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
			Smtp: &api.NotificationSMTPSettingsInput{
				Host:     new("smtp2.example.com"),
				Port:     new("2525"),
				Username: new("smtp-user"),
				Password: password,
				From:     new("dagu@example.com"),
			},
		}).ExpectStatus(http.StatusOK).Send(t)
		response.Unmarshal(t, &settings)
		require.NotNil(t, settings.Smtp)
		assert.True(t, settings.Smtp.PasswordConfigured)
	}

	response = server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Host:          new("smtp2.example.com"),
			Port:          new("2525"),
			Username:      new("smtp-user"),
			From:          new("dagu@example.com"),
			ClearPassword: new(true),
		},
	}).ExpectStatus(http.StatusOK).Send(t)
	response.Unmarshal(t, &settings)
	require.NotNil(t, settings.Smtp)
	assert.False(t, settings.Smtp.PasswordConfigured)

	server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Username: new("sender@contoso.com"),
			Password: new("smtp-secret"),
			From:     new("sender@contoso.com"),
			Oauth: &api.NotificationSMTPOAuthSettingsInput{
				Provider:     api.NotificationSMTPOAuthProviderMicrosoft,
				TenantId:     new("tenant"),
				ClientId:     new("client"),
				ClientSecret: new("client-secret"),
			},
		},
	}).ExpectStatus(http.StatusBadRequest).Send(t)

	response = server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Username: new("sender@contoso.com"),
			From:     new("sender@contoso.com"),
			Oauth: &api.NotificationSMTPOAuthSettingsInput{
				Provider:     api.NotificationSMTPOAuthProviderMicrosoft,
				TenantId:     new("tenant"),
				ClientId:     new("client"),
				ClientSecret: new("client-secret"),
			},
		},
	}).ExpectStatus(http.StatusOK).Send(t)
	response.Unmarshal(t, &settings)
	require.NotNil(t, settings.Smtp)
	assert.Equal(t, "smtp.office365.com", testValue(settings.Smtp.Host))
	assert.Equal(t, "587", testValue(settings.Smtp.Port))
	require.NotNil(t, settings.Smtp.Oauth)
	assert.Equal(t, api.NotificationSMTPOAuthProviderMicrosoft, settings.Smtp.Oauth.Provider)
	assert.True(t, settings.Smtp.Oauth.ClientSecretConfigured)

	response = server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Username: new("sender@contoso.com"),
			From:     new("sender@contoso.com"),
			Oauth: &api.NotificationSMTPOAuthSettingsInput{
				Provider: api.NotificationSMTPOAuthProviderMicrosoft,
				TenantId: new("tenant"),
				ClientId: new("client"),
			},
		},
	}).ExpectStatus(http.StatusOK).Send(t)
	response.Unmarshal(t, &settings)
	require.NotNil(t, settings.Smtp)
	require.NotNil(t, settings.Smtp.Oauth)
	assert.True(t, settings.Smtp.Oauth.ClientSecretConfigured)

	server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Username: new("other@contoso.com"),
			From:     new("other@contoso.com"),
			Oauth: &api.NotificationSMTPOAuthSettingsInput{
				Provider: api.NotificationSMTPOAuthProviderMicrosoft,
				TenantId: new("tenant"),
				ClientId: new("client"),
			},
		},
	}).ExpectStatus(http.StatusBadRequest).Send(t)

	response = server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Username: new("sender@gmail.com"),
			From:     new("sender@gmail.com"),
			Oauth: &api.NotificationSMTPOAuthSettingsInput{
				Provider:     api.NotificationSMTPOAuthProviderGoogleRefresh,
				ClientId:     new("google-client"),
				ClientSecret: new("google-secret"),
				RefreshToken: new("refresh-token"),
			},
		},
	}).ExpectStatus(http.StatusOK).Send(t)
	response.Unmarshal(t, &settings)
	require.NotNil(t, settings.Smtp)
	require.NotNil(t, settings.Smtp.Oauth)
	assert.Equal(t, api.NotificationSMTPOAuthProviderGoogleRefresh, settings.Smtp.Oauth.Provider)
	assert.True(t, settings.Smtp.Oauth.ClientSecretConfigured)
	assert.True(t, settings.Smtp.Oauth.RefreshTokenConfigured)

	serviceAccountJSON := `{"type":"service_account","client_email":"service@example.com","private_key":"private-key"}`
	response = server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Username: new("sender@example.com"),
			From:     new("sender@example.com"),
			Oauth: &api.NotificationSMTPOAuthSettingsInput{
				Provider:           api.NotificationSMTPOAuthProviderGoogleServiceAccount,
				ServiceAccountJson: &serviceAccountJSON,
			},
		},
	}).ExpectStatus(http.StatusOK).Send(t)
	response.Unmarshal(t, &settings)
	require.NotNil(t, settings.Smtp)
	require.NotNil(t, settings.Smtp.Oauth)
	assert.Equal(t, api.NotificationSMTPOAuthProviderGoogleServiceAccount, settings.Smtp.Oauth.Provider)
	assert.True(t, settings.Smtp.Oauth.ServiceAccountJsonConfigured)

	response = server.Client().Put("/api/v1/notification-settings", api.NotificationWorkspaceSettingsInput{
		Smtp: &api.NotificationSMTPSettingsInput{
			Host:     new("smtp.example.com"),
			Port:     new("587"),
			Username: new("smtp-user"),
			Password: new("smtp-secret"),
			From:     new("dagu@example.com"),
		},
	}).ExpectStatus(http.StatusOK).Send(t)
	settings = api.NotificationWorkspaceSettings{}
	response.Unmarshal(t, &settings)
	require.NotNil(t, settings.Smtp)
	assert.Nil(t, settings.Smtp.Oauth)
	assert.True(t, settings.Smtp.PasswordConfigured)
}

func testValue[T any](value *T) T {
	if value == nil {
		var zero T
		return zero
	}
	return *value
}

func TestDAGNotifications_SubscriptionUpdatesWithoutLicense(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                 string
		subscriptions        *[]api.NotificationSubscriptionInput
		wantSubscriptionIDs  []string
		wantSubscriptionRefs []string
	}{
		{
			name:                 "omitted subscriptions preserves existing reusable subscription",
			subscriptions:        nil,
			wantSubscriptionIDs:  []string{"subscription-1"},
			wantSubscriptionRefs: []string{"channel-1"},
		},
		{
			name:          "empty subscriptions clears existing reusable subscriptions",
			subscriptions: &[]api.NotificationSubscriptionInput{},
		},
		{
			name: "non-empty subscriptions replaces reusable subscriptions",
			subscriptions: &[]api.NotificationSubscriptionInput{{
				Id:        new("subscription-2"),
				ChannelId: "channel-1",
				Enabled:   true,
			}},
			wantSubscriptionIDs:  []string{"subscription-2"},
			wantSubscriptionRefs: []string{"channel-1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			server := test.SetupServer(t)
			dagName := "daily-report"
			createTestDAG(t, server, "", dagName)
			store := seedReusableNotificationSubscription(t, server, dagName)

			response := server.Client().Put("/api/v1/dags/"+dagName+"/notifications", api.UpdateDAGNotificationsRequest{
				Enabled: true,
				Events:  []api.NotificationEventType{api.NotificationEventTypeDagRunFailed},
				Targets: []api.NotificationTargetInput{},
				// nil means an older client is not managing reusable subscriptions;
				// non-nil means it is trying to replace them.
				Subscriptions: tt.subscriptions,
			}).ExpectStatus(http.StatusOK).Send(t)

			var apiSettings api.DAGNotificationSettings
			response.Unmarshal(t, &apiSettings)
			require.Len(t, apiSettings.Subscriptions, len(tt.wantSubscriptionIDs))
			for i, wantID := range tt.wantSubscriptionIDs {
				assert.Equal(t, wantID, apiSettings.Subscriptions[i].Id)
				assert.Equal(t, tt.wantSubscriptionRefs[i], apiSettings.Subscriptions[i].ChannelId)
			}

			settings, err := store.GetByDAGName(context.Background(), dagName)
			require.NoError(t, err)
			require.Len(t, settings.Subscriptions, len(tt.wantSubscriptionIDs))
			for i, wantID := range tt.wantSubscriptionIDs {
				assert.Equal(t, wantID, settings.Subscriptions[i].ID)
				assert.Equal(t, tt.wantSubscriptionRefs[i], settings.Subscriptions[i].ChannelID)
			}
		})
	}
}

func seedReusableNotificationSubscription(t *testing.T, server test.Server, dagName string) notificationmodel.Store {
	t.Helper()

	key, err := dagucrypto.ResolveKey(server.Config.Paths.DataDir)
	require.NoError(t, err)
	encryptor, err := dagucrypto.NewEncryptor(key)
	require.NoError(t, err)
	store, err := persisfile.NewNotificationStore(
		server.Backend.Collection(persis.CollectionNotifications),
		server.Backend.Collection(persis.CollectionNotificationChannels),
		encryptor,
	)
	require.NoError(t, err)

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "channel-1",
		Name:    "Ops Webhook",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/webhook"},
	}, "tester")
	require.NoError(t, err)
	require.NoError(t, store.SaveChannel(context.Background(), channel))

	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: dagName,
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Subscriptions: []notificationmodel.Subscription{{
			ID:        "subscription-1",
			ChannelID: channel.ID,
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	require.NoError(t, store.Save(context.Background(), settings))

	return store
}
