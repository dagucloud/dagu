// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package statusevent_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/statusevent"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	fileaudit "github.com/dagucloud/dagu/v2/internal/persis/file/audit"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// Each status change records one event and one audit entry. An app's
// event names every connection on the app, the notification connection
// marked as such.
func TestRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	_, err := namespaceregistry.New(dir).Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	store, err := file.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: dir}}).ConnectionStore()
	require.NoError(t, err)
	newApp := func(name string) *connection.App {
		app, err := store.CreateApp(ctx, &connection.App{
			Name:         name,
			Provider:     connection.ProviderOAuth2,
			Kind:         connection.AppKindBYO,
			ClientID:     name + "-client",
			ClientSecret: "secret",
			ClientType:   connection.ClientTypeWeb,
			Endpoints:    &connection.Endpoints{Token: "https://example.com/token"},
		})
		require.NoError(t, err)
		return app
	}
	newConnection := func(owner, name, app string) *connection.Connection {
		conn, err := store.Create(ctx, &connection.Connection{
			Namespace: owner,
			Name:      name,
			Provider:  connection.ProviderOAuth2,
			App:       app,
			Grant:     connection.GrantAuthorizationCode,
		})
		require.NoError(t, err)
		return conn
	}
	google, other := newApp("Google"), newApp("Other")
	work := newConnection("ops", "work", google.ID)
	newConnection(namespace.DefaultName, "shared", google.ID)
	newConnection("", connection.NotificationName, google.ID)
	newConnection("ops", "unrelated", other.ID)

	events, err := fileeventstore.New(filepath.Join(dir, "events"))
	require.NoError(t, err)
	eventService := eventstore.New(events)
	auditStore, err := fileaudit.New(filepath.Join(dir, "audit"), 0)
	require.NoError(t, err)
	recorder := statusevent.New(statusevent.Config{
		Store:  func() (connection.Store, error) { return store, nil },
		Events: func(string) *eventstore.Service { return eventService },
		Audit:  func() (audit.Store, error) { return auditStore, nil },
		Source: eventstore.Source{Service: eventstore.SourceServiceCLI, Instance: "test"},
	})

	recorder.Record(ctx, broker.StatusChange{
		Connection: work.Key(), ConnectionID: work.ID, App: google.ID,
		AppFrom: connection.AppStatusOK, AppTo: connection.AppStatusInvalid,
		Reason: "invalid_client",
	})
	recorder.Record(ctx, broker.StatusChange{
		Connection: work.Key(), ConnectionID: work.ID, App: google.ID,
		ConnectionFrom: connection.TokenStatusNeedsReconnect, ConnectionTo: connection.TokenStatusConnected,
	})

	recorded, _, err := eventService.ReadNotificationEvents(ctx, eventstore.DAGRunCursor{})
	require.NoError(t, err)
	require.Len(t, recorded, 2)
	// Events recorded within one tick of the clock, as on Windows, come back
	// in either order, so each is found by its type.
	byType := map[eventstore.EventType]*eventstore.Event{}
	for _, event := range recorded {
		byType[event.Type] = event
	}
	require.Contains(t, byType, eventstore.TypeConnectionNeedsAttention)
	require.Contains(t, byType, eventstore.TypeConnectionRestored)
	appChange, err := eventstore.ConnectionChangeFromEvent(byType[eventstore.TypeConnectionNeedsAttention])
	require.NoError(t, err)
	assert.Equal(t, google.ID, appChange.AppID)
	assert.Equal(t, "Google", appChange.AppName)
	assert.Equal(t, "invalid", appChange.Status)
	assert.Equal(t, "invalid_client", appChange.Reason)
	assert.ElementsMatch(t, []eventstore.ConnectionName{
		{Namespace: "ops", Name: "work"},
		{Namespace: namespace.DefaultName, Name: "shared"},
		{Name: connection.NotificationName, Notification: true},
	}, appChange.Connections)

	connChange, err := eventstore.ConnectionChangeFromEvent(byType[eventstore.TypeConnectionRestored])
	require.NoError(t, err)
	assert.Equal(t, []eventstore.ConnectionName{{Namespace: "ops", Name: "work"}}, connChange.Connections)
	assert.Equal(t, "connected", connChange.Status)

	entries, err := auditStore.Query(ctx, audit.QueryFilter{Category: audit.CategoryConnection})
	require.NoError(t, err)
	require.Len(t, entries.Entries, 2)
	actions := map[string]map[string]any{}
	for _, entry := range entries.Entries {
		var details map[string]any
		require.NoError(t, json.Unmarshal([]byte(entry.Details), &details))
		actions[entry.Action] = details
	}
	assert.Equal(t, "invalid", actions["oauth_app_status_change"]["to"])
	assert.Equal(t, "needs_reconnect", actions["connection_status_change"]["from"])
	assert.Equal(t, "connected", actions["connection_status_change"]["to"])
}

