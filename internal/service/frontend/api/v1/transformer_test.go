// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	openapi "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeArtifactFile(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	err := os.WriteFile(filepath.Join(dir, "artifact.txt"), []byte("artifact"), 0o600)
	require.NoError(t, err)
	return dir
}

func TestToScheduleParamOverrides(t *testing.T) {
	t.Parallel()

	schedule := toSchedule(ir.Schedule{
		Expression: "0 5 * * *",
		Params:     json.RawMessage(`{"mode":"y","count":5}`),
	})

	require.NotNil(t, schedule.ParamOverrides)
	assert.Equal(t, map[string]string{"mode": "y", "count": "5"}, *schedule.ParamOverrides)
	require.NotNil(t, schedule.ParamOverrideCount)
	assert.Equal(t, 2, *schedule.ParamOverrideCount)
}

func TestToStepIncludesHarnessPrompt(t *testing.T) {
	t.Parallel()
	prompt := "Review the implementation.\nReport every finding.\n"
	step := toStep(ir.Step{
		Commands: []ir.CommandEntry{{CmdWithArgs: prompt}},
		ExecutorConfig: ir.ExecutorConfig{
			Type: "harness",
		},
	})

	require.NotNil(t, step.Commands)
	require.Len(t, *step.Commands, 1)
	assert.Equal(t, prompt, (*step.Commands)[0].Command)
	assert.Nil(t, (*step.Commands)[0].Args)
}

func TestToStepIncludesExpectedAny(t *testing.T) {
	t.Parallel()
	step := toStep(ir.Step{
		Preconditions: []*ir.Condition{
			{Condition: "${MODE}", ExpectedAny: []string{"full", "minimal"}},
		},
	})

	require.NotNil(t, step.Preconditions)
	require.Len(t, *step.Preconditions, 1)
	precondition := (*step.Preconditions)[0]
	require.NotNil(t, precondition.ExpectedAny)
	assert.Equal(t, []string{"full", "minimal"}, *precondition.ExpectedAny)
	assert.Nil(t, precondition.Expected)
}

func TestToDAGRunSummaryIncludesScheduleTime(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:           "test-dag",
		DAGRunID:       "run-1",
		AutoRetryCount: 2,
		AutoRetryLimit: 5,
		ArchiveDir:     writeArtifactFile(t),
		Status:         ir.Queued,
		ScheduleTime:   "2026-03-13T00:00:00Z",
		TriggerActor:   "alice",
	}

	summary := toDAGRunSummary(status)
	require.NotNil(t, summary.ScheduleTime)
	assert.Equal(t, status.ScheduleTime, *summary.ScheduleTime)
	assert.Equal(t, status.AutoRetryCount, summary.AutoRetryCount)
	require.NotNil(t, summary.AutoRetryLimit)
	assert.Equal(t, status.AutoRetryLimit, *summary.AutoRetryLimit)
	assert.True(t, summary.ArtifactsAvailable)
	require.NotNil(t, summary.TriggerActor)
	assert.Equal(t, "alice", *summary.TriggerActor)
}

func TestToDAGRunDetailsIncludesScheduleTime(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:           "test-dag",
		DAGRunID:       "run-1",
		AutoRetryCount: 3,
		AutoRetryLimit: 5,
		ArchiveDir:     writeArtifactFile(t),
		Status:         ir.Queued,
		QueuedAt:       "2026-03-13T00:01:00Z",
		ScheduleTime:   "2026-03-13T00:00:00Z",
		TriggerActor:   "alice",
	}

	details := ToDAGRunDetails(status)
	require.NotNil(t, details.ScheduleTime)
	assert.Equal(t, status.ScheduleTime, *details.ScheduleTime)
	require.NotNil(t, details.QueuedAt)
	assert.Equal(t, status.QueuedAt, *details.QueuedAt)
	assert.Equal(t, status.AutoRetryCount, details.AutoRetryCount)
	require.NotNil(t, details.AutoRetryLimit)
	assert.Equal(t, status.AutoRetryLimit, *details.AutoRetryLimit)
	assert.True(t, details.ArtifactsAvailable)
	require.NotNil(t, details.TriggerActor)
	assert.Equal(t, "alice", *details.TriggerActor)
}

// A run's detail shows each step's model usage and the run's total, its
// handlers included, with zero counts left out; a run that used no model
// shows none.
func TestToDAGRunDetailsIncludesModelUsage(t *testing.T) {
	t.Parallel()
	step := &ir.StepModelUsage{Models: []ir.ModelUsage{{Provider: "openrouter", Model: "kitewell/included", Calls: 2, InputTokens: 300, OutputTokens: 40, Cost: 0.0012, CostReportedCalls: 2}}}
	handler := &ir.StepModelUsage{Models: []ir.ModelUsage{{Provider: "openrouter", Model: "kitewell/included", Calls: 1, InputTokens: 100, OutputTokens: 10}}}
	details := ToDAGRunDetails(ir.DAGRunStatus{
		Name: "test-dag", DAGRunID: "run-1",
		Nodes:     []*ir.Node{{Step: ir.Step{Name: "ask"}, ModelUsage: step}, {Step: ir.Step{Name: "copy"}}},
		OnFailure: &ir.Node{Step: ir.Step{Name: "onFailure"}, ModelUsage: handler},
	})

	require.NotNil(t, details.Nodes[0].ModelUsage)
	require.NotNil(t, details.Nodes[0].ModelUsage.Models)
	node := (*details.Nodes[0].ModelUsage.Models)[0]
	assert.Equal(t, int64(2), node.Calls)
	require.NotNil(t, node.Cost)
	assert.InDelta(t, 0.0012, *node.Cost, 1e-12)
	assert.Nil(t, node.CachedInputTokens, "zero counts are left out")
	assert.Nil(t, details.Nodes[1].ModelUsage)

	require.NotNil(t, details.ModelUsage)
	total := (*details.ModelUsage.Models)[0]
	assert.Equal(t, int64(3), total.Calls)
	assert.Equal(t, int64(400), *total.InputTokens)
	assert.Equal(t, int64(2), *total.CostReportedCalls, "the handler's call reported no cost")

	assert.Nil(t, ToDAGRunDetails(ir.DAGRunStatus{Name: "test-dag", DAGRunID: "run-2"}).ModelUsage, "recorded before the engine recorded usage")
	none := ToDAGRunDetails(ir.DAGRunStatus{Name: "test-dag", DAGRunID: "run-3", ModelUsageRecorded: true}).ModelUsage
	require.NotNil(t, none, "a run that used no model says so")
	assert.Nil(t, none.Models)
}

