// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package notification

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
)

// An app's event reaches the routes of each workspace with a connection on
// the app, and a channel that several of those routes reach gets one
// plain-text message, whatever template the channel sets. Each channel
// learns only the connections of the workspaces that route to it, and a
// route saved without events receives no connection event.
func TestConnectionEventOneMessagePerChannel(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	for _, channel := range []*notificationmodel.Channel{{
		ID:      "shared",
		Name:    "Shared Slack",
		Type:    notificationmodel.ProviderSlack,
		Enabled: true,
		Slack: &notificationmodel.SlackTarget{
			WebhookURL:      "https://93.184.216.34/slack",
			MessageTemplate: "DAG {{dag.name}} {{run.status}}",
		},
	}, {
		ID:      "ops-hook",
		Name:    "Ops webhook",
		Type:    notificationmodel.ProviderWebhook,
		Enabled: true,
		Webhook: &notificationmodel.WebhookTarget{URL: "https://93.184.216.34/hook"},
	}} {
		normalized, err := notificationmodel.NormalizeChannel(channel, "tester")
		require.NoError(t, err)
		require.NoError(t, store.SaveChannel(context.Background(), normalized))
	}

	var (
		mu       sync.Mutex
		requests = map[string][]string{}
	)
	svc := New(store, nil,
		WithPublicURL("https://dagu.example.com"),
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			mu.Lock()
			requests[req.URL.Path] = append(requests[req.URL.Path], string(body))
			mu.Unlock()
			return acceptedResponse(req), nil
		})}),
	)
	connectionEvents := []eventstore.EventType{eventstore.TypeConnectionNeedsAttention, eventstore.TypeConnectionRestored}
	saveRoutes := func(workspace string, routes ...notificationmodel.Route) {
		_, err := svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
			Scope:     notificationmodel.RouteScopeWorkspace,
			Workspace: workspace,
			Enabled:   true,
			Routes:    routes,
		}, "tester")
		require.NoError(t, err)
	}
	saveRoutes("ops",
		notificationmodel.Route{ID: "ops-shared", ChannelID: "shared", Enabled: true, Events: connectionEvents},
		notificationmodel.Route{ID: "ops-hook", ChannelID: "ops-hook", Enabled: true, Events: connectionEvents},
	)
	saveRoutes("dev",
		notificationmodel.Route{ID: "dev-shared", ChannelID: "shared", Enabled: true, Events: connectionEvents},
	)
	saveRoutes("qa",
		notificationmodel.Route{ID: "qa-hook", ChannelID: "ops-hook", Enabled: true},
	)

	event := chatbridge.NotificationEvent{
		Key:  "connection_1",
		Type: eventstore.TypeConnectionNeedsAttention,
		Connection: &eventstore.ConnectionChange{
			AppID:   "app-1",
			AppName: "Google",
			Connections: []eventstore.ConnectionName{
				{Workspace: "ops", Name: "work-google"},
				{Workspace: "dev", Name: "calendar"},
				{Workspace: "qa", Name: "tests"},
			},
			Status: "invalid",
			Reason: "invalid_client",
		},
		ObservedAt: time.Now(),
	}
	destinations := svc.NotificationDestinationsForEvent(event)
	assert.ElementsMatch(t, []string{
		routeDestinationID(notificationmodel.RouteScopeWorkspace, "dev", "dev-shared"),
		routeDestinationID(notificationmodel.RouteScopeWorkspace, "ops", "ops-hook"),
	}, destinations)
	batch := chatbridge.NotificationBatch{Class: chatbridge.NotificationClassUrgent, Events: []chatbridge.NotificationEvent{event}}
	for _, destination := range destinations {
		var delivered []string
		require.True(t, svc.FlushNotificationBatchWithProgress(context.Background(), destination, batch, false,
			func(e chatbridge.NotificationEvent) { delivered = append(delivered, e.Key) }))
		assert.Equal(t, []string{"connection_1"}, delivered)
	}

	require.Len(t, requests["/slack"], 1)
	var slack map[string]string
	require.NoError(t, json.Unmarshal([]byte(requests["/slack"][0]), &slack))
	assert.Equal(t, `OAuth app "Google" was refused by its provider. Until an admin changes its client ID or secret, its connections cannot get tokens: work-google (ops), calendar (dev).
Reason: invalid_client
Fix it: https://dagu.example.com/connections
`, slack["text"])

	require.Len(t, requests["/hook"], 1)
	var hook struct {
		Message string           `json:"message"`
		Events  []map[string]any `json:"events"`
	}
	require.NoError(t, json.Unmarshal([]byte(requests["/hook"][0]), &hook))
	assert.Equal(t, `OAuth app "Google" was refused by its provider. Until an admin changes its client ID or secret, its connections cannot get tokens: work-google (ops).
Reason: invalid_client
Fix it: https://dagu.example.com/connections
`, hook.Message)
	require.Len(t, hook.Events, 1)
	assert.Equal(t, "connection.needs_attention", hook.Events[0]["eventType"])
	assert.Equal(t, map[string]any{"id": "app-1", "name": "Google"}, hook.Events[0]["app"])
}

