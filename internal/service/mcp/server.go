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
	"strings"
	"sync"
	"time"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/sse"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	toolRead    = "dagu_read"
	toolChange  = "dagu_change"
	toolExecute = "dagu_execute"
	toolWatch   = "dagu_watch"

	resourceMIMEJSON = "application/json"
	resourceMIMEText = "text/markdown"
	resourceMIMEYAML = "application/yaml"

	defaultRunWatchPollInterval = 2 * time.Second
	defaultRunWatchMaxErrors    = 30

	// sessionlessRevision is the first MCP protocol revision whose requests
	// carry everything a call needs, so its clients keep no session.
	sessionlessRevision = "2026-07-28"
)

// Service owns the Dagu MCP server and the small amount of state needed for
// resource subscriptions.
type Service struct {
	api *frontendapi.API

	mu       sync.Mutex
	server   *mcpsdk.Server
	watchers map[string]*resourceWatcher
	nextID   uint64

	watchPollInterval time.Duration
	watchMaxErrors    int

	// remote is set on the server that takes calls from Dagu Cloud.
	remote *remoteCalls
	// watchTopic opens the live-update topics that dagu_watch waits on. A
	// server without it offers no dagu_watch.
	watchTopic topicWatcher
}

// topicWatcher opens a watch of topic among the live-update topics of the
// namespace whose API is api.
type topicWatcher func(api *frontendapi.API, topic string) (*sse.TopicWatch, error)

// remoteCalls is what the server that takes calls from Dagu Cloud checks.
type remoteCalls struct {
	// approvals reports whether calls may decide steps waiting for a person,
	// release held steps, and set the status of a step.
	approvals func(context.Context) bool
}

type resourceWatcher struct {
	id     uint64
	cancel func()
	// sessions are the sessions subscribed to the watched URI. Only a
	// session that subscribed ends its own subscription.
	sessions map[*mcpsdk.ServerSession]struct{}
}

// NewHTTPHandler returns a Streamable HTTP MCP handler backed by the Dagu API.
// Clients on protocol revision 2026-07-28 or later are served without a
// session; clients on earlier revisions initialize one, which serves only the
// caller that initialized it. A session ends after an hour with no request in
// flight; an open event stream counts as one. Open
// event streams carry periodic SSE comments so proxies keep them open.
// watchTopic opens the live-update topics that dagu_watch waits on.
//
// The handler takes any Host header, as a proxy on the same host passes on the
// public name. The caller checks the header where DNS rebinding is a threat.
func NewHTTPHandler(api *frontendapi.API, watchTopic func(*frontendapi.API, string) (*sse.TopicWatch, error)) http.Handler {
	return newHTTPHandler(newServer(api, nil, watchTopic), sseHeartbeatInterval, sessionIdleTimeout)
}

// newHTTPHandler serves server to clients of every protocol revision, writes
// an SSE comment on open event streams every heartbeat, and ends a session
// once none of its requests has been in flight for idle.
func newHTTPHandler(server *mcpsdk.Server, heartbeat, idle time.Duration) http.Handler {
	sessions := withSessions(newSessionHandler(server), server, idle)
	sessionless := newSessionlessHandler(server)
	return withSSEHeartbeat(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every request of a sessionless revision names it in this header. A
		// session client sends none on initialize and then names the earlier
		// revision its session negotiated.
		if r.Header.Get("Mcp-Protocol-Version") >= sessionlessRevision {
			sessionless.ServeHTTP(w, r)
			return
		}
		sessions.ServeHTTP(w, r)
	}), heartbeat)
}

// newSessionHandler serves server to clients that initialize a session.
// Replies to POST are plain JSON, so server-initiated messages use the
// standalone event stream.
func newSessionHandler(server *mcpsdk.Server) http.Handler {
	return mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server { return server },
		&mcpsdk.StreamableHTTPOptions{JSONResponse: true, DisableLocalhostProtection: true},
	)
}

// newSessionlessHandler serves server to requests that each stand alone. A
// call ends when its request ends.
func newSessionlessHandler(server *mcpsdk.Server) http.Handler {
	return mcpsdk.NewStreamableHTTPHandler(
		func(*http.Request) *mcpsdk.Server { return server },
		&mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, PropagateRequestCancellation: true, DisableLocalhostProtection: true},
	)
}

// NewCloudHandler returns the stateless MCP handler for the calls Dagu Cloud
// carries to this server. It offers no resource subscriptions. It decides a
// step waiting for a person only while approvals reports true, and only for
// the attempt the call names. Releasing a held step and setting the status of
// a step need approvals too. watchTopic opens the live-update topics that
// dagu_watch waits on.
func NewCloudHandler(api *frontendapi.API, approvals func(context.Context) bool, watchTopic func(*frontendapi.API, string) (*sse.TopicWatch, error)) http.Handler {
	return newCloudHandler(newServer(api, &remoteCalls{approvals: approvals}, watchTopic))
}