// A run's detail shows the connection each step used, its account, and why
// it handed the step no token.
func TestToDAGRunDetailsIncludesConnection(t *testing.T) {
	t.Parallel()
	details := ToDAGRunDetails(ir.DAGRunStatus{
		Name: "test-dag", DAGRunID: "run-1",
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "unread"}, Connection: &ir.NodeConnection{Name: "work-google", Account: "ops@example.com", Failure: ir.ConnectionNeedsAttention}},
			{Step: ir.Step{Name: "copy"}},
		},
	})

	assert.Equal(t, &openapi.NodeConnection{
		Name:    "work-google",
		Account: ptrOf("ops@example.com"),
		Failure: ptrOf(openapi.NodeConnectionFailureNeedsAttention),
	}, details.Nodes[0].Connection)
	assert.Nil(t, details.Nodes[1].Connection)
}

// A run's detail shows whom each step acted as, in the order of its
// identities, and leaves them out for a step without one.
func TestToDAGRunDetailsIncludesIdentities(t *testing.T) {
	t.Parallel()
	const role, subject = "arn:aws:iam::111122223333:role/dagu-etl", "server:s1:namespace:default:dag:etl"
	details := ToDAGRunDetails(ir.DAGRunStatus{
		Name: "etl", DAGRunID: "run-1",
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "load"}, Identities: []ir.NodeIdentity{
				{Provider: ir.IdentityProviderAWS, Target: role, Subject: subject, TokenID: "jti-1", Tokens: 3},
				{Provider: ir.IdentityProviderOIDC, Target: "inventory", Subject: subject, TokenID: "jti-2", Tokens: 1},
			}},
			{Step: ir.Step{Name: "copy"}},
		},
	})

	assert.Equal(t, &[]openapi.NodeIdentity{
		{Provider: openapi.ConnectionProviderNameAws, Target: role, Subject: subject, TokenId: "jti-1", Tokens: 3},
		{Provider: openapi.ConnectionProviderNameOidc, Target: "inventory", Subject: subject, TokenId: "jti-2", Tokens: 1},
	}, details.Nodes[0].Identities)
	assert.Nil(t, details.Nodes[1].Identities)
}

// A sub-DAG step's detail names the connections that caused its sub-DAG
// runs to fail, so the parent run offers Reconnect.
func TestToDAGRunDetailsIncludesConnectionCause(t *testing.T) {
	t.Parallel()
	details := ToDAGRunDetails(ir.DAGRunStatus{
		Name: "test-dag", DAGRunID: "run-1",
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "fan-out"}, Status: ir.NodeFailed, ConnectionCause: []string{"work-google", "work-slack"}},
			{Step: ir.Step{Name: "copy"}},
		},
	})

	assert.Equal(t, &[]string{"work-google", "work-slack"}, details.Nodes[0].ConnectionCause)
	assert.Nil(t, details.Nodes[1].ConnectionCause)
}

// A run's detail shows the connections of a step's mcp_servers and the
// counts of its MCP calls, and leaves them out for a step without them.
func TestToDAGRunDetailsIncludesMCPRecord(t *testing.T) {
	t.Parallel()
	details := ToDAGRunDetails(ir.DAGRunStatus{
		Name: "test-dag", DAGRunID: "run-1",
		Nodes: []*ir.Node{
			{
				Step: ir.Step{Name: "triage"},
				MCPConnections: []ir.NodeMCPConnection{
					{Name: "docs", Account: "ops@example.com", LastOutcome: "approval_required"},
					{Name: "tracker", Failure: ir.ConnectionNeedsAttention},
				},
				MCPCalls:   3,
				MCPRefused: 1,
			},
			{Step: ir.Step{Name: "copy"}},
		},
	})

	assert.Equal(t, &[]openapi.NodeMCPConnection{
		{Name: "docs", Account: ptrOf("ops@example.com"), LastOutcome: ptrOf("approval_required")},
		{Name: "tracker", Failure: ptrOf(openapi.NodeMCPConnectionFailureNeedsAttention)},
	}, details.Nodes[0].McpConnections)
	assert.Equal(t, ptrOf(3), details.Nodes[0].McpCalls)
	assert.Equal(t, ptrOf(1), details.Nodes[0].McpRefused)
	assert.Nil(t, details.Nodes[1].McpConnections)
	assert.Nil(t, details.Nodes[1].McpCalls)
	assert.Nil(t, details.Nodes[1].McpRefused)
}

// A step's usage counts what the tools it ran reported, and names a tool
// whose usage could not be read.
func TestToDAGRunDetailsStepModelUsageSources(t *testing.T) {
	t.Parallel()
	reported := &ir.StepModelUsage{
		Models:   []ir.ModelUsage{{Provider: "openai", Model: "gpt-5", Calls: 1, InputTokens: 10}},
		Reported: []ir.ReportedModelUsage{{Source: "opencode:s1:0", Models: []ir.ModelUsage{{Provider: "openai", Model: "gpt-5", Calls: 4, InputTokens: 40}}}},
	}
	details := ToDAGRunDetails(ir.DAGRunStatus{Name: "test-dag", DAGRunID: "run-1", Nodes: []*ir.Node{
		{Step: ir.Step{Name: "code"}, ModelUsage: reported},
		{Step: ir.Step{Name: "agent"}, ModelUsage: &ir.StepModelUsage{NotReported: "claude"}},
	}})

	models := *details.Nodes[0].ModelUsage.Models
	require.Len(t, models, 1)
	assert.Equal(t, int64(5), models[0].Calls)
	assert.Equal(t, int64(50), *models[0].InputTokens)

	require.NotNil(t, details.Nodes[1].ModelUsage)
	assert.Equal(t, "claude", *details.Nodes[1].ModelUsage.NotReported)
	assert.Equal(t, int64(5), (*details.ModelUsage.Models)[0].Calls)
	require.NotNil(t, details.ModelUsage.NotReported, "the run's total leaves out a tool's usage")
	assert.Equal(t, "claude", *details.ModelUsage.NotReported)
}

