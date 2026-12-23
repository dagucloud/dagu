// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package notification

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memoryStore struct {
	mu               sync.Mutex
	settings         map[string]*notificationmodel.Settings
	workspace        *notificationmodel.WorkspaceSettings
	channels         map[string]*notificationmodel.Channel
	routeSets        map[string]*notificationmodel.RouteSet
	getChannelCounts map[string]int
}

func newMemoryStore(settings ...*notificationmodel.Settings) *memoryStore {
	store := &memoryStore{
		settings:         make(map[string]*notificationmodel.Settings),
		channels:         make(map[string]*notificationmodel.Channel),
		routeSets:        make(map[string]*notificationmodel.RouteSet),
		getChannelCounts: make(map[string]int),
	}
	for _, setting := range settings {
		store.settings[setting.DAGName] = setting
	}
	return store
}

func (s *memoryStore) Save(_ context.Context, settings *notificationmodel.Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[settings.DAGName] = settings
	return nil
}

func (s *memoryStore) GetByDAGName(_ context.Context, dagName string) (*notificationmodel.Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := s.settings[dagName]
	if settings == nil {
		return nil, notificationmodel.ErrSettingsNotFound
	}
	return settings, nil
}

func (s *memoryStore) List(context.Context) ([]*notificationmodel.Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]*notificationmodel.Settings, 0, len(s.settings))
	for _, setting := range s.settings {
		result = append(result, setting)
	}
	return result, nil
}

func (s *memoryStore) DeleteByDAGName(_ context.Context, dagName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings[dagName] == nil {
		return notificationmodel.ErrSettingsNotFound
	}
	delete(s.settings, dagName)
	return nil
}

func (s *memoryStore) SaveWorkspaceSettings(_ context.Context, settings *notificationmodel.WorkspaceSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspace = settings
	return nil
}

func (s *memoryStore) GetWorkspaceSettings(context.Context) (*notificationmodel.WorkspaceSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.workspace == nil {
		return &notificationmodel.WorkspaceSettings{}, nil
	}
	return s.workspace, nil
}

func (s *memoryStore) SaveChannel(_ context.Context, channel *notificationmodel.Channel) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.channels[channel.ID] = channel
	return nil
}

func (s *memoryStore) GetChannel(_ context.Context, channelID string) (*notificationmodel.Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getChannelCounts[channelID]++
	channel := s.channels[channelID]
	if channel == nil {
		return nil, notificationmodel.ErrChannelNotFound
	}
	return channel, nil
}

func (s *memoryStore) SaveRouteSet(_ context.Context, routeSet *notificationmodel.RouteSet) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routeSets[memoryRouteSetKey(routeSet.Scope, routeSet.Workspace)] = routeSet
	return nil
}

func (s *memoryStore) GetRouteSet(_ context.Context, scope notificationmodel.RouteScope, workspace string) (*notificationmodel.RouteSet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	routeSet := s.routeSets[memoryRouteSetKey(scope, workspace)]
	if routeSet == nil {
		return nil, notificationmodel.ErrRouteSetNotFound
	}
	return routeSet, nil
}

func (s *memoryStore) ListRouteSets(context.Context) ([]*notificationmodel.RouteSet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]*notificationmodel.RouteSet, 0, len(s.routeSets))
	for _, routeSet := range s.routeSets {
		result = append(result, routeSet)
	}
	return result, nil
}

func (s *memoryStore) DeleteRouteSet(_ context.Context, scope notificationmodel.RouteScope, workspace string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := memoryRouteSetKey(scope, workspace)
	if s.routeSets[key] == nil {
		return notificationmodel.ErrRouteSetNotFound
	}
	delete(s.routeSets, key)
	return nil
}

func memoryRouteSetKey(scope notificationmodel.RouteScope, workspace string) string {
	return string(scope) + ":" + workspace
}

func (s *memoryStore) GetChannelCount(channelID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getChannelCounts[channelID]
}

func (s *memoryStore) ListChannels(context.Context) ([]*notificationmodel.Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]*notificationmodel.Channel, 0, len(s.channels))
	for _, channel := range s.channels {
		result = append(result, channel)
	}
	return result, nil
}

func (s *memoryStore) DeleteChannel(_ context.Context, channelID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.channels[channelID] == nil {
		return notificationmodel.ErrChannelNotFound
	}
	delete(s.channels, channelID)
	return nil
}

type testDAGDefinitionStore struct {
	persis.DAGDefinitionStore
	definition persis.DAGDefinition
}

func (s testDAGDefinitionStore) Get(context.Context, string) (persis.DAGDefinition, error) {
	return s.definition, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func acceptedResponse(req *http.Request) *http.Response {
	return &http.Response{
		StatusCode: http.StatusAccepted,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    req,
	}
}

func mustNormalizeSettings(t *testing.T, settings *notificationmodel.Settings) *notificationmodel.Settings {
	t.Helper()
	normalized, err := notificationmodel.Normalize(settings, "tester")
	require.NoError(t, err)
	return normalized
}

func TestService_SendTestWebhookIncludesPayloadHeadersAndSignature(t *testing.T) {
	t.Parallel()

	var receivedBody []byte
	var receivedSignature string
	var receivedHeader string
	var receivedHost string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedSignature = r.Header.Get("X-Dagu-Signature")
		receivedHeader = r.Header.Get("X-Test")
		receivedHost = r.Host
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			http.Error(w, "failed to read request body", http.StatusInternalServerError)
			return
		}
		receivedBody = body
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed, eventstore.TypeDAGRunWaiting},
		Targets: []notificationmodel.Target{{
			ID:      "webhook-1",
			Name:    "Ops Webhook",
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{
				URL:                 server.URL,
				Headers:             map[string]string{"X-Test": "yes", "Host": "hooks.example.internal"},
				HMACSecret:          "secret",
				AllowInsecureHTTP:   true,
				AllowPrivateNetwork: true,
			},
		}},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}, "tester")
	require.NoError(t, err)

	svc := New(newMemoryStore(settings), nil)
	results, err := svc.SendTest(context.Background(), "daily-report", "webhook-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)
	assert.Equal(t, "yes", receivedHeader)
	assert.Equal(t, "hooks.example.internal", receivedHost)

	mac := hmac.New(sha256.New, []byte("secret"))
	_, _ = mac.Write(receivedBody)
	assert.Equal(t, "sha256="+hex.EncodeToString(mac.Sum(nil)), receivedSignature)
	assert.Contains(t, string(receivedBody), `"dagName":"daily-report"`)
	assert.Contains(t, string(receivedBody), `"dagRunId":"notification-test"`)
}

// An HTTP proxy forwards a plain HTTP webhook to the host its Host header
// names, so without allowPrivateNetwork a private one is refused unsent. The
// proxy tunnels HTTPS to the URL's host, so there the Host header is allowed.
func TestService_SendTestWebhookAppliesNetworkPolicyToHostHeader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		url  string
		host string
		// proxied is the host that the proxy is asked to reach, or empty when
		// the webhook is refused unsent.
		proxied string
	}{
		{name: "PrivateOverHTTP", url: "http://203.0.113.10/hook", host: "127.0.0.1:8080"},
		{name: "PublicOverHTTP", url: "http://203.0.113.10/hook", host: "198.51.100.7", proxied: "198.51.100.7"},
		{name: "PrivateOverHTTPS", url: "https://203.0.113.10/hook", host: "127.0.0.1:8080", proxied: "203.0.113.10:443"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var forwardedTo string
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				forwardedTo = r.Host
				w.WriteHeader(http.StatusAccepted)
			}))
			defer proxy.Close()
			proxyURL, err := url.Parse(proxy.URL)
			require.NoError(t, err)
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
			defer transport.CloseIdleConnections()

			settings := mustNormalizeSettings(t, &notificationmodel.Settings{
				DAGName: "daily-report",
				Enabled: true,
				Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
				Targets: []notificationmodel.Target{{
					ID:      "webhook-1",
					Type:    notificationmodel.ProviderWebhook,
					Enabled: true,
					Webhook: &notificationmodel.WebhookTarget{
						URL:               tt.url,
						Headers:           map[string]string{"Host": tt.host},
						AllowInsecureHTTP: true,
					},
				}},
			})
			// The proxy opens no tunnel, so an HTTPS delivery fails after the
			// proxy is asked to reach the URL's host; a retry would add nothing.
			svc := New(newMemoryStore(settings), nil,
				WithHTTPClient(&http.Client{Transport: transport}),
				WithDeliveryRetry(DeliveryRetryConfig{MaxAttempts: 1}),
			)
			results, err := svc.SendTest(context.Background(), "daily-report", "webhook-1", eventstore.TypeDAGRunFailed)
			require.NoError(t, err)
			require.Len(t, results, 1)

			if tt.proxied == "" {
				assert.False(t, results[0].Delivered)
				assert.Contains(t, results[0].Error, "webhook Host header resolves to loopback or private network")
				assert.Empty(t, forwardedTo)
				return
			}
			assert.Equal(t, tt.proxied, forwardedTo)
		})
	}
}

func TestService_DeliversLifecycleEvent(t *testing.T) {
	t.Parallel()

	smtpServer := newRecordingSMTPServer(t)

	settings := mustNormalizeSettings(t, &notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []notificationmodel.Target{{
			ID:      "email-1",
			Type:    notificationmodel.ProviderEmail,
			Enabled: true,
			Email:   &notificationmodel.EmailTarget{To: []string{"ops@example.com"}},
		}},
	})
	notificationStore := newMemoryStore(settings)
	workspaceSettings, err := notificationmodel.NormalizeWorkspaceSettings(&notificationmodel.WorkspaceSettings{
		SMTP: &notificationmodel.SMTPConfig{
			Host: smtpServer.host,
			Port: smtpServer.port,
			From: "dagu@example.com",
		},
	}, "tester")
	require.NoError(t, err)
	require.NoError(t, notificationStore.SaveWorkspaceSettings(context.Background(), workspaceSettings))
	svc := New(
		notificationStore,
		nil,
		WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	)

	eventStore, err := fileeventstore.New(t.TempDir())
	require.NoError(t, err)
	eventService := eventstore.New(eventStore)

	monitorConfig := chatbridge.DefaultNotificationMonitorConfig()
	monitorConfig.PollInterval = 10 * time.Millisecond
	monitorConfig.UrgentWindow = 10 * time.Millisecond
	monitorConfig.SeenEvictInterval = time.Hour
	stateFile := filepath.Join(t.TempDir(), "monitor-state.json")
	monitor := chatbridge.NewNotificationMonitor(
		eventService,
		filemonitor.NewStateStore(stateFile),
		filemonitor.NewLease(stateFile, &dirlock.LockOptions{
			StaleThreshold: chatbridge.DefaultNotificationLockStaleThreshold,
			RetryInterval:  chatbridge.DefaultNotificationLockRetryInterval,
		}),
		svc,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		monitorConfig,
	)
	require.NoError(t, monitor.Bootstrap(context.Background()))

	require.NoError(t, eventService.Emit(context.Background(), eventstore.NewDAGRunEvent(
		eventstore.Source{Service: eventstore.SourceServiceScheduler},
		eventstore.TypeDAGRunFailed,
		&ir.DAGRunStatus{
			Name:      "daily-report",
			DAGRunID:  "run-1",
			AttemptID: "attempt-1",
			Status:    ir.Failed,
			Error:     "boom",
		},
		nil,
	)))

	stopMonitor := testutil.StartContextRunner(t, monitor)
	defer stopMonitor()

	// No deadline: delivery passes through the file event store, the monitor's
	// file lease, and SMTP, and a loaded runner can take over a second. A mail
	// that never arrives still fails the test at the test timeout.
	<-smtpServer.delivered
	assert.Equal(t, "dagu@example.com", smtpServer.mailFrom.Load())
	assert.Equal(t, "ops@example.com", smtpServer.rcptTo.Load())
}