// A batch lists its events newest first. Connection events go out as they
// happened, so the channel's last message tells the current status.
func TestConnectionEventsOldestFirst(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
		ID:      "slack",
		Name:    "Slack",
		Type:    notificationmodel.ProviderSlack,
		Enabled: true,
		Slack:   &notificationmodel.SlackTarget{WebhookURL: "https://93.184.216.34/slack"},
	}, "tester")
	require.NoError(t, err)
	require.NoError(t, store.SaveChannel(context.Background(), channel))

	var texts []string
	svc := New(store, nil,
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var body map[string]string
			require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			texts = append(texts, body["text"])
			return acceptedResponse(req), nil
		})}),
	)
	_, err = svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:   notificationmodel.RouteScopeGlobal,
		Enabled: true,
		Routes: []notificationmodel.Route{{
			ID: "route", ChannelID: "slack", Enabled: true,
			Events: []eventstore.EventType{eventstore.TypeConnectionNeedsAttention, eventstore.TypeConnectionRestored},
		}},
	}, "tester")
	require.NoError(t, err)

	work := []eventstore.ConnectionName{{Name: "work"}}
	now := time.Now()
	broken := chatbridge.NotificationEvent{
		Key: "connection_a", Type: eventstore.TypeConnectionNeedsAttention, ObservedAt: now.Add(-5 * time.Second),
		Connection: &eventstore.ConnectionChange{Connections: work, Status: "needs_reconnect", Reason: "invalid_grant"},
	}
	restored := chatbridge.NotificationEvent{
		Key: "connection_b", Type: eventstore.TypeConnectionRestored, ObservedAt: now,
		Connection: &eventstore.ConnectionChange{Connections: work, Status: "connected"},
	}
	batch := chatbridge.NotificationBatch{
		Class:  chatbridge.NotificationClassUrgent,
		Events: []chatbridge.NotificationEvent{restored, broken},
	}
	require.True(t, svc.FlushNotificationBatch(context.Background(),
		routeDestinationID(notificationmodel.RouteScopeGlobal, "", "route"), batch, false))

	require.Len(t, texts, 2)
	assert.Contains(t, texts[0], "Connection work needs to be reconnected.")
	assert.Equal(t, "Connection work is connected again.\n", texts[1])
}

