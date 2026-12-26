// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net/http"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
	"github.com/getkin/kin-openapi/openapi3"
)

// API path areas whose derived checks use the workflow and run actions.
const (
	externalAreaDAGs    = "dags"
	externalAreaDAGRuns = "dag-runs"
)

// derivedExternalChecks returns the check of each operation of swagger that
// externalOperations does not list, so that a new operation needs an entry
// there only when the derived check does not fit it.
func derivedExternalChecks(swagger *openapi3.T) map[string][]externalCheck {
	derived := make(map[string][]externalCheck)
	for path, item := range swagger.Paths.Map() {
		for method, op := range item.Operations() {
			if _, listed := externalOperations[op.OperationID]; !listed {
				derived[op.OperationID] = []externalCheck{deriveExternalCheck(method, path)}
			}
		}
	}
	return derived
}

// deriveExternalCheck returns the check of an operation from its method and
// its path in the API: the action is "<area>.read" for a GET or HEAD and
// "<area>.write" for any other method, where area is the first path segment
// with "-" as "_", asked on the namespace that the path names, else on the
// request's namespace, or on the server when the operation takes no
// namespace. A path of a workflow is asked as workflows.read or
// workflows.write on that workflow, and a path of a run as runs.read or
// runs.update on that run.
func deriveExternalCheck(method, path string) externalCheck {
	area, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	reads := method == http.MethodGet || method == http.MethodHead
	switch {
	case area == externalAreaDAGs && strings.Contains(path, "{fileName}"):
		if reads {
			return externalCheck{extauthz.ActionWorkflowsRead, scopeWorkflow}
		}
		return externalCheck{extauthz.ActionWorkflowsWrite, scopeWorkflow}
	case area == externalAreaDAGRuns && strings.Contains(path, "{name}"):
		if reads {
			return externalCheck{extauthz.ActionRunsRead, scopeRun}
		}
		return externalCheck{extauthz.ActionRunsUpdate, scopeRun}
	}
	verb := "write"
	if reads {
		verb = "read"
	}
	scope := scopeNamespace
	if strings.Contains(path, "{"+namespaceParam+"}") {
		scope = scopePathNamespace
	}
	return externalCheck{extauthz.Action(strings.ReplaceAll(area, "-", "_") + "." + verb), scope}
}