func TestToDAGRunDetailsIncludesAttemptID(t *testing.T) {
	t.Parallel()
	details := ToDAGRunDetails(ir.DAGRunStatus{Name: "test-dag", DAGRunID: "run-1", AttemptID: "attempt-2"})
	require.NotNil(t, details.AttemptId)
	assert.Equal(t, "attempt-2", *details.AttemptId)
}

func TestTriggerActorFromContext(t *testing.T) {
	t.Parallel()

	ctx := auth.WithUser(context.Background(), &auth.User{Username: "alice"})
	assert.Equal(t, "alice", triggerActorFromContext(ctx))
	assert.Empty(t, triggerActorFromContext(context.Background()))
}

func TestToDAGRunDetailsIncludesHumanTaskContract(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:     "test-dag",
		DAGRunID: "run-1",
		Status:   ir.Waiting,
		Nodes: []*ir.Node{{
			Step: ir.Step{
				ID:   "review",
				Name: "Review",
				HumanTask: &ir.HumanTaskConfig{
					Prompt:    "Confirm the release",
					Form:      json.RawMessage(`{"type":"object","properties":{"count":{"type":"integer","maximum":9007199254740993}}}`),
					Artifacts: []string{"changes.diff", "reports/test.html"},
				},
			},
			Status:         ir.NodeSucceeded,
			HumanTaskInput: json.RawMessage(`{}`),
		}},
	}

	details := ToDAGRunDetails(status)
	require.Len(t, details.Nodes, 1)
	require.NotNil(t, details.Nodes[0].Step.HumanTask)
	assert.Equal(t, "Confirm the release", details.Nodes[0].Step.HumanTask.Prompt)
	require.NotNil(t, details.Nodes[0].Step.HumanTask.Artifacts)
	assert.Equal(t, []string{"changes.diff", "reports/test.html"}, *details.Nodes[0].Step.HumanTask.Artifacts)
	require.NotNil(t, details.Nodes[0].Step.HumanTask.Form)
	assert.Equal(t, "object", (*details.Nodes[0].Step.HumanTask.Form)["type"])
	properties := (*details.Nodes[0].Step.HumanTask.Form)["properties"].(map[string]any)
	count := properties["count"].(map[string]any)
	assert.Equal(t, json.Number("9007199254740993"), count["maximum"])
	require.NotNil(t, details.HumanTaskResumePending)
	assert.True(t, *details.HumanTaskResumePending)
}

func TestToDAGRunDetailsIncludesHumanTaskPushBack(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:     "test-dag",
		DAGRunID: "run-1",
		Status:   ir.Waiting,
		Nodes: []*ir.Node{
			{
				Step: ir.Step{ID: "review", Name: "Review", HumanTask: &ir.HumanTaskConfig{
					Prompt: "Review",
					PushBack: &ir.HumanTaskPushBackConfig{
						RewindTo: "implement",
						Form:     json.RawMessage(`{"type":"object","properties":{"feedback":{"type":"string"}},"additionalProperties":false}`),
					},
				}},
				Status: ir.NodeWaiting,
			},
			{
				Step: ir.Step{ID: "confirm", Name: "Confirm", HumanTask: &ir.HumanTaskConfig{
					Prompt:   "Confirm",
					PushBack: &ir.HumanTaskPushBackConfig{RewindTo: "implement"},
				}},
				Status: ir.NodeWaiting,
			},
		},
	}

	details := ToDAGRunDetails(status)
	require.Len(t, details.Nodes, 2)

	pushBack := details.Nodes[0].Step.HumanTask.PushBack
	require.NotNil(t, pushBack)
	assert.Equal(t, "implement", pushBack.RewindTo)
	require.NotNil(t, pushBack.Form)
	assert.Equal(t, false, (*pushBack.Form)["additionalProperties"])

	pushBack = details.Nodes[1].Step.HumanTask.PushBack
	require.NotNil(t, pushBack)
	assert.Equal(t, "implement", pushBack.RewindTo)
	assert.Nil(t, pushBack.Form)
}

func TestToDAGRunDetailsTreatsNullHumanTaskFormAsAbsent(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:     "test-dag",
		DAGRunID: "run-1",
		Nodes: []*ir.Node{{
			Step: ir.Step{HumanTask: &ir.HumanTaskConfig{Form: json.RawMessage(`null`)}},
		}},
	}

	details := ToDAGRunDetails(status)

	require.Len(t, details.Nodes, 1)
	require.NotNil(t, details.Nodes[0].Step.HumanTask)
	assert.Nil(t, details.Nodes[0].Step.HumanTask.Form)
}

func TestToDAGRunDetailsTreatsHumanTaskFormWithTrailingDataAsAbsent(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:     "test-dag",
		DAGRunID: "run-1",
		Nodes: []*ir.Node{{
			Step: ir.Step{HumanTask: &ir.HumanTaskConfig{
				Form: json.RawMessage(`{"type":"object"} trailing`),
			}},
		}},
	}

	details := ToDAGRunDetails(status)

	require.Len(t, details.Nodes, 1)
	require.NotNil(t, details.Nodes[0].Step.HumanTask)
	assert.Nil(t, details.Nodes[0].Step.HumanTask.Form)
}

func TestToDAGRunDetailsIncludesError(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:     "test-dag",
		DAGRunID: "run-1",
		Status:   ir.Failed,
		Error:    "field 'actions.broken_action.input_schema': failed to parse schema JSON",
	}

	details := ToDAGRunDetails(status)
	require.NotNil(t, details.Error)
	assert.Equal(t, status.Error, *details.Error)
}

func TestToDAGRunDetailsOmitsErrorWhenEmpty(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:     "test-dag",
		DAGRunID: "run-1",
		Status:   ir.Succeeded,
	}

	details := ToDAGRunDetails(status)
	assert.Nil(t, details.Error)
}

func TestToDAGRunSummaryOmitsAutoRetryLimitWhenUnconfigured(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:           "test-dag",
		DAGRunID:       "run-1",
		AutoRetryCount: 0,
		AutoRetryLimit: 0,
		Status:         ir.Failed,
	}

	summary := toDAGRunSummary(status)
	assert.Nil(t, summary.AutoRetryLimit)
	assert.False(t, summary.ArtifactsAvailable)
}

