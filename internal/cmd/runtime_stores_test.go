// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/inventory"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/secret"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
	notificationservice "github.com/dagucloud/dagu/v2/internal/service/notification"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With namespaces on, the runs of two namespaces that hold a secret, profile
// defaults, and a profile of the same names each resolve their own
// namespace's values, whatever workspace a run names.
func TestRuntimeStoresResolveInNamespace(t *testing.T) {
	t.Parallel()

	cfg := runtimeStoresConfig(t)
	server := file.NewServerStores(cfg)
	namespaces := []string{"alpha", "beta"}
	contexts := make(map[string]*Context, len(namespaces))
	for _, name := range namespaces {
		settings, err := file.NewNamespaceSettings(cfg, server, name)
		require.NoError(t, err)
		contexts[name] = &Context{Context: context.Background(), Config: cfg, serverStores: server, settings: settings, namespaceStores: &file.NamespaceStores{NamespaceSettings: settings}}
		seedRuntimeSettings(t, contexts[name].runtimeStores(), name)
	}

	for _, name := range namespaces {
		ctx := contexts[name]
		stores := ctx.runtimeStores()
		value, err := stores.SecretResolver.ResolveReference(ctx, secretref.Ref{Name: "TOKEN", Ref: "api/token"})
		require.NoError(t, err)
		assert.Equal(t, name+"-token", value)

		resolved, err := stores.ProfileResolver.ResolveRuntime(ctx, profile.RuntimeRequest{ProfileName: "prod", Workspace: "ops"})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"TIER": name}, resolved.Defaults.Variables)
		assert.Equal(t, map[string]string{"PROFILE_TOKEN": name + "-profile"}, resolved.Selected.Secrets)
	}
}

// While namespaces are on, the status change of a connection of namespace ops
// is recorded in ops's event store, so ops's notification monitor sends it
// through ops's routes and the default namespace's routes never see it. The
// notification connection's change stays in the default namespace's store
// and goes through its routes.
func TestConnectionEventsInNamespace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cfg := runtimeStoresConfig(t)
	cfg.EventStore.Enabled = true
	server := file.NewServerStores(cfg)
	eventDir := func(name string) string {
		paths, err := file.NamespaceStorePaths(cfg, name)
		require.NoError(t, err)
		return paths.EventStoreDir
	}
	c := &Context{Context: ctx, Config: cfg, serverStores: server, namespace: namespace.Namespace{Name: namespace.DefaultName},
		connectionEvents: newEventService(ctx, cfg, eventDir(namespace.DefaultName))}
	recorder := c.connectionStatusRecorder(eventstore.SourceServiceCoordinator)
	for _, key := range []connection.Key{{Workspace: "ops", Name: "mail"}, {Name: "notify"}} {
		recorder.Record(ctx, broker.StatusChange{Connection: key, ConnectionID: key.Name,
			ConnectionFrom: connection.TokenStatusConnected, ConnectionTo: connection.TokenStatusNeedsReconnect})
	}

	// Each namespace routes connection events to a webhook of its own.
	routed := map[string][]string{}
	for _, name := range []string{namespace.DefaultName, "ops"} {
		settings, err := file.NewNamespaceSettings(cfg, server, name)
		require.NoError(t, err)
		store, err := settings.NotificationStore()
		require.NoError(t, err)
		channel, err := notificationmodel.NormalizeChannel(&notificationmodel.Channel{
			ID: name + "-hook", Name: name + " hook", Type: notificationmodel.ProviderWebhook, Enabled: true,
			Webhook: &notificationmodel.WebhookTarget{URL: "https://93.184.216.34/" + name},
		}, "tester")
		require.NoError(t, err)
		require.NoError(t, store.SaveChannel(ctx, channel))
		svc := notificationservice.New(store, nil, notificationservice.WithNamespacesEnabled(true), notificationservice.WithNamespace(name))
		_, err = svc.SaveRouteSet(ctx, &notificationmodel.RouteSet{Scope: notificationmodel.RouteScopeGlobal, Enabled: true,
			Routes: []notificationmodel.Route{{ID: name + "-route", ChannelID: name + "-hook", Enabled: true,
				Events: []eventstore.EventType{eventstore.TypeConnectionNeedsAttention}}}}, "tester")
		require.NoError(t, err)
		for _, change := range recordedConnectionChanges(t, eventDir(name)) {
			event := chatbridge.NotificationEvent{Key: change.Connections[0].Key(), Type: eventstore.TypeConnectionNeedsAttention, Connection: change}
			if len(svc.NotificationDestinationsForEvent(event)) > 0 {
				routed[name] = append(routed[name], event.Key)
			}
		}
	}
	assert.Equal(t, map[string][]string{namespace.DefaultName: {".notification/notify"}, "ops": {"ops/mail"}}, routed)
}

