// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/gitsync"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pmezard/go-difflib/difflib"
)

// dagu_sync publishes, pulls, and discards the git sync changes of a
// namespace. A publish names each item at the revision the caller read:
//
//	dagu_change apply ──▶ git.items [{id, revision}]
//	dagu_sync publish items=[{id, revision}] ──▶ one commit, or none
//
// A file changed since its revision was read refuses the call, and a
// conflict publishes only with resolves set to its remote commit.

const (
	toolSync = "dagu_sync"

	syncActionPublish = "publish"
	syncActionPull    = "pull"
	syncActionDiscard = "discard"

	syncModePreview = "preview"
	syncModeApply   = "apply"

	syncFieldAction   = "action"
	syncFieldMode     = "mode"
	syncFieldItems    = "items"
	syncFieldMessage  = "message"
	syncFieldID       = "id"
	syncFieldRevision = "revision"
	syncFieldResolves = "resolves"
	// syncFieldStatus and syncFieldKind are fields of the items that
	// dagu_change and dagu_read return, which an item may carry and the
	// call ignores, so those items pass as they are.
	syncFieldStatus = "status"
	syncFieldKind   = "kind"

	syncErrorUnauthenticated     = "unauthenticated"
	syncErrorUnauthorized        = "unauthorized"
	syncErrorInvalidToolInput    = "invalid_tool_input"
	syncErrorResourceNotFound    = "resource_not_found"
	syncErrorResourceUnavailable = "resource_unavailable"
	syncErrorInternal            = "internal_error"
	syncErrorSyncOff             = "sync_off"
	syncErrorPushOff             = "push_off"
	syncErrorPullPending         = "pull_pending"
	syncErrorStaleRevision       = "stale_revision"
	syncErrorConflict            = "conflict"
	syncErrorRemoteAhead         = "remote_ahead"
	syncErrorPushRejected        = "push_rejected"

	// syncMaxItems bounds the items of one call.
	syncMaxItems = 500
	// syncPreviewDiffBudget bounds the unified diff a preview returns.
	syncPreviewDiffBudget = 64 << 10
	// syncStatusPageSize is the default and largest page of target=sync.
	syncStatusPageSize = 50
)

// syncReceiptWait bounds how long the git field of a change waits for a git
// sync operation in progress, such as a pull from a slow remote, since the
// change itself is already applied.
const syncReceiptWait = 5 * time.Second

type syncInput struct {
	Action    string
	Mode      string
	Items     []gitsync.ItemRevision
	Message   string
	Namespace string
}

func (input syncInput) ref() namespaceRef {
	return namespaceRef{name: input.Namespace}
}

type syncToolError struct {
	Code    string
	Message string
	Action  string
	Mode    string
	Field   string
	Details map[string]any
}

func (e *syncToolError) Error() string {
	return e.Message
}

func syncToolInputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"action": {
				"type": "string",
				"enum": ["publish", "pull", "discard"],
				"description": "publish commits the listed items in one commit and pushes it. pull pulls the branch, as the git sync page does. discard restores the listed items from the branch: the remote version of a conflict, the version synced last otherwise."
			},
			"mode": {
				"type": "string",
				"enum": ["preview", "apply"],
				"description": "Defaults to preview, which changes nothing: publish previews the commit and its diff, pull lists the items the remote changed, discard shows what each item would become. Send mode=apply to act."
			},
			"items": {
				"type": "array",
				"minItems": 1,
				"maxItems": 500,
				"description": "Required for publish and discard; not taken by pull. Each item names an ID and the revision you read, from the git field of a dagu_change result or from dagu_read target=sync or sync_item. A missing item has the revision deleted, and publish deletes it. A file changed since its revision was read refuses the call with stale_revision.",
				"items": {
					"type": "object",
					"properties": {
						"id": {"type": "string", "description": "Sync item ID, such as etl or wiki/runbook."},
						"revision": {"type": "string", "description": "The revision you read."},
						"resolves": {"type": "string", "description": "publish only: for an item in conflict, the remoteCommit you merged with. Refused for an item without a conflict."},
						"status": {"type": "string", "description": "Ignored, so the items of dagu_change and dagu_read pass as they are."},
						"kind": {"type": "string", "description": "Ignored, so the items of dagu_change and dagu_read pass as they are."}
					},
					"required": ["id", "revision"],
					"additionalProperties": false
				}
			},
			"message": {
				"type": "string",
				"description": "Commit message. Required for publish; not taken by pull or discard. The server appends Dagu-Actor and Dagu-Via trailers, which the message may not hold."
			}
		},
		"required": ["action"],
		"additionalProperties": false
	}`)
}

func syncToolDescription(namespaces bool) string {
	return "Publish, pull, or discard git sync changes. publish commits the listed items, at the revisions you read, in one commit and pushes it, or changes nothing: " +
		"writes, renames, and deletes go together, a file changed since its revision was read is refused, and a conflict publishes only with resolves set to its remote commit. " +
		"A push reaches every server that pulls the branch. Use mode=preview, the default, before mode=apply." +
		namespacesToolDescription(namespaces, toolSync)
}

func (svc *Service) syncTool(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
	raw := json.RawMessage(nil)
	if req != nil && req.Params != nil {
		raw = req.Params.Arguments
	}
	input, inputErr := parseSyncToolInput(raw, svc.namespacesEnabled())
	if inputErr != nil {
		return syncErrorResult(inputErr), nil
	}

	scoped, scopeErr := svc.inNamespace(ctx, input.ref())
	result, output, err := auditToolCall(scoped, svc.api, req, toolSync, syncAuditMetadata(input), func(ctx context.Context) (*mcpsdk.CallToolResult, map[string]any, error) {
		if scopeErr != nil {
			return nil, nil, scopeErr
		}
		if err := svc.requireAPI(); err != nil {
			return nil, nil, err
		}
		return svc.syncToolImpl(ctx, input)
	})
	if err != nil {
		return syncErrorResult(classifySyncToolError(input, err)), nil
	}
	if input.Namespace != "" {
		output[fieldNamespace] = input.Namespace
	}
	result.StructuredContent = output
	return result, nil
}

func (svc *Service) syncToolImpl(ctx context.Context, input syncInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	api := svc.apiIn(ctx)
	output := map[string]any{
		"action":  input.Action,
		"mode":    input.Mode,
		"applied": input.Mode == syncModeApply,
	}
	switch {
	case input.Action == syncActionPublish && input.Mode == syncModePreview:
		plan, message, err := api.PlanSyncChanges(ctx, frontendapi.SyncChanges{Items: input.Items, Message: input.Message})
		if err != nil {
			return nil, nil, err
		}
		return publishPreviewResult(plan, message, output)
	case input.Action == syncActionPublish:
		result, err := api.PublishSyncChanges(ctx, frontendapi.SyncChanges{Items: input.Items, Message: input.Message})
		if err != nil {
			return nil, nil, err
		}
		return publishResult(result, output)
	case input.Action == syncActionPull && input.Mode == syncModePreview:
		preview, err := api.PreviewSyncPull(ctx)
		if err != nil {
			return nil, nil, err
		}
		return pullPreviewResult(preview, output)
	case input.Action == syncActionPull:
		result, err := api.PullSyncData(ctx)
		if err != nil {
			return nil, nil, err
		}
		output["synced"] = nonNilStrings(result.Synced)
		output["deleted"] = nonNilStrings(result.Deleted)
		output["conflicts"] = nonNilStrings(result.Conflicts)
		if result.InventoriesUpdated {
			output["inventoriesUpdated"] = true
		}
		if len(result.Suspended) > 0 {
			output["suspended"] = result.Suspended
		}
		if len(result.NotSuspended) > 0 {
			output["notSuspended"] = result.NotSuspended
		}
		if len(result.LeftWebhooks) > 0 {
			output["leftWebhooks"] = result.LeftWebhooks
		}
		text := result.Message
		if text == "" {
			text = "Pull finished."
		}
		if len(result.Conflicts) > 0 {
			text += " Read each conflict with dagu_read target=sync_item, then merge and publish it with resolves, or discard it."
		}
		return resultWithLinks(text), output, nil
	default:
		planned, err := api.DiscardSyncItems(ctx, input.Items, input.Mode == syncModePreview)
		if err != nil {
			return nil, nil, err
		}
		return discardResult(planned, output, input.Mode == syncModePreview)
	}
}

func publishPreviewResult(plan *gitsync.ChangePlan, message string, output map[string]any) (*mcpsdk.CallToolResult, map[string]any, error) {
	output["repository"] = plan.Repository
	output["branch"] = plan.Branch
	output["message"] = message
	output["items"] = plannedItemsData(plan.Items)
	diff, truncated := unifiedDiffs(plan.Items)
	output["diff"] = diff
	if truncated {
		output["diffTruncated"] = true
	}
	if plan.RemoteError != "" {
		output["remoteError"] = plan.RemoteError
	} else {
		output["remote"] = map[string]any{
			"commit":       plan.RemoteCommit,
			"behind":       plan.Behind,
			"changedItems": nonNilStrings(plan.RemoteChanged),
		}
	}

	changes := countOperations(plan.Items, gitsync.ItemOperationWrite, gitsync.ItemOperationDelete)
	var text string
	if changes == 0 {
		text = "Every item matches the branch; mode=apply would make no commit."
	} else {
		text = fmt.Sprintf("Publish preview: %d item(s) to commit to %s. Re-run with mode=apply and the same items and message to commit and push.", changes, plan.Branch)
	}
	switch {
	case len(plan.RemoteChanged) > 0:
		text += " The remote changed some of these items since the last pull: pull first, then settle their conflicts."
	case plan.Behind:
		text += " The remote has commits the clone lacks; a publish is refused until you pull."
	case plan.RemoteError != "":
		text += " The remote could not be read: " + plan.RemoteError
	}
	return resultWithLinks(text), output, nil
}

func publishResult(result *gitsync.ChangeResult, output map[string]any) (*mcpsdk.CallToolResult, map[string]any, error) {
	output["repository"] = result.Repository
	output["branch"] = result.Branch
	output["committed"] = result.Committed
	output["items"] = plannedItemsData(result.Items)
	if !result.Committed {
		return resultWithLinks("Every item matches the branch; no commit was made."), output, nil
	}
	output["commit"] = result.Commit
	if commitURL := githubCommitURL(result.Repository, result.Commit); commitURL != "" {
		output["commitUrl"] = commitURL
	}
	changes := countOperations(result.Items, gitsync.ItemOperationWrite, gitsync.ItemOperationDelete)
	return resultWithLinks(fmt.Sprintf("Published %d item(s) to %s as %s.", changes, result.Branch, shortHash(result.Commit))), output, nil
}

func pullPreviewResult(preview *gitsync.PullPreview, output map[string]any) (*mcpsdk.CallToolResult, map[string]any, error) {
	output["repository"] = preview.Repository
	output["branch"] = preview.Branch
	if preview.FirstPull {
		output["firstPull"] = true
		return resultWithLinks("No pull has run yet. mode=apply clones the branch and takes every file on it; read dagu_read target=sync afterwards for any conflicts."), output, nil
	}
	output["headCommit"] = preview.HeadCommit
	output["remoteCommit"] = preview.RemoteCommit
	items := make([]map[string]any, 0, len(preview.Items))
	conflicts := 0
	for _, item := range preview.Items {
		items = append(items, map[string]any{"id": item.ID, "conflict": item.Conflict})
		if item.Conflict {
			conflicts++
		}
	}
	output["items"] = items
	var inventories string
	if preview.InventoriesChange {
		output["inventoriesChange"] = true
		inventories = " It would also change the node inventories to match the branch's inventory file, removing inventories the file lacks."
	}
	if len(items) == 0 && !preview.InventoriesChange {
		return resultWithLinks("The branch has nothing a pull would change."), output, nil
	}
	text := fmt.Sprintf("A pull would change %d item(s)", len(items))
	if conflicts > 0 {
		text += fmt.Sprintf(", %d of them as conflicts with local edits", conflicts)
	}
	return resultWithLinks(text + "." + inventories + " Re-run with mode=apply to pull."), output, nil
}

func discardResult(planned []gitsync.PlannedItem, output map[string]any, preview bool) (*mcpsdk.CallToolResult, map[string]any, error) {
	output["items"] = plannedItemsData(planned)
	restores := countOperations(planned, gitsync.ItemOperationRestore)
	if !preview {
		return resultWithLinks(fmt.Sprintf("Restored %d item(s) from the branch.", restores)), output, nil
	}
	diff, truncated := unifiedDiffs(planned)
	output["diff"] = diff
	if truncated {
		output["diffTruncated"] = true
	}
	return resultWithLinks(fmt.Sprintf("Discard preview: %d item(s) to restore from the branch. Re-run with mode=apply to discard their local changes.", restores)), output, nil
}

func plannedItemsData(items []gitsync.PlannedItem) []map[string]any {
	data := make([]map[string]any, 0, len(items))
	for _, item := range items {
		entry := map[string]any{
			"id":        item.ID,
			"kind":      string(item.Kind),
			"status":    string(item.Status),
			"revision":  item.Revision,
			"operation": string(item.Operation),
		}
		if item.Binary {
			entry["binary"] = true
		}
		data = append(data, entry)
	}
	return data
}

func countOperations(items []gitsync.PlannedItem, operations ...gitsync.ItemOperation) int {
	count := 0
	for _, item := range items {
		if slices.Contains(operations, item.Operation) {
			count++
		}
	}
	return count
}

// unifiedDiffs returns a unified diff of each item that changes, cut at
// syncPreviewDiffBudget, and whether it was cut.
func unifiedDiffs(items []gitsync.PlannedItem) (string, bool) {
	var out strings.Builder
	for _, item := range items {
		if item.Operation == gitsync.ItemOperationUnchanged {
			continue
		}
		var diff string
		switch {
		case item.Binary:
			diff = fmt.Sprintf("Binary item %s: %s\n", item.ID, item.Operation)
		case item.BeforeSize > gitsync.PreviewContentLimit || item.AfterSize > gitsync.PreviewContentLimit:
			diff = fmt.Sprintf("Item %s: %s, too large to diff (%d bytes before, %d after)\n", item.ID, item.Operation, item.BeforeSize, item.AfterSize)
		default:
			from, to := "a/"+item.ID, "b/"+item.ID
			if item.Before == nil {
				from = "/dev/null"
			}
			if item.After == nil {
				to = "/dev/null"
			}
			text, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
				A:        diffLines(item.Before),
				B:        diffLines(item.After),
				FromFile: from,
				ToFile:   to,
				Context:  3,
			})
			if err != nil {
				text = fmt.Sprintf("Item %s: %s (no diff: %v)\n", item.ID, item.Operation, err)
			}
			diff = text
		}
		if out.Len()+len(diff) > syncPreviewDiffBudget {
			return out.String(), true
		}
		out.WriteString(diff)
	}
	return out.String(), false
}

// diffLines splits content into lines that each end with a newline.
func diffLines(content []byte) []string {
	if len(content) == 0 {
		return nil
	}
	lines := strings.SplitAfter(string(content), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	} else {
		lines[len(lines)-1] += "\n\\ No newline at end of file\n"
	}
	return lines
}

// githubCommitURL returns the page of commit on github.com for repository,
// as git sync displays it, or "" for a repository elsewhere.
func githubCommitURL(repository, commit string) string {
	if commit == "" {
		return ""
	}
	rest := repository
	switch {
	case strings.HasPrefix(rest, "git@github.com:"):
		rest = strings.TrimPrefix(rest, "git@github.com:")
	case strings.Contains(rest, "://"):
		parsed, err := url.Parse(rest)
		if err != nil || !strings.EqualFold(parsed.Hostname(), "github.com") {
			return ""
		}
		rest = parsed.Path
	case strings.HasPrefix(rest, "github.com/"):
		rest = strings.TrimPrefix(rest, "github.com/")
	default:
		return ""
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(rest, ".git"), "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return "https://github.com/" + parts[0] + "/" + parts[1] + "/commit/" + commit
}

func shortHash(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// parseSyncToolInput parses the sync tool's arguments. While namespaces
// are on, it takes namespace.
func parseSyncToolInput(raw json.RawMessage, namespaces bool) (syncInput, *syncToolError) {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return syncInput{}, syncInputError("Tool input must be a JSON object.", "")
	}
	if namespaces {
		if msg := aliasLegacyNamespace(fields); msg != "" {
			return syncInput{}, syncInputError(msg, fieldNamespace)
		}
	}

	input := syncInput{Mode: syncModePreview}
	provided := map[string]bool{}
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
		var err *syncToolError
		switch field {
		case syncFieldAction:
			input.Action, err = syncStringField(field, value)
		case syncFieldMode:
			input.Mode, err = syncStringField(field, value)
		case syncFieldMessage:
			input.Message, err = syncStringField(field, value)
		case syncFieldItems:
			input.Items, err = parseSyncItems(value)
		case fieldNamespace:
			if !namespaces {
				err = syncInputError("Unknown field "+field+".", field)
				break
			}
			input.Namespace, err = syncStringField(field, value)
		default:
			err = syncInputError("Unknown field "+field+".", field)
		}
		if err != nil {
			return syncInput{}, err
		}
	}

	switch input.Action {
	case syncActionPublish, syncActionPull, syncActionDiscard:
	case "":
		return syncInput{}, syncInputError("The action field is required: publish, pull, or discard.", syncFieldAction)
	default:
		return syncInput{}, syncInputError("Unsupported action "+strconv.Quote(input.Action)+": use publish, pull, or discard.", syncFieldAction)
	}
	if input.Mode != syncModePreview && input.Mode != syncModeApply {
		return syncInput{}, syncInputError("Unsupported mode "+strconv.Quote(input.Mode)+": use preview or apply.", syncFieldMode)
	}
	switch input.Action {
	case syncActionPull:
		for _, field := range []string{syncFieldItems, syncFieldMessage} {
			if provided[field] {
				return syncInput{}, syncInputError("The "+field+" field does not apply to pull.", field)
			}
		}
	case syncActionDiscard:
		if provided[syncFieldMessage] {
			return syncInput{}, syncInputError("The message field does not apply to discard, which makes no commit.", syncFieldMessage)
		}
		fallthrough
	default:
		if len(input.Items) == 0 {
			return syncInput{}, syncInputError("The items field is required for "+input.Action+": list each item's id and the revision you read.", syncFieldItems)
		}
	}
	if input.Action == syncActionPublish && strings.TrimSpace(input.Message) == "" {
		return syncInput{}, syncInputError("The message field is required for publish: it is the commit message.", syncFieldMessage)
	}
	if input.Action == syncActionDiscard {
		for _, item := range input.Items {
			if item.Resolves != "" {
				return syncInput{}, syncInputError("The resolves field of an item applies only to publish.", syncFieldItems)
			}
		}
	}
	return input, nil
}

func parseSyncItems(value json.RawMessage) ([]gitsync.ItemRevision, *syncToolError) {
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal(value, &raw); err != nil {
		return nil, syncInputError("Field items must be an array of objects with id and revision.", syncFieldItems)
	}
	if len(raw) > syncMaxItems {
		return nil, syncInputError(fmt.Sprintf("Field items lists %d items; at most %d fit in one call.", len(raw), syncMaxItems), syncFieldItems)
	}
	items := make([]gitsync.ItemRevision, 0, len(raw))
	for i, fields := range raw {
		var item gitsync.ItemRevision
		for key, field := range fields {
			var target *string
			switch key {
			case syncFieldID:
				target = &item.ID
			case syncFieldRevision:
				target = &item.Revision
			case syncFieldResolves:
				target = &item.Resolves
			case syncFieldStatus, syncFieldKind:
				continue
			default:
				return nil, syncInputError(fmt.Sprintf("items[%d] has unknown field %s.", i, key), syncFieldItems)
			}
			if err := json.Unmarshal(field, target); err != nil {
				return nil, syncInputError(fmt.Sprintf("items[%d].%s must be a string.", i, key), syncFieldItems)
			}
			*target = strings.TrimSpace(*target)
		}
		if item.ID == "" || item.Revision == "" {
			return nil, syncInputError(fmt.Sprintf("items[%d] needs id and revision.", i), syncFieldItems)
		}
		items = append(items, item)
	}
	return items, nil
}

func syncStringField(field string, value json.RawMessage) (string, *syncToolError) {
	var out string
	if err := json.Unmarshal(value, &out); err != nil {
		return "", syncInputError("Field "+field+" must be a string.", field)
	}
	return strings.TrimSpace(out), nil
}

func syncInputError(message, field string) *syncToolError {
	return &syncToolError{Code: syncErrorInvalidToolInput, Message: message, Field: field}
}

func syncAuditMetadata(input syncInput) toolAuditMetadata {
	ids := make([]string, len(input.Items))
	for i, item := range input.Items {
		ids[i] = item.ID
	}
	return toolAuditMetadata{
		Action:       input.Action,
		ResourceType: "git_sync",
		ResourceID:   strings.Join(ids, ","),
		Attributes: map[string]any{
			"mode":     input.Mode,
			"item_ids": ids,
		},
	}
}

// classifySyncToolError maps err to the error a sync call returns, with
// the step that settles it.
func classifySyncToolError(input syncInput, err error) *syncToolError {
	out := &syncToolError{Code: syncErrorInternal, Message: "Internal MCP sync error.", Action: input.Action, Mode: input.Mode}
	set := func(code, message string) *syncToolError {
		out.Code, out.Message = code, message
		return out
	}

	if syncErr, ok := errors.AsType[*syncToolError](err); ok {
		out.Code, out.Message, out.Field, out.Details = syncErr.Code, syncErr.Message, syncErr.Field, syncErr.Details
		return out
	}
	if stale, ok := errors.AsType[*gitsync.StaleRevisionError](err); ok {
		items := make([]map[string]any, len(stale.Items))
		for i, item := range stale.Items {
			items[i] = map[string]any{"id": item.ID, "status": string(item.Status), "revision": item.Revision}
		}
		out.Details = map[string]any{"items": items}
		return set(syncErrorStaleRevision, stale.Error()+
			". Nothing changed. Read each with dagu_read target=sync_item, check what changed, then call again with the current revisions.")
	}
	if conflict, ok := errors.AsType[*gitsync.ConflictError](err); ok {
		out.Details = map[string]any{
			"item":          conflict.DAGID,
			"remoteCommit":  conflict.RemoteCommit,
			"remoteAuthor":  conflict.RemoteAuthor,
			"remoteMessage": conflict.RemoteMessage,
		}
		return set(syncErrorConflict, fmt.Sprintf(
			"Item %s conflicts with remote commit %s. Read dagu_read target=sync_item item=%s for its base, local, and remote versions, "+
				"write the merge with dagu_change, and publish it with its new revision and resolves=%s. Or discard it to take the remote version.",
			conflict.DAGID, shortHash(conflict.RemoteCommit), conflict.DAGID, conflict.RemoteCommit))
	}
	if ahead, ok := errors.AsType[*gitsync.RemoteAheadError](err); ok {
		out.Details = map[string]any{"remoteCommit": ahead.RemoteCommit}
		return set(syncErrorRemoteAhead, "The branch has commits the clone lacks, so the push was refused and nothing changed. "+
			"Call dagu_sync action=pull, then send the same call again; an item the remote changed becomes a conflict.")
	}
	if rejected, ok := errors.AsType[*gitsync.PushRejectedError](err); ok {
		return set(syncErrorPushRejected, rejected.Error()+". Nothing changed. A protected branch needs another way to land changes.")
	}
	switch {
	case errors.Is(err, gitsync.ErrNotEnabled):
		return set(syncErrorSyncOff, "Git sync is off for this namespace: an admin sets its repository and turns it on in the git sync settings.")
	case errors.Is(err, gitsync.ErrPushDisabled):
		return set(syncErrorPushOff, "Publishing is off: push is disabled in the git sync settings, which an admin changes.")
	case errors.Is(err, gitsync.ErrPathPullPending):
		return set(syncErrorPullPending, err.Error())
	case errors.Is(err, gitsync.ErrRepoNotCloned):
		return set(syncErrorPullPending, "Git sync has not pulled the branch yet. Call dagu_sync action=pull, then send the same call again.")
	case gitsync.IsDAGNotFound(err):
		return set(syncErrorResourceNotFound, err.Error()+". Read dagu_read target=sync for the pending items.")
	case errors.Is(err, gitsync.ErrAuthFailed), errors.Is(err, gitsync.ErrNetworkError):
		return set(syncErrorResourceUnavailable, err.Error()+". Check the repository and credentials in the git sync settings.")
	}
	if _, ok := errors.AsType[*gitsync.ValidationError](err); ok || gitsync.IsInvalidDAGID(err) {
		return set(syncErrorInvalidToolInput, err.Error())
	}
	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok {
		out.Message = apiErr.Message
		switch apiErr.HTTPStatus {
		case http.StatusUnauthorized:
			out.Code = syncErrorUnauthenticated
		case http.StatusForbidden:
			out.Code = syncErrorUnauthorized
		case http.StatusBadRequest:
			out.Code = syncErrorInvalidToolInput
		case http.StatusNotFound:
			out.Code = syncErrorResourceNotFound
		default:
			out.Code = syncErrorResourceUnavailable
		}
		return out
	}
	if err != nil {
		out.Message = err.Error()
	}
	return out
}

func syncErrorResult(err *syncToolError) *mcpsdk.CallToolResult {
	output := map[string]any{
		"code":    err.Code,
		"message": err.Message,
	}
	if err.Action != "" {
		output["action"] = err.Action
	}
	if err.Mode != "" {
		output["mode"] = err.Mode
	}
	if err.Field != "" {
		output["field"] = err.Field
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

// readSyncStatus returns the git sync state of the namespace ctx addresses,
// with a page of the items that are not synced, each with its revision.
func (svc *Service) readSyncStatus(ctx context.Context, cursor string, limit int) (map[string]any, error) {
	api := svc.apiIn(ctx)
	status, err := api.SyncStatusData(ctx)
	if err != nil {
		return nil, syncReadError(readTargetSync, err)
	}
	data := map[string]any{"enabled": status.Enabled}
	if !status.Enabled {
		return data, nil
	}
	data["repository"] = status.Repository
	data["branch"] = status.Branch
	data["summary"] = string(status.Summary)
	data["counts"] = status.Counts
	if status.LastSyncAt != nil {
		data["lastSyncAt"] = status.LastSyncAt
	}
	if status.LastSyncCommit != "" {
		data["lastSyncCommit"] = status.LastSyncCommit
	}
	if status.LastError != nil {
		data["lastError"] = *status.LastError
	}
	if status.PendingPath != "" {
		data["pendingPath"] = status.PendingPath
	}

	var pending []string
	for id, item := range status.Items {
		if item != nil && item.Status != gitsync.StatusSynced {
			pending = append(pending, id)
		}
	}
	sort.Strings(pending)
	// The cursor is the last ID of the page before, so a page starts after
	// it even when items before it were published since.
	offset := sort.Search(len(pending), func(i int) bool { return pending[i] > cursor })
	if limit <= 0 || limit > syncStatusPageSize {
		limit = syncStatusPageSize
	}
	end := min(offset+limit, len(pending))
	views, err := api.SyncItemRevisionsData(ctx, pending[offset:end])
	if err != nil {
		return nil, syncReadError(readTargetSync, err)
	}
	items := make([]map[string]any, 0, len(views))
	for _, view := range views {
		items = append(items, map[string]any{
			"id":       view.ID,
			"kind":     string(view.Kind),
			"status":   string(view.Status),
			"revision": view.Revision,
		})
	}
	data["items"] = items
	if end < len(pending) {
		data["nextCursor"] = pending[end-1]
	}
	return data, nil
}

// readSyncItem returns one sync item's revision and its local, remote, and,
// for a conflict, base versions.
func (svc *Service) readSyncItem(ctx context.Context, itemID string) (map[string]any, error) {
	diff, err := svc.apiIn(ctx).SyncItemDiffData(ctx, itemID)
	if err != nil {
		return nil, syncReadError(readTargetSyncItem, err)
	}
	status := diff.Status
	if diff.Conflict {
		// A deletion in conflict publishes only with resolves, as a
		// conflict does, and target=sync lists it as one.
		status = gitsync.StatusConflict
	}
	data := map[string]any{
		"id":       diff.ItemID,
		"kind":     string(diff.Kind),
		"status":   string(status),
		"revision": diff.Revision,
	}
	if diff.RemoteCommit != "" {
		data["remoteCommit"] = diff.RemoteCommit
	}
	if diff.RemoteAuthor != "" {
		data["remoteAuthor"] = diff.RemoteAuthor
	}
	if diff.RemoteMessage != "" {
		data["remoteMessage"] = diff.RemoteMessage
	}
	if diff.RemoteDeleted {
		data["remoteDeleted"] = true
	}
	if diff.LocalExecutable != nil {
		data["localExecutable"] = *diff.LocalExecutable
	}
	if diff.RemoteExecutable != nil {
		data["remoteExecutable"] = *diff.RemoteExecutable
	}
	if diff.Binary {
		data["binary"] = true
		if diff.LocalSize != nil {
			data["localSize"] = *diff.LocalSize
		}
		if diff.RemoteSize != nil {
			data["remoteSize"] = *diff.RemoteSize
		}
		return data, nil
	}
	if diff.Status != gitsync.StatusMissing {
		data["local"] = diff.LocalContent
	}
	if diff.Status != gitsync.StatusUntracked && !diff.RemoteDeleted {
		data["remote"] = diff.RemoteContent
	}
	if diff.BaseContent != nil {
		data["base"] = *diff.BaseContent
	}
	return data, nil
}

// syncReadError returns err as the error of a read of target, naming the
// step that settles it where git sync gives one.
func syncReadError(target string, err error) error {
	code, message := "", err.Error()
	switch {
	case errors.Is(err, gitsync.ErrNotEnabled):
		code, message = readErrorResourceUnavailable, "Git sync is off for this namespace: an admin sets its repository and turns it on in the git sync settings."
	case gitsync.IsDAGNotFound(err):
		code, message = readErrorResourceNotFound, message+". Read dagu_read target=sync for the pending items."
	case gitsync.IsInvalidDAGID(err):
		code = readErrorInvalidToolInput
	case errors.Is(err, gitsync.ErrAuthFailed), errors.Is(err, gitsync.ErrNetworkError):
		code = readErrorResourceUnavailable
	default:
		return err
	}
	field := ""
	if target == readTargetSyncItem && code != readErrorResourceUnavailable {
		field = readFieldItem
	}
	return &readToolError{Code: code, Message: message, Target: target, Field: field}
}

// syncSkip holds the items under a folder that were missing before a
// change of it, which its git field leaves out, so that it does not publish
// another writer's earlier deletion there. err is why they could not be
// read.
type syncSkip struct {
	missing map[string]bool
	err     error
}

// missingSyncItems reads the items at refs whose files are missing before a
// change, deletions in conflict included.
func (svc *Service) missingSyncItems(ctx context.Context, refs ...frontendapi.SyncItemRef) *syncSkip {
	views, err := svc.receiptItems(ctx, refs)
	skip := &syncSkip{missing: map[string]bool{}, err: err}
	for _, view := range views {
		if view.Revision == gitsync.RevisionDeleted {
			skip.missing[view.ID] = true
		}
	}
	return skip
}

// changeGitData returns the git field of a dagu_change apply that wrote or
// removed the items at refs: their IDs, revisions, and statuses, without
// the items of skip that are still missing. It returns nil while git sync
// is off or hidden from the caller, and the error text when the items, or
// those of skip, cannot be read, since the change itself was applied.
func (svc *Service) changeGitData(ctx context.Context, skip *syncSkip, refs ...frontendapi.SyncItemRef) map[string]any {
	views, err := svc.receiptItems(ctx, refs)
	if err == nil && skip != nil {
		err = skip.err
	}
	if errors.Is(err, gitsync.ErrNotEnabled) {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return map[string]any{"error": "Git sync is busy with another operation, such as a pull; read the items with dagu_read target=sync once it finishes."}
	}
	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok &&
		(apiErr.HTTPStatus == http.StatusUnauthorized || apiErr.HTTPStatus == http.StatusForbidden) {
		return nil
	}
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	items := make([]map[string]any, 0, len(views))
	for _, view := range views {
		if view.Status == gitsync.StatusSynced || (skip != nil && skip.missing[view.ID] && view.Revision == gitsync.RevisionDeleted) {
			continue
		}
		items = append(items, map[string]any{
			"id":       view.ID,
			"revision": view.Revision,
			"status":   string(view.Status),
		})
	}
	return map[string]any{"items": items}
}

// receiptItems reads the sync items at refs for the git field of a change,
// waiting at most syncReceiptWait for a git sync operation in progress.
func (svc *Service) receiptItems(ctx context.Context, refs []frontendapi.SyncItemRef) ([]gitsync.ItemView, error) {
	ctx, cancel := context.WithTimeout(ctx, syncReceiptWait)
	defer cancel()
	return svc.apiIn(ctx).SyncItemsData(ctx, refs)
}

func dagSyncItem(name string) frontendapi.SyncItemRef {
	return frontendapi.SyncItemRef{Kind: gitsync.SyncItemKindDAG, Name: name}
}

// skillSyncItem names the file at rel of skill name, or with tree every
// file of the skill.
func skillSyncItem(name, rel string, tree bool) frontendapi.SyncItemRef {
	if tree {
		return frontendapi.SyncItemRef{Kind: gitsync.SyncItemKindSkill, Name: name, Tree: true}
	}
	return frontendapi.SyncItemRef{Kind: gitsync.SyncItemKindSkill, Name: name + "/" + rel}
}

// syncItem names the Wiki page at path of s, or with tree every page
// under it.
func (s wikiSpace) syncItem(path string, tree bool) frontendapi.SyncItemRef {
	ref := frontendapi.SyncItemRef{Kind: gitsync.SyncItemKindWikiPage, Name: path, Tree: tree}
	if !s.namespace {
		ref.Workspace = s.name
	}
	return ref
}

// syncItems names the Wiki page or folder at path of s with the
// attachments under it, which a rename moves and a deletion removes.
func (s wikiSpace) syncItems(path string, tree bool) []frontendapi.SyncItemRef {
	attachments := s.syncItem(path, true)
	attachments.Kind = gitsync.SyncItemKindWikiPageAsset
	return []frontendapi.SyncItemRef{s.syncItem(path, tree), attachments}
}

// withGitData adds the git field to output, and its hint to text, when the
// change touched items that git sync tracks.
func withGitData(output map[string]any, text string, git map[string]any) string {
	if git == nil {
		return text
	}
	output["git"] = git
	if items, _ := git["items"].([]map[string]any); len(items) > 0 {
		return text + " It is not in git until dagu_sync action=publish commits the items of the git field."
	}
	return text
}