func TestService_SendTestReturnsProviderError(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad target", http.StatusBadRequest)
	}))
	defer server.Close()

	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed, eventstore.TypeDAGRunWaiting},
		Targets: []notificationmodel.Target{{
			ID:      "webhook-1",
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{
				URL:                 server.URL,
				AllowInsecureHTTP:   true,
				AllowPrivateNetwork: true,
			},
		}},
	}, "tester")
	require.NoError(t, err)

	svc := New(newMemoryStore(settings), nil, WithDeliveryRetry(DeliveryRetryConfig{MaxAttempts: 1}))
	results, err := svc.SendTest(context.Background(), "daily-report", "webhook-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.False(t, results[0].Delivered)
	assert.Contains(t, results[0].Error, "HTTP 400")
	assert.Contains(t, results[0].Error, "bad target")
}

func TestService_SendTestRejectsSlackURLConfiguredAsGenericWebhook(t *testing.T) {
	t.Parallel()

	settings := &notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []notificationmodel.Target{{
			ID:      "webhook-1",
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{
				URL: "https://hooks.slack.com/services/T000/B000/secret",
			},
		}},
	}

	svc := New(newMemoryStore(settings), nil, WithDeliveryRetry(DeliveryRetryConfig{MaxAttempts: 1}))
	results, err := svc.SendTest(context.Background(), "daily-report", "webhook-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.False(t, results[0].Delivered)
	assert.Contains(t, results[0].Error, "generic webhook")
	assert.Contains(t, results[0].Error, "slack provider")
}

func TestService_SendTestEmailUsesWorkspaceSMTP(t *testing.T) {
	t.Parallel()

	smtpServer := newRecordingSMTPServer(t)
	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []notificationmodel.Target{{
			ID:      "email-1",
			Name:    "Ops Email",
			Type:    notificationmodel.ProviderEmail,
			Enabled: true,
			Email: &notificationmodel.EmailTarget{
				To:            []string{"ops@example.com"},
				SubjectPrefix: "[Ops]",
			},
		}},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore(settings)
	workspace, err := notificationmodel.NormalizeWorkspaceSettings(&notificationmodel.WorkspaceSettings{
		SMTP: &notificationmodel.SMTPConfig{
			Host: smtpServer.host,
			Port: smtpServer.port,
			From: "dagu@example.com",
		},
	}, "tester")
	require.NoError(t, err)
	require.NoError(t, store.SaveWorkspaceSettings(context.Background(), workspace))
	svc := New(store, nil)

	results, err := svc.SendTest(context.Background(), "daily-report", "email-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)
	assert.Equal(t, "dagu@example.com", smtpServer.mailFrom.Load())
	assert.Equal(t, "ops@example.com", smtpServer.rcptTo.Load())
	data, _ := smtpServer.data.Load().(string)
	assert.Contains(t, data, "Subject: [Ops]")
}

func TestService_SendTestEmailUsesCustomSubjectAndBodyTemplates(t *testing.T) {
	t.Parallel()

	smtpServer := newRecordingSMTPServer(t)
	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []notificationmodel.Target{{
			ID:      "email-1",
			Name:    "Ops Email",
			Type:    notificationmodel.ProviderEmail,
			Enabled: true,
			Email: &notificationmodel.EmailTarget{
				To:              []string{"ops@example.com"},
				SubjectTemplate: "{{dag.name}} {{run.status}}",
				BodyTemplate:    "Run {{run.id}} failed: {{run.error}}",
			},
		}},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore(settings)
	workspace, err := notificationmodel.NormalizeWorkspaceSettings(&notificationmodel.WorkspaceSettings{
		SMTP: &notificationmodel.SMTPConfig{
			Host: smtpServer.host,
			Port: smtpServer.port,
			From: "dagu@example.com",
		},
	}, "tester")
	require.NoError(t, err)
	require.NoError(t, store.SaveWorkspaceSettings(context.Background(), workspace))
	svc := New(store, nil)

	results, err := svc.SendTest(context.Background(), "daily-report", "email-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)
	data, _ := smtpServer.data.Load().(string)
	assert.Contains(t, data, "Subject: daily-report failed")
	message, err := mail.ReadMessage(strings.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, "base64", message.Header.Get("Content-Transfer-Encoding"))
	body, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, message.Body))
	require.NoError(t, err)
	assert.Equal(t, "Run notification-test failed: This is a test notification from Dagu.", string(body))
}

func TestService_SendTestWebhookIncludesCustomMessage(t *testing.T) {
	t.Parallel()

	var receivedBody atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			http.Error(w, "failed to read request body", http.StatusInternalServerError)
			return
		}
		receivedBody.Store(string(body))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []notificationmodel.Target{{
			ID:      "webhook-1",
			Name:    "Ops Webhook",
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{
				URL:                 server.URL,
				AllowInsecureHTTP:   true,
				AllowPrivateNetwork: true,
				MessageTemplate:     "DAG {{dag.name}} {{run.status}} in {{run.id}}",
			},
		}},
	}, "tester")
	require.NoError(t, err)
	svc := New(newMemoryStore(settings), nil)

	results, err := svc.SendTest(context.Background(), "daily-report", "webhook-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)
	body, _ := receivedBody.Load().(string)
	assert.Contains(t, body, `"message":"DAG daily-report failed in notification-test"`)
	assert.Contains(t, body, `"events":[`)
}

func TestService_SendTestWebhookUsesBodyTemplate(t *testing.T) {
	t.Parallel()

	var receivedBody atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			http.Error(w, "failed to read request body", http.StatusInternalServerError)
			return
		}
		receivedBody.Store(string(body))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []notificationmodel.Target{{
			ID:      "webhook-1",
			Name:    "Teams Relay",
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{
				URL:                 server.URL,
				AllowInsecureHTTP:   true,
				AllowPrivateNetwork: true,
				MessageTemplate:     "DAG {{dag.name}} {{run.status}}",
				BodyTemplate:        `{"text": "{{message}}", "dag": "{{dag.name}}"}`,
			},
		}},
	}, "tester")
	require.NoError(t, err)
	svc := New(newMemoryStore(settings), nil)

	results, err := svc.SendTest(context.Background(), "daily-report", "webhook-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)
	body, _ := receivedBody.Load().(string)
	assert.JSONEq(t, `{"text": "DAG daily-report failed", "dag": "daily-report"}`, body)
}

func TestService_WebhookBodyTemplateRetryDoesNotResendDeliveredEvents(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var bodies []string
	failedOnce := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			http.Error(w, "failed to read request body", http.StatusInternalServerError)
			return
		}

		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(string(body), "run-2") && !failedOnce {
			failedOnce = true
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		bodies = append(bodies, string(body))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	svc := New(
		newMemoryStore(),
		nil,
		WithDeliveryRetry(DeliveryRetryConfig{MaxAttempts: 3}),
	)
	target := notificationmodel.Target{
		ID:      "webhook-1",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{
			URL:                 server.URL,
			AllowInsecureHTTP:   true,
			AllowPrivateNetwork: true,
			BodyTemplate:        `{"run": "{{run.id}}"}`,
		},
	}

	err := svc.deliverTarget(context.Background(), target, []chatbridge.NotificationEvent{
		notificationEventForRun(t, "run-1"),
		notificationEventForRun(t, "run-2"),
	})
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{`{"run": "run-1"}`, `{"run": "run-2"}`}, bodies)
}

func TestService_WebhookBodyTemplateValidatesBatchBeforeDelivery(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	svc := New(newMemoryStore(), nil, WithDeliveryRetry(DeliveryRetryConfig{MaxAttempts: 1}))
	target := notificationmodel.Target{
		ID:      "webhook-1",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{
			URL:                 server.URL,
			AllowInsecureHTTP:   true,
			AllowPrivateNetwork: true,
			BodyTemplate:        `{"errorCode": {{run.error}}}`,
		},
	}
	validEvent := notificationEventForRun(t, "run-1")
	validEvent.Status.Error = "1"
	invalidEvent := notificationEventForRun(t, "run-2")
	invalidEvent.Status.Error = "not-a-number"

	err := svc.deliverTarget(context.Background(), target, []chatbridge.NotificationEvent{validEvent, invalidEvent})

	require.ErrorContains(t, err, "webhook body template did not render valid JSON")
	assert.Equal(t, int32(0), requests.Load())
}

func notificationEventForRun(t *testing.T, dagRunID string) chatbridge.NotificationEvent {
	t.Helper()
	return chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Name:     "daily-report",
			DAGRunID: dagRunID,
			Status:   ir.Failed,
		},
	}
}

func TestRenderWebhookBodyTemplateEscapesValues(t *testing.T) {
	t.Parallel()

	event := chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Name:     "daily-report",
			DAGRunID: "run-1",
			Status:   ir.Failed,
			Error:    "exit status 1: \"boom\"\nsecond line",
		},
	}

	body := renderWebhookBodyTemplate(`{"text": "{{run.error}}"}`, event, "", runLinks{})

	require.True(t, json.Valid([]byte(body)), "rendered body must be valid JSON: %s", body)
	var decoded struct {
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &decoded))
	assert.Equal(t, "exit status 1: \"boom\"\nsecond line", decoded.Text)
}