// externalOperations holds the checks the PDP must allow before each REST
// operation runs, for the operations whose checks deriveExternalCheck does
// not give. Operations that need no credential, such as the health check
// and incoming webhooks, are absent: authentication lets them through
// before any check.
var externalOperations = map[string][]externalCheck{
	// Workflows.
	"ListDAGs":              {{extauthz.ActionWorkflowsList, scopeNamespace}},
	"GetAllDAGLabels":       {{extauthz.ActionWorkflowsList, scopeNamespace}},
	"GetAllDAGTags":         {{extauthz.ActionWorkflowsList, scopeNamespace}},
	"GetDAGListActivity":    {{extauthz.ActionWorkflowsList, scopeNamespace}},
	"GetDAGListMissedSlots": {{extauthz.ActionWorkflowsList, scopeNamespace}},
	"ListServiceDAGs":       {{extauthz.ActionWorkflowsList, scopeNamespace}},
	"ListWebhooks":          {{extauthz.ActionWorkflowsList, scopeNamespace}},

	"SearchDAGs":    {{extauthz.ActionWorkflowsSearch, scopeNamespace}},
	"SearchDAGFeed": {{extauthz.ActionWorkflowsSearch, scopeNamespace}},

	"GetDAGDetails":       {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGSpec":          {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGSignIns":       {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"SearchDagMatches":    {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGSettings":      {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGNotifications": {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGIncidents":     {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGWebhook":       {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGWebhookPublic": {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGMissedSlots":   {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"ListDAGSlots":        {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"PreviewDAGSlot":      {{extauthz.ActionWorkflowsRead, scopeWorkflow}},

	"CreateNewDAG":    {{extauthz.ActionWorkflowsWrite, scopeNewWorkflow}},
	"ValidateDAGSpec": {{extauthz.ActionWorkflowsWrite, scopeValidatedWorkflow}},

	"RenameDAG": {
		{extauthz.ActionWorkflowsWrite, scopeWorkflow},
		{extauthz.ActionWorkflowsWrite, scopeRenamedWorkflow},
	},

	"DeleteDAG":                           {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"UpdateDAGSpec":                       {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"PinDAG":                              {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"UnpinDAG":                            {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"UpdateDAGSettings":                   {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"DeleteDAGSettings":                   {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"UpdateDAGNotifications":              {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"DeleteDAGNotifications":              {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"TestDAGNotifications":                {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"UpdateDAGIncidents":                  {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"DeleteDAGIncidents":                  {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"CreateDAGWebhook":                    {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"DeleteDAGWebhook":                    {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"RegenerateDAGWebhookToken":           {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"ToggleDAGWebhook":                    {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"ConfigureDAGWebhookProfileSelection": {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"CreateDAGWebhookProfileToken":        {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"RevokeDAGWebhookProfileToken":        {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"EnableDAGWebhookHMAC":                {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"ConfigureDAGWebhookHMAC":             {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"RegenerateDAGWebhookHMACSecret":      {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"DisableDAGWebhookHMAC":               {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"EnableDAGWebhookPublic":              {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"DisableDAGWebhookPublic":             {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"RegenerateDAGWebhookPublicURL":       {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"ConfigureDAGWebhookPublicSender":     {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},
	"DismissDAGWebhookPublicMissed":       {{extauthz.ActionWorkflowsWrite, scopeWorkflow}},

	// Runs.
	"ListDAGRuns":       {{extauthz.ActionRunsList, scopeNamespace}},
	"GetDAGRunActivity": {{extauthz.ActionRunsList, scopeNamespace}},
	"GetDAGRunChanges":  {{extauthz.ActionRunsList, scopeNamespace}},
	"GetDAGRunNotices":  {{extauthz.ActionRunsList, scopeNamespace}},
	"ListArtifacts":     {{extauthz.ActionRunsList, scopeNamespace}},
	"ListBackfills":     {{extauthz.ActionRunsList, scopeNamespace}},
	"GetBackfill":       {{extauthz.ActionRunsList, scopeNamespace}},
	"ListBackfillSlots": {{extauthz.ActionRunsList, scopeNamespace}},

	"GetDAGDAGRunHistory":          {{extauthz.ActionRunsRead, scopeWorkflow}},
	"GetDAGDAGRunDetails":          {{extauthz.ActionRunsRead, scopeWorkflow}},
	"GetDAGRunHistoryAvailability": {{extauthz.ActionRunsRead, scopeWorkflow}},
	"GetDAGRunHistoryEvents":       {{extauthz.ActionRunsRead, scopeWorkflow}},
	"GetDAGRunHistorySamples":      {{extauthz.ActionRunsRead, scopeWorkflow}},

	"ListDAGRunsByName":               {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunDetails":                {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunSpec":                   {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunOutputs":                {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunNodeRuns":               {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunArtifacts":              {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunArtifactPreview":        {{extauthz.ActionRunsRead, scopeRun}},
	"DownloadDAGRunArtifact":          {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepAvailability":       {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepEvents":             {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepMessages":           {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepOutputs":            {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepSamples":            {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepSettableOutputs":    {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunForeachItems":           {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunForeachItem":            {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRuns":                   {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunDetails":             {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunSpec":                {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunNodeRuns":            {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunArtifacts":           {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunArtifactPreview":     {{extauthz.ActionRunsRead, scopeRun}},
	"DownloadSubDAGRunArtifact":       {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunStepMessages":        {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunStepSettableOutputs": {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunForeachItems":        {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunForeachItem":         {{extauthz.ActionRunsRead, scopeRun}},

	"ExecuteDAG": {
		{extauthz.ActionRunsStart, scopeWorkflow},
		{extauthz.ActionRunsStart, scopeRunAs},
	},
	"ExecuteDAGSync": {
		{extauthz.ActionRunsStart, scopeWorkflow},
		{extauthz.ActionRunsStart, scopeRunAs},
	},
	"EnqueueDAGDAGRun": {
		{extauthz.ActionRunsStart, scopeWorkflow},
		{extauthz.ActionRunsStart, scopeRunAs},
	},

	"PreviewExecuteDAG":        {{extauthz.ActionRunsStart, scopeWorkflow}},
	"SubmitBackfill":           {{extauthz.ActionRunsStart, scopeWorkflow}},
	"DismissDAGMissedSlots":    {{extauthz.ActionRunsStart, scopeWorkflow}},
	"UpdateDAGSuspensionState": {{extauthz.ActionRunsStart, scopeWorkflow}},
	"ClearDAGBrowserCache":     {{extauthz.ActionRunsStart, scopeWorkflow}},

	"DismissBackfill": {{extauthz.ActionRunsStart, scopeNamespace}},
	"ResumeBackfill":  {{extauthz.ActionRunsStart, scopeNamespace}},

	"ExecuteDAGRunFromSpec":        {{extauthz.ActionRunsStartSpec, scopeNamespace}},
	"EnqueueDAGRunFromSpec":        {{extauthz.ActionRunsStartSpec, scopeNamespace}},
	"PreviewExecuteDAGRunFromSpec": {{extauthz.ActionRunsStartSpec, scopeNamespace}},

	"StopAllDAGRuns": {{extauthz.ActionRunsStop, scopeWorkflow}},

	"TerminateDAGRun": {{extauthz.ActionRunsStop, scopeRun}},
	"DequeueDAGRun":   {{extauthz.ActionRunsStop, scopeRun}},

	"CancelBackfill": {{extauthz.ActionRunsStop, scopeNamespace}},

	"RetryDAGRun":           {{extauthz.ActionRunsRetry, scopeRun}},
	"ResumeDAGRun":          {{extauthz.ActionRunsRetry, scopeRun}},
	"ResumeHumanTaskDAGRun": {{extauthz.ActionRunsRetry, scopeRun}},

	"RescheduleDAGRun": {
		{extauthz.ActionRunsRetry, scopeRun},
		{extauthz.ActionRunsRetry, scopeRunAs},
	},

	"EditRetryDAGRun": {
		{extauthz.ActionRunsRetry, scopeRun},
		{extauthz.ActionWorkflowsWrite, scopeRun},
	},
	"PreviewEditRetryDAGRun": {
		{extauthz.ActionRunsRetry, scopeRun},
		{extauthz.ActionWorkflowsWrite, scopeRun},
	},

	"ApproveDAGRunStep":                    {{extauthz.ActionRunsUpdate, scopeRun}},
	"RejectDAGRunStep":                     {{extauthz.ActionRunsUpdate, scopeRun}},
	"PushBackDAGRunStep":                   {{extauthz.ActionRunsUpdate, scopeRun}},
	"SendDAGRunStepMessage":                {{extauthz.ActionRunsUpdate, scopeRun}},
	"EndDAGRunStepChat":                    {{extauthz.ActionRunsUpdate, scopeRun}},
	"SetDAGRunStepHold":                    {{extauthz.ActionRunsUpdate, scopeRun}},
	"UpdateDAGRunStepStatus":               {{extauthz.ActionRunsUpdate, scopeRun}},
	"RespondDAGRunStepAgentInteraction":    {{extauthz.ActionRunsUpdate, scopeRun}},
	"RestartDAGRunStepAgentSession":        {{extauthz.ActionRunsUpdate, scopeRun}},
	"CompleteHumanTask":                    {{extauthz.ActionRunsUpdate, scopeRun}},
	"PushBackHumanTask":                    {{extauthz.ActionRunsUpdate, scopeRun}},
	"ApproveSubDAGRunStep":                 {{extauthz.ActionRunsUpdate, scopeRun}},
	"RejectSubDAGRunStep":                  {{extauthz.ActionRunsUpdate, scopeRun}},
	"PushBackSubDAGRunStep":                {{extauthz.ActionRunsUpdate, scopeRun}},
	"SendSubDAGRunStepMessage":             {{extauthz.ActionRunsUpdate, scopeRun}},
	"EndSubDAGRunStepChat":                 {{extauthz.ActionRunsUpdate, scopeRun}},
	"SetSubDAGRunStepHold":                 {{extauthz.ActionRunsUpdate, scopeRun}},
	"UpdateSubDAGRunStepStatus":            {{extauthz.ActionRunsUpdate, scopeRun}},
	"RespondSubDAGRunStepAgentInteraction": {{extauthz.ActionRunsUpdate, scopeRun}},
	"RestartSubDAGRunStepAgentSession":     {{extauthz.ActionRunsUpdate, scopeRun}},

	"DeleteDAGRun": {{extauthz.ActionRunsDelete, scopeRun}},

	"GetDAGRunLog":                    {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadDAGRunLog":               {{extauthz.ActionLogsRead, scopeRun}},
	"GetDAGRunStepLog":                {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadDAGRunStepLog":           {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadDAGRunStepLogs":          {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadDAGRunStepLogsForm":      {{extauthz.ActionLogsRead, scopeRun}},
	"GetDAGRunForeachStepLog":         {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadDAGRunForeachStepLog":    {{extauthz.ActionLogsRead, scopeRun}},
	"GetSubDAGRunLog":                 {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadSubDAGRunLog":            {{extauthz.ActionLogsRead, scopeRun}},
	"GetSubDAGRunStepLog":             {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadSubDAGRunStepLog":        {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadSubDAGRunStepLogs":       {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadSubDAGRunStepLogsForm":   {{extauthz.ActionLogsRead, scopeRun}},
	"GetSubDAGRunForeachStepLog":      {{extauthz.ActionLogsRead, scopeRun}},
	"DownloadSubDAGRunForeachStepLog": {{extauthz.ActionLogsRead, scopeRun}},

	"ListQueues":     {{extauthz.ActionQueuesRead, scopeNamespace}},
	"GetQueue":       {{extauthz.ActionQueuesRead, scopeNamespace}},
	"ListQueueItems": {{extauthz.ActionQueuesRead, scopeNamespace}},

	// Configuration of namespaces.
	"ListSecrets": {{extauthz.ActionSecretsRead, scopeNamespace}},
	"GetSecret":   {{extauthz.ActionSecretsRead, scopeNamespace}},

	"CreateSecret":       {{extauthz.ActionSecretsWrite, scopeNamespace}},
	"UpdateSecret":       {{extauthz.ActionSecretsWrite, scopeNamespace}},
	"DeleteSecret":       {{extauthz.ActionSecretsWrite, scopeNamespace}},
	"EnableSecret":       {{extauthz.ActionSecretsWrite, scopeNamespace}},
	"DisableSecret":      {{extauthz.ActionSecretsWrite, scopeNamespace}},
	"WriteSecretVersion": {{extauthz.ActionSecretsWrite, scopeNamespace}},

	"ListRuntimeProfiles":                {{extauthz.ActionProfilesRead, scopeNamespace}},
	"GetRuntimeProfile":                  {{extauthz.ActionProfilesRead, scopeNamespace}},
	"GetGlobalRuntimeProfileDefaults":    {{extauthz.ActionProfilesRead, scopeNamespace}},
	"GetWorkspaceRuntimeProfileDefaults": {{extauthz.ActionProfilesRead, scopeNamespace}},

	"CreateRuntimeProfile":                      {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"CopyRuntimeProfile":                        {{extauthz.ActionProfilesRead, scopeNamespace}, {extauthz.ActionProfilesWrite, scopeNamespace}},
	"UpdateRuntimeProfile":                      {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"DeleteRuntimeProfile":                      {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"DeleteRuntimeProfileEntry":                 {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"SetRuntimeProfileSecret":                   {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"SetRuntimeProfileVariable":                 {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"UpdateGlobalRuntimeProfileDefaults":        {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"DeleteGlobalRuntimeProfileDefaultEntry":    {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"SetGlobalRuntimeProfileDefaultSecret":      {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"SetGlobalRuntimeProfileDefaultVariable":    {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"UpdateWorkspaceRuntimeProfileDefaults":     {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"DeleteWorkspaceRuntimeProfileDefaultEntry": {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"SetWorkspaceRuntimeProfileDefaultSecret":   {{extauthz.ActionProfilesWrite, scopeNamespace}},
	"SetWorkspaceRuntimeProfileDefaultVariable": {{extauthz.ActionProfilesWrite, scopeNamespace}},

	"ListConnections":            {{extauthz.ActionConnectionsRead, scopeNamespace}},
	"GetConnection":              {{extauthz.ActionConnectionsRead, scopeNamespace}},
	"GetConnectionAttention":     {{extauthz.ActionConnectionsRead, scopeNamespace}},
	"GetConnectionAuthorization": {{extauthz.ActionConnectionsRead, scopeNamespace}},
	"ListConnectionProviders":    {{extauthz.ActionConnectionsRead, scopeNamespace}},
	"ListConnectionTemplates":    {{extauthz.ActionConnectionsRead, scopeNamespace}},
	"ListConnectionTools":        {{extauthz.ActionConnectionsRead, scopeNamespace}},
	"GetConnectionModels":        {{extauthz.ActionConnectionsRead, scopeNamespace}},
	"ListModelChoices":           {{extauthz.ActionConnectionsRead, scopeNamespace}, {extauthz.ActionWorkflowsWrite, scopeModelChoicesWorkflow}},
	"GetIdentitySetup":           {{extauthz.ActionConnectionsRead, scopeNamespace}, {extauthz.ActionWorkflowsRead, scopeIdentityWorkflow}},
	"ListOAuthApps":              {{extauthz.ActionConnectionsRead, scopeNamespace}},
	"GetOAuthApp":                {{extauthz.ActionConnectionsRead, scopeNamespace}},

	"CreateConnection":                {{extauthz.ActionConnectionsWrite, scopeNamespace}, {extauthz.ActionWorkflowsWrite, scopeIdentityTarget}},
	"UpdateConnection":                {{extauthz.ActionConnectionsWrite, scopeNamespace}, {extauthz.ActionWorkflowsWrite, scopeIdentityTarget}},
	"DeleteConnection":                {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"ImportConnection":                {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"TestConnection":                  {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"TestIdentity":                    {{extauthz.ActionConnectionsWrite, scopeNamespace}, {extauthz.ActionWorkflowsWrite, scopeIdentityWorkflow}, {extauthz.ActionRunsStart, scopeIdentityWorkflow}},
	"ReloadConnectionModels":          {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"FetchConnectionToken":            {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"StartConnectionAuthorization":    {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"CompleteConnectionAuthorization": {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"ConfirmConnectionAuthorization":  {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"CancelConnectionAuthorization":   {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"CreateOAuthApp":                  {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"UpdateOAuthApp":                  {{extauthz.ActionConnectionsWrite, scopeNamespace}},
	"DeleteOAuthApp":                  {{extauthz.ActionConnectionsWrite, scopeNamespace}},

	"CallConnectionTool":       {{extauthz.ActionConnectionsUse, scopeNamespace}},
	"AnswerConnectionToolCall": {{extauthz.ActionConnectionsUse, scopeNamespace}},

	"ListNotificationChannels":               {{extauthz.ActionNotificationsRead, scopeNamespace}},
	"GetNotificationChannel":                 {{extauthz.ActionNotificationsRead, scopeNamespace}},
	"ListNotificationRoutes":                 {{extauthz.ActionNotificationsRead, scopeNamespace}},
	"GetGlobalNotificationRoutes":            {{extauthz.ActionNotificationsRead, scopeNamespace}},
	"GetWorkspaceNotificationRoutes":         {{extauthz.ActionNotificationsRead, scopeNamespace}},
	"GetNotificationSettings":                {{extauthz.ActionNotificationsRead, scopeNamespace}},
	"GetNotificationConnection":              {{extauthz.ActionNotificationsRead, scopeNamespace}},
	"GetNotificationConnectionAuthorization": {{extauthz.ActionNotificationsRead, scopeNamespace}},

	"CreateNotificationChannel":                   {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"UpdateNotificationChannel":                   {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"DeleteNotificationChannel":                   {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"TestNotificationChannel":                     {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"UpdateGlobalNotificationRoutes":              {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"UpdateWorkspaceNotificationRoutes":           {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"UpdateNotificationSettings":                  {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"CreateNotificationConnection":                {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"DeleteNotificationConnection":                {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"FetchNotificationConnectionToken":            {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"StartNotificationConnectionAuthorization":    {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"CompleteNotificationConnectionAuthorization": {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"ConfirmNotificationConnectionAuthorization":  {{extauthz.ActionNotificationsWrite, scopeNamespace}},
	"CancelNotificationConnectionAuthorization":   {{extauthz.ActionNotificationsWrite, scopeNamespace}},

	"ListIncidentPolicies":         {{extauthz.ActionIncidentsRead, scopeNamespace}},
	"GetGlobalIncidentPolicies":    {{extauthz.ActionIncidentsRead, scopeNamespace}},
	"GetWorkspaceIncidentPolicies": {{extauthz.ActionIncidentsRead, scopeNamespace}},
	"ListIncidentProviders":        {{extauthz.ActionIncidentsRead, scopeNamespace}},
	"GetIncidentProvider":          {{extauthz.ActionIncidentsRead, scopeNamespace}},

	"UpdateGlobalIncidentPolicies":    {{extauthz.ActionIncidentsWrite, scopeNamespace}},
	"UpdateWorkspaceIncidentPolicies": {{extauthz.ActionIncidentsWrite, scopeNamespace}},
	"CreateIncidentProvider":          {{extauthz.ActionIncidentsWrite, scopeNamespace}},
	"UpdateIncidentProvider":          {{extauthz.ActionIncidentsWrite, scopeNamespace}},
	"DeleteIncidentProvider":          {{extauthz.ActionIncidentsWrite, scopeNamespace}},
	"TestIncidentProvider":            {{extauthz.ActionIncidentsWrite, scopeNamespace}},

	"GetBaseConfig":          {{extauthz.ActionBaseConfigRead, scopeNamespace}},
	"GetWorkspaceBaseConfig": {{extauthz.ActionBaseConfigRead, scopeNamespace}},

	"UpdateBaseConfig":          {{extauthz.ActionBaseConfigWrite, scopeNamespace}},
	"UpdateWorkspaceBaseConfig": {{extauthz.ActionBaseConfigWrite, scopeNamespace}},

	"GetSyncStatus":   {{extauthz.ActionSyncRead, scopeNamespace}},
	"GetSyncConfig":   {{extauthz.ActionSyncRead, scopeNamespace}},
	"GetSyncItemDiff": {{extauthz.ActionSyncRead, scopeNamespace}},

	"UpdateSyncConfig":       {{extauthz.ActionSyncWrite, scopeNamespace}},
	"SyncPull":               {{extauthz.ActionSyncWrite, scopeNamespace}},
	"SyncPublishAll":         {{extauthz.ActionSyncWrite, scopeNamespace}},
	"SyncCleanup":            {{extauthz.ActionSyncWrite, scopeNamespace}},
	"SyncDeleteBatch":        {{extauthz.ActionSyncWrite, scopeNamespace}},
	"SyncDeleteMissing":      {{extauthz.ActionSyncWrite, scopeNamespace}},
	"SyncTestConnection":     {{extauthz.ActionSyncWrite, scopeNamespace}},
	"PublishSyncItem":        {{extauthz.ActionSyncWrite, scopeNamespace}},
	"DiscardSyncItemChanges": {{extauthz.ActionSyncWrite, scopeNamespace}},
	"DeleteSyncItem":         {{extauthz.ActionSyncWrite, scopeNamespace}},
	"ForgetSyncItem":         {{extauthz.ActionSyncWrite, scopeNamespace}},
	"MoveSyncItem":           {{extauthz.ActionSyncWrite, scopeNamespace}},

	"ListWikiPages":              {{extauthz.ActionWikiRead, scopeNamespace}},
	"GetWikiPage":                {{extauthz.ActionWikiRead, scopeNamespace}},
	"ListWikiPageBacklinks":      {{extauthz.ActionWikiRead, scopeNamespace}},
	"ListWikiPageRevisions":      {{extauthz.ActionWikiRead, scopeNamespace}},
	"GetWikiPageRevision":        {{extauthz.ActionWikiRead, scopeNamespace}},
	"DownloadWikiPageAttachment": {{extauthz.ActionWikiRead, scopeNamespace}},
	"SearchWikiPages":            {{extauthz.ActionWikiRead, scopeNamespace}},
	"SearchWikiPageFeed":         {{extauthz.ActionWikiRead, scopeNamespace}},
	"SearchWikiPageMatches":      {{extauthz.ActionWikiRead, scopeNamespace}},

	"CreateWikiPage":           {{extauthz.ActionWikiWrite, scopeNamespace}},
	"UpdateWikiPage":           {{extauthz.ActionWikiWrite, scopeNamespace}},
	"RenameWikiPage":           {{extauthz.ActionWikiWrite, scopeNamespace}},
	"DeleteWikiPage":           {{extauthz.ActionWikiWrite, scopeNamespace}},
	"DeleteWikiPageBatch":      {{extauthz.ActionWikiWrite, scopeNamespace}},
	"UploadWikiPageAttachment": {{extauthz.ActionWikiWrite, scopeNamespace}},

	"ListViews": {{extauthz.ActionViewsRead, scopeNamespace}},
	"GetView":   {{extauthz.ActionViewsRead, scopeNamespace}},

	"CreateView": {{extauthz.ActionViewsWrite, scopeNamespace}},
	"UpdateView": {{extauthz.ActionViewsWrite, scopeNamespace}},
	"DeleteView": {{extauthz.ActionViewsWrite, scopeNamespace}},

	"ListSkills":     {{extauthz.ActionSkillsRead, scopeNamespace}},
	"GetSkill":       {{extauthz.ActionSkillsRead, scopeNamespace}},
	"GetSkillFile":   {{extauthz.ActionSkillsRead, scopeNamespace}},
	"DownloadSkill":  {{extauthz.ActionSkillsRead, scopeNamespace}},
	"DownloadSkills": {{extauthz.ActionSkillsRead, scopeNamespace}},

	"UpdateSkill":     {{extauthz.ActionSkillsWrite, scopeNamespace}},
	"ImportSkill":     {{extauthz.ActionSkillsWrite, scopeNamespace}},
	"DeleteSkill":     {{extauthz.ActionSkillsWrite, scopeNamespace}},
	"PutSkillFile":    {{extauthz.ActionSkillsWrite, scopeNamespace}},
	"DeleteSkillFile": {{extauthz.ActionSkillsWrite, scopeNamespace}},

	"ListInventories":         {{extauthz.ActionInventoriesRead, scopeNamespace}},
	"GetInventory":            {{extauthz.ActionInventoriesRead, scopeNamespace}},
	"ListInventoryNodes":      {{extauthz.ActionInventoriesRead, scopeNamespace}},
	"GetInventoryNode":        {{extauthz.ActionInventoriesRead, scopeNamespace}},
	"ListInventoryNodeLabels": {{extauthz.ActionInventoriesRead, scopeNamespace}},

	"CreateInventory":              {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"ReplaceInventory":             {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"DeleteInventory":              {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"ImportInventories":            {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"AddInventoryNode":             {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"PutInventoryNode":             {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"DeleteInventoryNode":          {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"TestNewInventoryNode":         {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"TestInventoryNodeConnections": {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"TrustInventoryNodeHostKeys":   {{extauthz.ActionInventoriesWrite, scopeNamespace}},
	"ForgetWorkerNode":             {{extauthz.ActionInventoriesWrite, scopeNamespace}},

	"ListCalendars":   {{extauthz.ActionCalendarsRead, scopeNamespace}},
	"GetCalendar":     {{extauthz.ActionCalendarsRead, scopeNamespace}},
	"PreviewCalendar": {{extauthz.ActionCalendarsRead, scopeNamespace}},

	"CreateCalendar": {{extauthz.ActionCalendarsWrite, scopeNamespace}},
	"UpdateCalendar": {{extauthz.ActionCalendarsWrite, scopeNamespace}},
	"DeleteCalendar": {{extauthz.ActionCalendarsWrite, scopeNamespace}},

	// Server.
	"ListUsers":      {{extauthz.ActionUsersRead, scopeServer}},
	"GetUser":        {{extauthz.ActionUsersRead, scopeServer}},
	"GetCurrentUser": {{extauthz.ActionUsersRead, scopeServer}},

	"CreateUser":        {{extauthz.ActionUsersWrite, scopeServer}},
	"UpdateUser":        {{extauthz.ActionUsersWrite, scopeServer}},
	"DeleteUser":        {{extauthz.ActionUsersWrite, scopeServer}},
	"ResetUserPassword": {{extauthz.ActionUsersWrite, scopeServer}},
	"ChangePassword":    {{extauthz.ActionUsersWrite, scopeServer}},

	"ListAPIKeys": {{extauthz.ActionAPIKeysRead, scopeServer}},
	"GetAPIKey":   {{extauthz.ActionAPIKeysRead, scopeServer}},

	"CreateAPIKey": {{extauthz.ActionAPIKeysWrite, scopeServer}},
	"UpdateAPIKey": {{extauthz.ActionAPIKeysWrite, scopeServer}},
	"DeleteAPIKey": {{extauthz.ActionAPIKeysWrite, scopeServer}},

	"ListAuditLogs": {{extauthz.ActionAuditRead, scopeServer}},

	"ListEventLogs": {{extauthz.ActionEventsRead, scopeServer}},

	"ListRemoteNodes": {{extauthz.ActionRemoteNodesRead, scopeServer}},
	"GetRemoteNode":   {{extauthz.ActionRemoteNodesRead, scopeServer}},

	"CreateRemoteNode":         {{extauthz.ActionRemoteNodesWrite, scopeServer}},
	"UpdateRemoteNode":         {{extauthz.ActionRemoteNodesWrite, scopeServer}},
	"DeleteRemoteNode":         {{extauthz.ActionRemoteNodesWrite, scopeServer}},
	"TestRemoteNodeConnection": {{extauthz.ActionRemoteNodesWrite, scopeServer}},

	"ListWorkspaces":          {{extauthz.ActionWorkspacesRead, scopeServer}},
	"GetWorkspace":            {{extauthz.ActionWorkspacesRead, scopeServer}},
	"GetWorkspaceDeprecation": {{extauthz.ActionWorkspacesRead, scopeServer}},

	"CreateWorkspace": {{extauthz.ActionWorkspacesWrite, scopeServer}},
	"UpdateWorkspace": {{extauthz.ActionWorkspacesWrite, scopeServer}},
	"DeleteWorkspace": {{extauthz.ActionWorkspacesWrite, scopeServer}},

	"ListNamespaces":               {{extauthz.ActionNamespacesRead, scopeServer}},
	"GetNamespacesMigrationReport": {{extauthz.ActionNamespacesRead, scopeServer}},

	"CreateNamespace":            {{extauthz.ActionNamespacesWrite, scopeServer}},
	"UpdateNamespace":            {{extauthz.ActionNamespacesWrite, scopeServer}},
	"DeleteNamespace":            {{extauthz.ActionNamespacesWrite, scopeServer}},
	"RestoreUnattachedNamespace": {{extauthz.ActionNamespacesWrite, scopeServer}},
	"DeleteUnattachedStateDirs":  {{extauthz.ActionNamespacesWrite, scopeServer}},

	"GetLicenseStatus":       {{extauthz.ActionLicenseRead, scopeServer}},
	"GetLicenseConnect":      {{extauthz.ActionLicenseRead, scopeServer}},
	"GetLicenseMonitoring":   {{extauthz.ActionLicenseRead, scopeServer}},
	"GetLicenseRemoteAccess": {{extauthz.ActionLicenseRead, scopeServer}},

	"ActivateLicense":                {{extauthz.ActionLicenseWrite, scopeServer}},
	"RefreshLicense":                 {{extauthz.ActionLicenseWrite, scopeServer}},
	"DeactivateLicense":              {{extauthz.ActionLicenseWrite, scopeServer}},
	"StartLicenseConnect":            {{extauthz.ActionLicenseWrite, scopeServer}},
	"CancelLicenseConnect":           {{extauthz.ActionLicenseWrite, scopeServer}},
	"UpdateLicenseMonitoring":        {{extauthz.ActionLicenseWrite, scopeServer}},
	"DismissLicenseMonitoringNotice": {{extauthz.ActionLicenseWrite, scopeServer}},
	"UpdateLicenseRemoteAccess":      {{extauthz.ActionLicenseWrite, scopeServer}},
	"RenameLicenseServer":            {{extauthz.ActionLicenseWrite, scopeServer}},

	"GetOpenapiJson":         {{extauthz.ActionServerRead, scopeServer}},
	"ListCliProviders":       {{extauthz.ActionServerRead, scopeServer}},
	"GetSchedulerStatus":     {{extauthz.ActionServerRead, scopeServer}},
	"GetSchedulerPauseState": {{extauthz.ActionServerRead, scopeServer}},
	"GetCoordinatorStatus":   {{extauthz.ActionServerRead, scopeServer}},
	"GetTunnelStatus":        {{extauthz.ActionServerRead, scopeServer}},
	"GetSelfUpgrade":         {{extauthz.ActionServerRead, scopeServer}},

	"StartSelfUpgrade": {{extauthz.ActionServerUpgrade, scopeServer}},

	"GetMetrics":         {{extauthz.ActionMetricsRead, scopeServer}},
	"GetResourceHistory": {{extauthz.ActionMetricsRead, scopeServer}},

	"UpdateSchedulerPauseState": {{extauthz.ActionSchedulerWrite, scopeServer}},

	"GetWorkers":             {{extauthz.ActionWorkersRead, scopeServer}},
	"ListWorkerInvites":      {{extauthz.ActionWorkersRead, scopeServer}},
	"GetWorkerJoinReadiness": {{extauthz.ActionWorkersRead, scopeServer}},
	"WatchWorkerScreens":     {{extauthz.ActionWorkersWatch, scopeServer}},

	"CreateWorkerInvite": {{extauthz.ActionWorkersWrite, scopeServer}},
	"DeleteWorkerInvite": {{extauthz.ActionWorkersWrite, scopeServer}},
	"RemoveWorker":       {{extauthz.ActionWorkersWrite, scopeServer}},
}
