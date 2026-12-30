// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package runenv defines environment variable keys shared across DAG run layers.
package runenv

import "strings"

// Environment variable keys that are automatically set by Dagu during execution.
const (
	// EnvKeyDAGName holds the name of the currently executing DAG.
	EnvKeyDAGName = "DAG_NAME"

	// EnvKeyDAGRunID holds the unique identifier for the current DAG run.
	EnvKeyDAGRunID = "DAG_RUN_ID"

	// EnvKeyA2AContextID holds the contextId of an A2A run's task: the one the
	// A2A client sent, else the run ID. Other runs do not have it.
	EnvKeyA2AContextID = "DAGU_A2A_CONTEXT_ID"

	// EnvKeyDAGRunLogFile holds the path to the main log file for the DAG run.
	EnvKeyDAGRunLogFile = "DAG_RUN_LOG_FILE"

	// EnvKeyDAGRunStepName holds the name of the currently executing step.
	EnvKeyDAGRunStepName = "DAG_RUN_STEP_NAME"

	// EnvKeyDAGRunStepStdoutFile holds the path to the stdout log file for the current step.
	EnvKeyDAGRunStepStdoutFile = "DAG_RUN_STEP_STDOUT_FILE"

	// EnvKeyDAGRunStepStderrFile holds the path to the stderr log file for the current step.
	EnvKeyDAGRunStepStderrFile = "DAG_RUN_STEP_STDERR_FILE"

	// EnvKeyDAGRunStepRepeatIndex holds the zero-based repetition index of the
	// current execution of a repeating step.
	EnvKeyDAGRunStepRepeatIndex = "DAG_RUN_STEP_REPEAT_INDEX"

	// EnvKeyDAGRunIdentityTokenFile holds the path to the token of the step's
	// oidc identity.
	EnvKeyDAGRunIdentityTokenFile = "DAG_RUN_IDENTITY_TOKEN_FILE" //nolint:gosec // The name of a variable, not a credential.

	// EnvKeyDAGUOutputFile holds the file path used for declared step outputs.
	EnvKeyDAGUOutputFile = "DAGU_OUTPUT_FILE"

	// EnvKeyDAGRunStatus holds the current status of the DAG run (e.g., "running", "success", "failed").
	EnvKeyDAGRunStatus = "DAG_RUN_STATUS"

	// EnvKeyDAGWaitingSteps holds comma-separated step names that require manual action.
	EnvKeyDAGWaitingSteps = "DAG_WAITING_STEPS"

	// EnvKeyDAGFailedSteps holds comma-separated names of the steps that failed,
	// for the lifecycle handlers that run after the steps.
	EnvKeyDAGFailedSteps = "DAG_FAILED_STEPS"

	// EnvKeyDAGParamsJSON exposes the resolved parameters encoded as JSON.
	// When params were provided as JSON, the original payload is preserved.
	EnvKeyDAGParamsJSON = "DAG_PARAMS_JSON"

	// EnvKeyDAGParamsJSONCompat exposes the resolved parameters encoded as JSON.
	EnvKeyDAGParamsJSONCompat = "DAGU_PARAMS_JSON"

	// EnvKeyWebhookPayloadFile holds the path to the file with the request
	// body of a webhook run.
	EnvKeyWebhookPayloadFile = "WEBHOOK_PAYLOAD_FILE"

	// EnvKeyDAGWikiDir holds the per-DAG Wiki directory path.
	EnvKeyDAGWikiDir = "DAG_WIKI_DIR"

	// EnvKeyDAGDocsDir is the deprecated name for EnvKeyDAGWikiDir.
	EnvKeyDAGDocsDir = "DAG_DOCS_DIR"

	// EnvKeyDAGRunWorkDir holds the path to the per-DAG-run working directory.
	EnvKeyDAGRunWorkDir = "DAG_RUN_WORK_DIR"

	// EnvKeyDAGDir holds the path to the folder of the DAG file, from which a
	// step reads the files beside its DAG. A DAG may set a variable with this
	// name, which then keeps its own value.
	EnvKeyDAGDir = "DAG_DIR"

	// EnvKeyDAGRunArtifactsDir holds the path to the per-DAG-run artifacts directory.
	EnvKeyDAGRunArtifactsDir = "DAG_RUN_ARTIFACTS_DIR"

	// EnvKeyDAGPushBack exposes the current push-back iteration and history as JSON.
	EnvKeyDAGPushBack = "DAG_PUSHBACK"

	// EnvKeyDAGPushBackIteration exposes the current push-back iteration as a plain value.
	EnvKeyDAGPushBackIteration = "DAG_PUSHBACK_ITERATION"

	// EnvKeyDAGPushBackPreviousStdoutFile exposes the previous stdout log path for a pushed-back step.
	EnvKeyDAGPushBackPreviousStdoutFile = "DAG_PUSHBACK_PREVIOUS_STDOUT_FILE"

	// EnvKeyExternalStepRetry enables parent-managed step retries for sub-DAG runs.
	// When set, retriable step failures transition to a queued retry state instead of
	// sleeping inline inside the child DAG process.
	EnvKeyExternalStepRetry = "DAGU_EXTERNAL_STEP_RETRY"

	// EnvKeyQueueDispatchRetry marks an internal retry invocation that is consuming
	// an already-queued run from the scheduler/worker queue dispatch path. The
	// launched command removes it from its environment as it starts.
	EnvKeyQueueDispatchRetry = "DAGU_QUEUE_DISPATCH_RETRY"

	// EnvKeyRunPlaced marks a start or retry that a Dagu process launched for
	// a run it placed on its own host. The launched command removes it from
	// its environment as it starts, so the run's steps do not inherit it.
	EnvKeyRunPlaced = "DAGU_RUN_PLACED"

	// EnvKeyDAGDefinitionID carries the stable persistence identity into the
	// command a Dagu process launches for a run. The launched command removes
	// it from its environment as it starts, so the run's steps do not inherit
	// it.
	EnvKeyDAGDefinitionID = "DAGU_DAG_DEFINITION_ID"

	// EnvKeyParallelItem carries parallel child-run identity into subprocesses.
	EnvKeyParallelItem = "DAGU_PARALLEL_ITEM"

	// EnvKeyNamespace names the namespace a dagu command addresses when it has
	// no --namespace flag. Dagu sets it for each step of a run on the server.
	EnvKeyNamespace = "DAGU_NAMESPACE"

	// EnvKeyProject is the deprecated name of EnvKeyNamespace. Dagu sets it
	// beside EnvKeyNamespace, and a dagu command reads it when
	// EnvKeyNamespace is unset, until v3.1.
	EnvKeyProject = "DAGU_PROJECT"
)