func TestService_TeamsThrottledResponseIsRetried(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	svc := New(
		newMemoryStore(),
		nil,
		WithDeliveryRetry(DeliveryRetryConfig{MaxAttempts: 2}),
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if attempts.Add(1) == 1 {
				// Teams reports throttling in the body of a 200 response.
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body: io.NopCloser(strings.NewReader(
						"Microsoft Teams endpoint returned HTTP error 429",
					)),
					Request: req,
				}, nil
			}
			return acceptedResponse(req), nil
		})}),
	)
	target := notificationmodel.Target{
		ID:      "teams-1",
		Type:    notificationmodel.ProviderTeams,
		Enabled: true,
		Teams: &notificationmodel.TeamsTarget{
			WebhookURL: "https://93.184.216.34/workflows/trigger",
		},
	}

	err := svc.deliverTarget(context.Background(), target, []chatbridge.NotificationEvent{
		notificationEventForRun(t, "run-1"),
	})
	require.NoError(t, err)
	assert.Equal(t, int32(2), attempts.Load())
}

func TestService_SendTestTeamsPostsMessageCard(t *testing.T) {
	t.Parallel()

	var receivedBody atomic.Value
	svc := New(
		newMemoryStore(mustNormalizeSettings(t, &notificationmodel.Settings{
			DAGName: "daily-report",
			Enabled: true,
			Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
			Targets: []notificationmodel.Target{{
				ID:      "teams-1",
				Name:    "Ops Teams",
				Type:    notificationmodel.ProviderTeams,
				Enabled: true,
				Teams: &notificationmodel.TeamsTarget{
					WebhookURL:      "https://93.184.216.34/workflows/trigger",
					MessageTemplate: "DAG {{dag.name}} {{run.status}}\n{{run.url}}",
				},
			}},
		})),
		nil,
		WithPublicURL("https://dagu.example.com"),
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			receivedBody.Store(string(body))
			return acceptedResponse(req), nil
		})}),
	)

	results, err := svc.SendTest(context.Background(), "daily-report", "teams-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)

	body, _ := receivedBody.Load().(string)
	var payload struct {
		Type    string `json:"@type"`
		Context string `json:"@context"`
		Summary string `json:"summary"`
		Title   string `json:"title"`
		Text    string `json:"text"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	assert.Equal(t, "MessageCard", payload.Type)
	assert.Equal(t, "http://schema.org/extensions", payload.Context)
	assert.Equal(t, "daily-report failed", payload.Summary)
	assert.Equal(t, "daily-report failed", payload.Title)
	assert.Equal(t,
		"DAG daily-report failed\nhttps://dagu.example.com/dag-runs/daily-report/notification-test",
		payload.Text,
	)
}

func TestTeamsPayloadForEventsSummarizesBatch(t *testing.T) {
	t.Parallel()

	payload := teamsPayloadForEvents("", []chatbridge.NotificationEvent{
		notificationEventForRun(t, "run-1"),
		notificationEventForRun(t, "run-2"),
	}, runLinks{})

	assert.Equal(t, "daily-report: 2 notifications", payload["summary"])
	assert.Equal(t, "daily-report: 2 notifications", payload["title"])
}

func TestMarshalTeamsPayloadFitsLimit(t *testing.T) {
	t.Parallel()

	short := map[string]any{"title": "daily-report failed", "text": "fetch: exit status 1"}
	want, err := json.Marshal(short)
	require.NoError(t, err)
	got, err := marshalTeamsPayload(short)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	// "é" is two UTF-8 bytes. The leading "a" makes the byte cut land inside
	// a rune, so the cut must move back to a rune boundary and leave room for
	// the ellipsis.
	long := map[string]any{"title": "daily-report failed", "text": "a" + strings.Repeat("é", teamsMaxPayloadBytes)}
	body, err := marshalTeamsPayload(long)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(body), teamsMaxPayloadBytes)
	var decoded struct {
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal(body, &decoded))
	// JSON encoding replaces a split rune with U+FFFD.
	assert.NotContains(t, decoded.Text, string(utf8.RuneError))
	assert.True(t, strings.HasSuffix(decoded.Text, "…"))
}

// Run links name the run's namespace only while namespaces are on, so links
// stay as they were while namespaces are off.
func TestService_SendTestWebhookIncludesRunLinks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		opts     []Option
		wantPath string
	}{
		{
			name:     "NamespacesOff",
			opts:     []Option{WithNamespace("ops team")},
			wantPath: "/dag-runs/daily-report/notification-test",
		},
		{
			name:     "NamespacesOnWithoutNamespace",
			opts:     []Option{WithNamespacesEnabled(true)},
			wantPath: "/dag-runs/daily-report/notification-test",
		},
		{
			name:     "NamespacesOn",
			opts:     []Option{WithNamespacesEnabled(true), WithNamespace("ops team")},
			wantPath: "/dag-runs/daily-report/notification-test?namespace=ops+team",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var receivedBody atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read request body: %v", err)
					http.Error(w, "failed to read request body", http.StatusInternalServerError)
					return
				}
				receivedBody.Store(string(body))
				w.WriteHeader(http.StatusAccepted)
			}))
			defer server.Close()

			settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
				DAGName: "daily-report",
				Enabled: true,
				Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
				Targets: []notificationmodel.Target{{
					ID:      "webhook-1",
					Name:    "Ops Webhook",
					Type:    notificationmodel.ProviderWebhook,
					Enabled: true,
					Webhook: &notificationmodel.WebhookTarget{
						URL:                 server.URL,
						AllowInsecureHTTP:   true,
						AllowPrivateNetwork: true,
					},
				}},
			}, "tester")
			require.NoError(t, err)
			svc := New(
				newMemoryStore(settings),
				nil,
				append([]Option{WithPublicURL("https://dagu.example.com/workflows/")}, tt.opts...)...,
			)

			results, err := svc.SendTest(context.Background(), "daily-report", "webhook-1", eventstore.TypeDAGRunFailed)
			require.NoError(t, err)
			require.Len(t, results, 1)
			assert.True(t, results[0].Delivered)
			body, _ := receivedBody.Load().(string)
			assert.Contains(t, body, `"runPath":"`+tt.wantPath+`"`)
			assert.Contains(t, body, `"runUrl":"https://dagu.example.com/workflows`+tt.wantPath+`"`)
			assert.Contains(t, body, `Run: https://dagu.example.com/workflows`+tt.wantPath+`\n`)
		})
	}
}

func TestService_SendTestSlackUsesCustomMessageTemplate(t *testing.T) {
	t.Parallel()

	var receivedBody atomic.Value
	svc := New(
		newMemoryStore(mustNormalizeSettings(t, &notificationmodel.Settings{
			DAGName: "daily-report",
			Enabled: true,
			Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
			Targets: []notificationmodel.Target{{
				ID:      "slack-1",
				Name:    "Ops Slack",
				Type:    notificationmodel.ProviderSlack,
				Enabled: true,
				Slack: &notificationmodel.SlackTarget{
					WebhookURL:      "https://93.184.216.34/slack",
					MessageTemplate: "DAG {{dag.name}} {{run.status}}: {{run.error}}",
				},
			}},
		})),
		nil,
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			receivedBody.Store(string(body))
			return acceptedResponse(req), nil
		})}),
	)

	results, err := svc.SendTest(context.Background(), "daily-report", "slack-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)
	body, _ := receivedBody.Load().(string)
	assert.Contains(t, body, `"text":"DAG daily-report failed: This is a test notification from Dagu."`)
}

func TestService_SendTestSlackDefaultMessageIncludesRunLink(t *testing.T) {
	t.Parallel()

	var receivedBody atomic.Value
	svc := New(
		newMemoryStore(mustNormalizeSettings(t, &notificationmodel.Settings{
			DAGName: "daily-report",
			Enabled: true,
			Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
			Targets: []notificationmodel.Target{{
				ID:      "slack-1",
				Name:    "Ops Slack",
				Type:    notificationmodel.ProviderSlack,
				Enabled: true,
				Slack: &notificationmodel.SlackTarget{
					WebhookURL: "https://93.184.216.34/slack",
				},
			}},
		})),
		nil,
		WithPublicURL("https://dagu.example.com/workflows"),
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			receivedBody.Store(string(body))
			return acceptedResponse(req), nil
		})}),
	)

	results, err := svc.SendTest(context.Background(), "daily-report", "slack-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)
	body, _ := receivedBody.Load().(string)
	assert.Contains(t, body, `Run: https://dagu.example.com/workflows/dag-runs/daily-report/notification-test`)
}

func TestService_SendTestSlackTemplateRunLinkIsEmptyWithoutPublicURL(t *testing.T) {
	t.Parallel()

	var receivedBody atomic.Value
	svc := New(
		newMemoryStore(mustNormalizeSettings(t, &notificationmodel.Settings{
			DAGName: "daily-report",
			Enabled: true,
			Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
			Targets: []notificationmodel.Target{{
				ID:      "slack-1",
				Name:    "Ops Slack",
				Type:    notificationmodel.ProviderSlack,
				Enabled: true,
				Slack: &notificationmodel.SlackTarget{
					WebhookURL:      "https://93.184.216.34/slack",
					MessageTemplate: "DAG {{dag.name}} {{run.status}}\n{{run.link}}",
				},
			}},
		})),
		nil,
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			receivedBody.Store(string(body))
			return acceptedResponse(req), nil
		})}),
	)

	results, err := svc.SendTest(context.Background(), "daily-report", "slack-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)
	body, _ := receivedBody.Load().(string)
	assert.Contains(t, body, `"text":"DAG daily-report failed"`)
	assert.NotContains(t, body, "Run:")
	assert.NotContains(t, body, "localhost")
}

func TestNotificationTemplateRunPathSupportsSubDAGRun(t *testing.T) {
	t.Parallel()

	event := chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Root:     ir.NewDAGRunRef("root dag", "root run"),
			Parent:   ir.NewDAGRunRef("root dag", "root run"),
			Name:     "child dag",
			DAGRunID: "child run",
			Status:   ir.Failed,
		},
		ObservedAt: time.Now().UTC(),
	}

	rendered := renderNotificationTemplate(
		"{{run.path}}\n{{run.url}}\n{{run.link}}",
		event,
		runLinks{publicURL: "https://dagu.example.com/workflows/"},
	)

	assert.Contains(t, rendered, "/dag-runs/root%20dag/root%20run?")
	assert.Contains(t, rendered, "dagRunId=root+run")
	assert.Contains(t, rendered, "dagRunName=root+dag")
	assert.Contains(t, rendered, "subDAGRunId=child+run")
	assert.Contains(t, rendered, "https://dagu.example.com/workflows/dag-runs/root%20dag/root%20run?")
	assert.Contains(t, rendered, "Run: https://dagu.example.com/workflows/dag-runs/root%20dag/root%20run?")
	assert.NotContains(t, rendered, "namespace=")

	rendered = renderNotificationTemplate("{{run.path}}", event, runLinks{namespace: "ops"})
	assert.Equal(t, "/dag-runs/root%20dag/root%20run?dagRunId=root+run&dagRunName=root+dag&subDAGRunId=child+run&namespace=ops", rendered)
}