// newCloudHandler serves server to calls from Dagu Cloud, each in a session
// of its own, and ends the work of a call when its request ends.
func newCloudHandler(server *mcpsdk.Server) http.Handler {
	server.AddReceivingMiddleware(endWithRequest)
	handler := newSessionlessHandler(server)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := audit.WithSourceContext(r.Context(), ensureMCPSourceContext(r.Context()))
		ctx = context.WithValue(ctx, requestContextKey{}, r.Context())
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requestContextKey carries the context of the HTTP request a call came in.
type requestContextKey struct{}

// endWithRequest cancels a method's context when the request it came in ends.
// The SDK does this itself only for protocol versions from 2026-07-28, and
// turning remote access off must end the calls in flight whatever version a
// call uses.
func endWithRequest(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		request, ok := ctx.Value(requestContextKey{}).(context.Context)
		if !ok {
			return next(ctx, method, req)
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(request, cancel)
		defer stop()
		return next(ctx, method, req)
	}
}

// NewServer builds the MCP server used by the Streamable HTTP transport,
// without dagu_watch.
func NewServer(api *frontendapi.API) *mcpsdk.Server {
	return newServer(api, nil, nil)
}

func newServer(api *frontendapi.API, remote *remoteCalls, watchTopic topicWatcher) *mcpsdk.Server {
	svc := &Service{
		api:               api,
		watchers:          make(map[string]*resourceWatcher),
		watchPollInterval: defaultRunWatchPollInterval,
		watchMaxErrors:    defaultRunWatchMaxErrors,
		remote:            remote,
		watchTopic:        watchTopic,
	}
	options := &mcpsdk.ServerOptions{
		Capabilities: &mcpsdk.ServerCapabilities{
			Extensions: map[string]any{
				mcpAppsExtensionURI: mcpAppsCapability(),
				skillsExtensionID:   map[string]any{},
			},
			Prompts:   &mcpsdk.PromptCapabilities{},
			Resources: &mcpsdk.ResourceCapabilities{Subscribe: true},
			Tools:     &mcpsdk.ToolCapabilities{},
		},
		Instructions:       instructions,
		SubscribeHandler:   svc.subscribe,
		UnsubscribeHandler: svc.unsubscribe,
	}
	if remote != nil {
		// A stateless call ends with its response, so nothing could carry
		// an update.
		options.Capabilities.Resources = &mcpsdk.ResourceCapabilities{}
		options.SubscribeHandler, options.UnsubscribeHandler = nil, nil
	}
	server := mcpsdk.NewServer(&mcpsdk.Implementation{
		Name:    "dagu",
		Version: config.Version,
	}, options)
	svc.server = server

	registerTools(server, svc)
	registerResources(server, svc)
	registerPrompts(server, svc.namespacesEnabled())
	if err := registerSkills(server, bundledSkills()); err != nil {
		panic(err)
	}

	return server
}

type changeInput struct {
	Mode      string `json:"mode,omitempty" jsonschema:"preview or apply. Defaults to preview."`
	Type      string `json:"type,omitempty" jsonschema:"DAG definition, DAG profile, Wiki, or skill change type."`
	Name      string `json:"name,omitempty" jsonschema:"DAG name for DAG changes, or skill name for skill changes."`
	NewName   string `json:"newName,omitempty" jsonschema:"Destination DAG name for rename_dag."`
	Spec      string `json:"spec,omitempty" jsonschema:"DAG YAML specification for upsert_dag."`
	Profile   string `json:"profile,omitempty" jsonschema:"Runtime profile name for set_dag_profile."`
	Workspace string `json:"workspace,omitempty" jsonschema:"Wiki workspace for Wiki changes: default or a named workspace."`
	Path      string `json:"path,omitempty" jsonschema:"Wiki page or directory path for Wiki changes, or the path of a file of a skill for upsert_skill_file and delete_skill_file."`
	Content   string `json:"content,omitempty" jsonschema:"Markdown content for upsert_wiki_page, SKILL.md for upsert_skill, or the text of a skill file for upsert_skill_file."`
	NewPath   string `json:"newPath,omitempty" jsonschema:"Destination Wiki page or directory path for rename_wiki_page."`
	Namespace string `json:"namespace,omitempty" jsonschema:"Namespace of the change while namespaces are on. Defaults to default."`
	// space is the part of the wiki a Wiki change addresses.
	space wikiSpace
}

func registerTools(server *mcpsdk.Server, svc *Service) {
	falsePtr := new(false)
	truePtr := new(true)
	namespaces := svc.namespacesEnabled()

	server.AddTool(&mcpsdk.Tool{
		Meta:        runInspectorToolMeta(),
		Name:        toolRead,
		Title:       "Read Dagu state",
		Description: readToolDescription(svc.connectionsEnabled()) + namespacesToolDescription(namespaces, toolRead),
		InputSchema: withNamespaceFields(readToolInputSchema(svc.connectionsEnabled()), namespaces, readNamespaceFields),
		Annotations: &mcpsdk.ToolAnnotations{
			OpenWorldHint: falsePtr,
			ReadOnlyHint:  true,
			Title:         "Read Dagu state",
		},
	}, svc.readTool)

	server.AddTool(&mcpsdk.Tool{
		Name:        toolChange,
		Title:       "Preview or apply Dagu changes",
		Description: changeToolDescription(namespaces),
		InputSchema: withNamespaceFields(changeToolInputSchema(), namespaces, changeNamespaceFields),
		Annotations: &mcpsdk.ToolAnnotations{
			DestructiveHint: truePtr,
			OpenWorldHint:   falsePtr,
			Title:           "Preview or apply Dagu changes",
		},
	}, svc.changeTool)

	server.AddTool(&mcpsdk.Tool{
		Meta:        runInspectorToolMeta(),
		Name:        toolExecute,
		Title:       "Execute DAG-runs and decide waiting steps",
		Description: "Run control entry point. action=start or enqueue launches a DAG or inline spec; action=retry retries a finished run, or a failed step with stepName, also while the run is running; add subDAGRunId for a step of a child run, and failureId from dagu_read so that a repeated call runs the step once; dryRun=true previews a step retry of a finished run. A retry that the run accepts has not succeeded yet. action=stop terminates a DAG-run. action=add_worker, admin only, walks through Add worker: it reports what to change until the coordinators accept workers from other hosts, and with address creates a worker invite and the commands that join a worker. action=upgrade, admin only, upgrades Dagu to the latest release and restarts it; dagu_read target=upgrade first shows the versions, and why this install cannot upgrade itself when it cannot. action=stop_sandbox and delete_sandbox act on a named sandbox that dagu_read target=sandboxes lists. When dagu_read target=run shows a step waiting for a person (approval or humanTask), action=approve, reject, or push_back decides that step; pass the run's attemptId from that read so a decision based on a stale read is refused. While its chat.waitingFor is message or answer, a step takes action=send_message with message, or end_chat, and refuses a decision. action=hold keeps a step that has not started from starting until action=release, while other steps go on. action=set_status with status and, for succeeded, outputs records the result of a step whose work was done by hand, or that is not needed; the steps that its failure blocked then go on in a running run. Call release and set_status only when the user asks for it. Set wait=true to wait for the run result." + namespacesToolDescription(namespaces, toolExecute),
		InputSchema: withNamespaceFields(executeToolInputSchema(), namespaces, executeNamespaceFields),
		Annotations: &mcpsdk.ToolAnnotations{
			DestructiveHint: truePtr,
			OpenWorldHint:   falsePtr,
			Title:           "Execute DAG-runs and decide waiting steps",
		},
	}, svc.executeTool)

	server.AddTool(&mcpsdk.Tool{
		Name:        toolSync,
		Title:       "Publish, pull, or discard git sync changes",
		Description: syncToolDescription(namespaces),
		InputSchema: withNamespaceFields(syncToolInputSchema(), namespaces, syncNamespaceFields),
		Annotations: &mcpsdk.ToolAnnotations{
			DestructiveHint: truePtr,
			OpenWorldHint:   truePtr,
			Title:           "Publish, pull, or discard git sync changes",
		},
	}, svc.syncTool)

	if svc.watchTopic != nil {
		server.AddTool(&mcpsdk.Tool{
			Name:        toolWatch,
			Title:       "Wait for a change in Dagu",
			Description: watchToolDescription + namespacesToolDescription(namespaces, toolWatch),
			InputSchema: withNamespaceFields(watchToolInputSchema(), namespaces, watchNamespaceFields),
			Annotations: &mcpsdk.ToolAnnotations{
				IdempotentHint: true,
				OpenWorldHint:  falsePtr,
				ReadOnlyHint:   true,
				Title:          "Wait for a change in Dagu",
			},
		}, svc.watchTool)
	}
}

// changeToolDescription describes the change tool. While namespaces are on,
// a Wiki change addresses a namespace's wiki, which no workspace narrows.
func changeToolDescription(namespaces bool) string {
	if namespaces {
		return "Validate and optionally apply DAG definitions, DAG default profiles, or Markdown Wiki changes. Use mode=preview before mode=apply unless the user explicitly asked to write immediately." +
			namespacesToolDescription(namespaces, toolChange)
	}
	return "Validate and optionally apply DAG definitions, DAG default profiles, or Markdown Wiki changes. Wiki changes are workspace-aware. Use mode=preview before mode=apply unless the user explicitly asked to write immediately."
}

// readToolDescription describes the read tool, naming connections only
// while they are on.
func readToolDescription(connections bool) string {
	if connections {
		return "Read DAG specs and default profiles, workspace-aware Wiki pages, DAG-run details, including what a waiting chat step said and asks, failure diagnosis (target=diagnose), logs, list views, node inventories, named sandboxes, the state of a Dagu upgrade, connections, and Dagu MCP reference resources."
	}
	return "Read DAG specs and default profiles, workspace-aware Wiki pages, DAG-run details, including what a waiting chat step said and asks, failure diagnosis (target=diagnose), logs, list views, node inventories, named sandboxes, the state of a Dagu upgrade, and Dagu MCP reference resources."
}

func registerResources(server *mcpsdk.Server, svc *Service) {
	server.AddResource(&mcpsdk.Resource{
		Meta:        runInspectorResourceMeta(),
		URI:         runInspectorURI,
		Name:        runInspectorResource,
		Title:       "Dagu run inspector",
		Description: "Interactive run status, step, and log view for MCP Apps hosts.",
		MIMEType:    mcpAppMIMEType,
	}, svc.readResource)

	server.AddResource(&mcpsdk.Resource{
		URI:         readResourceReferenceCollectionURI,
		Name:        "dagu_references",
		Title:       "Dagu references",
		Description: "Available built-in MCP reference resources.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	for _, ref := range referenceResources() {
		server.AddResource(&mcpsdk.Resource{
			URI:         ref.uri,
			Name:        ref.name,
			Title:       ref.title,
			Description: ref.description,
			MIMEType:    resourceMIMEText,
		}, svc.readResource)
	}

	server.AddResource(&mcpsdk.Resource{
		URI:         readResourceDAGsCollectionURI,
		Name:        "dags",
		Title:       "DAGs",
		Description: "DAG summaries visible to the caller.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	// Reserved expansion lets valid query characters such as '+' and '*'
	// reach the collection's query validator.
	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://dags?{+query}",
		Name:        "dags_query",
		Title:       "DAGs (filtered)",
		Description: "DAG summaries visible to the caller. query is a URL query string accepted by dagu_read target=dags.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://dags/{name}/spec",
		Name:        "dag_spec",
		Title:       "DAG spec",
		Description: "Current YAML spec for a DAG. Server-side settings such as the default runtime profile are separate; read target=dag_profile.",
		MIMEType:    resourceMIMEYAML,
	}, svc.readResource)

	if svc.namespacesEnabled() {
		registerNamespaceResources(server, svc)
	} else {
		registerWorkspaceWikiResources(server, svc)
	}

	server.AddResource(&mcpsdk.Resource{
		URI:         readResourceRunsCollectionURI,
		Name:        "dag_runs",
		Title:       "DAG-runs",
		Description: "DAG-run summaries visible to the caller.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	registerRunResources(server, svc)
}

// registerNamespaceResources registers the resources whose URIs name a
// namespace while namespaces are on.
func registerNamespaceResources(server *mcpsdk.Server, svc *Service) {
	server.AddResource(&mcpsdk.Resource{
		URI:         readResourceWikiCollectionURI,
		Name:        "wiki",
		Title:       "Wiki",
		Description: "Wiki page tree of the default namespace.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://wiki/{namespace}",
		Name:        "namespace_wiki",
		Title:       "Namespace Wiki",
		Description: "Wiki page tree of one namespace.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://wiki/{namespace}/{path}",
		Name:        "wiki_page",
		Title:       "Wiki page",
		Description: "Current Markdown content for a Wiki page of one namespace. Nested paths are encoded as one URI segment.",
		MIMEType:    resourceMIMEText,
	}, svc.readResource)

	// Reserved expansion matches the query, so a filtered Wiki list, such
	// as dagu://wiki/infra?flat=true, reaches the handler.
	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://wiki?{+query}",
		Name:        "wiki_filtered",
		Title:       "Filtered Wiki",
		Description: "Wiki pages of the default namespace. query is a URL query string accepted by dagu_read target=wiki.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://wiki/{namespace}?{+query}",
		Name:        "namespace_wiki_filtered",
		Title:       "Filtered namespace Wiki",
		Description: "Wiki pages of one namespace. query is a URL query string accepted by dagu_read target=wiki.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	// Reserved expansion matches the query, so a DAG or run URI that names
	// its namespace with ?namespace= reaches the handler.
	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://dags/{+resource}",
		Name:        "namespace_dag_resource",
		Title:       "DAG resource of a namespace",
		Description: "Any DAG resource URI, such as dagu://dags/{name}/spec, with ?namespace=<name> for a namespace other than default, and library=true for a library DAG that runs in it.",
		MIMEType:    resourceMIMEYAML,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://runs/{+resource}",
		Name:        "namespace_run_resource",
		Title:       "DAG-run resource of a namespace",
		Description: "Any DAG-run resource URI, such as dagu://runs/{name}/{dagRunId}, with ?namespace=<name> for a namespace other than default, and library=true for a run of a library DAG.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)
}

// registerWorkspaceWikiResources registers the wiki resources whose URIs
// name a workspace while namespaces are off.
func registerWorkspaceWikiResources(server *mcpsdk.Server, svc *Service) {
	server.AddResource(&mcpsdk.Resource{
		URI:         readResourceWikiCollectionURI,
		Name:        "wiki",
		Title:       "Wiki",
		Description: "Wiki pages visible across accessible workspaces.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://wiki/{workspace}",
		Name:        "workspace_wiki",
		Title:       "Workspace Wiki",
		Description: "Wiki page tree for default or one named workspace.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://wiki/{workspace}/{path}",
		Name:        "wiki_page",
		Title:       "Wiki page",
		Description: "Current Markdown content for a Wiki page in default or one named workspace. Nested paths are encoded as one URI segment.",
		MIMEType:    resourceMIMEText,
	}, svc.readResource)
}

// registerRunResources registers the DAG-run resources.
func registerRunResources(server *mcpsdk.Server, svc *Service) {
	// The SDK matches registered resources by exact URI, so query-bearing
	// reads of the collection route through this template instead.
	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://runs?{+query}",
		Name:        "dag_runs_filtered",
		Title:       "Filtered DAG-runs",
		Description: "DAG-run summaries visible to the caller. query is a URL query string accepted by dagu_read target=runs. status may be repeated.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://runs/{name}/{dagRunId}",
		Name:        "dag_run",
		Title:       "DAG-run details",
		Description: "Current DAG-run details. Clients may subscribe to receive a resource update notification when the run reaches a terminal state or stops at a waiting checkpoint.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://runs/{name}/{dagRunId}/logs",
		Name:        "dag_run_logs",
		Title:       "DAG-run logs",
		Description: "DAG-run logs. Supports query parameters accepted by Dagu log readers, such as tail=100.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://runs/{name}/{dagRunId}/steps/{stepName}/logs",
		Name:        "dag_run_step_log",
		Title:       "DAG-run step log",
		Description: "Standard output and standard error for a DAG-run step. Supports tail, head, offset, limit, and stream query parameters.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://runs/{name}/{dagRunId}/sub/{subRunId}",
		Name:        "sub_dag_run",
		Title:       "Sub DAG-run details",
		Description: "Current details for a child DAG-run addressed under its root run.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://runs/{name}/{dagRunId}/sub/{subRunId}/logs",
		Name:        "sub_dag_run_logs",
		Title:       "Sub DAG-run logs",
		Description: "Scheduler log of a child DAG-run addressed under its root run. Supports tail.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	// Reserved expansion matches the query, so a read with tail reaches the
	// handler.
	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://runs/{name}/{dagRunId}/sub/{subRunId}/logs?{+query}",
		Name:        "sub_dag_run_logs_filtered",
		Title:       "Sub DAG-run logs (filtered)",
		Description: "Scheduler log of a child DAG-run. query takes tail.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
		URITemplate: "dagu://runs/{name}/{dagRunId}/sub/{subRunId}/steps/{stepName}/logs",
		Name:        "sub_dag_run_step_log",
		Title:       "Sub DAG-run step log",
		Description: "Standard output and standard error for a child DAG-run step. Supports tail, head, offset, limit, and stream query parameters.",
		MIMEType:    resourceMIMEJSON,
	}, svc.readResource)

	for _, prefix := range []struct{ uri, name, title, run string }{
		{"dagu://runs/{name}/{dagRunId}", "dag_run_", "DAG-run ", "a DAG-run"},
		{"dagu://runs/{name}/{dagRunId}/sub/{subRunId}", "sub_dag_run_", "Sub DAG-run ", "a child DAG-run"},
	} {
		server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
			URITemplate: prefix.uri + "/steps/{stepName}/foreach",
			Name:        prefix.name + "foreach_items",
			Title:       prefix.title + "foreach items",
			Description: "Items of a foreach step in " + prefix.run + ", with the status each body run reached. Supports parent, status, page, and perPage query parameters.",
			MIMEType:    resourceMIMEJSON,
		}, svc.readResource)
		server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
			URITemplate: prefix.uri + "/steps/{stepName}/foreach/{item}",
			Name:        prefix.name + "foreach_item",
			Title:       prefix.title + "foreach item",
			Description: "One item of a foreach step in " + prefix.run + ", with the status of each body step.",
			MIMEType:    resourceMIMEJSON,
		}, svc.readResource)
		server.AddResourceTemplate(&mcpsdk.ResourceTemplate{
			URITemplate: prefix.uri + "/steps/{stepName}/foreach/{item}/steps/{bodyStepName}/logs",
			Name:        prefix.name + "foreach_step_log",
			Title:       prefix.title + "foreach step log",
			Description: "Standard output and standard error for one body step of a foreach item in " + prefix.run + ". Supports tail, head, offset, limit, and stream query parameters.",
			MIMEType:    resourceMIMEJSON,
		}, svc.readResource)
	}
}