// While namespaces are off, a workspace's connection reports in the default
// namespace's store, whose workspace routes send it.
func TestConnectionEventsWithoutNamespaces(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cfg := runtimeStoresConfig(t)
	cfg.NamespacesEnabled = false
	cfg.EventStore.Enabled = true
	dir := t.TempDir()
	c := &Context{Context: ctx, Config: cfg, serverStores: file.NewServerStores(cfg), connectionEvents: newEventService(ctx, cfg, dir)}
	c.connectionStatusRecorder(eventstore.SourceServiceCLI).Record(ctx, broker.StatusChange{
		Connection: connection.Key{Workspace: "ops", Name: "mail"}, ConnectionID: "mail",
		ConnectionFrom: connection.TokenStatusConnected, ConnectionTo: connection.TokenStatusNeedsReconnect,
	})

	changes := recordedConnectionChanges(t, dir)
	require.Len(t, changes, 1)
	assert.Equal(t, []eventstore.ConnectionName{{Workspace: "ops", Name: "mail"}}, changes[0].Connections)
}

// recordedConnectionChanges commits the events in the event store at dir
// and returns the connection changes it holds.
func recordedConnectionChanges(t *testing.T, dir string) []*eventstore.ConnectionChange {
	t.Helper()
	ctx := context.Background()
	collector, err := fileeventstore.NewCollector(dir, 0)
	require.NoError(t, err)
	require.NoError(t, collector.DrainOnce(ctx))
	store, err := fileeventstore.New(dir)
	require.NoError(t, err)
	result, err := store.Query(ctx, eventstore.QueryFilter{Kind: eventstore.KindConnection})
	require.NoError(t, err)
	changes := make([]*eventstore.ConnectionChange, 0, len(result.Entries))
	for _, event := range result.Entries {
		change, err := eventstore.ConnectionChangeFromEvent(event)
		require.NoError(t, err)
		changes = append(changes, change)
	}
	return changes
}

// runtimeStoresConfig returns a config with namespaces on and its paths in a
// temporary directory.
func runtimeStoresConfig(t *testing.T) *config.Config {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{NamespacesEnabled: true}
	cfg.Paths.DAGsDir = filepath.Join(root, "dags")
	cfg.Paths.NamespacesDir = filepath.Join(root, "namespaces")
	cfg.Paths.DataDir = filepath.Join(root, "data")
	return cfg
}