// A step failure leaves the run-level error empty; every error output must
// fall back to the failed step's error instead of rendering blank.
func TestNotificationRunErrorFromFailedStep(t *testing.T) {
	t.Parallel()

	event := chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Name:     "daily-report",
			DAGRunID: "run-1",
			Status:   ir.Failed,
			Nodes: []*ir.Node{{
				Step:   ir.Step{Name: "fetch"},
				Status: ir.NodeFailed,
				Error:  "exit status 11\nrecent stderr (tail):\n\x1b[31mfatal: no such file\x1b[0m",
			}},
		},
	}
	const wantError = "fetch: exit status 11\nrecent stderr (tail):\nfatal: no such file"

	rendered := renderNotificationTemplate(
		"Error: {{run.error}}\n{{error}}\nFailed steps: {{run.failed_steps}}",
		event,
		runLinks{},
	)
	assert.Equal(t, "Error: "+wantError+"\n"+wantError+"\nFailed steps: fetch", rendered)

	assert.Contains(t, bodyForEvents([]chatbridge.NotificationEvent{event}, runLinks{}), "Error: "+wantError+"\n")

	payload := webhookPayloadForEvents([]chatbridge.NotificationEvent{event}, runLinks{})
	items, ok := payload["events"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, items, 1)
	assert.Equal(t, wantError, items[0]["error"])
}

// Step errors carry stderr, which email reads as HTML and Slack reads as
// mentions and links. Token values must show as written, while markup in the
// template itself is kept.
func TestMarkupMessagesEscapeTokenValues(t *testing.T) {
	t.Parallel()

	event := notificationEventForRun(t, "run-1")
	event.Status.Nodes = []*ir.Node{{
		Step:   ir.Step{Name: "fetch"},
		Status: ir.NodeFailed,
		Error:  "in <module> & <!channel>",
	}}
	events := []chatbridge.NotificationEvent{event}
	const escapedError = "fetch: in &lt;module&gt; &amp; &lt;!channel&gt;"

	tests := []struct {
		name     string
		render   func(template string, events []chatbridge.NotificationEvent, links runLinks) string
		template string
		want     string
	}{
		{name: "EmailTemplate", render: emailBodyForEvents, template: "<b>{{dag.name}}</b> {{run.error}}", want: "<b>daily-report</b> " + escapedError},
		{name: "EmailDefaultBody", render: emailBodyForEvents, want: "Error: " + escapedError + "\n"},
		{name: "SlackTemplate", render: slackTextForEvents, template: "<!here> {{run.error}}", want: "<!here> " + escapedError},
		{name: "SlackDefaultBody", render: slackTextForEvents, want: "Error: " + escapedError + "\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Contains(t, tt.render(tt.template, events, runLinks{}), tt.want)
		})
	}
}

func TestTruncateTelegramText(t *testing.T) {
	t.Parallel()

	atLimit := strings.Repeat("a", telegramMaxMessageLength)
	assert.Equal(t, "short", truncateTelegramText("short"))
	assert.Equal(t, atLimit, truncateTelegramText(atLimit))
	assert.Equal(t,
		strings.Repeat("a", telegramMaxMessageLength-1)+"…",
		truncateTelegramText(atLimit+"b"),
	)

	// An emoji is two UTF-16 units; the cut must not split it.
	emoji := strings.Repeat("a", telegramMaxMessageLength-2) + "😀b"
	got := truncateTelegramText(emoji)
	assert.Equal(t, strings.Repeat("a", telegramMaxMessageLength-2)+"…", got)
	assert.LessOrEqual(t, len(utf16.Encode([]rune(got))), telegramMaxMessageLength)
}

func TestNotificationTemplateIncludesStepStatusLists(t *testing.T) {
	t.Parallel()

	event := chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Name:     "daily-report",
			DAGRunID: "run-1",
			Status:   ir.Failed,
			Nodes: []*ir.Node{
				{Step: ir.Step{Name: "fetch"}, Status: ir.NodeFailed},
				{Step: ir.Step{Name: "publish"}, Status: ir.NodePartiallySucceeded},
				{Step: ir.Step{Name: "cleanup"}, Status: ir.NodeAborted},
				{Step: ir.Step{Name: "prepare"}, Status: ir.NodeSucceeded},
				{
					Step:   ir.Step{Name: "process"},
					Status: ir.NodeFailed,
					StatusDetails: []ir.NodeStatusDetail{
						{Label: "customer-a", Status: ir.NodeFailed},
						{Label: "customer-b", Status: ir.NodeSucceeded},
					},
				},
				{
					Step:   ir.Step{Name: "children"},
					Status: ir.NodePartiallySucceeded,
					StatusDetails: []ir.NodeStatusDetail{
						{Label: "child-a", Status: ir.NodePartiallySucceeded},
						{Label: "child-b", Status: ir.NodeAborted},
					},
				},
			},
		},
	}

	rendered := renderNotificationTemplate(
		"Failed: {{run.failed_steps}}\nPartial: {{run.partially_succeeded_steps}}\nAborted: {{run.aborted_steps}}\nSucceeded: {{run.succeeded_steps}}",
		event,
		runLinks{},
	)

	assert.Equal(t, strings.Join([]string{
		"Failed: fetch, process[customer-a]",
		"Partial: publish, children[child-a]",
		"Aborted: cleanup, children[child-b]",
		"Succeeded: prepare, process[customer-b]",
	}, "\n"), rendered)

	emptyEvent := chatbridge.NotificationEvent{Status: &ir.DAGRunStatus{
		Nodes: []*ir.Node{{Step: ir.Step{Name: "fetch"}, Status: ir.NodeFailed}},
	}}
	assert.Empty(t, renderNotificationTemplate("{{run.succeeded_steps}}", emptyEvent, runLinks{}))
}

func TestService_SendTestTelegramUsesCustomMessageTemplate(t *testing.T) {
	t.Parallel()

	var receivedBody atomic.Value
	svc := New(
		newMemoryStore(mustNormalizeSettings(t, &notificationmodel.Settings{
			DAGName: "daily-report",
			Enabled: true,
			Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
			Targets: []notificationmodel.Target{{
				ID:      "telegram-1",
				Name:    "Ops Telegram",
				Type:    notificationmodel.ProviderTelegram,
				Enabled: true,
				Telegram: &notificationmodel.TelegramTarget{
					BotToken:        "telegram-token",
					ChatID:          "12345",
					TopicID:         "67890",
					MessageTemplate: "DAG {{dag.name}} {{run.status}}",
				},
			}},
		})),
		nil,
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			receivedBody.Store(string(body))
			return acceptedResponse(req), nil
		})}),
	)

	results, err := svc.SendTest(context.Background(), "daily-report", "telegram-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.True(t, results[0].Delivered)
	body, _ := receivedBody.Load().(string)
	assert.Contains(t, body, `"chat_id":"12345"`)
	assert.Contains(t, body, `"message_thread_id":67890`)
	assert.Contains(t, body, `"text":"DAG daily-report failed"`)
}

// A hidden test error of a DAG's own target keeps only the parts of the cause
// that hold no secret: Telegram puts its bot token in the request path, and a
// failed response can echo it in the body. A target without a name is named
// by its ID. While namespaces are on, no part of the cause is kept.
func TestService_SendTestHideChannelErrors(t *testing.T) {
	t.Parallel()

	const token = "123456:telegram-secret-token"
	// Normalize rewrites a target's provider config in place, so each
	// parallel subtest builds its own.
	telegram := func() notificationmodel.Target {
		return notificationmodel.Target{
			ID:       "telegram-1",
			Name:     "Ops Telegram",
			Type:     notificationmodel.ProviderTelegram,
			Enabled:  true,
			Telegram: &notificationmodel.TelegramTarget{BotToken: token, ChatID: "12345"},
		}
	}
	// The address is public, so the template fails before any request.
	badTemplate := func() notificationmodel.Target {
		return notificationmodel.Target{
			ID:      "hook-1",
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{URL: "https://93.184.216.34/hook", BodyTemplate: "not json"},
		}
	}
	refused := func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	}
	tests := []struct {
		name         string
		target       notificationmodel.Target
		namespacesOn bool
		respond      func(*http.Request) (*http.Response, error)
		want         string
	}{
		{
			name:    "RequestFailed",
			target:  telegram(),
			respond: refused,
			want:    `delivery to telegram target "Ops Telegram" failed: Post "http...sage": connection refused; see the server log`,
		},
		{
			name:   "HTTPStatus",
			target: telegram(),
			respond: func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusUnauthorized,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("bad token " + token)),
					Request:    req,
				}, nil
			},
			want: `delivery to telegram target "Ops Telegram" failed: notification endpoint returned HTTP 401; see the server log`,
		},
		{
			name:    "BodyTemplate",
			target:  badTemplate(),
			respond: refused,
			want:    `delivery to webhook target "hook-1" failed: webhook body template did not render valid JSON; see the server log`,
		},
		{
			name:         "NamespacesOn",
			target:       badTemplate(),
			namespacesOn: true,
			respond:      refused,
			want:         `delivery to webhook target "hook-1" failed; see the server log`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Normalize writes into the target's provider config, which
			// the cases share, so each case normalizes its own copy.
			target := tt.target
			if target.Webhook != nil {
				webhook := *target.Webhook
				target.Webhook = &webhook
			}
			if target.Telegram != nil {
				telegram := *target.Telegram
				target.Telegram = &telegram
			}
			svc := New(
				newMemoryStore(mustNormalizeSettings(t, &notificationmodel.Settings{
					DAGName: "daily-report",
					Enabled: true,
					Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
					Targets: []notificationmodel.Target{target},
				})),
				nil,
				WithNamespacesEnabled(tt.namespacesOn),
				WithDeliveryRetry(DeliveryRetryConfig{MaxAttempts: 1}),
				WithHTTPClient(&http.Client{Transport: roundTripFunc(tt.respond)}),
			)

			results, err := svc.SendTest(context.Background(), "daily-report", "", eventstore.TypeDAGRunFailed, HideChannelErrors())
			require.NoError(t, err)
			require.Len(t, results, 1)
			assert.False(t, results[0].Delivered)
			assert.Equal(t, tt.want, results[0].Error)
			assert.NotContains(t, results[0].Error, token)
		})
	}
}

