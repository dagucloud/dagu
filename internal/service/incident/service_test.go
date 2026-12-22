// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package incident

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/eventstore"
	incidentmodel "github.com/dagucloud/dagu/v2/internal/incident"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
	"github.com/dagucloud/dagu/v2/internal/testutil"
)

func TestServiceNotificationDestinationsUseDAGWorkspaceGlobalInheritance(t *testing.T) {
	store := newMemoryStore(t)
	globalProvider := store.saveProvider(t, "Global", incidentmodel.ProviderPagerDuty)
	workspaceProvider := store.saveProvider(t, "Workspace", incidentmodel.ProviderPagerDuty)
	dagProvider := store.saveProvider(t, "DAG", incidentmodel.ProviderPagerDuty)
	globalSet := store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:   incidentmodel.PolicyScopeGlobal,
		Enabled: true,
		Policies: []incidentmodel.Policy{{
			ProviderID: globalProvider.ID,
			Enabled:    true,
		}},
	})
	workspaceSet := store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:         incidentmodel.PolicyScopeWorkspace,
		Workspace:     "ops",
		Enabled:       true,
		InheritParent: false,
		Policies: []incidentmodel.Policy{{
			ProviderID: workspaceProvider.ID,
			Enabled:    true,
		}},
	})
	dagSet := store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:         incidentmodel.PolicyScopeDAG,
		DAGName:       "daily-file",
		Enabled:       true,
		InheritParent: false,
		Policies: []incidentmodel.Policy{{
			ProviderID: dagProvider.ID,
			Enabled:    true,
		}},
	})
	svc := New(store)
	event := failedEvent("daily", "run-1")
	event.DAGFile = "daily-file"
	event.Status.Labels = []string{"workspace=ops"}

	destinations := svc.NotificationDestinationsForEvent(event)
	require.Len(t, destinations, 1)
	assert.Equal(t, dagSet.Policies[0].ID, parsePolicyDestinationID(destinations[0]).PolicyID)

	require.NoError(t, store.DeletePolicySet(context.Background(), incidentmodel.PolicyScopeDAG, "", "daily-file"))
	destinations = svc.NotificationDestinationsForEvent(event)
	require.Len(t, destinations, 1)
	assert.Equal(t, workspaceSet.Policies[0].ID, parsePolicyDestinationID(destinations[0]).PolicyID)

	workspaceSet.InheritParent = true
	store.savePolicySet(t, workspaceSet)
	destinations = svc.NotificationDestinationsForEvent(event)
	require.Len(t, destinations, 1)
	assert.Equal(t, globalSet.Policies[0].ID, parsePolicyDestinationID(destinations[0]).PolicyID)

	event.Status.Labels = []string{"workspace=ops", "workspace=engineering"}
	assert.Empty(t, svc.NotificationDestinationsForEvent(event))
}

// While namespaces are on, a DAG's policy set inherits its namespace's policies
// alone: the policy set of the workspace its label names, which would stop
// that inheritance while namespaces are off, is passed over.
func TestServiceNamespacesSkipWorkspacePolicies(t *testing.T) {
	store := newMemoryStore(t)
	namespaceProvider := store.saveProvider(t, "Namespace", incidentmodel.ProviderPagerDuty)
	workspaceProvider := store.saveProvider(t, "Workspace", incidentmodel.ProviderPagerDuty)
	dagProvider := store.saveProvider(t, "DAG", incidentmodel.ProviderPagerDuty)
	namespaceSet := store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:    incidentmodel.PolicyScopeGlobal,
		Enabled:  true,
		Policies: []incidentmodel.Policy{{ProviderID: namespaceProvider.ID, Enabled: true}},
	})
	store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:     incidentmodel.PolicyScopeWorkspace,
		Workspace: "ops",
		Enabled:   true,
		Policies:  []incidentmodel.Policy{{ProviderID: workspaceProvider.ID, Enabled: true}},
	})
	dagSet := store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:    incidentmodel.PolicyScopeDAG,
		DAGName:  "daily",
		Enabled:  true,
		Policies: []incidentmodel.Policy{{ProviderID: dagProvider.ID, Enabled: true}},
	})
	svc := New(store, WithNamespacesEnabled(true))
	event := failedEvent("daily", "run-1")
	event.Status.Labels = []string{"workspace=ops"}

	destinations := svc.NotificationDestinationsForEvent(event)
	require.Len(t, destinations, 1)
	assert.Equal(t, dagSet.Policies[0].ID, parsePolicyDestinationID(destinations[0]).PolicyID)

	dagSet.InheritParent = true
	store.savePolicySet(t, dagSet)
	destinations = svc.NotificationDestinationsForEvent(event)
	require.Len(t, destinations, 1)
	assert.Equal(t, namespaceSet.Policies[0].ID, parsePolicyDestinationID(destinations[0]).PolicyID)
}