// The notification connection's events go through the global routes to
// every channel but email, which signs in through that connection, and
// point at the notification settings. A connection of DAGs without a
// workspace label, which also uses the global routes, still reaches email.
func TestNotificationConnectionEvent(t *testing.T) {
	t.Parallel()

	store := newMemoryStore()
	for _, channel := range []*notificationmodel.Channel{{
		ID: "slack", Name: "Slack", Type: notificationmodel.ProviderSlack, Enabled: true,
		Slack: &notificationmodel.SlackTarget{WebhookURL: "https://93.184.216.34/slack"},
	}, {
		ID: "email", Name: "Email", Type: notificationmodel.ProviderEmail, Enabled: true,
		Email: &notificationmodel.EmailTarget{To: []string{"ops@example.com"}},
	}} {
		normalized, err := notificationmodel.NormalizeChannel(channel, "tester")
		require.NoError(t, err)
		require.NoError(t, store.SaveChannel(context.Background(), normalized))
	}
	var texts []string
	svc := New(store, nil,
		WithPublicURL("https://dagu.example.com"),
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var body map[string]string
			require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			texts = append(texts, body["text"])
			return acceptedResponse(req), nil
		})}),
	)
	events := []eventstore.EventType{eventstore.TypeConnectionNeedsAttention}
	_, err := svc.SaveRouteSet(context.Background(), &notificationmodel.RouteSet{
		Scope:   notificationmodel.RouteScopeGlobal,
		Enabled: true,
		Routes: []notificationmodel.Route{
			{ID: "slack", ChannelID: "slack", Enabled: true, Events: events},
			{ID: "email", ChannelID: "email", Enabled: true, Events: events},
		},
	}, "tester")
	require.NoError(t, err)

	event := func(conn eventstore.ConnectionName) chatbridge.NotificationEvent {
		return chatbridge.NotificationEvent{
			Key: "connection_1", Type: eventstore.TypeConnectionNeedsAttention, ObservedAt: time.Now(),
			Connection: &eventstore.ConnectionChange{Connections: []eventstore.ConnectionName{conn}, Status: "needs_reconnect"},
		}
	}
	notification := event(eventstore.ConnectionName{Name: "notifications", Notification: true})
	slack := routeDestinationID(notificationmodel.RouteScopeGlobal, "", "slack")
	email := routeDestinationID(notificationmodel.RouteScopeGlobal, "", "email")
	assert.Equal(t, []string{slack}, svc.NotificationDestinationsForEvent(notification))
	assert.ElementsMatch(t, []string{slack, email}, svc.NotificationDestinationsForEvent(event(eventstore.ConnectionName{Name: "shared"})))

	batch := chatbridge.NotificationBatch{Class: chatbridge.NotificationClassUrgent, Events: []chatbridge.NotificationEvent{notification}}
	require.True(t, svc.FlushNotificationBatch(context.Background(), slack, batch, false))
	assert.Equal(t, []string{"Connection notifications (notification settings) needs to be reconnected.\nReconnect: https://dagu.example.com/notifications\n"}, texts)
}