// registerPrompts registers the prompts. While namespaces are on, each takes
// the namespace it addresses, and the Wiki prompts take no workspace.
func registerPrompts(server *mcpsdk.Server, namespaces bool) {
	namespace := &mcpsdk.PromptArgument{Name: fieldNamespace, Description: "Namespace name. Defaults to default."}
	space := &mcpsdk.PromptArgument{Name: "workspace", Description: "default or a workspace name.", Required: true}
	if namespaces {
		space = namespace
	}
	withNamespace := func(args ...*mcpsdk.PromptArgument) []*mcpsdk.PromptArgument {
		if namespaces {
			return append(args, namespace)
		}
		return args
	}
	handler := func(prompt func(*mcpsdk.GetPromptRequest, bool) *mcpsdk.GetPromptResult) mcpsdk.PromptHandler {
		return func(_ context.Context, req *mcpsdk.GetPromptRequest) (*mcpsdk.GetPromptResult, error) {
			return prompt(req, namespaces), nil
		}
	}

	server.AddPrompt(&mcpsdk.Prompt{
		Name:        "dagu_create_dag",
		Title:       "Create a Dagu DAG",
		Description: "Draft, validate, and apply a new DAG using Dagu's compact MCP tool surface.",
		Arguments: withNamespace(
			&mcpsdk.PromptArgument{Name: "goal", Description: "What the DAG should do.", Required: true},
		),
	}, handler(promptCreateDAG))

	server.AddPrompt(&mcpsdk.Prompt{
		Name:        "dagu_edit_dag",
		Title:       "Edit a Dagu DAG",
		Description: "Read an existing DAG spec, make a scoped edit, preview validation, then apply.",
		Arguments: withNamespace(
			&mcpsdk.PromptArgument{Name: "name", Description: "DAG name.", Required: true},
			&mcpsdk.PromptArgument{Name: "change", Description: "Requested change.", Required: true},
		),
	}, handler(promptEditDAG))

	wikiDescription := "Draft, preview, and create a workspace-aware Wiki page."
	if namespaces {
		wikiDescription = "Draft, preview, and create a Wiki page of a namespace."
	}
	server.AddPrompt(&mcpsdk.Prompt{
		Name:        "dagu_create_wiki_page",
		Title:       "Create a Dagu Wiki page",
		Description: wikiDescription,
		Arguments: []*mcpsdk.PromptArgument{
			space,
			{Name: "path", Description: "Wiki page path without .md.", Required: true},
			{Name: "goal", Description: "What the Wiki page should contain.", Required: true},
		},
	}, handler(promptCreateWikiPage))

	server.AddPrompt(&mcpsdk.Prompt{
		Name:        "dagu_edit_wiki_page",
		Title:       "Edit a Dagu Wiki page",
		Description: "Read an existing Wiki page, make a scoped edit, preview, then apply.",
		Arguments: []*mcpsdk.PromptArgument{
			space,
			{Name: "path", Description: "Wiki page path without .md.", Required: true},
			{Name: "change", Description: "Requested change.", Required: true},
		},
	}, handler(promptEditWikiPage))

	server.AddPrompt(&mcpsdk.Prompt{
		Name:        "dagu_debug_failed_run",
		Title:       "Debug a failed Dagu run",
		Description: "Read a run and logs, explain the likely failure, then offer retry or stop as appropriate.",
		Arguments: withNamespace(
			&mcpsdk.PromptArgument{Name: "name", Description: "DAG name.", Required: true},
			&mcpsdk.PromptArgument{Name: "dagRunId", Description: "DAG-run ID.", Required: true},
		),
	}, handler(promptDebugRun))
}