func TestServiceSuppressesFailureIncidentUntilAutoRetriesAreExhausted(t *testing.T) {
	store := newMemoryStore(t)
	provider := store.saveProvider(t, "PagerDuty", incidentmodel.ProviderPagerDuty)
	store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:   incidentmodel.PolicyScopeGlobal,
		Enabled: true,
		Policies: []incidentmodel.Policy{{
			ProviderID: provider.ID,
			Enabled:    true,
		}},
	})
	svc := New(store)
	event := failedEvent("daily", "run-1")
	event.Status.AutoRetryCount = 1
	event.Status.AutoRetryLimit = 3

	assert.Empty(t, svc.NotificationDestinationsForEvent(event))

	unsettled := failedEvent("daily", "run-2")
	unsettled.Status.AutoRetryCount = 1
	unsettled.Status.AutoRetryLimit = 3
	unsettled.Status.Nodes = []*ir.Node{
		{Step: ir.Step{Name: "act"}, Status: ir.NodeFailed, Unsettled: true},
	}
	assert.NotEmpty(t, svc.NotificationDestinationsForEvent(unsettled))

	event.Status.AutoRetryCount = 3
	assert.NotEmpty(t, svc.NotificationDestinationsForEvent(event))
}

func TestServicePagerDutyTriggerAndResolvePayloads(t *testing.T) {
	var requests []map[string]any
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, incidentmodel.PagerDutyEventsAPIEndpoint, req.URL.String())
		require.Equal(t, "application/json", req.Header.Get("Content-Type"))
		defer func() { _ = req.Body.Close() }()
		var payload map[string]any
		require.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
		requests = append(requests, payload)
		return &http.Response{
			StatusCode: http.StatusAccepted,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{}`)),
		}, nil
	})}

	store := newMemoryStore(t)
	provider := store.saveProvider(t, "PagerDuty", incidentmodel.ProviderPagerDuty)
	policySet := store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:         incidentmodel.PolicyScopeDAG,
		DAGName:       "daily-file",
		Enabled:       true,
		InheritParent: false,
		Policies: []incidentmodel.Policy{{
			ProviderID:          provider.ID,
			Enabled:             true,
			Severity:            incidentmodel.SeverityCritical,
			ResolveOnRecovery:   true,
			DedupKeyTemplate:    "broken:{{run.id}}",
			MessageTemplate:     "Dagu {{dag.name}} {{run.status}}",
			DescriptionTemplate: "Run {{run.id}} failed",
		}},
	})
	svc := New(store, WithHTTPClient(client), WithPublicURL("https://dagu.example.com/workflows"))
	failure := failedEvent("daily", "run-1")
	failure.DAGFile = "daily-file"
	destinations := svc.NotificationDestinationsForEvent(failure)
	require.Len(t, destinations, 1)

	ok := svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{failure},
	}, false)
	require.True(t, ok)

	recovery := failure
	recovery.Type = eventstore.TypeDAGRunPartiallySucceeded
	recovery.Status = cloneStatus(failure.Status)
	recovery.Status.Status = ir.PartiallySucceeded
	recovery.Status.Error = ""
	ok = svc.FlushNotificationBatch(context.Background(), policyDestinationID(policySet, policySet.Policies[0].ID), chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{recovery},
	}, false)
	require.True(t, ok)

	require.Len(t, requests, 2)
	expectedDedupKey := svc.dedupKey(provider.ID, failure)
	assert.Equal(t, provider.PagerDuty.RoutingKey, requests[0]["routing_key"])
	assert.Equal(t, "trigger", requests[0]["event_action"])
	assert.Equal(t, expectedDedupKey, requests[0]["dedup_key"])
	triggerPayload, ok := requests[0]["payload"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Dagu daily failed", triggerPayload["summary"])
	assert.Equal(t, "Dagu", triggerPayload["source"])
	assert.Equal(t, "critical", triggerPayload["severity"])
	customDetails, ok := triggerPayload["custom_details"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "https://dagu.example.com/workflows/dag-runs/daily/run-1", customDetails["runUrl"])

	assert.Equal(t, provider.PagerDuty.RoutingKey, requests[1]["routing_key"])
	assert.Equal(t, "resolve", requests[1]["event_action"])
	assert.Equal(t, expectedDedupKey, requests[1]["dedup_key"])
	assert.NotContains(t, requests[1], "payload")
}

func TestServiceResolvesOpenIncidentAfterRoutingIsDisabled(t *testing.T) {
	var requests []map[string]any
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer func() { _ = req.Body.Close() }()
		var payload map[string]any
		require.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
		requests = append(requests, payload)
		return &http.Response{
			StatusCode: http.StatusAccepted,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{}`)),
		}, nil
	})}

	store := newMemoryStore(t)
	provider := store.saveProvider(t, "PagerDuty", incidentmodel.ProviderPagerDuty)
	policySet := store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:   incidentmodel.PolicyScopeGlobal,
		Enabled: true,
		Policies: []incidentmodel.Policy{{
			ID:                  "old-policy",
			ProviderID:          provider.ID,
			Enabled:             true,
			ResolveOnRecovery:   true,
			DedupKeyTemplate:    "dagu:{{dag.name}}",
			MessageTemplate:     "Dagu {{dag.name}} failed",
			DescriptionTemplate: "Run {{run.id}} failed",
		}},
	})
	svc := New(store, WithHTTPClient(client))
	failure := failedEvent("daily", "run-1")

	destinations := svc.NotificationDestinationsForEvent(failure)
	require.Len(t, destinations, 1)
	require.True(t, svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{failure},
	}, false))

	policySet.Enabled = false
	policySet.Policies = nil
	store.savePolicySet(t, policySet)
	success := failure
	success.Type = eventstore.TypeDAGRunSucceeded
	success.Status = cloneStatus(failure.Status)
	success.Status.Status = ir.Succeeded
	success.Status.Error = ""

	destinations = svc.NotificationDestinationsForEvent(success)
	require.Len(t, destinations, 1)
	require.True(t, svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{success},
	}, false))

	require.Len(t, requests, 2)
	assert.Equal(t, "trigger", requests[0]["event_action"])
	assert.Equal(t, "resolve", requests[1]["event_action"])
	assert.Equal(t, requests[0]["dedup_key"], requests[1]["dedup_key"])
}

