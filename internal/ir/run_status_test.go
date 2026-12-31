// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInitialStatusSnapshotsDAGRetryMetadata(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name:     "retry-dag",
		Queue:    "shared-queue",
		Location: "/tmp/retry-dag.yaml",
		RetryPolicy: &ir.DAGRetryPolicy{
			Limit:       3,
			Interval:    2 * time.Minute,
			Backoff:     2.0,
			MaxInterval: 10 * time.Minute,
		},
	}

	status := ir.InitialStatus(dag)

	assert.Equal(t, 3, status.AutoRetryLimit)
	assert.Equal(t, 2*time.Minute, status.AutoRetryInterval)
	assert.Equal(t, 2.0, status.AutoRetryBackoff)
	assert.Equal(t, 10*time.Minute, status.AutoRetryMaxInterval)
	assert.Equal(t, "shared-queue", status.ProcGroup)
	assert.Equal(t, "retry-dag", status.DefinitionID)
}

func TestInitialStatusSnapshotsDisabledDAGRetryPolicy(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name:     "retry-disabled-dag",
		Queue:    "shared-queue",
		Location: "/tmp/retry-disabled-dag.yaml",
		RetryPolicy: &ir.DAGRetryPolicy{
			Limit:       0,
			Interval:    time.Minute,
			Backoff:     0,
			MaxInterval: time.Hour,
		},
	}

	status := ir.InitialStatus(dag)

	assert.Equal(t, 0, status.AutoRetryLimit)
	assert.Equal(t, time.Minute, status.AutoRetryInterval)
	assert.Equal(t, 0.0, status.AutoRetryBackoff)
	assert.Equal(t, time.Hour, status.AutoRetryMaxInterval)
	assert.Equal(t, "shared-queue", status.ProcGroup)
	assert.Equal(t, "retry-disabled-dag", status.DefinitionID)
}

func TestDAGDefinitionIDSupportsLegacyStatus(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "current", (&ir.DAGRunStatus{
		DefinitionID:    "current",
		SuspendFlagName: "legacy",
	}).DAGDefinitionID())
	assert.Equal(t, "legacy", (&ir.DAGRunStatus{SuspendFlagName: "legacy"}).DAGDefinitionID())
}

