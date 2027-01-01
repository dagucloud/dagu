// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/workbook"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/skill"
	"github.com/dagucloud/dagu/v2/internal/wiki"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	readTargetReferences = "references"
	readTargetReference  = "reference"
	readTargetDAGs       = "dags"
	readTargetDAG        = "dag"
	readTargetDAGSpec    = "dag_spec"
	readTargetDAGProfile = "dag_profile"
	readTargetDAGSearch  = "dag_search"
	readTargetWiki       = "wiki"
	readTargetWikiPage   = "wiki_page"
	readTargetWikiSearch = "wiki_search"
	readTargetWorkbook   = "workbook"
	readTargetSkills     = "skills"
	readTargetSkill      = "skill"
	readTargetSkillFile  = "skill_file"

	readTargetNodes       = "nodes"
	readTargetNode        = "node"
	readTargetInventories = "inventories"

	readTargetConnections = "connections"
	readTargetConnection  = "connection"

	readTargetSync     = "sync"
	readTargetSyncItem = "sync_item"

	legacyReadTargetDocs      = "docs"
	legacyReadTargetDoc       = "doc"
	legacyReadTargetDocSearch = "doc_search"
	readTargetRuns            = "runs"
	readTargetRun             = "run"
	readTargetDiagnose        = "diagnose"
	readTargetRunLogs         = "run_logs"
	readTargetStepLog         = "step_log"

	readErrorInvalidToolInput      = "invalid_tool_input"
	readErrorInvalidResourceURI    = "invalid_resource_uri"
	readErrorUnsupportedReadTarget = "unsupported_read_target"
	readErrorUnsupportedResource   = "unsupported_resource"
	readErrorResourceNotFound      = "resource_not_found"
	readErrorResourceUnavailable   = "resource_unavailable"
	readErrorInternal              = "internal_error"

	readFieldTarget    = "target"
	readFieldName      = "name"
	readFieldDAGRunID  = "dagRunId"
	readFieldSubRunID  = "subRunId"
	readFieldStepName  = "stepName"
	readFieldQuery     = "query"
	readFieldWorkspace = "workspace"
	readFieldPath      = "path"
	readFieldPassword  = "password"
	readFieldSearch    = "search"
	readFieldPrefix    = "prefix"
	readFieldCursor    = "cursor"
	readFieldLimit     = "limit"
	readFieldURI       = "uri"

	readResourceScheme = "dagu"

	readResourceReferenceCollectionURI = "dagu://reference"
	readResourceDAGsCollectionURI      = "dagu://dags"
	readResourceWikiCollectionURI      = "dagu://wiki"
	readResourceRunsCollectionURI      = "dagu://runs"

	readWikiSearchMaxLimit = 50
	readLogMaxLines        = 10000
)

type readInput struct {
	Target       string `json:"target" jsonschema:"Read target: dags, dag, dag_spec, dag_profile, dag_search, wiki, wiki_page, wiki_search, workbook, skills, skill, skill_file, sync, sync_item, runs, run, diagnose, run_logs, step_log, foreach_items, foreach_item, nodes, node, inventories, sandboxes, upgrade, connections, connection, or reference."`
	Name         string `json:"name,omitempty" jsonschema:"DAG name for dag, dag_spec, dag_profile, run, diagnose, run_logs, and step_log targets, node name for the node target, connection name for the connection target, or skill name for the skill and skill_file targets."`
	DAGRunID     string `json:"dagRunId,omitempty" jsonschema:"DAG-run ID for run, diagnose, run_logs, and step_log targets. The value latest is accepted where Dagu accepts it."`
	SubRunID     string `json:"subRunId,omitempty" jsonschema:"Child DAG-run ID for run, run_logs, and step_log targets, addressed under the root run identified by name and dagRunId."`
	StepName     string `json:"stepName,omitempty" jsonschema:"Step name for the step_log, foreach_items, and foreach_item targets."`
	Item         string `json:"item,omitempty" jsonschema:"Foreach item path for the foreach_item target, or with bodyStepName for step_log. A top-level item is its index; a nested item is the foreachParent a body step reports, a dot, and the index."`
	BodyStepName string `json:"bodyStepName,omitempty" jsonschema:"Body step name inside a foreach item for the step_log target; requires item."`
	Query        string `json:"query,omitempty" jsonschema:"URL query string for list targets, for example page=1&perPage=100 or status=running."`
	Workspace    string `json:"workspace,omitempty" jsonschema:"Workspace: all, default, or a workspace name. Required for wiki_page and optional for wiki, wiki_search, and dag_search. For connections and connection: global (when omitted) or a workspace name; default is not accepted."`
	Path         string `json:"path,omitempty" jsonschema:"Wiki page path without the .md extension (required for wiki_page), a workbook file path the server can read (required for workbook), or the path of a file of a skill, such as references/guide.md (required for skill_file)."`
	Password     string `json:"password,omitempty" jsonschema:"Password of a protected workbook. Optional for workbook; not recorded in the audit log."`
	Search       string `json:"search,omitempty" jsonschema:"Search text. Required for wiki_search and dag_search."`
	Prefix       string `json:"prefix,omitempty" jsonschema:"Wiki page path prefix. Optional for wiki and wiki_search."`
	Cursor       string `json:"cursor,omitempty" jsonschema:"Opaque cursor returned by wiki_search or dag_search."`
	Limit        int    `json:"limit,omitempty" jsonschema:"Maximum search results to return, from 1 to 50."`
	URI          string `json:"uri,omitempty" jsonschema:"Resource URI to read directly, for example dagu://reference/authoring."`
	Namespace    string `json:"namespace,omitempty" jsonschema:"Namespace to read while namespaces are on. Defaults to default."`
	Library      bool   `json:"library,omitempty" jsonschema:"Read the library DAGs that run in the namespace, and their runs there."`
	// space is the part of the wiki a Wiki target addresses.
	space wikiSpace
	// acrossNamespaces marks a search of every namespace the caller can see.
	acrossNamespaces bool
}

// ref returns the namespace the input addresses.
func (input readInput) ref() namespaceRef {
	return namespaceRef{name: input.Namespace, library: input.Library}
}

// readToolInputSchema returns the read tool's input schema, which lists the
// connection targets only while connections are on.
func readToolInputSchema(connections bool) json.RawMessage {
	schema := `{
		"type": "object",
		"properties": {
			"target": {
				"type": "string",
				"enum": ["references", "reference", "dags", "dag", "dag_spec", "dag_profile", "dag_search", "wiki", "wiki_page", "wiki_search", "workbook", "skills", "skill", "skill_file", "sync", "sync_item", "runs", "run", "diagnose", "run_logs", "step_log", "foreach_items", "foreach_item", "nodes", "node", "inventories", "sandboxes", "upgrade", "connections", "connection"],
				"description": "Read target."
			},
			"name": {
				"type": "string",
				"description": "DAG name, node name for the node target, connection name for the connection target, or reference topic name. For skill and skill_file, the skill name."
			},
			"dagRunId": {
				"type": "string",
				"description": "DAG-run identifier for run, diagnose, run_logs, and step_log targets."
			},
			"subRunId": {
				"type": "string",
				"description": "Child DAG-run ID for run, run_logs, step_log, foreach_items, and foreach_item targets. Reads the child run addressed under the root run identified by name and dagRunId."
			},
			"stepName": {
				"type": "string",
				"description": "Step name for the step_log, foreach_items, and foreach_item targets."
			},
			"item": {
				"type": "string",
				"description": "Foreach item path for the foreach_item target, or together with bodyStepName for step_log. A top-level item is its index; a nested item is the foreachParent a body step reports, a dot, and the index. For sync_item, the git sync item ID, which it requires."
			},
			"bodyStepName": {
				"type": "string",
				"description": "Body step name inside a foreach item for the step_log target. Requires item."
			},
			"query": {
				"type": "string",
				"description": "URL query string without a leading question mark. Allowed for dags, wiki, runs, run_logs (tail), step_log (tail, head, offset, limit, stream), foreach_items (parent, status, page, perPage), nodes (labels, inventory, name, page, perPage), and connections (page, perPage)."
			},
			"workspace": {
				"type": "string",
				"description": "Workspace: all, default, or a workspace name. Required for wiki_page and optional for wiki, wiki_search, and dag_search. For connections and connection: global (when omitted) or a workspace name; default is not accepted."
			},
			"path": {
				"type": "string",
				"description": "Wiki page path without the .md extension (required for wiki_page), a workbook file path the server can read (required for workbook), or the path of a file of a skill, such as references/guide.md (required for skill_file)."
			},
			"password": {
				"type": "string",
				"description": "Password of a protected workbook. Optional for the workbook target. It is not recorded in the audit log."
			},
			"search": {
				"type": "string",
				"description": "Search text. Required for wiki_search and dag_search."
			},
			"prefix": {
				"type": "string",
				"description": "Wiki page path prefix. Optional for wiki and wiki_search."
			},
			"cursor": {
				"type": "string",
				"description": "Opaque cursor returned by wiki_search, dag_search, or sync."
			},
			"limit": {
				"type": "integer",
				"minimum": 1,
				"maximum": 50,
				"description": "Maximum number of wiki_search or dag_search results, or sync items, to return."
			},
			"uri": {
				"type": "string",
				"description": "dagu:// resource URI to read directly."
			}
		},
		"additionalProperties": false
	}`
	if !connections {
		schema = replaceAll(schema, withoutConnectionSchema)
	}
	return json.RawMessage(schema)
}

type readToolError struct {
	Code    string
	Message string
	Target  string
	Field   string
	URI     string
	Details map[string]any
}

func (e *readToolError) Error() string {
	return e.Message
}

type readResourcePath struct {
	rawURI   string
	host     string
	segments []string
	query    string
}

func (svc *Service) readTool(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
	input, readErr := parseReadToolInput(req.Params.Arguments, svc.namespacesEnabled())
	// While connections are off, their targets read as unknown, before
	// any check of their fields.
	target := input.Target
	if readErr != nil {
		target = readErr.Target
	}
	if !svc.connectionsEnabled() && (target == readTargetConnections || target == readTargetConnection) {
		readErr = unsupportedReadTargetError(target)
	}
	if readErr != nil {
		return readErrorResult(readErr), nil
	}

	scoped, scopeErr := svc.readScope(ctx, input)
	result, output, err := auditToolCall(scoped, svc.api, req, toolRead, readAuditMetadata(input), func(ctx context.Context) (*mcpsdk.CallToolResult, map[string]any, error) {
		if scopeErr != nil {
			return nil, nil, scopeErr
		}
		return svc.readToolImpl(ctx, input)
	})
	if err != nil {
		return readErrorResult(svc.readFailure(scoped, input, err, scopeErr == nil)), nil
	}
	result.StructuredContent = output
	return result, nil
}

// readFailure classifies err, the failure of a read of input in the namespace
// that ctx addresses. A missing DAG carries close names when resolved
// reports that the namespace resolved.
func (svc *Service) readFailure(ctx context.Context, input readInput, err error, resolved bool) *readToolError {
	readErr := classifyReadToolError(input, err)
	if readErr.Details == nil && isDAGNotFound(err) && resolved && !isSkillReadTarget(input.Target) {
		readErr.Details = svc.didYouMeanDetails(ctx, input.Name)
	}
	return readErr
}