// A backfill run of an old slot says nothing about a DAG's live state: its
// failure opens no incident, and its success resolves none.
func TestServiceIgnoresBackfillRuns(t *testing.T) {
	store := newMemoryStore(t)
	provider := store.saveProvider(t, "PagerDuty", incidentmodel.ProviderPagerDuty)
	store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:   incidentmodel.PolicyScopeGlobal,
		Enabled: true,
		Policies: []incidentmodel.Policy{{
			ProviderID:        provider.ID,
			Enabled:           true,
			ResolveOnRecovery: true,
		}},
	})
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = req.Body.Close()
		return &http.Response{StatusCode: http.StatusAccepted, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	svc := New(store, WithHTTPClient(client))

	live := failedEvent("daily", "run-1")
	destinations := svc.NotificationDestinationsForEvent(live)
	require.Len(t, destinations, 1)
	require.True(t, svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{live},
	}, false))

	backfillFailure := failedEvent("daily", "backfill-1a2b3c4d-0-20261001T020000Z")
	backfillFailure.Status.BackfillID = "1a2b3c4d"
	assert.Empty(t, svc.NotificationDestinationsForEvent(backfillFailure), "a failed backfill run opens no incident")

	backfillSuccess := backfillFailure
	backfillSuccess.Type = eventstore.TypeDAGRunSucceeded
	backfillSuccess.Status = cloneStatus(backfillFailure.Status)
	backfillSuccess.Status.Status = ir.Succeeded
	assert.Empty(t, svc.NotificationDestinationsForEvent(backfillSuccess), "a backfill run leaves the live incident open")
}

