// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package notification

import (
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailer/oauthconfig"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeValidatesTargetsAndEvents(t *testing.T) {
	t.Parallel()

	settings := &Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events: []eventstore.EventType{
			eventstore.TypeDAGRunFailed,
			eventstore.TypeDAGRunFailed,
		},
		Targets: []Target{{
			Type:    ProviderWebhook,
			Enabled: true,
			Events: []eventstore.EventType{
				eventstore.TypeDAGRunFailed,
				eventstore.TypeDAGRunFailed,
			},
			Webhook: &WebhookTarget{
				URL: "https://example.com/webhook",
			},
		}},
		CreatedAt: time.Now().UTC(),
	}

	normalized, err := Normalize(settings, "tester")
	require.NoError(t, err)
	require.Len(t, normalized.Events, 1)
	require.Len(t, normalized.Targets, 1)
	assert.NotEmpty(t, normalized.ID)
	assert.NotEmpty(t, normalized.Targets[0].ID)
	assert.Equal(t, []eventstore.EventType{eventstore.TypeDAGRunFailed}, normalized.Targets[0].Events)
	assert.True(t, IsTargetEventEnabled(normalized, normalized.Targets[0], eventstore.TypeDAGRunFailed))
	assert.False(t, IsTargetEventEnabled(normalized, normalized.Targets[0], eventstore.TypeDAGRunWaiting))
}

func TestNormalizeRejectsEmptyEvents(t *testing.T) {
	t.Parallel()

	_, err := Normalize(&Settings{
		DAGName: "daily-report",
		Targets: []Target{{
			Type:    ProviderWebhook,
			Enabled: true,
			Webhook: &WebhookTarget{URL: "https://example.com/webhook"},
		}},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)
}

func TestPreserveSecrets(t *testing.T) {
	t.Parallel()

	next := &Settings{Targets: []Target{{
		ID:      "webhook-1",
		Type:    ProviderWebhook,
		Webhook: &WebhookTarget{},
	}}}
	existing := &Settings{Targets: []Target{{
		ID:   "webhook-1",
		Type: ProviderWebhook,
		Webhook: &WebhookTarget{
			URL:        "https://example.com/webhook",
			Headers:    map[string]string{"Authorization": "Bearer old"},
			HMACSecret: "old-secret",
		},
	}}}

	PreserveSecrets(next, existing)
	assert.Equal(t, "https://example.com/webhook", next.Targets[0].Webhook.URL)
	assert.Equal(t, "old-secret", next.Targets[0].Webhook.HMACSecret)
	assert.Equal(t, "Bearer old", next.Targets[0].Webhook.Headers["Authorization"])
}

func TestPreserveSecretsAllowsHeaderReplacementAndHMACClear(t *testing.T) {
	t.Parallel()

	next := &Settings{Targets: []Target{{
		ID:   "webhook-1",
		Type: ProviderWebhook,
		Webhook: &WebhookTarget{
			Headers:         map[string]string{"X-New": "value"},
			ClearHMACSecret: true,
		},
	}}}
	existing := &Settings{Targets: []Target{{
		ID:   "webhook-1",
		Type: ProviderWebhook,
		Webhook: &WebhookTarget{
			URL:        "https://example.com/webhook",
			Headers:    map[string]string{"Authorization": "Bearer old"},
			HMACSecret: "old-secret",
		},
	}}}

	PreserveSecrets(next, existing)
	assert.Equal(t, "https://example.com/webhook", next.Targets[0].Webhook.URL)
	assert.Empty(t, next.Targets[0].Webhook.HMACSecret)
	assert.NotContains(t, next.Targets[0].Webhook.Headers, "Authorization")
	assert.Equal(t, "value", next.Targets[0].Webhook.Headers["X-New"])
}

// Stored webhook headers and the HMAC secret are kept only while the URL
// stays the same, so an edit cannot send them to another server.
func TestPreserveSecretsDropsWebhookSecretsOnNewURL(t *testing.T) {
	t.Parallel()

	existing := &Settings{Targets: []Target{{
		ID:   "webhook-1",
		Type: ProviderWebhook,
		Webhook: &WebhookTarget{
			URL:        "https://example.com/webhook",
			Headers:    map[string]string{"Authorization": "Bearer old"},
			HMACSecret: "old-secret",
		},
	}}}
	preserve := func(webhook *WebhookTarget) *WebhookTarget {
		next := &Settings{Targets: []Target{{ID: "webhook-1", Type: ProviderWebhook, Webhook: webhook}}}
		PreserveSecrets(next, existing)
		return next.Targets[0].Webhook
	}

	got := preserve(&WebhookTarget{URL: "https://attacker.example.com/webhook"})
	assert.Empty(t, got.Headers)
	assert.Empty(t, got.HMACSecret)

	got = preserve(&WebhookTarget{URL: " https://example.com/webhook "})
	assert.Equal(t, "Bearer old", got.Headers["Authorization"])
	assert.Equal(t, "old-secret", got.HMACSecret)

	got = preserve(&WebhookTarget{
		URL:        "https://other.example.com/webhook",
		Headers:    map[string]string{"Authorization": "Bearer new"},
		HMACSecret: "new-secret",
	})
	assert.Equal(t, "Bearer new", got.Headers["Authorization"])
	assert.Equal(t, "new-secret", got.HMACSecret)
}

func TestNormalizeRequiresWebhookHTTPSUnlessExplicitlyAllowed(t *testing.T) {
	t.Parallel()

	_, err := Normalize(&Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []Target{{
			Type:    ProviderWebhook,
			Enabled: true,
			Webhook: &WebhookTarget{
				URL: "http://example.com/webhook",
			},
		}},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)

	_, err = Normalize(&Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []Target{{
			Type:    ProviderWebhook,
			Enabled: true,
			Webhook: &WebhookTarget{
				URL:               "http://example.com/webhook",
				AllowInsecureHTTP: true,
			},
		}},
	}, "tester")
	require.NoError(t, err)
}