// seedRuntimeSettings gives a namespace the secret api/token, the profile
// default TIER, and the profile prod with the secret PROFILE_TOKEN, each
// with a value that names the namespace.
func seedRuntimeSettings(t *testing.T, stores executionStores, name string) {
	t.Helper()
	ctx := context.Background()
	require.NotNil(t, stores.SecretStore)
	require.NotNil(t, stores.ProfileStore)

	sec, err := secret.New(secret.CreateInput{Ref: "api/token", ProviderType: secret.ProviderDaguManaged}, time.Now())
	require.NoError(t, err)
	require.NoError(t, stores.SecretStore.Create(ctx, sec, &secret.WriteValueInput{Value: name + "-token"}))

	defaults, err := profile.NewInherited(profile.GlobalInheritedRef(), profile.InheritedCreateInput{}, time.Now())
	require.NoError(t, err)
	require.NoError(t, defaults.SetVariable("TIER", name, "test", time.Now()))
	require.NoError(t, stores.ProfileStore.Create(ctx, defaults))

	prod, err := profile.New(profile.CreateInput{Name: "prod"}, time.Now())
	require.NoError(t, err)
	require.NoError(t, stores.ProfileStore.Create(ctx, prod))
	_, err = profile.NewManager(stores.ProfileStore, stores.SecretStore).SetSecret(ctx, prod, "PROFILE_TOKEN", name+"-profile", "test")
	require.NoError(t, err)
}

// Every run matches the server-wide worker nodes beside its namespace's
// inventory nodes: the default namespace's, a library DAG's, and another
// namespace's, since each can go to a worker.
func TestRuntimeStoresWorkerNodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cfg := runtimeStoresConfig(t)
	cfg.Paths.AltDAGsDir = filepath.Join(filepath.Dir(cfg.Paths.DAGsDir), "library")
	libraryDAG := filepath.Join(cfg.Paths.AltDAGsDir, "etl.yaml")
	require.NoError(t, os.MkdirAll(cfg.Paths.AltDAGsDir, 0o750))
	require.NoError(t, os.WriteFile(libraryDAG, []byte("steps:\n  - run: echo etl\n"), 0o600))
	server := file.NewServerStores(cfg)
	workers, err := server.WorkerNodeStore()
	require.NoError(t, err)
	require.NoError(t, workers.Record(ctx, inventory.WorkerNode{Name: "gw-1", Host: "gw.tokyo", Labels: ir.NewLabels([]string{"web"}), Online: true}))

	defaults, err := file.NewNamespaceStores(ctx, cfg, server, namespace.Namespace{Name: namespace.DefaultName}, file.NamespaceStoreOptions{})
	require.NoError(t, err)
	library, err := defaults.RunStores(ctx, libraryDAG)
	require.NoError(t, err)
	require.True(t, library.InLibrary())
	weather, err := file.NewNamespaceSettings(cfg, server, "weather")
	require.NoError(t, err)

	for _, tc := range []struct {
		name      string
		namespace string
		stores    *file.NamespaceStores
		want      []string
	}{
		{name: "default", namespace: namespace.DefaultName, stores: defaults, want: []string{"gw-1", "web01"}},
		{name: "library", namespace: namespace.DefaultName, stores: library, want: []string{"gw-1", "web01"}},
		{name: "other namespace", namespace: "weather", stores: &file.NamespaceStores{NamespaceSettings: weather}, want: []string{"gw-1", "web01"}},
	} {
		c := &Context{Context: ctx, Config: cfg, serverStores: server, settings: tc.stores.NamespaceSettings,
			namespaceStores: tc.stores, namespace: namespace.Namespace{Name: tc.namespace}}
		stores := c.runtimeStores()
		// A library DAG runs with its namespace's settings, so it reads the
		// default namespace's inventory.
		if tc.name != "library" {
			_, err := stores.Inventory.Create(ctx, inventory.Inventory{Name: "fleet", Nodes: []inventory.Node{
				{Name: "web01", Host: "10.0.1.11", Labels: []string{"web"}},
			}})
			require.NoError(t, err, tc.name)
		}

		matched, err := stores.Nodes.Select(ctx, "web")
		require.NoError(t, err)
		named, err := stores.Nodes.Named(ctx, []string{"gw-1", "web01"})
		require.NoError(t, err)
		for _, nodes := range [][]inventory.ResolvedNode{matched, named} {
			names := make([]string, len(nodes))
			for i, node := range nodes {
				names[i] = node.Name
			}
			assert.Equal(t, tc.want, names, tc.name)
		}
	}
}
