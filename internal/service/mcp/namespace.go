// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// While namespaces are on, a call that addresses DAGs, runs, or wiki pages
// names its namespace, the default namespace when it names none, as a REST
// request does:
//
//	call {namespace, library} ──▶ API.InNamespace ──▶ that namespace's API and
//	                                              the caller's access there
//	handlers ──▶ apiIn(ctx), so every read and write stays in the namespace
//	results ──▶ DAG and run URIs carry ?namespace= (and library=true), so a
//	            link reads back the same namespace

const (
	fieldNamespace = "namespace"
	// legacyFieldNamespace named the namespace of a call, a prompt, and a DAG
	// or run URI in releases with projects. Clients still send it, so it
	// stands for namespace.
	legacyFieldNamespace = "project"
	fieldLibrary         = "library"
	// childRunLogTail is how many last lines of a child run's log a read
	// gives without tail, as for a root run.
	childRunLogTail = 500
)

// namespaceRef names the namespace a call addresses while namespaces are on.
type namespaceRef struct {
	// name is the namespace the call names. Empty addresses the default
	// namespace.
	name string
	// library addresses the library DAGs that run in the namespace.
	library bool
}

// named reports whether the reference changes the address of a DAG or run
// URI.
func (r namespaceRef) named() bool {
	return r.name != "" || r.library
}