// While namespaces are on, a malformed workspace label is an ordinary label:
// a failure of its run opens an incident, and its recovery resolves it.
// While namespaces are off, the label stops both.
func TestServiceNamespacesIgnoreMalformedWorkspaceLabel(t *testing.T) {
	store := newMemoryStore(t)
	provider := store.saveProvider(t, "PagerDuty", incidentmodel.ProviderPagerDuty)
	store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:    incidentmodel.PolicyScopeGlobal,
		Enabled:  true,
		Policies: []incidentmodel.Policy{{ProviderID: provider.ID, Enabled: true, ResolveOnRecovery: true}},
	})
	var actions []string
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer func() { _ = req.Body.Close() }()
		var payload map[string]any
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		actions = append(actions, fmt.Sprint(payload["event_action"]))
		return &http.Response{StatusCode: http.StatusAccepted, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	failure := failedEvent("daily", "run-1")
	failure.Status.Labels = []string{"workspace=ops", "workspace=engineering"}
	recovery := failure
	recovery.Type = eventstore.TypeDAGRunSucceeded
	recovery.Status = cloneStatus(failure.Status)
	recovery.Status.Status = ir.Succeeded

	assert.Empty(t, New(store, WithHTTPClient(client)).NotificationDestinationsForEvent(failure))

	svc := New(store, WithHTTPClient(client), WithNamespacesEnabled(true))
	for _, event := range []chatbridge.NotificationEvent{failure, recovery} {
		destinations := svc.NotificationDestinationsForEvent(event)
		require.Len(t, destinations, 1, event.Type)
		require.True(t, svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
			Events: []chatbridge.NotificationEvent{event},
		}, false))
	}
	assert.Equal(t, []string{"trigger", "resolve"}, actions)
}

