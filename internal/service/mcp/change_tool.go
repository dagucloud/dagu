// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/webhookfilter"
	"github.com/dagucloud/dagu/v2/internal/wiki"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	changeModePreview = "preview"
	changeModeApply   = "apply"

	changeTypeUpsertDAG        = "upsert_dag"
	changeTypeRenameDAG        = "rename_dag"
	changeTypeDeleteDAG        = "delete_dag"
	changeTypeSetDAGProfile    = "set_dag_profile"
	changeTypeClearDAGProfile  = "clear_dag_profile"
	changeTypeSetWebhookFilter = "set_webhook_filter"
	changeTypeUpsertWikiPage   = "upsert_wiki_page"
	changeTypeRenameWikiPage   = "rename_wiki_page"
	changeTypeDeleteWikiPage   = "delete_wiki_page"
	changeTypeUpsertSkill      = "upsert_skill"
	changeTypeDeleteSkill      = "delete_skill"
	changeTypeUpsertSkillFile  = "upsert_skill_file"
	changeTypeDeleteSkillFile  = "delete_skill_file"

	legacyChangeTypeUpsertDoc = "upsert_doc"
	legacyChangeTypeRenameDoc = "rename_doc"
	legacyChangeTypeDeleteDoc = "delete_doc"

	changeErrorUnauthenticated       = "unauthenticated"
	changeErrorUnauthorized          = "unauthorized"
	changeErrorInvalidToolInput      = "invalid_tool_input"
	changeErrorUnsupportedChangeMode = "unsupported_change_mode"
	changeErrorUnsupportedChangeType = "unsupported_change_type"
	changeErrorResourceNotFound      = "resource_not_found"
	changeErrorConflict              = "conflict"
	changeErrorResourceUnavailable   = "resource_unavailable"
	changeErrorInternal              = "internal_error"
	changeFieldMode                  = "mode"
	changeFieldType                  = "type"
	changeFieldName                  = "name"
	changeFieldNewName               = "newName"
	changeFieldSpec                  = "spec"
	changeFieldProfile               = "profile"
	changeFieldJQFilter              = "jqFilter"
	changeFieldWorkspace             = "workspace"
	changeFieldPath                  = "path"
	changeFieldContent               = "content"
	changeFieldNewPath               = "newPath"
)

type changeToolError struct {
	Code        string
	Message     string
	Mode        string
	Type        string
	DAGName     string
	SkillName   string
	Workspace   string
	Path        string
	Field       string
	DAGURI      string
	WikiPageURI string
	Details     map[string]any
}

func (e *changeToolError) Error() string {
	return e.Message
}