func TestPendingStepRetriesFromStatus(t *testing.T) {
	t.Parallel()

	t.Run("PrefersPersistedField", func(t *testing.T) {
		status := &ir.DAGRunStatus{
			PendingStepRetries: []ir.PendingStepRetry{
				{StepName: "persisted", Interval: 5 * time.Second},
			},
			Nodes: []*ir.Node{
				{
					Step: ir.Step{
						Name: "derived",
						RetryPolicy: ir.RetryPolicy{
							Interval: 2 * time.Second,
						},
					},
					Status:     ir.NodeRetrying,
					RetryCount: 1,
				},
			},
		}

		retries := ir.PendingStepRetriesFromStatus(status)
		assert.Equal(t, []ir.PendingStepRetry{
			{StepName: "persisted", Interval: 5 * time.Second},
		}, retries)
	})

	t.Run("FallsBackToNodesForLegacyStatuses", func(t *testing.T) {
		status := &ir.DAGRunStatus{
			Nodes: []*ir.Node{
				{
					Step: ir.Step{
						Name: "legacy",
						RetryPolicy: ir.RetryPolicy{
							Interval: 2 * time.Second,
						},
					},
					Status:     ir.NodeRetrying,
					RetryCount: 1,
				},
			},
		}

		retries := ir.PendingStepRetriesFromStatus(status)
		assert.Equal(t, []ir.PendingStepRetry{
			{StepName: "legacy", Interval: 2 * time.Second},
		}, retries)
	})

	t.Run("FallsBackToRegularAndHandlerNodesForLegacyStatuses", func(t *testing.T) {
		status := &ir.DAGRunStatus{
			Nodes: []*ir.Node{
				{
					Step: ir.Step{
						Name: "regular",
						RetryPolicy: ir.RetryPolicy{
							Interval: time.Second,
						},
					},
					Status:     ir.NodeRetrying,
					RetryCount: 1,
				},
			},
			OnFailure: &ir.Node{
				Step: ir.Step{
					Name: "onFailure",
					RetryPolicy: ir.RetryPolicy{
						Interval: 3 * time.Second,
					},
				},
				Status:     ir.NodeRetrying,
				RetryCount: 1,
			},
		}

		retries := ir.PendingStepRetriesFromStatus(status)
		assert.Equal(t, []ir.PendingStepRetry{
			{StepName: "regular", Interval: time.Second},
			{StepName: "onFailure", Interval: 3 * time.Second},
		}, retries)
	})

	t.Run("FallsBackToHandlerIdentityWhenHandlerStepNameMissing", func(t *testing.T) {
		status := &ir.DAGRunStatus{
			OnFailure: &ir.Node{
				Step: ir.Step{
					RetryPolicy: ir.RetryPolicy{
						Interval: 3 * time.Second,
					},
				},
				Status:     ir.NodeRetrying,
				RetryCount: 1,
			},
		}

		retries := ir.PendingStepRetriesFromStatus(status)
		assert.Equal(t, []ir.PendingStepRetry{
			{StepName: "onFailure", Interval: 3 * time.Second},
		}, retries)
	})

	t.Run("ExplicitEmptySliceSurvivesJSONRoundTrip", func(t *testing.T) {
		status := &ir.DAGRunStatus{
			PendingStepRetries: []ir.PendingStepRetry{},
			Nodes: []*ir.Node{
				{
					Step: ir.Step{
						Name: "legacy",
						RetryPolicy: ir.RetryPolicy{
							Interval: 2 * time.Second,
						},
					},
					Status:     ir.NodeRetrying,
					RetryCount: 1,
				},
			},
		}

		data, err := json.Marshal(status)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"pendingStepRetries":[]`)

		var decoded ir.DAGRunStatus
		require.NoError(t, json.Unmarshal(data, &decoded))
		require.NotNil(t, decoded.PendingStepRetries)
		assert.Empty(t, ir.PendingStepRetriesFromStatus(&decoded))
	})
}

func TestNodePreconditionResultsJSONRoundTrip(t *testing.T) {
	t.Parallel()

	node := ir.NewNodeFromStep(ir.Step{
		Name: "conditioned",
		Preconditions: []*ir.Condition{
			{Condition: "ready", Expected: "true"},
		},
	})
	node.PreconditionResults[0].Error = "condition was not met"

	data, err := json.Marshal(node)
	require.NoError(t, err)

	var payload struct {
		Step struct {
			Preconditions []ir.ConditionResult `json:"preconditions"`
		} `json:"step"`
	}
	require.NoError(t, json.Unmarshal(data, &payload))
	require.Equal(t, []ir.ConditionResult{{
		Condition: ir.Condition{
			Condition: "ready",
			Expected:  "true",
		},
		Error: "condition was not met",
	}}, payload.Step.Preconditions)

	var decoded ir.Node
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Equal(t, node.Step, decoded.Step)
	require.Equal(t, node.PreconditionResults, decoded.PreconditionResults)
}

func TestNewDAGRunCondition(t *testing.T) {
	t.Parallel()

	checkedAt := time.Date(2026, 5, 19, 1, 2, 3, 0, time.UTC)

	condition := ir.NewDAGRunCondition(
		"Runnable",
		"False",
		"MaxConcurrencyReached",
		"The DAG-run cannot start because the queue active-run concurrency limit has been reached.",
		checkedAt,
	)

	assert.Equal(t, ir.DAGRunCondition{
		Type:      "Runnable",
		Status:    "False",
		Reason:    "MaxConcurrencyReached",
		Message:   "The DAG-run cannot start because the queue active-run concurrency limit has been reached.",
		CheckedAt: "2026-05-19T01:02:03.000Z",
	}, condition)

	data, err := json.Marshal(condition)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"type": "Runnable",
		"status": "False",
		"reason": "MaxConcurrencyReached",
		"message": "The DAG-run cannot start because the queue active-run concurrency limit has been reached.",
		"checkedAt": "2026-05-19T01:02:03.000Z"
	}`, string(data))
}

func TestMergeDAGRunConditionsUpsertsByTypeAndOrdersConditions(t *testing.T) {
	t.Parallel()

	checkedAt := time.Date(2026, 5, 19, 1, 2, 3, 0, time.UTC)
	older := checkedAt.Add(-time.Minute)
	newer := checkedAt.Add(time.Minute)

	runnable := ir.NewDAGRunCondition(
		"Runnable",
		"False",
		"MaxConcurrencyReached",
		"The DAG-run cannot start because the queue active-run concurrency limit has been reached.",
		checkedAt,
	)
	concurrencyReadyOlder := ir.NewDAGRunCondition(
		"ConcurrencyReady",
		"False",
		"MaxConcurrencyReached",
		"The queue active-run concurrency limit has been reached.",
		older,
	)
	concurrencyReadyNewer := ir.NewDAGRunCondition(
		"ConcurrencyReady",
		"True",
		"ConcurrencyAvailable",
		"The queue active-run concurrency limit has capacity.",
		newer,
	)
	workerReady := ir.NewDAGRunCondition(
		"WorkerReady",
		"Unknown",
		"WorkerStateUnknown",
		"Worker availability is still being checked.",
		checkedAt,
	)

	conditions := ir.MergeDAGRunConditions(nil, concurrencyReadyOlder, workerReady)
	conditions = ir.MergeDAGRunConditions(conditions, runnable)
	conditions = ir.MergeDAGRunConditions(conditions, concurrencyReadyNewer)
	conditions = ir.MergeDAGRunConditions(
		conditions,
		ir.NewDAGRunCondition(
			"ConcurrencyReady",
			"False",
			"StaleConcurrencyObservation",
			"This older observation must not replace the current condition.",
			older,
		),
	)

	assert.Equal(t, []ir.DAGRunCondition{
		runnable,
		concurrencyReadyNewer,
		workerReady,
	}, conditions)
}

func TestNormalizeDAGRunConditions(t *testing.T) {
	t.Parallel()

	checkedAt := time.Date(2026, 5, 19, 1, 2, 3, 0, time.UTC)
	conditions := []ir.DAGRunCondition{
		ir.NewDAGRunCondition(
			"Runnable",
			"False",
			"MaxConcurrencyReached",
			"The DAG-run cannot start because the queue active-run concurrency limit has been reached.",
			checkedAt,
		),
		ir.NewDAGRunCondition(
			"ConcurrencyReady",
			"False",
			"MaxConcurrencyReached",
			"The queue active-run concurrency limit has been reached.",
			checkedAt.Add(time.Second),
		),
	}

	queued := &ir.DAGRunStatus{
		Status: ir.Queued,
		Conditions: append(conditions, ir.NewDAGRunCondition(
			"Runnable",
			"Unknown",
			"StaleRunnableObservation",
			"This older duplicate must be removed during normalization.",
			checkedAt.Add(-time.Second),
		)),
	}
	ir.NormalizeDAGRunConditions(queued)
	assert.Equal(t, conditions, queued.Conditions)

	// A waiting run tells that its resume waits for a worker.
	workerWait := ir.WithWorkerSelector(ir.NoMatchingWorkerConditions(checkedAt), map[string]string{"gpu": "true"})
	waiting := &ir.DAGRunStatus{Status: ir.Waiting, Conditions: workerWait}
	ir.NormalizeDAGRunConditions(waiting)
	assert.Equal(t, workerWait, waiting.Conditions)
	require.NotNil(t, waiting.WorkerWait())
	assert.Equal(t, map[string]string{"gpu": "true"}, waiting.WorkerWait().WorkerSelector)

	running := &ir.DAGRunStatus{
		Status:     ir.Running,
		Conditions: conditions,
	}
	ir.NormalizeDAGRunConditions(running)
	assert.Nil(t, running.Conditions)

	ir.NormalizeDAGRunConditions(nil)
}

func TestDAGRunStatusUnmarshalJSONDeprecatedTags(t *testing.T) {
	t.Parallel()

	var status ir.DAGRunStatus
	err := json.Unmarshal([]byte(`{"name":"legacy","tags":["env=prod","team=platform"]}`), &status)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"env=prod", "team=platform"}, status.Labels)

	var explicitLabels ir.DAGRunStatus
	err = json.Unmarshal([]byte(`{"name":"canonical","labels":[],"tags":["env=legacy"]}`), &explicitLabels)
	require.NoError(t, err)
	assert.Empty(t, explicitLabels.Labels)
}