func TestMonitorKeepsIncidentRecoveryWithinWorkspace(t *testing.T) {
	var (
		requestsMu sync.Mutex
		requests   []map[string]any
	)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer func() { _ = req.Body.Close() }()
		var payload map[string]any
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		requestsMu.Lock()
		requests = append(requests, payload)
		requestsMu.Unlock()
		return &http.Response{
			StatusCode: http.StatusAccepted,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{}`)),
		}, nil
	})}

	store := newMemoryStore(t)
	provider := store.saveProvider(t, "PagerDuty", incidentmodel.ProviderPagerDuty)
	const (
		opsDedupKey         = "ops-dedup-key"
		engineeringDedupKey = "engineering-dedup-key"
	)
	saveOpenState := func(workspace, dedupKey string) {
		state, err := incidentmodel.NormalizeState(&incidentmodel.IncidentState{
			ProviderID: provider.ID,
			PolicyID:   workspace + "-policy",
			Workspace:  workspace,
			DAGName:    "daily",
			DedupKey:   dedupKey,
			Status:     incidentmodel.IncidentStatusOpen,
		})
		require.NoError(t, err)
		require.NoError(t, store.SaveState(context.Background(), state))
	}
	saveOpenState("ops", opsDedupKey)
	saveOpenState("engineering", engineeringDedupKey)

	svc := New(store, WithHTTPClient(client))
	success := failedEvent("daily", "run-1")
	success.Type = eventstore.TypeDAGRunSucceeded
	success.Status.Status = ir.Succeeded
	success.Status.Error = ""
	success.Status.Labels = []string{"workspace=engineering"}
	success.DAGFile = "daily-file"
	require.Equal(t, []string{stateDestinationID(provider.ID, engineeringDedupKey)}, svc.NotificationDestinationsForEvent(success))

	eventStore := newMonitorEventStore()
	saved := make(chan incidentmodel.IncidentState, 8)
	store.watchSaves(saved)
	eventService := eventstore.New(eventStore)
	cfg := chatbridge.DefaultNotificationMonitorConfig()
	cfg.PollInterval = 5 * time.Millisecond
	cfg.SuccessWindow = 5 * time.Millisecond
	cfg.UrgentWindow = 5 * time.Millisecond
	cfg.SeenEvictInterval = time.Hour
	monitor := chatbridge.NewNotificationMonitor(
		eventService,
		nil,
		nil,
		svc,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cfg,
	)
	stopMonitor := testutil.StartContextRunner(t, monitor)
	defer stopMonitor()
	// Events emitted before the monitor captures its starting cursor are
	// skipped, so the event waits for that.
	receive(t, eventStore.started, "the monitor to start")

	require.NoError(t, eventService.Emit(context.Background(), eventstore.NewDAGRunEvent(
		eventstore.Source{Service: eventstore.SourceServiceServer, Instance: "test"},
		eventstore.TypeDAGRunSucceeded,
		success.Status,
		map[string]any{eventstore.DAGFileNameDataKey: "daily-file"},
	)))

	var engineeringState incidentmodel.IncidentState
	for engineeringState.DedupKey != engineeringDedupKey || engineeringState.Status != incidentmodel.IncidentStatusResolved {
		engineeringState = receive(t, saved, "the resolved engineering incident")
	}
	store.watchSaves(nil)
	assert.Equal(t, "engineering-policy", engineeringState.PolicyID)
	opsState, err := store.GetState(context.Background(), provider.ID, opsDedupKey)
	require.NoError(t, err)
	assert.Equal(t, incidentmodel.IncidentStatusOpen, opsState.Status)

	requestsMu.Lock()
	recordedRequests := append([]map[string]any(nil), requests...)
	requestsMu.Unlock()
	require.Len(t, recordedRequests, 1)
	request := recordedRequests[0]
	assert.Equal(t, "resolve", request["event_action"])
	assert.Equal(t, engineeringDedupKey, request["dedup_key"])

	require.True(t, svc.FlushNotificationBatch(context.Background(), stateDestinationID(provider.ID, opsDedupKey), chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{success},
	}, false))
	opsState, err = store.GetState(context.Background(), provider.ID, opsDedupKey)
	require.NoError(t, err)
	assert.Equal(t, incidentmodel.IncidentStatusOpen, opsState.Status)
}

func TestServiceReopenedIncidentUsesFreshOpenedAt(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusAccepted,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{}`)),
		}, nil
	})}

	store := newMemoryStore(t)
	provider := store.saveProvider(t, "PagerDuty", incidentmodel.ProviderPagerDuty)
	store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:   incidentmodel.PolicyScopeGlobal,
		Enabled: true,
		Policies: []incidentmodel.Policy{{
			ID:                "pagerduty-policy",
			ProviderID:        provider.ID,
			Enabled:           true,
			ResolveOnRecovery: true,
			DedupKeyTemplate:  "dagu:{{dag.name}}",
		}},
	})
	svc := New(store, WithHTTPClient(client))
	failure := failedEvent("daily", "run-1")
	destinations := svc.NotificationDestinationsForEvent(failure)
	require.Len(t, destinations, 1)
	require.True(t, svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{failure},
	}, false))
	dedupKey := svc.dedupKey(provider.ID, failure)
	state, err := store.GetState(context.Background(), provider.ID, dedupKey)
	require.NoError(t, err)
	firstOpenedAt := state.OpenedAt

	success := failure
	success.Type = eventstore.TypeDAGRunSucceeded
	success.Status = cloneStatus(failure.Status)
	success.Status.Status = ir.Succeeded
	success.Status.Error = ""
	require.True(t, svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{success},
	}, false))

	time.Sleep(time.Millisecond)
	reopenedAfter := time.Now().UTC()
	secondFailure := failedEvent("daily", "run-2")
	require.True(t, svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{secondFailure},
	}, false))

	state, err = store.GetState(context.Background(), provider.ID, dedupKey)
	require.NoError(t, err)
	assert.Equal(t, incidentmodel.IncidentStatusOpen, state.Status)
	assert.True(t, state.OpenedAt.After(firstOpenedAt), "reopened incident should not keep the original open timestamp")
	assert.False(t, state.OpenedAt.Before(reopenedAfter), "reopened incident should use the new failure timestamp")
}