func TestNormalizeRejectsSlackIncomingWebhookAsGenericWebhook(t *testing.T) {
	t.Parallel()

	_, err := Normalize(&Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []Target{{
			Type:    ProviderWebhook,
			Enabled: true,
			Webhook: &WebhookTarget{
				URL: "https://hooks.slack.com/services/T000/B000/secret",
			},
		}},
	}, "tester")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrInvalidSettings)
	assert.Contains(t, err.Error(), "slack provider")

	_, err = Normalize(&Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []Target{{
			Type:    ProviderSlack,
			Enabled: true,
			Slack: &SlackTarget{
				WebhookURL: "https://hooks.slack.com/services/T000/B000/secret",
			},
		}},
	}, "tester")
	require.NoError(t, err)
}

func TestNormalizeSettingsSupportsReusableChannelSubscriptions(t *testing.T) {
	t.Parallel()

	settings := &Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events: []eventstore.EventType{
			eventstore.TypeDAGRunFailed,
			eventstore.TypeDAGRunSucceeded,
		},
		Subscriptions: []Subscription{{
			ChannelID: "channel-1",
			Enabled:   true,
			Events: []eventstore.EventType{
				eventstore.TypeDAGRunFailed,
				eventstore.TypeDAGRunFailed,
			},
		}},
	}

	normalized, err := Normalize(settings, "tester")
	require.NoError(t, err)
	require.Len(t, normalized.Subscriptions, 1)
	assert.NotEmpty(t, normalized.Subscriptions[0].ID)
	assert.Equal(t, "channel-1", normalized.Subscriptions[0].ChannelID)
	assert.Equal(t, []eventstore.EventType{eventstore.TypeDAGRunFailed}, normalized.Subscriptions[0].Events)
	assert.True(t, IsSubscriptionEventEnabled(normalized, normalized.Subscriptions[0], eventstore.TypeDAGRunFailed))
	assert.False(t, IsSubscriptionEventEnabled(normalized, normalized.Subscriptions[0], eventstore.TypeDAGRunSucceeded))
}