// readScope returns ctx addressing the namespace input reads while namespaces
// are on. A search that names no namespace covers every namespace the caller
// can see.
func (svc *Service) readScope(ctx context.Context, input readInput) (context.Context, error) {
	switch {
	case !svc.namespacesEnabled() || !readTargetTakesNamespace(input.Target):
		return ctx, nil
	case input.acrossNamespaces:
		return acrossNamespaces(ctx), nil
	default:
		return svc.inNamespace(ctx, input.ref())
	}
}

func (svc *Service) readToolImpl(ctx context.Context, input readInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	var (
		data any
		err  error
	)

	switch input.Target {
	case readTargetReferences:
		data = readReferenceCollection()
	case readTargetReference:
		ref, ok := referenceByTopic(input.Name)
		if !ok {
			return nil, nil, resourceNotFoundReadError(input, "reference topic not found")
		}
		data = map[string]any{"text": svc.referenceText(ref), "mimeType": resourceMIMEText}
	case readTargetDAGs:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.listDAGs(ctx, input.Query)
		}
	case readTargetDAG:
		if err = svc.requireAPI(); err == nil {
			var raw any
			raw, err = svc.apiIn(ctx).GetDAGDetailsData(ctx, input.Name)
			if err == nil {
				data, err = normalizeDAGDetails(raw, input.Name)
			}
		}
	case readTargetDAGSpec:
		if err = svc.requireAPI(); err == nil {
			var raw map[string]any
			raw, err = svc.getDAGSpec(ctx, input.Name)
			if err == nil {
				data = normalizeDAGSpec(raw, input.Name)
			}
		}
	case readTargetDAGProfile:
		if err = svc.requireAPI(); err == nil {
			var selection frontendapi.DAGProfileSelection
			selection, err = svc.apiIn(ctx).GetDAGProfileSelection(ctx, input.Name)
			if err == nil {
				data = dagProfileData(input.Name, selection)
			}
		}
	case readTargetDAGSearch:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.searchDAGs(ctx, input)
		}
	case readTargetWiki:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.listWikiPages(ctx, input.space, input.Query)
		}
	case readTargetWikiPage:
		if err = svc.requireAPI(); err == nil {
			var page daguapi.WikiPageResponse
			page, err = svc.getWikiPage(ctx, input.space, input.Path)
			if err == nil {
				data = normalizeWikiPage(page, input.space)
			}
		}
	case readTargetWikiSearch:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.searchWikiPages(ctx, input.space, input.Search, input.Prefix, input.Cursor, input.Limit)
		}
	case readTargetSkills:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.listSkills(ctx)
		}
	case readTargetSkill:
		if err = svc.requireAPI(); err == nil {
			var detail daguapi.SkillDetail
			detail, err = svc.getSkill(ctx, input.Name)
			if err == nil {
				data = normalizeSkill(detail)
			}
		}
	case readTargetSkillFile:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.readSkillFile(ctx, input.Name, input.Path)
		}
	case readTargetSync:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.readSyncStatus(ctx, input.Cursor, input.Limit)
		}
	case readTargetSyncItem:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.readSyncItem(ctx, input.Item)
		}
	case readTargetWorkbook:
		// A workbook can be any file the server can read, so describing one
		// takes the trust of DAG authoring.
		if err = svc.requireAPI(); err == nil {
			if err = svc.apiIn(ctx).RequireDAGAuthoring(ctx); err == nil {
				data, err = readWorkbook(ctx, input)
			}
		}
	case readTargetRuns:
		if err = svc.requireAPI(); err == nil {
			var raw any
			raw, err = svc.apiIn(ctx).GetDAGRunsListData(ctx, input.Query)
			if err == nil {
				data, err = normalizeRunList(raw)
			}
		}
	case readTargetRun:
		if err = svc.requireAPI(); err == nil {
			var result frontendapi.DAGRunDetailsWithOutputs
			addr := runAddress{name: input.Name, dagRunID: input.DAGRunID, subRunID: input.SubRunID}
			result, err = svc.apiIn(ctx).GetDAGRunDetailsWithOutputsData(ctx, input.Name, input.DAGRunID, input.SubRunID)
			if err == nil {
				data, err = svc.runDetails(ctx, result, addr, "")
			}
		}
	case readTargetDiagnose:
		if err = svc.requireAPI(); err == nil {
			var diagnosis frontendapi.DAGRunDiagnosis
			diagnosis, err = svc.apiIn(ctx).DiagnoseDAGRun(ctx, input.Name, input.DAGRunID)
			if err == nil {
				data = diagnosisData(diagnosis)
			}
		}
	case readTargetRunLogs:
		if err = svc.requireAPI(); err == nil {
			if input.SubRunID != "" {
				data, err = svc.subRunLogsData(ctx, input.Name, input.DAGRunID, input.SubRunID, input.Query)
				break
			}
			identifier := input.Name + "/" + input.DAGRunID
			if input.Query != "" {
				identifier += "?" + input.Query
			}
			data, err = svc.apiIn(ctx).GetDAGRunLogsData(ctx, identifier)
		}
	case readTargetForeachItems:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.apiIn(ctx).GetForeachItemsDataByRef(ctx, ir.NewDAGRunRef(input.Name, input.DAGRunID), input.SubRunID, input.StepName, foreachItemsQuery(input.Query))
		}
	case readTargetForeachItem:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.apiIn(ctx).GetForeachItemDataByRef(ctx, ir.NewDAGRunRef(input.Name, input.DAGRunID), input.SubRunID, input.StepName, input.Item)
		}
	case readTargetStepLog:
		if err = svc.requireAPI(); err == nil {
			if input.Item != "" {
				data, err = svc.apiIn(ctx).GetForeachStepLogDataByRef(
					ctx,
					ir.NewDAGRunRef(input.Name, input.DAGRunID),
					input.SubRunID,
					input.StepName,
					input.Item,
					input.BodyStepName,
					stepLogReadOptions(input.Query),
				)
			} else if input.SubRunID != "" {
				data, err = svc.apiIn(ctx).GetSubStepLogDataByRef(
					ctx,
					ir.NewDAGRunRef(input.Name, input.DAGRunID),
					input.SubRunID,
					input.StepName,
					stepLogReadOptions(input.Query),
				)
			} else {
				data, err = svc.apiIn(ctx).GetStepLogDataByRef(
					ctx,
					ir.NewDAGRunRef(input.Name, input.DAGRunID),
					input.StepName,
					stepLogReadOptions(input.Query),
				)
			}
		}
	case readTargetNodes:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.listNodes(ctx, input.Query)
		}
	case readTargetNode:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.getNode(ctx, input.Name)
		}
	case readTargetInventories:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.listInventories(ctx)
		}
	case readTargetSandboxes:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.listSandboxes(ctx)
		}
	case readTargetUpgrade:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.readUpgrade(ctx)
		}
	case readTargetConnections:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.listConnections(ctx, input.Workspace, input.Query)
		}
	case readTargetConnection:
		if err = svc.requireAPI(); err == nil {
			data, err = svc.getConnection(ctx, input.Name, input.Workspace)
		}
	default:
		return nil, nil, unsupportedReadTargetError(input.Target)
	}
	if err != nil {
		if readTargetAddressesDAG(input.Target) {
			err = svc.explainMissingDAG(ctx, input.Name, err)
		}
		return nil, nil, err
	}
	if !input.acrossNamespaces {
		data = input.ref().scopeData(data)
	}

	output := map[string]any{
		"target":     input.Target,
		"data":       data,
		"references": defaultReferenceURIs(),
	}
	if input.Namespace != "" {
		output[fieldNamespace] = input.Namespace
	}
	if input.Library {
		output[fieldLibrary] = true
	}
	if input.Target == readTargetStepLog || input.Target == readTargetForeachItems || input.Target == readTargetForeachItem {
		output["name"] = input.Name
		output["dagRunId"] = input.DAGRunID
		output["stepName"] = input.StepName
		if input.SubRunID != "" {
			output["subRunId"] = input.SubRunID
		}
		if input.Item != "" {
			output["item"] = input.Item
		}
		if input.BodyStepName != "" {
			output["bodyStepName"] = input.BodyStepName
		}
	}
	if input.Workspace != "" {
		output["workspace"] = input.Workspace
	}
	if input.Path != "" {
		output["path"] = input.Path
	}
	if input.Prefix != "" {
		output["prefix"] = input.Prefix
	}
	if input.URI != "" {
		output["uri"] = input.URI
	}

	return resultWithLinks(readResultMessage(input, data), readResourceLinks(input.URI)...), output, nil
}

func readResultMessage(input readInput, data any) string {
	if input.Target != readTargetDAGs {
		return "Dagu read completed."
	}

	payload, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return "Dagu read completed."
	}
	return "Dagu read completed.\n\n" + string(payload)
}

func dagProfileData(name string, selection frontendapi.DAGProfileSelection) map[string]any {
	source := "none"
	if selection.Configured != "" {
		source = "dag"
	} else if selection.Effective != "" {
		source = "workspace"
	}
	return map[string]any{
		"dagName":           name,
		"configuredProfile": nullableString(selection.Configured),
		"effectiveProfile":  nullableString(selection.Effective),
		"source":            source,
	}
}