func TestServiceSolarWindsTriggerAndResolvePayloads(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { _ = r.Body.Close() }()
		var payload map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
		requests = append(requests, payload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"request_id":"req-1","incident_id":"inc-1","event_id":"returned-event"}`))
	}))
	defer server.Close()

	store := newMemoryStore(t)
	provider, err := incidentmodel.NormalizeProvider(&incidentmodel.Provider{
		Name:    "SolarWinds",
		Type:    incidentmodel.ProviderSolarWindsIncidentResponse,
		Enabled: true,
		SolarWinds: &incidentmodel.SolarWindsProvider{
			WebhookURL:          server.URL,
			AllowInsecureHTTP:   true,
			AllowPrivateNetwork: true,
		},
	}, "user-1")
	require.NoError(t, err)
	require.NoError(t, store.SaveProvider(context.Background(), provider))
	policySet := store.savePolicySet(t, &incidentmodel.PolicySet{
		Scope:   incidentmodel.PolicyScopeGlobal,
		Enabled: true,
		Policies: []incidentmodel.Policy{{
			ProviderID:          provider.ID,
			Enabled:             true,
			Severity:            incidentmodel.SeverityCritical,
			ResolveOnRecovery:   true,
			DedupKeyTemplate:    "dagu:{{dag.name}}",
			MessageTemplate:     "Dagu {{dag.name}} {{run.status}}",
			DescriptionTemplate: "Run {{run.id}}: {{run.error}}\n{{run.url}}",
		}},
	})
	svc := New(store, WithPublicURL("https://dagu.example.com/workflows"))
	failure := failedEvent("daily", "run-1")
	destinations := svc.NotificationDestinationsForEvent(failure)
	require.Len(t, destinations, 1)

	ok := svc.FlushNotificationBatch(context.Background(), destinations[0], chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{failure},
	}, false)
	require.True(t, ok)

	success := failure
	success.Type = eventstore.TypeDAGRunSucceeded
	success.Status = cloneStatus(failure.Status)
	success.Status.Status = ir.Succeeded
	success.Status.Error = ""
	ok = svc.FlushNotificationBatch(context.Background(), policyDestinationID(policySet, policySet.Policies[0].ID), chatbridge.NotificationBatch{
		Events: []chatbridge.NotificationEvent{success},
	}, false)
	require.True(t, ok)

	require.Len(t, requests, 2)
	expectedDedupKey := svc.dedupKey(provider.ID, failure)
	assert.Equal(t, "trigger", requests[0]["status"])
	assert.Equal(t, expectedDedupKey, requests[0]["event_id"])
	assert.Equal(t, "Dagu daily failed", requests[0]["message"])
	assert.Contains(t, requests[0]["description"], "Run run-1: boom")
	assert.Contains(t, requests[0]["description"], "https://dagu.example.com/workflows/dag-runs/daily/run-1")
	assert.Equal(t, "resolve", requests[1]["status"])
	assert.Equal(t, expectedDedupKey, requests[1]["event_id"])
	assert.NotContains(t, requests[1], "message")
	assert.NotContains(t, requests[1], "description")
}

// Run links name the run's namespace only while namespaces are on, so links
// stay as they were while namespaces are off.
func TestIncidentRunLinksNamespace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		opts    []Option
		wantURL string
	}{
		{
			name:    "NamespacesOff",
			opts:    []Option{WithNamespace("p-1", "ops team")},
			wantURL: "https://dagu.example.com/dag-runs/daily/run-1",
		},
		{
			name:    "NamespacesOnWithoutNamespace",
			opts:    []Option{WithNamespacesEnabled(true)},
			wantURL: "https://dagu.example.com/dag-runs/daily/run-1",
		},
		{
			name:    "NamespacesOn",
			opts:    []Option{WithNamespacesEnabled(true), WithNamespace("p-1", "ops team")},
			wantURL: "https://dagu.example.com/dag-runs/daily/run-1?namespace=ops+team",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			svc := New(nil, append([]Option{WithPublicURL("https://dagu.example.com")}, tt.opts...)...)
			event := failedEvent("daily", "run-1")
			assert.Equal(t, tt.wantURL, incidentCustomDetails(event, svc.runLinks())["runUrl"])
			assert.Equal(t, tt.wantURL, renderIncidentTemplate("{{run.url}}", event, svc.runLinks()))
		})
	}
}

// A DAG name can repeat across namespaces, so while namespaces are on, the
// dedup key of an incident in a namespace other than the default one names
// the namespace's ID, which a rename keeps. The default namespace's keys, and
// every key while namespaces are off, stay those that v2 sent.
func TestIncidentDedupKeyNamespace(t *testing.T) {
	t.Parallel()

	const v2Key = "dagu:v1:44bc243c79d93e2b0c71757a91a31449"
	key := func(opts ...Option) string {
		event := failedEvent("daily", "run-1")
		event.Status.Labels = []string{"workspace=ops"}
		return New(nil, opts...).dedupKey("pd-1", event)
	}

	assert.Equal(t, v2Key, key(WithNamespace("p-1", "payments")))
	assert.Equal(t, v2Key, key(WithNamespacesEnabled(true), WithNamespace("p-0", "default")))
	payments := key(WithNamespacesEnabled(true), WithNamespace("p-1", "payments"))
	assert.NotEqual(t, v2Key, payments)
	assert.NotEqual(t, payments, key(WithNamespacesEnabled(true), WithNamespace("p-2", "infra")))
	assert.Equal(t, payments, key(WithNamespacesEnabled(true), WithNamespace("p-1", "billing")))
}

// A step failure leaves the run-level error empty; incident text and details
// must fall back to the failed step's error instead of rendering blank.
func TestIncidentRunErrorFromFailedStep(t *testing.T) {
	t.Parallel()

	event := failedEvent("daily", "run-1")
	event.Status.Error = ""
	event.Status.Nodes = []*ir.Node{{
		Step:   ir.Step{Name: "fetch"},
		Status: ir.NodeFailed,
		Error:  "exit status 11",
	}}

	description := renderIncidentTemplate(incidentmodel.DefaultDescriptionTemplate, event, runLinks{})
	assert.Equal(t, "Run run-1 finished with status failed.\n\nfetch: exit status 11", description)
	assert.Equal(t, "fetch: exit status 11", incidentCustomDetails(event, runLinks{})["error"])
}

// A message template that renders step errors can exceed the Events API v2
// summary limit, so the summary must be cut to fit.
func TestPagerDutySummaryFitsLimit(t *testing.T) {
	t.Parallel()

	var summary string
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer func() { _ = req.Body.Close() }()
		var body struct {
			Payload struct {
				Summary string `json:"summary"`
			} `json:"payload"`
		}
		require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
		summary = body.Payload.Summary
		return &http.Response{
			StatusCode: http.StatusAccepted,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{}`)),
		}, nil
	})}
	svc := New(newMemoryStore(t), WithHTTPClient(client))
	provider := &incidentmodel.Provider{PagerDuty: &incidentmodel.PagerDutyProvider{RoutingKey: "routing-key"}}
	policy := incidentmodel.Policy{MessageTemplate: "{{dag.name}} failed: {{run.error}}"}
	event := failedEvent("daily", "run-1")
	event.Status.Error = ""
	event.Status.Nodes = []*ir.Node{{
		Step:   ir.Step{Name: "fetch"},
		Status: ir.NodeFailed,
		Error:  strings.Repeat("é", pagerDutyMaxSummaryLength),
	}}

	_, err := svc.sendPagerDuty(context.Background(), provider, providerActionTrigger, "dedup-key", policy, event)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(summary), pagerDutyMaxSummaryLength)
	assert.True(t, strings.HasPrefix(summary, "daily failed: fetch: é"))
	assert.True(t, strings.HasSuffix(summary, "…"))
}