// A channel that receives connection.needs_attention sends no failure
// message for a run that a broken connection failed; it already got the
// connection's message. This holds for a channel that a DAG's own settings
// subscribe to. A channel without connection events, and any run with
// another cause, still get the failure message. The decision reads the
// run's record alone, so it holds for a run read after a reconnect.
func TestRunFailureSkippedForBrokenConnection(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	failed := []eventstore.EventType{eventstore.TypeDAGRunFailed}
	subscribed, err := notificationmodel.Normalize(&notificationmodel.Settings{
		DAGName: "subscribed-dag",
		Enabled: true,
		Events:  failed,
		Subscriptions: []notificationmodel.Subscription{
			{ID: "sub-attention", ChannelID: "attention", Enabled: true},
			{ID: "sub-runs", ChannelID: "runs-only", Enabled: true},
		},
	}, "tester")
	require.NoError(t, err)
	store := newMemoryStore(subscribed)
	for _, id := range []string{"attention", "runs-only"} {
		channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
			ID:      id,
			Name:    id,
			Type:    notificationmodel.ProviderSlack,
			Enabled: true,
			Slack:   &notificationmodel.SlackTarget{WebhookURL: "https://93.184.216.34/" + id},
		}, "tester")
		require.NoError(t, err)
		require.NoError(t, store.SaveChannel(ctx, channel))
	}
	svc := New(store, nil)
	needsAttention := []eventstore.EventType{eventstore.TypeConnectionNeedsAttention}
	_, err = svc.SaveRouteSet(ctx, &notificationmodel.RouteSet{
		Scope:     notificationmodel.RouteScopeWorkspace,
		Workspace: "ops",
		Enabled:   true,
		Routes: []notificationmodel.Route{
			{ID: "attention", ChannelID: "attention", Enabled: true, Events: append(slices.Clone(failed), needsAttention...)},
			{ID: "runs-only", ChannelID: "runs-only", Enabled: true, Events: failed},
		},
	}, "tester")
	require.NoError(t, err)

	failedOn := func(failure ir.ConnectionFailure) *ir.Node {
		return &ir.Node{
			Step:       ir.Step{Name: "unread"},
			Status:     ir.NodeFailed,
			Connection: &ir.NodeConnection{Name: "work-google", Failure: failure},
		}
	}
	route := func(id string) string { return routeDestinationID(notificationmodel.RouteScopeWorkspace, "ops", id) }
	subscription := func(id string) string { return channelDestinationID("subscribed-dag", id) }
	tests := []struct {
		name  string
		dag   string
		nodes []*ir.Node
		want  []string
	}{
		{
			name:  "BrokenConnection",
			dag:   "mail-dag",
			nodes: []*ir.Node{failedOn(ir.ConnectionNeedsAttention)},
			want:  []string{route("runs-only")},
		},
		{
			name:  "PendingConnection",
			dag:   "mail-dag",
			nodes: []*ir.Node{failedOn(ir.ConnectionReconnectRequired)},
			want:  []string{route("attention"), route("runs-only")},
		},
		{
			name: "OtherFailedStep",
			dag:  "mail-dag",
			nodes: []*ir.Node{
				failedOn(ir.ConnectionNeedsAttention),
				{Step: ir.Step{Name: "local"}, Status: ir.NodeFailed, Error: "exit status 1"},
			},
			want: []string{route("attention"), route("runs-only")},
		},
		{
			name:  "SubscribedBrokenConnection",
			dag:   "subscribed-dag",
			nodes: []*ir.Node{failedOn(ir.ConnectionNeedsAttention)},
			want:  []string{subscription("sub-runs")},
		},
		{
			name:  "SubscribedPendingConnection",
			dag:   "subscribed-dag",
			nodes: []*ir.Node{failedOn(ir.ConnectionReconnectRequired)},
			want:  []string{subscription("sub-attention"), subscription("sub-runs")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			event := chatbridge.NotificationEvent{
				Key:  "run-1",
				Type: eventstore.TypeDAGRunFailed,
				Status: &ir.DAGRunStatus{
					Name: tt.dag, DAGRunID: "run-1", AttemptID: "attempt-1",
					Labels: []string{"workspace=ops"}, Status: ir.Failed, Nodes: tt.nodes,
				},
				ObservedAt: time.Now(),
			}
			assert.ElementsMatch(t, tt.want, svc.NotificationDestinationsForEvent(event))
		})
	}
}