func TestToDAGRunDetailsOmitsAutoRetryLimitWhenUnconfigured(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:           "test-dag",
		DAGRunID:       "run-1",
		AutoRetryCount: 0,
		AutoRetryLimit: 0,
		Status:         ir.Failed,
	}

	details := ToDAGRunDetails(status)
	assert.Nil(t, details.AutoRetryLimit)
	assert.False(t, details.ArtifactsAvailable)
}

func TestToDAGRunSummarySetsProfileNameWhenPresent(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:        "test-dag",
		DAGRunID:    "run-1",
		Status:      ir.Succeeded,
		ProfileName: "prod",
	}

	summary := toDAGRunSummary(status)
	require.NotNil(t, summary.ProfileName)
	assert.Equal(t, "prod", string(*summary.ProfileName))
}

func TestToDAGRunSummaryOmitsProfileNameWhenEmpty(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:     "test-dag",
		DAGRunID: "run-1",
		Status:   ir.Succeeded,
	}

	summary := toDAGRunSummary(status)
	assert.Nil(t, summary.ProfileName)
}

func TestToDAGRunDetailsSetsProfileNameWhenPresent(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:        "test-dag",
		DAGRunID:    "run-1",
		Status:      ir.Succeeded,
		ProfileName: "prod",
	}

	details := ToDAGRunDetails(status)
	require.NotNil(t, details.ProfileName)
	assert.Equal(t, "prod", string(*details.ProfileName))
}

func TestToDAGRunDetailsOmitsProfileNameWhenEmpty(t *testing.T) {
	t.Parallel()
	status := ir.DAGRunStatus{
		Name:     "test-dag",
		DAGRunID: "run-1",
		Status:   ir.Succeeded,
	}

	details := ToDAGRunDetails(status)
	assert.Nil(t, details.ProfileName)
}

func TestToDAGDetailsIncludesParamDefDescriptions(t *testing.T) {
	t.Parallel()
	details := toDAGDetails(&ir.DAG{
		Name: "described-params",
		ParamDefs: []ir.ParamDef{
			{
				Name:        "notes",
				Type:        ir.ParamDefTypeString,
				Description: "Free-form operator notes",
			},
		},
	})

	require.NotNil(t, details)
	require.NotNil(t, details.ParamDefs)
	require.Len(t, *details.ParamDefs, 1)
	require.NotNil(t, (*details.ParamDefs)[0].Description)
	assert.Equal(t, "Free-form operator notes", *(*details.ParamDefs)[0].Description)
}

func TestToDAGDetailsIncludesDateNames(t *testing.T) {
	t.Parallel()
	details := toDAGDetails(&ir.DAG{
		Name:  "dated",
		Dates: []ir.DateSpec{{Name: "run_date"}, {Name: "prev_day"}},
	})
	require.NotNil(t, details.DateNames)
	assert.Equal(t, []string{"run_date", "prev_day"}, *details.DateNames)

	assert.Nil(t, toDAGDetails(&ir.DAG{Name: "undated"}).DateNames)
}

func TestToDAGDetailsIncludesQueue(t *testing.T) {
	t.Parallel()
	details := toDAGDetails(&ir.DAG{Name: "test-dag", Queue: "normal"})
	require.NotNil(t, details.Queue)
	assert.Equal(t, "normal", *details.Queue)
}

func TestToDAGDetailsIncludesHistoryRetentionRuns(t *testing.T) {
	t.Parallel()
	details := toDAGDetails(&ir.DAG{
		Name:              "retention-runs",
		HistRetentionRuns: 3,
	})

	require.NotNil(t, details)
	require.NotNil(t, details.HistRetentionRuns)
	assert.Equal(t, 3, *details.HistRetentionRuns)
}

func TestToDAGIncludesResources(t *testing.T) {
	t.Parallel()
	limits, err := ir.NewResourceLimits("500m", "1Gi")
	require.NoError(t, err)

	dag := toDAG(&ir.DAG{
		Name:      "limited-dag",
		Resources: &ir.Resources{Limits: limits},
	})

	require.NotNil(t, dag.Resources)
	require.NotNil(t, dag.Resources.Limits)
	require.NotNil(t, dag.Resources.Limits.Cpu)
	assert.Equal(t, "500m", *dag.Resources.Limits.Cpu)
	require.NotNil(t, dag.Resources.Limits.Memory)
	assert.Equal(t, "1Gi", *dag.Resources.Limits.Memory)
}

func TestToDAGDetailsIncludesResources(t *testing.T) {
	t.Parallel()
	limits, err := ir.NewResourceLimits("750m", "512Mi")
	require.NoError(t, err)

	details := toDAGDetails(&ir.DAG{
		Name:      "limited-dag",
		Resources: &ir.Resources{Limits: limits},
	})

	require.NotNil(t, details)
	require.NotNil(t, details.Resources)
	require.NotNil(t, details.Resources.Limits)
	require.NotNil(t, details.Resources.Limits.Cpu)
	assert.Equal(t, "750m", *details.Resources.Limits.Cpu)
	require.NotNil(t, details.Resources.Limits.Memory)
	assert.Equal(t, "512Mi", *details.Resources.Limits.Memory)
}

func TestToDAGDetailsIncludesParamSchema(t *testing.T) {
	t.Parallel()
	details := toDAGDetails(&ir.DAG{
		Name:        "schema-params",
		ParamSchema: json.RawMessage(`{"type":"object","properties":{"region":{"type":"string"}}}`),
	})

	require.NotNil(t, details)
	require.NotNil(t, details.ParamSchema)

	properties, ok := (*details.ParamSchema)["properties"].(map[string]any)
	require.True(t, ok)

	region, ok := properties["region"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "string", region["type"])
}

func TestToDAGDetailsOmitsInvalidParamSchema(t *testing.T) {
	t.Parallel()
	t.Run("missing schema", func(t *testing.T) {
		details := toDAGDetails(&ir.DAG{Name: "no-schema"})

		require.NotNil(t, details)
		assert.Nil(t, details.ParamSchema)
	})

	t.Run("malformed schema", func(t *testing.T) {
		details := toDAGDetails(&ir.DAG{
			Name:        "bad-schema",
			ParamSchema: json.RawMessage(`{"type":"object"`),
		})

		require.NotNil(t, details)
		assert.Nil(t, details.ParamSchema)
	})
}

