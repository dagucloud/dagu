// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/project"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// While projects are on, a call that addresses DAGs, runs, or wiki pages
// names its project, the default project when it names none, as a REST
// request does:
//
//	call {project, library} ──▶ API.InProject ──▶ that project's API and
//	                                              the caller's access there
//	handlers ──▶ apiIn(ctx), so every read and write stays in the project
//	results ──▶ DAG and run URIs carry ?project= (and library=true), so a
//	            link reads back the same project

const (
	fieldProject = "project"
	fieldLibrary = "library"
	// childRunLogTail is how many last lines of a child run's log a read
	// gives without tail, as for a root run.
	childRunLogTail = 500
)

// projectRef names the project a call addresses while projects are on.
type projectRef struct {
	// name is the project the call names. Empty addresses the default
	// project.
	name string
	// library addresses the library DAGs that run in the project.
	library bool
}

// named reports whether the reference changes the address of a DAG or run
// URI.
func (r projectRef) named() bool {
	return r.name != "" || r.library
}

// scopeURI returns uri, a DAG or run resource URI, with the query
// parameters that address r.
func (r projectRef) scopeURI(uri string) string {
	if !r.named() || !isProjectResourceURI(uri) {
		return uri
	}
	if _, query, ok := strings.Cut(uri, "?"); ok {
		if values, err := url.ParseQuery(query); err == nil && (values.Has(fieldProject) || values.Has(fieldLibrary)) {
			return uri
		}
	}
	var params []string
	if r.name != "" {
		params = append(params, fieldProject+"="+url.QueryEscape(r.name))
	}
	if r.library {
		params = append(params, fieldLibrary+"=true")
	}
	separator := "?"
	if strings.Contains(uri, "?") {
		separator = "&"
	}
	return uri + separator + strings.Join(params, "&")
}

// scopeData returns data with the DAG and run resource URIs in its "uri"
// and "...Uri" fields addressing r. Run outputs are left as they are, since
// a step writes them.
func (r projectRef) scopeData(data any) any {
	if !r.named() {
		return data
	}
	switch value := data.(type) {
	case map[string]any:
		for key, field := range value {
			switch {
			case key == "outputs":
			case key == "uri" || strings.HasSuffix(key, "Uri"):
				if uri, ok := field.(string); ok {
					value[key] = r.scopeURI(uri)
				}
			default:
				value[key] = r.scopeData(field)
			}
		}
	case []map[string]any:
		for _, item := range value {
			r.scopeData(item)
		}
	case []any:
		for i, item := range value {
			value[i] = r.scopeData(item)
		}
	}
	return data
}

// scopeLinks makes the DAG and run resource links of result address r.
func (r projectRef) scopeLinks(result *mcpsdk.CallToolResult) {
	if result == nil || !r.named() {
		return
	}
	for _, content := range result.Content {
		if link, ok := content.(*mcpsdk.ResourceLink); ok {
			link.URI = r.scopeURI(link.URI)
		}
	}
}

// isProjectResourceURI reports whether uri addresses DAGs or runs, whose
// project its query names.
func isProjectResourceURI(uri string) bool {
	for _, prefix := range []string{readResourceDAGsCollectionURI, readResourceRunsCollectionURI} {
		if rest, ok := strings.CutPrefix(uri, prefix); ok && (rest == "" || rest[0] == '/' || rest[0] == '?') {
			return true
		}
	}
	return false
}

// splitProjectQuery takes the project and library parameters out of
// rawQuery, the query of a DAG or run resource URI, and returns the rest of
// it unchanged when it holds neither.
func splitProjectQuery(rawQuery string) (projectRef, string, string) {
	if rawQuery == "" {
		return projectRef{}, rawQuery, ""
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return projectRef{}, "", "The query contains malformed URL encoding: encode it with URL query encoding."
	}
	_, hasProject := values[fieldProject]
	_, hasLibrary := values[fieldLibrary]
	if !hasProject && !hasLibrary {
		return projectRef{}, rawQuery, ""
	}
	if len(values[fieldProject]) > 1 || len(values[fieldLibrary]) > 1 {
		return projectRef{}, "", "The project and library query parameters may each be given once."
	}
	ref := projectRef{name: strings.TrimSpace(values.Get(fieldProject))}
	if hasProject && ref.name == "" {
		return projectRef{}, "", "The project query parameter must name a project."
	}
	if hasLibrary {
		library, err := strconv.ParseBool(values.Get(fieldLibrary))
		if err != nil {
			return projectRef{}, "", "The library query parameter must be true or false."
		}
		ref.library = library
	}
	values.Del(fieldProject)
	values.Del(fieldLibrary)
	return ref, values.Encode(), ""
}