// listDAGs returns the normalized DAG collection model. While namespaces are
// off, it includes the DAGs discovered under the alternate DAGs directory;
// while they are on, it lists the DAGs of the namespace ctx addresses, and
// the library DAGs only when ctx addresses the library, as the REST list
// does.
func (svc *Service) listDAGs(ctx context.Context, query string) (map[string]any, error) {
	list := svc.apiIn(ctx).GetDAGsListDataIncludingAltDirs
	if svc.namespacesEnabled() {
		list = svc.apiIn(ctx).GetDAGsListData
	}
	raw, err := list(ctx, query)
	if err != nil {
		return nil, err
	}
	return normalizeDAGList(raw)
}

func (svc *Service) getDAGSpec(ctx context.Context, name string) (map[string]any, error) {
	resp, err := svc.apiIn(ctx).GetDAGSpec(ctx, daguapi.GetDAGSpecRequestObject{
		FileName: daguapi.DAGFileName(name),
	})
	if err != nil {
		return nil, err
	}
	switch r := resp.(type) {
	case *daguapi.GetDAGSpec200JSONResponse:
		return map[string]any{"spec": r.Spec, "dag": r.Dag, "errors": r.Errors}, nil
	case daguapi.GetDAGSpec200JSONResponse:
		return map[string]any{"spec": r.Spec, "dag": r.Dag, "errors": r.Errors}, nil
	default:
		return nil, fmt.Errorf("unexpected get DAG spec response %T", resp)
	}
}

func (svc *Service) searchDAGs(ctx context.Context, input readInput) (map[string]any, error) {
	workspace, cursor, limit := input.Workspace, input.Cursor, input.Limit
	params := daguapi.SearchDAGFeedParams{Q: input.Search}
	if workspace != "" {
		value := daguapi.Workspace(workspace)
		params.Workspace = &value
	}
	if cursor != "" {
		value := daguapi.SearchCursor(cursor)
		params.Cursor = &value
	}
	if limit != 0 {
		value := daguapi.SearchLimit(limit)
		params.Limit = &value
	}

	resp, err := svc.apiIn(ctx).SearchDAGFeed(ctx, daguapi.SearchDAGFeedRequestObject{Params: params})
	if err != nil {
		return nil, err
	}
	var data daguapi.DAGSearchFeedResponse
	switch result := resp.(type) {
	case daguapi.SearchDAGFeed200JSONResponse:
		data = daguapi.DAGSearchFeedResponse(result)
	case *daguapi.SearchDAGFeed200JSONResponse:
		data = daguapi.DAGSearchFeedResponse(*result)
	default:
		return nil, fmt.Errorf("unexpected DAG search response %T", resp)
	}

	items := make([]map[string]any, 0, len(data.Results))
	for _, item := range data.Results {
		name := item.FileName
		if name == "" {
			name = item.Name
		}
		entry := map[string]any{
			"name":           name,
			"uri":            dagSpecURI(name),
			"matches":        item.Matches,
			"hasMoreMatches": item.HasMoreMatches,
		}
		if item.Workspace != nil && *item.Workspace != "" {
			entry["workspace"] = *item.Workspace
		}
		if item.Namespace != nil && *item.Namespace != "" {
			entry[fieldNamespace] = *item.Namespace
			if input.acrossNamespaces {
				entry["uri"] = namespaceRef{name: *item.Namespace}.scopeURI(dagSpecURI(name))
			}
		}
		if item.Library != nil && *item.Library {
			entry[fieldLibrary] = true
		}
		if item.NextMatchesCursor != nil && *item.NextMatchesCursor != "" {
			entry["nextMatchesCursor"] = *item.NextMatchesCursor
		}
		items = append(items, entry)
	}
	output := map[string]any{
		"results": items,
		"hasMore": data.HasMore,
	}
	if data.NextCursor != nil && *data.NextCursor != "" {
		output["nextCursor"] = *data.NextCursor
	}
	return output, nil
}

func (svc *Service) validateDAGSpec(ctx context.Context, name, spec string) (*daguapi.ValidateDAGSpec200JSONResponse, *ir.DAG, error) {
	return svc.apiIn(ctx).ValidateDAGSpecData(ctx, name, spec)
}