func TestToDAGDetailsIncludesArtifactsDir(t *testing.T) {
	t.Parallel()
	details := toDAGDetails(&ir.DAG{
		Name: "artifacts-dir",
		Artifacts: &ir.ArtifactsConfig{
			Enabled: true,
			Dir:     "/var/lib/dagu/artifacts",
		},
	})

	require.NotNil(t, details)
	require.NotNil(t, details.Artifacts)
	assert.True(t, details.Artifacts.Enabled)
	require.NotNil(t, details.Artifacts.Dir)
	assert.Equal(t, "/var/lib/dagu/artifacts", *details.Artifacts.Dir)
}

func TestToDAGRunDetailsIncludesLifecycleHandlers(t *testing.T) {
	t.Parallel()
	handler := func(name string) *ir.Node {
		return &ir.Node{
			Step:      ir.Step{Name: name},
			Status:    ir.NodeSucceeded,
			Stdout:    name + ".out",
			StartedAt: "2026-07-25T12:50:56Z",
		}
	}

	status := ir.DAGRunStatus{
		Name:      "test-dag",
		DAGRunID:  "run-1",
		Status:    ir.Succeeded,
		OnInit:    handler("onInit"),
		OnWait:    handler("onWait"),
		OnSuccess: handler("onSuccess"),
		OnFailure: handler("onFailure"),
		OnAbort:   handler("onAbort"),
		OnExit:    handler("onExit"),
	}

	details := ToDAGRunDetails(status)

	require.NotNil(t, details.OnInit)
	assert.Equal(t, "onInit", details.OnInit.Step.Name)
	assert.Equal(t, "onInit.out", details.OnInit.Stdout)
	require.NotNil(t, details.OnWait)
	assert.Equal(t, "onWait", details.OnWait.Step.Name)
	require.NotNil(t, details.OnSuccess)
	require.NotNil(t, details.OnFailure)
	require.NotNil(t, details.OnAbort)
	require.NotNil(t, details.OnExit)
}

// A running step tells what it waits for. A step that ended does not, even
// when its process ended during the wait and left the record.
func TestToNodeWaitingFor(t *testing.T) {
	t.Parallel()
	wait := &ir.StepWait{Kind: ir.WaitService, Target: "api.github.com", Reason: "got status 503", Since: "2026-12-31T00:00:00Z"}

	running := toNode(&ir.Node{Step: ir.Step{Name: "publish"}, Status: ir.NodeRunning, WaitingFor: wait})
	require.NotNil(t, running.WaitingFor)
	assert.Equal(t, openapi.StepWait{
		Kind:   openapi.WaitKindService,
		Target: new("api.github.com"),
		Reason: "got status 503",
		Since:  "2026-12-31T00:00:00Z",
	}, *running.WaitingFor)

	aborted := toNode(&ir.Node{Step: ir.Step{Name: "publish"}, Status: ir.NodeAborted, WaitingFor: wait})
	assert.Nil(t, aborted.WaitingFor)
}

// A run whose steps all wait tells what it waits for, in its details and in
// lists. The internet has no target.
func TestToDAGRunWaitingFor(t *testing.T) {
	t.Parallel()
	wait := &ir.StepWait{Kind: ir.WaitInternet, Reason: "no answer within 10s", Since: "2026-12-31T00:00:00Z"}
	status := ir.DAGRunStatus{
		DAGRunID: "run-1",
		Status:   ir.Running,
		Nodes:    []*ir.Node{{Step: ir.Step{Name: "upload"}, Status: ir.NodeRunning, WaitingFor: wait}},
	}
	want := &openapi.StepWait{Kind: openapi.WaitKindInternet, Reason: "no answer within 10s", Since: "2026-12-31T00:00:00Z"}

	assert.Equal(t, want, toDAGRunSummary(status).WaitingFor)
	assert.Equal(t, want, ToDAGRunDetails(status).WaitingFor)
	assert.Equal(t, want, toActivityRun(&status).WaitingFor)
	assert.Equal(t, want, toServiceDAGRun(status).WaitingFor)
	data, err := json.Marshal(toDAGRunSummary(status))
	require.NoError(t, err)
	assert.NotContains(t, string(data), `"target"`)
}

// A chat step's node tells that a message waits and who ended the chat,
// never the text of the message, and an ask_user step's tells it asks.
func TestToNodeChat(t *testing.T) {
	t.Parallel()
	pending := toNode(&ir.Node{
		Step: ir.Step{Name: "plan", Chat: true},
		Chat: &ir.NodeChat{Message: &ir.ChatMessage{Content: "use token s3cr3t", By: "alice"}},
	})
	require.NotNil(t, pending.Step.Chat)
	assert.True(t, *pending.Step.Chat)
	require.NotNil(t, pending.Chat)
	assert.Equal(t, openapi.NodeChat{MessagePending: new(true)}, *pending.Chat)
	data, err := json.Marshal(pending)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "s3cr3t")

	ended := toNode(&ir.Node{
		Step: ir.Step{Name: "plan", Chat: true},
		Chat: &ir.NodeChat{EndedAt: "2026-12-20T00:00:00Z", EndedBy: "alice"},
	})
	assert.Equal(t, openapi.NodeChat{EndedAt: new("2026-12-20T00:00:00Z"), EndedBy: new("alice")}, *ended.Chat)

	asking := toNode(&ir.Node{Step: ir.Step{Name: "fix", AskUser: true}})
	require.NotNil(t, asking.Step.AskUser)
	assert.True(t, *asking.Step.AskUser)
}