// scopedAPIKey carries the API of the project a call addresses.
type scopedAPIKey struct{}

// apiIn returns the API of the project ctx addresses, or the API of the
// default project when ctx addresses none.
func (svc *Service) apiIn(ctx context.Context) *frontendapi.API {
	if api, ok := ctx.Value(scopedAPIKey{}).(*frontendapi.API); ok {
		return api
	}
	return svc.api
}

// projectsEnabled reports whether calls name projects.
func (svc *Service) projectsEnabled() bool {
	return svc.api != nil && svc.api.ProjectsEnabled()
}

// inProject returns ctx addressing the project of ref, with the caller's
// access to it. While projects are off, it returns ctx.
func (svc *Service) inProject(ctx context.Context, ref projectRef) (context.Context, error) {
	if !svc.projectsEnabled() {
		return ctx, nil
	}
	target, scoped, err := svc.api.InProject(ctx, ref.name, ref.library)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(scoped, scopedAPIKey{}, target), nil
}

// resourceScope takes the project and library query parameters out of
// parsed, a DAG or run resource URI, while projects are on, and returns
// them with ctx addressing their project. Any other URI is left as it is.
func (svc *Service) resourceScope(ctx context.Context, parsed *url.URL) (projectRef, context.Context, error) {
	if !svc.projectsEnabled() || (parsed.Host != readTargetDAGs && parsed.Host != readTargetRuns) {
		return projectRef{}, ctx, nil
	}
	ref, rest, problem := splitProjectQuery(parsed.RawQuery)
	if problem != "" {
		return projectRef{}, ctx, &readToolError{Code: readErrorInvalidResourceURI, Message: problem, URI: parsed.String()}
	}
	scoped, err := svc.inProject(ctx, ref)
	if err != nil {
		return projectRef{}, ctx, err
	}
	parsed.RawQuery = rest
	return ref, scoped, nil
}

// resourceAuditContext returns ctx naming the project that uri addresses,
// so the audit entries of its read record that project. A URI whose
// project does not resolve leaves ctx as it is; its read fails.
func (svc *Service) resourceAuditContext(ctx context.Context, uri string) context.Context {
	if !svc.projectsEnabled() {
		return ctx
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		return ctx
	}
	scoped := ctx
	switch parsed.Host {
	case readTargetDAGs, readTargetRuns:
		_, scoped, err = svc.resourceScope(ctx, parsed)
	case readTargetWiki, legacyReadTargetDocs:
		input, readErr := parseReadResourceURI(uri, true)
		if readErr != nil {
			return ctx
		}
		scoped, err = svc.readScope(ctx, input)
	}
	if err != nil {
		return ctx
	}
	return scoped
}

// subRunLogsData returns the log of the child run subRunID under the root
// run name/dagRunID, in the shape of a root run's logs. query takes tail.
func (svc *Service) subRunLogsData(ctx context.Context, name, dagRunID, subRunID, query string) (any, error) {
	request := daguapi.GetSubDAGRunLogRequestObject{
		Name:        daguapi.DAGName(name),
		DagRunId:    daguapi.DAGRunId(dagRunID),
		SubDAGRunId: subRunID,
	}
	// As a root run's logs, the log ends with its last lines, where a
	// failure shows.
	tail := childRunLogTail
	if values, err := url.ParseQuery(query); err == nil && values.Get("tail") != "" {
		if tail, err = strconv.Atoi(values.Get("tail")); err != nil {
			return nil, err
		}
	}
	value := daguapi.Tail(tail)
	request.Params.Tail = &value
	// The child run is read through its root, as its details and step logs
	// are, so the caller must see the root run too.
	if _, err := svc.apiIn(ctx).GetSubDAGRunDetailsData(ctx, name+"/"+dagRunID+"/"+subRunID); err != nil {
		return nil, err
	}
	resp, err := svc.apiIn(ctx).GetSubDAGRunLog(ctx, request)
	if err != nil {
		return nil, err
	}
	var log daguapi.Log
	switch r := resp.(type) {
	case daguapi.GetSubDAGRunLog200JSONResponse:
		log = daguapi.Log(r)
	case *daguapi.GetSubDAGRunLog200JSONResponse:
		log = daguapi.Log(*r)
	case daguapi.GetSubDAGRunLog404JSONResponse:
		return nil, mcpsdk.ResourceNotFoundError(subRunURI(name, dagRunID, subRunID) + "/logs")
	case *daguapi.GetSubDAGRunLog404JSONResponse:
		return nil, mcpsdk.ResourceNotFoundError(subRunURI(name, dagRunID, subRunID) + "/logs")
	default:
		return nil, fmt.Errorf("unexpected sub DAG-run log response %T", resp)
	}
	info := frontendapi.SchedulerLogInfo{Content: log.Content}
	if log.LineCount != nil {
		info.LineCount = *log.LineCount
	}
	if log.TotalLines != nil {
		info.TotalLines = *log.TotalLines
	}
	if log.HasMore != nil {
		info.HasMore = *log.HasMore
	}
	return frontendapi.DAGRunLogsResponse{SchedulerLog: info, StepLogs: []frontendapi.StepLogInfo{}}, nil
}