// parseReadToolInput parses the read tool's arguments. While namespaces are
// on, it takes namespace and library too.
func parseReadToolInput(raw json.RawMessage, namespaces bool) (readInput, *readToolError) {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return readInput{}, invalidToolInput("Tool input must be a JSON object.", "")
	}
	if namespaces {
		if msg := aliasLegacyNamespace(fields); msg != "" {
			return readInput{}, invalidToolInput(msg, fieldNamespace)
		}
	}

	values := make(map[string]string, len(fields))
	limit := 0
	library := false
	emptyTarget := false
	for field, value := range fields {
		namespaceField := namespaces && (field == fieldNamespace || field == fieldLibrary)
		if !isReadInputField(field) && !namespaceField {
			return readInput{}, &readToolError{
				Code:    readErrorInvalidToolInput,
				Message: "Unknown field " + field + ".",
				Field:   field,
			}
		}

		if string(value) == "null" {
			continue
		}
		if field == fieldLibrary {
			if err := json.Unmarshal(value, &library); err != nil {
				return readInput{}, invalidToolInput("Field library must be a boolean.", fieldLibrary)
			}
			continue
		}
		if field == readFieldLimit {
			if err := json.Unmarshal(value, &limit); err != nil {
				return readInput{}, invalidToolInput("Field limit must be an integer.", readFieldLimit)
			}
			if limit < 1 || limit > readWikiSearchMaxLimit {
				return readInput{}, invalidToolInput("Field limit must be between 1 and 50.", readFieldLimit)
			}
			continue
		}
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			return readInput{}, invalidToolInput("Field "+field+" must be a string.", field)
		}
		// A password is significant in full, including surrounding spaces.
		// Every other string field is trimmed, and an empty result is absent.
		if field != readFieldPassword {
			text = strings.TrimSpace(text)
		}
		if text == "" {
			if field == readFieldTarget {
				emptyTarget = true
			}
			continue
		}
		values[field] = text
	}

	if values[readFieldURI] != "" {
		var mixed []string
		for _, field := range []string{
			readFieldTarget,
			readFieldName,
			readFieldDAGRunID,
			readFieldSubRunID,
			readFieldStepName,
			readFieldItem,
			readFieldBodyStepName,
			readFieldQuery,
			readFieldWorkspace,
			readFieldPath,
			readFieldPassword,
			readFieldSearch,
			readFieldPrefix,
			readFieldCursor,
			fieldNamespace,
		} {
			if values[field] != "" {
				mixed = append(mixed, field)
			}
		}
		if library {
			mixed = append(mixed, fieldLibrary)
		}
		if len(mixed) > 0 {
			readErr := &readToolError{
				Code:    readErrorInvalidToolInput,
				Message: "URI mode cannot be combined with target-mode fields.",
				Details: map[string]any{
					"fields": mixed,
				},
			}
			if len(mixed) == 1 {
				readErr.Field = mixed[0]
			}
			return readInput{}, readErr
		}
		if limit != 0 {
			return readInput{}, invalidToolInput("URI mode cannot be combined with target-mode fields.", readFieldLimit)
		}
		return parseReadResourceURI(values[readFieldURI], namespaces)
	}

	target := canonicalReadTarget(values[readFieldTarget])
	if target == "" {
		if emptyTarget {
			return readInput{}, invalidToolInput("The target field is required for target mode.", readFieldTarget)
		}
		return readInput{}, invalidToolInput("Either target or uri is required.", "")
	}

	input := readInput{
		Target:       target,
		Name:         values[readFieldName],
		DAGRunID:     values[readFieldDAGRunID],
		SubRunID:     values[readFieldSubRunID],
		StepName:     values[readFieldStepName],
		Item:         values[readFieldItem],
		BodyStepName: values[readFieldBodyStepName],
		Query:        values[readFieldQuery],
		Workspace:    values[readFieldWorkspace],
		Path:         values[readFieldPath],
		Password:     values[readFieldPassword],
		Search:       values[readFieldSearch],
		Prefix:       values[readFieldPrefix],
		Cursor:       values[readFieldCursor],
		Limit:        limit,
		Namespace:    values[fieldNamespace],
		Library:      library,
	}
	if err := validateTargetReadInput(&input, namespaces); err != nil {
		return readInput{}, err
	}
	return input, nil
}

func isReadInputField(field string) bool {
	switch field {
	case readFieldTarget,
		readFieldName,
		readFieldDAGRunID,
		readFieldSubRunID,
		readFieldStepName,
		readFieldItem,
		readFieldBodyStepName,
		readFieldQuery,
		readFieldWorkspace,
		readFieldPath,
		readFieldPassword,
		readFieldSearch,
		readFieldPrefix,
		readFieldCursor,
		readFieldLimit,
		readFieldURI:
		return true
	default:
		return false
	}
}

func canonicalReadTarget(target string) string {
	switch target {
	case legacyReadTargetDocs:
		return readTargetWiki
	case legacyReadTargetDoc:
		return readTargetWikiPage
	case legacyReadTargetDocSearch:
		return readTargetWikiSearch
	default:
		return target
	}
}

// parseReadResourceURI parses a resource URI of the read tool. While
// namespaces are on, the first segment of a wiki URI names a namespace, and a
// DAG or run URI names its namespace with the namespace and library query
// parameters.
func parseReadResourceURI(rawURI string, namespaces bool) (readInput, *readToolError) {
	if !namespaces {
		input, readErr := parseResourceURI(rawURI)
		if readErr == nil {
			input.space = wikiSpace{name: input.Workspace}
		}
		return input, readErr
	}
	resource, readErr := parseReadResourcePath(rawURI)
	if readErr != nil {
		return readInput{}, readErr
	}
	switch resource.host {
	case readTargetWiki, legacyReadTargetDocs:
		return parseNamespaceWikiURI(resource)
	case readTargetDAGs, readTargetRuns:
		ref, rest, problem := splitNamespaceQuery(resource.query)
		if problem != "" {
			return readInput{}, invalidResourceURI(rawURI, problem)
		}
		base, _, _ := strings.Cut(rawURI, "?")
		input, readErr := parseResourceURI(uriWithQuery(base, rest))
		if readErr != nil {
			readErr.URI = rawURI
			return readInput{}, readErr
		}
		input.Namespace, input.Library = ref.name, ref.library
		if readErr := validateReadNamespace(&input); readErr != nil {
			readErr.Code, readErr.URI, readErr.Field = readErrorInvalidResourceURI, rawURI, ""
			return readInput{}, readErr
		}
		input.URI = ref.scopeURI(input.URI)
		return input, nil
	default:
		return parseResourceURI(rawURI)
	}
}

// parseNamespaceWikiURI parses a wiki URI while namespaces are on:
// dagu://wiki and dagu://wiki/{namespace} list a namespace's pages, the default
// namespace's for the first, and dagu://wiki/{namespace}/{path} reads a page.
func parseNamespaceWikiURI(resource readResourcePath) (readInput, *readToolError) {
	rawURI := resource.rawURI
	switch len(resource.segments) {
	case 0, 1:
		if err := validateReadQuery(readTargetWiki, resource.query, true, rawURI); err != nil {
			return readInput{}, err
		}
		input := readInput{Target: readTargetWiki, Query: resource.query}
		if len(resource.segments) == 1 {
			input.Namespace = resource.segments[0]
		}
		input.space = wikiSpace{name: input.ref().namespaceName(), namespace: true}
		input.URI = uriWithQuery(input.space.collectionURI(), resource.query)
		if len(resource.segments) == 0 {
			input.URI = uriWithQuery(readResourceWikiCollectionURI, resource.query)
		}
		return input, nil
	case 2:
		if resource.query != "" {
			return readInput{}, invalidResourceURI(rawURI, "Wiki page resources do not support query parameters.")
		}
		input := readInput{
			Target:    readTargetWikiPage,
			Namespace: resource.segments[0],
			Path:      resource.segments[1],
		}
		if err := validateTargetReadInput(&input, true); err != nil {
			err.Code = readErrorInvalidResourceURI
			err.URI = rawURI
			err.Field = ""
			return readInput{}, err
		}
		return input, nil
	default:
		return readInput{}, invalidResourceURI(rawURI, "Unsupported Wiki resource path.")
	}
}

// parseResourceURI parses a resource URI as it reads while namespaces are
// off.
func parseResourceURI(rawURI string) (readInput, *readToolError) {
	resource, readErr := parseReadResourcePath(rawURI)
	if readErr != nil {
		return readInput{}, readErr
	}

	switch resource.host {
	case readTargetReference:
		if resource.query != "" {
			return readInput{}, invalidResourceURI(rawURI, "Reference resources do not support query parameters.")
		}
		switch len(resource.segments) {
		case 0:
			return readInput{Target: readTargetReferences, URI: readResourceReferenceCollectionURI}, nil
		case 1:
			return readInput{
				Target: readTargetReference,
				Name:   resource.segments[0],
				URI:    readReferenceURI(resource.segments[0]),
			}, nil
		default:
			return readInput{}, invalidResourceURI(rawURI, "Unsupported reference resource path.")
		}
	case readTargetDAGs:
		switch {
		case len(resource.segments) == 0:
			if err := validateReadQuery(readTargetDAGs, resource.query, true, rawURI); err != nil {
				return readInput{}, err
			}
			return readInput{
				Target: readTargetDAGs,
				Query:  resource.query,
				URI:    uriWithQuery(readResourceDAGsCollectionURI, resource.query),
			}, nil
		case len(resource.segments) == 2 && resource.segments[1] == "spec":
			if resource.query != "" {
				return readInput{}, invalidResourceURI(rawURI, "DAG spec resources do not support query parameters.")
			}
			if err := ir.ValidateDAGName(resource.segments[0]); err != nil {
				return readInput{}, invalidResourceURI(rawURI, "Invalid DAG name: "+err.Error())
			}
			return readInput{
				Target: readTargetDAGSpec,
				Name:   resource.segments[0],
				URI:    dagSpecURI(resource.segments[0]),
			}, nil
		default:
			return readInput{}, invalidResourceURI(rawURI, "Unsupported DAG resource path.")
		}
	case readTargetWiki, legacyReadTargetDocs:
		switch len(resource.segments) {
		case 0:
			if err := validateReadQuery(readTargetWiki, resource.query, true, rawURI); err != nil {
				return readInput{}, err
			}
			return readInput{
				Target:    readTargetWiki,
				Workspace: "all",
				Query:     resource.query,
				URI:       uriWithQuery(readResourceWikiCollectionURI, resource.query),
			}, nil
		case 1:
			if resource.segments[0] == "all" {
				return readInput{}, invalidResourceURI(rawURI, "Use dagu://wiki for the all-workspaces collection.")
			}
			if err := validateReadQuery(readTargetWiki, resource.query, true, rawURI); err != nil {
				return readInput{}, err
			}
			return readInput{
				Target:    readTargetWiki,
				Workspace: resource.segments[0],
				Query:     resource.query,
				URI:       uriWithQuery(wikiCollectionURI(resource.segments[0]), resource.query),
			}, nil
		case 2:
			if resource.query != "" {
				return readInput{}, invalidResourceURI(rawURI, "Wiki page resources do not support query parameters.")
			}
			if resource.segments[0] == "all" {
				return readInput{}, invalidResourceURI(rawURI, "A Wiki page resource requires a concrete workspace.")
			}
			input := readInput{
				Target:    readTargetWikiPage,
				Workspace: resource.segments[0],
				Path:      resource.segments[1],
				URI:       wikiPageURI(resource.segments[0], resource.segments[1]),
			}
			if err := validateTargetReadInput(&input, false); err != nil {
				err.Code = readErrorInvalidResourceURI
				err.URI = rawURI
				err.Field = ""
				return readInput{}, err
			}
			return input, nil
		default:
			return readInput{}, invalidResourceURI(rawURI, "Unsupported Wiki resource path.")
		}
	case readTargetRuns:
		switch {
		case len(resource.segments) == 0:
			if err := validateReadQuery(readTargetRuns, resource.query, true, rawURI); err != nil {
				return readInput{}, err
			}
			return readInput{
				Target: readTargetRuns,
				Query:  resource.query,
				URI:    uriWithQuery(readResourceRunsCollectionURI, resource.query),
			}, nil
		case len(resource.segments) == 2:
			if resource.query != "" {
				return readInput{}, invalidResourceURI(rawURI, "DAG-run resources do not support query parameters.")
			}
			return readInput{
				Target:   readTargetRun,
				Name:     resource.segments[0],
				DAGRunID: resource.segments[1],
				URI:      runURI(resource.segments[0], resource.segments[1]),
			}, nil
		case len(resource.segments) == 3 && resource.segments[2] == "logs":
			if err := validateReadQuery(readTargetRunLogs, resource.query, true, rawURI); err != nil {
				return readInput{}, err
			}
			return readInput{
				Target:   readTargetRunLogs,
				Name:     resource.segments[0],
				DAGRunID: resource.segments[1],
				Query:    resource.query,
				URI:      runLogsURIWithQuery(resource.segments[0], resource.segments[1], resource.query),
			}, nil
		case len(resource.segments) == 5 && resource.segments[2] == "steps" && resource.segments[4] == "logs":
			if err := validateReadQuery(readTargetStepLog, resource.query, true, rawURI); err != nil {
				return readInput{}, err
			}
			return readInput{
				Target:   readTargetStepLog,
				Name:     resource.segments[0],
				DAGRunID: resource.segments[1],
				StepName: resource.segments[3],
				Query:    resource.query,
				URI:      uriWithQuery(stepLogURI(resource.segments[0], resource.segments[1], resource.segments[3]), resource.query),
			}, nil
		case isSubRunResourceSegments(resource.segments):
			if resource.query != "" {
				return readInput{}, invalidResourceURI(rawURI, "Sub DAG-run resources do not support query parameters.")
			}
			return readInput{
				Target:   readTargetRun,
				Name:     resource.segments[0],
				DAGRunID: resource.segments[1],
				SubRunID: resource.segments[3],
				URI:      subRunURI(resource.segments[0], resource.segments[1], resource.segments[3]),
			}, nil
		case isSubRunLogsResourceSegments(resource.segments):
			if err := validateReadQuery(readTargetRunLogs, resource.query, true, rawURI); err != nil {
				return readInput{}, err
			}
			return readInput{
				Target:   readTargetRunLogs,
				Name:     resource.segments[0],
				DAGRunID: resource.segments[1],
				SubRunID: resource.segments[3],
				Query:    resource.query,
				URI:      uriWithQuery(subRunURI(resource.segments[0], resource.segments[1], resource.segments[3])+"/logs", resource.query),
			}, nil
		case isSubStepLogResourceSegments(resource.segments):
			if err := validateReadQuery(readTargetStepLog, resource.query, true, rawURI); err != nil {
				return readInput{}, err
			}
			return readInput{
				Target:   readTargetStepLog,
				Name:     resource.segments[0],
				DAGRunID: resource.segments[1],
				SubRunID: resource.segments[3],
				StepName: resource.segments[5],
				Query:    resource.query,
				URI:      uriWithQuery(subStepLogURI(resource.segments[0], resource.segments[1], resource.segments[3], resource.segments[5]), resource.query),
			}, nil
		default:
			foreach, ok := parseForeachResource(resource.segments)
			if !ok {
				return readInput{}, invalidResourceURI(rawURI, "Unsupported DAG-run resource path.")
			}
			if foreach.queryTarget() == "" && resource.query != "" {
				return readInput{}, invalidResourceURI(rawURI, "Foreach item resources do not support query parameters.")
			}
			if err := validateReadQuery(foreach.queryTarget(), resource.query, true, rawURI); err != nil {
				return readInput{}, err
			}
			return foreach.readInput(resource.query), nil
		}
	default:
		return readInput{}, &readToolError{
			Code:    readErrorUnsupportedResource,
			Message: "Unsupported resource family.",
			URI:     rawURI,
		}
	}
}