func TestToNodeIncludesNormalizedPushBackHistory(t *testing.T) {
	t.Parallel()
	node := &ir.Node{
		Step: ir.Step{
			Name: "review",
			Approval: &ir.ApprovalConfig{
				Input: []string{"FEEDBACK"},
			},
		},
		Status:                 ir.NodeWaiting,
		StartedAt:              "2026-04-26T06:00:00Z",
		FinishedAt:             "2026-04-26T06:01:00Z",
		HumanTaskCompletedBy:   "operator",
		HumanTaskCompletedByID: "user-1",
		ApprovedBy:             "approver",
		ApprovedByID:           "user-2",
		RejectedBy:             "reviewer",
		RejectedByID:           "user-3",
		Stdout:                 "stdout.log",
		Stderr:                 "stderr.log",
		ApprovalIteration:      1,
		PushBackInputs:         map[string]string{"FEEDBACK": "revise the summary", "IGNORED": "x"},
		PushBackHistory: []ir.PushBackEntry{{
			Iteration: 1,
			By:        "reviewer",
			ByID:      "user-3",
			At:        "2026-04-26T06:02:00Z",
			Inputs:    map[string]string{"FEEDBACK": "revise the summary", "IGNORED": "x"},
		}},
	}

	result := toNode(node)
	require.NotNil(t, result.HumanTaskCompletedBy)
	assert.Equal(t, "operator", *result.HumanTaskCompletedBy)
	require.NotNil(t, result.HumanTaskCompletedById)
	assert.Equal(t, "user-1", *result.HumanTaskCompletedById)
	require.NotNil(t, result.ApprovedById)
	assert.Equal(t, "user-2", *result.ApprovedById)
	require.NotNil(t, result.RejectedById)
	assert.Equal(t, "user-3", *result.RejectedById)

	require.NotNil(t, result.PushBackHistory)
	require.Len(t, *result.PushBackHistory, 1)
	entry := (*result.PushBackHistory)[0]
	assert.Equal(t, 1, entry.Iteration)
	require.NotNil(t, entry.By)
	assert.Equal(t, "reviewer", *entry.By)
	require.NotNil(t, entry.ById)
	assert.Equal(t, "user-3", *entry.ById)
	require.NotNil(t, entry.At)
	assert.Equal(t, "2026-04-26T06:02:00Z", entry.At.UTC().Format(time.RFC3339))
	require.NotNil(t, entry.Inputs)
	assert.Equal(t, "revise the summary", (*entry.Inputs)["FEEDBACK"])
	_, ok := (*entry.Inputs)["IGNORED"]
	assert.False(t, ok)
}

func TestToAgentSession(t *testing.T) {
	t.Parallel()
	session := toAgentSession(&ir.AgentSession{
		Provider: "browser",
		State:    ir.AgentSessionWaiting,
		Interactions: []ir.AgentInteraction{
			{ID: "ask-1-1", Kind: ir.AgentInteractionQuestion, Status: ir.AgentInteractionPending, ExpiresAt: "2026-09-24T12:00:00Z"},
			{ID: "perm-1", Kind: ir.AgentInteractionPermission, Status: ir.AgentInteractionPending},
		},
		Events: []ir.AgentSessionEvent{
			{Sequence: 1, ID: "computer-1-1", Type: "tool", Name: "launch", DurationMs: 40},
			{Sequence: 2, ID: "computer-1-2", Type: "tool", Name: "act", Via: "screen", DurationMs: 300, Tokens: 0},
		},
	})

	require.NotNil(t, session.Interactions)
	interactions := *session.Interactions
	require.Len(t, interactions, 2)
	require.NotNil(t, interactions[0].ExpiresAt)
	assert.Equal(t, "2026-09-24T12:00:00Z", *interactions[0].ExpiresAt)
	assert.Nil(t, interactions[1].ExpiresAt)

	// An operation that decides nothing has no via, and a replay that used
	// no tokens has none, as every zero-valued optional field is omitted.
	require.NotNil(t, session.Events)
	events := *session.Events
	require.Len(t, events, 2)
	assert.Nil(t, events[0].Via)
	require.NotNil(t, events[1].Via)
	assert.Equal(t, "screen", *events[1].Via)
	assert.Nil(t, events[1].Tokens)
	require.NotNil(t, events[1].DurationMs)
	assert.Equal(t, int64(300), *events[1].DurationMs)
}

func TestToDAGIncludesTypedSchedules(t *testing.T) {
	t.Parallel()
	cronSchedule, err := ir.NewCronSchedule("*/5 * * * *")
	require.NoError(t, err)
	cronSchedule.Profile = "prod"

	oneOffSchedule, err := ir.NewOneOffSchedule("2026-03-29T02:10:00+01:00")
	require.NoError(t, err)

	dag := toDAG(&ir.DAG{
		Name:     "typed-schedules",
		Schedule: []ir.Schedule{cronSchedule, oneOffSchedule},
	})

	require.NotNil(t, dag.Schedule)
	require.Len(t, *dag.Schedule, 2)

	cronAPI := (*dag.Schedule)[0]
	require.NotNil(t, cronAPI.Kind)
	assert.Equal(t, openapi.ScheduleKindCron, *cronAPI.Kind)
	assert.Equal(t, "*/5 * * * *", cronAPI.Expression)
	require.NotNil(t, cronAPI.Profile)
	assert.Equal(t, "prod", string(*cronAPI.Profile))
	assert.Nil(t, cronAPI.At)

	oneOffAPI := (*dag.Schedule)[1]
	require.NotNil(t, oneOffAPI.At)
	require.NotNil(t, oneOffAPI.Kind)
	assert.Equal(t, openapi.ScheduleKindAt, *oneOffAPI.Kind)
	assert.Empty(t, oneOffAPI.Expression)

	expectedAt, err := time.Parse(time.RFC3339, "2026-03-29T02:10:00+01:00")
	require.NoError(t, err)
	assert.True(t, expectedAt.Equal(*oneOffAPI.At))
}

func TestToDAGDetailsIncludesTypedSchedules(t *testing.T) {
	t.Parallel()
	oneOffSchedule, err := ir.NewOneOffSchedule("2026-03-29T02:10:00Z")
	require.NoError(t, err)

	details := toDAGDetails(&ir.DAG{
		Name:     "typed-schedules",
		Schedule: []ir.Schedule{oneOffSchedule},
	})

	require.NotNil(t, details.Schedule)
	require.Len(t, *details.Schedule, 1)
	require.NotNil(t, (*details.Schedule)[0].At)
	require.NotNil(t, (*details.Schedule)[0].Kind)
	assert.Equal(t, openapi.ScheduleKindAt, *(*details.Schedule)[0].Kind)
	assert.Empty(t, (*details.Schedule)[0].Expression)
}

