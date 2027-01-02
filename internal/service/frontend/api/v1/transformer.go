// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/humantask"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/rerun"
	"github.com/dagucloud/dagu/v3/internal/runtime/agentloop"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

const maxIntValue = int(^uint(0) >> 1)

func toSchedule(s ir.Schedule) api.Schedule {
	schedule := api.Schedule{}
	if kind := s.GetKind(); kind != "" {
		schedule.Kind = ptrOf(api.ScheduleKind(kind))
	}
	if s.Expression != "" {
		schedule.Expression = s.Expression
	}
	if at, ok := s.OneOffTime(); ok {
		schedule.At = &at
	}
	schedule.Profile = toRuntimeProfileName(s.Profile)
	if s.HasCalendar() {
		schedule.Calendar = ptrOf(s.Calendar)
	}
	if len(s.BusinessDays) > 0 {
		schedule.BusinessDays = ptrOf(append([]int(nil), s.BusinessDays...))
	}
	if len(s.Params) > 0 {
		var overrides map[string]json.RawMessage
		if err := json.Unmarshal(s.Params, &overrides); err == nil && len(overrides) > 0 {
			schedule.ParamOverrideCount = ptrOf(len(overrides))
			schedule.ParamOverrides = ptrOf(paramOverrideTexts(overrides))
		}
	}
	return schedule
}

// paramOverrideTexts returns each override as text: a string as is, and any
// other value as its JSON.
func paramOverrideTexts(overrides map[string]json.RawMessage) map[string]string {
	texts := make(map[string]string, len(overrides))
	for name, raw := range overrides {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			text = string(raw)
		}
		texts[name] = text
	}
	return texts
}

func toDAG(dag *ir.DAG) api.DAG {
	schedules := make([]api.Schedule, len(dag.Schedule))
	for i, s := range dag.Schedule {
		schedules[i] = toSchedule(s)
	}

	return api.DAG{
		Name:          dag.Name,
		Group:         ptrOf(dag.Group),
		Description:   ptrOf(dag.Description),
		Params:        ptrOf(dag.Params),
		DefaultParams: ptrOf(dag.DefaultParams),
		Resources:     toDAGResources(dag.Resources),
		Labels:        ptrOf(dag.Labels.Strings()),
		Tags:          ptrOf(dag.Labels.Strings()),
		Schedule:      ptrOf(schedules),

		RestartPolicy:  toRestartPolicy(dag),
		RestartWaitSec: toRestartWaitSec(dag),
		Disabled:       toDisabled(dag),
	}
}

// toDisabled returns true for a DAG that sets disabled: true, and nil for any
// other DAG so a listing sends the field only for a disabled one.
func toDisabled(dag *ir.DAG) *bool {
	if !dag.Disabled {
		return nil
	}
	return ptrOf(true)
}

// toRestartPolicy returns the restart policy of a service DAG, and nil for any
// other DAG so the field is omitted from the response.
func toRestartPolicy(dag *ir.DAG) *api.RestartPolicy {
	if !dag.RestartPolicy.Enabled() {
		return nil
	}
	return ptrOf(api.RestartPolicy(dag.RestartPolicy))
}

// toRestartWaitSec returns the wait between two runs of a service DAG, and nil
// for any other DAG.
func toRestartWaitSec(dag *ir.DAG) *int {
	if !dag.RestartPolicy.Enabled() {
		return nil
	}
	return ptrOf(int(dag.RestartWait.Seconds()))
}

func toDAGResources(resources *ir.Resources) *api.DAGResources {
	if resources == nil || resources.Limits == nil {
		return nil
	}
	return &api.DAGResources{
		Limits: &api.DAGResourceLimits{
			Cpu:    ptrOf(resources.Limits.CPU),
			Memory: ptrOf(resources.Limits.Memory),
		},
	}
}