func TestMergeAgentSessionResourcesRetainsOwnedGenerations(t *testing.T) {
	t.Parallel()

	resources := []ir.AgentSessionResource{{
		Provider: "opencode", SessionID: "session-old", Directory: "/old", Generation: 1,
	}}
	nodes := []*ir.Node{
		{
			Step: ir.Step{Name: "implement"},
			AgentSession: &ir.AgentSession{
				Provider: "opencode", SessionID: "session-new", Directory: "/workspace",
				Generation: 2, SessionOwned: true, DiscardedSessionID: "session-old", DiscardedOwned: true,
			},
		},
		{
			Step:         ir.Step{Name: "external"},
			AgentSession: &ir.AgentSession{Provider: "opencode", SessionID: "session-external"},
		},
	}

	merged := ir.MergeAgentSessionResources(resources, nodes)

	require.Len(t, merged, 2)
	assert.Equal(t, "session-old", merged[0].SessionID)
	assert.Equal(t, 1, merged[0].Generation)
	assert.Equal(t, "session-new", merged[1].SessionID)
	assert.Equal(t, 2, merged[1].Generation)
	assert.Equal(t, "implement", merged[1].StepName)
}

func TestStatusBuilderRetainsHandlerAgentSessions(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "build"}
	status := ir.NewStatusBuilder(dag).Create("run-1", ir.Running, 1, time.Now(), func(status *ir.DAGRunStatus) {
		status.OnFailure = &ir.Node{
			Step: ir.Step{Name: "diagnose"},
			AgentSession: &ir.AgentSession{
				Provider: "opencode", SessionID: "session-handler", SessionOwned: true, Generation: 1,
			},
		}
	})

	require.Len(t, status.AgentSessions, 1)
	assert.Equal(t, "session-handler", status.AgentSessions[0].SessionID)
	assert.Equal(t, "diagnose", status.AgentSessions[0].StepName)
}