func TestToNodeMapsStatuses(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name        string
		coreStatus  ir.NodeStatus
		apiStatus   openapi.NodeStatus
		statusLabel openapi.NodeStatusLabel
	}{
		{
			name:        "running",
			coreStatus:  ir.NodeRunning,
			apiStatus:   openapi.NodeStatusRunning,
			statusLabel: openapi.NodeStatusLabelRunning,
		},
		{
			name:        "retrying",
			coreStatus:  ir.NodeRetrying,
			apiStatus:   openapi.NodeStatusRetrying,
			statusLabel: openapi.NodeStatusLabelRetrying,
		},
		{
			name:        "partial success",
			coreStatus:  ir.NodePartiallySucceeded,
			apiStatus:   openapi.NodeStatusPartialSuccess,
			statusLabel: openapi.NodeStatusLabelPartiallySucceeded,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			node := &ir.Node{
				Status: tc.coreStatus,
				Step: ir.Step{
					Name: "step-" + tc.name,
				},
			}

			converted := toNode(node)

			assert.Equal(t, tc.apiStatus, converted.Status)
			assert.Equal(t, tc.statusLabel, converted.StatusLabel)
		})
	}
}

func TestToDAGRunDetailsIncludesBuildMetadata(t *testing.T) {
	t.Parallel()

	status := ir.DAGRunStatus{
		Name:     "build-dag",
		DAGRunID: "run-2",
		Status:   ir.Succeeded,
		NoReuse:  true,
		Nodes: []*ir.Node{{
			Step: ir.Step{
				ID:           "build",
				Name:         "build",
				Inputs:       []ir.StepInputDeclaration{{Name: "source", Path: "/data/source.txt"}},
				Outputs:      []ir.StepOutputDeclaration{{Name: "artifact", Path: "/data/artifact.txt"}},
				Dependencies: []string{"scripts/**", "config/app.yaml"},
			},
			Status: ir.NodeSucceeded,
			Build: &ir.BuildExecution{
				Decision:    "reuse",
				Phase:       "complete",
				Reason:      "matched",
				ProducerRun: ir.NewDAGRunRef("build-dag", "run-1"),
			},
		}},
	}

	details := ToDAGRunDetails(status)
	require.NotNil(t, details.NoReuse)
	assert.True(t, *details.NoReuse)
	require.Len(t, details.Nodes, 1)
	require.NotNil(t, details.Nodes[0].Build)
	assert.Equal(t, openapi.BuildExecutionDecision("reuse"), details.Nodes[0].Build.Decision)
	require.NotNil(t, details.Nodes[0].Build.ProducerRun)
	assert.Equal(t, "run-1", *details.Nodes[0].Build.ProducerRun.Id)
	require.NotNil(t, details.Nodes[0].Step.Inputs)
	assert.Equal(t, "/data/source.txt", (*details.Nodes[0].Step.Inputs)[0].Path)
	require.NotNil(t, details.Nodes[0].Step.Dependencies)
	assert.Equal(t, []string{"scripts/**", "config/app.yaml"}, *details.Nodes[0].Step.Dependencies)
	require.NotNil(t, details.Nodes[0].Step.Outputs)
	require.NotNil(t, (*details.Nodes[0].Step.Outputs)[0].Path)
	assert.Equal(t, "/data/artifact.txt", *(*details.Nodes[0].Step.Outputs)[0].Path)
}

// Only a hold gives a step the status on_hold, so a person cannot set it.
func TestNodeStatusMappingIsExhaustive(t *testing.T) {
	t.Parallel()

	expected := map[openapi.NodeStatus]ir.NodeStatus{
		openapi.NodeStatusNotStarted:     ir.NodeNotStarted,
		openapi.NodeStatusRunning:        ir.NodeRunning,
		openapi.NodeStatusFailed:         ir.NodeFailed,
		openapi.NodeStatusAborted:        ir.NodeAborted,
		openapi.NodeStatusSuccess:        ir.NodeSucceeded,
		openapi.NodeStatusSkipped:        ir.NodeSkipped,
		openapi.NodeStatusPartialSuccess: ir.NodePartiallySucceeded,
		openapi.NodeStatusWaiting:        ir.NodeWaiting,
		openapi.NodeStatusRejected:       ir.NodeRejected,
		openapi.NodeStatusRetrying:       ir.NodeRetrying,
	}

	assert.Len(t, nodeStatusMapping, len(expected))
	assert.Equal(t, expected, nodeStatusMapping)
}

// Agent DAGs were previously called controller DAGs. Run status files written
// before the rename name the synthesized step __controller__ and store its
// progress under controllerState; the agent detail view must still populate
// from them.
func TestToDAGRunDetailsReadsLegacyControllerRunState(t *testing.T) {
	t.Parallel()
	legacyStatus := `{
		"name": "cleanup",
		"dagRunId": "run-1",
		"nodes": [{
			"step": {"name": "__controller__", "executorConfig": {"type": "controller"}},
			"controllerState": {
				"tasks": [{"name": "vocabulary", "description": "Completed when clean.", "status": "done"}],
				"events": [{"turn": 1, "kind": "action", "name": "check_vocabulary", "status": "succeeded"}]
			}
		}]
	}`

	status, err := ir.StatusFromJSON(legacyStatus)
	require.NoError(t, err)

	details := ToDAGRunDetails(*status)

	require.NotNil(t, details.AgentTasks)
	require.Len(t, *details.AgentTasks, 1)
	assert.Equal(t, "vocabulary", (*details.AgentTasks)[0].Name)

	require.NotNil(t, details.AgentEvents)
	require.Len(t, *details.AgentEvents, 1)
	assert.Equal(t, "check_vocabulary", *(*details.AgentEvents)[0].Name)
}

// A node may carry agentState written as an explicit JSON null. That is no more
// a value than a missing field, so legacy progress recorded alongside it still
// has to reach the detail view.
func TestToDAGRunDetailsPrefersLegacyStateOverNullAgentState(t *testing.T) {
	t.Parallel()
	legacyStatus := `{
		"name": "cleanup",
		"dagRunId": "run-1",
		"nodes": [{
			"step": {"name": "__controller__"},
			"agentState": null,
			"controllerState": {
				"tasks": [{"name": "vocabulary", "description": "Completed when clean.", "status": "done"}]
			}
		}]
	}`

	status, err := ir.StatusFromJSON(legacyStatus)
	require.NoError(t, err)

	details := ToDAGRunDetails(*status)

	require.NotNil(t, details.AgentTasks)
	require.Len(t, *details.AgentTasks, 1)
	assert.Equal(t, "vocabulary", (*details.AgentTasks)[0].Name)
}