// checkResourceProject returns ctx addressing the project that uri, a DAG
// or run resource URI, names, and refuses uri when the caller cannot see
// that project.
func (svc *Service) checkResourceProject(ctx context.Context, uri string) (context.Context, error) {
	parsed, err := url.Parse(uri)
	if err != nil {
		return ctx, err
	}
	_, scoped, err := svc.resourceScope(ctx, parsed)
	return scoped, err
}

// acrossProjects returns ctx for a search of every project the caller can
// see.
func acrossProjects(ctx context.Context) context.Context {
	return frontendapi.SearchAllProjects(ctx)
}

// explainMissingDAG returns err, naming the projects the caller can see
// that have a DAG called name when err is that DAG's not-found error in the
// project ctx addresses.
func (svc *Service) explainMissingDAG(ctx context.Context, name string, err error) error {
	if err == nil || name == "" || !svc.projectsEnabled() {
		return err
	}
	return svc.apiIn(ctx).ExplainMissingDAG(ctx, name, err)
}

// projectFieldHint is the error for project or library given to a target or
// action that serves no single project.
func projectFieldHint(field, what string) string {
	if field == fieldLibrary {
		return "The library field applies to reading library DAGs and their runs, and to starting, retrying, and stopping those runs; " + what + " takes none: remove library."
	}
	return "The project field does not apply here: " + what + " serves no single project; remove project."
}

const projectFieldDescription = "Project, by name, matched without regard to case. Defaults to default. A project you cannot see is not found."

// readProjectFields are the read tool's schema changes while projects are
// on.
var readProjectFields = map[string]any{
	fieldProject: map[string]any{
		"type": "string",
		"description": projectFieldDescription + " dag_search and wiki_search without project search every project you can see, and each result names its project. " +
			"Not taken by references, reference, workbook, and upgrade.",
	},
	fieldLibrary: map[string]any{
		"type":        "boolean",
		"description": "true reads the library DAGs that run in project, and their runs there, apart from the project's own DAGs of the same names. For dags, dag, dag_spec, dag_search, runs, run, diagnose, run_logs, step_log, foreach_items, and foreach_item.",
	},
	readFieldWorkspace: map[string]any{
		"type":        "string",
		"description": "Not used while projects are on: Wiki, DAG search, and connection targets take project instead.",
	},
}

// watchProjectFields are the watch tool's schema changes while projects
// are on.
var watchProjectFields = map[string]any{
	fieldProject: map[string]any{
		"type":        "string",
		"description": projectFieldDescription,
	},
}

// changeProjectFields are the change tool's schema changes while projects
// are on.
var changeProjectFields = map[string]any{
	fieldProject: map[string]any{
		"type":        "string",
		"description": projectFieldDescription + " Every change type takes it.",
	},
	changeFieldWorkspace: nil,
	changeFieldType: map[string]any{
		"type":        "string",
		"enum":        []string{changeTypeUpsertDAG, changeTypeRenameDAG, changeTypeDeleteDAG, changeTypeSetDAGProfile, changeTypeClearDAGProfile, changeTypeUpsertWikiPage, changeTypeRenameWikiPage, changeTypeDeleteWikiPage, changeTypeUpsertSkill, changeTypeDeleteSkill, changeTypeUpsertSkillFile, changeTypeDeleteSkillFile},
		"description": "Change type. Defaults to upsert_dag. mode, type, and project are accepted for every change type; mode defaults to preview, so send mode=apply to write. Required fields per type: upsert_dag: name, spec. rename_dag: type, name, newName. delete_dag: type, name. set_dag_profile: type, name, profile. clear_dag_profile: type, name. upsert_wiki_page: type, path, content. rename_wiki_page: type, path, newPath. delete_wiki_page: type, path. upsert_skill: type, name, content. delete_skill: type, name. upsert_skill_file: type, name, path, content. delete_skill_file: type, name, path. Any other field is rejected for that change type.",
	},
}