// A retry targets the worker that holds the sessions of the steps it reruns:
// for a step retry, the step, its not-started dependants and, with
// downstream, every dependant; for a run retry, the steps that did not
// finish. Sessions of other steps do not count.
func TestRetryAgentOwnerWorkerID(t *testing.T) {
	t.Parallel()

	session := func(owner string) *ir.AgentSession {
		return &ir.AgentSession{Provider: "opencode", SessionID: "session-" + owner, OwnerWorkerID: owner, SessionOwned: true}
	}
	status := &ir.DAGRunStatus{Nodes: []*ir.Node{
		{Step: ir.Step{Name: "a"}, Status: ir.NodeSucceeded, AgentSession: session("w1")},
		{Step: ir.Step{Name: "b", Depends: []string{"a"}}, Status: ir.NodeSucceeded, AgentSession: session("w2")},
		{Step: ir.Step{Name: "c", Depends: []string{"b"}}, Status: ir.NodeFailed},
		{
			Step:   ir.Step{Name: "d", InferredDepends: []ir.InferredDependency{{Step: "c"}}},
			Status: ir.NodeNotStarted, AgentSession: session("w3"),
		},
		{Step: ir.Step{Name: "e"}, Status: ir.NodeAborted},
	}}

	tests := []struct {
		name       string
		step       string
		downstream bool
		want       string
	}{
		{name: "Run", want: "w3"},
		{name: "Step", step: "b", want: "w2"},
		{name: "NotStartedDependant", step: "c", want: "w3"},
		{name: "Downstream", step: "c", downstream: true, want: "w3"},
		{name: "DownstreamMixedOwners", step: "b", downstream: true},
		{name: "StepWithoutSession", step: "e"},
		{name: "UnknownStep", step: "missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, ir.RetryAgentOwnerWorkerID(status, tt.step, tt.downstream))
		})
	}
}

// A step still recorded as running when the run stopped died with its worker,
// so a retry of the run resumes its session there.
func TestRetryAgentOwnerWorkerIDRunningStep(t *testing.T) {
	t.Parallel()

	status := &ir.DAGRunStatus{Nodes: []*ir.Node{{
		Step: ir.Step{Name: "implement"}, Status: ir.NodeRunning,
		AgentSession: &ir.AgentSession{Provider: "opencode", SessionID: "session-1", OwnerWorkerID: "w1", SessionOwned: true},
	}}}

	assert.Equal(t, "w1", ir.RetryAgentOwnerWorkerID(status, "", false))
}

// A retry along a retry path counts the sessions of the last sub-run only
// when that sub-run reported under the root attempt's claim, as a sub-run in
// the root's process does. A dispatched sub-run has its own claim, even on the
// root's worker.
func TestRetryPathAgentOwnerWorkerID(t *testing.T) {
	t.Parallel()

	// run is an attempt that reports under claim from worker w1.
	run := func(claim string, nodes ...*ir.Node) *ir.DAGRunStatus {
		return &ir.DAGRunStatus{WorkerID: "w1", ClaimKey: claim, Nodes: nodes}
	}
	call := func(owner string) *ir.Node {
		node := &ir.Node{Step: ir.Step{Name: "call"}, Status: ir.NodeFailed}
		if owner != "" {
			node.AgentSession = &ir.AgentSession{Provider: "opencode", OwnerWorkerID: owner}
		}
		return node
	}
	agent := func(owner string) *ir.Node {
		return &ir.Node{
			Step: ir.Step{Name: "agent"}, Status: ir.NodeWaiting,
			AgentSession: &ir.AgentSession{Provider: "opencode", OwnerWorkerID: owner},
		}
	}

	// Each sibling is a not-started dependant that the retry runs too.
	callSibling := func(owner string) *ir.Node {
		return &ir.Node{
			Step: ir.Step{Name: "after-call", Depends: []string{"call"}}, Status: ir.NodeNotStarted,
			AgentSession: &ir.AgentSession{Provider: "opencode", OwnerWorkerID: owner},
		}
	}
	agentSibling := func(owner string) *ir.Node {
		return &ir.Node{
			Step: ir.Step{Name: "after-agent", Depends: []string{"agent"}}, Status: ir.NodeNotStarted,
			AgentSession: &ir.AgentSession{Provider: "opencode", OwnerWorkerID: owner},
		}
	}

	tests := []struct {
		name string
		root *ir.DAGRunStatus
		sub  *ir.DAGRunStatus
		want string
	}{
		{name: "SubInRootProcess", root: run("root", call("")), sub: run("root", agent("w1")), want: "w1"},
		{name: "SubDispatchedToRootWorker", root: run("root", call("")), sub: run("sub", agent("w1"))},
		{name: "NoClaim", root: run("", call("")), sub: run("", agent("w1"))},
		{name: "NoSub", root: run("root", call("w3")), want: "w3"},
		{name: "MixedOwners", root: run("root", call("w3")), sub: run("root", agent("w1"))},
		{name: "MixedRootOwners", root: run("root", call("w3"), callSibling("w4")), sub: run("root", agent("w1"))},
		{name: "MixedSubOwners", root: run("root", call("w1")), sub: run("root", agent("w1"), agentSibling("w2"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, ir.RetryPathAgentOwnerWorkerID(tt.root, "call", tt.sub, "agent", false))
		})
	}
}