// The step outputs field describes the authored output contract, so names
// derived from a step's capture configuration must not appear there.
func TestStepOutputsExcludeCapturedDeclarations(t *testing.T) {
	t.Parallel()

	status := ir.DAGRunStatus{
		Name:     "capture-dag",
		DAGRunID: "run-1",
		Status:   ir.Succeeded,
		Nodes: []*ir.Node{{
			Step: ir.Step{
				ID:   "build",
				Name: "build",
				Outputs: []ir.StepOutputDeclaration{
					{Name: "authored"},
					{Name: "derived", Source: ir.StepDeclaredOutputSourceCapture},
				},
			},
			Status: ir.NodeSucceeded,
		}},
	}

	details := ToDAGRunDetails(status)
	require.Len(t, details.Nodes, 1)
	require.NotNil(t, details.Nodes[0].Step.Outputs)
	names := make([]string, 0, len(*details.Nodes[0].Step.Outputs))
	for _, output := range *details.Nodes[0].Step.Outputs {
		names = append(names, output.Name)
	}
	assert.Equal(t, []string{"authored"}, names)
}

// A step that only derives output names has no authored contract to report.
func TestStepOutputsOmittedWhenOnlyCaptured(t *testing.T) {
	t.Parallel()

	status := ir.DAGRunStatus{
		Name:     "capture-dag",
		DAGRunID: "run-2",
		Status:   ir.Succeeded,
		Nodes: []*ir.Node{{
			Step: ir.Step{
				ID:      "build",
				Name:    "build",
				Outputs: []ir.StepOutputDeclaration{{Name: "derived", Source: ir.StepDeclaredOutputSourceCapture}},
			},
			Status: ir.NodeSucceeded,
		}},
	}

	details := ToDAGRunDetails(status)
	require.Len(t, details.Nodes, 1)
	assert.Nil(t, details.Nodes[0].Step.Outputs)
}

func runningLocalStatus() ir.DAGRunStatus {
	return ir.DAGRunStatus{
		Name:         "test-dag",
		DAGRunID:     "run-1",
		Status:       ir.Running,
		PID:          ir.PID(4242),
		PIDStartedAt: 1700000000123,
	}
}

func TestToDAGRunSummaryIncludesProcessForLocalRunningRun(t *testing.T) {
	t.Parallel()
	for _, workerID := range []string{"", "local"} {
		status := runningLocalStatus()
		status.WorkerID = workerID

		summary := toDAGRunSummary(status)

		require.NotNil(t, summary.Process, "workerID %q is local", workerID)
		assert.Equal(t, 4242, summary.Process.Pid)
		assert.Equal(t, int64(1700000000123), summary.Process.StartedAtMs)
	}
}

func TestToDAGRunSummaryOmitsProcessForRemoteRun(t *testing.T) {
	t.Parallel()
	status := runningLocalStatus()
	status.WorkerID = "worker-a@1234"

	summary := toDAGRunSummary(status)

	assert.Nil(t, summary.Process)
}

func TestToDAGRunSummaryOmitsProcessUnlessRunning(t *testing.T) {
	t.Parallel()
	// A waiting run has already ended the process that recorded this identity:
	// resuming it starts a new attempt with a new process.
	for _, status := range []ir.Status{
		ir.NotStarted, ir.Queued, ir.Waiting, ir.Succeeded,
		ir.Failed, ir.Aborted, ir.PartiallySucceeded, ir.Rejected,
	} {
		run := runningLocalStatus()
		run.Status = status

		summary := toDAGRunSummary(run)

		assert.Nil(t, summary.Process, "status %s", status)
	}
}

func TestToDAGRunSummaryOmitsProcessWithoutRecordedIdentity(t *testing.T) {
	t.Parallel()
	for _, identity := range []struct {
		pid       ir.PID
		startedAt int64
	}{{0, 0}, {4242, 0}, {0, 1700000000123}} {
		run := runningLocalStatus()
		run.PID, run.PIDStartedAt = identity.pid, identity.startedAt

		summary := toDAGRunSummary(run)

		assert.Nil(t, summary.Process, "pid %d started %d", identity.pid, identity.startedAt)
	}
}

func TestToDAGRunDetailsIncludesProcessForLocalRunningRun(t *testing.T) {
	t.Parallel()
	details := ToDAGRunDetails(runningLocalStatus())

	require.NotNil(t, details.Process)
	assert.Equal(t, 4242, details.Process.Pid)
	assert.Equal(t, int64(1700000000123), details.Process.StartedAtMs)
}

func TestToDAGRunDetailsOmitsProcessForRemoteRun(t *testing.T) {
	t.Parallel()
	status := runningLocalStatus()
	status.WorkerID = "worker-a@1234"

	details := ToDAGRunDetails(status)

	assert.Nil(t, details.Process)
}

func TestToToolDefinitionsKeepsSource(t *testing.T) {
	got := toToolDefinitions([]ir.ToolDefinition{
		{Name: "a", Source: "dag:billing"},
		{Name: "b"},
	})
	require.NotNil(t, got)
	require.Len(t, *got, 2)
	assert.Equal(t, "dag:billing", *(*got)[0].Source)
	assert.Nil(t, (*got)[1].Source)
}

func TestToSkillDefinitionsKeepsTheVersion(t *testing.T) {
	assert.Nil(t, toSkillDefinitions(nil))

	got := toSkillDefinitions([]ir.SkillDefinition{
		{Name: "a", Description: "About a", Hash: "h1"},
		{Name: "b"},
	})
	require.NotNil(t, got)
	require.Len(t, *got, 2)
	assert.Equal(t, "About a", *(*got)[0].Description)
	assert.Equal(t, "h1", *(*got)[0].Hash, "the record keeps the version of the skill")
	assert.Nil(t, (*got)[1].Description)
	assert.Nil(t, (*got)[1].Hash)
}