func toStep(obj ir.Step) api.Step {
	conditions := make([]api.Condition, len(obj.Preconditions))
	for i := range obj.Preconditions {
		conditions[i] = toPrecondition(obj.Preconditions[i])
	}

	var repeatMode *api.RepeatMode
	if obj.RepeatPolicy.RepeatMode != "" {
		repeatMode = new(api.RepeatMode(obj.RepeatPolicy.RepeatMode))
	}

	repeatPolicy := api.RepeatPolicy{
		Repeat:   repeatMode,
		Interval: ptrOf(int(obj.RepeatPolicy.Interval.Seconds())),
		Limit:    ptrOf(obj.RepeatPolicy.Limit),
		ExitCode: ptrOf(obj.RepeatPolicy.ExitCode),
	}

	if obj.RepeatPolicy.Condition != nil {
		repeatPolicy.Condition = ptrOf(toPrecondition(obj.RepeatPolicy.Condition))
	}

	commands := make([]api.CommandEntry, len(obj.Commands))
	for i, cmd := range obj.Commands {
		entry := api.CommandEntry{
			Command: cmd.Command,
			Args:    ptrOf(cmd.Args),
		}
		// Harness prompts live in CmdWithArgs to preserve multiline text.
		if obj.ExecutorConfig.Type == "harness" && cmd.CmdWithArgs != "" {
			entry.Command = cmd.CmdWithArgs
			entry.Args = nil
		}
		commands[i] = entry
	}

	step := api.Step{
		Name:          obj.Name,
		Id:            ptrOf(obj.ID),
		Description:   ptrOf(obj.Description),
		Commands:      ptrOf(commands),
		Depends:       ptrOf(obj.Depends),
		Dir:           ptrOf(obj.Dir),
		MailOnError:   ptrOf(obj.MailOnError),
		Output:        ptrOf(obj.Output),
		Preconditions: ptrOf(conditions),
		RepeatPolicy:  ptrOf(repeatPolicy),
		Script:        ptrOf(obj.Script),
	}
	if len(obj.Inputs) > 0 {
		inputs := make([]api.StepInputDeclaration, len(obj.Inputs))
		for i, input := range obj.Inputs {
			inputs[i] = api.StepInputDeclaration{Name: input.Name, Path: input.Path}
		}
		step.Inputs = &inputs
	}
	if len(obj.Dependencies) > 0 {
		step.Dependencies = ptrOf(obj.Dependencies)
	}
	if len(obj.InferredDepends) > 0 {
		inferred := make([]string, len(obj.InferredDepends))
		for i, dep := range obj.InferredDepends {
			inferred[i] = dep.Step
		}
		step.InferredDepends = &inferred
	}
	// Only authored declarations belong here. Names derived from a step's
	// capture configuration are not published through DAGU_OUTPUT_FILE and are
	// already visible in the field that configures them.
	if outputs := authoredOutputDeclarations(obj.Outputs); len(outputs) > 0 {
		step.Outputs = &outputs
	}

	if obj.Timeout > 0 {
		step.TimeoutSec = new(int(obj.Timeout.Seconds()))
	}

	if obj.SubDAG != nil {
		step.Call = ptrOf(obj.SubDAG.Name)
		step.Params = ptrOf(obj.SubDAG.Params)
	}
	if obj.Parallel != nil {
		parallel := struct {
			Items         *api.Step_Parallel_Items `json:"items,omitempty"`
			MaxConcurrent *int                     `json:"maxConcurrent,omitempty"`
		}{
			MaxConcurrent: ptrOf(obj.Parallel.MaxConcurrent),
		}

		switch {
		case obj.Parallel.Variable != "":
			items := &api.Step_Parallel_Items{}
			if err := items.FromStepParallelItems1(obj.Parallel.Variable); err == nil {
				parallel.Items = items
			}
		case len(obj.Parallel.Items) > 0:
			itemStrings := make([]string, len(obj.Parallel.Items))
			for i, item := range obj.Parallel.Items {
				itemStrings[i] = item.Value
			}
			items := &api.Step_Parallel_Items{}
			if err := items.FromStepParallelItems0(itemStrings); err == nil {
				parallel.Items = items
			}
		}
		step.Parallel = &parallel
	}

	if obj.ExecutorConfig.Type != "" || obj.ExecutorConfig.Config != nil {
		step.ExecutorConfig = &struct {
			Config *map[string]any `json:"config,omitempty"`
			Type   *string         `json:"type,omitempty"`
		}{
			Type:   ptrOf(obj.ExecutorConfig.Type),
			Config: ptrOf(obj.ExecutorConfig.Config),
		}
	}

	if obj.Approval != nil {
		step.Approval = &api.ApprovalConfig{
			Prompt:   ptrOf(obj.Approval.Prompt),
			Input:    ptrOf(obj.Approval.Input),
			Required: ptrOf(obj.Approval.Required),
			RewindTo: ptrOf(obj.Approval.RewindTo),
		}
	}

	if obj.HumanTask != nil {
		humanTask := &api.HumanTaskConfig{Prompt: obj.HumanTask.Prompt}
		if len(obj.HumanTask.Artifacts) > 0 {
			humanTask.Artifacts = ptrOf(append([]string(nil), obj.HumanTask.Artifacts...))
		}
		humanTask.Form = toHumanTaskForm(obj.HumanTask.Form)
		if pushBack := obj.HumanTask.PushBack; pushBack != nil {
			humanTask.PushBack = &api.HumanTaskPushBackConfig{
				RewindTo: pushBack.RewindTo,
				Form:     toHumanTaskForm(pushBack.Form),
			}
		}
		step.HumanTask = humanTask
	}
	step.Chat = ptrOf(obj.Chat)
	step.AskUser = ptrOf(obj.AskUser)

	if obj.Router != nil {
		routes := make([]struct {
			Pattern string   `json:"pattern"`
			Targets []string `json:"targets"`
		}, len(obj.Router.Routes))
		for i, r := range obj.Router.Routes {
			routes[i] = struct {
				Pattern string   `json:"pattern"`
				Targets []string `json:"targets"`
			}{
				Pattern: r.Pattern,
				Targets: r.Targets,
			}
		}
		step.Router = &struct {
			Routes []struct {
				Pattern string   `json:"pattern"`
				Targets []string `json:"targets"`
			} `json:"routes"`
			Value string `json:"value"`
		}{
			Value:  obj.Router.Value,
			Routes: routes,
		}
	}

	return step
}

func toPrecondition(obj *ir.Condition) api.Condition {
	condition := api.Condition{
		Expected:    ptrOf(obj.Expected),
		ExpectedAny: ptrOf(obj.ExpectedAny),
		Negate:      ptrOf(obj.Negate),
		Error:       ptrOf(""),
	}
	if obj.Condition != "" {
		condition.Condition = ptrOf(obj.Condition)
	}
	if obj.Eval != "" {
		condition.Eval = ptrOf(obj.Eval)
	}
	return condition
}

func toPreconditionResult(result ir.ConditionResult) api.Condition {
	condition := toPrecondition(&result.Condition)
	condition.Error = ptrOf(result.Error)
	return condition
}

// toDAGRunProcess reports the operating system process executing a DAG-run on
// this host, and nil when there is none to report. A finished or waiting
// DAG-run names a process that has already exited, and a DAG-run executed by a
// worker names a process in that worker host's identifier namespace, so
// neither is answerable here.
func toDAGRunProcess(s ir.DAGRunStatus) *api.DAGRunProcess {
	if s.Status != ir.Running || dispatch.IsRemoteWorkerID(s.WorkerID) {
		return nil
	}
	if s.PID <= 0 || s.PIDStartedAt <= 0 {
		return nil
	}
	return &api.DAGRunProcess{Pid: int(s.PID), StartedAtMs: s.PIDStartedAt}
}

func toTriggerType(t ir.TriggerType) *api.TriggerType {
	if t == ir.TriggerTypeUnknown {
		return nil
	}
	return new(api.TriggerType(t.String()))
}