// An SMTP reply keeps only its code, since its text can echo the AUTH
// payload. A failed DNS lookup of a webhook host keeps the host, as a failed
// request does.
func TestSafeDeliveryCause(t *testing.T) {
	t.Parallel()

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	reply := fmt.Errorf("authentication failed: %w", &textproto.Error{Code: 535, Msg: "bad credentials AHVzZXIAcGFzcw=="})
	assert.Equal(t, "SMTP server replied 535", safeDeliveryCause(reply))
	lookup := validateOutboundURL(canceled, "https://hooks.example.com/T000/secret", false, false)
	assert.True(t, strings.HasPrefix(safeDeliveryCause(lookup), "resolve webhook host: lookup hooks.example.com"), safeDeliveryCause(lookup))
	assert.Empty(t, safeDeliveryCause(errors.New("dial tcp smtp.example.com:587: i/o timeout")))
}

func TestService_SendTestEmailRequiresWorkspaceSMTP(t *testing.T) {
	t.Parallel()

	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []notificationmodel.Target{{
			ID:      "email-1",
			Type:    notificationmodel.ProviderEmail,
			Enabled: true,
			Email:   &notificationmodel.EmailTarget{To: []string{"ops@example.com"}},
		}},
	}, "tester")
	require.NoError(t, err)
	svc := New(newMemoryStore(settings), nil)

	results, err := svc.SendTest(context.Background(), "daily-report", "email-1", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.False(t, results[0].Delivered)
	assert.Contains(t, results[0].Error, "SMTP is not configured for notification email")
}

func TestService_SendTestUsesEffectiveGlobalRouteWithoutDAGSettings(t *testing.T) {
	t.Parallel()

	var receivedBody atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			http.Error(w, "failed to read request body", http.StatusInternalServerError)
			return
		}
		receivedBody.Store(string(body))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "channel-1",
		Name:    "Global Ops",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{
			URL:                 server.URL,
			AllowInsecureHTTP:   true,
			AllowPrivateNetwork: true,
		},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore()
	require.NoError(t, store.SaveChannel(context.Background(), channel))
	svc := New(store, nil)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeGlobal,
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "global-route",
			ChannelID: "channel-1",
			Enabled:   true,
			Events:    []eventstore.EventType{eventstore.TypeDAGRunFailed},
		}},
	}, "tester")
	require.NoError(t, err)

	results, err := svc.SendTest(context.Background(), "daily-report", "", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "global-route", results[0].TargetID)
	assert.Equal(t, "Global Ops", results[0].TargetName)
	assert.True(t, results[0].Delivered)
	body, _ := receivedBody.Load().(string)
	assert.Contains(t, body, `"dagName":"daily-report"`)
}

func TestService_SendTestUsesEffectiveWorkspaceRouteFromDAGLabels(t *testing.T) {
	t.Parallel()

	var globalRequests atomic.Int32
	var workspaceRequests atomic.Int32
	httpClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Hostname() {
		case "global.example.com":
			globalRequests.Add(1)
		case "workspace.example.com":
			workspaceRequests.Add(1)
		default:
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		}
		return acceptedResponse(req), nil
	})}

	store := newMemoryStore()
	for _, channel := range []*notificationmodel.Channel{
		{
			ID:      "global-channel",
			Name:    "Global Ops",
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{
				URL:                 "https://global.example.com/webhook",
				AllowInsecureHTTP:   true,
				AllowPrivateNetwork: true,
			},
		},
		{
			ID:      "workspace-channel",
			Name:    "Workspace Ops",
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{
				URL:                 "https://workspace.example.com/webhook",
				AllowInsecureHTTP:   true,
				AllowPrivateNetwork: true,
			},
		},
	} {
		normalized, err := notificationmodel.NormalizeChannel(channel, "tester")
		require.NoError(t, err)
		require.NoError(t, store.SaveChannel(context.Background(), normalized))
	}
	dagRepository := persis.NewDAGRepository(testDAGDefinitionStore{
		definition: persis.DAGDefinition{
			ID: "daily-report",
			Source: []byte(`
name: daily-report
labels:
  - workspace=ops
steps: []
`),
		},
	}, persis.DAGRepositoryOptions{})
	svc := New(store, dagRepository, WithHTTPClient(httpClient))
	_, err := svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeGlobal,
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "global-route",
			ChannelID: "global-channel",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeWorkspace,
		Workspace:     "ops",
		Enabled:       true,
		InheritGlobal: false,
		Routes: []notificationmodel.Route{{
			ID:        "workspace-route",
			ChannelID: "workspace-channel",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)

	results, err := svc.SendTest(context.Background(), "daily-report-file", "", eventstore.TypeDAGRunFailed)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "workspace-route", results[0].TargetID)
	assert.Equal(t, "Workspace Ops", results[0].TargetName)
	assert.True(t, results[0].Delivered)
	assert.Equal(t, int32(0), globalRequests.Load())
	assert.Equal(t, int32(1), workspaceRequests.Load())
}

func TestService_SaveWorkspaceSettingsPreservesCreatedAtAndPassword(t *testing.T) {
	t.Parallel()

	svc := New(newMemoryStore(), nil)
	first, err := svc.SaveWorkspaceSettings(context.Background(), &notificationmodel.WorkspaceSettings{
		SMTP: &notificationmodel.SMTPConfig{
			Host:     "smtp.example.com",
			Port:     "587",
			Username: "smtp-user",
			Password: "smtp-secret",
			From:     "dagu@example.com",
		},
	}, "creator")
	require.NoError(t, err)

	time.Sleep(2 * time.Millisecond)

	updated, err := svc.SaveWorkspaceSettings(context.Background(), &notificationmodel.WorkspaceSettings{
		SMTP: &notificationmodel.SMTPConfig{
			Host:     "smtp.example.com",
			Port:     "587",
			Username: "smtp-user",
			From:     "alerts@example.com",
		},
	}, "updater")
	require.NoError(t, err)

	assert.Equal(t, first.CreatedAt, updated.CreatedAt)
	assert.True(t, updated.UpdatedAt.After(first.UpdatedAt))
	require.NotNil(t, updated.SMTP)
	assert.Equal(t, "smtp-secret", updated.SMTP.Password)
	assert.Equal(t, "updater", updated.UpdatedBy)
}

func TestService_WorkspaceInheritUsesGlobalRoutesOnly(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	globalChannel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "global-channel",
		Name:    "Global Ops",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/global"},
	}, "tester")
	require.NoError(t, err)
	workspaceChannel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "ops-channel",
		Name:    "Ops",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/ops"},
	}, "tester")
	require.NoError(t, err)
	require.NoError(t, store.SaveChannel(context.Background(), globalChannel))
	require.NoError(t, store.SaveChannel(context.Background(), workspaceChannel))

	svc := New(store, nil)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeGlobal,
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "global-route",
			ChannelID: "global-channel",
			Enabled:   true,
			Events:    []eventstore.EventType{eventstore.TypeDAGRunFailed},
		}},
	}, "tester")
	require.NoError(t, err)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeWorkspace,
		Workspace:     "ops",
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "workspace-route",
			ChannelID: "ops-channel",
			Enabled:   true,
			Events:    []eventstore.EventType{eventstore.TypeDAGRunFailed},
		}},
	}, "tester")
	require.NoError(t, err)

	destinations := svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Name:   "daily-report",
			Status: ir.Failed,
			Labels: []string{"workspace=ops"},
		},
	})
	assert.ElementsMatch(t, []string{
		routeDestinationID(notificationmodel.RouteScopeGlobal, "", "global-route"),
	}, destinations)

	defaultDestinations := svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type:   eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{Name: "daily-report", Status: ir.Failed},
	})
	assert.ElementsMatch(t, []string{
		routeDestinationID(notificationmodel.RouteScopeGlobal, "", "global-route"),
	}, defaultDestinations)
	assert.Empty(t, svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type:   eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{Name: "daily-report", Status: ir.Failed, BackfillID: "bf123456"},
	}), "a backfill run sends no notice of its own")

	invalidWorkspace := svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Name:   "daily-report",
			Status: ir.Failed,
			Labels: []string{"workspace=ops", "workspace=engineering"},
		},
	})
	assert.Empty(t, invalidWorkspace)

	assert.Empty(t, svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type:   eventstore.TypeDAGRunSucceeded,
		Status: &ir.DAGRunStatus{Name: "daily-report", Status: ir.Succeeded, Labels: []string{"workspace=ops"}},
	}))
}

func TestService_WorkspaceConfiguredRoutesOverrideGlobalRoutes(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	for _, channelID := range []string{"global-channel", "ops-channel"} {
		channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
			ID:      channelID,
			Name:    channelID,
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/" + channelID},
		}, "tester")
		require.NoError(t, err)
		require.NoError(t, store.SaveChannel(context.Background(), channel))
	}

	svc := New(store, nil)
	_, err := svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeGlobal,
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "global-route",
			ChannelID: "global-channel",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeWorkspace,
		Workspace:     "ops",
		Enabled:       true,
		InheritGlobal: false,
		Routes: []notificationmodel.Route{{
			ID:        "workspace-route",
			ChannelID: "ops-channel",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)

	destinations := svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Name:   "daily-report",
			Status: ir.Failed,
			Labels: []string{"workspace=ops"},
		},
	})
	assert.ElementsMatch(t, []string{
		routeDestinationID(notificationmodel.RouteScopeWorkspace, "ops", "workspace-route"),
	}, destinations)
}