// A store that cannot name the app still records the change: the event
// names the connection whose refresh found it, and the audit entry is
// written.
func TestRecordWithoutStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	events, err := fileeventstore.New(filepath.Join(dir, "events"))
	require.NoError(t, err)
	eventService := eventstore.New(events)
	auditStore, err := fileaudit.New(filepath.Join(dir, "audit"), 0)
	require.NoError(t, err)
	recorder := statusevent.New(statusevent.Config{
		Store:  func() (connection.Store, error) { return nil, errors.New("store unavailable") },
		Events: func(string) *eventstore.Service { return eventService },
		Audit:  func() (audit.Store, error) { return auditStore, nil },
	})

	recorder.Record(ctx, broker.StatusChange{
		Connection: connection.Key{Namespace: "ops", Name: "work"}, ConnectionID: "conn-1", App: "app-1",
		AppFrom: connection.AppStatusOK, AppTo: connection.AppStatusInvalid,
	})

	recorded, _, err := eventService.ReadNotificationEvents(ctx, eventstore.DAGRunCursor{})
	require.NoError(t, err)
	require.Len(t, recorded, 1)
	change, err := eventstore.ConnectionChangeFromEvent(recorded[0])
	require.NoError(t, err)
	assert.Equal(t, "app-1", change.AppName)
	assert.Equal(t, []eventstore.ConnectionName{{Namespace: "ops", Name: "work"}}, change.Connections)
	entries, err := auditStore.Query(ctx, audit.QueryFilter{Category: audit.CategoryConnection})
	require.NoError(t, err)
	assert.Len(t, entries.Entries, 1)
}

// A rejected model key records one connection.needs_attention event that
// marks the key as rejected, so its message points to Rotate.
func TestRecordKeyRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	events, err := fileeventstore.New(filepath.Join(t.TempDir(), "events"))
	require.NoError(t, err)
	eventService := eventstore.New(events)
	recorder := statusevent.New(statusevent.Config{Events: func(string) *eventstore.Service { return eventService }})

	recorder.Record(ctx, broker.StatusChange{
		Connection: connection.Key{Namespace: "ops", Name: "anthropic-main"}, ConnectionID: "conn-1",
		ConnectionFrom: connection.TokenStatusConnected, ConnectionTo: connection.TokenStatusNeedsReconnect,
		Reason: "the provider rejected the key (401)", KeyRejected: true,
	})

	recorded, _, err := eventService.ReadNotificationEvents(ctx, eventstore.DAGRunCursor{})
	require.NoError(t, err)
	require.Len(t, recorded, 1)
	assert.Equal(t, eventstore.TypeConnectionNeedsAttention, recorded[0].Type)
	change, err := eventstore.ConnectionChangeFromEvent(recorded[0])
	require.NoError(t, err)
	assert.Equal(t, &eventstore.ConnectionChange{
		Connections: []eventstore.ConnectionName{{Namespace: "ops", Name: "anthropic-main"}},
		Status:      "needs_reconnect", Reason: "the provider rejected the key (401)", KeyRejected: true,
	}, change)
}

// A connect that ends a rejection through a rotation's pending status
// records one connection.restored event.
func TestRecordRestored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	events, err := fileeventstore.New(filepath.Join(t.TempDir(), "events"))
	require.NoError(t, err)
	eventService := eventstore.New(events)
	recorder := statusevent.New(statusevent.Config{Events: func(string) *eventstore.Service { return eventService }})

	recorder.Record(ctx, broker.StatusChange{
		Connection: connection.Key{Namespace: "ops", Name: "docs"}, ConnectionID: "conn-1",
		ConnectionFrom: connection.TokenStatusPending, ConnectionTo: connection.TokenStatusConnected, Restored: true,
	})

	recorded, _, err := eventService.ReadNotificationEvents(ctx, eventstore.DAGRunCursor{})
	require.NoError(t, err)
	require.Len(t, recorded, 1)
	assert.Equal(t, eventstore.TypeConnectionRestored, recorded[0].Type)
}