// syncProjectFields are the sync tool's schema changes while projects are
// on.
var syncProjectFields = map[string]any{
	fieldProject: map[string]any{
		"type":        "string",
		"description": projectFieldDescription + " Each project has its own git sync.",
	},
}

// executeProjectFields are the execute tool's schema changes while projects
// are on.
var executeProjectFields = map[string]any{
	fieldProject: map[string]any{
		"type":        "string",
		"description": projectFieldDescription + " Runs that start, queue, or are retried belong to it. Not taken by add_worker or upgrade.",
	},
	fieldLibrary: map[string]any{
		"type":        "boolean",
		"description": "true starts a library DAG in project, or retries or stops a run of one there, apart from the project's own DAG of the same name. Only for start with targetType dag, retry, and stop. A library run runs on this server and is not queued.",
	},
}

// withProjectFields returns schema with fields set as its properties while
// projects are on; a nil field removes the property.
func withProjectFields(schema json.RawMessage, projects bool, fields map[string]any) json.RawMessage {
	if !projects {
		return schema
	}
	var doc map[string]any
	if err := json.Unmarshal(schema, &doc); err != nil {
		panic(err)
	}
	properties, _ := doc["properties"].(map[string]any)
	for name, field := range fields {
		if field == nil {
			delete(properties, name)
			continue
		}
		properties[name] = field
	}
	out, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return out
}

// projectsToolDescription is what a tool's description adds while projects
// are on.
func projectsToolDescription(projects bool, tool string) string {
	if !projects {
		return ""
	}
	switch tool {
	case toolRead:
		return " Projects are on: DAGs, runs, Wiki pages, and skills belong to a project. Pass project to read one; it defaults to default. " +
			"dag_search and wiki_search without project search every project you can see. Wiki URIs are dagu://wiki/{project}/{path}, and DAG and run URIs take ?project=<name>."
	case toolChange:
		return " Projects are on: each change addresses the DAGs, Wiki, or skills of project, which defaults to default."
	case toolWatch:
		return " Projects are on: DAGs and runs belong to a project. Pass project to watch one; it defaults to default. DAG and run URIs take ?project=<name>."
	case toolSync:
		return " Projects are on: each call addresses the git sync of project, which defaults to default."
	default:
		return " Projects are on: each action addresses the DAGs and runs of project, which defaults to default."
	}
}

// referencesTools reports whether the reference topic describes the tools'
// fields.
func referencesTools(topic string) bool {
	switch topic {
	case "tools", "read-tool", "change-tool", "execute-tool", "watch-tool", "sync-tool":
		return true
	default:
		return false
	}
}

// projectsReferenceText ends the tool references while projects are on.
const projectsReferenceText = `

Projects:

Projects are on. DAGs, runs, Wiki pages, and skills belong to a project, and the fields below override what this reference says about workspace for them.

- project: a project name, matched without regard to case. Defaults to default. A project you cannot see is not found, as one that does not exist. dagu_read takes it for every target except references, reference, workbook, and upgrade; dagu_change for every change type; dagu_execute for every action except add_worker and upgrade; dagu_sync for every action.
- library: true addresses the library DAGs that run in project, and their runs there, apart from the project's own DAGs of the same names. dagu_read takes it for dags, dag, dag_spec, dag_search, runs, run, diagnose, run_logs, step_log, foreach_items, and foreach_item; dagu_execute for start with targetType dag, retry, and stop. A library run runs on this server and is not queued.
- dag_search and wiki_search without project search every project you can see, a few at a time, in project name order; each result names its project. With project, they search that project alone. A cursor continues only the search that made it.
- workspace does not apply to Wiki targets, Wiki changes, dag_search, connections, or connection. A project owns its connections. A page of a v2 workspace in the default project is addressed by its path, such as ops/runbook.
- Wiki URIs are dagu://wiki/{project} and dagu://wiki/{project}/{path}; dagu://wiki lists the default project's Wiki. DAG and run URIs name their project with ?project=<name>, and library=true for library DAGs. Every URI a result returns carries them, so it reads back the same project.
- A DAG the project lacks is not found, and the error names the projects you can see that have a DAG of that name.
`

// projectName returns the name a wiki URI uses for the project ref names.
func (r projectRef) projectName() string {
	if r.name == "" {
		return project.DefaultName
	}
	return r.name
}