func parseReadResourcePath(rawURI string) (readResourcePath, *readToolError) {
	parsed, err := url.Parse(rawURI)
	if err != nil || parsed.Scheme != readResourceScheme || parsed.Host == "" {
		return readResourcePath{}, invalidResourceURI(rawURI, "Invalid dagu resource URI.")
	}
	segments, err := uriPathSegments(parsed)
	if err != nil {
		return readResourcePath{}, invalidResourceURI(rawURI, "Invalid dagu resource URI path.")
	}
	return readResourcePath{
		rawURI:   rawURI,
		host:     parsed.Host,
		segments: segments,
		query:    parsed.RawQuery,
	}, nil
}

// readTargetTakesNamespace reports whether a read target addresses one
// namespace's data while namespaces are on, as its REST path takes namespace.
func readTargetTakesNamespace(target string) bool {
	switch target {
	case readTargetReferences, readTargetReference, readTargetWorkbook, readTargetSandboxes, readTargetUpgrade:
		return false
	default:
		return true
	}
}

// readTargetTakesLibrary reports whether a read target reads library DAGs
// or their runs with library, as its REST path takes library.
func readTargetTakesLibrary(target string) bool {
	switch target {
	case readTargetDAGs, readTargetDAG, readTargetDAGSpec, readTargetDAGSearch,
		readTargetRuns, readTargetRun, readTargetDiagnose, readTargetRunLogs, readTargetStepLog,
		readTargetForeachItems, readTargetForeachItem:
		return true
	default:
		return false
	}
}

// readTargetAddressesDAG reports whether a read target reads one DAG, whose
// not-found error names the namespaces that have it.
func readTargetAddressesDAG(target string) bool {
	return target == readTargetDAG || target == readTargetDAGSpec || target == readTargetDAGProfile
}

func isWikiReadTarget(target string) bool {
	return target == readTargetWiki || target == readTargetWikiPage || target == readTargetWikiSearch
}

// validateReadNamespace checks the namespace fields of input while namespaces
// are on, and selects the wiki space and the search of every namespace.
func validateReadNamespace(input *readInput) *readToolError {
	refuse := func(field, message string) *readToolError {
		return &readToolError{Code: readErrorInvalidToolInput, Message: message, Target: input.Target, Field: field}
	}
	if input.Namespace != "" && !readTargetTakesNamespace(input.Target) {
		return refuse(fieldNamespace, namespaceFieldHint(fieldNamespace, "target "+input.Target))
	}
	if input.Library && !readTargetTakesLibrary(input.Target) {
		return refuse(fieldLibrary, namespaceFieldHint(fieldLibrary, "target "+input.Target))
	}
	switch {
	case isWikiReadTarget(input.Target):
		if input.Workspace != "" {
			return refuse(readFieldWorkspace, "The workspace field does not apply to Wiki targets while namespaces are on: name the namespace with namespace, "+
				"and give a page of a v2 workspace by its path in the default namespace's Wiki, such as ops/runbook.")
		}
		input.space = wikiSpace{name: input.ref().namespaceName(), namespace: true}
		if input.Target == readTargetWikiSearch && input.Namespace == "" {
			input.space.name, input.acrossNamespaces = "", true
		}
	case input.Target == readTargetDAGSearch:
		if input.Workspace != "" {
			return refuse(readFieldWorkspace, "The workspace field does not apply to dag_search while namespaces are on: name the namespace with namespace, "+
				"or omit it to search every namespace you can see.")
		}
		input.acrossNamespaces = input.Namespace == "" && !input.Library
	case input.Target == readTargetConnections || input.Target == readTargetConnection:
		if input.Workspace != "" {
			return refuse(readFieldWorkspace, "The workspace field does not apply to connections while namespaces are on: a namespace owns its connections, so name it with namespace.")
		}
	}
	return nil
}

// wikiCollectionURIOf returns the URI of the Wiki collection input lists.
func (input readInput) wikiCollectionURIOf() string {
	if input.space.namespace {
		return input.space.collectionURI()
	}
	return wikiCollectionURI(input.Workspace)
}

// wikiPageURIOf returns the URI of the Wiki page at path of input's space.
func (input readInput) wikiPageURIOf(path string) string {
	if input.space.namespace {
		return input.space.pageURI(input.space.name, path)
	}
	return wikiPageURI(input.Workspace, path)
}

// validateTargetReadInput checks the fields of input for its target and
// fills in their defaults. While namespaces are on, it checks the namespace
// fields too.
func validateTargetReadInput(input *readInput, namespaces bool) *readToolError {
	if namespaces {
		if err := validateReadNamespace(input); err != nil {
			return err
		}
	}
	if err := validateTargetFields(input, namespaces); err != nil {
		return err
	}
	if namespaces {
		input.URI = input.ref().scopeURI(input.URI)
	} else {
		input.space = wikiSpace{name: input.Workspace}
	}
	return nil
}