func TestNormalizeSettingsRejectsDuplicateChannelSubscriptions(t *testing.T) {
	t.Parallel()

	_, err := Normalize(&Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Subscriptions: []Subscription{
			{ChannelID: "channel-1", Enabled: true},
			{ChannelID: "channel-1", Enabled: true},
		},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)
}

func TestNormalizeChannelPreservesProviderValidation(t *testing.T) {
	t.Parallel()

	channel, err := NormalizeChannel(&Channel{
		Name:    "Ops Webhook",
		Type:    ProviderWebhook,
		Enabled: true,
		Webhook: &WebhookTarget{
			URL: "https://example.com/webhook",
		},
	}, "tester")
	require.NoError(t, err)
	assert.NotEmpty(t, channel.ID)
	assert.Equal(t, "Ops Webhook", channel.Name)

	_, err = NormalizeChannel(&Channel{
		Name:    "Internal",
		Type:    ProviderWebhook,
		Enabled: true,
		Webhook: &WebhookTarget{
			URL: "http://127.0.0.1:8080/webhook",
		},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)
}

func TestNormalizeWorkspaceSettingsValidatesSMTP(t *testing.T) {
	t.Parallel()

	settings, err := NormalizeWorkspaceSettings(&WorkspaceSettings{
		SMTP: &SMTPConfig{
			Host:     " smtp.example.com ",
			Port:     " 587 ",
			Username: " user ",
			Password: "secret",
			From:     " Dagu <dagu@example.com> ",
		},
	}, "tester")
	require.NoError(t, err)
	require.NotNil(t, settings.SMTP)
	assert.Equal(t, "smtp.example.com", settings.SMTP.Host)
	assert.Equal(t, "587", settings.SMTP.Port)
	assert.Equal(t, "user", settings.SMTP.Username)
	assert.Equal(t, "Dagu <dagu@example.com>", settings.SMTP.From)
	assert.NotZero(t, settings.CreatedAt)
	assert.NotZero(t, settings.UpdatedAt)
	assert.Equal(t, "tester", settings.UpdatedBy)

	_, err = NormalizeWorkspaceSettings(&WorkspaceSettings{
		SMTP: &SMTPConfig{Host: "smtp.example.com", Port: "not-a-port", From: "dagu@example.com"},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)

	_, err = NormalizeWorkspaceSettings(&WorkspaceSettings{
		SMTP: &SMTPConfig{Host: "smtp.example.com", Port: "587", From: "invalid"},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)

	oauthSettings, err := NormalizeWorkspaceSettings(&WorkspaceSettings{
		SMTP: &SMTPConfig{
			Username: " sender@example.com ",
			OAuth: &oauthconfig.Config{
				Provider: oauthconfig.ProviderMicrosoft, TenantID: " tenant ",
				ClientID: " client ", ClientSecret: "secret",
			},
			From: "sender@example.com",
		},
	}, "tester")
	require.NoError(t, err)
	require.NotNil(t, oauthSettings.SMTP)
	assert.Equal(t, "smtp.office365.com", oauthSettings.SMTP.Host)
	assert.Equal(t, "587", oauthSettings.SMTP.Port)
	assert.Equal(t, "sender@example.com", oauthSettings.SMTP.Username)
	public := oauthSettings.ToPublic()
	require.NotNil(t, public.SMTP)
	require.NotNil(t, public.SMTP.OAuth)
	assert.True(t, public.SMTP.OAuth.ClientSecretConfigured)
	assert.Empty(t, public.SMTP.OAuth.RefreshTokenConfigured)
}

// SMTP that signs in through the notification connection keeps its host,
// which must be a bound host, needs a username for XOAUTH2, and takes no
// password, also not one stored for the same server.
func TestNormalizeSMTPConnection(t *testing.T) {
	t.Parallel()

	smtp := func() *SMTPConfig {
		return &SMTPConfig{Host: "smtp.example.com", Port: "587", Username: "ops@example.com", From: "ops@example.com", Connection: true}
	}
	settings, err := NormalizeWorkspaceSettings(&WorkspaceSettings{SMTP: smtp()}, "tester")
	require.NoError(t, err)
	assert.Equal(t, "smtp.example.com", settings.SMTP.Host)
	assert.True(t, settings.ToPublic().SMTP.Connection)

	withPassword := smtp()
	withPassword.Password = "secret"
	_, err = NormalizeWorkspaceSettings(&WorkspaceSettings{SMTP: withPassword}, "tester")
	require.ErrorContains(t, err, "smtp connection cannot be combined with password or oauth")

	noUsername := smtp()
	noUsername.Username = ""
	_, err = NormalizeWorkspaceSettings(&WorkspaceSettings{SMTP: noUsername}, "tester")
	require.ErrorContains(t, err, "smtp username is required with connection")

	next := &WorkspaceSettings{SMTP: smtp()}
	PreserveWorkspaceSecrets(next, &WorkspaceSettings{SMTP: &SMTPConfig{Host: "smtp.example.com", Port: "587", Username: "ops@example.com", Password: "old"}})
	assert.Empty(t, next.SMTP.Password)
}

func TestNormalizeRouteSetValidatesScopeAndRoutes(t *testing.T) {
	t.Parallel()

	routeSet, err := NormalizeRouteSet(&RouteSet{
		Scope:     RouteScopeWorkspace,
		Workspace: "ops",
		Enabled:   true,
		Routes: []Route{{
			ChannelID: "channel-1",
			Enabled:   true,
			Events:    []eventstore.EventType{eventstore.TypeDAGRunFailed},
		}},
	}, "tester")
	require.NoError(t, err)
	assert.NotEmpty(t, routeSet.ID)
	assert.Equal(t, RouteScopeWorkspace, routeSet.Scope)
	assert.Equal(t, "ops", routeSet.Workspace)
	require.Len(t, routeSet.Routes, 1)
	assert.NotEmpty(t, routeSet.Routes[0].ID)
	assert.Equal(t, []eventstore.EventType{eventstore.TypeDAGRunFailed}, routeSet.Routes[0].Events)

	_, err = NormalizeRouteSet(&RouteSet{
		Scope:   RouteScopeGlobal,
		Enabled: true,
		Routes: []Route{
			{ChannelID: "channel-1", Enabled: true},
			{ChannelID: "channel-1", Enabled: true},
		},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)

	_, err = NormalizeRouteSet(&RouteSet{
		Scope:     RouteScopeWorkspace,
		Workspace: "global",
		Enabled:   true,
		Routes:    []Route{{ChannelID: "channel-1", Enabled: true}},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)
}

func TestIsRouteEventEnabledDefaultsToOperationalEvents(t *testing.T) {
	t.Parallel()

	routeSet := &RouteSet{Enabled: true}
	route := Route{Enabled: true}
	assert.True(t, IsRouteEventEnabled(routeSet, route, eventstore.TypeDAGRunFailed))
	assert.True(t, IsRouteEventEnabled(routeSet, route, eventstore.TypeDAGRunWaiting))
	assert.False(t, IsRouteEventEnabled(routeSet, route, eventstore.TypeDAGRunSucceeded))
	assert.False(t, IsRouteEventEnabled(routeSet, route, eventstore.TypeDAGRunPartiallySucceeded))

	route.Events = []eventstore.EventType{eventstore.TypeDAGRunSucceeded}
	assert.False(t, IsRouteEventEnabled(routeSet, route, eventstore.TypeDAGRunFailed))
	assert.True(t, IsRouteEventEnabled(routeSet, route, eventstore.TypeDAGRunSucceeded))
	assert.True(t, IsRouteEventEnabled(routeSet, route, eventstore.TypeDAGRunPartiallySucceeded))

	route.Events = []eventstore.EventType{eventstore.TypeDAGRunPartiallySucceeded}
	assert.False(t, IsRouteEventEnabled(routeSet, route, eventstore.TypeDAGRunSucceeded))
	assert.True(t, IsRouteEventEnabled(routeSet, route, eventstore.TypeDAGRunPartiallySucceeded))
}

func TestPreserveWorkspaceSecrets(t *testing.T) {
	t.Parallel()

	next := &WorkspaceSettings{SMTP: &SMTPConfig{
		Host:     "smtp.example.com",
		Port:     "587",
		Username: "user",
		From:     "dagu@example.com",
	}}
	existing := &WorkspaceSettings{SMTP: &SMTPConfig{Host: "SMTP.example.com", Port: "587", Password: "old-secret"}}

	PreserveWorkspaceSecrets(next, existing)
	assert.Equal(t, "old-secret", next.SMTP.Password)

	// The stored password goes only to the host and port it was entered for.
	for _, server := range [][2]string{{"smtp.attacker.example.com", "587"}, {"smtp.example.com", "2525"}} {
		next.SMTP.Host, next.SMTP.Port = server[0], server[1]
		next.SMTP.Password = ""
		PreserveWorkspaceSecrets(next, existing)
		assert.Empty(t, next.SMTP.Password, server)
	}

	next.SMTP.Host, next.SMTP.Port = "smtp.example.com", "587"
	next.SMTP.ClearPassword = true
	next.SMTP.Password = ""
	PreserveWorkspaceSecrets(next, existing)
	assert.Empty(t, next.SMTP.Password)

	existing.SMTP = &SMTPConfig{
		Username: "sender@example.com",
		OAuth: &oauthconfig.Config{
			Provider: oauthconfig.ProviderGoogleRefresh, ClientID: "client",
			ClientSecret: "old-client-secret", RefreshToken: "old-refresh-token",
		},
	}
	next.SMTP = &SMTPConfig{
		Username: "sender@example.com",
		OAuth: &oauthconfig.Config{
			Provider: oauthconfig.ProviderGoogleRefresh, ClientID: "client",
		},
	}
	PreserveWorkspaceSecrets(next, existing)
	assert.Equal(t, "old-client-secret", next.SMTP.OAuth.ClientSecret)
	assert.Equal(t, "old-refresh-token", next.SMTP.OAuth.RefreshToken)

	next.SMTP.Username = "other@example.com"
	next.SMTP.OAuth.ClientSecret = ""
	next.SMTP.OAuth.RefreshToken = ""
	PreserveWorkspaceSecrets(next, existing)
	assert.Empty(t, next.SMTP.OAuth.ClientSecret)
	assert.Empty(t, next.SMTP.OAuth.RefreshToken)

	existing.SMTP = &SMTPConfig{
		Username: "sender@example.com",
		OAuth: &oauthconfig.Config{
			Provider: oauthconfig.ProviderGoogleServiceAccount, ServiceAccountJSON: "service-account-json",
		},
	}
	next.SMTP = &SMTPConfig{
		Username: "sender@example.com",
		OAuth:    &oauthconfig.Config{Provider: oauthconfig.ProviderGoogleServiceAccount},
	}
	PreserveWorkspaceSecrets(next, existing)
	assert.Equal(t, "service-account-json", next.SMTP.OAuth.ServiceAccountJSON)
}

func TestPreserveChannelSecrets(t *testing.T) {
	t.Parallel()

	next := &Channel{
		ID:      "channel-1",
		Name:    "Ops Webhook",
		Type:    ProviderWebhook,
		Enabled: true,
		Webhook: &WebhookTarget{},
	}
	existing := &Channel{
		ID:      "channel-1",
		Name:    "Ops Webhook",
		Type:    ProviderWebhook,
		Enabled: true,
		Webhook: &WebhookTarget{
			URL:        "https://example.com/webhook",
			Headers:    map[string]string{"Authorization": "Bearer old"},
			HMACSecret: "old-secret",
		},
	}

	PreserveChannelSecrets(next, existing)
	assert.Equal(t, "https://example.com/webhook", next.Webhook.URL)
	assert.Equal(t, "old-secret", next.Webhook.HMACSecret)
	assert.Equal(t, "Bearer old", next.Webhook.Headers["Authorization"])
}

func TestNormalizeRejectsPrivateWebhookTargetUnlessExplicitlyAllowed(t *testing.T) {
	t.Parallel()

	_, err := Normalize(&Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []Target{{
			Type:    ProviderWebhook,
			Enabled: true,
			Webhook: &WebhookTarget{
				URL:               "http://127.0.0.1:8080/webhook",
				AllowInsecureHTTP: true,
			},
		}},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)

	_, err = Normalize(&Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []Target{{
			Type:    ProviderWebhook,
			Enabled: true,
			Webhook: &WebhookTarget{
				URL:                 "http://127.0.0.1:8080/webhook",
				AllowInsecureHTTP:   true,
				AllowPrivateNetwork: true,
			},
		}},
	}, "tester")
	require.NoError(t, err)
}

// A NAT64 address reaches the IPv4 address it carries, here the cloud metadata
// address, so it counts as a private target.
func TestNormalizeRejectsPrivateIPv4InsideIPv6Target(t *testing.T) {
	t.Parallel()

	_, err := Normalize(&Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []Target{{
			Type:    ProviderWebhook,
			Enabled: true,
			Webhook: &WebhookTarget{URL: "https://[64:ff9b::a9fe:a9fe]/webhook"},
		}},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)
}

func TestNormalizeRejectsInvalidTelegramTopicID(t *testing.T) {
	t.Parallel()

	for _, topicID := range []string{"not-a-number", "0", "-1"} {
		_, err := Normalize(&Settings{
			DAGName: "daily-report",
			Enabled: true,
			Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
			Targets: []Target{{
				Type:    ProviderTelegram,
				Enabled: true,
				Telegram: &TelegramTarget{
					BotToken: "12345:secret",
					ChatID:   "67890",
					TopicID:  topicID,
				},
			}},
		}, "tester")
		assert.ErrorIs(t, err, ErrInvalidSettings, "topicID=%q", topicID)

		_, err = NormalizeChannel(&Channel{
			Name:    "Ops Telegram",
			Type:    ProviderTelegram,
			Enabled: true,
			Telegram: &TelegramTarget{
				BotToken: "12345:secret",
				ChatID:   "67890",
				TopicID:  topicID,
			},
		}, "tester")
		assert.ErrorIs(t, err, ErrInvalidSettings, "topicID=%q", topicID)
	}
}

func TestPreviewSecretMultibyte(t *testing.T) {
	t.Parallel()

	// A byte-level head/tail cut must not split a multibyte rune.
	got := PreviewSecret("ab界界界界界cd")
	assert.True(t, utf8.ValidString(got))
	assert.Equal(t, "ab界界...界界cd", got)

	// Short multibyte secrets are fully masked.
	assert.Equal(t, "********", PreviewSecret("ab界界cd"))
}

func TestNormalizeChannelAcceptsCommand(t *testing.T) {
	t.Parallel()

	channel, err := NormalizeChannel(&Channel{
		Name:    "Desktop",
		Type:    ProviderCommand,
		Enabled: true,
		Command: &CommandTarget{Command: "  notify-send \"$DAG_NAME\"  "},
	}, "tester")
	require.NoError(t, err)
	require.NotNil(t, channel.Command)
	assert.Equal(t, "notify-send \"$DAG_NAME\"", channel.Command.Command)

	public := channel.ToPublic()
	require.NotNil(t, public.Command)
	assert.Equal(t, channel.Command.Command, public.Command.Command)
}

func TestNormalizeChannelRejectsEmptyCommand(t *testing.T) {
	t.Parallel()

	_, err := NormalizeChannel(&Channel{
		Name:    "Desktop",
		Type:    ProviderCommand,
		Enabled: true,
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)

	_, err = NormalizeChannel(&Channel{
		Name:    "Desktop",
		Type:    ProviderCommand,
		Enabled: true,
		Command: &CommandTarget{Command: "bad\x00command"},
	}, "tester")
	assert.ErrorIs(t, err, ErrInvalidSettings)
}

func TestNormalizeRejectsCommandTargetOnDAGSettings(t *testing.T) {
	t.Parallel()

	_, err := Normalize(&Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []Target{{
			Type:    ProviderCommand,
			Enabled: true,
			Command: &CommandTarget{Command: "notify-send done"},
		}},
	}, "tester")
	assert.ErrorIs(t, err, ErrUnsupportedTarget)
}