func TestConnectionText(t *testing.T) {
	t.Parallel()

	ops := []eventstore.ConnectionName{{Workspace: "ops", Name: "work-google"}}
	tests := []struct {
		name       string
		eventType  eventstore.EventType
		change     eventstore.ConnectionChange
		publicURL  string
		namespaces bool
		want       string
	}{{
		name:      "NeedsReconnect",
		eventType: eventstore.TypeConnectionNeedsAttention,
		change:    eventstore.ConnectionChange{Connections: ops, Status: "needs_reconnect", Reason: "invalid_grant: Token has been expired or revoked."},
		publicURL: "https://dagu.example.com/base/",
		want: `Connection work-google (ops) needs to be reconnected.
Reason: invalid_grant: Token has been expired or revoked.
Reconnect: https://dagu.example.com/base/connections/work-google?workspace=ops`,
	}, {
		name:      "NoPublicURL",
		eventType: eventstore.TypeConnectionNeedsAttention,
		change:    eventstore.ConnectionChange{Connections: ops, Status: "needs_reconnect", Reason: "invalid_grant"},
		want: `Connection work-google (ops) needs to be reconnected.
Reason: invalid_grant
Reconnect it on the Connections page, or run: dagu connection reconnect work-google --workspace ops`,
	}, {
		// While namespaces are on, a connection event names the namespace.
		name:       "InNamespace",
		eventType:  eventstore.TypeConnectionNeedsAttention,
		change:     eventstore.ConnectionChange{Connections: ops, Status: "needs_reconnect"},
		publicURL:  "https://dagu.example.com",
		namespaces: true,
		want: `Connection work-google (ops) needs to be reconnected.
Reconnect: https://dagu.example.com/connections/work-google?namespace=ops`,
	}, {
		name:       "InNamespaceNoPublicURL",
		eventType:  eventstore.TypeConnectionNeedsAttention,
		change:     eventstore.ConnectionChange{Connections: ops, Status: "needs_reconnect"},
		namespaces: true,
		want: `Connection work-google (ops) needs to be reconnected.
Reconnect it on the Connections page, or run: dagu connection reconnect work-google --namespace ops`,
	}, {
		name:      "GlobalNoPublicURL",
		eventType: eventstore.TypeConnectionNeedsAttention,
		change:    eventstore.ConnectionChange{Connections: []eventstore.ConnectionName{{Name: "shared"}}, Status: "needs_reconnect"},
		want: `Connection shared needs to be reconnected.
Reconnect it on the Connections page, or run: dagu connection reconnect shared`,
	}, {
		name:      "KeyRejected",
		eventType: eventstore.TypeConnectionNeedsAttention,
		change:    eventstore.ConnectionChange{Connections: ops, Status: "needs_reconnect", Reason: "the provider rejected the key (401)", KeyRejected: true},
		publicURL: "https://dagu.example.com",
		want: `Connection work-google (ops): Key rejected. Its model steps fail until a manager rotates the key.
Reason: the provider rejected the key (401)
Rotate the key: https://dagu.example.com/connections/work-google?workspace=ops`,
	}, {
		name:      "KeyRejectedNoPublicURL",
		eventType: eventstore.TypeConnectionNeedsAttention,
		change:    eventstore.ConnectionChange{Connections: ops, Status: "needs_reconnect", KeyRejected: true},
		want: `Connection work-google (ops): Key rejected. Its model steps fail until a manager rotates the key.
Rotate the key on the Connections page.`,
	}, {
		name:      "CredentialRejected",
		eventType: eventstore.TypeConnectionNeedsAttention,
		change:    eventstore.ConnectionChange{Connections: ops, Status: "needs_reconnect", Reason: "the server rejected the credential (401)", CredentialRejected: true},
		publicURL: "https://dagu.example.com",
		want: `Connection work-google (ops): Credential rejected. Its MCP steps fail until a manager rotates the credentials.
Reason: the server rejected the credential (401)
Rotate the credentials: https://dagu.example.com/connections/work-google?workspace=ops`,
	}, {
		name:      "CredentialRejectedNoPublicURL",
		eventType: eventstore.TypeConnectionNeedsAttention,
		change:    eventstore.ConnectionChange{Connections: ops, Status: "needs_reconnect", CredentialRejected: true},
		want: `Connection work-google (ops): Credential rejected. Its MCP steps fail until a manager rotates the credentials.
Rotate the credentials on the Connections page.`,
	}, {
		name:      "Restored",
		eventType: eventstore.TypeConnectionRestored,
		change:    eventstore.ConnectionChange{Connections: ops, Status: "connected"},
		publicURL: "https://dagu.example.com",
		want:      `Connection work-google (ops) is connected again.`,
	}, {
		name:      "AppRestored",
		eventType: eventstore.TypeConnectionRestored,
		change:    eventstore.ConnectionChange{AppID: "app-1", AppName: "Google", Connections: ops, Status: "ok"},
		want:      `OAuth app "Google" has a new client ID or secret. Its connections try it on their next token request: work-google (ops).`,
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			change := tt.change
			event := chatbridge.NotificationEvent{Type: tt.eventType, Connection: &change}
			assert.Equal(t, tt.want, connectionText(event, runLinks{publicURL: tt.publicURL, namespaces: tt.namespaces}))
		})
	}
}