func toDAGRunConditions(status ir.Status, conditions []ir.DAGRunCondition) *[]api.DAGRunCondition {
	if status != ir.Queued && status != ir.Waiting {
		return nil
	}

	result := make([]api.DAGRunCondition, 0, len(conditions))
	for _, condition := range conditions {
		if converted := toDAGRunCondition(&condition); converted != nil {
			result = append(result, *converted)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return &result
}

// toDAGRunCondition returns condition, or nil for none and for one that does
// not decode.
func toDAGRunCondition(condition *ir.DAGRunCondition) *api.DAGRunCondition {
	if condition == nil {
		return nil
	}
	checkedAt, err := time.Parse(time.RFC3339, condition.CheckedAt)
	if err != nil {
		return nil
	}
	conditionStatus, ok := toDAGRunConditionStatus(condition.Status)
	if !ok {
		return nil
	}
	converted := &api.DAGRunCondition{
		Type:      condition.Type,
		Status:    conditionStatus,
		Reason:    condition.Reason,
		Message:   condition.Message,
		CheckedAt: checkedAt,
	}
	if len(condition.WorkerSelector) > 0 {
		converted.WorkerSelector = &condition.WorkerSelector
	}
	return converted
}

func toDAGRunConditionStatus(status string) (api.DAGRunConditionStatus, bool) {
	switch status {
	case string(api.DAGRunConditionStatusFalse):
		return api.DAGRunConditionStatusFalse, true
	case string(api.DAGRunConditionStatusTrue):
		return api.DAGRunConditionStatusTrue, true
	case string(api.DAGRunConditionStatusUnknown):
		return api.DAGRunConditionStatusUnknown, true
	default:
		var zero api.DAGRunConditionStatus
		return zero, false
	}
}

func toRuntimeProfileName(name string) *api.RuntimeProfileName {
	if name == "" {
		return nil
	}
	profileName := api.RuntimeProfileName(name)
	return &profileName
}

func toDAGRunSummary(s ir.DAGRunStatus) api.DAGRunSummary {
	var autoRetryLimit *int
	if s.AutoRetryLimit > 0 {
		autoRetryLimit = ptrOf(s.AutoRetryLimit)
	}
	artifactsAvailable := hasArtifactEntries(s.ArchiveDir)

	return api.DAGRunSummary{
		Name:               s.Name,
		DagRunId:           s.DAGRunID,
		Params:             ptrOf(s.Params),
		ProfileName:        toRuntimeProfileName(s.ProfileName),
		QueuedAt:           ptrOf(s.QueuedAt),
		AutoRetryCount:     s.AutoRetryCount,
		AutoRetryLimit:     autoRetryLimit,
		Conditions:         toDAGRunConditions(s.Status, s.Conditions),
		ScheduleTime:       ptrOf(s.ScheduleTime),
		IntervalStart:      ptrOf(s.IntervalStart),
		NextScheduledAt:    ptrOf(s.NextScheduledAt),
		ScheduleTimezone:   ptrOf(s.ScheduleTimezone),
		StartedAt:          s.StartedAt,
		FinishedAt:         s.FinishedAt,
		ArtifactsAvailable: artifactsAvailable,
		NoReuse:            ptrOf(s.NoReuse),
		Ephemeral:          ephemeralFlag(s),
		Status:             api.Status(s.Status),
		StatusLabel:        api.StatusLabel(s.Status.String()),
		WorkerId:           ptrOf(s.WorkerID),
		Process:            toDAGRunProcess(s),
		TriggerType:        toTriggerType(s.TriggerType),
		TriggerActor:       ptrOf(s.TriggerActor),
		BackfillId:         ptrOf(s.BackfillID),
		RetryDisabled:      retryDisabledPtr(s),
		WaitingFor:         toStepWait(s.WaitingFor()),
		Labels:             &s.Labels,
		Tags:               &s.Labels,
	}
}

// toStepWait converts what a step or a run waits for, or returns nil.
func toStepWait(wait *ir.StepWait) *api.StepWait {
	if wait == nil {
		return nil
	}
	return &api.StepWait{
		Kind:   api.WaitKind(wait.Kind),
		Target: ptrOf(wait.Target),
		Reason: wait.Reason,
		Since:  wait.Since,
	}
}

// ephemeralFlag reports the ephemeral flag of a run, absent for a normal run.
func ephemeralFlag(s ir.DAGRunStatus) *bool {
	if !s.Ephemeral {
		return nil
	}
	return ptrOf(true)
}

// toReusedInputs converts the provenance of the carried outputs of a run.
func toReusedInputs(inputs []ir.ReusedInput) *[]api.ReusedInput {
	if len(inputs) == 0 {
		return nil
	}
	out := make([]api.ReusedInput, 0, len(inputs))
	for _, input := range inputs {
		item := api.ReusedInput{Step: input.Step, RunId: input.RunID, Via: api.ReusedInputVia(input.Via)}
		if input.CapturedAt != "" {
			item.CapturedAt = ptrOf(input.CapturedAt)
		}
		if input.StartedAt != "" {
			item.StartedAt = ptrOf(input.StartedAt)
		}
		if input.FinishedAt != "" {
			item.FinishedAt = ptrOf(input.FinishedAt)
		}
		if len(input.Changes) > 0 {
			item.Changes = ptrOf(stepChangeKinds(input.Changes))
		}
		out = append(out, item)
	}
	return &out
}

func toDAGRunsPageResponse(page persis.DAGRunStatusPage) api.DAGRunsPageResponse {
	dagRuns := make([]api.DAGRunSummary, 0, len(page.Items))
	for _, item := range page.Items {
		if item == nil {
			continue
		}
		dagRuns = append(dagRuns, toDAGRunSummary(*item))
	}

	resp := api.DAGRunsPageResponse{
		DagRuns: dagRuns,
	}
	if page.NextCursor != "" {
		resp.NextCursor = &page.NextCursor
	}
	return resp
}

// ToDAGRunDetails converts a DAGRunStatus to its API representation, with
// the counts of the node runs of each step with nodes.
// This function is exported for use by the SSE package.
func ToDAGRunDetails(s ir.DAGRunStatus) api.DAGRunDetails {
	details := toDAGRunDetails(s, toNodeWithRuns)
	if s.Status == ir.Running {
		setRetryRefusals(&details, rerun.Refusals(context.Background(), &s))
	}
	return details
}

// setRetryRefusals shows why failed steps cannot be retried.
func setRetryRefusals(details *api.DAGRunDetails, refusals map[string]rerun.StepRefusal) {
	for i, node := range details.Nodes {
		refused := refusals[node.Step.Name]
		details.Nodes[i].RetryRefusal = ptrOf(string(refused.Refusal))
		details.Nodes[i].RetryNeedsDownstream = ptrOf(refused.NeedsDownstream)
	}
}

// toDAGRunDetails converts a DAGRunStatus to its API representation, with
// its steps and handlers converted by convertNode.
func toDAGRunDetails(s ir.DAGRunStatus, convertNode func(*ir.Node) api.Node) api.DAGRunDetails {
	preconditions := make([]api.Condition, len(s.Preconditions))
	for i, p := range s.Preconditions {
		preconditions[i] = toPreconditionResult(p)
	}
	nodes := make([]api.Node, len(s.Nodes))
	for i, n := range s.Nodes {
		nodes[i] = convertNode(n)
		nodes[i].FailureId = ptrOf(s.FailureID(n))
	}

	var autoRetryLimit *int
	if s.AutoRetryLimit > 0 {
		autoRetryLimit = ptrOf(s.AutoRetryLimit)
	}
	var runError *string
	if s.Error != "" {
		runError = ptrOf(s.Error)
	}
	artifactsAvailable := hasArtifactEntries(s.ArchiveDir)
	var humanTaskResumePending *bool
	if humantask.ResumePending(&s) {
		humanTaskResumePending = ptrOf(true)
	}

	var approvalPending *bool
	if approvalResumePending(&s) {
		approvalPending = ptrOf(true)
	}

	return api.DAGRunDetails{
		AgentTasks:             agentTaskProgress(s.Nodes),
		AgentEvents:            agentTimeline(s.Nodes),
		RootDAGRunName:         s.Root.Name,
		RootDAGRunId:           s.Root.ID,
		ParentDAGRunName:       ptrOf(s.Parent.Name),
		ParentDAGRunId:         ptrOf(s.Parent.ID),
		BoundNode:              ptrOf(s.BoundNode),
		TargetNodes:            ptrOf(s.TargetNodes),
		ArtifactsAvailable:     artifactsAvailable,
		NoReuse:                ptrOf(s.NoReuse),
		Ephemeral:              ephemeralFlag(s),
		ReusedInputs:           toReusedInputs(s.ReusedInputs),
		Log:                    s.Log,
		Dates:                  toAPIRunDates(s.Dates),
		DefaultSlot:            boolOrNil(s.DefaultSlot),
		Name:                   s.Name,
		Params:                 ptrOf(s.Params),
		DagRunId:               s.DAGRunID,
		Error:                  runError,
		ProfileName:            toRuntimeProfileName(s.ProfileName),
		QueuedAt:               ptrOf(s.QueuedAt),
		AutoRetryCount:         s.AutoRetryCount,
		AutoRetryLimit:         autoRetryLimit,
		Conditions:             toDAGRunConditions(s.Status, s.Conditions),
		ScheduleTime:           ptrOf(s.ScheduleTime),
		IntervalStart:          ptrOf(s.IntervalStart),
		NextScheduledAt:        ptrOf(s.NextScheduledAt),
		ScheduleTimezone:       ptrOf(s.ScheduleTimezone),
		StartedAt:              s.StartedAt,
		FinishedAt:             s.FinishedAt,
		Status:                 api.Status(s.Status),
		StatusLabel:            api.StatusLabel(s.Status.String()),
		WorkerId:               ptrOf(s.WorkerID),
		Process:                toDAGRunProcess(s),
		HumanTaskResumePending: humanTaskResumePending,
		ApprovalResumePending:  approvalPending,
		AttemptId:              ptrOf(s.AttemptID),
		TriggerType:            toTriggerType(s.TriggerType),
		TriggerActor:           ptrOf(s.TriggerActor),
		BackfillId:             ptrOf(s.BackfillID),
		RetryDisabled:          retryDisabledPtr(s),
		WaitingFor:             toStepWait(s.WaitingFor()),
		Preconditions:          ptrOf(preconditions),
		Nodes:                  nodes,
		OnInit:                 ptrOf(convertNode(s.OnInit)),
		OnSuccess:              ptrOf(convertNode(s.OnSuccess)),
		OnFailure:              ptrOf(convertNode(s.OnFailure)),
		OnAbort:                ptrOf(convertNode(s.OnAbort)),
		OnExit:                 ptrOf(convertNode(s.OnExit)),
		OnWait:                 ptrOf(convertNode(s.OnWait)),
		Labels:                 &s.Labels,
		Tags:                   &s.Labels,
		ModelUsage:             toRunModelUsage(s),
	}
}

// toRunModelUsage maps what a run used on models. A run recorded by an
// engine that records usage always has it, empty when the run used no
// model; one recorded before has it only when its steps report some.
func toRunModelUsage(s ir.DAGRunStatus) *api.RunModelUsage {
	usage := s.ModelUsageTotal()
	notReported := s.ModelUsageNotReported()
	if len(usage) == 0 && notReported == "" && !s.ModelUsageRecorded {
		return nil
	}
	result := &api.RunModelUsage{NotReported: ptrOf(notReported)}
	if len(usage) > 0 {
		result.Models = ptrOf(toModelUsage(usage))
	}
	return result
}

// toStepModelUsage maps what a step used on models, its own calls and what
// the tools it ran reported, or nil when there is nothing to show.
func toStepModelUsage(usage *ir.StepModelUsage) *api.StepModelUsage {
	total := usage.Total()
	if len(total) == 0 && (usage == nil || usage.NotReported == "") {
		return nil
	}
	return &api.StepModelUsage{Models: ptrOf(toModelUsage(total)), NotReported: ptrOf(usage.NotReported)}
}

func toModelUsage(usage []ir.ModelUsage) []api.ModelUsage {
	result := make([]api.ModelUsage, len(usage))
	for i, u := range usage {
		result[i] = api.ModelUsage{
			Provider:          u.Provider,
			Model:             u.Model,
			Calls:             u.Calls,
			InputTokens:       ptrOf(u.InputTokens),
			CachedInputTokens: ptrOf(u.CachedInputTokens),
			CacheWriteTokens:  ptrOf(u.CacheWriteTokens),
			OutputTokens:      ptrOf(u.OutputTokens),
			ReasoningTokens:   ptrOf(u.ReasoningTokens),
			Cost:              ptrOf(u.Cost),
			CostReportedCalls: ptrOf(u.CostReportedCalls),
		}
	}
	return result
}

func hasArtifactEntries(archiveDir string) bool {
	if archiveDir == "" {
		return false
	}

	info, err := os.Stat(archiveDir) // #nosec G703 -- callers pass the archive directory stored with a run.
	if err != nil || !info.IsDir() {
		return false
	}

	entries, err := os.ReadDir(archiveDir)
	if err != nil {
		return false
	}

	for _, entry := range entries {
		if !fileutil.IsSymlinkDirEntry(entry) {
			return true
		}
	}
	return false
}

// continuousFlag gives the API value of Node.continuous: set only when true.
func continuousFlag(continuous bool) *bool {
	if !continuous {
		return nil
	}
	return ptrOf(true)
}

func toNode(node *ir.Node) api.Node {
	if node == nil {
		return api.Node{}
	}
	step := toStep(node.Step)
	if node.PreconditionResults != nil {
		preconditions := make([]api.Condition, len(node.PreconditionResults))
		for i, condition := range node.PreconditionResults {
			preconditions[i] = toPreconditionResult(condition)
		}
		step.Preconditions = ptrOf(preconditions)
	}
	result := api.Node{
		DoneCount:              node.DoneCount,
		FinishedAt:             node.FinishedAt,
		Stdout:                 node.Stdout,
		Stderr:                 node.Stderr,
		RetryCount:             node.RetryCount,
		StartedAt:              node.StartedAt,
		Status:                 api.NodeStatus(node.Status),
		StatusLabel:            api.NodeStatusLabel(node.Status.String()),
		Step:                   step,
		Error:                  ptrOf(node.Error),
		SubRuns:                ptrOf(toSubDAGRuns(node.SubRuns)),
		SubRunsRepeated:        ptrOf(toSubDAGRuns(node.EarlierSubRuns())),
		Continuous:             continuousFlag(isContinuousNode(node)),
		HumanTaskCompletedBy:   ptrOf(node.HumanTaskCompletedBy),
		HumanTaskCompletedById: ptrOf(node.HumanTaskCompletedByID),
		ApprovedAt:             ptrOf(node.ApprovedAt),
		ApprovedBy:             ptrOf(node.ApprovedBy),
		ApprovedById:           ptrOf(node.ApprovedByID),
		ApprovalInputs:         ptrOf(node.ApprovalInputs),
		PushBackInputs:         ptrOf(node.PushBackInputs),
		PushBackHistory:        ptrOf(toPushBackHistory(node)),
		RejectedAt:             ptrOf(node.RejectedAt),
		RejectedBy:             ptrOf(node.RejectedBy),
		RejectedById:           ptrOf(node.RejectedByID),
		RejectionReason:        ptrOf(node.RejectionReason),
		ApprovalIteration:      ptrOf(node.ApprovalIteration),
	}
	if hold := node.Hold; hold != nil {
		result.Hold = &api.StepHold{By: ptrOf(hold.By), At: hold.At}
	}
	// A run whose process ended during the wait can leave the record behind.
	if node.Status == ir.NodeRunning {
		result.WaitingFor = toStepWait(node.WaitingFor)
	}
	if node.AgentSession != nil {
		result.AgentSession = toAgentSession(node.AgentSession)
	}
	if chat := node.Chat; chat != nil {
		result.Chat = &api.NodeChat{
			MessagePending: ptrOf(chat.PendingMessage() != nil),
			EndedAt:        ptrOf(chat.EndedAt),
			EndedBy:        ptrOf(chat.EndedBy),
		}
	}
	result.ModelUsage = toStepModelUsage(node.ModelUsage)
	if conn := node.Connection; conn != nil {
		result.Connection = &api.NodeConnection{
			Name:    conn.Name,
			Account: ptrOf(conn.Account),
			Failure: ptrOf(api.NodeConnectionFailure(conn.Failure)),
		}
	}
	if len(node.Identities) > 0 {
		identities := make([]api.NodeIdentity, len(node.Identities))
		for i, identity := range node.Identities {
			identities[i] = api.NodeIdentity{
				Provider: api.ConnectionProviderName(identity.Provider),
				Target:   identity.Target,
				Subject:  identity.Subject,
				TokenId:  identity.TokenID,
				Tokens:   identity.Tokens,
			}
		}
		result.Identities = &identities
	}
	result.ConnectionCause = ptrOf(node.ConnectionCause)
	if len(node.MCPConnections) > 0 {
		conns := make([]api.NodeMCPConnection, len(node.MCPConnections))
		for i, conn := range node.MCPConnections {
			conns[i] = api.NodeMCPConnection{
				Name:        conn.Name,
				Account:     ptrOf(conn.Account),
				LastOutcome: ptrOf(conn.LastOutcome),
				Failure:     ptrOf(api.NodeMCPConnectionFailure(conn.Failure)),
			}
		}
		result.McpConnections = &conns
	}
	result.McpCalls = ptrOf(node.MCPCalls)
	result.McpRefused = ptrOf(node.MCPRefused)
	if sb := node.Sandbox; sb != nil {
		var limits []api.SandboxLimit
		for _, limit := range sb.Limits {
			limits = append(limits, api.SandboxLimit(limit))
		}
		result.Sandbox = &api.NodeSandbox{
			Name:        ptrOf(sb.Name),
			Image:       ptrOf(sb.Image),
			Digest:      ptrOf(sb.Digest),
			Refused:     ptrOf(sb.Refused),
			AllowedBy:   ptrOf(sb.AllowedBy),
			Limits:      ptrOf(limits),
			NotSignedIn: ptrOf(sb.NotSignedIn),
		}
	}
	if node.Build != nil {
		result.Build = &api.BuildExecution{
			Decision:           api.BuildExecutionDecision(node.Build.Decision),
			Phase:              api.BuildExecutionPhase(node.Build.Phase),
			Reason:             string(node.Build.Reason),
			Detail:             ptrOf(node.Build.Detail),
			Fingerprint:        ptrOf(node.Build.Fingerprint),
			MaterializationKey: ptrOf(node.Build.MaterializationKey),
			ProducerAttemptId:  ptrOf(node.Build.ProducerAttemptID),
		}
		if !node.Build.ProducerRun.Zero() {
			result.Build.ProducerRun = &api.BuildProducer{
				Name: ptrOf(node.Build.ProducerRun.Name),
				Id:   ptrOf(node.Build.ProducerRun.ID),
			}
		}
	}
	return result
}

func toAgentSession(session *ir.AgentSession) *api.AgentSession {
	if session == nil {
		return nil
	}
	interactions := make([]api.AgentInteraction, 0, len(session.Interactions))
	for _, interaction := range session.Interactions {
		questions := make([]api.AgentQuestion, 0, len(interaction.Questions))
		for _, question := range interaction.Questions {
			options := make([]api.AgentQuestionOption, 0, len(question.Options))
			for _, option := range question.Options {
				options = append(options, api.AgentQuestionOption{
					Label: option.Label, Description: ptrOf(option.Description),
				})
			}
			questions = append(questions, api.AgentQuestion{
				Header: question.Header, Question: question.Question,
				Options: ptrOf(options), Multiple: ptrOf(question.Multiple), Custom: ptrOf(question.Custom),
			})
		}
		interactions = append(interactions, api.AgentInteraction{
			Id: interaction.ID, Kind: api.AgentInteractionKind(interaction.Kind), Status: api.AgentInteractionStatus(interaction.Status),
			Permission: ptrOf(interaction.Permission), Patterns: ptrOf(interaction.Patterns), AllowForSessionPatterns: ptrOf(interaction.AllowForSessionPatterns),
			Questions: ptrOf(questions), Decision: ptrOf(interaction.Decision), Answers: ptrOf(interaction.Answers),
			CreatedAt: ptrOf(interaction.CreatedAt), ExpiresAt: ptrOf(interaction.ExpiresAt), RespondedAt: ptrOf(interaction.RespondedAt),
			RespondedBy: ptrOf(interaction.RespondedBy), RespondedById: ptrOf(interaction.RespondedByID),
		})
	}
	events := make([]api.AgentSessionEvent, 0, len(session.Events))
	for _, event := range session.Events {
		events = append(events, toAgentSessionEvent(event))
	}
	return &api.AgentSession{
		Provider: session.Provider, ProviderVersion: ptrOf(session.ProviderVersion), SessionId: ptrOf(session.SessionID), Generation: ptrOf(session.Generation),
		Agent: ptrOf(session.Agent), Model: ptrOf(session.Model), Variant: ptrOf(session.Variant),
		State:     api.AgentSessionState(session.State),
		LastError: ptrOf(session.LastError), Interactions: ptrOf(interactions), Events: ptrOf(events),
		Usage: &api.AgentUsage{
			InputTokens: ptrOf(session.Usage.InputTokens), OutputTokens: ptrOf(session.Usage.OutputTokens),
			ReasoningTokens: ptrOf(session.Usage.ReasoningTokens), TotalTokens: ptrOf(session.Usage.TotalTokens), Cost: ptrOf(session.Usage.Cost),
		},
	}
}

func toAgentSessionEvent(event ir.AgentSessionEvent) api.AgentSessionEvent {
	return api.AgentSessionEvent{
		Sequence: event.Sequence, Id: event.ID, Type: event.Type,
		Timestamp: ptrOf(event.Timestamp), Role: ptrOf(event.Role), Content: ptrOf(event.Content),
		Name: ptrOf(event.Name), Status: ptrOf(event.Status), Files: ptrOf(event.Files),
		Position: ptrOf(event.Position), Via: ptrOf(event.Via), DurationMs: ptrOf(event.DurationMs), Tokens: ptrOf(event.Tokens),
	}
}

// toHumanTaskForm decodes a stored human-task form, keeping number precision.
// It returns nil for an empty or unreadable form.
func toHumanTaskForm(raw json.RawMessage) *map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var form map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&form); err != nil || form == nil {
		return nil
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil
	}
	return &form
}