// scopeURI returns uri, a DAG or run resource URI, with the query
// parameters that address r.
func (r namespaceRef) scopeURI(uri string) string {
	if !r.named() || !isNamespaceResourceURI(uri) {
		return uri
	}
	if _, query, ok := strings.Cut(uri, "?"); ok {
		if values, err := url.ParseQuery(query); err == nil && (values.Has(fieldNamespace) || values.Has(fieldLibrary)) {
			return uri
		}
	}
	var params []string
	if r.name != "" {
		params = append(params, fieldNamespace+"="+url.QueryEscape(r.name))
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
func (r namespaceRef) scopeData(data any) any {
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
func (r namespaceRef) scopeLinks(result *mcpsdk.CallToolResult) {
	if result == nil || !r.named() {
		return
	}
	for _, content := range result.Content {
		if link, ok := content.(*mcpsdk.ResourceLink); ok {
			link.URI = r.scopeURI(link.URI)
		}
	}
}

// isNamespaceResourceURI reports whether uri addresses DAGs or runs, whose
// namespace its query names.
func isNamespaceResourceURI(uri string) bool {
	for _, prefix := range []string{readResourceDAGsCollectionURI, readResourceRunsCollectionURI} {
		if rest, ok := strings.CutPrefix(uri, prefix); ok && (rest == "" || rest[0] == '/' || rest[0] == '?') {
			return true
		}
	}
	return false
}

// splitNamespaceQuery takes the namespace and library parameters out of
// rawQuery, the query of a DAG or run resource URI, and returns the rest of
// it unchanged when it holds neither.
func splitNamespaceQuery(rawQuery string) (namespaceRef, string, string) {
	if rawQuery == "" {
		return namespaceRef{}, rawQuery, ""
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return namespaceRef{}, "", "The query contains malformed URL encoding: encode it with URL query encoding."
	}
	if legacy, ok := values[legacyFieldNamespace]; ok {
		if current, named := values[fieldNamespace]; named && !slices.Equal(current, legacy) {
			return namespaceRef{}, "", "The project and namespace query parameters name different namespaces: give namespace alone."
		}
		values[fieldNamespace] = legacy
		values.Del(legacyFieldNamespace)
	}
	_, hasNamespace := values[fieldNamespace]
	_, hasLibrary := values[fieldLibrary]
	if !hasNamespace && !hasLibrary {
		return namespaceRef{}, rawQuery, ""
	}
	if len(values[fieldNamespace]) > 1 || len(values[fieldLibrary]) > 1 {
		return namespaceRef{}, "", "The namespace and library query parameters may each be given once."
	}
	ref := namespaceRef{name: strings.TrimSpace(values.Get(fieldNamespace))}
	if hasNamespace && ref.name == "" {
		return namespaceRef{}, "", "The namespace query parameter must name a namespace."
	}
	if hasLibrary {
		library, err := strconv.ParseBool(values.Get(fieldLibrary))
		if err != nil {
			return namespaceRef{}, "", "The library query parameter must be true or false."
		}
		ref.library = library
	}
	values.Del(fieldNamespace)
	values.Del(fieldLibrary)
	return ref, values.Encode(), ""
}

// scopedAPIKey carries the API of the namespace a call addresses.
type scopedAPIKey struct{}

// apiIn returns the API of the namespace ctx addresses, or the API of the
// default namespace when ctx addresses none.
func (svc *Service) apiIn(ctx context.Context) *frontendapi.API {
	if api, ok := ctx.Value(scopedAPIKey{}).(*frontendapi.API); ok {
		return api
	}
	return svc.api
}

// namespacesEnabled reports whether calls name namespaces.
func (svc *Service) namespacesEnabled() bool {
	return svc.api != nil && svc.api.NamespacesEnabled()
}

// inNamespace returns ctx addressing the namespace of ref, with the caller's
// access to it. While namespaces are off, it returns ctx.
func (svc *Service) inNamespace(ctx context.Context, ref namespaceRef) (context.Context, error) {
	if !svc.namespacesEnabled() {
		return ctx, nil
	}
	target, scoped, err := svc.api.InNamespace(ctx, ref.name, ref.library)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(scoped, scopedAPIKey{}, target), nil
}

// resourceScope takes the namespace and library query parameters out of
// parsed, a DAG or run resource URI, while namespaces are on, and returns
// them with ctx addressing their namespace. Any other URI is left as it is.
func (svc *Service) resourceScope(ctx context.Context, parsed *url.URL) (namespaceRef, context.Context, error) {
	if !svc.namespacesEnabled() || (parsed.Host != readTargetDAGs && parsed.Host != readTargetRuns) {
		return namespaceRef{}, ctx, nil
	}
	ref, rest, problem := splitNamespaceQuery(parsed.RawQuery)
	if problem != "" {
		return namespaceRef{}, ctx, &readToolError{Code: readErrorInvalidResourceURI, Message: problem, URI: parsed.String()}
	}
	scoped, err := svc.inNamespace(ctx, ref)
	if err != nil {
		return namespaceRef{}, ctx, err
	}
	parsed.RawQuery = rest
	return ref, scoped, nil
}

// resourceAuditContext returns ctx naming the namespace that uri addresses,
// so the audit entries of its read record that namespace. A URI whose
// namespace does not resolve leaves ctx as it is; its read fails.
func (svc *Service) resourceAuditContext(ctx context.Context, uri string) context.Context {
	if !svc.namespacesEnabled() {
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
	if log.IsEstimate != nil {
		info.IsEstimate = *log.IsEstimate
	}
	return frontendapi.DAGRunLogsResponse{SchedulerLog: info, StepLogs: []frontendapi.StepLogInfo{}}, nil
}

// checkResourceNamespace returns ctx addressing the namespace that uri, a DAG
// or run resource URI, names, and refuses uri when the caller cannot see
// that namespace.
func (svc *Service) checkResourceNamespace(ctx context.Context, uri string) (context.Context, error) {
	parsed, err := url.Parse(uri)
	if err != nil {
		return ctx, err
	}
	_, scoped, err := svc.resourceScope(ctx, parsed)
	return scoped, err
}

// acrossNamespaces returns ctx for a search of every namespace the caller can
// see.
func acrossNamespaces(ctx context.Context) context.Context {
	return frontendapi.SearchAllNamespaces(ctx)
}

// explainMissingDAG returns err, naming the namespaces the caller can see
// that have a DAG called name when err is that DAG's not-found error in the
// namespace ctx addresses.
func (svc *Service) explainMissingDAG(ctx context.Context, name string, err error) error {
	if err == nil || name == "" || !svc.namespacesEnabled() {
		return err
	}
	return svc.apiIn(ctx).ExplainMissingDAG(ctx, name, err)
}

// namespaceFieldHint is the error for namespace or library given to a target or
// action that serves no single namespace.
func namespaceFieldHint(field, what string) string {
	if field == fieldLibrary {
		return "The library field applies to reading library DAGs and their runs, and to starting, retrying, and stopping those runs; " + what + " takes none: remove library."
	}
	return "The namespace field does not apply here: " + what + " serves no single namespace; remove namespace."
}

const namespaceFieldDescription = "Namespace, by name, matched without regard to case. Defaults to default. A namespace you cannot see is not found."

// readNamespaceFields are the read tool's schema changes while namespaces are
// on.
var readNamespaceFields = map[string]any{
	fieldNamespace: map[string]any{
		"type": "string",
		"description": namespaceFieldDescription + " dag_search and wiki_search without namespace search every namespace you can see, and each result names its namespace. " +
			"Not taken by references, reference, workbook, sandboxes, and upgrade.",
	},
	fieldLibrary: map[string]any{
		"type":        "boolean",
		"description": "true reads the library DAGs that run in namespace, and their runs there, apart from the namespace's own DAGs of the same names. For dags, dag, dag_spec, dag_search, runs, run, diagnose, run_logs, step_log, foreach_items, and foreach_item.",
	},
	readFieldWorkspace: map[string]any{
		"type":        "string",
		"description": "Not used while namespaces are on: Wiki, DAG search, and connection targets take namespace instead.",
	},
}

// watchNamespaceFields are the watch tool's schema changes while namespaces
// are on.
var watchNamespaceFields = map[string]any{
	fieldNamespace: map[string]any{
		"type":        "string",
		"description": namespaceFieldDescription,
	},
}

// changeNamespaceFields are the change tool's schema changes while namespaces
// are on.
var changeNamespaceFields = map[string]any{
	fieldNamespace: map[string]any{
		"type":        "string",
		"description": namespaceFieldDescription + " Every change type takes it.",
	},
	changeFieldWorkspace: nil,
	changeFieldType: map[string]any{
		"type":        "string",
		"enum":        []string{changeTypeUpsertDAG, changeTypeRenameDAG, changeTypeDeleteDAG, changeTypeSetDAGProfile, changeTypeClearDAGProfile, changeTypeUpsertWikiPage, changeTypeRenameWikiPage, changeTypeDeleteWikiPage, changeTypeUpsertSkill, changeTypeDeleteSkill, changeTypeUpsertSkillFile, changeTypeDeleteSkillFile},
		"description": "Change type. Defaults to upsert_dag. mode, type, and namespace are accepted for every change type; mode defaults to preview, so send mode=apply to write. Required fields per type: upsert_dag: name, spec. rename_dag: type, name, newName. delete_dag: type, name. set_dag_profile: type, name, profile. clear_dag_profile: type, name. upsert_wiki_page: type, path, content. rename_wiki_page: type, path, newPath. delete_wiki_page: type, path. upsert_skill: type, name, content. delete_skill: type, name. upsert_skill_file: type, name, path, content. delete_skill_file: type, name, path. Any other field is rejected for that change type.",
	},
}

// syncNamespaceFields are the sync tool's schema changes while namespaces are
// on.
var syncNamespaceFields = map[string]any{
	fieldNamespace: map[string]any{
		"type":        "string",
		"description": namespaceFieldDescription + " Each namespace has its own git sync.",
	},
}

// executeNamespaceFields are the execute tool's schema changes while namespaces
// are on.
var executeNamespaceFields = map[string]any{
	fieldNamespace: map[string]any{
		"type":        "string",
		"description": namespaceFieldDescription + " Runs that start, queue, or are retried belong to it. For stop_sandbox and delete_sandbox, it also takes the deletedNamespaceId or hostNamespaceId of the sandbox. Not taken by add_worker or upgrade.",
	},
	fieldLibrary: map[string]any{
		"type":        "boolean",
		"description": "true starts a library DAG in namespace, or retries or stops a run of one there, apart from the namespace's own DAG of the same name. Only for start with targetType dag, retry, and stop. A library run runs on this server and is not queued.",
	},
}

// withNamespaceFields returns schema with fields set as its properties while
// namespaces are on; a nil field removes the property.
func withNamespaceFields(schema json.RawMessage, namespaces bool, fields map[string]any) json.RawMessage {
	if !namespaces {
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

// namespacesToolDescription is what a tool's description adds while namespaces
// are on.
func namespacesToolDescription(namespaces bool, tool string) string {
	if !namespaces {
		return ""
	}
	switch tool {
	case toolRead:
		return " Namespaces are on: DAGs, runs, Wiki pages, and skills belong to a namespace. Pass namespace to read one; it defaults to default. " +
			"dag_search and wiki_search without namespace search every namespace you can see. Wiki URIs are dagu://wiki/{namespace}/{path}, and DAG and run URIs take ?namespace=<name>."
	case toolChange:
		return " Namespaces are on: each change addresses the DAGs, Wiki, or skills of namespace, which defaults to default."
	case toolWatch:
		return " Namespaces are on: DAGs and runs belong to a namespace. Pass namespace to watch one; it defaults to default. DAG and run URIs take ?namespace=<name>."
	case toolSync:
		return " Namespaces are on: each call addresses the git sync of namespace, which defaults to default."
	default:
		return " Namespaces are on: each action addresses the DAGs and runs of namespace, which defaults to default."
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

// namespacesReferenceText ends the tool references while namespaces are on.
const namespacesReferenceText = `

Namespaces:

Namespaces are on. DAGs, runs, Wiki pages, and skills belong to a namespace, and the fields below override what this reference says about workspace for them.

- namespace: a namespace name, matched without regard to case. Defaults to default. A namespace you cannot see is not found, as one that does not exist. dagu_read takes it for every target except references, reference, workbook, sandboxes, and upgrade; dagu_change for every change type; dagu_execute for every action except add_worker and upgrade, where stop_sandbox and delete_sandbox also take the deletedNamespaceId or hostNamespaceId of a sandbox; dagu_sync for every action.
- library: true addresses the library DAGs that run in namespace, and their runs there, apart from the namespace's own DAGs of the same names. dagu_read takes it for dags, dag, dag_spec, dag_search, runs, run, diagnose, run_logs, step_log, foreach_items, and foreach_item; dagu_execute for start with targetType dag, retry, and stop. A library run runs on this server and is not queued.
- dag_search and wiki_search without namespace search every namespace you can see, a few at a time, in namespace name order; each result names its namespace. With namespace, they search that namespace alone. A cursor continues only the search that made it.
- workspace does not apply to Wiki targets, Wiki changes, dag_search, connections, or connection. A namespace owns its connections. A page of a v2 workspace in the default namespace is addressed by its path, such as ops/runbook.
- Wiki URIs are dagu://wiki/{namespace} and dagu://wiki/{namespace}/{path}; dagu://wiki lists the default namespace's Wiki. DAG and run URIs name their namespace with ?namespace=<name>, and library=true for library DAGs. Every URI a result returns carries them, so it reads back the same namespace.
- A DAG the namespace lacks is not found, and the error names the namespaces you can see that have a DAG of that name.
`

// namespaceName returns the name a wiki URI uses for the namespace ref names.
func (r namespaceRef) namespaceName() string {
	if r.name == "" {
		return namespace.DefaultName
	}
	return r.name
}

// aliasLegacyNamespace moves the legacy namespace field of a call's fields to
// namespace. It returns a message when both fields name different
// namespaces.
func aliasLegacyNamespace(fields map[string]json.RawMessage) string {
	legacy, ok := fields[legacyFieldNamespace]
	if !ok {
		return ""
	}
	if current, named := fields[fieldNamespace]; named && !bytes.Equal(bytes.TrimSpace(current), bytes.TrimSpace(legacy)) {
		return "The project and namespace fields name different namespaces: give namespace alone."
	}
	fields[fieldNamespace] = legacy
	delete(fields, legacyFieldNamespace)
	return ""
}