// While namespaces are on, a run's routes are its namespace's: the route set of
// the workspace its DAG's label names, which overrides them while namespaces
// are off, neither chooses nor stops a delivery.
func TestService_NamespacesIgnoreWorkspaceRoutes(t *testing.T) {
	t.Parallel()

	var requestCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	store := newMemoryStore()
	for _, channelID := range []string{"namespace-channel", "ops-channel"} {
		channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
			ID:      channelID,
			Name:    channelID,
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{URL: server.URL, AllowInsecureHTTP: true, AllowPrivateNetwork: true},
		}, "tester")
		require.NoError(t, err)
		require.NoError(t, store.SaveChannel(context.Background(), channel))
	}
	for _, routeSet := range []*notificationmodel.RouteSet{
		{Scope: notificationmodel.RouteScopeGlobal, Enabled: true, InheritGlobal: true,
			Routes: []notificationmodel.Route{{ID: "namespace-route", ChannelID: "namespace-channel", Enabled: true}}},
		{Scope: notificationmodel.RouteScopeWorkspace, Workspace: "ops", Enabled: true, InheritGlobal: false,
			Routes: []notificationmodel.Route{{ID: "ops-route", ChannelID: "ops-channel", Enabled: true}}},
	} {
		_, err := New(store, nil).SaveRouteSet(context.Background(), routeSet, "tester")
		require.NoError(t, err)
	}
	event := chatbridge.NotificationEvent{
		Type:       eventstore.TypeDAGRunFailed,
		Status:     &ir.DAGRunStatus{Name: "daily-report", Status: ir.Failed, Labels: []string{"workspace=ops"}},
		ObservedAt: time.Now().UTC(),
	}
	namespaceRoute := routeDestinationID(notificationmodel.RouteScopeGlobal, "", "namespace-route")
	opsRoute := routeDestinationID(notificationmodel.RouteScopeWorkspace, "ops", "ops-route")

	for namespacesOn, want := range map[bool]string{true: namespaceRoute, false: opsRoute} {
		svc := New(store, nil, WithNamespacesEnabled(namespacesOn))
		assert.Equal(t, []string{want}, svc.NotificationDestinationsForEvent(event), "namespaces on: %t", namespacesOn)
	}

	// A malformed workspace label is an ordinary label while namespaces are
	// on, and stops every delivery while they are off.
	malformed := event
	malformed.Status = &ir.DAGRunStatus{Name: "daily-report", Status: ir.Failed, Labels: []string{"workspace=ops", "workspace=engineering"}}
	assert.Equal(t, []string{namespaceRoute}, New(store, nil, WithNamespacesEnabled(true)).NotificationDestinationsForEvent(malformed))
	assert.Empty(t, New(store, nil).NotificationDestinationsForEvent(malformed))

	for i, sent := range []chatbridge.NotificationEvent{event, malformed} {
		batch := chatbridge.NotificationBatch{Events: []chatbridge.NotificationEvent{sent}}
		require.True(t, New(store, nil, WithNamespacesEnabled(true)).FlushNotificationBatch(context.Background(), namespaceRoute, batch, false))
		assert.Equal(t, int32(i+1), requestCount.Load())
	}
}

func TestService_ConfiguredWorkspaceWithoutRoutesSuppressesGlobalRoutes(t *testing.T) {
	t.Parallel()

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "global-channel",
		Name:    "Global Ops",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/global"},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore()
	require.NoError(t, store.SaveChannel(context.Background(), channel))
	svc := New(store, nil)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeGlobal,
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "global-route",
			ChannelID: "global-channel",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeWorkspace,
		Workspace:     "ops",
		Enabled:       true,
		InheritGlobal: false,
		Routes:        []notificationmodel.Route{},
	}, "tester")
	require.NoError(t, err)

	destinations := svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Name:   "daily-report",
			Status: ir.Failed,
			Labels: []string{"workspace=ops"},
		},
	})
	assert.Empty(t, destinations)
}

func TestService_DAGSettingsOverrideGlobalAndWorkspaceRoutes(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	for _, channelID := range []string{"global-channel", "workspace-channel", "dag-channel"} {
		channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
			ID:      channelID,
			Name:    channelID,
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/" + channelID},
		}, "tester")
		require.NoError(t, err)
		require.NoError(t, store.SaveChannel(context.Background(), channel))
	}
	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report-file",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Subscriptions: []notificationmodel.Subscription{{
			ID:        "dag-route",
			ChannelID: "dag-channel",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	require.NoError(t, store.Save(context.Background(), settings))
	svc := New(store, nil)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeGlobal,
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "global-route",
			ChannelID: "global-channel",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeWorkspace,
		Workspace:     "ops",
		Enabled:       true,
		InheritGlobal: false,
		Routes: []notificationmodel.Route{{
			ID:        "workspace-route",
			ChannelID: "workspace-channel",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)

	destinations := svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type:    eventstore.TypeDAGRunFailed,
		DAGFile: "daily-report-file",
		Status: &ir.DAGRunStatus{
			Name:   "daily-report",
			Status: ir.Failed,
			Labels: []string{"workspace=ops"},
		},
	})
	assert.ElementsMatch(t, []string{
		channelDestinationID("daily-report-file", "dag-route"),
	}, destinations)
}

func TestService_DisabledDAGSettingsSuppressInheritedRoutes(t *testing.T) {
	t.Parallel()

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "global-channel",
		Name:    "Global Ops",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/global"},
	}, "tester")
	require.NoError(t, err)
	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: false,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore(settings)
	require.NoError(t, store.SaveChannel(context.Background(), channel))
	svc := New(store, nil)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeGlobal,
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "global-route",
			ChannelID: "global-channel",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)

	destinations := svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type:   eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{Name: "daily-report", Status: ir.Failed},
	})
	assert.Empty(t, destinations)
}

func TestService_GlobalRouteFlushSkipsWorkspaceWithDisabledInheritance(t *testing.T) {
	t.Parallel()

	var requestCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "channel-1",
		Name:    "Ops",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{
			URL:                 server.URL,
			AllowInsecureHTTP:   true,
			AllowPrivateNetwork: true,
		},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore()
	require.NoError(t, store.SaveChannel(context.Background(), channel))
	svc := New(store, nil)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeGlobal,
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "global-route",
			ChannelID: "channel-1",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeWorkspace,
		Workspace:     "ops",
		Enabled:       true,
		InheritGlobal: false,
	}, "tester")
	require.NoError(t, err)

	delivered := svc.FlushNotificationBatch(
		context.Background(),
		routeDestinationID(notificationmodel.RouteScopeGlobal, "", "global-route"),
		chatbridge.NotificationBatch{Events: []chatbridge.NotificationEvent{{
			Type: eventstore.TypeDAGRunFailed,
			Status: &ir.DAGRunStatus{
				Name:   "daily-report",
				Status: ir.Failed,
				Labels: []string{"workspace=ops"},
			},
			ObservedAt: time.Now().UTC(),
		}}},
		false,
	)
	assert.True(t, delivered)
	assert.Equal(t, int32(0), requestCount.Load())
}

func TestService_RouteFlushSkipsDAGWithConfiguredNotifications(t *testing.T) {
	t.Parallel()

	var requestCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "channel-1",
		Name:    "Ops",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{
			URL:                 server.URL,
			AllowInsecureHTTP:   true,
			AllowPrivateNetwork: true,
		},
	}, "tester")
	require.NoError(t, err)
	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report-file",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore(settings)
	require.NoError(t, store.SaveChannel(context.Background(), channel))
	svc := New(store, nil)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:         notificationmodel.RouteScopeGlobal,
		Enabled:       true,
		InheritGlobal: true,
		Routes: []notificationmodel.Route{{
			ID:        "global-route",
			ChannelID: "channel-1",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)

	delivered := svc.FlushNotificationBatch(
		context.Background(),
		routeDestinationID(notificationmodel.RouteScopeGlobal, "", "global-route"),
		chatbridge.NotificationBatch{Events: []chatbridge.NotificationEvent{{
			Type:    eventstore.TypeDAGRunFailed,
			DAGFile: "daily-report-file",
			Status: &ir.DAGRunStatus{
				Name:   "daily-report",
				Status: ir.Failed,
			},
			ObservedAt: time.Now().UTC(),
		}}},
		false,
	)
	assert.True(t, delivered)
	assert.Equal(t, int32(0), requestCount.Load())
}

func TestService_NotificationDestinationsForEventFiltersByDAGAndEvent(t *testing.T) {
	t.Parallel()

	var requestCount atomic.Int32
	httpClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requestCount.Add(1)
		return acceptedResponse(req), nil
	})}
	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report-file",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed, eventstore.TypeDAGRunWaiting},
		Targets: []notificationmodel.Target{
			{
				ID:      "webhook-1",
				Type:    notificationmodel.ProviderWebhook,
				Enabled: true,
				Events:  []eventstore.EventType{eventstore.TypeDAGRunWaiting},
				Webhook: &notificationmodel.WebhookTarget{
					URL:                 "https://example.com/webhook",
					AllowPrivateNetwork: true,
				},
			},
			{
				ID:      "webhook-2",
				Type:    notificationmodel.ProviderWebhook,
				Enabled: false,
				Webhook: &notificationmodel.WebhookTarget{
					URL: "https://example.com/disabled",
				},
			},
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}, "tester")
	require.NoError(t, err)
	svc := New(newMemoryStore(settings), nil, WithHTTPClient(httpClient))

	waitingEvent := chatbridge.NotificationEvent{
		Type:    eventstore.TypeDAGRunWaiting,
		DAGFile: "daily-report-file",
		Status: &ir.DAGRunStatus{
			Name:      "daily-report",
			Status:    ir.Waiting,
			DAGRunID:  "run-1",
			AttemptID: "attempt-1",
		},
	}
	destinations := svc.NotificationDestinationsForEvent(waitingEvent)
	require.Len(t, destinations, 1)
	assert.Contains(t, destinations[0], "webhook-1")
	assert.True(t, svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{waitingEvent},
	}, false))
	assert.Equal(t, int32(1), requestCount.Load())

	assert.Empty(t, svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type:    eventstore.TypeDAGRunFailed,
		DAGFile: "daily-report-file",
		Status:  &ir.DAGRunStatus{Name: "daily-report", Status: ir.Failed},
	}))
	assert.Empty(t, svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type:    eventstore.TypeDAGRunFailed,
		DAGFile: "other-file",
		Status:  &ir.DAGRunStatus{Name: "other-dag", Status: ir.Failed},
	}))
}