func (svc *Service) upsertDAG(ctx context.Context, name, spec string) (bool, error) {
	exists := true
	if _, err := svc.apiIn(ctx).GetDAGSpec(ctx, daguapi.GetDAGSpecRequestObject{
		FileName: daguapi.DAGFileName(name),
	}); err != nil {
		if !isDAGNotFound(err) {
			return false, err
		}
		exists = false
	}

	if !exists {
		body := &daguapi.CreateNewDAGJSONRequestBody{
			Name: daguapi.DAGName(name),
			Spec: &spec,
		}
		resp, err := svc.apiIn(ctx).CreateNewDAG(ctx, daguapi.CreateNewDAGRequestObject{Body: body})
		if err != nil {
			return false, err
		}
		switch resp.(type) {
		case *daguapi.CreateNewDAG201JSONResponse, daguapi.CreateNewDAG201JSONResponse:
			return true, nil
		default:
			return false, fmt.Errorf("unexpected create DAG response %T", resp)
		}
	}

	body := &daguapi.UpdateDAGSpecJSONRequestBody{Spec: spec}
	resp, err := svc.apiIn(ctx).UpdateDAGSpec(ctx, daguapi.UpdateDAGSpecRequestObject{
		FileName: daguapi.DAGFileName(name),
		Body:     body,
	})
	if err != nil {
		return false, err
	}
	switch resp.(type) {
	case *daguapi.UpdateDAGSpec200JSONResponse, daguapi.UpdateDAGSpec200JSONResponse:
		return false, nil
	default:
		return false, fmt.Errorf("unexpected update DAG response %T", resp)
	}
}

func (svc *Service) renameDAG(ctx context.Context, name, newName string) error {
	resp, err := svc.apiIn(ctx).RenameDAG(ctx, daguapi.RenameDAGRequestObject{
		FileName: daguapi.DAGFileName(name),
		Body: &daguapi.RenameDAGJSONRequestBody{
			NewFileName: newName,
		},
	})
	if err != nil {
		return err
	}
	switch resp.(type) {
	case *daguapi.RenameDAG200Response, daguapi.RenameDAG200Response:
		return nil
	default:
		return fmt.Errorf("unexpected rename DAG response %T", resp)
	}
}

func (svc *Service) deleteDAG(ctx context.Context, name string) error {
	resp, err := svc.apiIn(ctx).DeleteDAG(ctx, daguapi.DeleteDAGRequestObject{
		FileName: daguapi.DAGFileName(name),
	})
	if err != nil {
		return err
	}
	switch resp.(type) {
	case *daguapi.DeleteDAG204Response, daguapi.DeleteDAG204Response:
		return nil
	default:
		return fmt.Errorf("unexpected delete DAG response %T", resp)
	}
}

func (svc *Service) startDAG(ctx context.Context, targetType string, input executeInput) (string, []string, error) {
	body := executeBody(input)
	switch targetType {
	case "dag":
		if err := requireName(input.Name); err != nil {
			return "", nil, err
		}
		resp, err := svc.apiIn(ctx).ExecuteDAG(ctx, daguapi.ExecuteDAGRequestObject{
			FileName: daguapi.DAGFileName(input.Name),
			Body:     body,
		})
		if err != nil {
			return "", nil, err
		}
		switch r := resp.(type) {
		case daguapi.ExecuteDAG200JSONResponse:
			return string(r.DagRunId), derefWarnings(r.Warnings), nil
		case *daguapi.ExecuteDAG200JSONResponse:
			return string(r.DagRunId), derefWarnings(r.Warnings), nil
		default:
			return "", nil, fmt.Errorf("unexpected execute DAG response %T", resp)
		}
	case "inline_spec":
		if strings.TrimSpace(input.Spec) == "" {
			return "", nil, errors.New("spec is required for inline_spec target")
		}
		inlineBody := &daguapi.ExecuteDAGRunFromSpecJSONRequestBody{
			DagRunId:    body.DagRunId,
			Labels:      body.Labels,
			Name:        stringPtr(input.Name),
			NoReuse:     body.NoReuse,
			Params:      body.Params,
			Profile:     body.Profile,
			Singleton:   body.Singleton,
			Spec:        input.Spec,
			TargetNodes: body.TargetNodes,
		}
		resp, err := svc.apiIn(ctx).ExecuteDAGRunFromSpec(ctx, daguapi.ExecuteDAGRunFromSpecRequestObject{Body: inlineBody})
		if err != nil {
			return "", nil, err
		}
		switch r := resp.(type) {
		case daguapi.ExecuteDAGRunFromSpec200JSONResponse:
			return string(r.DagRunId), nil, nil
		case *daguapi.ExecuteDAGRunFromSpec200JSONResponse:
			return string(r.DagRunId), nil, nil
		default:
			return "", nil, fmt.Errorf("unexpected execute inline DAG response %T", resp)
		}
	default:
		return "", nil, fmt.Errorf("unsupported start targetType %q", targetType)
	}
}

func (svc *Service) enqueueDAG(ctx context.Context, targetType string, input executeInput) (string, []string, error) {
	body := enqueueBody(input)
	switch targetType {
	case "dag":
		if err := requireName(input.Name); err != nil {
			return "", nil, err
		}
		resp, err := svc.apiIn(ctx).EnqueueDAGDAGRun(ctx, daguapi.EnqueueDAGDAGRunRequestObject{
			FileName: daguapi.DAGFileName(input.Name),
			Body:     body,
		})
		if err != nil {
			return "", nil, err
		}
		switch r := resp.(type) {
		case daguapi.EnqueueDAGDAGRun200JSONResponse:
			return string(r.DagRunId), derefWarnings(r.Warnings), nil
		case *daguapi.EnqueueDAGDAGRun200JSONResponse:
			return string(r.DagRunId), derefWarnings(r.Warnings), nil
		default:
			return "", nil, fmt.Errorf("unexpected enqueue DAG response %T", resp)
		}
	case "inline_spec":
		if strings.TrimSpace(input.Spec) == "" {
			return "", nil, errors.New("spec is required for inline_spec target")
		}
		inlineBody := &daguapi.EnqueueDAGRunFromSpecJSONRequestBody{
			DagRunId:    body.DagRunId,
			Labels:      body.Labels,
			Name:        stringPtr(input.Name),
			NoReuse:     body.NoReuse,
			Params:      body.Params,
			Profile:     body.Profile,
			Queue:       body.Queue,
			Singleton:   body.Singleton,
			Spec:        input.Spec,
			TargetNodes: body.TargetNodes,
		}
		resp, err := svc.apiIn(ctx).EnqueueDAGRunFromSpec(ctx, daguapi.EnqueueDAGRunFromSpecRequestObject{Body: inlineBody})
		if err != nil {
			return "", nil, err
		}
		switch r := resp.(type) {
		case daguapi.EnqueueDAGRunFromSpec200JSONResponse:
			return string(r.DagRunId), nil, nil
		case *daguapi.EnqueueDAGRunFromSpec200JSONResponse:
			return string(r.DagRunId), nil, nil
		default:
			return "", nil, fmt.Errorf("unexpected enqueue inline DAG response %T", resp)
		}
	default:
		return "", nil, fmt.Errorf("unsupported enqueue targetType %q", targetType)
	}
}

// derefWarnings returns the warnings of a launch response.
func derefWarnings(warnings *[]string) []string {
	if warnings == nil {
		return nil
	}
	return *warnings
}

func (svc *Service) retryDAGRun(ctx context.Context, input executeInput) (string, error) {
	if err := requireIncludeDownstreamStep(input); err != nil {
		return "", err
	}
	return svc.apiIn(ctx).SubmitRetry(ctx, retryDAGRunRequest(input))
}

func retryDAGRunRequest(input executeInput) daguapi.RetryDAGRunRequestObject {
	return daguapi.RetryDAGRunRequestObject{
		Name:     daguapi.DAGName(input.Name),
		DagRunId: daguapi.DAGRunId(input.DAGRunID),
		Body: &daguapi.RetryDAGRunJSONRequestBody{
			DagRunId:            input.DAGRunID,
			StepName:            optionalString(input.StepName),
			SubDAGRunId:         optionalString(input.SubDAGRunID),
			IncludeDownstream:   new(input.IncludeDownstream),
			BypassPreconditions: new(input.BypassPreconditions),
			FailureId:           optionalString(input.FailureID),
		},
	}
}