func failedEvent(dagName, runID string) chatbridge.NotificationEvent {
	now := time.Now().UTC()
	return chatbridge.NotificationEvent{
		Key:        "key:" + dagName + ":" + runID,
		Type:       eventstore.TypeDAGRunFailed,
		ObservedAt: now,
		Status: &ir.DAGRunStatus{
			Name:       dagName,
			DAGRunID:   runID,
			AttemptID:  runID,
			Status:     ir.Failed,
			Error:      "boom",
			StartedAt:  stringutilFormat(now.Add(-time.Minute)),
			FinishedAt: stringutilFormat(now),
		},
	}
}

func cloneStatus(status *ir.DAGRunStatus) *ir.DAGRunStatus {
	if status == nil {
		return nil
	}
	copy := *status
	copy.Labels = append([]string(nil), status.Labels...)
	return &copy
}

func stringutilFormat(t time.Time) string {
	return t.Format(time.RFC3339)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type monitorEventStore struct {
	mu     sync.Mutex
	events []*eventstore.Event
	// started is closed when the monitor first reads the head cursor, which
	// it does once it starts.
	started   chan struct{}
	startOnce sync.Once
}

// receive returns the next value of ch. A stall fails the test, naming what
// it waited for, after 30 seconds, or sooner to stay inside the test
// deadline, so the report and deferred cleanup still run. The limit only
// bounds a stall: the value normally arrives at once.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	limit := 30 * time.Second
	if deadline, ok := t.Deadline(); ok {
		if remaining := time.Until(deadline) - 15*time.Second; remaining > 0 && remaining < limit {
			limit = remaining
		}
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func newMonitorEventStore() *monitorEventStore {
	return &monitorEventStore{started: make(chan struct{})}
}

var _ eventstore.Store = (*monitorEventStore)(nil)
var _ eventstore.NotificationReader = (*monitorEventStore)(nil)

func (s *monitorEventStore) Emit(_ context.Context, event *eventstore.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	return nil
}

func (s *monitorEventStore) Query(context.Context, eventstore.QueryFilter) (*eventstore.QueryResult, error) {
	return &eventstore.QueryResult{}, nil
}

func (s *monitorEventStore) NotificationHeadCursor(context.Context) (eventstore.DAGRunCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.startOnce.Do(func() { close(s.started) })
	return s.cursor(), nil
}

func (s *monitorEventStore) ReadNotificationEvents(_ context.Context, cursor eventstore.DAGRunCursor) ([]*eventstore.Event, eventstore.DAGRunCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := int(cursor.Normalize().CommittedOffsets["events"])
	return append([]*eventstore.Event(nil), s.events[index:]...), s.cursor(), nil
}

func (s *monitorEventStore) cursor() eventstore.DAGRunCursor {
	return eventstore.DAGRunCursor{
		CommittedOffsets: map[string]int64{"events": int64(len(s.events))},
	}
}