func TestServicePartialSuccessRouting(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		events []eventstore.EventType
		event  eventstore.EventType
		status ir.Status
		want   int
	}{
		{
			name:   "succeeded includes partial success",
			events: []eventstore.EventType{eventstore.TypeDAGRunSucceeded},
			event:  eventstore.TypeDAGRunPartiallySucceeded,
			status: ir.PartiallySucceeded,
			want:   1,
		},
		{
			name:   "partial success matches partial success",
			events: []eventstore.EventType{eventstore.TypeDAGRunPartiallySucceeded},
			event:  eventstore.TypeDAGRunPartiallySucceeded,
			status: ir.PartiallySucceeded,
			want:   1,
		},
		{
			name:   "partial success excludes clean success",
			events: []eventstore.EventType{eventstore.TypeDAGRunPartiallySucceeded},
			event:  eventstore.TypeDAGRunSucceeded,
			status: ir.Succeeded,
		},
		{
			name: "selecting both produces one destination",
			events: []eventstore.EventType{
				eventstore.TypeDAGRunSucceeded,
				eventstore.TypeDAGRunPartiallySucceeded,
			},
			event:  eventstore.TypeDAGRunPartiallySucceeded,
			status: ir.PartiallySucceeded,
			want:   1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
				DAGName: "daily-report",
				Enabled: true,
				Events:  tt.events,
				Targets: []notificationmodel.Target{{
					ID:      "webhook-1",
					Type:    notificationmodel.ProviderWebhook,
					Enabled: true,
					Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/webhook"},
				}},
			}, "tester")
			require.NoError(t, err)

			svc := New(newMemoryStore(settings), nil)
			destinations := svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
				Type: tt.event,
				Status: &ir.DAGRunStatus{
					Name:      "daily-report",
					Status:    tt.status,
					DAGRunID:  "run-1",
					AttemptID: "attempt-1",
				},
			})

			assert.Len(t, destinations, tt.want)
		})
	}
}

func TestPartialSuccessTestStatus(t *testing.T) {
	t.Parallel()

	status := testStatus("daily-report", eventstore.TypeDAGRunPartiallySucceeded)

	assert.Equal(t, ir.PartiallySucceeded, status.Status)
	assert.Contains(t, status.Error, "partially succeeded")
}

type recordingSMTPServer struct {
	host     string
	port     string
	listener net.Listener
	mailFrom atomic.Value
	rcptTo   atomic.Value
	data     atomic.Value
	// delivered receives a value once the server has accepted a message.
	delivered chan struct{}
}

func newRecordingSMTPServer(t *testing.T) *recordingSMTPServer {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	host, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	server := &recordingSMTPServer{
		host:      host,
		port:      port,
		listener:  listener,
		delivered: make(chan struct{}, 1),
	}
	t.Cleanup(func() {
		_ = listener.Close()
	})
	go server.serve()
	return server
}

func (s *recordingSMTPServer) serve() {
	conn, err := s.listener.Accept()
	if err != nil {
		return
	}
	defer func() {
		_ = conn.Close()
	}()
	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	writeSMTPLine(writer, "220 mock.local ESMTP")
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "EHLO"), strings.HasPrefix(line, "HELO"):
			writeSMTPLine(writer, "250 mock.local")
		case strings.HasPrefix(line, "MAIL FROM:"):
			s.mailFrom.Store(extractSMTPAddress(line))
			writeSMTPLine(writer, "250 OK")
		case strings.HasPrefix(line, "RCPT TO:"):
			s.rcptTo.Store(extractSMTPAddress(line))
			writeSMTPLine(writer, "250 OK")
		case line == "DATA":
			writeSMTPLine(writer, "354 End data with <CR><LF>.<CR><LF>")
			var data strings.Builder
			for {
				dataLine, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimRight(dataLine, "\r\n") == "." {
					break
				}
				data.WriteString(dataLine)
			}
			s.data.Store(data.String())
			select {
			case s.delivered <- struct{}{}:
			default:
			}
			writeSMTPLine(writer, "250 OK")
		case line == "QUIT":
			writeSMTPLine(writer, "221 Bye")
			return
		default:
			writeSMTPLine(writer, "250 OK")
		}
	}
}

func writeSMTPLine(writer *bufio.Writer, line string) {
	_, _ = writer.WriteString(line + "\r\n")
	_ = writer.Flush()
}

func extractSMTPAddress(line string) string {
	start := strings.Index(line, "<")
	end := strings.LastIndex(line, ">")
	if start >= 0 && end > start {
		return line[start+1 : end]
	}
	_, value, ok := strings.Cut(line, ":")
	if !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

func TestService_NotificationDestinationsCachesReusableChannelLookups(t *testing.T) {
	t.Parallel()

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "channel-1",
		Name:    "Ops Webhook",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{
			URL: "https://example.com/webhook",
		},
	}, "tester")
	require.NoError(t, err)
	dailyReport, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Subscriptions: []notificationmodel.Subscription{{
			ID:        "subscription-1",
			ChannelID: "channel-1",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	nightlyReport, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "nightly-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Subscriptions: []notificationmodel.Subscription{{
			ID:        "subscription-2",
			ChannelID: "channel-1",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore(dailyReport, nightlyReport)
	require.NoError(t, store.SaveChannel(context.Background(), channel))
	svc := New(store, nil)

	destinations := svc.NotificationDestinations()
	assert.ElementsMatch(t, []string{
		channelDestinationID("daily-report", "subscription-1"),
		channelDestinationID("nightly-report", "subscription-2"),
	}, destinations)
	assert.Equal(t, 1, store.GetChannelCount("channel-1"))
}

func TestService_ReusableChannelSubscriptionsDeliverForMatchingDAGEvent(t *testing.T) {
	t.Parallel()

	var receivedBody atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			http.Error(w, "failed to read request body", http.StatusInternalServerError)
			return
		}
		receivedBody.Store(string(body))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "channel-1",
		Name:    "Ops Webhook",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{
			URL:                 server.URL,
			AllowInsecureHTTP:   true,
			AllowPrivateNetwork: true,
		},
	}, "tester")
	require.NoError(t, err)
	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report-file",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed, eventstore.TypeDAGRunSucceeded},
		Subscriptions: []notificationmodel.Subscription{{
			ID:        "subscription-1",
			ChannelID: "channel-1",
			Enabled:   true,
			Events:    []eventstore.EventType{eventstore.TypeDAGRunFailed},
		}},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore(settings)
	require.NoError(t, store.SaveChannel(context.Background(), channel))
	svc := New(store, nil)

	destinations := svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type:    eventstore.TypeDAGRunFailed,
		DAGFile: "daily-report-file",
		Status: &ir.DAGRunStatus{
			Name:      "daily-report",
			Status:    ir.Failed,
			DAGRunID:  "run-1",
			AttemptID: "attempt-1",
		},
	})
	require.Len(t, destinations, 1)

	delivered := svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{{
			Type:       eventstore.TypeDAGRunFailed,
			DAGFile:    "daily-report-file",
			Status:     &ir.DAGRunStatus{Name: "daily-report", Status: ir.Failed, DAGRunID: "run-1"},
			ObservedAt: time.Now().UTC(),
		}},
	}, false)
	assert.True(t, delivered)
	body, _ := receivedBody.Load().(string)
	assert.Contains(t, body, `"dagName":"daily-report"`)

	assert.Empty(t, svc.NotificationDestinationsForEvent(chatbridge.NotificationEvent{
		Type:    eventstore.TypeDAGRunSucceeded,
		DAGFile: "daily-report-file",
		Status:  &ir.DAGRunStatus{Name: "daily-report", Status: ir.Succeeded},
	}))
}

func TestService_DisabledReusableChannelGateSkipsSubscriptions(t *testing.T) {
	t.Parallel()

	var requestCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "channel-1",
		Name:    "Ops Webhook",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{
			URL:                 server.URL,
			AllowInsecureHTTP:   true,
			AllowPrivateNetwork: true,
		},
	}, "tester")
	require.NoError(t, err)
	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Targets: []notificationmodel.Target{{
			ID:      "local-webhook",
			Type:    notificationmodel.ProviderWebhook,
			Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/webhook"},
		}},
		Subscriptions: []notificationmodel.Subscription{{
			ID:        "subscription-1",
			ChannelID: "channel-1",
			Enabled:   true,
			Events:    []eventstore.EventType{eventstore.TypeDAGRunFailed},
		}},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore(settings)
	require.NoError(t, store.SaveChannel(context.Background(), channel))
	svc := New(
		store,
		nil,
		WithReusableChannelsEnabled(func() bool { return false }),
	)

	event := chatbridge.NotificationEvent{
		Type: eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{
			Name:      "daily-report",
			Status:    ir.Failed,
			DAGRunID:  "run-1",
			AttemptID: "attempt-1",
		},
	}
	destinations := svc.NotificationDestinationsForEvent(event)
	require.Len(t, destinations, 1)
	assert.Contains(t, destinations[0], "local-webhook")
	assert.NotContains(t, destinations[0], "subscription-1")

	assert.True(t, svc.FlushNotificationBatch(
		context.Background(),
		channelDestinationID("daily-report", "subscription-1"),
		chatbridge.NotificationBatch{Events: []chatbridge.NotificationEvent{event}},
		false,
	))
	assert.Equal(t, int32(0), requestCount.Load())

	_, err = svc.SendTest(context.Background(), "daily-report", "subscription-1", eventstore.TypeDAGRunFailed)
	assert.ErrorIs(t, err, notificationmodel.ErrTargetNotFound)
}

func TestService_SaveRejectsMissingReusableChannel(t *testing.T) {
	t.Parallel()

	svc := New(newMemoryStore(), nil)
	_, err := svc.Save(context.Background(), &notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Subscriptions: []notificationmodel.Subscription{{
			ChannelID: "missing-channel",
			Enabled:   true,
		}},
	}, "tester")
	assert.ErrorIs(t, err, notificationmodel.ErrChannelNotFound)
}

func TestService_SaveRejectsNilSettings(t *testing.T) {
	t.Parallel()

	svc := New(newMemoryStore(), nil)
	_, err := svc.Save(context.Background(), nil, "tester")
	assert.ErrorIs(t, err, notificationmodel.ErrInvalidSettings)
}

func TestService_DeleteChannelRejectsInUseChannel(t *testing.T) {
	t.Parallel()

	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "channel-1",
		Name:    "Ops Webhook",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{URL: "https://example.com/webhook"},
	}, "tester")
	require.NoError(t, err)
	settings, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "daily-report",
		Enabled: true,
		Events:  []eventstore.EventType{eventstore.TypeDAGRunFailed},
		Subscriptions: []notificationmodel.Subscription{{
			ID:        "subscription-1",
			ChannelID: "channel-1",
			Enabled:   true,
		}},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore(settings)
	require.NoError(t, store.SaveChannel(context.Background(), channel))
	svc := New(store, nil)

	err = svc.DeleteChannel(context.Background(), "channel-1")
	assert.ErrorIs(t, err, notificationmodel.ErrChannelInUse)
}