func toPushBackHistory(node *ir.Node) []api.PushBackHistoryEntry {
	if node == nil {
		return nil
	}

	var allowedInputs []string
	if node.Step.Approval != nil {
		allowedInputs = node.Step.Approval.Input
	}
	history := dagrun.NormalizePushBackHistory(
		allowedInputs,
		node.ApprovalIteration,
		node.PushBackInputs,
		node.PushBackHistory,
	)
	if len(history) == 0 {
		return nil
	}

	items := make([]api.PushBackHistoryEntry, len(history))
	for i, entry := range history {
		items[i] = api.PushBackHistoryEntry{
			Iteration: entry.Iteration,
			By:        ptrOf(entry.By),
			ById:      ptrOf(entry.ByID),
			Inputs:    ptrOf(entry.Inputs),
		}
		if entry.At != "" {
			if at, err := time.Parse(time.RFC3339, entry.At); err == nil {
				items[i].At = &at
			}
		}
	}
	return items
}

func toSubDAGRuns(subDAGRuns []ir.SubDAGRun) []api.SubDAGRun {
	result := make([]api.SubDAGRun, len(subDAGRuns))
	for i, w := range subDAGRuns {
		result[i] = api.SubDAGRun{
			DagRunId: w.DAGRunID,
			Params:   ptrOf(w.Params),
			DagName:  ptrOf(w.DAGName),
		}
	}
	return result
}