func (svc *Service) stopDAGRun(ctx context.Context, input executeInput) error {
	resp, err := svc.apiIn(ctx).TerminateDAGRun(ctx, daguapi.TerminateDAGRunRequestObject{
		Name:     daguapi.DAGName(input.Name),
		DagRunId: daguapi.DAGRunId(input.DAGRunID),
	})
	if err != nil {
		return err
	}
	switch resp.(type) {
	case daguapi.TerminateDAGRun200Response, *daguapi.TerminateDAGRun200Response:
		return nil
	default:
		return fmt.Errorf("unexpected stop DAG-run response %T", resp)
	}
}

func executeBody(input executeInput) *daguapi.ExecuteDAGJSONRequestBody {
	body := &daguapi.ExecuteDAGJSONRequestBody{DagName: stringPtr(input.Name)}
	if input.Library {
		// A library run keeps the name its file gives it, so the API
		// refuses any dagName for it.
		body.DagName = nil
	}
	if input.DAGRunID != "" {
		body.DagRunId = &input.DAGRunID
	}
	if input.Params != "" {
		body.Params = &input.Params
	}
	if input.Singleton {
		body.Singleton = &input.Singleton
	}
	if input.NoReuse {
		body.NoReuse = &input.NoReuse
	}
	if input.ScheduleTime != "" {
		body.ScheduleTime = &input.ScheduleTime
	}
	body.Profile = profileOverride(input)
	if len(input.Labels) > 0 {
		labels := daguapi.Labels(input.Labels)
		body.Labels = &labels
	}
	if len(input.TargetNodes) > 0 {
		nodes := daguapi.TargetNodes(input.TargetNodes)
		body.TargetNodes = &nodes
	}
	return body
}

func enqueueBody(input executeInput) *daguapi.EnqueueDAGDAGRunJSONRequestBody {
	body := &daguapi.EnqueueDAGDAGRunJSONRequestBody{DagName: stringPtr(input.Name)}
	if input.DAGRunID != "" {
		body.DagRunId = &input.DAGRunID
	}
	if input.Params != "" {
		body.Params = &input.Params
	}
	if input.Queue != "" {
		body.Queue = &input.Queue
	}
	if input.Singleton {
		body.Singleton = &input.Singleton
	}
	if input.NoReuse {
		body.NoReuse = &input.NoReuse
	}
	if input.ScheduleTime != "" {
		body.ScheduleTime = &input.ScheduleTime
	}
	body.Profile = profileOverride(input)
	if len(input.Labels) > 0 {
		labels := daguapi.Labels(input.Labels)
		body.Labels = &labels
	}
	if len(input.TargetNodes) > 0 {
		nodes := daguapi.TargetNodes(input.TargetNodes)
		body.TargetNodes = &nodes
	}
	return body
}

// profileOverride returns the runtime profile selected for a launch, or nil to
// keep the server's default profile resolution for the DAG.
func profileOverride(input executeInput) *daguapi.RuntimeProfileOverride {
	if input.Profile == "" {
		return nil
	}
	profile := daguapi.RuntimeProfileOverride(input.Profile)
	return &profile
}

func (svc *Service) readResourceText(ctx context.Context, rawURI string) (string, string, error) {
	parsed, err := url.Parse(rawURI)
	if err != nil {
		return "", "", err
	}
	if parsed.Scheme == "ui" {
		if rawURI == runInspectorURI {
			return runInspectorHTML, mcpAppMIMEType, nil
		}
		return "", "", mcpsdk.ResourceNotFoundError(rawURI)
	}
	if parsed.Scheme != "dagu" {
		return "", "", mcpsdk.ResourceNotFoundError(rawURI)
	}

	segments, err := uriPathSegments(parsed)
	if err != nil {
		return "", "", err
	}
	ref, ctx, err := svc.resourceScope(ctx, parsed)
	if err != nil {
		return "", "", err
	}

	switch parsed.Host {
	case "reference":
		if len(segments) == 0 {
			if parsed.RawQuery != "" {
				return "", "", mcpsdk.ResourceNotFoundError(rawURI)
			}
			text, err := jsonText(readReferenceCollection())
			if err != nil {
				return "", "", err
			}
			return text, resourceMIMEJSON, nil
		}
		if len(segments) != 1 {
			return "", "", mcpsdk.ResourceNotFoundError(rawURI)
		}
		ref, ok := referenceByTopic(segments[0])
		if !ok {
			return "", "", mcpsdk.ResourceNotFoundError(rawURI)
		}
		return svc.referenceText(ref), resourceMIMEText, nil
	case "dags":
		if len(segments) == 0 {
			if readErr := validateReadQuery(readTargetDAGs, parsed.RawQuery, true, rawURI); readErr != nil {
				return "", "", mcpsdk.ResourceNotFoundError(rawURI)
			}
			if err := svc.requireAPI(); err != nil {
				return "", "", err
			}
			data, err := svc.listDAGs(ctx, parsed.RawQuery)
			if err != nil {
				return "", "", err
			}
			text, err := jsonText(ref.scopeData(data))
			if err != nil {
				return "", "", err
			}
			return text, resourceMIMEJSON, nil
		}
		if len(segments) != 2 || segments[1] != "spec" || ir.ValidateDAGName(segments[0]) != nil {
			return "", "", mcpsdk.ResourceNotFoundError(rawURI)
		}
		if err := svc.requireAPI(); err != nil {
			return "", "", err
		}
		spec, err := svc.getDAGSpec(ctx, segments[0])
		if err != nil {
			return "", "", svc.explainMissingDAG(ctx, segments[0], err)
		}
		rawSpec, _ := spec["spec"].(string)
		return rawSpec, resourceMIMEYAML, nil
	case "wiki", "docs":
		input, readErr := parseReadResourceURI(rawURI, svc.namespacesEnabled())
		if readErr != nil {
			return "", "", mcpsdk.ResourceNotFoundError(rawURI)
		}
		if err := svc.requireAPI(); err != nil {
			return "", "", err
		}
		ctx, err := svc.readScope(ctx, input)
		if err != nil {
			return "", "", err
		}
		if input.Target == readTargetWikiPage {
			page, err := svc.getWikiPage(ctx, input.space, input.Path)
			if err != nil {
				return "", "", err
			}
			return page.Content, resourceMIMEText, nil
		}
		data, err := svc.listWikiPages(ctx, input.space, input.Query)
		if err != nil {
			return "", "", err
		}
		text, err := jsonText(data)
		if err != nil {
			return "", "", err
		}
		return text, resourceMIMEJSON, nil
	case "runs":
		if len(segments) == 0 {
			if readErr := validateReadQuery(readTargetRuns, parsed.RawQuery, true, rawURI); readErr != nil {
				return "", "", mcpsdk.ResourceNotFoundError(rawURI)
			}
			if err := svc.requireAPI(); err != nil {
				return "", "", err
			}
			raw, err := svc.apiIn(ctx).GetDAGRunsListData(ctx, parsed.RawQuery)
			if err != nil {
				return "", "", err
			}
			data, err := normalizeRunList(raw)
			if err != nil {
				return "", "", err
			}
			text, err := jsonText(ref.scopeData(data))
			if err != nil {
				return "", "", err
			}
			return text, resourceMIMEJSON, nil
		}
		if foreach, ok := parseForeachResource(segments); ok {
			return svc.readForeachResource(ctx, rawURI, foreach, parsed.RawQuery)
		}
		if isSubRunLogsResourceSegments(segments) {
			if readErr := validateReadQuery(readTargetRunLogs, parsed.RawQuery, true, rawURI); readErr != nil {
				return "", "", mcpsdk.ResourceNotFoundError(rawURI)
			}
			if err := svc.requireAPI(); err != nil {
				return "", "", err
			}
			data, err := svc.subRunLogsData(ctx, segments[0], segments[1], segments[3], parsed.RawQuery)
			if err != nil {
				return "", "", err
			}
			text, err := jsonText(data)
			if err != nil {
				return "", "", err
			}
			return text, resourceMIMEJSON, nil
		}
		if !isRunResourceSegments(segments) && !isStepLogResourceSegments(segments) &&
			!isSubRunResourceSegments(segments) && !isSubStepLogResourceSegments(segments) {
			return "", "", mcpsdk.ResourceNotFoundError(rawURI)
		}
		if isStepLogResourceSegments(segments) || isSubStepLogResourceSegments(segments) {
			if readErr := validateReadQuery(readTargetStepLog, parsed.RawQuery, true, rawURI); readErr != nil {
				return "", "", mcpsdk.ResourceNotFoundError(rawURI)
			}
		}
		if err := svc.requireAPI(); err != nil {
			return "", "", err
		}
		identifier := segments[0] + "/" + segments[1]
		var data any
		switch {
		case isStepLogResourceSegments(segments):
			data, err = svc.apiIn(ctx).GetStepLogDataByRef(
				ctx,
				ir.NewDAGRunRef(segments[0], segments[1]),
				segments[3],
				stepLogReadOptions(parsed.RawQuery),
			)
		case isSubStepLogResourceSegments(segments):
			data, err = svc.apiIn(ctx).GetSubStepLogDataByRef(
				ctx,
				ir.NewDAGRunRef(segments[0], segments[1]),
				segments[3],
				segments[5],
				stepLogReadOptions(parsed.RawQuery),
			)
		case isSubRunResourceSegments(segments):
			if parsed.RawQuery != "" {
				return "", "", mcpsdk.ResourceNotFoundError(rawURI)
			}
			data, err = svc.runResourceData(ctx, segments[0], segments[1], segments[3])
		case len(segments) == 3:
			if parsed.RawQuery != "" {
				identifier += "?" + parsed.RawQuery
			}
			data, err = svc.apiIn(ctx).GetDAGRunLogsData(ctx, identifier)
		default:
			data, err = svc.runResourceData(ctx, segments[0], segments[1], "")
		}
		if err != nil {
			return "", "", err
		}
		text, err := jsonText(ref.scopeData(data))
		if err != nil {
			return "", "", err
		}
		return text, resourceMIMEJSON, nil
	default:
		return "", "", mcpsdk.ResourceNotFoundError(rawURI)
	}
}