// EnvKeyPWD holds the resolved working directory of the executing step.
const EnvKeyPWD = "PWD"

// Trace context keys of the OpenTelemetry environment carrier. Dagu sets them
// for a step that runs inside a recorded span. A workflow may also set them, so
// they are not reserved run names.
const (
	EnvKeyTraceParent = "TRACEPARENT"
	EnvKeyTraceState  = "TRACESTATE"
)

// reservedRunEnvNames are the environment variable names Dagu generates for a
// run or a step. They describe one run on one host, so an authored workflow may
// neither define them nor carry them into another run.
var reservedRunEnvNames = []string{
	EnvKeyDAGName,
	EnvKeyDAGRunID,
	EnvKeyA2AContextID,
	EnvKeyDAGRunLogFile,
	EnvKeyDAGRunStepName,
	EnvKeyDAGRunStepStdoutFile,
	EnvKeyDAGRunStepStderrFile,
	EnvKeyDAGRunStepRepeatIndex,
	EnvKeyDAGRunIdentityTokenFile,
	EnvKeyDAGRunStatus,
	EnvKeyDAGWikiDir,
	EnvKeyDAGDocsDir,
	EnvKeyDAGParamsJSON,
	EnvKeyDAGParamsJSONCompat,
	EnvKeyDAGRunWorkDir,
	EnvKeyDAGRunArtifactsDir,
	EnvKeyDAGPushBack,
	EnvKeyDAGPushBackIteration,
	EnvKeyDAGPushBackPreviousStdoutFile,
	EnvKeyExternalStepRetry,
	EnvKeyQueueDispatchRetry,
}

// ReservedRunEnvNames returns the run-managed environment variable names.
func ReservedRunEnvNames() []string {
	return append([]string(nil), reservedRunEnvNames...)
}

// isReservedRunEnvKey reports whether key is generated by Dagu for a run or a
// step rather than authored by a workflow. It matches ReservedRunEnvNames
// exactly.
//
// Matching ignores case on every platform. Environment names are
// case-insensitive on Windows, so a case-sensitive test would let a lowercase
// spelling resolve to the managed value and slip past this check there. The
// cost is that a workflow cannot claim a name that differs only in case, which
// keeps the answer the same on every platform.
func isReservedRunEnvKey(key string) bool {
	for _, reserved := range reservedRunEnvNames {
		if strings.EqualFold(key, reserved) {
			return true
		}
	}
	return false
}

// nonTransferableExtraNames are generated per run or per step but are absent
// from reservedRunEnvNames, which authored-name validation also consumes and
// which has always permitted them. They still must not cross a run boundary:
// each one addresses the run or step that produced it.
var nonTransferableExtraNames = []string{
	EnvKeyPWD,
	EnvKeyDAGDir,
	EnvKeyDAGUOutputFile,
	EnvKeyDAGWaitingSteps,
	EnvKeyDAGFailedSteps,
	EnvKeyDAGDefinitionID,
	EnvKeyParallelItem,
}

// IsNonTransferableRunEnvKey reports whether key must not cross a run boundary.
// It covers the run-managed names plus the per-run and per-step values that
// authored-name validation still allows a workflow to define.
func IsNonTransferableRunEnvKey(key string) bool {
	if isReservedRunEnvKey(key) {
		return true
	}
	for _, name := range nonTransferableExtraNames {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}