func toLocalDAG(dag *ir.DAG) api.LocalDag {
	return api.LocalDag{
		Name:   dag.Name,
		Dag:    toDAGDetails(dag),
		Errors: []string{},
	}
}

func toDAGDetails(dag *ir.DAG) *api.DAGDetails {
	if dag == nil {
		return nil
	}

	steps := make([]api.Step, len(dag.Steps))
	for i := range dag.Steps {
		steps[i] = toDefinedStep(dag, &dag.Steps[i])
	}

	handlerOn := toHandlerOn(dag)

	schedules := make([]api.Schedule, len(dag.Schedule))
	for i, s := range dag.Schedule {
		schedules[i] = toSchedule(s)
	}

	preconditions := make([]api.Condition, len(dag.Preconditions))
	for i, p := range dag.Preconditions {
		preconditions[i] = toPrecondition(p)
	}

	var runConfig *api.RunConfig
	if dag.RunConfig != nil {
		runConfig = &api.RunConfig{
			DisableParamEdit: dag.RunConfig.DisableParamEdit,
			DisableRunIdEdit: dag.RunConfig.DisableRunIdEdit,
		}
	}

	var paramDefs *[]api.ParamDef
	if len(dag.ParamDefs) > 0 {
		defs := toParamDefs(dag.ParamDefs)
		paramDefs = ptrOf(defs)
	}

	paramSchema := toJSONObject(dag.ParamSchema)

	var artifacts *api.DAGArtifactsConfig
	if dag.Artifacts != nil {
		artifacts = &api.DAGArtifactsConfig{
			Enabled: dag.Artifacts.Enabled,
			Dir:     ptrOf(dag.Artifacts.Dir),
		}
	}

	var dateNames *[]string
	if len(dag.Dates) > 0 {
		names := make([]string, len(dag.Dates))
		for i, spec := range dag.Dates {
			names[i] = spec.Name
		}
		dateNames = &names
	}

	return &api.DAGDetails{
		Type:              agentDAGType(dag.Type),
		Tasks:             declaredAgentTasks(dag),
		Artifacts:         artifacts,
		DateNames:         dateNames,
		Disabled:          ptrOf(dag.Disabled),
		Name:              dag.Name,
		Description:       ptrOf(dag.Description),
		DefaultParams:     ptrOf(dag.DefaultParams),
		Delay:             ptrOf(int(dag.Delay.Seconds())),
		RestartPolicy:     toRestartPolicy(dag),
		RestartWaitSec:    toRestartWaitSec(dag),
		Env:               ptrOf(dag.Env),
		Group:             ptrOf(dag.Group),
		HandlerOn:         ptrOf(handlerOn),
		HistRetentionDays: ptrOf(dag.HistRetentionDays),
		HistRetentionRuns: ptrOf(dag.HistRetentionRuns),
		Identities:        toDAGIdentities(dag),
		LogDir:            ptrOf(dag.LogDir),
		MaxActiveRuns:     ptrOf(dag.MaxActiveRuns),
		MaxActiveSteps:    ptrOf(dag.MaxActiveSteps),
		NodeRequired:      ptrOf(dag.NodeRequired),
		CanTargetNodes:    ptrOf(!dag.NodeRequired && dag.HasNodeOrSubDAGSteps()),
		Params:            ptrOf(dag.Params),
		ParamDefs:         paramDefs,
		ParamSchema:       paramSchema,
		Queue:             ptrOf(dag.Queue),
		Preconditions:     ptrOf(preconditions),
		Resources:         toDAGResources(dag.Resources),
		Schedule:          ptrOf(schedules),
		Steps:             ptrOf(steps),
		Labels:            ptrOf(dag.Labels.Strings()),
		Tags:              ptrOf(dag.Labels.Strings()),
		RunConfig:         runConfig,
	}
}

