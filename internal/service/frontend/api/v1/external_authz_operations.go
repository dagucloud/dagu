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
// with "-" as "_", asked on the request's project, or on the server when
// the operation takes no project. A path of a workflow is asked as
// workflows.read or workflows.write on that workflow, and a path of a run
// as runs.read or runs.update on that run.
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
	return externalCheck{extauthz.Action(strings.ReplaceAll(area, "-", "_") + "." + verb), scopeProject}
}

// externalOperations holds the checks the PDP must allow before each REST
// operation runs, for the operations whose checks deriveExternalCheck does
// not give. Operations that need no credential, such as the health check
// and incoming webhooks, are absent: authentication lets them through
// before any check.
var externalOperations = map[string][]externalCheck{
	// Workflows.
	"ListDAGs":              {{extauthz.ActionWorkflowsList, scopeProject}},
	"GetAllDAGLabels":       {{extauthz.ActionWorkflowsList, scopeProject}},
	"GetAllDAGTags":         {{extauthz.ActionWorkflowsList, scopeProject}},
	"GetDAGListActivity":    {{extauthz.ActionWorkflowsList, scopeProject}},
	"GetDAGListMissedSlots": {{extauthz.ActionWorkflowsList, scopeProject}},
	"ListServiceDAGs":       {{extauthz.ActionWorkflowsList, scopeProject}},
	"ListWebhooks":          {{extauthz.ActionWorkflowsList, scopeProject}},

	"SearchDAGs":    {{extauthz.ActionWorkflowsSearch, scopeProject}},
	"SearchDAGFeed": {{extauthz.ActionWorkflowsSearch, scopeProject}},

	"GetDAGDetails":       {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGSpec":          {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"SearchDagMatches":    {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGSettings":      {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGNotifications": {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGIncidents":     {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGWebhook":       {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGWebhookPublic": {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"GetDAGMissedSlots":   {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"ListDAGSlots":        {{extauthz.ActionWorkflowsRead, scopeWorkflow}},
	"PreviewDAGSlot":      {{extauthz.ActionWorkflowsRead, scopeWorkflow}},

	"ValidateDAGSpec": {{extauthz.ActionWorkflowsRead, scopeValidatedWorkflow}},

	"CreateNewDAG": {{extauthz.ActionWorkflowsWrite, scopeNewWorkflow}},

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
	"ListDAGRuns":       {{extauthz.ActionRunsList, scopeProject}},
	"GetDAGRunActivity": {{extauthz.ActionRunsList, scopeProject}},
	"GetDAGRunChanges":  {{extauthz.ActionRunsList, scopeProject}},
	"GetDAGRunNotices":  {{extauthz.ActionRunsList, scopeProject}},
	"ListArtifacts":     {{extauthz.ActionRunsList, scopeProject}},
	"ListBackfills":     {{extauthz.ActionRunsList, scopeProject}},
	"GetBackfill":       {{extauthz.ActionRunsList, scopeProject}},
	"ListBackfillSlots": {{extauthz.ActionRunsList, scopeProject}},

	"GetDAGDAGRunHistory":          {{extauthz.ActionRunsRead, scopeWorkflow}},
	"GetDAGDAGRunDetails":          {{extauthz.ActionRunsRead, scopeWorkflow}},
	"GetDAGRunHistoryAvailability": {{extauthz.ActionRunsRead, scopeWorkflow}},
	"GetDAGRunHistoryEvents":       {{extauthz.ActionRunsRead, scopeWorkflow}},
	"GetDAGRunHistorySamples":      {{extauthz.ActionRunsRead, scopeWorkflow}},

	"ListDAGRunsByName":           {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunDetails":            {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunSpec":               {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunOutputs":            {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunNodeRuns":           {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunArtifacts":          {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunArtifactPreview":    {{extauthz.ActionRunsRead, scopeRun}},
	"DownloadDAGRunArtifact":      {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepAvailability":   {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepEvents":         {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepMessages":       {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepOutputs":        {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunStepSamples":        {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunForeachItems":       {{extauthz.ActionRunsRead, scopeRun}},
	"GetDAGRunForeachItem":        {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRuns":               {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunDetails":         {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunSpec":            {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunNodeRuns":        {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunArtifacts":       {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunArtifactPreview": {{extauthz.ActionRunsRead, scopeRun}},
	"DownloadSubDAGRunArtifact":   {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunStepMessages":    {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunForeachItems":    {{extauthz.ActionRunsRead, scopeRun}},
	"GetSubDAGRunForeachItem":     {{extauthz.ActionRunsRead, scopeRun}},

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

	"DismissBackfill": {{extauthz.ActionRunsStart, scopeProject}},
	"ResumeBackfill":  {{extauthz.ActionRunsStart, scopeProject}},

	"ExecuteDAGRunFromSpec":        {{extauthz.ActionRunsStartSpec, scopeProject}},
	"EnqueueDAGRunFromSpec":        {{extauthz.ActionRunsStartSpec, scopeProject}},
	"PreviewExecuteDAGRunFromSpec": {{extauthz.ActionRunsStartSpec, scopeProject}},

	"StopAllDAGRuns": {{extauthz.ActionRunsStop, scopeWorkflow}},

	"TerminateDAGRun": {{extauthz.ActionRunsStop, scopeRun}},
	"DequeueDAGRun":   {{extauthz.ActionRunsStop, scopeRun}},

	"CancelBackfill": {{extauthz.ActionRunsStop, scopeProject}},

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

	"ListQueues":     {{extauthz.ActionQueuesRead, scopeProject}},
	"GetQueue":       {{extauthz.ActionQueuesRead, scopeProject}},
	"ListQueueItems": {{extauthz.ActionQueuesRead, scopeProject}},

	// Configuration of projects.
	"ListSecrets": {{extauthz.ActionSecretsRead, scopeProject}},
	"GetSecret":   {{extauthz.ActionSecretsRead, scopeProject}},

	"CreateSecret":       {{extauthz.ActionSecretsWrite, scopeProject}},
	"UpdateSecret":       {{extauthz.ActionSecretsWrite, scopeProject}},
	"DeleteSecret":       {{extauthz.ActionSecretsWrite, scopeProject}},
	"EnableSecret":       {{extauthz.ActionSecretsWrite, scopeProject}},
	"DisableSecret":      {{extauthz.ActionSecretsWrite, scopeProject}},
	"WriteSecretVersion": {{extauthz.ActionSecretsWrite, scopeProject}},

	"ListRuntimeProfiles":                {{extauthz.ActionProfilesRead, scopeProject}},
	"GetRuntimeProfile":                  {{extauthz.ActionProfilesRead, scopeProject}},
	"GetGlobalRuntimeProfileDefaults":    {{extauthz.ActionProfilesRead, scopeProject}},
	"GetWorkspaceRuntimeProfileDefaults": {{extauthz.ActionProfilesRead, scopeProject}},

	"CreateRuntimeProfile":                      {{extauthz.ActionProfilesWrite, scopeProject}},
	"CopyRuntimeProfile":                        {{extauthz.ActionProfilesRead, scopeProject}, {extauthz.ActionProfilesWrite, scopeProject}},
	"UpdateRuntimeProfile":                      {{extauthz.ActionProfilesWrite, scopeProject}},
	"DeleteRuntimeProfile":                      {{extauthz.ActionProfilesWrite, scopeProject}},
	"DeleteRuntimeProfileEntry":                 {{extauthz.ActionProfilesWrite, scopeProject}},
	"SetRuntimeProfileSecret":                   {{extauthz.ActionProfilesWrite, scopeProject}},
	"SetRuntimeProfileVariable":                 {{extauthz.ActionProfilesWrite, scopeProject}},
	"UpdateGlobalRuntimeProfileDefaults":        {{extauthz.ActionProfilesWrite, scopeProject}},
	"DeleteGlobalRuntimeProfileDefaultEntry":    {{extauthz.ActionProfilesWrite, scopeProject}},
	"SetGlobalRuntimeProfileDefaultSecret":      {{extauthz.ActionProfilesWrite, scopeProject}},
	"SetGlobalRuntimeProfileDefaultVariable":    {{extauthz.ActionProfilesWrite, scopeProject}},
	"UpdateWorkspaceRuntimeProfileDefaults":     {{extauthz.ActionProfilesWrite, scopeProject}},
	"DeleteWorkspaceRuntimeProfileDefaultEntry": {{extauthz.ActionProfilesWrite, scopeProject}},
	"SetWorkspaceRuntimeProfileDefaultSecret":   {{extauthz.ActionProfilesWrite, scopeProject}},
	"SetWorkspaceRuntimeProfileDefaultVariable": {{extauthz.ActionProfilesWrite, scopeProject}},

	"ListConnections":            {{extauthz.ActionConnectionsRead, scopeProject}},
	"GetConnection":              {{extauthz.ActionConnectionsRead, scopeProject}},
	"GetConnectionAttention":     {{extauthz.ActionConnectionsRead, scopeProject}},
	"GetConnectionAuthorization": {{extauthz.ActionConnectionsRead, scopeProject}},
	"ListConnectionProviders":    {{extauthz.ActionConnectionsRead, scopeProject}},
	"ListConnectionTemplates":    {{extauthz.ActionConnectionsRead, scopeProject}},
	"ListConnectionTools":        {{extauthz.ActionConnectionsRead, scopeProject}},
	"GetConnectionModels":        {{extauthz.ActionConnectionsRead, scopeProject}},
	"ListModelChoices":           {{extauthz.ActionConnectionsRead, scopeProject}, {extauthz.ActionWorkflowsWrite, scopeModelChoicesWorkflow}},
	"ListOAuthApps":              {{extauthz.ActionConnectionsRead, scopeProject}},
	"GetOAuthApp":                {{extauthz.ActionConnectionsRead, scopeProject}},

	"CreateConnection":                {{extauthz.ActionConnectionsWrite, scopeProject}},
	"UpdateConnection":                {{extauthz.ActionConnectionsWrite, scopeProject}},
	"DeleteConnection":                {{extauthz.ActionConnectionsWrite, scopeProject}},
	"ImportConnection":                {{extauthz.ActionConnectionsWrite, scopeProject}},
	"TestConnection":                  {{extauthz.ActionConnectionsWrite, scopeProject}},
	"ReloadConnectionModels":          {{extauthz.ActionConnectionsWrite, scopeProject}},
	"FetchConnectionToken":            {{extauthz.ActionConnectionsWrite, scopeProject}},
	"StartConnectionAuthorization":    {{extauthz.ActionConnectionsWrite, scopeProject}},
	"CompleteConnectionAuthorization": {{extauthz.ActionConnectionsWrite, scopeProject}},
	"ConfirmConnectionAuthorization":  {{extauthz.ActionConnectionsWrite, scopeProject}},
	"CancelConnectionAuthorization":   {{extauthz.ActionConnectionsWrite, scopeProject}},
	"CreateOAuthApp":                  {{extauthz.ActionConnectionsWrite, scopeProject}},
	"UpdateOAuthApp":                  {{extauthz.ActionConnectionsWrite, scopeProject}},
	"DeleteOAuthApp":                  {{extauthz.ActionConnectionsWrite, scopeProject}},

	"CallConnectionTool":       {{extauthz.ActionConnectionsUse, scopeProject}},
	"AnswerConnectionToolCall": {{extauthz.ActionConnectionsUse, scopeProject}},

	"ListNotificationChannels":               {{extauthz.ActionNotificationsRead, scopeProject}},
	"GetNotificationChannel":                 {{extauthz.ActionNotificationsRead, scopeProject}},
	"ListNotificationRoutes":                 {{extauthz.ActionNotificationsRead, scopeProject}},
	"GetGlobalNotificationRoutes":            {{extauthz.ActionNotificationsRead, scopeProject}},
	"GetWorkspaceNotificationRoutes":         {{extauthz.ActionNotificationsRead, scopeProject}},
	"GetNotificationSettings":                {{extauthz.ActionNotificationsRead, scopeProject}},
	"GetNotificationConnection":              {{extauthz.ActionNotificationsRead, scopeProject}},
	"GetNotificationConnectionAuthorization": {{extauthz.ActionNotificationsRead, scopeProject}},

	"CreateNotificationChannel":                   {{extauthz.ActionNotificationsWrite, scopeProject}},
	"UpdateNotificationChannel":                   {{extauthz.ActionNotificationsWrite, scopeProject}},
	"DeleteNotificationChannel":                   {{extauthz.ActionNotificationsWrite, scopeProject}},
	"TestNotificationChannel":                     {{extauthz.ActionNotificationsWrite, scopeProject}},
	"UpdateGlobalNotificationRoutes":              {{extauthz.ActionNotificationsWrite, scopeProject}},
	"UpdateWorkspaceNotificationRoutes":           {{extauthz.ActionNotificationsWrite, scopeProject}},
	"UpdateNotificationSettings":                  {{extauthz.ActionNotificationsWrite, scopeProject}},
	"CreateNotificationConnection":                {{extauthz.ActionNotificationsWrite, scopeProject}},
	"DeleteNotificationConnection":                {{extauthz.ActionNotificationsWrite, scopeProject}},
	"FetchNotificationConnectionToken":            {{extauthz.ActionNotificationsWrite, scopeProject}},
	"StartNotificationConnectionAuthorization":    {{extauthz.ActionNotificationsWrite, scopeProject}},
	"CompleteNotificationConnectionAuthorization": {{extauthz.ActionNotificationsWrite, scopeProject}},
	"ConfirmNotificationConnectionAuthorization":  {{extauthz.ActionNotificationsWrite, scopeProject}},
	"CancelNotificationConnectionAuthorization":   {{extauthz.ActionNotificationsWrite, scopeProject}},

	"ListIncidentPolicies":         {{extauthz.ActionIncidentsRead, scopeProject}},
	"GetGlobalIncidentPolicies":    {{extauthz.ActionIncidentsRead, scopeProject}},
	"GetWorkspaceIncidentPolicies": {{extauthz.ActionIncidentsRead, scopeProject}},
	"ListIncidentProviders":        {{extauthz.ActionIncidentsRead, scopeProject}},
	"GetIncidentProvider":          {{extauthz.ActionIncidentsRead, scopeProject}},

	"UpdateGlobalIncidentPolicies":    {{extauthz.ActionIncidentsWrite, scopeProject}},
	"UpdateWorkspaceIncidentPolicies": {{extauthz.ActionIncidentsWrite, scopeProject}},
	"CreateIncidentProvider":          {{extauthz.ActionIncidentsWrite, scopeProject}},
	"UpdateIncidentProvider":          {{extauthz.ActionIncidentsWrite, scopeProject}},
	"DeleteIncidentProvider":          {{extauthz.ActionIncidentsWrite, scopeProject}},
	"TestIncidentProvider":            {{extauthz.ActionIncidentsWrite, scopeProject}},

	"GetBaseConfig":          {{extauthz.ActionBaseConfigRead, scopeProject}},
	"GetWorkspaceBaseConfig": {{extauthz.ActionBaseConfigRead, scopeProject}},

	"UpdateBaseConfig":          {{extauthz.ActionBaseConfigWrite, scopeProject}},
	"UpdateWorkspaceBaseConfig": {{extauthz.ActionBaseConfigWrite, scopeProject}},

	"GetSyncStatus":   {{extauthz.ActionSyncRead, scopeProject}},
	"GetSyncConfig":   {{extauthz.ActionSyncRead, scopeProject}},
	"GetSyncItemDiff": {{extauthz.ActionSyncRead, scopeProject}},

	"UpdateSyncConfig":       {{extauthz.ActionSyncWrite, scopeProject}},
	"SyncPull":               {{extauthz.ActionSyncWrite, scopeProject}},
	"SyncPublishAll":         {{extauthz.ActionSyncWrite, scopeProject}},
	"SyncCleanup":            {{extauthz.ActionSyncWrite, scopeProject}},
	"SyncDeleteBatch":        {{extauthz.ActionSyncWrite, scopeProject}},
	"SyncDeleteMissing":      {{extauthz.ActionSyncWrite, scopeProject}},
	"SyncTestConnection":     {{extauthz.ActionSyncWrite, scopeProject}},
	"PublishSyncItem":        {{extauthz.ActionSyncWrite, scopeProject}},
	"DiscardSyncItemChanges": {{extauthz.ActionSyncWrite, scopeProject}},
	"DeleteSyncItem":         {{extauthz.ActionSyncWrite, scopeProject}},
	"ForgetSyncItem":         {{extauthz.ActionSyncWrite, scopeProject}},
	"MoveSyncItem":           {{extauthz.ActionSyncWrite, scopeProject}},

	"ListWikiPages":              {{extauthz.ActionWikiRead, scopeProject}},
	"GetWikiPage":                {{extauthz.ActionWikiRead, scopeProject}},
	"ListWikiPageBacklinks":      {{extauthz.ActionWikiRead, scopeProject}},
	"ListWikiPageRevisions":      {{extauthz.ActionWikiRead, scopeProject}},
	"GetWikiPageRevision":        {{extauthz.ActionWikiRead, scopeProject}},
	"DownloadWikiPageAttachment": {{extauthz.ActionWikiRead, scopeProject}},
	"SearchWikiPages":            {{extauthz.ActionWikiRead, scopeProject}},
	"SearchWikiPageFeed":         {{extauthz.ActionWikiRead, scopeProject}},
	"SearchWikiPageMatches":      {{extauthz.ActionWikiRead, scopeProject}},

	"CreateWikiPage":           {{extauthz.ActionWikiWrite, scopeProject}},
	"UpdateWikiPage":           {{extauthz.ActionWikiWrite, scopeProject}},
	"RenameWikiPage":           {{extauthz.ActionWikiWrite, scopeProject}},
	"DeleteWikiPage":           {{extauthz.ActionWikiWrite, scopeProject}},
	"DeleteWikiPageBatch":      {{extauthz.ActionWikiWrite, scopeProject}},
	"UploadWikiPageAttachment": {{extauthz.ActionWikiWrite, scopeProject}},

	"ListViews": {{extauthz.ActionViewsRead, scopeProject}},
	"GetView":   {{extauthz.ActionViewsRead, scopeProject}},

	"CreateView": {{extauthz.ActionViewsWrite, scopeProject}},
	"UpdateView": {{extauthz.ActionViewsWrite, scopeProject}},
	"DeleteView": {{extauthz.ActionViewsWrite, scopeProject}},

	"ListSkills":     {{extauthz.ActionSkillsRead, scopeProject}},
	"GetSkill":       {{extauthz.ActionSkillsRead, scopeProject}},
	"GetSkillFile":   {{extauthz.ActionSkillsRead, scopeProject}},
	"DownloadSkill":  {{extauthz.ActionSkillsRead, scopeProject}},
	"DownloadSkills": {{extauthz.ActionSkillsRead, scopeProject}},

	"UpdateSkill":     {{extauthz.ActionSkillsWrite, scopeProject}},
	"ImportSkill":     {{extauthz.ActionSkillsWrite, scopeProject}},
	"DeleteSkill":     {{extauthz.ActionSkillsWrite, scopeProject}},
	"PutSkillFile":    {{extauthz.ActionSkillsWrite, scopeProject}},
	"DeleteSkillFile": {{extauthz.ActionSkillsWrite, scopeProject}},

	"ListInventories":         {{extauthz.ActionInventoriesRead, scopeProject}},
	"GetInventory":            {{extauthz.ActionInventoriesRead, scopeProject}},
	"ListInventoryNodes":      {{extauthz.ActionInventoriesRead, scopeProject}},
	"GetInventoryNode":        {{extauthz.ActionInventoriesRead, scopeProject}},
	"ListInventoryNodeLabels": {{extauthz.ActionInventoriesRead, scopeProject}},

	"CreateInventory":              {{extauthz.ActionInventoriesWrite, scopeProject}},
	"ReplaceInventory":             {{extauthz.ActionInventoriesWrite, scopeProject}},
	"DeleteInventory":              {{extauthz.ActionInventoriesWrite, scopeProject}},
	"ImportInventories":            {{extauthz.ActionInventoriesWrite, scopeProject}},
	"AddInventoryNode":             {{extauthz.ActionInventoriesWrite, scopeProject}},
	"PutInventoryNode":             {{extauthz.ActionInventoriesWrite, scopeProject}},
	"DeleteInventoryNode":          {{extauthz.ActionInventoriesWrite, scopeProject}},
	"TestNewInventoryNode":         {{extauthz.ActionInventoriesWrite, scopeProject}},
	"TestInventoryNodeConnections": {{extauthz.ActionInventoriesWrite, scopeProject}},
	"TrustInventoryNodeHostKeys":   {{extauthz.ActionInventoriesWrite, scopeProject}},
	"ForgetWorkerNode":             {{extauthz.ActionInventoriesWrite, scopeProject}},

	"ListCalendars":   {{extauthz.ActionCalendarsRead, scopeProject}},
	"GetCalendar":     {{extauthz.ActionCalendarsRead, scopeProject}},
	"PreviewCalendar": {{extauthz.ActionCalendarsRead, scopeProject}},

	"CreateCalendar": {{extauthz.ActionCalendarsWrite, scopeProject}},
	"UpdateCalendar": {{extauthz.ActionCalendarsWrite, scopeProject}},
	"DeleteCalendar": {{extauthz.ActionCalendarsWrite, scopeProject}},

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

	"ListProjects":               {{extauthz.ActionProjectsRead, scopeServer}},
	"GetProjectsMigrationReport": {{extauthz.ActionProjectsRead, scopeServer}},

	"CreateProject":             {{extauthz.ActionProjectsWrite, scopeServer}},
	"UpdateProject":             {{extauthz.ActionProjectsWrite, scopeServer}},
	"DeleteProject":             {{extauthz.ActionProjectsWrite, scopeServer}},
	"RestoreUnattachedProject":  {{extauthz.ActionProjectsWrite, scopeServer}},
	"DeleteUnattachedStateDirs": {{extauthz.ActionProjectsWrite, scopeServer}},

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

	"CreateWorkerInvite": {{extauthz.ActionWorkersWrite, scopeServer}},
	"DeleteWorkerInvite": {{extauthz.ActionWorkersWrite, scopeServer}},
	"RemoveWorker":       {{extauthz.ActionWorkersWrite, scopeServer}},
}