func TestDAGRunStatusErrorText(t *testing.T) {
	t.Parallel()

	failed := func(name, err string) *ir.Node {
		return &ir.Node{Step: ir.Step{Name: name}, Status: ir.NodeFailed, Error: err}
	}

	tests := []struct {
		name   string
		status *ir.DAGRunStatus
		want   string
	}{
		{
			name: "NilStatus",
			want: "",
		},
		{
			name: "RunErrorTakesPrecedence",
			status: &ir.DAGRunStatus{
				Error: "snapshot failed",
				Nodes: []*ir.Node{failed("fetch", "exit status 1")},
			},
			want: "snapshot failed",
		},
		{
			name: "FailedStepsInRunOrder",
			status: &ir.DAGRunStatus{
				Nodes: []*ir.Node{
					failed("fetch", "exit status 1"),
					{Step: ir.Step{Name: "prepare"}, Status: ir.NodeSucceeded},
					failed("load", "exit status 2"),
				},
			},
			want: "fetch: exit status 1\nload: exit status 2",
		},
		{
			// Downstream steps carry a sentinel error that hides the real cause.
			name: "SkipsUpstreamFailedSentinel",
			status: &ir.DAGRunStatus{
				Nodes: []*ir.Node{
					failed("fetch", "exit status 1"),
					{Step: ir.Step{Name: "load"}, Status: ir.NodeAborted, Error: "upstream failed"},
				},
			},
			want: "fetch: exit status 1",
		},
		{
			name: "IncludesFailedHandlers",
			status: &ir.DAGRunStatus{
				OnInit:    failed("onInit", "init failed"),
				Nodes:     []*ir.Node{failed("fetch", "exit status 1")},
				OnFailure: failed("onFailure", "alert failed"),
			},
			want: "onInit: init failed\nfetch: exit status 1\nonFailure: alert failed",
		},
		{
			name: "StripsANSIAndTrailingNewline",
			status: &ir.DAGRunStatus{
				Nodes: []*ir.Node{
					failed("fetch", "exit status 11\nrecent stderr (tail):\n\x1b[90m1:42PM\x1b[0m \x1b[31mfatal\x1b[0m\n"),
					failed("load", "exit status 2"),
				},
			},
			want: "fetch: exit status 11\nrecent stderr (tail):\n1:42PM fatal\nload: exit status 2",
		},
		{
			name:   "NoErrors",
			status: &ir.DAGRunStatus{Nodes: []*ir.Node{{Step: ir.Step{Name: "fetch"}, Status: ir.NodeSucceeded}}},
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.status.ErrorText())
		})
	}
}