// readForeachResource serves the foreach item resources of a run.
// runResourceData returns the run details for a run resource, with its
// outputs added. subRunID is empty for a root run.
func (svc *Service) runResourceData(ctx context.Context, name, dagRunID, subRunID string) (any, error) {
	result, err := svc.apiIn(ctx).GetDAGRunDetailsWithOutputsData(ctx, name, dagRunID, subRunID)
	if err != nil {
		return nil, err
	}
	return withRunOutputs(result), nil
}

func (svc *Service) readForeachResource(ctx context.Context, rawURI string, resource runResource, rawQuery string) (string, string, error) {
	if resource.queryTarget() == "" && rawQuery != "" {
		return "", "", mcpsdk.ResourceNotFoundError(rawURI)
	}
	if readErr := validateReadQuery(resource.queryTarget(), rawQuery, true, rawURI); readErr != nil {
		return "", "", mcpsdk.ResourceNotFoundError(rawURI)
	}
	if err := svc.requireAPI(); err != nil {
		return "", "", err
	}
	ref := ir.NewDAGRunRef(resource.addr.name, resource.addr.dagRunID)
	var (
		data any
		err  error
	)
	switch resource.kind {
	case runResourceForeachItems:
		data, err = svc.apiIn(ctx).GetForeachItemsDataByRef(ctx, ref, resource.addr.subRunID, resource.stepName, foreachItemsQuery(rawQuery))
	case runResourceForeachItem:
		data, err = svc.apiIn(ctx).GetForeachItemDataByRef(ctx, ref, resource.addr.subRunID, resource.stepName, resource.item)
	case runResourceForeachStepLog:
		data, err = svc.apiIn(ctx).GetForeachStepLogDataByRef(ctx, ref, resource.addr.subRunID, resource.stepName, resource.item, resource.bodyStepName, stepLogReadOptions(rawQuery))
	case runResourceOther:
		return "", "", mcpsdk.ResourceNotFoundError(rawURI)
	}
	if err != nil {
		return "", "", err
	}
	text, err := jsonText(data)
	if err != nil {
		return "", "", err
	}
	return text, resourceMIMEJSON, nil
}

func (svc *Service) subscribe(ctx context.Context, req *mcpsdk.SubscribeRequest) error {
	if !isRunResourceURI(req.Params.URI) {
		return nil
	}
	ctx = withMCPSubscriptionSourceContext(ctx, req, "subscribe_resource")
	details := resourceAuditDetails(req.Params.URI)
	// One watcher notifies every session subscribed to a URI, so each
	// subscriber must be able to read the run itself.
	ctx, err := svc.checkResourceNamespace(ctx, req.Params.URI)
	if err == nil {
		err = svc.checkRunReadable(ctx, req.Params.URI)
	}
	if err != nil {
		logMCPAudit(ctx, svc.api, "mcp.resource.subscribe.denied", withAuditResult(details, "denied"))
		return err
	}

	svc.mu.Lock()
	if watcher, ok := svc.watchers[req.Params.URI]; ok {
		watcher.sessions[req.Session] = struct{}{}
		svc.mu.Unlock()
		logMCPAudit(ctx, svc.api, "mcp.resource.subscribe.succeeded", withAuditResult(details, "succeeded"))
		return nil
	}

	watchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	svc.nextID++
	id := svc.nextID
	svc.watchers[req.Params.URI] = &resourceWatcher{id: id, cancel: cancel, sessions: map[*mcpsdk.ServerSession]struct{}{req.Session: {}}}
	svc.mu.Unlock()

	go svc.watchRunResource(watchCtx, req.Params.URI, id)
	logMCPAudit(ctx, svc.api, "mcp.resource.subscribe.succeeded", withAuditResult(details, "succeeded"))
	return nil
}

// checkRunReadable returns an error when the caller cannot read the run of uri.
// A run that the caller may not see gets the error of one that does not exist.
func (svc *Service) checkRunReadable(ctx context.Context, uri string) error {
	_, err := svc.runStatus(ctx, uri)
	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok && apiErr.Code == daguapi.ErrorCodeNotFound {
		return mcpsdk.ResourceNotFoundError(uri)
	}
	return err
}

func (svc *Service) unsubscribe(ctx context.Context, req *mcpsdk.UnsubscribeRequest) error {
	ctx = withMCPUnsubscribeSourceContext(ctx, req)
	ctx = svc.resourceAuditContext(ctx, req.Params.URI)
	details := resourceAuditDetails(req.Params.URI)
	svc.mu.Lock()
	watcher, ok := svc.watchers[req.Params.URI]
	if ok {
		delete(watcher.sessions, req.Session)
		if len(watcher.sessions) == 0 {
			watcher.cancel()
			delete(svc.watchers, req.Params.URI)
		}
	}
	svc.mu.Unlock()

	logMCPAudit(ctx, svc.api, "mcp.resource.unsubscribe.succeeded", withAuditResult(details, "succeeded"))
	return nil
}