// agentDAGType exposes the DAG execution type, which the UI uses to decide
// whether agent-specific views apply.
func agentDAGType(dagType string) *api.DAGType {
	if dagType == "" {
		return nil
	}
	return ptrOf(api.DAGType(dagType))
}

// declaredAgentTasks lists the goals an agent DAG declares, before any
// run has made progress against them.
func declaredAgentTasks(dag *ir.DAG) *[]api.AgentTask {
	if len(dag.Tasks) == 0 {
		return nil
	}
	tasks := make([]api.AgentTask, 0, len(dag.Tasks))
	for _, task := range dag.Tasks {
		tasks = append(tasks, api.AgentTask{
			Name:        task.Name,
			Description: ptrOf(task.Description),
			Status:      api.AgentTaskStatusOpen,
		})
	}
	return &tasks
}

// agentTimeline reports the ordered decisions an agent DAG-run made.
func agentTimeline(nodes []*ir.Node) *[]api.AgentEvent {
	for _, node := range nodes {
		if node == nil || !ir.IsPersistedAgentStepName(node.Step.Name) {
			continue
		}
		recorded := agentloop.EventsFromState(node.AgentState)
		if len(recorded) == 0 {
			return nil
		}
		events := make([]api.AgentEvent, 0, len(recorded))
		for _, e := range recorded {
			events = append(events, api.AgentEvent{
				Turn:          e.Turn,
				Kind:          api.AgentEventKind(e.Kind),
				Name:          ptrOf(e.Name),
				Status:        ptrOf(e.Status),
				Attempt:       ptrOf(e.Attempt),
				Reason:        ptrOf(e.Reason),
				StartedAt:     ptrOf(e.StartedAt),
				FinishedAt:    ptrOf(e.FinishedAt),
				ChildDagRunId: ptrOf(e.ChildDAGRunID),
				ChildDagName:  ptrOf(e.ChildDAGName),
			})
		}
		return &events
	}
	return nil
}