// A failed run's cause is a broken connection only when every failed step
// failed on a connection that needs attention (Spec 107 §Run Records).
func TestDAGRunStatusConnectionCause(t *testing.T) {
	t.Parallel()

	failedOn := func(name, conn string, failure ir.ConnectionFailure) *ir.Node {
		return &ir.Node{
			Step:       ir.Step{Name: name},
			Status:     ir.NodeFailed,
			Connection: &ir.NodeConnection{Name: conn, Failure: failure},
		}
	}
	tests := []struct {
		name   string
		status ir.Status
		nodes  []*ir.Node
		want   []string
	}{
		{
			name:   "EveryFailedStepNeedsAttention",
			status: ir.Failed,
			nodes: []*ir.Node{
				failedOn("unread", "work-google", ir.ConnectionNeedsAttention),
				failedOn("send", "work-google", ir.ConnectionNeedsAttention),
				failedOn("files", "drive", ir.ConnectionNeedsAttention),
				{Step: ir.Step{Name: "local"}, Status: ir.NodeSucceeded},
				{Step: ir.Step{Name: "after"}, Status: ir.NodeAborted, Error: "upstream failed"},
			},
			want: []string{"work-google", "drive"},
		},
		{
			// A call or parallel step takes the cause of its failed sub-DAG runs.
			name:   "SubDAGRunCause",
			status: ir.Failed,
			nodes: []*ir.Node{
				failedOn("unread", "work-google", ir.ConnectionNeedsAttention),
				{Step: ir.Step{Name: "fetch-mail"}, Status: ir.NodeFailed, ConnectionCause: []string{"work-google", "drive"}},
			},
			want: []string{"work-google", "drive"},
		},
		{
			name:   "OtherFailedStep",
			status: ir.Failed,
			nodes: []*ir.Node{
				failedOn("unread", "work-google", ir.ConnectionNeedsAttention),
				{Step: ir.Step{Name: "local"}, Status: ir.NodeFailed, Error: "exit status 1"},
			},
		},
		{
			// A step that failed at its start on a connection of its
			// mcp_servers that needs attention names it beside its own.
			name:   "MCPConnectionCause",
			status: ir.Failed,
			nodes: []*ir.Node{{
				Step:       ir.Step{Name: "triage"},
				Status:     ir.NodeFailed,
				Connection: &ir.NodeConnection{Name: "openai"},
				MCPConnections: []ir.NodeMCPConnection{
					{Name: "docs"},
					{Name: "tracker", Failure: ir.ConnectionNeedsAttention},
				},
			}},
			want: []string{"tracker"},
		},
		{
			name:   "PendingMCPConnection",
			status: ir.Failed,
			nodes: []*ir.Node{{
				Step:           ir.Step{Name: "triage"},
				Status:         ir.NodeFailed,
				MCPConnections: []ir.NodeMCPConnection{{Name: "tracker", Failure: ir.ConnectionReconnectRequired}},
			}},
		},
		{
			// A pending connection sends no connection.needs_attention.
			name:   "PendingConnection",
			status: ir.Failed,
			nodes:  []*ir.Node{failedOn("unread", "work-google", ir.ConnectionReconnectRequired)},
		},
		{
			name:   "FailedBeforeFirstStep",
			status: ir.Failed,
			nodes:  []*ir.Node{{Step: ir.Step{Name: "unread"}, Status: ir.NodeNotStarted}},
		},
		{
			name:   "NotFailed",
			status: ir.PartiallySucceeded,
			nodes:  []*ir.Node{failedOn("unread", "work-google", ir.ConnectionNeedsAttention)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := &ir.DAGRunStatus{Status: tt.status, Nodes: tt.nodes}
			assert.Equal(t, tt.want, st.ConnectionCause())
		})
	}
}