// keepConnectedSessions drops the watcher's sessions that ended without
// unsubscribing, and stops the watcher when none is left. A session that ends
// leaves the server's session list, as it leaves the SDK's own subscriptions.
// It reports whether the watcher still has a session to notify.
func (svc *Service) keepConnectedSessions(uri string, id uint64) bool {
	if svc.server == nil {
		return true
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	watcher, ok := svc.watchers[uri]
	if !ok || watcher.id != id {
		// The last subscriber unsubscribed and stopped this watcher.
		return false
	}
	// A session joins the server's list when it connects, before it can
	// subscribe, so every subscriber still connected is listed here.
	connected := make(map[*mcpsdk.ServerSession]struct{})
	for session := range svc.server.Sessions() {
		connected[session] = struct{}{}
	}
	for session := range watcher.sessions {
		if _, ok := connected[session]; !ok {
			delete(watcher.sessions, session)
		}
	}
	if len(watcher.sessions) > 0 {
		return true
	}
	watcher.cancel()
	delete(svc.watchers, uri)
	return false
}

// watchState tracks whether the current waiting checkpoint has already been
// announced, so a checkpoint notifies once rather than once per poll.
type watchState struct {
	notifiedWaiting bool
}

// observe reports whether the watcher should send a resource update for status
// and whether it should stop watching afterwards.
func (w *watchState) observe(status int) (notify, stop bool) {
	switch {
	case isTerminalStatus(status):
		return true, true
	case ir.Status(status).IsWaiting():
		notify = !w.notifiedWaiting
		w.notifiedWaiting = true
		return notify, false
	default:
		w.notifiedWaiting = false
		return false, false
	}
}

func (svc *Service) watchRunResource(ctx context.Context, uri string, id uint64) {
	defer svc.removeWatcher(uri, id)

	pollInterval := svc.watchPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultRunWatchPollInterval
	}
	maxErrors := svc.watchMaxErrors
	if maxErrors <= 0 {
		maxErrors = defaultRunWatchMaxErrors
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	consecutiveErrors := 0
	var state watchState

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !svc.keepConnectedSessions(uri, id) {
				return
			}
			status, err := svc.runStatus(ctx, uri)
			if err != nil {
				consecutiveErrors++
				if consecutiveErrors >= maxErrors {
					return
				}
				continue
			}
			consecutiveErrors = 0
			notify, stop := state.observe(status)
			if notify {
				_ = svc.server.ResourceUpdated(ctx, &mcpsdk.ResourceUpdatedNotificationParams{URI: uri})
			}
			if stop {
				return
			}
		}
	}
}

func (svc *Service) removeWatcher(uri string, id uint64) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	watcher, ok := svc.watchers[uri]
	if ok && watcher.id == id {
		delete(svc.watchers, uri)
	}
}

func (svc *Service) runStatus(ctx context.Context, uri string) (int, error) {
	if err := svc.requireAPI(); err != nil {
		return 0, err
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		return 0, err
	}
	segments, err := uriPathSegments(parsed)
	if err != nil {
		return 0, err
	}
	if parsed.Host != "runs" || !isRunResourceSegments(segments) {
		return 0, mcpsdk.ResourceNotFoundError(uri)
	}
	_, ctx, err = svc.resourceScope(ctx, parsed)
	if err != nil {
		return 0, err
	}
	data, err := svc.apiIn(ctx).GetDAGRunDetailsData(ctx, segments[0]+"/"+segments[1])
	if err != nil {
		return 0, err
	}
	switch r := data.(type) {
	case daguapi.GetDAGRunDetails200JSONResponse:
		return int(r.DagRunDetails.Status), nil
	case *daguapi.GetDAGRunDetails200JSONResponse:
		return int(r.DagRunDetails.Status), nil
	default:
		return 0, fmt.Errorf("unexpected DAG-run details response %T", data)
	}
}

func isRunResourceURI(rawURI string) bool {
	parsed, err := url.Parse(rawURI)
	if err != nil || parsed.Scheme != "dagu" || parsed.Host != "runs" {
		return false
	}
	segments, err := uriPathSegments(parsed)
	return err == nil && isRunResourceSegments(segments)
}

func isRunResourceSegments(segments []string) bool {
	return len(segments) == 2 || (len(segments) == 3 && segments[2] == "logs")
}

func isStepLogResourceSegments(segments []string) bool {
	return len(segments) == 5 && segments[2] == "steps" && segments[4] == "logs"
}

func isSubRunResourceSegments(segments []string) bool {
	return len(segments) == 4 && segments[2] == "sub"
}

func isSubStepLogResourceSegments(segments []string) bool {
	return len(segments) == 7 && segments[2] == "sub" && segments[4] == "steps" && segments[6] == "logs"
}

// isSubRunLogsResourceSegments reports whether segments address the log of
// a child run.
func isSubRunLogsResourceSegments(segments []string) bool {
	return len(segments) == 5 && segments[2] == "sub" && segments[4] == "logs"
}

// isTerminalStatus reports whether a DAG-run status is final. A waiting
// checkpoint is not final: the run resumes once an operator resolves its
// waiting steps.
func isTerminalStatus(status int) bool {
	return ir.Status(status).IsTerminal()
}

func (svc *Service) requireAPI() error {
	if svc.api == nil {
		return errors.New("dagu API is not configured")
	}
	return nil
}

func requireName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("name is required")
	}
	return nil
}

func requireIncludeDownstreamStep(input executeInput) error {
	if input.IncludeDownstream && strings.TrimSpace(input.StepName) == "" {
		return errors.New("includeDownstream requires stepName")
	}
	return nil
}

func isDAGNotFound(err error) bool {
	if errors.Is(err, persis.ErrDAGNotFound) {
		return true
	}
	var apiErr *frontendapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == daguapi.ErrorCodeNotFound
}

type resourceLink struct {
	uri         string
	name        string
	title       string
	description string
	mimeType    string
}

func resultWithLinks(message string, links ...resourceLink) *mcpsdk.CallToolResult {
	content := []mcpsdk.Content{&mcpsdk.TextContent{Text: message}}
	for _, link := range links {
		if link.uri == "" {
			continue
		}
		content = append(content, &mcpsdk.ResourceLink{
			URI:         link.uri,
			Name:        link.name,
			Title:       link.title,
			Description: link.description,
			MIMEType:    link.mimeType,
		})
	}
	return &mcpsdk.CallToolResult{Content: content}
}

func linkForDAGSpec(name string) resourceLink {
	return resourceLink{
		uri:         dagSpecURI(name),
		name:        "dag_spec",
		title:       "DAG spec",
		description: "Current YAML spec for this DAG.",
		mimeType:    resourceMIMEYAML,
	}
}

func linkForWikiPage(space wikiSpace, path string) resourceLink {
	return resourceLink{
		uri:         space.pageURI(space.name, path),
		name:        "wiki_page",
		title:       "Wiki page",
		description: "Current Markdown content for this Wiki page.",
		mimeType:    resourceMIMEText,
	}
}

func dagSpecURI(name string) string {
	return "dagu://dags/" + pathEscape(name) + "/spec"
}

func runURI(name, dagRunID string) string {
	return "dagu://runs/" + pathEscape(name) + "/" + pathEscape(dagRunID)
}

func runLogsURI(name, dagRunID string) string {
	return runURI(name, dagRunID) + "/logs"
}

func subRunURI(name, dagRunID, subRunID string) string {
	return runURI(name, dagRunID) + "/sub/" + pathEscape(subRunID)
}

func subStepLogURI(name, dagRunID, subRunID, stepName string) string {
	return subRunURI(name, dagRunID, subRunID) + "/steps/" + pathEscape(stepName) + "/logs"
}

func runLogsURIWithQuery(name, dagRunID, query string) string {
	uri := runLogsURI(name, dagRunID)
	if query == "" {
		return uri
	}
	return uri + "?" + query
}

func stepLogURI(name, dagRunID, stepName string) string {
	return runURI(name, dagRunID) + "/steps/" + pathEscape(stepName) + "/logs"
}

func pathEscape(s string) string {
	return url.PathEscape(s)
}

func uriPathSegments(uri *url.URL) ([]string, error) {
	raw := strings.Trim(uri.EscapedPath(), "/")
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		decoded, err := url.PathUnescape(part)
		if err != nil {
			return nil, err
		}
		out = append(out, decoded)
	}
	return out, nil
}

// jsonText serializes resource content as compact JSON; indentation only
// inflates payloads read by MCP clients.
func jsonText(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func stringPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