// agentTaskProgress reports goal progress recorded by the agent step
// of an agent DAG-run.
func agentTaskProgress(nodes []*ir.Node) *[]api.AgentTask {
	for _, node := range nodes {
		if node == nil || !ir.IsPersistedAgentStepName(node.Step.Name) {
			continue
		}
		states := agentloop.TasksFromState(node.AgentState)
		if len(states) == 0 {
			return nil
		}
		tasks := make([]api.AgentTask, 0, len(states))
		for _, state := range states {
			status := state.Status
			if status == "" {
				status = agentloop.TaskOpen
			}
			tasks = append(tasks, api.AgentTask{
				Name:        state.Name,
				Description: ptrOf(state.Description),
				Status:      api.AgentTaskStatus(status),
				Reason:      ptrOf(state.Reason),
			})
		}
		return &tasks
	}
	return nil
}

func toJSONObject(raw json.RawMessage) *map[string]any {
	if len(raw) == 0 {
		return nil
	}

	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		slog.Warn(
			"Failed to unmarshal DAG param schema produced by buildRenderableParamSchema",
			"error",
			err,
			"length",
			len(raw),
		)
		return nil
	}
	return &value
}

func toParamDefs(defs []ir.ParamDef) []api.ParamDef {
	result := make([]api.ParamDef, 0, len(defs))
	for _, def := range defs {
		paramDef := api.ParamDef{
			Type:     api.ParamDefType(def.Type),
			Required: ptrOf(def.Required),
		}
		if def.Name != "" {
			paramDef.Name = ptrOf(def.Name)
		}
		if def.Default != nil {
			value, ok := toParamScalar(def.Default)
			if ok {
				paramDef.Default = &value
			}
		}
		if def.Eval != "" {
			paramDef.Computed = ptrOf(true)
		}
		if def.Title != "" {
			paramDef.Title = ptrOf(def.Title)
		}
		if def.Description != "" {
			paramDef.Description = ptrOf(def.Description)
		}
		if len(def.Enum) > 0 {
			enum := make([]api.ParamScalar, 0, len(def.Enum))
			for _, item := range def.Enum {
				value, ok := toParamScalar(item)
				if !ok {
					continue
				}
				enum = append(enum, value)
			}
			if len(enum) > 0 {
				paramDef.Enum = &enum
			}
		}
		if def.Minimum != nil {
			paramDef.Minimum = ptrOf(*def.Minimum)
		}
		if def.Maximum != nil {
			paramDef.Maximum = ptrOf(*def.Maximum)
		}
		if def.MinLength != nil {
			paramDef.MinLength = def.MinLength
		}
		if def.MaxLength != nil {
			paramDef.MaxLength = def.MaxLength
		}
		if def.Pattern != nil {
			paramDef.Pattern = def.Pattern
		}
		result = append(result, paramDef)
	}
	return result
}

