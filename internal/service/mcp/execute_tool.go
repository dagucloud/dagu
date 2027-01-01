// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	daguapi "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	frontendapi "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	executeActionStart       = "start"
	executeActionEnqueue     = "enqueue"
	executeActionRetry       = "retry"
	executeActionStop        = "stop"
	executeActionApprove     = "approve"
	executeActionReject      = "reject"
	executeActionPushBack    = "push_back"
	executeActionSendMessage = "send_message"
	executeActionEndChat     = "end_chat"
	executeActionHold        = "hold"
	executeActionRelease     = "release"
	executeActionSetStatus   = "set_status"

	executeTargetTypeDAG        = "dag"
	executeTargetTypeInlineSpec = "inline_spec"
	executeTargetTypeRun        = "run"

	executeErrorUnauthenticated     = "unauthenticated"
	executeErrorUnauthorized        = "unauthorized"
	executeErrorInvalidToolInput    = "invalid_tool_input"
	executeErrorResourceNotFound    = "resource_not_found"
	executeErrorConflict            = "conflict"
	executeErrorResourceUnavailable = "resource_unavailable"
	executeErrorInternal            = "internal_error"

	executeFieldAction              = "action"
	executeFieldTargetType          = "targetType"
	executeFieldName                = "name"
	executeFieldSpec                = "spec"
	executeFieldDAGRunID            = "dagRunId"
	executeFieldParams              = "params"
	executeFieldQueue               = "queue"
	executeFieldSingleton           = "singleton"
	executeFieldNoReuse             = "noReuse"
	executeFieldScheduleTime        = "scheduleTime"
	executeFieldProfile             = "profile"
	executeFieldLabels              = "labels"
	executeFieldTargetNodes         = "targetNodes"
	executeFieldStepName            = "stepName"
	executeFieldIncludeDownstream   = "includeDownstream"
	executeFieldWait                = "wait"
	executeFieldWaitTimeoutSeconds  = "waitTimeoutSeconds"
	executeFieldSubDAGRunID         = "subDAGRunId"
	executeFieldInputs              = "inputs"
	executeFieldStatus              = "status"
	executeFieldOutputs             = "outputs"
	executeFieldReason              = "reason"
	executeFieldMessage             = "message"
	executeFieldAttemptID           = "attemptId"
	executeFieldExpectedIteration   = "expectedIteration"
	executeFieldFailureID           = "failureId"
	executeFieldBypassPreconditions = "bypassPreconditions"

	executeWaitDefaultTimeoutSeconds = 60
	executeWaitMaxTimeoutSeconds     = 300
)

type executeInput struct {
	Action             string
	TargetType         string
	Name               string
	Spec               string
	DAGRunID           string
	Params             string
	Queue              string
	Singleton          bool
	NoReuse            bool
	ScheduleTime       string
	Profile            string
	Labels             []string
	TargetNodes        []string
	StepName           string
	IncludeDownstream  bool
	DryRun             bool
	Wait               bool
	WaitTimeoutSeconds int
	SubDAGRunID        string
	// Inputs keeps the raw JSON object so human-task input reaches the
	// human-task parser with its exact encoding.
	Inputs json.RawMessage
	Reason string
	// Status is the status that set_status gives the step.
	Status string
	// Outputs holds the raw JSON object of the outputs of set_status.
	Outputs json.RawMessage
	// Message is the message of send_message as written.
	Message             string
	AttemptID           string
	ExpectedIteration   *int
	FailureID           string
	BypassPreconditions bool
	// Backfill holds the fields of the backfill actions.
	Backfill backfillInput
	// AddWorker holds the fields of the add_worker action.
	AddWorker addWorkerInput
	// Host is the ID of the worker host whose sandbox the action is on.
	Host string
	// Identity picks an identity of the DAG, or names an identity connection.
	Identity string
	// Format names the document that setup_identity returns.
	Format string
	// Namespace names the namespace of the action.
	Namespace string
	// Library addresses the library DAGs that run in the namespace.
	Library bool
}

func executeToolInputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"action": {
				"type": "string",
				"enum": ["start", "enqueue", "retry", "stop", "approve", "reject", "push_back", "send_message", "end_chat", "hold", "release", "set_status", "backfill", "backfill_resume", "backfill_cancel", "add_worker", "upgrade", "stop_sandbox", "delete_sandbox", "setup_identity", "test_identity"],
				"description": "Execution action. approve, reject, and push_back decide a step that waits for a person: an approval gate or a human task, as listed under the steps of dagu_read target=run. approve completes a human task; human tasks cannot be rejected. send_message and end_chat act on a step whose chat waits: send_message sends message, which the step's next turn answers, and end_chat ends the chat, after which the step succeeds or waits for its approval. hold keeps a step that has not started from starting until release; other steps go on. set_status gives a step status, such as succeeded with its outputs once its work was done by hand; while the run is running, only a failed step takes one, with its failureId, and the steps that its failure blocked go on. A run that is waiting refuses it: release the held step or decide the waiting one first. Call release and set_status only when the user asks for it. backfill plans and submits runs of the DAG for past schedule slots, oldest first; backfill_resume runs again a backfill's slots that have not succeeded; backfill_cancel cancels one. add_worker, admin only, returns whether the coordinators accept workers from other hosts and what to change, and with address creates a worker invite once they do; it takes no name. upgrade, admin only, upgrades Dagu to the latest release and restarts it; it takes no other field. stop_sandbox and delete_sandbox act on the named sandbox called name, as dagu_read target=sandboxes lists it: a stop keeps its files, and delete_sandbox, admin only, deletes them with the tools and sign-ins in it. setup_identity returns what makes AWS, Google Cloud, Azure, Vault, or another service trust the identity of a DAG. It changes nothing there itself: what it returns changes the user's cloud account, so run it only when the user asks for that. test_identity sends the provider the token that a run of the DAG gets, and returns the answer; for an oidc identity, it sends the token nowhere and returns what the service must check."
			},
			"targetType": {
				"type": "string",
				"enum": ["dag", "inline_spec", "run"],
				"description": "Target type. Defaults to run for retry, stop, approve, reject, push_back, send_message, end_chat, hold, release, and set_status, inline_spec when spec is present, otherwise dag."
			},
			"name": {
				"type": "string",
				"description": "DAG name, or the sandbox name for stop_sandbox and delete_sandbox. Required for every execution action except add_worker and upgrade. setup_identity and test_identity take the name of the DAG file, and need none when identity names an identity connection whose scope is namespace or server."
			},
			"spec": {
				"type": "string",
				"description": "Inline DAG YAML spec for start or enqueue with targetType inline_spec."
			},
			"dagRunId": {
				"type": "string",
				"description": "DAG-run ID. Required for retry, stop, approve, reject, push_back, send_message, end_chat, hold, release, and set_status; optional override for start and enqueue."
			},
			"params": {
				"type": ["string", "object"],
				"description": "Runtime parameters as a JSON object or a JSON-encoded string."
			},
			"queue": {
				"type": "string",
				"description": "Queue override for enqueue."
			},
			"singleton": {
				"type": "boolean",
				"description": "Refuse start while a run of the DAG is running, and enqueue also while one is queued."
			},
			"noReuse": {
				"type": "boolean",
				"description": "Execute eligible build steps without reusing prior materializations for start or enqueue."
			},
			"scheduleTime": {
				"type": "string",
				"description": "Schedule slot to start or enqueue the DAG for: latest, a date (2006-01-02), a time in the schedule's zone (2006-01-02T15:04), or RFC 3339 with an offset. The run gets that slot's schedule time and window. A slot later than now is rejected. Only for targetType dag."
			},
			"profile": {
				"type": "string",
				"description": "Runtime profile name for start or enqueue. Selects the profile for this run only. When omitted, a stored DAG keeps its default profile resolution and an inline spec runs without a profile."
			},
			"labels": {
				"type": "array",
				"items": {"type": "string"},
				"description": "Additional labels, each as key=value or key-only. For add_worker: worker labels put into the commands, not the invite, each key or key=value as a worker accepts at start: a key holds only letters, digits, -, _, and ., a value only those and /, each key once, and not os or arch."
			},
			"targetNodes": {
				"type": "array",
				"items": {"type": "string"},
				"description": "Nodes to narrow the run to, for start or enqueue: its steps with nodes, and those of its child runs, run only on listed nodes. A node: required DAG takes exactly one node and runs bound to it, on that worker for a worker node. Each name must be a node, inventory or worker."
			},
			"stepName": {
				"type": "string",
				"description": "Optional step name for retry. Required for approve, reject, push_back, send_message, end_chat, hold, release, and set_status: the step to act on."
			},
			"includeDownstream": {
				"type": "boolean",
				"description": "When true, retry the selected step and every reachable descendant in the DAG run that owns the step. While the root run is running, it also lets a step of an ended child run be retried when a later step in that run, or in an ended run above it, already used the result: those later steps run again too. Requires stepName."
			},
			"subDAGRunId": {
				"type": "string",
				"description": "For retry, approve, reject, push_back, send_message, end_chat, hold, release, and set_status: ID of the child run of dagRunId that owns stepName. For retry, a nested child ID is supported and requires stepName."
			},
			"inputs": {
				"type": "object",
				"description": "For approve and push_back: values for the step. An approval gate takes string values for the names in its input list; a human task takes values for its form, or for its push-back feedback form."
			},
			"reason": {
				"type": "string",
				"description": "Optional reason for reject."
			},
			"status": {
				"type": "string",
				"enum": ["succeeded", "partially_succeeded", "skipped", "failed"],
				"description": "Required for set_status: the status to give the step. failed is only for a run that has ended."
			},
			"outputs": {
				"type": "object",
				"additionalProperties": {"type": "string"},
				"description": "For set_status with status succeeded: the values that the step would have published, by output name, each a string. When the workflow reads an output that has no value, the call is refused and names it. The values are stored as given, so they must not contain secrets."
			},
			"message": {
				"type": "string",
				"description": "For send_message: the message or the answer, sent to the agent as written. At most 65,536 bytes."
			},
			"attemptId": {
				"type": "string",
				"description": "For approve, reject, push_back, send_message, and end_chat, use the attemptId from the run details. A stale attempt is refused with conflict."
			},
			"expectedIteration": {
				"type": "integer",
				"minimum": 0,
				"description": "For approve, reject, and push_back: the iteration in the humanTask or approval of the step that the decision is about. When a push back ran the step again since, the decision is refused with conflict."
			},
			"failureId": {
				"type": "string",
				"description": "For retry with stepName and for set_status: the failureId of the failed step from dagu_read target=run. A failure that is not the latest result of the step is refused with conflict, so a repeated call acts once. set_status needs it while the run is running."
			},
			"bypassPreconditions": {
				"type": "boolean",
				"description": "For retry with stepName: skip the preconditions of the steps that the retry resets."
			},
			"wait": {
				"type": "boolean",
				"description": "When true, wait for the identified run to reach a terminal state or a waiting checkpoint and include its result summary in the output."
			},
			"backfillId": {
				"type": "string",
				"description": "Backfill ID. Required for backfill_resume and backfill_cancel."
			},
			"from": {
				"type": "string",
				"description": "For backfill: first slot, inclusive: a date, a time in the schedule's zone (2006-01-02T15:04), or RFC 3339. Required without slots."
			},
			"to": {
				"type": "string",
				"description": "For backfill: last slot, inclusive. Defaults to now."
			},
			"by": {
				"type": "string",
				"description": "For backfill: a dates entry of the DAG. from and to are then dates (YYYY-MM-DD) of that entry, and the range holds the slots whose entry falls between them."
			},
			"slots": {
				"type": "array",
				"items": {"type": "string"},
				"description": "For backfill: slots to run instead of a range. Excludes from, to, by, and rerun."
			},
			"rerun": {
				"type": "string",
				"enum": ["none", "failed", "all"],
				"description": "For backfill: which slots that already have a run run again. Defaults to none."
			},
			"maxConcurrency": {
				"type": "integer",
				"minimum": 1,
				"description": "For backfill and backfill_resume: runs of the backfill allowed at once."
			},
			"onFailure": {
				"type": "string",
				"enum": ["stop", "continue"],
				"description": "For backfill and backfill_resume: what to do after a slot fails. Defaults to stop."
			},
			"dryRun": {
				"type": "boolean",
				"description": "For retry with stepName, backfill, and backfill_resume: return the plan and start nothing."
			},
			"revision": {
				"type": "string",
				"description": "For backfill and backfill_resume: the revision of a plan from a dry run. A plan that changed since is refused with conflict and returned."
			},
			"stopRunning": {
				"type": "boolean",
				"description": "For backfill_cancel: also stop the backfill's running and waiting runs."
			},
			"address": {
				"type": "string",
				"description": "For add_worker: the host:port workers dial to reach the coordinator: one IP address without a zone or one DNS name, and not 0.0.0.0, [::], a loopback or link-local address, localhost, or a container ID. Without it, add_worker creates no invite."
			},
			"reusable": {
				"type": "boolean",
				"description": "For add_worker: true for an invite any number of workers join with, as the kubernetes command needs. Defaults to false: one worker."
			},
			"expiresIn": {
				"type": "string",
				"description": "For add_worker: how long the invite lasts, a positive Go duration such as 24h. Defaults to 24h for a single-use invite and none for a reusable one."
			},
			"host": {
				"type": "string",
				"description": "For stop_sandbox and delete_sandbox: the id of the worker host that has the sandbox, from dagu_read target=sandboxes. Omit it for the host of this server."
			},
			"identity": {
				"type": "string",
				"description": "For setup_identity and test_identity: which identity, when the DAG has several: the name of an identity connection, or the target, such as the ARN of a role. It can name a connection that the DAG does not use yet."
			},
			"format": {
				"type": "string",
				"enum": ["cli", "terraform", "keys"],
				"description": "For setup_identity: cli, the default, for a shell script that calls the provider's CLI, terraform for a Terraform configuration, or keys for a script that only sends the server's keys to Google Cloud or Vault, as after a rotation."
			},
			"waitTimeoutSeconds": {
				"type": "integer",
				"minimum": 1,
				"maximum": 300,
				"description": "Maximum seconds to wait when wait is true. Defaults to 60. On timeout the output has completed=false and the run keeps executing."
			}
		},
		"required": ["action"],
		"additionalProperties": false
	}`)
}

type executeToolError struct {
	Code    string
	Message string
	// Reason is the API's stable name for why the call failed, when it
	// gives one.
	Reason     string
	Action     string
	TargetType string
	DAGName    string
	DAGRunID   string
	Field      string
	Details    map[string]any
}

func (e *executeToolError) Error() string {
	return e.Message
}

func (svc *Service) executeTool(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
	raw := json.RawMessage(nil)
	if req != nil && req.Params != nil {
		raw = req.Params.Arguments
	}

	input, executeErr := parseExecuteToolInput(raw)
	if executeErr != nil {
		return executeErrorResult(executeErr), nil
	}

	scoped, scopeErr := ctx, error(nil)
	if !isServerAction(input.Action) && !isSandboxAction(input.Action) {
		scoped, scopeErr = svc.inNamespace(ctx, input.ref())
	}
	result, output, err := auditToolCall(scoped, svc.api, req, toolExecute, executeAuditMetadata(input), func(ctx context.Context) (*mcpsdk.CallToolResult, map[string]any, error) {
		if scopeErr != nil {
			return nil, nil, scopeErr
		}
		result, output, err := svc.executeToolImpl(ctx, input)
		if err != nil && (input.TargetType == executeTargetTypeDAG || input.Action == executeActionBackfill) {
			err = svc.explainMissingDAG(ctx, input.Name, err)
		}
		return result, output, err
	})
	if err != nil {
		executeErr := classifyExecuteToolError(input, err)
		if executeErr.Details == nil && executeErr.Code == executeErrorResourceNotFound && input.TargetType == executeTargetTypeDAG && scopeErr == nil {
			executeErr.Details = svc.didYouMeanDetails(scoped, input.Name)
		}
		return executeErrorResult(executeErr), nil
	}
	input.ref().scopeData(output)
	input.ref().scopeLinks(result)
	result.StructuredContent = output
	return result, nil
}

// libraryRunName returns the name of the runs of the library DAG in the
// file called fileName, or fileName when the file cannot be read.
func (svc *Service) libraryRunName(ctx context.Context, fileName string) string {
	resp, err := svc.apiIn(ctx).GetDAGDetails(ctx, daguapi.GetDAGDetailsRequestObject{FileName: daguapi.DAGFileName(fileName)})
	if err != nil {
		return fileName
	}
	var dag *daguapi.DAGDetails
	switch r := resp.(type) {
	case daguapi.GetDAGDetails200JSONResponse:
		dag = r.Dag
	case *daguapi.GetDAGDetails200JSONResponse:
		dag = r.Dag
	}
	if dag == nil || dag.Name == "" {
		return fileName
	}
	return dag.Name
}

// ref returns the namespace an execute action addresses.
func (input executeInput) ref() namespaceRef {
	return namespaceRef{name: input.Namespace, library: input.Library}
}

func (svc *Service) executeToolImpl(ctx context.Context, input executeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	if err := svc.requireAPI(); err != nil {
		return nil, nil, err
	}
	if isBackfillAction(input.Action) {
		return svc.executeBackfill(ctx, input)
	}
	if input.Action == executeActionAddWorker {
		return svc.addWorker(ctx, input)
	}
	if input.Action == executeActionUpgrade {
		return svc.startUpgrade(ctx)
	}
	if isSandboxAction(input.Action) {
		return svc.actOnSandbox(ctx, input)
	}
	switch input.Action {
	case executeActionSetupIdentity:
		return svc.setUpIdentity(ctx, input)
	case executeActionTestIdentity:
		return svc.testIdentity(ctx, input)
	}

	var (
		dagRunID      string
		warnings      []string
		retryPlan     []frontendapi.StepRetryImpact
		retryReplaced replacedStatus
		err           error
	)

	switch input.Action {
	case executeActionStart:
		dagRunID, warnings, err = svc.startDAG(ctx, input.TargetType, input)
	case executeActionEnqueue:
		dagRunID, warnings, err = svc.enqueueDAG(ctx, input.TargetType, input)
	case executeActionRetry:
		if input.DryRun {
			retryPlan, err = svc.apiIn(ctx).PreviewStepRetry(ctx, retryDAGRunRequest(input))
			if err == nil {
				dagRunID = retryPlan[0].DAGRunID
			}
		} else {
			if input.Wait {
				retryReplaced, err = svc.readReplacedStatus(ctx, input)
			}
			if err == nil {
				dagRunID, err = svc.retryDAGRun(ctx, input)
			}
		}
	case executeActionStop:
		err = svc.stopDAGRun(ctx, input)
		dagRunID = input.DAGRunID
	case executeActionApprove, executeActionReject, executeActionPushBack:
		if err = svc.allowRemoteDecision(ctx, input); err == nil {
			err = svc.decideWaitingStep(ctx, input)
		}
		dagRunID = input.DAGRunID
	case executeActionSendMessage, executeActionEndChat:
		if err = svc.allowRemoteDecision(ctx, input); err == nil {
			err = svc.actOnChat(ctx, input)
		}
		dagRunID = input.DAGRunID
	case executeActionHold, executeActionRelease, executeActionSetStatus:
		err = svc.controlStep(ctx, input)
		dagRunID = input.DAGRunID
	}
	if err != nil {
		return nil, nil, err
	}
	if input.Action == executeActionStart && input.Library {
		// A library run keeps the name its file gives it, which may differ
		// from the file's name, and is addressed by it.
		input.Name = svc.libraryRunName(ctx, input.Name)
	}

	output := map[string]any{
		"action":     input.Action,
		"targetType": input.TargetType,
		"dagName":    input.Name,
		"dagRunId":   dagRunID,
		"references": defaultReferenceURIs(),
	}
	if len(warnings) > 0 {
		output["warnings"] = warnings
	}
	links := []resourceLink{}
	message := "Dagu execute action completed."
	stepAction := isStepAction(input.Action)
	if input.DryRun {
		output["dryRun"] = true
		output["retryPlan"] = retryPlan
		message = "Dagu execute action completed. Retry preview only."
	}
	if stepAction || (input.Action == executeActionRetry && input.StepName != "") {
		output["stepName"] = input.StepName
		if input.SubDAGRunID != "" {
			output["subDAGRunId"] = input.SubDAGRunID
		}
	}
	if isStepControlAction(input.Action) {
		message = stepControlMessage(input)
	} else if stepAction {
		message = waitingStepMessage(input)
	}
	if input.Name != "" && dagRunID != "" {
		run := input.ref().scopeURI(runURI(input.Name, dagRunID))
		logs := input.ref().scopeURI(runLogsURI(input.Name, dagRunID))
		output["runUri"] = run
		output["logsUri"] = logs
		description := "Subscribe to this resource for completion notification."
		if input.DryRun {
			description = "Inspect the source run used for the retry preview."
		}
		links = append(links, resourceLink{
			uri:         run,
			name:        "dag_run",
			title:       "DAG-run details",
			description: description,
			mimeType:    resourceMIMEJSON,
		}, resourceLink{
			uri:         logs,
			name:        "dag_run_logs",
			title:       "DAG-run logs",
			description: "Logs for this DAG-run.",
			mimeType:    resourceMIMEJSON,
		})
		followed := input.followedRun(dagRunID)
		if followed.subRunID != "" {
			output["subRunUri"] = input.ref().scopeURI(followed.uri())
		}
		if input.Wait {
			message = svc.waitForRun(ctx, input, dagRunID, output, retryReplaced)
		} else if !input.DryRun {
			output["subscribe"] = "Subscribe to " + run + " to receive an MCP resource update notification when the run reaches a terminal state or stops at a waiting checkpoint."
			if followed.subRunID != "" {
				output["subscribe"] = "Follow the child run with dagu_watch or dagu_read and the subRunUri: the root run keeps waiting through the turns of its chat and sends no update for them."
			}
			if stepAction {
				message += svc.recordActionStatus(ctx, input, dagRunID, output)
			}
		}
		message += remainingStepsMessage(input, output)
	}

	return resultWithLinks(message, links...), output, nil
}

// replacedStatus is the terminal status of a run that a retry replaces. A poll
// can still read it until the retry records a status of its own.
type replacedStatus struct {
	attemptID  string
	finishedAt string
}

// matches reports whether run is still the status that the retry replaced.
func (r replacedStatus) matches(run daguapi.DAGRunDetails) bool {
	return r.attemptID != "" && run.AttemptId != nil && *run.AttemptId == r.attemptID && run.FinishedAt == r.finishedAt
}

// readReplacedStatus reads the status that a retry of input replaces. A run
// that has not finished, such as one whose step is retried while it runs, has
// none.
func (svc *Service) readReplacedStatus(ctx context.Context, input executeInput) (replacedStatus, error) {
	run, err := svc.readRun(ctx, runAddress{name: input.Name, dagRunID: input.DAGRunID})
	if err != nil {
		return replacedStatus{}, err
	}
	if !isTerminalStatus(int(run.Status)) || run.AttemptId == nil {
		return replacedStatus{}, nil
	}
	return replacedStatus{attemptID: *run.AttemptId, finishedAt: run.FinishedAt}, nil
}

// waitForRun polls the identified run until it reaches a terminal state, stops
// at a waiting checkpoint, has ended the turn that answers the message of input, or
// the requested timeout elapses, records the outcome in output, and returns the
// result message. Poll errors end the wait but never fail the already successful
// execute action. A poll that still reads replaced, the status before a
// retry, goes on waiting.
func (svc *Service) waitForRun(ctx context.Context, input executeInput, dagRunID string, output map[string]any, replaced replacedStatus) string {
	timeoutSeconds := input.WaitTimeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = executeWaitDefaultTimeoutSeconds
	}
	pollInterval := svc.watchPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultRunWatchPollInterval
	}

	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
	defer cancel()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	addr, uriField := input.followedRun(dagRunID), "runUri"
	if addr.subRunID != "" {
		uriField = "subRunUri"
	}
	var messagedStep string
	if input.Action == executeActionSendMessage {
		messagedStep = input.StepName
	}

	output["completed"] = false
	var workerText string
	for waitCtx.Err() == nil {
		result, err := svc.apiIn(ctx).GetDAGRunDetailsWithOutputsData(waitCtx, addr.name, addr.dagRunID, addr.subRunID)
		if waitCtx.Err() != nil {
			break
		}
		if err == nil {
			run, detailsErr := dagRunDetailsFromResponse(result.Details)
			if detailsErr != nil {
				output["waitError"] = detailsErr.Error()
				return "Dagu execute action completed, but waiting for the run failed. Poll the " + uriField + " resource for completion."
			}
			if !replaced.matches(run) {
				workerText = recordRun(run, output)

				// A run at a waiting checkpoint makes no further progress until an
				// operator resolves its waiting steps. A resumed attempt can report
				// waiting for another step before its own steps start, and is at a
				// checkpoint only once it has finished.
				terminal := isTerminalStatus(int(run.Status))
				waiting := ir.Status(run.Status).IsWaiting() && isSetTimestamp(run.FinishedAt) && hasWaitingStep(run, workerText != "")
				if terminal || waiting || turnEnded(run, messagedStep) {
					details, normalizeErr := svc.runDetails(waitCtx, result, addr, messagedStep)
					if normalizeErr != nil {
						output["waitError"] = normalizeErr.Error()
						return "Dagu execute action completed, but waiting for the run failed. Poll the " + uriField + " resource for completion."
					}
					output["completed"] = terminal
					output["run"] = details
					if waiting {
						if workerText == "" {
							workerText = svc.recordSubRunWait(ctx, input, dagRunID, output)
						}
						return "Dagu execute action completed. The run is waiting for manual action; its waiting steps and their prompts are in the run details." + workerText
					}
					if !terminal {
						return "Dagu execute action completed. The turn of step " + messagedStep + " has ended, and the run goes on; the reply is in the run details."
					}
					return "Dagu execute action completed. The run finished with status " + string(run.StatusLabel) + "."
				}
			}
		} else if !isTransientWaitError(input.Action, err) {
			output["waitError"] = err.Error()
			return "Dagu execute action completed, but waiting for the run failed. Poll the " + uriField + " resource for completion."
		}

		select {
		case <-waitCtx.Done():
		case <-ticker.C:
		}
	}
	if err := ctx.Err(); err != nil {
		output["waitError"] = err.Error()
		return "Dagu execute action completed, but waiting was interrupted. Poll the " + uriField + " resource for completion."
	}
	return "Dagu execute action completed. The run did not reach a terminal state within " +
		strconv.Itoa(timeoutSeconds) + "s; poll the " + uriField + " resource for completion." + workerText
}

// turnEnded reports whether the turn that answers a message to stepName has ended.
// An accepted message leaves the step not started until that turn runs.
func turnEnded(run daguapi.DAGRunDetails, stepName string) bool {
	return slices.ContainsFunc(run.Nodes, func(node daguapi.Node) bool {
		status := ir.NodeStatus(node.Status)
		return node.Step.Name == stepName && (status == ir.NodeWaiting || status.IsDone())
	})
}

// hasWaitingStep reports whether a run is parked on a step that needs manual
// action or is on hold. A run keeps the waiting status for a moment after its last human task
// is answered, until the retry that resumes it is queued, and over that window
// no step is waiting and the run resumes without an operator. In a run that
// waits for a worker, a waiting step that calls a sub DAG-run does not count: it
// may wait for that worker too.
func hasWaitingStep(run daguapi.DAGRunDetails, forWorker bool) bool {
	return slices.ContainsFunc(run.Nodes, func(node daguapi.Node) bool {
		calls := node.SubRuns != nil && len(*node.SubRuns) > 0
		return ir.NodeStatus(node.Status).IsWaiting() && (!forWorker || !calls)
	})
}

// isTransientWaitError reports whether a run-details poll error can resolve on
// a later poll: an enqueued run has no status data until a worker picks it up,
// and a retried run briefly has a new attempt without status data.
func isTransientWaitError(action string, err error) bool {
	switch action {
	case executeActionEnqueue, executeActionRetry:
	default:
		return false
	}
	return isDAGNotFound(err) ||
		errors.Is(err, dagrun.ErrDAGRunIDNotFound) ||
		errors.Is(err, dagrun.ErrNoStatusData)
}

// parseExecuteToolInput parses the execute tool's arguments.
func parseExecuteToolInput(raw json.RawMessage) (executeInput, *executeToolError) {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return executeInput{}, &executeToolError{
			Code:    executeErrorInvalidToolInput,
			Message: "Tool input must be a JSON object.",
		}
	}
	if msg := aliasLegacyNamespace(fields); msg != "" {
		return executeInput{}, &executeToolError{Code: executeErrorInvalidToolInput, Message: msg}
	}

	var input executeInput
	provided := make(map[string]bool, len(fields))
	keys := make([]string, 0, len(fields))
	for field := range fields {
		keys = append(keys, field)
	}
	sort.Strings(keys)

	for _, field := range keys {
		value := fields[field]
		if string(value) == "null" {
			continue
		}
		provided[field] = true
		var parseErr *executeToolError
		switch field {
		case executeFieldAction:
			input.Action, parseErr = executeStringField(field, value)
		case executeFieldTargetType:
			input.TargetType, parseErr = executeStringField(field, value)
		case executeFieldName:
			input.Name, parseErr = executeStringField(field, value)
		case executeFieldSpec:
			input.Spec, parseErr = executeStringField(field, value)
		case executeFieldDAGRunID:
			input.DAGRunID, parseErr = executeStringField(field, value)
		case executeFieldParams:
			input.Params, parseErr = executeParamsField(value)
		case executeFieldQueue:
			input.Queue, parseErr = executeStringField(field, value)
		case executeFieldSingleton:
			input.Singleton, parseErr = executeBoolField(field, value)
		case executeFieldNoReuse:
			input.NoReuse, parseErr = executeBoolField(field, value)
		case executeFieldScheduleTime:
			input.ScheduleTime, parseErr = executeStringField(field, value)
		case executeFieldProfile:
			input.Profile, parseErr = executeStringField(field, value)
		case executeFieldTargetNodes:
			if err := json.Unmarshal(value, &input.TargetNodes); err != nil {
				parseErr = executeInputError("Field targetNodes must be an array of strings.", executeFieldTargetNodes)
			}
		case executeFieldLabels:
			if err := json.Unmarshal(value, &input.Labels); err != nil {
				parseErr = executeInputError("Field labels must be an array of strings.", executeFieldLabels)
			}
		case executeFieldStepName:
			input.StepName, parseErr = executeStringField(field, value)
		case executeFieldIncludeDownstream:
			input.IncludeDownstream, parseErr = executeBoolField(field, value)
		case executeFieldDryRun:
			if isBackfillAction(input.Action) {
				parseErr = parseBackfillField(&input.Backfill, field, value)
			} else {
				input.DryRun, parseErr = executeBoolField(field, value)
			}
		case executeFieldWait:
			input.Wait, parseErr = executeBoolField(field, value)
		case executeFieldWaitTimeoutSeconds:
			if err := json.Unmarshal(value, &input.WaitTimeoutSeconds); err != nil {
				parseErr = executeInputError("Field waitTimeoutSeconds must be an integer.", executeFieldWaitTimeoutSeconds)
			}
		case executeFieldSubDAGRunID:
			input.SubDAGRunID, parseErr = executeStringField(field, value)
		case executeFieldInputs:
			var object map[string]json.RawMessage
			if err := json.Unmarshal(value, &object); err != nil {
				parseErr = executeInputError("Field inputs must be an object.", executeFieldInputs)
			}
			input.Inputs = value
		case executeFieldStatus:
			input.Status, parseErr = executeStringField(field, value)
		case executeFieldOutputs:
			var object map[string]json.RawMessage
			if err := json.Unmarshal(value, &object); err != nil {
				parseErr = executeInputError("Field outputs must be an object.", executeFieldOutputs)
			}
			input.Outputs = value
		case executeFieldReason:
			input.Reason, parseErr = executeStringField(field, value)
		case executeFieldMessage:
			input.Message, parseErr = executeStringField(field, value)
		case executeFieldAttemptID:
			input.AttemptID, parseErr = executeStringField(field, value)
		case executeFieldExpectedIteration:
			if err := json.Unmarshal(value, &input.ExpectedIteration); err != nil {
				parseErr = executeInputError("Field expectedIteration must be an integer.", executeFieldExpectedIteration)
			}
		case executeFieldFailureID:
			input.FailureID, parseErr = executeStringField(field, value)
		case executeFieldHost:
			input.Host, parseErr = executeStringField(field, value)
		case executeFieldIdentity:
			input.Identity, parseErr = executeStringField(field, value)
		case executeFieldFormat:
			input.Format, parseErr = executeStringField(field, value)
		case executeFieldBypassPreconditions:
			input.BypassPreconditions, parseErr = executeBoolField(field, value)
		case fieldNamespace:
			input.Namespace, parseErr = executeStringField(field, value)
		case fieldLibrary:
			input.Library, parseErr = executeBoolField(field, value)
		default:
			if isBackfillField(field) {
				parseErr = parseBackfillField(&input.Backfill, field, value)
				break
			}
			if isAddWorkerField(field) {
				parseErr = parseAddWorkerField(&input.AddWorker, field, value)
				break
			}
			parseErr = unknownFieldError(field)
		}
		if parseErr != nil {
			return executeInput{}, parseErr
		}
	}

	if executeErr := validateExecuteInput(&input, provided); executeErr != nil {
		return executeInput{}, executeErr
	}
	if executeErr := validateExecuteNamespace(input, provided); executeErr != nil {
		return executeInput{}, executeErr
	}
	return input, nil
}

func executeStringField(field string, value json.RawMessage) (string, *executeToolError) {
	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return "", executeInputError("Field "+field+" must be a string.", field)
	}
	if field == executeFieldSpec || field == executeFieldMessage {
		return text, nil
	}
	return strings.TrimSpace(text), nil
}

func executeBoolField(field string, value json.RawMessage) (bool, *executeToolError) {
	var flag bool
	if err := json.Unmarshal(value, &flag); err != nil {
		return false, executeInputError("Field "+field+" must be a boolean.", field)
	}
	return flag, nil
}

// executeParamsField accepts runtime parameters as a JSON object or a string
// and canonicalizes the object form to its compact JSON encoding.
func executeParamsField(value json.RawMessage) (string, *executeToolError) {
	var text string
	if err := json.Unmarshal(value, &text); err == nil {
		return strings.TrimSpace(text), nil
	}
	var object map[string]any
	if err := json.Unmarshal(value, &object); err != nil {
		return "", executeInputError("Field params must be a string or an object.", executeFieldParams)
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return "", executeInputError("Field params could not be encoded as JSON.", executeFieldParams)
	}
	return string(encoded), nil
}

func validateExecuteInput(input *executeInput, provided map[string]bool) *executeToolError {
	switch input.Action {
	case "":
		return executeInputError("The action field is required.", executeFieldAction)
	case executeActionStart, executeActionEnqueue, executeActionRetry, executeActionStop,
		executeActionApprove, executeActionReject, executeActionPushBack,
		executeActionSendMessage, executeActionEndChat,
		executeActionHold, executeActionRelease, executeActionSetStatus:
	case executeActionBackfill, executeActionBackfillResume, executeActionBackfillCancel:
		return validateBackfillInput(input, provided)
	case executeActionStopSandbox, executeActionDeleteSandbox:
		return validateSandboxInput(input, provided)
	case executeActionSetupIdentity, executeActionTestIdentity:
		return validateIdentityInput(input, provided)
	case executeActionAddWorker:
		// The fields are checked after the caller's access, in addWorker.
		input.AddWorker.Fields = provided
		return nil
	case executeActionUpgrade:
		// validateExecuteNamespace refuses namespace and library.
		for _, field := range slices.Sorted(maps.Keys(provided)) {
			if field != executeFieldAction && field != fieldNamespace && field != fieldLibrary {
				return executeInputError("The "+field+" field is not valid for upgrade, which takes only action.", field)
			}
		}
		return nil
	default:
		return executeInputError("Unsupported execute action.", executeFieldAction)
	}
	for field := range provided {
		if field == executeFieldDryRun {
			if input.Action != executeActionRetry {
				return executeInputError("The dryRun field is only valid for retry, backfill, and backfill_resume.", field)
			}
			continue
		}
		if isBackfillField(field) {
			return executeInputError("The "+field+" field is only valid for backfill, backfill_resume, and backfill_cancel.", field)
		}
		if isAddWorkerField(field) {
			return executeInputError("The "+field+" field is only valid for add_worker.", field)
		}
		if field == executeFieldHost {
			return executeInputError("The host field is only valid for stop_sandbox and delete_sandbox.", field)
		}
		if field == executeFieldIdentity {
			return executeInputError("The identity field is only valid for setup_identity and test_identity.", field)
		}
		if field == executeFieldFormat {
			return executeInputError("The format field is only valid for setup_identity.", field)
		}
	}
	waitingStep := isWaitingStepAction(input.Action)
	stepAction := isStepAction(input.Action)

	if input.TargetType == "" {
		switch {
		case input.Action == executeActionRetry || input.Action == executeActionStop || stepAction:
			input.TargetType = executeTargetTypeRun
		case strings.TrimSpace(input.Spec) != "":
			input.TargetType = executeTargetTypeInlineSpec
		default:
			input.TargetType = executeTargetTypeDAG
		}
	}
	switch input.TargetType {
	case executeTargetTypeDAG, executeTargetTypeInlineSpec, executeTargetTypeRun:
	default:
		return executeInputError("Unsupported targetType.", executeFieldTargetType)
	}

	switch input.Action {
	case executeActionStart, executeActionEnqueue:
		switch input.TargetType {
		case executeTargetTypeDAG:
			if provided[executeFieldSpec] {
				return executeInputError("The spec field is only valid for targetType inline_spec.", executeFieldSpec)
			}
		case executeTargetTypeInlineSpec:
			if strings.TrimSpace(input.Spec) == "" {
				return executeInputError("The spec field is required for targetType inline_spec.", executeFieldSpec)
			}
		default:
			return executeInputError("The run targetType is only valid for retry, stop, approve, reject, push_back, send_message, end_chat, hold, release, and set_status.", executeFieldTargetType)
		}
	case executeActionRetry, executeActionStop, executeActionApprove, executeActionReject, executeActionPushBack,
		executeActionSendMessage, executeActionEndChat,
		executeActionHold, executeActionRelease, executeActionSetStatus:
		if input.TargetType != executeTargetTypeRun {
			return executeInputError("The "+input.Action+" action requires targetType run.", executeFieldTargetType)
		}
	}

	if input.Name == "" {
		return executeInputError("The name field is required.", executeFieldName)
	}
	if input.TargetType == executeTargetTypeDAG {
		if err := ir.ValidateDAGName(input.Name); err != nil {
			return executeInputError("Invalid DAG name: "+err.Error(), executeFieldName)
		}
	}
	if input.Action != executeActionEnqueue && input.Queue != "" {
		return executeInputError("The queue field is only valid for enqueue.", executeFieldQueue)
	}
	launchAction := input.Action == executeActionStart || input.Action == executeActionEnqueue
	if !launchAction {
		switch {
		case provided[executeFieldSpec]:
			return executeInputError("The spec field is only valid for start and enqueue.", executeFieldSpec)
		case input.Params != "":
			return executeInputError("The params field is only valid for start and enqueue.", executeFieldParams)
		case provided[executeFieldSingleton]:
			return executeInputError("The singleton field is only valid for start and enqueue.", executeFieldSingleton)
		case provided[executeFieldNoReuse]:
			return executeInputError("The noReuse field is only valid for start and enqueue.", executeFieldNoReuse)
		case provided[executeFieldScheduleTime]:
			return executeInputError("The scheduleTime field is only valid for start and enqueue.", executeFieldScheduleTime)
		case input.Profile != "":
			return executeInputError("The profile field is only valid for start and enqueue.", executeFieldProfile)
		case provided[executeFieldLabels]:
			return executeInputError("The labels field is only valid for start and enqueue.", executeFieldLabels)
		case provided[executeFieldTargetNodes]:
			return executeInputError("The targetNodes field is only valid for start and enqueue.", executeFieldTargetNodes)
		}
	}
	if launchAction && provided[executeFieldScheduleTime] && input.TargetType != executeTargetTypeDAG {
		return executeInputError("The scheduleTime field is only valid for targetType dag.", executeFieldScheduleTime)
	}
	if input.Action != executeActionRetry {
		if input.StepName != "" && !stepAction {
			return executeInputError("The stepName field is only valid for retry, approve, reject, push_back, send_message, end_chat, hold, release, and set_status.", executeFieldStepName)
		}
		if provided[executeFieldIncludeDownstream] {
			return executeInputError("The includeDownstream field is only valid for retry.", executeFieldIncludeDownstream)
		}
		if provided[executeFieldFailureID] && input.Action != executeActionSetStatus {
			return executeInputError("The failureId field is only valid for retry and set_status.", executeFieldFailureID)
		}
		if provided[executeFieldBypassPreconditions] {
			return executeInputError("The bypassPreconditions field is only valid for retry.", executeFieldBypassPreconditions)
		}
	}
	if input.SubDAGRunID != "" && !stepAction && input.Action != executeActionRetry {
		return executeInputError("The subDAGRunId field is only valid for retry, approve, reject, push_back, send_message, end_chat, hold, release, and set_status.", executeFieldSubDAGRunID)
	}
	if input.AttemptID != "" && !waitingStep {
		return executeInputError("The attemptId field is only valid for approve, reject, push_back, send_message, and end_chat.", executeFieldAttemptID)
	}
	if provided[executeFieldExpectedIteration] && (!waitingStep || isChatAction(input.Action)) {
		return executeInputError("The expectedIteration field is only valid for approve, reject, and push_back.", executeFieldExpectedIteration)
	}
	if provided[executeFieldInputs] && input.Action != executeActionApprove && input.Action != executeActionPushBack {
		return executeInputError("The inputs field is only valid for approve and push_back.", executeFieldInputs)
	}
	if input.Reason != "" && input.Action != executeActionReject {
		return executeInputError("The reason field is only valid for reject.", executeFieldReason)
	}
	if input.Status != "" && input.Action != executeActionSetStatus {
		return executeInputError("The status field is only valid for set_status.", executeFieldStatus)
	}
	if provided[executeFieldOutputs] && input.Action != executeActionSetStatus {
		return executeInputError("The outputs field is only valid for set_status.", executeFieldOutputs)
	}
	if provided[executeFieldMessage] && input.Action != executeActionSendMessage {
		return executeInputError("The message field is only valid for send_message.", executeFieldMessage)
	}
	if !launchAction && input.DAGRunID == "" {
		return executeInputError("The dagRunId field is required.", executeFieldDAGRunID)
	}
	if stepAction && input.StepName == "" {
		return executeInputError("The stepName field is required for "+input.Action+".", executeFieldStepName)
	}
	if input.Action == executeActionSendMessage && strings.TrimSpace(input.Message) == "" {
		return executeInputError("The message field is required for send_message.", executeFieldMessage)
	}
	if _, ok := settableStepStatuses[input.Status]; input.Action == executeActionSetStatus && !ok {
		return executeInputError("The status field must be succeeded, partially_succeeded, skipped, or failed.", executeFieldStatus)
	}
	if input.IncludeDownstream && strings.TrimSpace(input.StepName) == "" {
		return executeInputError("includeDownstream requires stepName", executeFieldStepName)
	}
	if input.StepName == "" && (input.FailureID != "" || input.BypassPreconditions) {
		return executeInputError("failureId and bypassPreconditions require stepName", executeFieldStepName)
	}
	if input.Action == executeActionRetry {
		if input.SubDAGRunID != "" {
			if input.StepName == "" {
				return executeInputError("subDAGRunId requires stepName", executeFieldStepName)
			}
			if err := ir.ValidateDAGRunID(input.SubDAGRunID); err != nil {
				return executeInputError(err.Error(), executeFieldSubDAGRunID)
			}
		}
		if input.DryRun && input.StepName == "" {
			return executeInputError("retry dryRun requires stepName", executeFieldStepName)
		}
		if input.DryRun && input.Wait {
			return executeInputError("retry dryRun cannot wait for execution", executeFieldWait)
		}
	}
	if provided[executeFieldWaitTimeoutSeconds] {
		if !input.Wait {
			return executeInputError("waitTimeoutSeconds requires wait.", executeFieldWaitTimeoutSeconds)
		}
		if input.WaitTimeoutSeconds < 1 || input.WaitTimeoutSeconds > executeWaitMaxTimeoutSeconds {
			return executeInputError("waitTimeoutSeconds must be between 1 and 300.", executeFieldWaitTimeoutSeconds)
		}
	}
	return nil
}

// validateExecuteNamespace checks the namespace fields of input, as the REST
// path of its action takes them: every action but add_worker and upgrade
// takes namespace, and only a start of a DAG, a retry, a stop, and the identity
// actions take library.
func validateExecuteNamespace(input executeInput, provided map[string]bool) *executeToolError {
	if isServerAction(input.Action) {
		for _, field := range []string{fieldNamespace, fieldLibrary} {
			if provided[field] {
				return executeInputError(namespaceFieldHint(field, input.Action), field)
			}
		}
		return nil
	}
	if !input.Library {
		return nil
	}
	switch {
	case input.Action == executeActionStart && input.TargetType == executeTargetTypeDAG,
		input.Action == executeActionRetry, input.Action == executeActionStop, isIdentityAction(input.Action):
		return nil
	case input.Action == executeActionEnqueue:
		return executeInputError("The library field does not apply to enqueue: library runs are not queued; start the library DAG with action=start instead.", fieldLibrary)
	default:
		what := "action " + input.Action
		if input.Action == executeActionStart {
			what = "targetType " + input.TargetType
		}
		return executeInputError(namespaceFieldHint(fieldLibrary, what), fieldLibrary)
	}
}

// isServerAction reports whether action acts on the server itself, so that
// it addresses no namespace, DAG, or run.
func isServerAction(action string) bool {
	return action == executeActionAddWorker || action == executeActionUpgrade
}

// unknownFieldError refuses a field dagu_execute does not know. It names
// the field unless the name holds an invite, which no output repeats.
func unknownFieldError(field string) *executeToolError {
	if holdsInvite(field) {
		return executeInputError("Unknown field.", "")
	}
	return executeInputError("Unknown field "+field+".", field)
}

func executeInputError(message, field string) *executeToolError {
	return &executeToolError{
		Code:    executeErrorInvalidToolInput,
		Message: message,
		Field:   field,
	}
}

func classifyExecuteToolError(input executeInput, err error) *executeToolError {
	out := &executeToolError{
		Code:       executeErrorInternal,
		Message:    "Internal MCP execute error.",
		Action:     input.Action,
		TargetType: input.TargetType,
		DAGName:    input.Name,
		DAGRunID:   input.DAGRunID,
	}
	if input.Action == executeActionAddWorker {
		// add_worker takes no target, DAG, or run, so a value it refuses in
		// one of those fields is not repeated.
		out.TargetType, out.DAGName, out.DAGRunID = "", "", ""
	}
	if isSandboxAction(input.Action) {
		// The name is that of a sandbox.
		out.DAGName = ""
	}

	if executeErr, ok := errors.AsType[*executeToolError](err); ok {
		out.Code = executeErr.Code
		out.Message = executeErr.Message
		out.Field = executeErr.Field
		out.Reason = executeErr.Reason
		out.Details = executeErr.Details
		return out
	}

	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok {
		out.Message = apiErr.Message
		out.Reason, _ = apiErr.Details["reason"].(string)
		switch apiErr.HTTPStatus {
		case http.StatusUnauthorized:
			out.Code = executeErrorUnauthenticated
		case http.StatusForbidden:
			out.Code = executeErrorUnauthorized
		case http.StatusBadRequest:
			out.Code = executeErrorInvalidToolInput
		case http.StatusNotFound:
			out.Code = executeErrorResourceNotFound
		case http.StatusConflict:
			out.Code = executeErrorConflict
		default:
			out.Code = executeErrorResourceUnavailable
		}
		return out
	}

	if errors.Is(err, dagrun.ErrNoStatusData) {
		out.Code = executeErrorResourceUnavailable
		out.Message = err.Error()
		return out
	}
	if isReadResourceNotFound(err) {
		out.Code = executeErrorResourceNotFound
		out.Message = err.Error()
		return out
	}

	if err != nil {
		out.Message = err.Error()
	}
	return out
}

func executeErrorResult(err *executeToolError) *mcpsdk.CallToolResult {
	output := map[string]any{
		"code":    err.Code,
		"message": err.Message,
	}
	if err.Action != "" {
		output["action"] = err.Action
	}
	if err.TargetType != "" {
		output["targetType"] = err.TargetType
	}
	if err.DAGName != "" {
		output["dagName"] = err.DAGName
	}
	if err.DAGRunID != "" {
		output["dagRunId"] = err.DAGRunID
	}
	if err.Field != "" {
		output["field"] = err.Field
	}
	if err.Reason != "" {
		output["reason"] = err.Reason
	}
	if err.Details != nil {
		output["details"] = err.Details
	}
	return &mcpsdk.CallToolResult{
		Content:           []mcpsdk.Content{&mcpsdk.TextContent{Text: err.Message}},
		StructuredContent: output,
		IsError:           true,
	}
}