func validateTargetFields(input *readInput, namespaces bool) *readToolError {
	stepTarget := input.Target == readTargetStepLog || input.Target == readTargetForeachItems || input.Target == readTargetForeachItem
	if input.StepName != "" && !stepTarget {
		return invalidTargetField(input.Target, readFieldStepName)
	}
	if input.SubRunID != "" && input.Target != readTargetRun && input.Target != readTargetRunLogs && !stepTarget {
		return invalidTargetField(input.Target, readFieldSubRunID)
	}
	if input.Item != "" && input.Target != readTargetStepLog && input.Target != readTargetForeachItem && input.Target != readTargetSyncItem {
		return invalidTargetField(input.Target, readFieldItem)
	}
	if input.BodyStepName != "" && input.Target != readTargetStepLog {
		return invalidTargetField(input.Target, readFieldBodyStepName)
	}
	workspaceTarget := input.Target == readTargetWiki || input.Target == readTargetWikiPage ||
		input.Target == readTargetWikiSearch || input.Target == readTargetDAGSearch ||
		input.Target == readTargetConnections || input.Target == readTargetConnection
	searchTarget := input.Target == readTargetWikiSearch || input.Target == readTargetDAGSearch
	if input.Workspace != "" && !workspaceTarget {
		return invalidTargetField(input.Target, readFieldWorkspace)
	}
	if input.Path != "" && input.Target != readTargetWikiPage && input.Target != readTargetWorkbook && input.Target != readTargetSkillFile {
		return invalidTargetField(input.Target, readFieldPath)
	}
	if input.Password != "" && input.Target != readTargetWorkbook {
		return invalidTargetField(input.Target, readFieldPassword)
	}
	if input.Search != "" && !searchTarget {
		return invalidTargetField(input.Target, readFieldSearch)
	}
	if input.Prefix != "" && input.Target != readTargetWiki && input.Target != readTargetWikiSearch {
		return invalidTargetField(input.Target, readFieldPrefix)
	}
	if input.Cursor != "" && !searchTarget && input.Target != readTargetSync {
		return invalidTargetField(input.Target, readFieldCursor)
	}
	if input.Limit != 0 && !searchTarget && input.Target != readTargetSync {
		return invalidTargetField(input.Target, readFieldLimit)
	}
	if input.Prefix != "" {
		if err := wiki.ValidatePageID(input.Prefix); err != nil {
			return invalidTargetValue(input.Target, readFieldPrefix, err.Error())
		}
	}
	switch input.Target {
	case readTargetReferences:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
	case readTargetReference:
		if input.Name == "" {
			input.Name = "authoring"
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
		input.URI = readReferenceURI(input.Name)
	case readTargetDAGs:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if err := validateReadQuery(input.Target, input.Query, false, ""); err != nil {
			return err
		}
	case readTargetDAG, readTargetDAGProfile:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if err := ir.ValidateDAGName(input.Name); err != nil {
			return invalidTargetValue(input.Target, readFieldName, "Invalid DAG name: "+err.Error())
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
	case readTargetDAGSpec:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if err := ir.ValidateDAGName(input.Name); err != nil {
			return invalidTargetValue(input.Target, readFieldName, "Invalid DAG name: "+err.Error())
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
		input.URI = dagSpecURI(input.Name)
	case readTargetDAGSearch:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
		if input.Workspace == "" && !namespaces {
			input.Workspace = "all"
		}
		if input.Search == "" {
			return missingTargetField(input.Target, readFieldSearch)
		}
	case readTargetWiki:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Workspace == "" && !namespaces {
			input.Workspace = "all"
		}
		if input.Prefix != "" {
			values, err := url.ParseQuery(input.Query)
			if err != nil {
				return readQueryError(input.Target, false, "", "Query contains malformed URL encoding.")
			}
			if values.Has(readFieldPrefix) {
				return invalidTargetValue(input.Target, readFieldPrefix, "The prefix field and query parameter cannot both be set.")
			}
			values.Set(readFieldPrefix, input.Prefix)
			input.Query = values.Encode()
		}
		if err := validateReadQuery(input.Target, input.Query, false, ""); err != nil {
			return err
		}
		input.URI = uriWithQuery(input.wikiCollectionURIOf(), input.Query)
	case readTargetWorkbook:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
		if strings.TrimSpace(input.Path) == "" {
			return missingTargetField(input.Target, readFieldPath)
		}
		if err := workbook.CheckExtension(input.Path); err != nil {
			return invalidTargetValue(input.Target, readFieldPath, err.Error())
		}
	case readTargetSkills:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
	case readTargetSkill, readTargetSkillFile:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if !skill.IsSafeFolderName(input.Name) {
			return invalidTargetValue(input.Target, readFieldName, "The name field must be the name of a skill folder: no path separator, no leading dot, 255 bytes at most.")
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
		if input.Target == readTargetSkillFile {
			if input.Path == "" {
				return missingTargetField(input.Target, readFieldPath)
			}
			if _, err := skill.CheckExistingPath(input.Path); err != nil {
				return invalidTargetValue(input.Target, readFieldPath, "Invalid skill file path: "+err.Error())
			}
		}
	case readTargetWikiPage:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
		if input.Workspace == "" && !namespaces {
			return missingTargetField(input.Target, readFieldWorkspace)
		}
		if input.Workspace == "all" {
			return invalidTargetValue(input.Target, readFieldWorkspace, "The workspace field must identify default or one named workspace for target wiki_page.")
		}
		if input.Path == "" {
			return missingTargetField(input.Target, readFieldPath)
		}
		if err := wiki.ValidatePageID(input.Path); err != nil {
			return invalidTargetValue(input.Target, readFieldPath, err.Error())
		}
		input.URI = input.wikiPageURIOf(input.Path)
	case readTargetWikiSearch:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
		if input.Workspace == "" && !namespaces {
			input.Workspace = "all"
		}
		if input.Search == "" {
			return missingTargetField(input.Target, readFieldSearch)
		}
	case readTargetRuns:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if err := validateReadQuery(input.Target, input.Query, false, ""); err != nil {
			return err
		}
	case readTargetRun:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID == "" {
			return missingTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
		if input.SubRunID != "" {
			input.URI = subRunURI(input.Name, input.DAGRunID, input.SubRunID)
		} else {
			input.URI = runURI(input.Name, input.DAGRunID)
		}
	case readTargetDiagnose:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID == "" {
			return missingTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
	case readTargetRunLogs:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID == "" {
			return missingTargetField(input.Target, readFieldDAGRunID)
		}
		if err := validateReadQuery(input.Target, input.Query, false, ""); err != nil {
			return err
		}
		input.URI = runLogsURIWithQuery(input.Name, input.DAGRunID, input.Query)
		if input.SubRunID != "" {
			input.URI = uriWithQuery(subRunURI(input.Name, input.DAGRunID, input.SubRunID)+"/logs", input.Query)
		}
	case readTargetStepLog:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID == "" {
			return missingTargetField(input.Target, readFieldDAGRunID)
		}
		if input.StepName == "" {
			return missingTargetField(input.Target, readFieldStepName)
		}
		if err := validateReadQuery(input.Target, input.Query, false, ""); err != nil {
			return err
		}
		addr := runAddress{name: input.Name, dagRunID: input.DAGRunID, subRunID: input.SubRunID}
		switch {
		case input.Item != "" && input.BodyStepName == "":
			return missingTargetField(input.Target, readFieldBodyStepName)
		case input.Item == "" && input.BodyStepName != "":
			return missingTargetField(input.Target, readFieldItem)
		case input.Item != "":
			input.URI = uriWithQuery(addr.foreachStepLogURI(input.StepName, input.Item, input.BodyStepName), input.Query)
		default:
			input.URI = uriWithQuery(addr.stepLogURI(input.StepName), input.Query)
		}
	case readTargetForeachItems, readTargetForeachItem:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID == "" {
			return missingTargetField(input.Target, readFieldDAGRunID)
		}
		if input.StepName == "" {
			return missingTargetField(input.Target, readFieldStepName)
		}
		addr := runAddress{name: input.Name, dagRunID: input.DAGRunID, subRunID: input.SubRunID}
		if input.Target == readTargetForeachItem {
			if input.Item == "" {
				return missingTargetField(input.Target, readFieldItem)
			}
			if input.Query != "" {
				return invalidTargetField(input.Target, readFieldQuery)
			}
			input.URI = addr.foreachItemURI(input.StepName, input.Item)
			break
		}
		if err := validateReadQuery(input.Target, input.Query, false, ""); err != nil {
			return err
		}
		input.URI = uriWithQuery(addr.foreachItemsURI(input.StepName), input.Query)
	case readTargetNodes:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if err := validateReadQuery(input.Target, input.Query, false, ""); err != nil {
			return err
		}
	case readTargetNode:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
	case readTargetInventories, readTargetSandboxes, readTargetUpgrade:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
	case readTargetConnections:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if err := validateReadQuery(input.Target, input.Query, false, ""); err != nil {
			return err
		}
	case readTargetConnection:
		if input.Name == "" {
			return missingTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
	case readTargetSync, readTargetSyncItem:
		if input.Name != "" {
			return invalidTargetField(input.Target, readFieldName)
		}
		if input.DAGRunID != "" {
			return invalidTargetField(input.Target, readFieldDAGRunID)
		}
		if input.Query != "" {
			return invalidTargetField(input.Target, readFieldQuery)
		}
		if input.Target == readTargetSyncItem && input.Item == "" {
			return missingTargetField(input.Target, readFieldItem)
		}
	default:
		return unsupportedReadTargetError(input.Target)
	}
	return nil
}

func validateReadQuery(target, rawQuery string, uriMode bool, rawURI string) *readToolError {
	rawQuery = strings.TrimSpace(rawQuery)
	if rawQuery == "" {
		return nil
	}
	if strings.HasPrefix(rawQuery, "?") {
		return readQueryError(target, uriMode, rawURI, "Query must not start with '?'.")
	}

	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return readQueryError(target, uriMode, rawURI, "Query contains malformed URL encoding.")
	}
	if target == readTargetStepLog {
		positioning := 0
		for _, key := range []string{"tail", "head", "offset"} {
			if values.Has(key) {
				positioning++
			}
		}
		if positioning > 1 || (values.Has("limit") && (values.Has("tail") || values.Has("head"))) {
			return readQueryError(target, uriMode, rawURI, "Use only one step log positioning mode; limit may be used alone or with offset.")
		}
	}

	for key, rawValues := range values {
		if !isAllowedReadQueryParam(target, key) {
			return readQueryError(target, uriMode, rawURI, "Unsupported query parameter.")
		}
		if len(rawValues) > 1 && (target != readTargetRuns || key != "status") {
			return readQueryError(target, uriMode, rawURI, "Query parameter must not be repeated.")
		}
		for _, rawValue := range rawValues {
			value := strings.TrimSpace(rawValue)
			if value == "" {
				return readQueryError(target, uriMode, rawURI, "Query parameter value must not be empty.")
			}
			if !validReadQueryValue(target, key, value) {
				return readQueryError(target, uriMode, rawURI, "Query parameter value is outside the allowed range.")
			}
		}
	}
	return nil
}

func isAllowedReadQueryParam(target, key string) bool {
	switch target {
	case readTargetDAGs:
		switch key {
		case "page", "perPage", "name", "labels", "active", "sort", "order":
			return true
		}
	case readTargetWiki:
		switch key {
		case "page", "perPage", "flat", "sort", "order", "prefix":
			return true
		}
	case readTargetRuns:
		switch key {
		case "name", "dagRunId", "status", "fromDate", "toDate", "limit", "cursor", "labels":
			return true
		}
	case readTargetRunLogs:
		switch key {
		case "tail":
			return true
		}
	case readTargetStepLog:
		switch key {
		case "tail", "head", "offset", "limit", "stream":
			return true
		}
	case readTargetForeachItems:
		switch key {
		case "parent", "status", "page", "perPage":
			return true
		}
	case readTargetNodes:
		switch key {
		case "labels", "inventory", "name", "page", "perPage":
			return true
		}
	case readTargetConnections:
		switch key {
		case "page", "perPage":
			return true
		}
	}
	return false
}

func validReadQueryValue(target, key, value string) bool {
	switch target {
	case readTargetDAGs:
		switch key {
		case "page":
			return validIntRange(value, 1, 0)
		case "perPage":
			return validIntRange(value, 1, 200)
		case "name":
			return value != ""
		case "labels":
			return validCommaList(value)
		case "active":
			return value == "true" || value == "false"
		case "sort":
			return value == "name" || value == "nextRun"
		case "order":
			return value == "asc" || value == "desc"
		}
	case readTargetWiki:
		switch key {
		case "page":
			return validIntRange(value, 1, 0)
		case "perPage":
			return validIntRange(value, 1, 200)
		case "flat":
			return value == "true" || value == "false"
		case "sort":
			return value == "name" || value == "type" || value == "mtime"
		case "order":
			return value == "asc" || value == "desc"
		case "prefix":
			return wiki.ValidatePageID(value) == nil
		}
	case readTargetRuns:
		switch key {
		case "name", "dagRunId", "cursor":
			return value != ""
		case "status":
			return validIntRange(value, 0, 8)
		case "fromDate", "toDate":
			_, err := strconv.ParseInt(value, 10, 64)
			return err == nil
		case "limit":
			return validIntRange(value, 1, 500)
		case "labels":
			return validCommaList(value)
		}
	case readTargetRunLogs:
		switch key {
		case "tail":
			return validIntRange(value, 1, readLogMaxLines)
		}
	case readTargetStepLog:
		switch key {
		case "tail", "head", "limit":
			return validIntRange(value, 1, readLogMaxLines)
		case "offset":
			return validIntRange(value, 1, 0)
		case "stream":
			return value == "stdout" || value == "stderr"
		}
	case readTargetForeachItems:
		return validForeachItemsQueryValue(key, value)
	case readTargetNodes:
		// The inventory API checks the selector and the inventory, and its
		// message names what is wrong.
		switch key {
		case "labels", "inventory", "name":
			return value != ""
		case "page":
			return validIntRange(value, 1, 0)
		case "perPage":
			return validIntRange(value, 1, 200)
		}
	case readTargetConnections:
		switch key {
		case "page":
			return validIntRange(value, 1, 0)
		case "perPage":
			return validIntRange(value, 1, 200)
		}
	}
	return false
}

// stepLogReadOptions maps a validated step_log query string onto step log
// read options. Values were already range-checked, so parse failures are
// treated as absent.
func stepLogReadOptions(rawQuery string) frontendapi.StepLogReadOptions {
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return frontendapi.StepLogReadOptions{}
	}
	intValue := func(key string) int {
		n, err := strconv.Atoi(values.Get(key))
		if err != nil || n < 0 {
			return 0
		}
		return n
	}
	return frontendapi.StepLogReadOptions{
		Tail:   intValue("tail"),
		Head:   intValue("head"),
		Offset: intValue("offset"),
		Limit:  intValue("limit"),
		Stream: values.Get("stream"),
	}
}

func validIntRange(value string, minValue, maxValue int) bool {
	n, err := strconv.Atoi(value)
	if err != nil {
		return false
	}
	if n < minValue {
		return false
	}
	return maxValue == 0 || n <= maxValue
}

func validCommaList(value string) bool {
	for item := range strings.SplitSeq(value, ",") {
		if strings.TrimSpace(item) == "" {
			return false
		}
	}
	return true
}

func readReferenceCollection() map[string]any {
	items := make([]map[string]any, 0, len(referenceResources()))
	for _, ref := range referenceResources() {
		items = append(items, map[string]any{
			"name":     ref.topic,
			"uri":      ref.uri,
			"mimeType": resourceMIMEText,
		})
	}
	return map[string]any{"items": items}
}

func normalizeDAGList(raw any) (map[string]any, error) {
	var resp daguapi.ListDAGs200JSONResponse
	switch data := raw.(type) {
	case daguapi.ListDAGs200JSONResponse:
		resp = data
	case *daguapi.ListDAGs200JSONResponse:
		resp = *data
	default:
		return nil, fmt.Errorf("unexpected DAG list response %T", raw)
	}

	items := make([]map[string]any, 0, len(resp.Dags))
	for _, dag := range resp.Dags {
		name := dag.FileName
		if name == "" {
			name = dag.Dag.Name
		}
		item := map[string]any{
			"name":      name,
			"uri":       dagSpecURI(name),
			"suspended": dag.Suspended,
		}
		if dag.Dag.Description != nil && *dag.Dag.Description != "" {
			item["description"] = *dag.Dag.Description
		}
		if schedules := scheduleStrings(dag.Dag.Schedule); len(schedules) > 0 {
			item["schedule"] = schedules
		}
		if dag.Dag.RestartPolicy != nil {
			item["restartPolicy"] = string(*dag.Dag.RestartPolicy)
		}
		if dag.Dag.Labels != nil && len(*dag.Dag.Labels) > 0 {
			item["labels"] = *dag.Dag.Labels
		}
		if dag.NextRun != nil {
			item["nextRun"] = dag.NextRun.Format(time.RFC3339)
		}
		// A run keeps the name its DAG gives it, which may differ from the
		// file's name.
		runName := string(dag.LatestDAGRun.Name)
		if runName == "" {
			runName = name
		}
		if latest := runSummaryEntry(
			runName,
			string(dag.LatestDAGRun.DagRunId),
			dag.LatestDAGRun.Status,
			string(dag.LatestDAGRun.StatusLabel),
			dag.LatestDAGRun.StartedAt,
			dag.LatestDAGRun.FinishedAt,
		); latest != nil {
			item["latestRun"] = latest
		}
		if len(dag.Errors) > 0 {
			item["errors"] = dag.Errors
		}
		items = append(items, item)
	}
	out := map[string]any{
		"items":      items,
		"pagination": resp.Pagination,
	}
	if len(resp.Errors) > 0 {
		out["errors"] = resp.Errors
	}
	return out, nil
}

func normalizeDAGDetails(raw any, fallbackName string) (map[string]any, error) {
	var resp daguapi.GetDAGDetails200JSONResponse
	switch data := raw.(type) {
	case daguapi.GetDAGDetails200JSONResponse:
		resp = data
	case *daguapi.GetDAGDetails200JSONResponse:
		resp = *data
	default:
		return nil, fmt.Errorf("unexpected DAG details response %T", raw)
	}

	dag := resp.Dag
	name := fallbackName
	if dag != nil && dag.Name != "" {
		name = dag.Name
	}
	out := map[string]any{
		"name": name,
		// A spec is read by its file's name, which the DAG's name may differ
		// from.
		"specUri":   dagSpecURI(fallbackName),
		"suspended": resp.Suspended,
	}
	if dag != nil {
		if dag.Description != nil && *dag.Description != "" {
			out["description"] = *dag.Description
		}
		if schedules := scheduleStrings(dag.Schedule); len(schedules) > 0 {
			out["schedule"] = schedules
		}
		if dag.RestartPolicy != nil {
			out["restartPolicy"] = string(*dag.RestartPolicy)
			if dag.RestartWaitSec != nil {
				out["restartWaitSec"] = *dag.RestartWaitSec
			}
		}
		if dag.Labels != nil && len(*dag.Labels) > 0 {
			out["labels"] = *dag.Labels
		}
		if dag.Group != nil && *dag.Group != "" {
			out["group"] = *dag.Group
		}
		if dag.Queue != nil && *dag.Queue != "" {
			out["queue"] = *dag.Queue
		}
		if dag.Params != nil && len(*dag.Params) > 0 {
			out["params"] = *dag.Params
		}
		if dag.DefaultParams != nil && *dag.DefaultParams != "" {
			out["defaultParams"] = *dag.DefaultParams
		}
		if dag.NextRun != nil {
			out["nextRun"] = dag.NextRun.Format(time.RFC3339)
		}
		if dag.UpcomingRuns != nil && len(*dag.UpcomingRuns) > 0 {
			runs := make([]string, 0, len(*dag.UpcomingRuns))
			for _, run := range *dag.UpcomingRuns {
				runs = append(runs, run.Time.Format(time.RFC3339))
			}
			out["upcomingRuns"] = runs
			if dated := upcomingRunDates(*dag.UpcomingRuns); len(dated) > 0 {
				out["upcomingRunDates"] = dated
			}
		}
		if dag.Steps != nil && len(*dag.Steps) > 0 {
			steps := make([]map[string]any, 0, len(*dag.Steps))
			for _, step := range *dag.Steps {
				entry := map[string]any{"name": step.Name}
				if step.Id != nil && *step.Id != "" {
					entry["id"] = *step.Id
				}
				if step.Description != nil && *step.Description != "" {
					entry["description"] = *step.Description
				}
				steps = append(steps, entry)
			}
			out["steps"] = steps
		}
	}
	if latest := runSummaryEntry(
		name,
		string(resp.LatestDAGRun.DagRunId),
		resp.LatestDAGRun.Status,
		string(resp.LatestDAGRun.StatusLabel),
		resp.LatestDAGRun.StartedAt,
		resp.LatestDAGRun.FinishedAt,
	); latest != nil {
		out["latestRun"] = latest
	}
	if len(resp.Errors) > 0 {
		out["errors"] = resp.Errors
	}
	return out, nil
}

// scheduleStrings flattens API schedule entries into cron expressions and
// RFC 3339 one-off timestamps.
func scheduleStrings(schedules *[]daguapi.Schedule) []string {
	if schedules == nil {
		return nil
	}
	out := make([]string, 0, len(*schedules))
	for _, schedule := range *schedules {
		switch {
		case schedule.Expression != "":
			out = append(out, schedule.Expression)
		case schedule.At != nil:
			out = append(out, schedule.At.Format(time.RFC3339))
		}
	}
	return out
}

// runSummaryEntry returns a compact DAG-run reference, or nil when the source
// has no run ID (for example a DAG that has never run).
func runSummaryEntry(name, dagRunID string, status any, statusLabel, startedAt, finishedAt string) map[string]any {
	if dagRunID == "" {
		return nil
	}
	entry := map[string]any{
		"dagRunId":    dagRunID,
		"status":      status,
		"statusLabel": statusLabel,
	}
	if name != "" {
		entry["uri"] = runURI(name, dagRunID)
	}
	if isSetTimestamp(startedAt) {
		entry["startedAt"] = startedAt
	}
	if isSetTimestamp(finishedAt) {
		entry["finishedAt"] = finishedAt
	}
	return entry
}

// isSetTimestamp reports whether a serialized run timestamp holds a value;
// unset timestamps are stored as an empty string or the "-" placeholder.
func isSetTimestamp(value string) bool {
	return value != "" && value != "-"
}

func normalizeDAGSpec(raw map[string]any, name string) map[string]any {
	errorsValue := []string{}
	switch values := raw["errors"].(type) {
	case []string:
		errorsValue = append(errorsValue, values...)
	case []any:
		for _, value := range values {
			text, ok := value.(string)
			if ok {
				errorsValue = append(errorsValue, text)
			}
		}
	}
	return map[string]any{
		"name":     name,
		"mimeType": resourceMIMEYAML,
		"spec":     raw["spec"],
		"errors":   errorsValue,
	}
}

func normalizeRunList(raw any) (map[string]any, error) {
	var page daguapi.DAGRunsPageResponse
	switch data := raw.(type) {
	case daguapi.DAGRunsPageResponse:
		page = data
	case *daguapi.DAGRunsPageResponse:
		page = *data
	case daguapi.ListDAGRuns200JSONResponse:
		page = daguapi.DAGRunsPageResponse(data)
	case *daguapi.ListDAGRuns200JSONResponse:
		page = daguapi.DAGRunsPageResponse(*data)
	default:
		return nil, fmt.Errorf("unexpected DAG-run list response %T", raw)
	}

	items := make([]map[string]any, 0, len(page.DagRuns))
	for _, run := range page.DagRuns {
		name := string(run.Name)
		dagRunID := string(run.DagRunId)
		item := map[string]any{
			"name":        name,
			"dagRunId":    dagRunID,
			"uri":         runURI(name, dagRunID),
			"status":      run.Status,
			"statusLabel": run.StatusLabel,
		}
		if isSetTimestamp(run.StartedAt) {
			item["startedAt"] = run.StartedAt
		}
		if isSetTimestamp(run.FinishedAt) {
			item["finishedAt"] = run.FinishedAt
		}
		if run.QueuedAt != nil && isSetTimestamp(*run.QueuedAt) {
			item["queuedAt"] = *run.QueuedAt
		}
		if run.Labels != nil && len(*run.Labels) > 0 {
			item["labels"] = *run.Labels
		}
		items = append(items, item)
	}
	out := map[string]any{"items": items}
	if page.NextCursor != nil && *page.NextCursor != "" {
		out["nextCursor"] = *page.NextCursor
	}
	return out, nil
}

// runAddress identifies how a DAG-run is addressed through MCP resources: a
// root run by name and run ID, or a child run by root reference plus child
// run ID.
type runAddress struct {
	name     string
	dagRunID string
	subRunID string
}

func (a runAddress) uri() string {
	if a.subRunID == "" {
		return runURI(a.name, a.dagRunID)
	}
	return subRunURI(a.name, a.dagRunID, a.subRunID)
}

func (a runAddress) stepLogURI(stepName string) string {
	if a.subRunID == "" {
		return stepLogURI(a.name, a.dagRunID, stepName)
	}
	return subStepLogURI(a.name, a.dagRunID, a.subRunID, stepName)
}

func (a runAddress) logsURI() string {
	if a.subRunID == "" {
		return runLogsURI(a.name, a.dagRunID)
	}
	return subRunURI(a.name, a.dagRunID, a.subRunID) + "/logs"
}

// subRunAddress addresses a child run under the same root as this address.
func (a runAddress) subRunAddress(subRunID string) runAddress {
	return runAddress{name: a.name, dagRunID: a.dagRunID, subRunID: subRunID}
}

// runDatesMap maps a run's dates to their values: a date, or a list of
// dates for an entry that steps through the window.
func runDatesMap(dates []daguapi.RunDateValue) map[string]any {
	out := make(map[string]any, len(dates))
	for _, date := range dates {
		if date.List != nil && *date.List {
			values := []string{}
			if date.Values != nil {
				values = *date.Values
			}
			out[date.Name] = values
			continue
		}
		value := ""
		if date.Value != nil {
			value = *date.Value
		}
		out[date.Name] = value
	}
	return out
}

// upcomingRunDates lists the dates each upcoming run gets, for a DAG with
// dates.
func upcomingRunDates(runs []daguapi.UpcomingRun) []map[string]any {
	var out []map[string]any
	for _, run := range runs {
		if run.Dates == nil || len(*run.Dates) == 0 {
			continue
		}
		out = append(out, map[string]any{
			"time":  run.Time.Format(time.RFC3339),
			"dates": runDatesMap(*run.Dates),
		})
	}
	return out
}

func normalizeRunDetails(raw any, addr runAddress) (map[string]any, error) {
	run, err := dagRunDetailsFromResponse(raw)
	if err != nil {
		return nil, err
	}

	// Canonicalize the address with the resolved run identity so returned
	// URIs use concrete IDs even when the request used an alias.
	name := string(run.Name)
	dagRunID := string(run.DagRunId)
	if addr.subRunID == "" {
		if name == "" {
			name = addr.name
		}
		if dagRunID == "" {
			dagRunID = addr.dagRunID
		}
		addr.name, addr.dagRunID = name, dagRunID
	} else if dagRunID != "" {
		addr.subRunID = dagRunID
	}

	out := map[string]any{
		"name":        name,
		"dagRunId":    dagRunID,
		"uri":         addr.uri(),
		"status":      run.Status,
		"statusLabel": run.StatusLabel,
		"steps":       runStepEntries(addr, run.Nodes),
	}
	if addr.subRunID == "" {
		out["logsUri"] = runLogsURI(addr.name, addr.dagRunID)
	}
	if run.AttemptId != nil && *run.AttemptId != "" {
		out["attemptId"] = *run.AttemptId
	}
	if run.Error != nil && *run.Error != "" {
		out["error"] = *run.Error
	}
	if isSetTimestamp(run.StartedAt) {
		out["startedAt"] = run.StartedAt
	}
	if isSetTimestamp(run.FinishedAt) {
		out["finishedAt"] = run.FinishedAt
	}
	if run.QueuedAt != nil && isSetTimestamp(*run.QueuedAt) {
		out["queuedAt"] = *run.QueuedAt
	}
	if run.Params != nil && *run.Params != "" {
		out["params"] = *run.Params
	}
	if run.Dates != nil && len(*run.Dates) > 0 {
		out["dates"] = runDatesMap(*run.Dates)
	}
	if run.DefaultSlot != nil && *run.DefaultSlot {
		out["defaultSlot"] = true
	}
	if run.Labels != nil && len(*run.Labels) > 0 {
		out["labels"] = *run.Labels
	}
	if run.HumanTaskResumePending != nil && *run.HumanTaskResumePending {
		out["humanTaskResumePending"] = true
	}
	if run.RootDAGRunId != "" && run.RootDAGRunId != dagRunID {
		rootRun := map[string]any{
			"name":     run.RootDAGRunName,
			"dagRunId": run.RootDAGRunId,
		}
		if run.RootDAGRunName != "" {
			rootRun["uri"] = runURI(run.RootDAGRunName, run.RootDAGRunId)
		}
		out["rootRun"] = rootRun
	}
	if run.ParentDAGRunId != nil && *run.ParentDAGRunId != "" {
		parent := map[string]any{"dagRunId": *run.ParentDAGRunId}
		if run.ParentDAGRunName != nil && *run.ParentDAGRunName != "" {
			parent["name"] = *run.ParentDAGRunName
		}
		out["parentRun"] = parent
	}
	if run.Conditions != nil && len(*run.Conditions) > 0 {
		out["conditions"] = *run.Conditions
	}
	if handlers := runHandlerEntries(addr, run); len(handlers) > 0 {
		out["handlers"] = handlers
	}
	return out, nil
}

// Run outputs go into a model's context, so a run response carries at most
// this many outputs and bytes. A value is never cut, because a cut JSON value
// is invalid; one that does not fit is left out and counted instead.
const (
	runOutputsMaxCount     = 50
	runOutputValueMaxBytes = 4 << 10
	runOutputsMaxBytes     = 32 << 10
)

// runOutputFields returns the fields to add to a run response for the
// outputs loaded with result. run is result.Details decoded.
func runOutputFields(result frontendapi.DAGRunDetailsWithOutputs, run daguapi.DAGRunDetails) map[string]any {
	var attemptID string
	if run.AttemptId != nil {
		attemptID = *run.AttemptId
	}
	return boundedRunOutputs(result.Outputs, attemptID, result.OutputsErr)
}

// boundedRunOutputs returns the run response fields for outputs read from the
// attempt attemptID. A run without outputs adds no fields. A read error or
// outputs recorded by another attempt add outputsError instead of outputs.
// The read error itself is logged by the API and not returned, since it can
// name server paths.
func boundedRunOutputs(outputs *ir.DAGRunOutputs, attemptID string, err error) map[string]any {
	if err != nil {
		return map[string]any{"outputsError": "outputs could not be read"}
	}
	if outputs == nil || len(outputs.Outputs) == 0 {
		return nil
	}
	if recorded := outputs.Metadata.AttemptID; attemptID != "" && recorded != "" && recorded != attemptID {
		return map[string]any{"outputsError": fmt.Sprintf("outputs were recorded by attempt %s, not the returned attempt %s; read the run again", recorded, attemptID)}
	}

	kept := make(map[string]string)
	omitted, total := 0, 0
	for _, key := range slices.Sorted(maps.Keys(outputs.Outputs)) {
		value := outputs.Outputs[key]
		size := len(key) + len(value)
		if len(kept) == runOutputsMaxCount || len(value) > runOutputValueMaxBytes || total+size > runOutputsMaxBytes {
			omitted++
			continue
		}
		kept[key] = value
		total += size
	}
	// outputs is left out when no value fits, the same as for a run without
	// outputs; outputsOmitted then counts every value.
	fields := map[string]any{}
	if len(kept) > 0 {
		fields["outputs"] = kept
	}
	if omitted > 0 {
		fields["outputsOmitted"] = omitted
	}
	return fields
}

// withRunOutputs returns the run details API response in result, served as a
// run resource, with the run's output fields added next to dagRunDetails. The
// response is returned unchanged when the run has no outputs.
func withRunOutputs(result frontendapi.DAGRunDetailsWithOutputs) any {
	run, err := dagRunDetailsFromResponse(result.Details)
	if err != nil {
		return result.Details
	}
	fields := runOutputFields(result, run)
	if len(fields) == 0 {
		return result.Details
	}
	out := map[string]any{"dagRunDetails": run}
	maps.Copy(out, fields)
	return out
}

func dagRunDetailsFromResponse(raw any) (daguapi.DAGRunDetails, error) {
	switch data := raw.(type) {
	case daguapi.GetDAGRunDetails200JSONResponse:
		return data.DagRunDetails, nil
	case *daguapi.GetDAGRunDetails200JSONResponse:
		return data.DagRunDetails, nil
	case daguapi.GetSubDAGRunDetails200JSONResponse:
		return data.DagRunDetails, nil
	case *daguapi.GetSubDAGRunDetails200JSONResponse:
		return data.DagRunDetails, nil
	default:
		return daguapi.DAGRunDetails{}, fmt.Errorf("unexpected DAG-run details response %T", raw)
	}
}

func runStepEntries(addr runAddress, nodes []daguapi.Node) []map[string]any {
	steps := make([]map[string]any, 0, len(nodes))
	for _, node := range nodes {
		steps = append(steps, runStepEntry(addr, node))
	}
	return steps
}

func runStepEntry(addr runAddress, node daguapi.Node) map[string]any {
	entry := map[string]any{
		"name":        node.Step.Name,
		"status":      node.Status,
		"statusLabel": node.StatusLabel,
		"logUri":      addr.stepLogURI(node.Step.Name),
	}
	if node.Step.Id != nil && *node.Step.Id != "" {
		entry["id"] = *node.Step.Id
	}
	if node.Step.ExecutorConfig != nil && node.Step.ExecutorConfig.Type != nil && *node.Step.ExecutorConfig.Type == ir.ExecutorTypeForeach {
		entry["foreachUri"] = addr.foreachItemsURI(node.Step.Name)
	}
	if isSetTimestamp(node.StartedAt) {
		entry["startedAt"] = node.StartedAt
	}
	if isSetTimestamp(node.FinishedAt) {
		entry["finishedAt"] = node.FinishedAt
	}
	if node.Error != nil && *node.Error != "" {
		entry["error"] = *node.Error
	}
	if node.RetryCount > 0 {
		entry["retryCount"] = node.RetryCount
	}
	if node.FailureId != nil && *node.FailureId != "" {
		entry["failureId"] = *node.FailureId
	}
	if node.RetryRefusal != nil {
		entry["retryRefusal"] = *node.RetryRefusal
	}
	if node.RetryNeedsDownstream != nil && *node.RetryNeedsDownstream {
		entry["retryNeedsDownstream"] = true
	}
	if node.Hold != nil {
		entry["hold"] = node.Hold
	}
	// Only a waiting step is still holding the run for an operator.
	if node.Status == daguapi.NodeStatusWaiting {
		iteration := 0
		if node.ApprovalIteration != nil {
			iteration = *node.ApprovalIteration
		}
		if node.Step.HumanTask != nil {
			entry["humanTask"] = humanTaskEntry(*node.Step.HumanTask, iteration)
		}
		waitsFor := chatWaitsFor(node)
		if waitsFor != "" {
			entry["chat"] = map[string]any{"waitingFor": waitsFor}
		}
		// The gate of a chat step opens once its chat has ended.
		if node.Step.Approval != nil && (waitsFor == "" || waitsFor == chatWaitsForApproval) {
			entry["approval"] = approvalEntry(*node.Step.Approval, iteration)
		}
	}
	var subRuns []map[string]any
	for _, runs := range []*[]daguapi.SubDAGRun{node.SubRuns, node.SubRunsRepeated} {
		if runs == nil {
			continue
		}
		for _, subRun := range *runs {
			ref := map[string]any{
				"dagRunId": string(subRun.DagRunId),
				"uri":      addr.subRunAddress(string(subRun.DagRunId)).uri(),
			}
			if subRun.DagName != nil && *subRun.DagName != "" {
				ref["dagName"] = *subRun.DagName
			}
			subRuns = append(subRuns, ref)
		}
	}
	if len(subRuns) > 0 {
		entry["subRuns"] = subRuns
	}
	return entry
}

// humanTaskEntry describes an open human task, including its normalized input
// form when the task declares one.
func humanTaskEntry(task daguapi.HumanTaskConfig, iteration int) map[string]any {
	entry := map[string]any{"prompt": task.Prompt, "iteration": iteration}
	if task.Form != nil && len(*task.Form) > 0 {
		entry["form"] = *task.Form
	}
	return entry
}

// approvalEntry describes an approval gate holding a step, omitting the fields
// the gate did not declare.
func approvalEntry(approval daguapi.ApprovalConfig, iteration int) map[string]any {
	entry := map[string]any{"iteration": iteration}
	if approval.Prompt != nil && *approval.Prompt != "" {
		entry["prompt"] = *approval.Prompt
	}
	if approval.Input != nil && len(*approval.Input) > 0 {
		entry["input"] = *approval.Input
	}
	if approval.Required != nil && len(*approval.Required) > 0 {
		entry["required"] = *approval.Required
	}
	return entry
}

func runHandlerEntries(addr runAddress, run daguapi.DAGRunDetails) map[string]any {
	handlers := map[string]*daguapi.Node{
		"onInit":    run.OnInit,
		"onSuccess": run.OnSuccess,
		"onFailure": run.OnFailure,
		"onAbort":   run.OnAbort,
		"onExit":    run.OnExit,
		"onWait":    run.OnWait,
	}
	out := map[string]any{}
	for key, node := range handlers {
		if node != nil {
			out[key] = runStepEntry(addr, *node)
		}
	}
	return out
}

func classifyReadToolError(input readInput, err error) *readToolError {
	if readErr, ok := errors.AsType[*readToolError](err); ok {
		return readErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &readToolError{
			Code:    readErrorResourceUnavailable,
			Message: err.Error(),
			Target:  input.Target,
			URI:     resourceURIForReadError(input),
		}
	}
	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok {
		code := readErrorResourceUnavailable
		switch apiErr.HTTPStatus {
		case http.StatusBadRequest:
			code = readErrorInvalidToolInput
		case http.StatusUnauthorized, http.StatusForbidden:
			code = readErrorResourceUnavailable
		case http.StatusNotFound:
			code = readErrorResourceNotFound
		}
		return &readToolError{
			Code:    code,
			Message: apiErr.Message,
			Target:  input.Target,
			URI:     resourceURIForReadError(input),
		}
	}
	if errors.Is(err, dagrun.ErrNoStatusData) {
		return &readToolError{
			Code:    readErrorResourceUnavailable,
			Message: err.Error(),
			Target:  input.Target,
			URI:     resourceURIForReadError(input),
		}
	}
	if isReadResourceNotFound(err) {
		return resourceNotFoundReadError(input, err.Error())
	}
	return &readToolError{
		Code:    readErrorInternal,
		Message: err.Error(),
		Target:  input.Target,
		URI:     resourceURIForReadError(input),
	}
}

func isReadResourceNotFound(err error) bool {
	return isDAGNotFound(err) ||
		errors.Is(err, dagrun.ErrDAGRunIDNotFound) ||
		looksNotFound(err)
}

func looksNotFound(err error) bool {
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "not found") || strings.Contains(text, "no dag-runs found")
}

func resourceNotFoundReadError(input readInput, message string) *readToolError {
	return &readToolError{
		Code:    readErrorResourceNotFound,
		Message: message,
		Target:  input.Target,
		URI:     resourceURIForReadError(input),
	}
}

func resourceURIForReadError(input readInput) string {
	if input.URI != "" {
		return input.URI
	}
	switch input.Target {
	case readTargetReference:
		return readReferenceURI(input.Name)
	case readTargetDAGSpec:
		return dagSpecURI(input.Name)
	case readTargetWiki:
		return uriWithQuery(input.wikiCollectionURIOf(), input.Query)
	case readTargetWikiPage:
		return input.wikiPageURIOf(input.Path)
	case readTargetRun:
		if input.SubRunID != "" {
			return subRunURI(input.Name, input.DAGRunID, input.SubRunID)
		}
		return runURI(input.Name, input.DAGRunID)
	case readTargetRunLogs:
		return runLogsURIWithQuery(input.Name, input.DAGRunID, input.Query)
	case readTargetStepLog:
		addr := runAddress{name: input.Name, dagRunID: input.DAGRunID, subRunID: input.SubRunID}
		if input.Item != "" {
			return uriWithQuery(addr.foreachStepLogURI(input.StepName, input.Item, input.BodyStepName), input.Query)
		}
		return uriWithQuery(addr.stepLogURI(input.StepName), input.Query)
	case readTargetForeachItems:
		addr := runAddress{name: input.Name, dagRunID: input.DAGRunID, subRunID: input.SubRunID}
		return uriWithQuery(addr.foreachItemsURI(input.StepName), input.Query)
	case readTargetForeachItem:
		addr := runAddress{name: input.Name, dagRunID: input.DAGRunID, subRunID: input.SubRunID}
		return addr.foreachItemURI(input.StepName, input.Item)
	default:
		return ""
	}
}

func invalidToolInput(message, field string) *readToolError {
	return &readToolError{
		Code:    readErrorInvalidToolInput,
		Message: message,
		Field:   field,
	}
}

func invalidTargetField(target, field string) *readToolError {
	return &readToolError{
		Code:    readErrorInvalidToolInput,
		Message: "The " + field + " field is not allowed for target " + target + ".",
		Target:  target,
		Field:   field,
	}
}

func missingTargetField(target, field string) *readToolError {
	return &readToolError{
		Code:    readErrorInvalidToolInput,
		Message: "The " + field + " field is required for target " + target + ".",
		Target:  target,
		Field:   field,
	}
}

func invalidTargetValue(target, field, message string) *readToolError {
	return &readToolError{
		Code:    readErrorInvalidToolInput,
		Message: message,
		Target:  target,
		Field:   field,
	}
}

func readQueryError(target string, uriMode bool, rawURI, message string) *readToolError {
	if uriMode {
		return &readToolError{
			Code:    readErrorInvalidResourceURI,
			Message: message,
			URI:     rawURI,
		}
	}
	return &readToolError{
		Code:    readErrorInvalidToolInput,
		Message: message,
		Target:  target,
		Field:   readFieldQuery,
	}
}

func invalidResourceURI(rawURI, message string) *readToolError {
	return &readToolError{
		Code:    readErrorInvalidResourceURI,
		Message: message,
		URI:     rawURI,
	}
}

func unsupportedReadTargetError(target string) *readToolError {
	return &readToolError{
		Code:    readErrorUnsupportedReadTarget,
		Message: "Unsupported read target.",
		Target:  target,
		Field:   readFieldTarget,
	}
}

func readErrorResult(err *readToolError) *mcpsdk.CallToolResult {
	output := map[string]any{
		"code":    err.Code,
		"message": err.Message,
	}
	if err.Target != "" {
		output["target"] = err.Target
	}
	if err.Field != "" {
		output["field"] = err.Field
	}
	if err.URI != "" {
		output["uri"] = err.URI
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

func readReferenceURI(topic string) string {
	return readResourceReferenceCollectionURI + "/" + pathEscape(topic)
}

func uriWithQuery(base, rawQuery string) string {
	if rawQuery == "" {
		return base
	}
	return base + "?" + rawQuery
}

func readResourceLinks(uri string) []resourceLink {
	if uri == "" {
		return nil
	}
	resource, readErr := parseReadResourcePath(uri)
	if readErr != nil {
		return nil
	}
	switch resource.host {
	case readTargetReference:
		if len(resource.segments) == 0 {
			return []resourceLink{{
				uri:         resource.rawURI,
				name:        "dagu_references",
				title:       "Dagu references",
				description: "Dagu MCP reference collection.",
				mimeType:    resourceMIMEJSON,
			}}
		}
		if len(resource.segments) == 1 {
			return []resourceLink{{
				uri:         resource.rawURI,
				name:        "dagu_reference",
				title:       "Dagu reference",
				description: "Dagu MCP reference.",
				mimeType:    resourceMIMEText,
			}}
		}
	case readTargetDAGs:
		if len(resource.segments) == 0 {
			return []resourceLink{{
				uri:         resource.rawURI,
				name:        "dags",
				title:       "DAGs",
				description: "DAG collection.",
				mimeType:    resourceMIMEJSON,
			}}
		}
		if len(resource.segments) == 2 {
			link := linkForDAGSpec(resource.segments[0])
			link.uri = resource.rawURI
			return []resourceLink{link}
		}
	case readTargetWiki:
		if len(resource.segments) <= 1 {
			return []resourceLink{{
				uri:         resource.rawURI,
				name:        "wiki",
				title:       "Wiki",
				description: "Workspace-aware Wiki collection.",
				mimeType:    resourceMIMEJSON,
			}}
		}
		if len(resource.segments) == 2 {
			link := linkForWikiPage(wikiSpace{name: resource.segments[0]}, resource.segments[1])
			link.uri = resource.rawURI
			return []resourceLink{link}
		}
	case readTargetRuns:
		if len(resource.segments) == 0 {
			return []resourceLink{{
				uri:         resource.rawURI,
				name:        "dag_runs",
				title:       "DAG-runs",
				description: "DAG-run collection.",
				mimeType:    resourceMIMEJSON,
			}}
		}
		if len(resource.segments) >= 2 {
			if foreach, ok := parseForeachResource(resource.segments); ok {
				link := foreach.link()
				link.uri = resource.rawURI
				return []resourceLink{link}
			}
			if len(resource.segments) == 5 && resource.segments[2] == "steps" && resource.segments[4] == "logs" {
				return []resourceLink{{
					uri:         resource.rawURI,
					name:        "dag_run_step_log",
					title:       "DAG-run step log",
					description: "Log output for this DAG-run step.",
					mimeType:    resourceMIMEJSON,
				}}
			}
			if isSubStepLogResourceSegments(resource.segments) {
				return []resourceLink{{
					uri:         resource.rawURI,
					name:        "sub_dag_run_step_log",
					title:       "Sub DAG-run step log",
					description: "Log output for this child DAG-run step.",
					mimeType:    resourceMIMEJSON,
				}}
			}
			if isSubRunLogsResourceSegments(resource.segments) {
				return []resourceLink{{
					uri:         resource.rawURI,
					name:        "sub_dag_run_logs",
					title:       "Sub DAG-run logs",
					description: "Scheduler log of this child DAG-run.",
					mimeType:    resourceMIMEJSON,
				}}
			}
			if isSubRunResourceSegments(resource.segments) {
				return []resourceLink{{
					uri:         resource.rawURI,
					name:        "sub_dag_run",
					title:       "Sub DAG-run details",
					description: "Child DAG-run details.",
					mimeType:    resourceMIMEJSON,
				}}
			}
			if len(resource.segments) == 3 && resource.segments[2] == "logs" {
				return []resourceLink{{
					uri:         resource.rawURI,
					name:        "dag_run_logs",
					title:       "DAG-run logs",
					description: "Logs for this DAG-run.",
					mimeType:    resourceMIMEJSON,
				}}
			}
			return []resourceLink{{
				uri:         resource.rawURI,
				name:        "dag_run",
				title:       "DAG-run details",
				description: "DAG-run details.",
				mimeType:    resourceMIMEJSON,
			}}
		}
	}
	return nil
}