func TestAttachmentsEventRoundTrip(t *testing.T) {
	for _, merged := range []bool{false, true} {
		stdout, stderr := "/logs/step.out", "/logs/step.err"
		want := []string{"/logs/dag-run.log", stdout, stderr}
		if merged {
			stdout, stderr = "/logs/step.log", "/logs/step.log"
			want = []string{"/logs/dag-run.log", stdout}
		}
		status := &ir.DAGRunStatus{Name: "synthetic", DAGRunID: "run", AttemptID: "attempt", Status: ir.Succeeded,
			Log: "/logs/dag-run.log", Nodes: []*ir.Node{{Stdout: stdout, Stderr: stderr}}}
		event := eventstore.NewDAGRunEvent(eventstore.Source{Service: eventstore.SourceServiceServer, Instance: "test"}, eventstore.TypeDAGRunSucceeded, status, nil)
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		var stored eventstore.Event
		if err := json.Unmarshal(data, &stored); err != nil {
			t.Fatal(err)
		}
		restored, err := eventstore.DAGRunStatusFromEvent(&stored)
		if err != nil {
			t.Fatal(err)
		}
		got := logAttachments([]chatbridge.NotificationEvent{{Status: restored}, {Status: restored}})
		assert.Equal(t, want, got)
	}
}

// While namespaces are on, a notification of a run in a namespace other than
// the default one names the namespace by its display name: its title reads
// "<display name> / <title>", its default text starts with a Namespace line,
// and its webhook items name the namespace. Notifications of the default
// namespace, and all notifications while namespaces are off, stay byte for
// byte as they were, so filters on them keep matching.
func TestNotificationsNameTheNamespace(t *testing.T) {
	t.Parallel()

	events := []chatbridge.NotificationEvent{{
		Type:       eventstore.TypeDAGRunFailed,
		ObservedAt: time.Date(2026, 12, 1, 9, 0, 3, 0, time.UTC),
		Status: &ir.DAGRunStatus{
			Name: "daily-report", DAGRunID: "run-1", Status: ir.Failed, Error: "boom",
			StartedAt: "2026-12-01T09:00:00Z", FinishedAt: "2026-12-01T09:00:02Z",
		},
	}}
	backfill := BackfillSummary{ID: "bf1", DAGName: "daily-report", Slots: 2, FailedSlots: 1, SucceededSlots: 1}
	displayName := func(name string) Option { return WithNamespaceDisplayName(func() string { return name }) }
	const body = "DAG: daily-report\nRun ID: run-1\nStatus: failed\nStarted: 2026-12-01T09:00:00Z\n" +
		"Finished: 2026-12-01T09:00:02Z\nError: boom\nRun: https://dagu.example.com/dag-runs/daily-report/run-1"
	const item = `"dagName":"daily-report","dagRunId":"run-1","error":"boom","eventType":"dag.run.failed",` +
		`"observedAt":"2026-12-01T09:00:03Z"`
	const backfillText = "Backfill bf1 of daily-report failed: 2 slots, 1 succeeded, 1 failed\n\n" +
		"https://dagu.example.com/backfills/bf1"

	for _, tc := range []struct {
		name                            string
		opts                            []Option
		title, body, payload, bfTitle   string
		bfText, tokenName, tokenDisplay string
	}{{
		name:    "NamespacesOff",
		opts:    []Option{WithNamespace("ops"), displayName("Ops Team")},
		title:   "daily-report failed",
		body:    body + "\n",
		payload: `{"events":[{` + item + `,"runPath":"/dag-runs/daily-report/run-1","runUrl":"https://dagu.example.com/dag-runs/daily-report/run-1","status":"failed"}],"version":"v1"}`,
		bfTitle: "Backfill bf1 of daily-report failed",
		bfText:  backfillText + "\n",
	}, {
		name:         "DefaultNamespace",
		opts:         []Option{WithNamespacesEnabled(true), WithNamespace("default"), displayName("Main")},
		title:        "daily-report failed",
		body:         body + "?namespace=default\n",
		payload:      `{"events":[{` + item + `,"runPath":"/dag-runs/daily-report/run-1?namespace=default","runUrl":"https://dagu.example.com/dag-runs/daily-report/run-1?namespace=default","status":"failed"}],"version":"v1"}`,
		bfTitle:      "Backfill bf1 of daily-report failed",
		bfText:       backfillText + "?namespace=default\n",
		tokenName:    "default",
		tokenDisplay: "Main",
	}, {
		name:  "OtherNamespace",
		opts:  []Option{WithNamespacesEnabled(true), WithNamespace("ops"), displayName("Ops Team")},
		title: "Ops Team / daily-report failed",
		body:  "Namespace: Ops Team\n" + body + "?namespace=ops\n",
		payload: `{"events":[{"dagName":"daily-report","dagRunId":"run-1","error":"boom","eventType":"dag.run.failed",` +
			`"namespace":"ops","observedAt":"2026-12-01T09:00:03Z","project":"ops","runPath":"/dag-runs/daily-report/run-1?namespace=ops","runUrl":"https://dagu.example.com/dag-runs/daily-report/run-1?namespace=ops","status":"failed"}],"version":"v1"}`,
		bfTitle:      "Ops Team / Backfill bf1 of daily-report failed",
		bfText:       "Ops Team / " + backfillText + "?namespace=ops\n",
		tokenName:    "ops",
		tokenDisplay: "Ops Team",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := New(newMemoryStore(), nil, append([]Option{WithPublicURL("https://dagu.example.com/")}, tc.opts...)...)
			links := svc.runLinks()

			assert.Equal(t, tc.title, titleForEvents(events, links))
			assert.Equal(t, "[DAGU] "+tc.title, emailSubjectForEvents(nil, events, links))
			assert.Equal(t, tc.body, bodyForEvents(events, links))
			payload, err := json.Marshal(webhookPayloadForEvents(events, links))
			require.NoError(t, err)
			assert.Equal(t, tc.payload, string(payload))
			bfTitle, bfText := backfillSummaryText(backfill, links)
			assert.Equal(t, tc.bfTitle, bfTitle)
			assert.Equal(t, tc.bfText, bfText)

			values := notificationTemplateValues(events[0], links)
			assert.Equal(t, tc.tokenName, values["namespace.name"])
			assert.Equal(t, tc.tokenDisplay, values["namespace.displayName"])
			// Templates of releases with projects name it project.
			assert.Equal(t, tc.tokenName, values["project.name"])
			assert.Equal(t, tc.tokenDisplay, values["project.displayName"])
			// A command keeps the variables of the server's environment
			// that no namespace replaces, as it did before namespaces.
			base := []string{"NAMESPACE_NAME=build", "NAMESPACE_DISPLAY_NAME=Build"}
			env := commandEnvironment(base, values, "")
			if tc.tokenName == "" {
				assert.Contains(t, env, "NAMESPACE_NAME=build")
				assert.Contains(t, env, "NAMESPACE_DISPLAY_NAME=Build")
			} else {
				assert.Contains(t, env, "NAMESPACE_NAME="+tc.tokenName)
				assert.Contains(t, env, "NAMESPACE_DISPLAY_NAME="+tc.tokenDisplay)
				assert.NotContains(t, env, "NAMESPACE_NAME=build")
				assert.Contains(t, env, "PROJECT_NAME="+tc.tokenName)
				assert.Contains(t, env, "PROJECT_DISPLAY_NAME="+tc.tokenDisplay)
			}
		})
	}
}

// The display name is read when a notification is rendered, so a namespace
// renamed while the server runs is named by its new display name.
func TestNotificationsReadTheDisplayNameWhenSent(t *testing.T) {
	t.Parallel()

	name := "Ops Team"
	svc := New(newMemoryStore(), nil, WithNamespacesEnabled(true), WithNamespace("ops"),
		WithNamespaceDisplayName(func() string { return name }))
	events := []chatbridge.NotificationEvent{{
		Type:   eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{Name: "daily-report", DAGRunID: "run-1", Status: ir.Failed},
	}}
	assert.Equal(t, "Ops Team / daily-report failed", titleForEvents(events, svc.runLinks()))
	name = "Operations"
	assert.Equal(t, "Operations / daily-report failed", titleForEvents(events, svc.runLinks()))
}

// A channel's own templates, as the UI saves them, name a namespace other
// than the default one too, unless they place a namespace token themselves:
// the subject is led by the display name, and each message by a Namespace
// line. The templates of the default namespace, and all of them while
// namespaces are off, render as written.
func TestNotificationTemplatesNameTheNamespace(t *testing.T) {
	t.Parallel()

	events := []chatbridge.NotificationEvent{{
		Type:   eventstore.TypeDAGRunFailed,
		Status: &ir.DAGRunStatus{Name: "daily-report", DAGRunID: "run-1", Status: ir.Failed},
	}}
	email := &notificationmodel.EmailTarget{SubjectTemplate: "{{dag.name}} {{run.status}}"}
	const message = "DAG {{dag.name}} {{run.status}}"
	render := func(opts ...Option) runLinks {
		return New(newMemoryStore(), nil, opts...).runLinks()
	}

	for name, links := range map[string]runLinks{
		"NamespacesOff":    render(WithNamespace("ops"), WithNamespaceDisplayName(func() string { return "Ops Team" })),
		"DefaultNamespace": render(WithNamespacesEnabled(true), WithNamespace("default")),
	} {
		assert.Equal(t, "daily-report failed", emailSubjectForEvents(email, events, links), name)
		assert.Equal(t, "DAG daily-report failed", messageForEvents(message, events, links, nil), name)
	}

	links := render(WithNamespacesEnabled(true), WithNamespace("ops"), WithNamespaceDisplayName(func() string { return "<Ops> & Co" }))
	assert.Equal(t, "<Ops> & Co / daily-report failed", emailSubjectForEvents(email, events, links))
	assert.Equal(t, "Namespace: <Ops> & Co\nDAG daily-report failed", messageForEvents(message, events, links, nil))
	assert.Equal(t, "Namespace: &lt;Ops&gt; &amp; Co\nDAG daily-report failed", slackTextForEvents(message, events, links))
	placed := &notificationmodel.EmailTarget{SubjectTemplate: "[{{namespace.name}}] {{dag.name}}"}
	assert.Equal(t, "[ops] daily-report", emailSubjectForEvents(placed, events, links))
	assert.Equal(t, "daily-report in <Ops> & Co", messageForEvents("{{dag.name}} in {{ namespace.displayName }}", events, links, nil))
	// A token the templates do not know names no namespace.
	assert.Equal(t, "Namespace: <Ops> & Co\ndaily-report", messageForEvents("{{namespace.displayname}} {{dag.name}}", events, links, nil))
	// An HTML email stays a document that starts with its doctype; its
	// subject names the namespace.
	assert.Equal(t, "<!DOCTYPE html><p>daily-report</p>", emailBodyForEvents("<!DOCTYPE html><p>{{dag.name}}</p>", events, links))
}