// A node record that an older release wrote, without the MCP fields, reads
// as it is and writes back the same, and a record with them round-trips
// (Spec 107 §Run Records).
func TestNodeMCPRecordJSON(t *testing.T) {
	t.Parallel()

	t.Run("OlderRecord", func(t *testing.T) {
		t.Parallel()
		old := `{"step":{"name":"triage"},"stdout":"","stderr":"","startedAt":"","finishedAt":"",` +
			`"status":2,"retriedAt":"","doneCount":0,"connection":{"name":"openai","account":"ops@example.com"}}`
		var node ir.Node
		require.NoError(t, json.Unmarshal([]byte(old), &node))
		assert.Nil(t, node.MCPConnections)
		assert.Zero(t, node.MCPCalls)
		assert.Zero(t, node.MCPRefused)

		data, err := json.Marshal(&node)
		require.NoError(t, err)
		var fields map[string]any
		require.NoError(t, json.Unmarshal(data, &fields))
		for _, key := range []string{"mcpConnections", "mcpCalls", "mcpRefused"} {
			assert.NotContains(t, fields, key)
		}
		assert.Equal(t, map[string]any{"name": "openai", "account": "ops@example.com"}, fields["connection"])
	})

	t.Run("RoundTrip", func(t *testing.T) {
		t.Parallel()
		node := &ir.Node{
			Step:       ir.Step{Name: "triage"},
			Status:     ir.NodeFailed,
			Connection: &ir.NodeConnection{Name: "openai"},
			MCPConnections: []ir.NodeMCPConnection{
				{Name: "docs", Account: "ops@example.com", LastOutcome: "approval_required"},
				{Name: "tracker", Failure: ir.ConnectionNeedsAttention},
			},
			MCPCalls:   3,
			MCPRefused: 1,
		}
		data, err := json.Marshal(node)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"mcpConnections":[{"name":"docs","account":"ops@example.com","lastOutcome":"approval_required"},{"name":"tracker","failure":"needs_attention"}],"mcpCalls":3,"mcpRefused":1`)

		var decoded ir.Node
		require.NoError(t, json.Unmarshal(data, &decoded))
		assert.Equal(t, node.MCPConnections, decoded.MCPConnections)
		assert.Equal(t, 3, decoded.MCPCalls)
		assert.Equal(t, 1, decoded.MCPRefused)
		assert.Equal(t, node.Connection, decoded.Connection)
	})
}

// The status stores the run times as strings with millisecond precision. A
// status file that an older version wrote has second precision and loads as it
// is, with no migration.
func TestDAGRunStatusTimestampsJSON(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "timing"}
	startedAt := time.Date(2026, 5, 19, 1, 2, 3, 45_678_901, time.UTC)
	finishedAt := startedAt.Add(187 * time.Millisecond)
	status := ir.NewStatusBuilder(dag).Create(
		"run-1", ir.Succeeded, 0, startedAt, ir.WithFinishedAt(finishedAt),
	)

	data, err := json.Marshal(status)
	require.NoError(t, err)

	var fields map[string]any
	require.NoError(t, json.Unmarshal(data, &fields))
	assert.Equal(t, "2026-05-19T01:02:03.045Z", fields["startedAt"])
	assert.Equal(t, "2026-05-19T01:02:03.232Z", fields["finishedAt"])

	t.Run("OldSecondPrecisionStatusLoads", func(t *testing.T) {
		old := []byte(`{"name":"timing","dagRunId":"run-1","status":4,` +
			`"startedAt":"2026-05-19T01:02:03Z","finishedAt":"2026-05-19T01:02:05Z"}`)

		var decoded ir.DAGRunStatus
		require.NoError(t, json.Unmarshal(old, &decoded))
		assert.Equal(t, "2026-05-19T01:02:03Z", decoded.StartedAt)

		started, err := stringutil.ParseTime(decoded.StartedAt)
		require.NoError(t, err)
		finished, err := stringutil.ParseTime(decoded.FinishedAt)
		require.NoError(t, err)
		assert.Equal(t, 2*time.Second, finished.Sub(started))
	})
}

// The same YAML has the same digest, and other YAML another.
func TestDefinitionDigest(t *testing.T) {
	t.Parallel()

	a := ir.DefinitionDigest([]byte("steps:\n  - run: echo a\n"))
	assert.Len(t, a, 16)
	assert.Equal(t, a, ir.DefinitionDigest([]byte("steps:\n  - run: echo a\n")))
	assert.NotEqual(t, a, ir.DefinitionDigest([]byte("steps:\n  - run: echo b\n")))
	assert.Empty(t, ir.DefinitionDigest(nil))
}

func TestRunOwnershipJSON(t *testing.T) {
	status := ir.DAGRunStatus{
		TriggerSubject: &ir.TriggerSubject{Type: "a2a-task", ID: "t1"},
		RetryDisabled:  true,
		A2AContextID:   "ctx-1",
		A2AContextKey:  "context-key",
	}
	data, err := json.Marshal(status)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"triggerSubject":{"type":"a2a-task","id":"t1"}`)
	assert.Contains(t, string(data), `"retryDisabled":true`)
	assert.Contains(t, string(data), `"a2aContextId":"ctx-1"`)

	var decoded ir.DAGRunStatus
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.Equal(t, status.TriggerSubject, decoded.TriggerSubject)
	assert.True(t, decoded.RetryDisabled)
	assert.Equal(t, "ctx-1", decoded.A2AContextID)
	assert.Equal(t, "context-key", decoded.A2AContextKey)

	plain, err := json.Marshal(ir.DAGRunStatus{})
	require.NoError(t, err)
	assert.NotContains(t, string(plain), "triggerSubject")
	assert.NotContains(t, string(plain), "retryDisabled")
	assert.NotContains(t, string(plain), "a2aContextId")
	assert.NotContains(t, string(plain), "a2aContextKey")

	var old ir.DAGRunStatus
	require.NoError(t, json.Unmarshal([]byte(`{"name":"d","status":4}`), &old))
	assert.Nil(t, old.TriggerSubject)
	assert.False(t, old.RetryDisabled)
}

func TestNodeUnsettledJSON(t *testing.T) {
	status := ir.DAGRunStatus{
		Status: ir.Failed,
		Nodes: []*ir.Node{
			{
				Step:      ir.Step{Name: "click"},
				Status:    ir.NodeFailed,
				Error:     "unconfirmed click",
				Unsettled: true,
			},
			{
				Step:   ir.Step{Name: "plain"},
				Status: ir.NodeSucceeded,
			},
		},
	}

	data, err := json.Marshal(status)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"unsettled":true`)

	var decoded ir.DAGRunStatus
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Len(t, decoded.Nodes, 2)
	assert.True(t, decoded.Nodes[0].Unsettled)
	assert.False(t, decoded.Nodes[1].Unsettled)
	assert.True(t, decoded.HasUnsettledFailure())

	plain, err := json.Marshal(ir.Node{Step: ir.Step{Name: "plain"}, Status: ir.NodeFailed})
	require.NoError(t, err)
	assert.NotContains(t, string(plain), "unsettled")

	var old ir.Node
	require.NoError(t, json.Unmarshal([]byte(`{"status":2,"error":"boom"}`), &old))
	assert.False(t, old.Unsettled)

	var nilStatus *ir.DAGRunStatus
	assert.False(t, nilStatus.HasUnsettledFailure())
	assert.False(t, (&ir.DAGRunStatus{
		Status: ir.Failed,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "ok"}, Status: ir.NodeSucceeded, Unsettled: true},
			{Step: ir.Step{Name: "pending"}, Status: ir.NodeNotStarted, Unsettled: true},
			{Step: ir.Step{Name: "fail"}, Status: ir.NodeFailed, Unsettled: false},
		},
	}).HasUnsettledFailure())
	assert.True(t, (&ir.DAGRunStatus{
		Status: ir.Failed,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "timed-out"}, Status: ir.NodeAborted, Unsettled: true},
		},
	}).HasUnsettledFailure())
	assert.True(t, (&ir.DAGRunStatus{
		Status: ir.Failed,
		OnInit: &ir.Node{Step: ir.Step{Name: "onInit"}, Status: ir.NodeFailed, Unsettled: true},
	}).HasUnsettledFailure())
	assert.True(t, (&ir.DAGRunStatus{
		Status: ir.Failed,
		OnExit: &ir.Node{Step: ir.Step{Name: "onExit"}, Status: ir.NodeAborted, Unsettled: true},
	}).HasUnsettledFailure())
}

func TestAwaitsAutoRetry(t *testing.T) {
	unsettled := []*ir.Node{{Step: ir.Step{Name: "act"}, Status: ir.NodeFailed, Unsettled: true}}
	for name, tc := range map[string]struct {
		status ir.DAGRunStatus
		want   bool
	}{
		"retries left":      {status: ir.DAGRunStatus{Status: ir.Failed, AutoRetryCount: 1, AutoRetryLimit: 2}, want: true},
		"retries spent":     {status: ir.DAGRunStatus{Status: ir.Failed, AutoRetryCount: 2, AutoRetryLimit: 2}},
		"no retry policy":   {status: ir.DAGRunStatus{Status: ir.Failed}},
		"not failed":        {status: ir.DAGRunStatus{Status: ir.Succeeded, AutoRetryLimit: 2}},
		"unsettled failure": {status: ir.DAGRunStatus{Status: ir.Failed, AutoRetryLimit: 2, Nodes: unsettled}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.status.AwaitsAutoRetry())
		})
	}

	var missing *ir.DAGRunStatus
	assert.False(t, missing.AwaitsAutoRetry())
}

// A run waits only when every step that works now waits, and names the wait
// that began first.
func TestWaitingFor(t *testing.T) {
	t.Parallel()

	internet := &ir.StepWait{Kind: ir.WaitInternet, Since: "2026-12-31T10:00:00.000+09:00"}
	database := &ir.StepWait{Kind: ir.WaitService, Target: "db.example.com:5432", Since: "2026-12-31T00:59:59.000Z"}
	node := func(status ir.NodeStatus, wait *ir.StepWait) *ir.Node {
		return &ir.Node{Status: status, WaitingFor: wait}
	}
	for name, tc := range map[string]struct {
		status ir.DAGRunStatus
		want   *ir.StepWait
	}{
		"longest wait": {
			status: ir.DAGRunStatus{Status: ir.Running, Nodes: []*ir.Node{node(ir.NodeRunning, internet), node(ir.NodeRunning, database)}},
			want:   database,
		},
		"steps that do not work": {
			status: ir.DAGRunStatus{Status: ir.Running, Nodes: []*ir.Node{node(ir.NodeSucceeded, nil), node(ir.NodeRunning, internet), node(ir.NodeNotStarted, nil)}},
			want:   internet,
		},
		"handler": {
			status: ir.DAGRunStatus{Status: ir.Running, Nodes: []*ir.Node{node(ir.NodeSucceeded, nil)}, OnExit: node(ir.NodeRunning, internet)},
			want:   internet,
		},
		"another step works": {
			status: ir.DAGRunStatus{Status: ir.Running, Nodes: []*ir.Node{node(ir.NodeRunning, internet), node(ir.NodeRunning, nil)}},
		},
		"another step retries": {
			status: ir.DAGRunStatus{Status: ir.Running, Nodes: []*ir.Node{node(ir.NodeRunning, internet), node(ir.NodeRetrying, nil)}},
		},
		"handler of a finished run": {
			status: ir.DAGRunStatus{Status: ir.Running, OnInit: node(ir.NodeRunning, internet), FinishedAt: "2026-12-31T01:05:00.000Z"},
		},
		"no step works": {
			status: ir.DAGRunStatus{Status: ir.Running, Nodes: []*ir.Node{node(ir.NodeSucceeded, nil)}},
		},
		// A run whose process ended during a wait can leave the record behind.
		"run that ended": {
			status: ir.DAGRunStatus{Status: ir.Failed, Nodes: []*ir.Node{node(ir.NodeRunning, internet)}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.status.WaitingFor())
		})
	}
}