// changeToolInputSchema stays flat, without root-level oneOf/anyOf/allOf,
// because some MCP clients (such as ChatGPT's connector) drop arguments outside
// a root combinator branch. validateChangeInput enforces the per-type fields
// that the descriptions list.
func changeToolInputSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"mode": {
				"type": "string",
				"enum": ["preview", "apply"],
				"description": "Change execution mode. Defaults to preview."
			},
			"type": {
				"type": "string",
				"enum": ["upsert_dag", "rename_dag", "delete_dag", "set_dag_profile", "clear_dag_profile", "set_webhook_filter", "upsert_wiki_page", "rename_wiki_page", "delete_wiki_page", "upsert_skill", "delete_skill", "upsert_skill_file", "delete_skill_file"],
				"description": "Change type. Defaults to upsert_dag. mode and type are accepted for every change type; mode defaults to preview, so send mode=apply to write. Required fields per type: upsert_dag: name, spec. rename_dag: type, name, newName. delete_dag: type, name. set_dag_profile: type, name, profile. clear_dag_profile: type, name. set_webhook_filter: type, name, jqFilter. upsert_wiki_page: type, workspace, path, content. rename_wiki_page: type, workspace, path, newPath. delete_wiki_page: type, workspace, path. upsert_skill: type, name, content. delete_skill: type, name. upsert_skill_file: type, name, path, content. delete_skill_file: type, name, path. Any other field is rejected for that change type."
			},
			"name": {
				"type": "string",
				"description": "Target DAG name. Required for upsert_dag, rename_dag, delete_dag, set_dag_profile, clear_dag_profile and set_webhook_filter. For upsert_skill, delete_skill, upsert_skill_file and delete_skill_file, the skill name, which they require."
			},
			"spec": {
				"type": "string",
				"description": "DAG YAML document to validate and optionally store. Required for upsert_dag."
			},
			"newName": {
				"type": "string",
				"description": "Destination DAG name. Required for rename_dag."
			},
			"jqFilter": {
				"type": "string",
				"description": "Required for set_webhook_filter. Restricted jq on the full JSON body (4096 bytes max for the filter). A static field can pipe to one of contains, startswith, endswith or test with literal strings. test uses Go regexp with optional flag i. Missing and non-string inputs do not match string predicates. Send an empty string to clear."
			},
			"profile": {
				"type": "string",
				"description": "Runtime profile name. Required for set_dag_profile."
			},
			"workspace": {
				"type": "string",
				"description": "Wiki workspace: default or a named workspace. Required for upsert_wiki_page, rename_wiki_page and delete_wiki_page."
			},
			"path": {
				"type": "string",
				"description": "Wiki page or directory path without .md. Required for upsert_wiki_page, rename_wiki_page and delete_wiki_page. For upsert_skill_file and delete_skill_file, the path of a file of the skill, such as references/guide.md, which they require."
			},
			"content": {
				"type": "string",
				"description": "Full Markdown content. Required for upsert_wiki_page; empty content is allowed. Required for upsert_skill, the whole SKILL.md with its front matter, and for upsert_skill_file, the whole text of the file."
			},
			"newPath": {
				"type": "string",
				"description": "Destination Wiki page or directory path. Required for rename_wiki_page."
			}
		},
		"additionalProperties": false
	}`)
}

func (svc *Service) changeTool(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
	raw := json.RawMessage(nil)
	if req != nil && req.Params != nil {
		raw = req.Params.Arguments
	}

	input, changeErr := parseChangeToolInput(raw, svc.namespacesEnabled())
	if changeErr != nil {
		return changeErrorResult(changeErr), nil
	}

	scoped, scopeErr := svc.inNamespace(ctx, input.ref())
	result, output, err := auditToolCall(scoped, svc.api, req, toolChange, changeAuditMetadata(input), func(ctx context.Context) (*mcpsdk.CallToolResult, map[string]any, error) {
		if scopeErr != nil {
			return nil, nil, scopeErr
		}
		result, output, err := svc.changeToolImpl(ctx, input)
		if err != nil && isDAGChangeType(input.Type) {
			err = svc.explainMissingDAG(ctx, input.Name, err)
		}
		return result, output, err
	})
	if err != nil {
		changeErr := classifyChangeToolError(input, err)
		if changeErr.Details == nil && isDAGNotFound(err) && scopeErr == nil && isDAGChangeType(input.Type) {
			changeErr.Details = svc.didYouMeanDetails(scoped, input.Name)
		}
		return changeErrorResult(changeErr), nil
	}
	input.ref().scopeData(output)
	input.ref().scopeLinks(result)
	result.StructuredContent = output
	return result, nil
}

func (svc *Service) changeToolImpl(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	if err := svc.requireAPI(); err != nil {
		return nil, nil, err
	}
	switch canonicalChangeType(input.Type) {
	case changeTypeUpsertDAG:
		return svc.changeDAG(ctx, input)
	case changeTypeRenameDAG:
		return svc.changeRenameDAG(ctx, input)
	case changeTypeDeleteDAG:
		return svc.changeDeleteDAG(ctx, input)
	case changeTypeSetDAGProfile, changeTypeClearDAGProfile:
		return svc.changeDAGProfile(ctx, input)
	case changeTypeSetWebhookFilter:
		return svc.changeWebhookFilter(ctx, input)
	case changeTypeUpsertWikiPage:
		return svc.changeUpsertWikiPage(ctx, input)
	case changeTypeRenameWikiPage:
		return svc.changeRenameWikiPage(ctx, input)
	case changeTypeDeleteWikiPage:
		return svc.changeDeleteWikiPage(ctx, input)
	case changeTypeUpsertSkill, changeTypeUpsertSkillFile:
		return svc.changeUpsertSkill(ctx, input)
	case changeTypeDeleteSkill:
		return svc.changeDeleteSkill(ctx, input)
	case changeTypeDeleteSkillFile:
		return svc.changeDeleteSkillFile(ctx, input)
	default:
		return nil, nil, errors.New("unsupported change type")
	}
}

func (svc *Service) changeDAG(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	validation, dag, err := svc.validateDAGSpec(ctx, input.Name, input.Spec)
	if err != nil {
		return nil, nil, err
	}

	validationErrors := make([]string, 0, len(validation.Errors))
	validationErrors = append(validationErrors, validation.Errors...)

	output := map[string]any{
		"mode":       input.Mode,
		"type":       input.Type,
		"dagName":    input.Name,
		"valid":      validation.Valid,
		"errors":     validationErrors,
		"applied":    false,
		"references": defaultReferenceURIs(),
		"dagUri":     dagSpecURI(input.Name),
	}
	var warnings []map[string]any
	if validation.Valid && validation.Dag != nil {
		output["dag"] = validation.Dag
		warnings = append(specWarnings(input.Spec, validation.Issues),
			profileScheduleWarnings(dag.Schedule, dag.StopSchedule, dag.RestartSchedule)...)
		if len(warnings) > 0 {
			output["warnings"] = warnings
		}
	}

	if !validation.Valid {
		return resultWithLinks("DAG spec is not valid; no changes were applied.", linkForDAGSpec(input.Name)), output, nil
	}
	if input.Mode == changeModePreview {
		text := withWarnings("DAG spec is valid. Re-run with mode=apply to write it.", warnings)
		return resultWithLinks(text, linkForDAGSpec(input.Name)), output, nil
	}

	created, err := svc.upsertDAG(ctx, input.Name, input.Spec)
	if err != nil {
		return nil, nil, err
	}
	output["applied"] = true
	output["created"] = created
	output["updated"] = !created

	text := withGitData(output, "DAG change applied.", svc.changeGitData(ctx, nil, dagSyncItem(input.Name)))
	return resultWithLinks(withWarnings(text, warnings), linkForDAGSpec(input.Name)), output, nil
}

// specWarnings returns one warning for each distinct message among the issues
// of a valid spec and the deprecated syntax it uses. The issues have no
// runtime-only references, whose values exist only in a run.
func specWarnings(source string, issues []daguapi.ValidationIssue) []map[string]any {
	var warnings []map[string]any
	seen := make(map[string]struct{})
	add := func(code, message string) {
		if _, ok := seen[message]; ok {
			return
		}
		seen[message] = struct{}{}
		warnings = append(warnings, map[string]any{"code": code, "message": message})
	}
	for _, issue := range issues {
		code := string(issue.Source)
		if issue.Reason != nil {
			code = *issue.Reason
		}
		add(code, issue.Message)
	}
	for _, message := range spec.DeprecatedSyntaxWarnings([]byte(source)) {
		add("deprecated_syntax", message)
	}
	return warnings
}

// withWarnings appends the messages of warnings to text, for clients that
// show only the text of a result.
func withWarnings(text string, warnings []map[string]any) string {
	if len(warnings) == 0 {
		return text
	}
	var b strings.Builder
	b.WriteString(text + "\n\nWarnings:")
	for _, warning := range warnings {
		fmt.Fprintf(&b, "\n- %s", warning["message"])
	}
	return b.String()
}

func (svc *Service) changeWebhookFilter(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	output := map[string]any{
		"mode": input.Mode, "type": input.Type, "dagName": input.Name,
		"valid": true, "applied": false, "references": defaultReferenceURIs(),
	}
	if input.Mode == changeModePreview {
		// Check access and existence before validating, without writing.
		if _, err := svc.webhookFilter(ctx, input.Name); err != nil {
			return nil, nil, err
		}
		if err := webhookfilter.Validate(*input.JQFilter); err != nil {
			return nil, nil, &frontendapi.Error{HTTPStatus: http.StatusBadRequest, Message: err.Error()}
		}
		return resultWithLinks("Webhook filter is valid. Re-run with mode=apply to save it."), output, nil
	}

	resp, err := svc.apiIn(ctx).ConfigureDAGWebhookFilter(ctx, daguapi.ConfigureDAGWebhookFilterRequestObject{
		FileName: input.Name,
		Body:     &daguapi.WebhookFilterRequest{JqFilter: input.JQFilter},
	})
	if err != nil {
		return nil, nil, err
	}
	switch r := resp.(type) {
	case daguapi.ConfigureDAGWebhookFilter200JSONResponse:
		output["applied"] = true
		output["jqFilter"] = r.JqFilter
		return resultWithLinks("Webhook filter saved."), output, nil
	case daguapi.ConfigureDAGWebhookFilter400JSONResponse:
		return nil, nil, &frontendapi.Error{HTTPStatus: http.StatusBadRequest, Message: r.Message}
	case daguapi.ConfigureDAGWebhookFilter404JSONResponse:
		return nil, nil, &frontendapi.Error{HTTPStatus: http.StatusNotFound, Message: r.Message}
	default:
		return nil, nil, fmt.Errorf("unexpected configure webhook filter response %T", resp)
	}
}

func (svc *Service) changeDAGProfile(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	profileName := input.Profile
	if canonicalChangeType(input.Type) == changeTypeClearDAGProfile {
		profileName = ""
	}
	output := map[string]any{
		"mode":       input.Mode,
		"type":       input.Type,
		"dagName":    input.Name,
		"profile":    nullableString(profileName),
		"valid":      true,
		"applied":    false,
		"references": defaultReferenceURIs(),
	}
	if input.Mode == changeModePreview {
		resolved, err := svc.apiIn(ctx).ValidateDAGProfileUpdate(ctx, input.Name, profileName)
		if err != nil {
			return nil, nil, err
		}
		output["profile"] = nullableString(resolved)
		return resultWithLinks("DAG profile change is valid. Re-run with mode=apply to write it."), output, nil
	}

	if profileName == "" {
		resp, err := svc.apiIn(ctx).DeleteDAGSettings(ctx, daguapi.DeleteDAGSettingsRequestObject{
			FileName: daguapi.DAGFileName(input.Name),
		})
		if err != nil {
			return nil, nil, err
		}
		if _, ok := resp.(daguapi.DeleteDAGSettings204Response); !ok {
			return nil, nil, fmt.Errorf("unexpected delete DAG settings response %T", resp)
		}
	} else {
		profile := daguapi.RuntimeProfileName(profileName)
		resp, err := svc.apiIn(ctx).UpdateDAGSettings(ctx, daguapi.UpdateDAGSettingsRequestObject{
			FileName: daguapi.DAGFileName(input.Name),
			Body:     &daguapi.UpdateDAGSettingsJSONRequestBody{Profile: &profile},
		})
		if err != nil {
			return nil, nil, err
		}
		switch resp.(type) {
		case daguapi.UpdateDAGSettings200JSONResponse, *daguapi.UpdateDAGSettings200JSONResponse:
		default:
			return nil, nil, fmt.Errorf("unexpected update DAG settings response %T", resp)
		}
	}
	output["applied"] = true
	return resultWithLinks("DAG profile change applied. The scheduler will use it on its next minute tick."), output, nil
}

func profileScheduleWarnings(schedules ...[]ir.Schedule) []map[string]any {
	profiles := make(map[string]struct{})
	for _, schedule := range schedules {
		for _, entry := range schedule {
			if entry.Profile != "" {
				profiles[entry.Profile] = struct{}{}
			}
		}
	}
	if len(profiles) == 0 {
		return nil
	}
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return []map[string]any{{
		"code":     "profile_scoped_schedule_requires_default",
		"profiles": names,
		"message":  "Profile-scoped schedules require a matching effective DAG default profile.",
	}}
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func (svc *Service) changeRenameDAG(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	if _, err := svc.getDAGSpec(ctx, input.Name); err != nil {
		return nil, nil, err
	}
	if _, err := svc.getDAGSpec(ctx, input.NewName); err == nil {
		return nil, nil, persis.ErrDAGAlreadyExists
	} else if !isDAGNotFound(err) {
		return nil, nil, err
	}

	output := map[string]any{
		"mode":       input.Mode,
		"type":       input.Type,
		"dagName":    input.Name,
		"newDagName": input.NewName,
		"valid":      true,
		"applied":    false,
		"references": defaultReferenceURIs(),
		"dagUri":     dagSpecURI(input.Name),
		"newDagUri":  dagSpecURI(input.NewName),
	}
	if input.Mode == changeModePreview {
		return resultWithLinks("DAG rename is valid. Re-run with mode=apply to rename it.", linkForDAGSpec(input.Name)), output, nil
	}
	if err := svc.renameDAG(ctx, input.Name, input.NewName); err != nil {
		return nil, nil, err
	}
	output["applied"] = true
	delete(output, "dagUri")
	text := withGitData(output, "DAG rename applied.", svc.changeGitData(ctx, nil, dagSyncItem(input.Name), dagSyncItem(input.NewName)))
	return resultWithLinks(text, linkForDAGSpec(input.NewName)), output, nil
}

func (svc *Service) changeDeleteDAG(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	if _, err := svc.getDAGSpec(ctx, input.Name); err != nil {
		return nil, nil, err
	}

	output := map[string]any{
		"mode":       input.Mode,
		"type":       input.Type,
		"dagName":    input.Name,
		"valid":      true,
		"applied":    false,
		"references": defaultReferenceURIs(),
		"dagUri":     dagSpecURI(input.Name),
	}
	if input.Mode == changeModePreview {
		return resultWithLinks("DAG deletion is valid. Re-run with mode=apply to delete it.", linkForDAGSpec(input.Name)), output, nil
	}
	if err := svc.deleteDAG(ctx, input.Name); err != nil {
		return nil, nil, err
	}
	output["applied"] = true
	delete(output, "dagUri")
	text := withGitData(output, "DAG deletion applied.", svc.changeGitData(ctx, nil, dagSyncItem(input.Name)))
	return resultWithLinks(text), output, nil
}

func (svc *Service) changeUpsertWikiPage(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	nodes, err := svc.wikiPageNodes(ctx, input.space)
	if err != nil {
		return nil, nil, err
	}
	created := false
	node, err := inspectWikiPagePath(nodes, input.Path)
	if err != nil {
		if !errors.Is(err, errWikiPagePathNotFound) {
			return nil, nil, err
		}
		if err := ensureWikiPagePathAvailable(nodes, input.Path); err != nil {
			return nil, nil, err
		}
		created = true
	} else if node.Type != "file" {
		return nil, nil, wikiPagePathConflict("Wiki page path identifies a directory")
	}

	output := wikiPageChangeOutput(input)
	output["created"] = created
	output["updated"] = !created
	output["contentBytes"] = len(input.Content)
	if input.Mode == changeModePreview {
		return resultWithLinks("Wiki page change is valid. Re-run with mode=apply to write it.", linkForWikiPage(input.space, input.Path)), output, nil
	}

	if created {
		err = svc.createWikiPage(ctx, input.space, input.Path, input.Content)
	} else {
		err = svc.updateWikiPage(ctx, input.space, input.Path, input.Content)
	}
	if err != nil {
		return nil, nil, err
	}
	output["applied"] = true
	text := withGitData(output, "Wiki page change applied.", svc.changeGitData(ctx, nil, input.space.syncItem(input.Path, false)))
	return resultWithLinks(text, linkForWikiPage(input.space, input.Path)), output, nil
}

func (svc *Service) changeRenameWikiPage(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	nodes, err := svc.wikiPageNodes(ctx, input.space)
	if err != nil {
		return nil, nil, err
	}
	node, err := inspectWikiPagePath(nodes, input.Path)
	if err != nil {
		return nil, nil, err
	}
	if err := ensureWikiPagePathAvailable(nodes, input.NewPath); err != nil {
		return nil, nil, err
	}

	output := wikiPageChangeOutput(input)
	output["nodeType"] = node.Type
	output["newPath"] = input.NewPath
	links := []resourceLink{}
	if node.Type == "file" {
		output["newWikiPageUri"] = input.space.pageURI(input.space.name, input.NewPath)
		output["newDocUri"] = output["newWikiPageUri"]
		links = append(links, linkForWikiPage(input.space, input.NewPath))
	} else {
		delete(output, "wikiPageUri")
		delete(output, "docUri")
	}
	if input.Mode == changeModePreview {
		return resultWithLinks("Wiki page rename is valid. Re-run with mode=apply to write it.", links...), output, nil
	}
	tree := node.Type != "file"
	refs := append(input.space.syncItems(input.Path, tree), input.space.syncItems(input.NewPath, tree)...)
	missing := svc.missingSyncItems(ctx, refs...)
	if err := svc.renameWikiPage(ctx, input.space, input.Path, input.NewPath); err != nil {
		return nil, nil, err
	}
	output["applied"] = true
	git := svc.changeGitData(ctx, missing, refs...)
	return resultWithLinks(withGitData(output, "Wiki page rename applied.", git), links...), output, nil
}

func (svc *Service) changeDeleteWikiPage(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	nodes, err := svc.wikiPageNodes(ctx, input.space)
	if err != nil {
		return nil, nil, err
	}
	node, err := inspectWikiPagePath(nodes, input.Path)
	if err != nil {
		return nil, nil, err
	}
	output := wikiPageChangeOutput(input)
	output["nodeType"] = node.Type
	links := []resourceLink{}
	if node.Type == "file" {
		links = append(links, linkForWikiPage(input.space, input.Path))
	} else {
		delete(output, "wikiPageUri")
		delete(output, "docUri")
	}
	if input.Mode == changeModePreview {
		return resultWithLinks("Wiki page deletion is valid. Re-run with mode=apply to delete it.", links...), output, nil
	}
	refs := input.space.syncItems(input.Path, node.Type != "file")
	missing := svc.missingSyncItems(ctx, refs...)
	if err := svc.deleteWikiPage(ctx, input.space, input.Path); err != nil {
		return nil, nil, err
	}
	output["applied"] = true
	delete(output, "wikiPageUri")
	delete(output, "docUri")
	git := svc.changeGitData(ctx, missing, refs...)
	return resultWithLinks(withGitData(output, "Wiki page deletion applied.", git)), output, nil
}

func wikiPageChangeOutput(input changeInput) map[string]any {
	uri := input.space.pageURI(input.space.name, input.Path)
	output := map[string]any{
		"mode":        input.Mode,
		"type":        input.Type,
		"path":        input.Path,
		"wikiPageUri": uri,
		"docUri":      uri,
		"valid":       true,
		"applied":     false,
		"references":  defaultReferenceURIs(),
	}
	if input.space.namespace {
		output[fieldNamespace] = input.space.name
	} else {
		output["workspace"] = input.space.name
	}
	return output
}

// parseChangeToolInput parses the change tool's arguments. While namespaces
// are on, it takes namespace, and Wiki changes take no workspace.
func parseChangeToolInput(raw json.RawMessage, namespaces bool) (changeInput, *changeToolError) {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return changeInput{}, &changeToolError{
			Code:    changeErrorInvalidToolInput,
			Message: "Tool input must be a JSON object.",
		}
	}
	if namespaces {
		if msg := aliasLegacyNamespace(fields); msg != "" {
			return changeInput{}, &changeToolError{Code: changeErrorInvalidToolInput, Message: msg}
		}
	}

	var input changeInput
	keys := make([]string, 0, len(fields))
	for field := range fields {
		keys = append(keys, field)
	}
	sort.Strings(keys)

	for _, field := range keys {
		value := fields[field]
		if !isChangeInputField(field) && (!namespaces || field != fieldNamespace) {
			return changeInput{}, &changeToolError{
				Code:    changeErrorInvalidToolInput,
				Message: "Unknown field " + field + ".",
				Field:   field,
			}
		}
		if string(value) == "null" {
			continue
		}

		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			return changeInput{}, &changeToolError{
				Code:    changeErrorInvalidToolInput,
				Message: "Field " + field + " must be a string.",
				Field:   field,
			}
		}

		switch field {
		case changeFieldMode:
			input.Mode = strings.TrimSpace(text)
		case changeFieldType:
			input.Type = strings.TrimSpace(text)
		case changeFieldName:
			input.Name = strings.TrimSpace(text)
		case changeFieldNewName:
			input.NewName = strings.TrimSpace(text)
		case changeFieldSpec:
			input.Spec = text
		case changeFieldProfile:
			input.Profile = strings.TrimSpace(text)
		case changeFieldJQFilter:
			input.JQFilter = &text
		case changeFieldWorkspace:
			input.Workspace = strings.TrimSpace(text)
		case changeFieldPath:
			input.Path = strings.TrimSpace(text)
		case changeFieldContent:
			input.Content = text
		case changeFieldNewPath:
			input.NewPath = strings.TrimSpace(text)
		case fieldNamespace:
			input.Namespace = strings.TrimSpace(text)
		}
	}

	if input.Mode == "" {
		input.Mode = changeModePreview
	}
	if input.Type == "" {
		input.Type = changeTypeUpsertDAG
	}
	if input.Mode != changeModePreview && input.Mode != changeModeApply {
		err := changeInputError(input, "Unsupported change mode.", changeFieldMode)
		err.Code = changeErrorUnsupportedChangeMode
		return input, err
	}
	if !isSupportedChangeType(input.Type) {
		err := changeInputError(input, "Unsupported change type.", changeFieldType)
		err.Code = changeErrorUnsupportedChangeType
		return input, err
	}
	if err := validateChangeInput(input, fields, namespaces); err != nil {
		return input, err
	}
	input.space = wikiSpace{name: input.Workspace}
	if namespaces {
		input.space = wikiSpace{name: namespaceRef{name: input.Namespace}.namespaceName(), namespace: true}
	}
	return input, nil
}

func isChangeInputField(field string) bool {
	switch field {
	case changeFieldMode,
		changeFieldType,
		changeFieldName,
		changeFieldNewName,
		changeFieldSpec,
		changeFieldProfile,
		changeFieldJQFilter,
		changeFieldWorkspace,
		changeFieldPath,
		changeFieldContent,
		changeFieldNewPath:
		return true
	default:
		return false
	}
}

func isSupportedChangeType(changeType string) bool {
	switch canonicalChangeType(changeType) {
	case changeTypeUpsertDAG,
		changeTypeRenameDAG,
		changeTypeDeleteDAG,
		changeTypeSetDAGProfile,
		changeTypeClearDAGProfile,
		changeTypeSetWebhookFilter,
		changeTypeUpsertWikiPage,
		changeTypeRenameWikiPage,
		changeTypeDeleteWikiPage,
		changeTypeUpsertSkill,
		changeTypeDeleteSkill,
		changeTypeUpsertSkillFile,
		changeTypeDeleteSkillFile:
		return true
	default:
		return false
	}
}

func canonicalChangeType(changeType string) string {
	switch changeType {
	case legacyChangeTypeUpsertDoc:
		return changeTypeUpsertWikiPage
	case legacyChangeTypeRenameDoc:
		return changeTypeRenameWikiPage
	case legacyChangeTypeDeleteDoc:
		return changeTypeDeleteWikiPage
	default:
		return changeType
	}
}

func validateChangeInput(input changeInput, fields map[string]json.RawMessage, namespaces bool) *changeToolError {
	allowed := map[string]bool{
		changeFieldMode: true,
		changeFieldType: true,
		fieldNamespace:  namespaces,
	}
	if _, ok := fields[changeFieldWorkspace]; ok && namespaces && isWikiChangeType(input.Type) {
		return changeInputError(input, "The workspace field does not apply to Wiki changes while namespaces are on: name the namespace with namespace, "+
			"and give a page of a v2 workspace by its path in the default namespace's Wiki, such as ops/runbook.", changeFieldWorkspace)
	}
	required := []string{}
	changeType := canonicalChangeType(input.Type)
	switch changeType {
	case changeTypeUpsertDAG:
		allowed[changeFieldName] = true
		allowed[changeFieldSpec] = true
		required = []string{changeFieldName, changeFieldSpec}
	case changeTypeRenameDAG:
		allowed[changeFieldName] = true
		allowed[changeFieldNewName] = true
		required = []string{changeFieldName, changeFieldNewName}
	case changeTypeDeleteDAG:
		allowed[changeFieldName] = true
		required = []string{changeFieldName}
	case changeTypeSetDAGProfile:
		allowed[changeFieldName] = true
		allowed[changeFieldProfile] = true
		required = []string{changeFieldName, changeFieldProfile}
	case changeTypeClearDAGProfile:
		allowed[changeFieldName] = true
		required = []string{changeFieldName}
	case changeTypeSetWebhookFilter:
		allowed[changeFieldName] = true
		allowed[changeFieldJQFilter] = true
		required = []string{changeFieldName, changeFieldJQFilter}
	case changeTypeUpsertWikiPage:
		allowed[changeFieldWorkspace] = true
		allowed[changeFieldPath] = true
		allowed[changeFieldContent] = true
		required = wikiChangeRequired(namespaces, changeFieldPath, changeFieldContent)
	case changeTypeRenameWikiPage:
		allowed[changeFieldWorkspace] = true
		allowed[changeFieldPath] = true
		allowed[changeFieldNewPath] = true
		required = wikiChangeRequired(namespaces, changeFieldPath, changeFieldNewPath)
	case changeTypeDeleteWikiPage:
		allowed[changeFieldWorkspace] = true
		allowed[changeFieldPath] = true
		required = wikiChangeRequired(namespaces, changeFieldPath)
	case changeTypeUpsertSkill:
		allowed[changeFieldName] = true
		allowed[changeFieldContent] = true
		required = []string{changeFieldName, changeFieldContent}
	case changeTypeDeleteSkill:
		allowed[changeFieldName] = true
		required = []string{changeFieldName}
	case changeTypeUpsertSkillFile:
		allowed[changeFieldName] = true
		allowed[changeFieldPath] = true
		allowed[changeFieldContent] = true
		required = []string{changeFieldName, changeFieldPath, changeFieldContent}
	case changeTypeDeleteSkillFile:
		allowed[changeFieldName] = true
		allowed[changeFieldPath] = true
		required = []string{changeFieldName, changeFieldPath}
	}

	keys := make([]string, 0, len(fields))
	for field, raw := range fields {
		if string(raw) != "null" && !allowed[field] {
			keys = append(keys, field)
		}
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		return changeInputError(input, "The "+keys[0]+" field is not allowed for change type "+input.Type+".", keys[0])
	}

	for _, field := range required {
		raw, ok := fields[field]
		if !ok || string(raw) == "null" {
			return changeInputError(input, "The "+field+" field is required.", field)
		}
	}

	switch changeType {
	case changeTypeUpsertDAG:
		if input.Name == "" {
			return changeInputError(input, "The name field is required.", changeFieldName)
		}
		if err := persis.ValidateNewDAGName(input.Name); err != nil {
			return changeInputError(input, err.Error(), changeFieldName)
		}
		if strings.TrimSpace(input.Spec) == "" {
			return changeInputError(input, "The spec field is required.", changeFieldSpec)
		}
	case changeTypeRenameDAG, changeTypeDeleteDAG, changeTypeSetDAGProfile, changeTypeClearDAGProfile, changeTypeSetWebhookFilter:
		if input.Name == "" {
			return changeInputError(input, "The name field is required.", changeFieldName)
		}
		if err := ir.ValidateDAGName(input.Name); err != nil {
			return changeInputError(input, "Invalid DAG name: "+err.Error(), changeFieldName)
		}
		if changeType == changeTypeRenameDAG {
			if input.NewName == "" {
				return changeInputError(input, "The newName field is required.", changeFieldNewName)
			}
			if err := ir.ValidateDAGName(input.NewName); err != nil {
				return changeInputError(input, "Invalid destination DAG name: "+err.Error(), changeFieldNewName)
			}
			if err := persis.ValidateNewDAGName(input.NewName); err != nil {
				return changeInputError(input, err.Error(), changeFieldNewName)
			}
			if input.Name == input.NewName {
				return changeInputError(input, "The newName field must differ from name.", changeFieldNewName)
			}
		}
		if changeType == changeTypeSetDAGProfile && input.Profile == "" {
			return changeInputError(input, "The profile field is required.", changeFieldProfile)
		}
	case changeTypeUpsertSkill, changeTypeDeleteSkill, changeTypeUpsertSkillFile, changeTypeDeleteSkillFile:
		return validateSkillChangeInput(input)
	default:
		if input.Workspace == "" && !namespaces {
			return changeInputError(input, "The workspace field is required.", changeFieldWorkspace)
		}
		if input.Workspace == "all" {
			return changeInputError(input, "Wiki changes require default or one named workspace.", changeFieldWorkspace)
		}
		if err := wiki.ValidatePageID(input.Path); err != nil {
			return changeInputError(input, "Invalid Wiki page path: "+err.Error(), changeFieldPath)
		}
		if changeType == changeTypeRenameWikiPage {
			if err := wiki.ValidatePageID(input.NewPath); err != nil {
				return changeInputError(input, "Invalid destination path: "+err.Error(), changeFieldNewPath)
			}
			if input.Path == input.NewPath {
				return changeInputError(input, "The newPath field must differ from path.", changeFieldNewPath)
			}
			if strings.HasPrefix(input.NewPath, input.Path+"/") {
				return changeInputError(input, "The newPath field must not be inside path.", changeFieldNewPath)
			}
		}
	}
	return nil
}

// validateSkillChangeInput checks the skill name and the file path of a
// skill change.
func validateSkillChangeInput(input changeInput) *changeToolError {
	if input.Name == "" {
		return changeInputError(input, "The name field is required.", changeFieldName)
	}
	if !skill.IsSafeFolderName(input.Name) {
		return changeInputError(input, "Invalid skill name: the name must be the name of a skill folder: no path separator, no leading dot, 255 bytes at most.", changeFieldName)
	}
	switch input.Type {
	case changeTypeUpsertSkillFile:
		if input.Path == skill.FileName {
			return changeInputError(input, "Write SKILL.md with upsert_skill.", changeFieldPath)
		}
		if _, err := skill.CheckPath(input.Path); err != nil {
			return changeInputError(input, "Invalid skill file path: "+err.Error(), changeFieldPath)
		}
	case changeTypeDeleteSkillFile:
		if input.Path == skill.FileName {
			return changeInputError(input, "SKILL.md cannot be deleted alone; delete the skill with delete_skill.", changeFieldPath)
		}
		if _, err := skill.CheckExistingPath(input.Path); err != nil {
			return changeInputError(input, "Invalid skill file path: "+err.Error(), changeFieldPath)
		}
	}
	return nil
}

// isDAGChangeType reports whether a change type changes a DAG or its
// settings.
func isDAGChangeType(changeType string) bool {
	return changeType != changeTypeSetWebhookFilter && !isWikiChangeType(changeType) && !isSkillChangeType(changeType)
}

// isWikiChangeType reports whether a change type changes the Wiki.
func isWikiChangeType(changeType string) bool {
	switch canonicalChangeType(changeType) {
	case changeTypeUpsertWikiPage, changeTypeRenameWikiPage, changeTypeDeleteWikiPage:
		return true
	default:
		return false
	}
}

// wikiChangeRequired returns the required fields of a Wiki change: fields,
// and workspace while namespaces are off.
func wikiChangeRequired(namespaces bool, fields ...string) []string {
	if namespaces {
		return fields
	}
	return append([]string{changeFieldWorkspace}, fields...)
}

// ref returns the namespace a change addresses.
func (input changeInput) ref() namespaceRef {
	return namespaceRef{name: input.Namespace}
}

// wikiPageURIOf returns the URI of the Wiki page a change names, or "" when
// it names none.
func (input changeInput) wikiPageURIOf() string {
	if input.Path == "" || isSkillChangeType(input.Type) {
		return ""
	}
	if input.space.namespace {
		return input.space.pageURI(input.space.name, input.Path)
	}
	if input.Workspace == "" || input.Workspace == "all" {
		return ""
	}
	return wikiPageURI(input.Workspace, input.Path)
}

func changeInputError(input changeInput, message, field string) *changeToolError {
	err := &changeToolError{
		Code:    changeErrorInvalidToolInput,
		Message: message,
		Mode:    input.Mode,
		Type:    input.Type,
		Field:   field,
	}
	err.nameTarget(input)
	if input.Workspace != "" {
		err.Workspace = input.Workspace
	}
	if input.Path != "" {
		err.Path = input.Path
		err.WikiPageURI = input.wikiPageURIOf()
	}
	return err
}

// nameTarget records in err the skill or the DAG that input names.
func (err *changeToolError) nameTarget(input changeInput) {
	if input.Name == "" {
		return
	}
	if isSkillChangeType(input.Type) {
		err.SkillName = input.Name
		return
	}
	err.DAGName = input.Name
	err.DAGURI = input.ref().scopeURI(dagSpecURI(input.Name))
}

func classifyChangeToolError(input changeInput, err error) *changeToolError {
	out := &changeToolError{
		Code:      changeErrorInternal,
		Message:   "Internal MCP change error.",
		Mode:      input.Mode,
		Type:      input.Type,
		Workspace: input.Workspace,
		Path:      input.Path,
	}
	out.nameTarget(input)
	out.WikiPageURI = input.wikiPageURIOf()

	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok {
		out.Message = apiErr.Message
		switch apiErr.HTTPStatus {
		case http.StatusUnauthorized:
			out.Code = changeErrorUnauthenticated
		case http.StatusForbidden:
			out.Code = changeErrorUnauthorized
		case http.StatusBadRequest:
			out.Code = changeErrorInvalidToolInput
		case http.StatusNotFound:
			out.Code = changeErrorResourceNotFound
		case http.StatusConflict:
			out.Code = changeErrorConflict
		default:
			out.Code = changeErrorResourceUnavailable
		}
		return out
	}

	if isDAGNotFound(err) {
		out.Code = changeErrorResourceNotFound
		out.Message = "The requested DAG was not found."
		return out
	}
	if errors.Is(err, persis.ErrDAGAlreadyExists) {
		out.Code = changeErrorConflict
		out.Message = "A DAG with the requested name already exists."
		return out
	}

	return out
}

func changeErrorResult(err *changeToolError) *mcpsdk.CallToolResult {
	output := map[string]any{
		"code":    err.Code,
		"message": err.Message,
	}
	if err.Mode != "" {
		output["mode"] = err.Mode
	}
	if err.Type != "" {
		output["type"] = err.Type
	}
	if err.DAGName != "" {
		output["dagName"] = err.DAGName
	}
	if err.SkillName != "" {
		output["skillName"] = err.SkillName
	}
	if err.Field != "" {
		output["field"] = err.Field
	}
	if err.DAGURI != "" {
		output["dagUri"] = err.DAGURI
	}
	if err.Workspace != "" {
		output["workspace"] = err.Workspace
	}
	if err.Path != "" {
		output["path"] = err.Path
	}
	if err.WikiPageURI != "" {
		output["wikiPageUri"] = err.WikiPageURI
		output["docUri"] = err.WikiPageURI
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