func toParamScalar(value any) (api.ParamScalar, bool) {
	var scalar api.ParamScalar

	switch v := value.(type) {
	case string:
		return scalar, scalar.FromParamScalar0(v) == nil
	case bool:
		return scalar, scalar.FromParamScalar3(v) == nil
	case int:
		return scalar, scalar.FromParamScalar1(v) == nil
	case int8:
		return scalar, scalar.FromParamScalar1(int(v)) == nil
	case int16:
		return scalar, scalar.FromParamScalar1(int(v)) == nil
	case int32:
		return scalar, scalar.FromParamScalar1(int(v)) == nil
	case int64:
		return toParamScalarInt64(v)
	case uint:
		return toParamScalarUint64(uint64(v))
	case uint8:
		return scalar, scalar.FromParamScalar1(int(v)) == nil
	case uint16:
		return scalar, scalar.FromParamScalar1(int(v)) == nil
	case uint32:
		return toParamScalarUint64(uint64(v))
	case uint64:
		return toParamScalarUint64(v)
	case float32:
		return scalar, scalar.FromParamScalar2(float64(v)) == nil
	case float64:
		return scalar, scalar.FromParamScalar2(v) == nil
	default:
		return scalar, false
	}
}

func toParamScalarInt64(value int64) (api.ParamScalar, bool) {
	var scalar api.ParamScalar
	if value < -int64(maxIntValue)-1 || value > int64(maxIntValue) {
		return scalar, false
	}
	return scalar, scalar.FromParamScalar1(int(value)) == nil
}

func toParamScalarUint64(value uint64) (api.ParamScalar, bool) {
	var scalar api.ParamScalar
	if value > uint64(maxIntValue) {
		return scalar, false
	}
	return scalar, scalar.FromParamScalar1(int(value)) == nil
}

func toHandlerOn(dag *ir.DAG) api.HandlerOn {
	handler := func(step *ir.Step) *api.Step {
		if step == nil {
			return nil
		}
		return ptrOf(toDefinedStep(dag, step))
	}
	handlers := dag.HandlerOn
	return api.HandlerOn{
		Init:    handler(handlers.Init),
		Failure: handler(handlers.Failure),
		Success: handler(handlers.Success),
		Abort:   handler(handlers.Abort),
		Exit:    handler(handlers.Exit),
		Wait:    handler(handlers.Wait),
	}
}

// toDefinedStep converts a step or handler of the definition of dag, with
// whether a sandbox of dag is its default.
func toDefinedStep(dag *ir.DAG, step *ir.Step) api.Step {
	result := toStep(*step)
	result.DagSandboxDefault = new(spec.DefaultSandboxApplies(dag, step))
	return result
}

func toChatMessages(messages []ir.LLMMessage) []api.ChatMessage {
	if messages == nil {
		return []api.ChatMessage{}
	}

	result := make([]api.ChatMessage, len(messages))
	for i, msg := range messages {
		result[i] = toChatMessage(msg)
	}
	return result
}

func toChatMessage(msg ir.LLMMessage) api.ChatMessage {
	apiMsg := api.ChatMessage{
		Role:    api.ChatMessageRole(msg.Role),
		Content: msg.Content,
	}

	if len(msg.ToolCalls) > 0 {
		toolCalls := make([]api.ChatToolCall, len(msg.ToolCalls))
		for i, tc := range msg.ToolCalls {
			toolCalls[i] = api.ChatToolCall{
				Id:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: ptrOf(tc.Function.Arguments),
			}
		}
		apiMsg.ToolCalls = &toolCalls
	}

	if msg.Metadata != nil {
		apiMsg.Metadata = &api.ChatMessageMetadata{
			Provider:         ptrOf(msg.Metadata.Provider),
			Model:            ptrOf(msg.Metadata.Model),
			PromptTokens:     ptrOf(msg.Metadata.PromptTokens),
			CompletionTokens: ptrOf(msg.Metadata.CompletionTokens),
			TotalTokens:      ptrOf(msg.Metadata.TotalTokens),
			Step:             ptrOf(msg.Metadata.Step),
		}
		if msg.Metadata.SentBy != "" {
			apiMsg.Metadata.SentBy = ptrOf(msg.Metadata.SentBy)
		}
	}

	return apiMsg
}

func toToolDefinitions(defs []ir.ToolDefinition) *[]api.ToolDefinition {
	if len(defs) == 0 {
		return nil
	}

	result := make([]api.ToolDefinition, len(defs))
	for i, def := range defs {
		result[i] = api.ToolDefinition{
			Name:        def.Name,
			Description: ptrOf(def.Description),
			Parameters:  ptrOf(def.Parameters),
			Source:      ptrOf(def.Source),
		}
	}

	return &result
}

func toSkillDefinitions(defs []ir.SkillDefinition) *[]api.SkillDefinition {
	if len(defs) == 0 {
		return nil
	}

	result := make([]api.SkillDefinition, len(defs))
	for i, def := range defs {
		result[i] = api.SkillDefinition{
			Name:        def.Name,
			Description: ptrOf(def.Description),
			Hash:        ptrIfNotEmpty(def.Hash),
		}
	}

	return &result
}

// authoredOutputDeclarations converts the declarations a workflow author wrote,
// dropping names the build derived from a step's capture configuration.
func authoredOutputDeclarations(declarations []ir.StepOutputDeclaration) []api.StepOutputDeclaration {
	outputs := make([]api.StepOutputDeclaration, 0, len(declarations))
	for _, declaration := range declarations {
		if declaration.Source == ir.StepDeclaredOutputSourceCapture {
			continue
		}
		output := api.StepOutputDeclaration{Name: declaration.Name}
		if declaration.Type != "" {
			outputType := api.StepOutputDeclarationType(declaration.Type)
			output.Type = &outputType
		}
		if declaration.Path != "" {
			output.Path = &declaration.Path
		}
		if declaration.Display != "" {
			display := api.StepOutputDeclarationDisplay(declaration.Display)
			output.Display = &display
		}
		outputs = append(outputs, output)
	}
	return outputs
}

// boolOrNil returns a pointer to b, or nil when b is false, so a false flag
// is left out of a response.
func boolOrNil(b bool) *bool {
	if !b {
		return nil
	}
	return &b
}

// retryDisabledPtr reports the flag only when set, so other runs serialize as before.
func retryDisabledPtr(s ir.DAGRunStatus) *bool {
	if !s.RetryDisabled {
		return nil
	}
	return ptrOf(true)
}
